// Package client is the operator's HTTP client for the Hikyo delivery surface.
//
// It decodes the delivery response into its OWN small struct rather than the
// server's generated types: the value slice (#63/#64 WP-A) is landing
// concurrently and the operator must not break on additive fields — so decoding
// is lenient (unknown members ignored) over the fields § 0.1 fixes. The
// transport mirrors internal/cli/client.go's discipline: HTTPS only, TLS ≥ 1.2,
// a credential is NEVER carried across a redirect.
package client

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/delivery"
	"github.com/Hikyo-Org/hikyo/internal/freetext"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	hikyov1 "github.com/Hikyo-Org/hikyo/internal/operator/api/v1alpha1"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

// pathPrefix mirrors api.PathPrefix ("/api/v1"). Duplicated as a const so the
// operator client does not import the full openapi spec loader for one string.
const pathPrefix = "/api/v1"

// Outcome classifies a fetch into the ADR's three answers plus the two
// non-delivering statuses (§ 0.4). The reconciler maps each to a Secret
// lifecycle; an unrecognized status is deliberately OutcomeFetchFailed
// (fail-safe: retain, never scrub on a status we do not understand).
type Outcome int

const (
	// OutcomeOK is a 200. The reconciler inspects Response.Current / Keys.
	OutcomeOK Outcome = iota
	// OutcomeFetchFailed is a transport error, TLS trust failure, 5xx, 429, or
	// 401 — dead/expired/revoked credential, failed TokenRequest, unbound
	// federation. Retain the last-synced Secret, backoff. Never a staleness
	// scrub. A 401 wraps ErrUnauthorized and a trust failure wraps
	// ErrUntrusted, so the reconciler can report distinct condition reasons.
	OutcomeFetchFailed
	// OutcomeScrub is a 404 under an authenticating principal — the scope is
	// nonexistent or the credential lost `read`. Converge the Secret to empty.
	OutcomeScrub
	// OutcomeNotMaterialized is a 409 — no published revision. Retain/empty.
	OutcomeNotMaterialized
)

// DeliveredKey mirrors the § 0.1 wire shape. Value is a pointer so
// presence-only (no value member) is distinguishable from an empty value: the
// all-or-nothing refusal turns on exactly that distinction.
type DeliveredKey struct {
	Name           string  `json:"name"`
	Classification string  `json:"classification"`
	Presence       string  `json:"presence"`
	Value          *string `json:"value,omitzero"`
}

// DeliveryResponse is the operator's decode of the delivery response. Only the
// fields § 0.1 fixes are decoded; any additive member the server grows is
// ignored (no DisallowUnknownFields).
type DeliveryResponse struct {
	Current        bool   `json:"current"`
	Cursor         string `json:"cursor"`
	ChangeToken    string `json:"change_token"`
	SchemaRevision int64  `json:"schema_revision"`
	// Revision is absent on older servers that may ignore parameter inputs.
	Revision            *int64         `json:"revision,omitzero"`
	PinnedRevision      *int64         `json:"pinned_revision,omitzero"`
	PinExpired          bool           `json:"pin_expired"`
	CredentialExpiresAt *time.Time     `json:"credential_expires_at,omitzero"`
	Keys                []DeliveredKey `json:"keys"`
}

// FetchRequest is one conditional fetch. Cursor empty means a full authorized
// fetch. AcknowledgedKeys is sent comma-joined (§ 0.6) so the server records it.
type FetchRequest struct {
	Org, Project, Environment string
	Cursor                    string
	Projection                string
	AcknowledgedKeys          []string
	Parameters                map[string]string
	// Bearer is presented as `Authorization: Bearer <token>`, only to the bound
	// origin — the redirect guard keeps it off any other host.
	Bearer string
}

// Client is bound to one HikyoInstance origin and its trust anchors. Instances
// are immutable, so a caller may cache one per instance UID.
type Client struct {
	origin    string
	http      *http.Client
	userAgent string
	pq        bool
}

// PostQuantum reports whether the instance is authenticated only through an
// ML-DSA-65 chain (DEC-23). False means classical authentication.
func (c *Client) PostQuantum() bool { return c.pq }

// ErrUnauthorized is the 401 answer to a fetch. The client cannot tell a
// bootstrap credential from a federated one, so the caller adds the remedy
// that fits its credential mode.
var ErrUnauthorized = errors.New("operator client: fetch failed with status 401: the server rejected the credential")

// ErrUntrusted is a TLS verification failure of the server certificate: the
// instance's CA is not in the trust the operator was given.
var ErrUntrusted = errors.New("the server certificate was not trusted: check the HikyoInstance spec.caBundle")

// Option adjusts how NewClient builds the transport.
type Option func(*clientOptions)

type clientOptions struct{ profile tlspolicy.Profile }

// WithTLSProfile selects the key-exchange policy (#1127). Strict requires TLS 1.3
// and the hybrid X25519MLKEM768 group and refuses a classical-only instance
// before the bearer is sent. It is handshake confidentiality only: how the
// server is authenticated follows from the CA bundle (see PostQuantum).
func WithTLSProfile(profile tlspolicy.Profile) Option {
	return func(o *clientOptions) { o.profile = profile }
}

// postQuantumAnchors returns the bundle's certificates when all of them are
// ML-DSA-65 roots, and nil for a purely classical bundle, which keeps classical
// verification. Everything else is refused, so the requirement cannot be dropped
// silently: a PEM block that is not a parsable certificate, and any ML-DSA key
// or signature beside anything but ML-DSA-65 roots.
func postQuantumAnchors(bundle []byte) ([]*x509.Certificate, error) {
	blocks, err := tlspolicy.PEMBlocks(bundle)
	if err != nil {
		return nil, fmt.Errorf("operator client: instance caBundle %w", err)
	}
	var certificates []*x509.Certificate
	postQuantum := false
	for _, block := range blocks {
		if block.Type != "CERTIFICATE" {
			return nil, errors.New("operator client: instance caBundle must contain only certificates")
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("operator client: instance caBundle contains a malformed certificate: %w", err)
		}
		_, mldsaKey := certificate.PublicKey.(*mldsa.PublicKey)
		postQuantum = postQuantum || mldsaKey || tlspolicy.SignatureIsPQ(certificate.SignatureAlgorithm)
		certificates = append(certificates, certificate)
	}
	if !postQuantum {
		return nil, nil
	}
	for _, certificate := range certificates {
		if !certificate.IsCA || tlspolicy.CheckPQPath([]*x509.Certificate{certificate}) != nil {
			return nil, errors.New("operator client: a caBundle with any ML-DSA certificate must contain only self-signed ML-DSA-65 root certificates")
		}
	}
	return certificates, nil
}

// NewClient builds a client for an instance. rawURL must be https (CEL enforces
// it on the CRD; this refuses http defensively at the mechanism boundary too).
// caBundlePEM is the instance's trust anchors, or nil for the host's system
// roots. userAgent is `hikyo-operator/<version>`.
//
// Options only add policy. WithTLSProfile selects the key-exchange profile and
// never touches roots, server name or redirect handling.
func NewClient(rawURL string, caBundlePEM []byte, userAgent string, options ...Option) (*Client, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("operator client: parse instance url: %w", err)
	}
	if u.Scheme != "https" {
		// Defensive: the managed Secret's env delivery is an integrity
		// capability, so a plaintext fetch that could be MITM'd is refused with
		// no flag to loosen it — the same stance as the CLI client and the CRD's
		// missing insecure-skip-verify field.
		return nil, fmt.Errorf("operator client: refusing non-https instance url %q: delivery is an integrity capability", rawURL)
	}
	if u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, fmt.Errorf("operator client: instance url must be a canonical HTTPS origin")
	}
	origin := (&url.URL{Scheme: "https", Host: strings.ToLower(u.Host)}).String()
	if strings.TrimSuffix(rawURL, "/") != origin {
		return nil, fmt.Errorf("operator client: instance url must use canonical origin %q", origin)
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	var anchors []*x509.Certificate
	if len(caBundlePEM) > 0 {
		var err error
		if anchors, err = postQuantumAnchors(caBundlePEM); err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caBundlePEM) {
			return nil, errors.New("operator client: instance caBundle contains no valid PEM certificate")
		}
		// Pin verification to the instance's declared anchors. Absent, the zero
		// RootCAs falls back to the system roots — the ADR's stated default.
		tlsCfg.RootCAs = pool
	}

	var settings clientOptions
	for _, option := range options {
		option(&settings)
	}
	settings.profile.Apply(tlsCfg)
	// DEC-23: a caBundle made only of ML-DSA-65 anchors requires the whole
	// verified path to be ML-DSA-65. The requirement comes from the recorded
	// trust, never from what the server presents.
	if anchors != nil {
		tlspolicy.RequirePQChain(tlsCfg, anchors)
	}

	return &Client{
		pq:        anchors != nil,
		origin:    origin,
		userAgent: userAgent,
		http: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				// No ProxyFromEnvironment: an ambient HTTP_PROXY must not
				// redirect authenticated fetch traffic (same reasoning as the
				// server's directory client).
				TLSClientConfig:     tlsCfg,
				TLSHandshakeTimeout: 10 * time.Second,
				ForceAttemptHTTP2:   true,
			},
			CheckRedirect: func(req *http.Request, _ []*http.Request) error {
				// A redirect off the recorded origin is the exfiltration path the
				// pinned endpoint exists to close; following it would hand the
				// bearer to whoever answered. Mirror the CLI client exactly.
				return fmt.Errorf("operator client: refusing to follow a redirect to %s://%s: a credential is never presented off its instance origin",
					req.URL.Scheme, req.URL.Host)
			},
		},
	}, nil
}

// wireResponse is the presence-aware decode target: every § 0.1-required member
// is a pointer so a MISSING member is distinguishable from a zero value. A `{}`
// body must NOT decode to an OutcomeOK empty delivery (which would drop managed
// data) — it is missing every required member and is rejected.
type wireResponse struct {
	Current             *bool      `json:"current"`
	Cursor              *string    `json:"cursor"`
	ChangeToken         *string    `json:"change_token"`
	SchemaRevision      *int64     `json:"schema_revision"`
	Revision            *int64     `json:"revision"`
	PinExpired          *bool      `json:"pin_expired"`
	Keys                *[]wireKey `json:"keys"`
	PinnedRevision      *int64     `json:"pinned_revision"`
	CredentialExpiresAt *time.Time `json:"credential_expires_at"`
}

type wireKey struct {
	Name           *string `json:"name"`
	Classification *string `json:"classification"`
	Presence       *string `json:"presence"`
	Value          *string `json:"value"`
}

// validClassification / validPresence mirror the OpenAPI enums (KeyClassification,
// DeliveredKey.presence). An out-of-range value is a delivery we cannot trust.
var (
	validClassification = map[string]bool{"secret": true, "config": true}
	validPresence       = map[string]bool{"required": true, "forbidden": true, "optional": true, "set": true}
)

// decodeDelivery decodes a 200 body presence-aware, validates the § 0.1 required
// members and their enums, and returns the reconciler's DeliveryResponse. Any
// invalid delivery is an error (→ OutcomeFetchFailed); unknown additive members
// are ignored (no DisallowUnknownFields), so the concurrent value-slice work
// does not break the operator.
func decodeDelivery(payload []byte) (*DeliveryResponse, error) {
	var w wireResponse
	if err := json.Unmarshal(payload, &w); err != nil {
		return nil, fmt.Errorf("decode delivery response: %w", err)
	}
	switch {
	case w.Current == nil:
		return nil, errors.New("delivery response missing required member: current")
	case w.Cursor == nil:
		return nil, errors.New("delivery response missing required member: cursor")
	case w.ChangeToken == nil:
		return nil, errors.New("delivery response missing required member: change_token")
	case w.SchemaRevision == nil:
		return nil, errors.New("delivery response missing required member: schema_revision")
	case w.PinExpired == nil:
		return nil, errors.New("delivery response missing required member: pin_expired")
	case w.Keys == nil:
		return nil, errors.New("delivery response missing required member: keys")
	}
	// A "current" answer carries no keys — only a delivering fetch discloses.
	if *w.Current && len(*w.Keys) != 0 {
		return nil, errors.New("delivery response answered current but carried keys")
	}

	out := &DeliveryResponse{
		Current:             *w.Current,
		Cursor:              *w.Cursor,
		ChangeToken:         *w.ChangeToken,
		SchemaRevision:      *w.SchemaRevision,
		Revision:            w.Revision,
		PinExpired:          *w.PinExpired,
		PinnedRevision:      w.PinnedRevision,
		CredentialExpiresAt: w.CredentialExpiresAt,
		Keys:                make([]DeliveredKey, 0, len(*w.Keys)),
	}
	seen := make(map[string]bool, len(*w.Keys))
	for i, k := range *w.Keys {
		switch {
		case k.Name == nil:
			return nil, fmt.Errorf("delivered key %d missing required member: name", i)
		case !hikyov1.KeyName(*k.Name).Valid():
			return nil, fmt.Errorf("delivered key %d has an invalid name", i)
		case seen[*k.Name]:
			return nil, fmt.Errorf("delivered key %d repeats a name", i)
		case k.Classification == nil:
			return nil, fmt.Errorf("delivered key %q missing required member: classification", *k.Name)
		case k.Presence == nil:
			return nil, fmt.Errorf("delivered key %q missing required member: presence", *k.Name)
		case !validClassification[*k.Classification]:
			return nil, fmt.Errorf("delivered key %q has invalid classification %q", *k.Name, *k.Classification)
		case !validPresence[*k.Presence]:
			return nil, fmt.Errorf("delivered key %q has invalid presence %q", *k.Name, *k.Presence)
		}
		seen[*k.Name] = true
		out.Keys = append(out.Keys, DeliveredKey{
			Name:           *k.Name,
			Classification: *k.Classification,
			Presence:       *k.Presence,
			Value:          k.Value,
		})
	}
	return out, nil
}

// Fetch performs one conditional delivery fetch. It returns the decoded response
// only on OutcomeOK; the other outcomes carry a descriptive error for the CR
// condition and event, and a nil response.
func (c *Client) Fetch(ctx context.Context, r FetchRequest) (*DeliveryResponse, Outcome, error) {
	// The reconciler creates a private client for each fetch. Release its idle
	// socket goroutines after the response body closes, instead of retaining
	// one transport per CR on every resync indefinitely.
	defer c.http.CloseIdleConnections()
	endpoint := c.environmentURL(r.Org, r.Project, r.Environment) + "/delivery"

	// The operator writes a Secret and never serves offline, so it has no use for
	// the per-value offline receipts. Older servers ignore the parameter.
	q := url.Values{"omit_snapshot_receipts": {"true"}}
	if r.Cursor != "" {
		q.Set("cursor", r.Cursor)
	}
	if r.Projection != "" {
		q.Set("projection", r.Projection)
	}
	// acknowledged_keys is sent only when non-empty. The contract's array
	// parameter forbids an empty value (`empty value is not allowed`), so an
	// `acknowledged_keys=` with nothing after it is a 400 at the server's request
	// validator — an omitted parameter is the wire encoding of "no acknowledged
	// keys", which the server records as the empty list all the same (§ 0.6).
	// form/explode:false → comma-joined when present.
	if len(r.Parameters) > 0 {
		raw, err := json.Marshal(r.Parameters, jsonwire.Stable)
		if err != nil {
			return nil, OutcomeFetchFailed, err
		}
		q.Set("parameters", string(raw))
	}
	if len(r.AcknowledgedKeys) > 0 {
		q.Set("acknowledged_keys", strings.Join(r.AcknowledgedKeys, ","))
	}
	endpoint += "?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, OutcomeFetchFailed, fmt.Errorf("operator client: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if r.Bearer == "" {
		return nil, OutcomeFetchFailed, errors.New("operator client: refusing to fetch without a credential")
	}
	req.Header.Set("Authorization", "Bearer "+r.Bearer)

	resp, err := c.http.Do(req)
	if err != nil {
		// Transport error (including the redirect refusal) → retain + backoff.
		var verify *tls.CertificateVerificationError
		if errors.As(err, &verify) || errors.Is(err, tlspolicy.ErrNotPQChain) {
			return nil, OutcomeFetchFailed, fmt.Errorf("operator client: fetch: %w; %w", err, ErrUntrusted)
		}
		return nil, OutcomeFetchFailed, fmt.Errorf("operator client: fetch: %w", err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
		payload, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if err != nil {
			return nil, OutcomeFetchFailed, fmt.Errorf("operator client: read body: %w", err)
		}
		out, err := decodeDelivery(payload)
		if err != nil {
			// A 200 we cannot decode into a valid delivery — missing a required
			// member, an out-of-range enum, a malformed key record — is NOT an
			// authoritative empty delivery. Classify it OutcomeFetchFailed so the
			// reconciler RETAINS the last Secret rather than acting on a bad 200
			// (§ 0.4/§ 0.11). Unknown additive members are still ignored.
			return nil, OutcomeFetchFailed, fmt.Errorf("operator client: %w", err)
		}
		// Revision metadata and parameter support arrived together in API revision
		// 3. Older servers may ignore the unknown query and return literal config.
		// Require a selected snapshot even on current answers before accepting
		// the response; an unsupported server must never advance the cursor.
		if len(r.Parameters) > 0 && (out.Revision == nil || *out.Revision <= 0) {
			return nil, OutcomeFetchFailed, errors.New("operator client: parameterized delivery requires API revision 3 with a positive snapshot revision; upgrade the server")
		}
		return out, OutcomeOK, nil
	case resp.StatusCode == http.StatusBadRequest:
		// Only the typed bad_request detail is caller-safe. Never relay bodies,
		// unknown error shapes or non-validation responses into Kubernetes events.
		payload, err := io.ReadAll(io.LimitReader(resp.Body, (16<<10)+1))
		if err == nil && len(payload) <= 16<<10 {
			var envelope struct {
				Error struct {
					Code   string  `json:"code"`
					Detail *string `json:"detail"`
				} `json:"error"`
			}
			if json.Unmarshal(payload, &envelope) == nil && envelope.Error.Code == "bad_request" && envelope.Error.Detail != nil && *envelope.Error.Detail != "" {
				return nil, OutcomeFetchFailed, fmt.Errorf("operator client: invalid fetch parameters: %s", freetext.SanitizeFreeText(*envelope.Error.Detail))
			}
		}
		return nil, OutcomeFetchFailed, fmt.Errorf("operator client: fetch validation failed (400)")
	case resp.StatusCode == http.StatusNotFound:
		markers := resp.Header.Values(delivery.RefusalHeader)
		if len(markers) == 1 && markers[0] == delivery.RefusalVersion && strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
			payload, err := io.ReadAll(io.LimitReader(resp.Body, (16<<10)+1))
			if err == nil && len(payload) <= 16<<10 {
				var envelope struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				if json.Unmarshal(payload, &envelope) == nil && envelope.Error.Code == string(apigen.ErrorCodeNotFound) {
					return nil, OutcomeScrub, fmt.Errorf("operator client: authoritative refusal (404): scope nonexistent or read withdrawn")
				}
			}
		}
		return nil, OutcomeFetchFailed, errors.New("operator client: unverified 404 response; retaining delivered data")
	case resp.StatusCode == http.StatusConflict:
		return nil, OutcomeNotMaterialized, fmt.Errorf("operator client: no published revision (409)")
	case resp.StatusCode == http.StatusUnauthorized:
		// Still OutcomeFetchFailed (retain, backoff); the reconciler picks the
		// Unauthenticated reason from ErrUnauthorized and adds the remedy.
		return nil, OutcomeFetchFailed, ErrUnauthorized
	case resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode >= 500:
		return nil, OutcomeFetchFailed, fmt.Errorf("operator client: fetch failed with status %d", resp.StatusCode)
	default:
		// Unrecognized status → fail-safe retain (§ 0.4: any unrecognized status
		// is case 2).
		return nil, OutcomeFetchFailed, fmt.Errorf("operator client: unexpected status %d treated as fetch-failed", resp.StatusCode)
	}
}

// environmentURL is the environment-scoped route prefix on the bound origin.
func (c *Client) environmentURL(org, project, environment string) string {
	return c.origin + pathPrefix +
		"/orgs/" + url.PathEscape(org) +
		"/projects/" + url.PathEscape(project) +
		"/environments/" + url.PathEscape(environment)
}

// Capabilities reads the unauthenticated `/meta` protocol capabilities
// (k8s-condition-reporting ADR D10). Only that member is decoded; a response
// without it is an error, never an empty capability set.
func (c *Client) Capabilities(ctx context.Context) ([]string, error) {
	defer c.http.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+pathPrefix+"/meta", nil)
	if err != nil {
		return nil, fmt.Errorf("operator client: build meta request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("operator client: meta: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("operator client: meta answered status %d", resp.StatusCode)
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, fmt.Errorf("operator client: read meta body: %w", err)
	}
	var meta struct {
		ProtocolCapabilities *[]string `json:"protocol_capabilities"`
	}
	if err := json.Unmarshal(payload, &meta); err != nil {
		return nil, fmt.Errorf("operator client: decode meta response: %w", err)
	}
	if meta.ProtocolCapabilities == nil {
		return nil, errors.New("operator client: meta response missing required member: protocol_capabilities")
	}
	return *meta.ProtocolCapabilities, nil
}

// Report sends one delivery-target report (ADR D4) under the CR's own
// credential and returns the answered status. The caller classifies it.
func (c *Client) Report(ctx context.Context, org, project, environment, bearer string, body apigen.DeliveryTargetReportRequest) (int, error) {
	return c.post(ctx, c.environmentURL(org, project, environment)+"/delivery-targets", bearer, body)
}

// Tombstone removes the caller's row for one deleted target (ADR D6).
func (c *Client) Tombstone(ctx context.Context, org, project, environment, bearer string, body apigen.DeliveryTargetTombstoneRequest) (int, error) {
	return c.post(ctx, c.environmentURL(org, project, environment)+"/delivery-targets/tombstone", bearer, body)
}

// post sends one JSON body and returns the status. The response body is
// drained and never relayed: nothing the server answers reaches an Event.
func (c *Client) post(ctx context.Context, endpoint, bearer string, body any) (int, error) {
	defer c.http.CloseIdleConnections()
	if bearer == "" {
		return 0, errors.New("operator client: refusing to report without a credential")
	}
	raw, err := json.Marshal(body, jsonwire.Stable)
	if err != nil {
		return 0, fmt.Errorf("operator client: encode report: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, fmt.Errorf("operator client: build report request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("operator client: report: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
	return resp.StatusCode, nil
}
