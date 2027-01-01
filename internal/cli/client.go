package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/clienterr"
	"github.com/Hikyo-Org/hikyo/internal/clienttrust"
	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

// Client is the origin-bound HTTP client.
//
// Two properties it enforces that a bare http.Client does not:
//
//   - the established TLS policy is verified on connect: either the exact
//     leaf SPKI pin, or system-CA chain, validity and hostname verification;
//   - a redirect is NEVER followed with a credential attached. A redirect off
//     the recorded origin is the exfiltration path the trust store exists to
//     close, and following it would hand the bearer to whoever answered.
type Client struct {
	Entry TrustEntry
	HTTP  *http.Client
	// Bearer is the session artifact, presented only to Entry.Origin.
	Bearer string
	// UserAgent identifies the client class in the audit trail.
	UserAgent string
	// lastStatus records the most recent response's 2xx status for DoStatus. A
	// client serves one command at a time, so this needs no synchronization.
	lastStatus int
	// warn receives the one-time notice that this connection rests on a
	// classical SPKI pin. Nil discards.
	warn   io.Writer
	warned bool
	// machine is true when Bearer is a machine credential rather than a session.
	machine bool
	// noHints suppresses auth hints, so the whoami probe cannot recurse.
	noHints bool
	// noTOTPStepUpHint drops only the TOTP step-up hint, for callers whose own
	// error already names it; login and passkey hints still apply.
	noTOTPStepUpHint bool
	// noForbiddenHint defers the hint on a 403 that the caller may answer itself
	// (the reveal ceremony's first attempt), so no whoami probe runs for it;
	// skippedForbiddenPath keeps the refused path for when it is not answered.
	noForbiddenHint      bool
	skippedForbiddenPath string
	// Capability metadata is scoped to this command's origin-bound client.
	// It contains no authorization state; grants are still checked server-side.
	meta       *apigen.Meta
	metaOrigin string
	// sleep waits out a Retry-After between throttled requests. Nil is the real
	// clock; tests substitute one that records the wait instead of sleeping.
	sleep func(ctx context.Context, d time.Duration) error
}

// The bounded retry of a throttled idempotent request (#806).
const (
	// maxThrottledRetries is how many times one request is re-sent after the
	// server throttled it.
	maxThrottledRetries = 2
	// maxThrottledWait is the ceiling on the total time spent honouring
	// Retry-After across those retries. A wait that would cross it is not
	// slept at all: the throttled error returns at once, so a caller's own
	// backoff decides instead of a CLI that hangs.
	maxThrottledWait = 60 * time.Second
)

// RateLimitedError is a throttled response; see internal/clienterr.
type RateLimitedError = clienterr.RateLimitedError

// rateLimited builds the throttled exit from a 429's headers. Only the
// delta-seconds form of Retry-After is read, because it is the only form the
// server emits; anything else is reported as absent rather than guessed at.
func rateLimited(message string, header http.Header) error {
	e := &RateLimitedError{Message: message}
	if n, err := strconv.Atoi(strings.TrimSpace(header.Get("Retry-After"))); err == nil && n >= 0 {
		e.RetryAfter = time.Duration(n) * time.Second
	}
	return &Error{Code: ExitRateLimited, Err: e}
}

// retryThrottled runs an idempotent request and, while the server throttles it
// with a usable Retry-After, waits that long and re-sends, at most
// maxThrottledRetries times and never past maxThrottledWait in total. Each
// wait is announced on stderr. It must wrap reads, or writes the server
// deduplicates (offline records, by record id): any other re-sent write could
// apply twice.
func (c *Client) retryThrottled(ctx context.Context, stderr io.Writer, read func() error) error {
	var waited time.Duration
	for attempt := 0; ; attempt++ {
		err := read()
		var limited *RateLimitedError
		if !errors.As(err, &limited) || limited.RetryAfter <= 0 ||
			attempt == maxThrottledRetries || waited+limited.RetryAfter > maxThrottledWait {
			return err
		}
		fmt.Fprintf(stderr, "hikyo: throttled by the server; retrying in %d s (Retry-After)\n", int(limited.RetryAfter/time.Second))
		if sleepErr := c.wait(ctx, limited.RetryAfter); sleepErr != nil {
			return sleepErr
		}
		waited += limited.RetryAfter
	}
}

func (c *Client) wait(ctx context.Context, d time.Duration) error {
	if c.sleep != nil {
		return c.sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NewClient builds a client bound to a trust entry.
func NewClient(entry TrustEntry, bearer string) (*Client, error) {
	if err := validateTLSMode(entry); err != nil {
		return nil, failf(ExitRefused, "invalid trust entry %q: %v; re-establish it", entry.Name, err)
	}
	transport := &http.Transport{
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	if strings.HasPrefix(entry.Origin, "https://") {
		transport.Proxy = http.ProxyFromEnvironment
		if entry.CLISocket != "" {
			return nil, failf(ExitRefused, "trust entry %q combines https with a local CLI socket; re-establish it", entry.Name)
		}
		if effectiveTLSMode(entry) == TLSModeSPKI && entry.SPKIPin == "" {
			return nil, failf(ExitRefused,
				"trust entry %q names an https origin with no recorded certificate pin; re-establish it", entry.Name)
		}

		if entry.TLSMode == TLSModePQCA {
			config, err := clienttrust.PQConfig(entry.CAPEM, entry.TLSProfile)
			if err != nil {
				return nil, failf(ExitRefused, "invalid trust entry %q: %v; re-establish it", entry.Name, err)
			}
			transport.TLSClientConfig = config
		} else {
			transport.TLSClientConfig = clienttrust.TLSConfig(entry.Origin, entry.TLSMode, entry.SPKIPin, entry.TLSProfile)
		}
	} else if !clienttrust.IsLoopbackOrigin(entry.Origin) {
		// http to anywhere but loopback would put the bearer on the wire in
		// clear. There is no flag for this.
		return nil, failf(ExitRefused,
			"refusing to use plaintext http for a non-loopback instance (%s): the session artifact is a bearer credential",
			entry.Origin)
	} else if entry.CLISocket == "" {
		return nil, failf(ExitRefused,
			"refusing identity-free loopback http for %s: configure a same-user local CLI socket or pinned https",
			entry.Origin)
	} else {
		if err := localsocket.ValidatePath(entry.CLISocket); err != nil {
			return nil, failf(ExitRefused, "local CLI socket: %v", err)
		}
		transport.ForceAttemptHTTP2 = false
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return localsocket.DialContext(ctx, entry.CLISocket)
		}
	}

	return &Client{
		Entry:  entry,
		Bearer: bearer,
		HTTP: &http.Client{
			Transport: diagnostics.Transport{Base: transport, Hop: tlspolicy.HopCLIClient, Profile: tlspolicy.Profile(entry.TLSProfile)},
			Timeout:   30 * time.Second,
			CheckRedirect: func(req *http.Request, _ []*http.Request) error {
				return failf(ExitRefused,
					"refusing to follow a redirect to %s: a credential is never presented off the origin it was established against",
					req.URL.Scheme+"://"+req.URL.Host)
			},
		},
		UserAgent: "hikyo-cli",
	}, nil
}

// Do performs a request against the bound origin and decodes the result.
//
// `out` may be nil for endpoints with no body. A non-2xx response is
// converted to an exit code through the contract's closed error enum, so the
// CLI's exit codes and the API's statuses cannot drift apart.
// DoStatus is Do for a caller that must branch on a 2xx status: the publish
// endpoint answers 200 with a publish result or 202 with a staged approval
// request (#151). It decodes the payload into out only when out is non-nil and
// returns the 2xx status so the caller can pick the right shape.
func (c *Client) DoStatus(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var raw []byte
	if err := c.Do(ctx, method, path, body, &raw); err != nil {
		return 0, nil, err
	}
	return c.lastStatus, raw, nil
}

func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body, jsonwire.Stable)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Entry.Origin+path, reader)
	if err != nil {
		return err
	}
	if err := c.requireRevision(ctx, req); err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)
	if c.Bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.Bearer)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		// A refusal raised by CheckRedirect or the pin check arrives wrapped
		// in a url.Error; unwrap so its exit code survives.
		var ce *Error
		if errors.As(err, &ce) {
			return ce
		}
		return failf(ExitUnavailable, "%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	c.warnClassicalTrust(resp)

	limit := int64(8 << 20)
	// A certificate page repeats each issuer chain per row (#2179), up to 500 rows.
	if _, ok := out.(*apigen.CertificateList); ok {
		limit = 64 << 20
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return failf(ExitUnavailable, "reading the response: %v", err)
	}
	if resp.StatusCode >= 400 {
		return c.withAuthHint(ctx, path, resp.StatusCode, errorFromResponse(resp.StatusCode, resp.Header, payload))
	}
	c.lastStatus = resp.StatusCode
	if out == nil || len(payload) == 0 {
		return nil
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = append((*raw)[:0], payload...)
		return nil
	}
	if text, ok := out.(*string); ok && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		*text = string(payload)
		return nil
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return failf(ExitInternal, "the server's response did not match the contract: %v", err)
	}
	return nil
}

// noProofCredentialDetail is the wire detail of a refused incident resume or
// release for an account with neither a password nor an authenticator. The CLI
// maps it without knowing which command asked, so the text must be true for both
// (the web dialog, web/src/api/incidents.ts, words each act on its own).
const (
	noProofCredentialDetail = "no_proof_credential"
	noProofCredentialText   = "Your account has no password or authenticator to confirm this. To resume an incident, you may be able to sign in again in the web app. Otherwise ask another responder who has one to run the command."
)

// classicalTrust returns the warning for a response whose server was
// authenticated only classically, or "". A classical SPKI pin keeps working
// under compat; system-ca keeps working under strict. Both are degraded.
func (c *Client) classicalTrust(state *tls.ConnectionState) string {
	if state == nil || len(state.PeerCertificates) == 0 {
		return ""
	}
	switch effectiveTLSMode(c.Entry) {
	case TLSModeSPKI:
		if !tlspolicy.IsPQLeaf(state.PeerCertificates[0]) {
			return "is pinned to a classical certificate key, which does not authenticate the server against a post-quantum attacker. " + clienttrust.MigrationHint
		}
	case TLSModeSystemCA:
		postQuantum := slices.ContainsFunc(state.VerifiedChains, func(chain []*x509.Certificate) bool { return tlspolicy.CheckPQPath(chain) == nil })
		if effectiveTLSProfile(c.Entry) == string(tlspolicy.ProfileStrict) && !postQuantum {
			return "trusts the system certificate authorities and the server chain is classical, which does not authenticate the server against a post-quantum attacker. " + clienttrust.PQTrustHint
		}
	}
	return ""
}

func (c *Client) warnClassicalTrust(resp *http.Response) {
	if c.warn == nil || c.warned {
		return
	}
	if reason := c.classicalTrust(resp.TLS); reason != "" {
		c.warned = true
		_, _ = fmt.Fprintf(c.warn, "warning: degraded: instance %q %s\n", c.Entry.Name, reason)
	}
}

// errorFromResponse maps the contract's closed error enum onto the closed
// exit-code set. The status is the fallback, not the mechanism: a server that
// grows a new status without a code the client knows is a skew problem the
// minimum-revision registry is for, and it lands as ExitInternal rather than
// being silently reinterpreted.
func errorFromResponse(status int, header http.Header, payload []byte) error {
	refusal := refusalFromResponse(status, header, payload)
	var body apigen.Error
	if json.Unmarshal(payload, &body) == nil && body.Error.PartialCopy != nil {
		return &partialCopyError{committed: *body.Error.PartialCopy, error: refusal}
	}
	return refusal
}

// partialCopyError is a copy refusal or fault that names what had already
// committed. It unwraps to the ordinary error, so the exit code is unchanged.
type partialCopyError struct {
	error
	committed apigen.CopyValuesResult
}

func (e *partialCopyError) Unwrap() error { return e.error }

func refusalFromResponse(status int, header http.Header, payload []byte) error {
	var body apigen.Error
	if err := json.Unmarshal(payload, &body); err != nil {
		if status == http.StatusTooManyRequests {
			// A proxy's plain-text 429 is still throttling, and its
			// Retry-After is still the caller's best guidance.
			return rateLimited(fmt.Sprintf("server returned %d", status), header)
		}
		return failf(exitForStatus(status), "server returned %d", status)
	}
	code := body.Error.Code
	message := cleanText(body.Error.Message)
	if body.Error.Detail != nil && *body.Error.Detail != "" {
		if code == apigen.ErrorCodeBadRequest && *body.Error.Detail == noProofCredentialDetail {
			// A federated-only responder: no proof the CLI could ask for would help.
			message = noProofCredentialText
		} else {
			message += " (" + cleanText(*body.Error.Detail) + ")"
		}
	}
	// A Surface-2 secret-scanning refusal (#74) carries a typed findings array.
	// Render each finding's rule id, locator and fresh acknowledgement token so
	// the operator can resubmit with --acknowledge; never any matched text.
	if body.Error.Findings != nil && len(*body.Error.Findings) > 0 {
		message += fmt.Sprintf("\nsecret-scanning refused this write: %d finding(s):\n%s\n"+
			"resubmit with --acknowledge <token>[,<token>] to override, or remove the credential.",
			len(*body.Error.Findings), formatFindings(*body.Error.Findings))
	}
	// HTTP 429 is throttling whatever code a JSON body carries (a proxy's own
	// error document, say), so it keeps exit 7 and its Retry-After. A body
	// without the API's error fields still names what happened.
	if status == http.StatusTooManyRequests {
		if message == "" {
			message = fmt.Sprintf("server returned %d", status)
		}
		return rateLimited(message, header)
	}
	switch code {
	case apigen.ErrorCodeUnauthenticated:
		return failf(ExitAuth, "%s", message)
	case apigen.ErrorCodeForbidden, apigen.ErrorCodeBadRequest,
		// A conflict and a structural bound are both refusals under the exit-code
		// taxonomy's own wording ("refused: validation, policy, ceremony
		// declined"). Left to the default they landed on ExitInternal, which told
		// a script the server broke when it had in fact answered correctly.
		apigen.ErrorCodeConflict, apigen.ErrorCodeLimitExceeded,
		// A vocabulary or size refusal is the same: the server answered.
		apigen.ErrorCodeUnprocessable, apigen.ErrorCodePayloadTooLarge:
		refusal := &Error{Code: ExitRefused, Err: fmt.Errorf("%s", message), Status: status}
		if at, err := http.ParseTime(header.Get("Date")); err == nil {
			refusal.ServerTime = at
		}
		if body.Error.Detail != nil {
			refusal.Detail = *body.Error.Detail
		}
		return refusal
	case apigen.ErrorCodeNotFound:
		return failf(ExitNotFound, "%s", message)
	case apigen.ErrorCodeInternal:
		return failf(ExitInternal, "%s", message)
	default:
		return failf(exitForStatus(status), "server returned %d: %s", status, message)
	}
}

func exitForStatus(status int) int {
	switch {
	case status == http.StatusUnauthorized:
		return ExitAuth
	case status == http.StatusNotFound:
		return ExitNotFound
	case status == http.StatusForbidden, status == http.StatusBadRequest,
		status == http.StatusConflict, status == http.StatusUnprocessableEntity,
		status == http.StatusRequestEntityTooLarge:
		return ExitRefused
	case status == http.StatusTooManyRequests:
		return ExitRateLimited
	case status >= 500:
		return ExitUnavailable
	default:
		return ExitInternal
	}
}

// Meta fetches the instance's capability advertisement. `login` needs it
// before any session exists, and every verb uses its API revision for the
// skew check below.
func (c *Client) Meta(ctx context.Context) (apigen.Meta, error) {
	origin := c.Entry.Origin
	var meta apigen.Meta
	if err := c.Do(ctx, http.MethodGet, api.PathPrefix+"/meta", nil, &meta); err != nil {
		return apigen.Meta{}, err
	}
	c.meta = &meta
	c.metaOrigin = origin
	return meta, nil
}

// requireRevision runs before the requested operation reaches the server.
// Discovery itself must work against an older server, so it is the
// sole described-operation exception. Raw non-API transport callers do not
// participate in the versioned API contract.
func (c *Client) requireRevision(ctx context.Context, request *http.Request) error {
	if !strings.HasPrefix(request.URL.Path, api.PathPrefix+"/") {
		return nil
	}
	matched, err := api.MatchRequest(request)
	if err != nil {
		if errors.Is(err, api.ErrNoRoute) {
			return failf(ExitInternal, "this client has no contract entry for %s %s", request.Method, request.URL.Path)
		}
		return err
	}
	op := matched.Operation()
	if op.ID == "getMeta" {
		return nil
	}
	if c.meta == nil || c.metaOrigin != c.Entry.Origin {
		if _, err := c.Meta(ctx); err != nil {
			return err
		}
	}
	return CheckRevision(*c.meta, op.ID)
}

// CheckRevision refuses an operation the server is too old to serve, NAMING
// the server version. A new client against an old server degrades loudly, not
// silently: the per-operation minimum revision is the mechanism, and a bare
// version string is not.
func CheckRevision(meta apigen.Meta, operationID string) error {
	ops, err := api.Operations()
	if err != nil {
		return err
	}
	op, ok := ops[operationID]
	if !ok {
		return failf(ExitInternal, "this client has no contract entry for %q", operationID)
	}
	if meta.ApiRevision < op.MinRevision {
		return failf(ExitRefused,
			"this instance is running %s (API revision %d) and does not serve %q, which needs revision %d. Upgrade the server.",
			meta.ServerVersion, meta.ApiRevision, operationID, op.MinRevision)
	}
	return nil
}
