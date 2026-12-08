// Package encryptedwebhook is the generic HTTPS push adapter. It delivers
// recipient-encrypted, signed envelopes to an instance-admin configured
// receiver (docs/spec/encrypted-webhook.md) and accepts only acknowledgements
// signed by the pinned acknowledgement key and bound to the exact envelope.
//
// Its provider interface can express exactly one operation, a POST of an
// envelope to the fixed protocol path. There is no read, no GET, and no
// callback: nothing a receiver returns can move the configured trust boundary.
package encryptedwebhook

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
	"github.com/Hikyo-Org/hikyo/internal/netpolicy"
)

const (
	// MaxTimeout bounds one delivery round trip.
	MaxTimeout = 10 * time.Second
	// MaxResponseBytes bounds an acknowledgement body.
	MaxResponseBytes = webhookenvelope.MaxAck
)

var (
	// ErrNoAck marks a delivery whose outcome is ambiguous: the receiver may
	// or may not have applied it. The effect stays unknown and is retried
	// under the same idempotency key.
	ErrNoAck = errors.New("encrypted-webhook: no valid acknowledgement")
	// ErrOversizedResponse is an ErrNoAck whose body exceeded the bound.
	ErrOversizedResponse = errors.New("encrypted-webhook: acknowledgement exceeded the configured size bound")
)

// Delivery is one exact request body and the binding its ack must carry.
type Delivery struct {
	Body           []byte
	Digest         string
	IdempotencyKey string
}

// API is the closed provider surface. The structural test pins it.
type API interface {
	Deliver(context.Context, Delivery) (webhookenvelope.Ack, error)
}

type operation struct {
	Method string
	Path   string
}

// operationRegistry is the complete linked route table: one POST per
// protocol version. A client speaks exactly one of them and never retries a
// failed request as an earlier version.
var operationRegistry = map[string]operation{
	"deliver":    {Method: http.MethodPost, Path: webhookenvelope.SyncPath},
	"deliver.v2": {Method: http.MethodPost, Path: webhookenvelope.SyncPathV2},
	"deliver.v3": {Method: http.MethodPost, Path: webhookenvelope.SyncPathV3},
}

// ResponseError is a non-200 receiver answer. Bodies are never surfaced.
type ResponseError struct{ Status int }

func (e *ResponseError) Error() string {
	return "encrypted-webhook: receiver answered status " + strconv.Itoa(e.Status) + " without an acknowledgement"
}

// ClientConfig is the transport half of an Endpoint.
type ClientConfig struct {
	Origin string
	AckKey webhookenvelope.PublicKey
	// Protocols 2 and 3 require both acknowledgement keys; protocol 3 also the
	// pre-shared key that authenticates every acknowledgement.
	AckKeyMLDSA65    webhookenvelope.MLDSAPublicKey
	PSK              webhookenvelope.PSK
	Protocol         int
	AllowedCIDRs     []netip.Prefix
	Timeout          time.Duration
	MaxResponseBytes int64
	// RootCAs replaces the system roots for test and emulator wiring (as in
	// the awssm client). Endpoint.ClientConfig never sets it, so the operator
	// registry cannot widen trust: production always uses the system roots.
	RootCAs *x509.CertPool
}

// Client is the hand-rolled receiver transport.
type Client struct {
	origin   string
	ackKey   webhookenvelope.PublicKey
	ackPQ    webhookenvelope.MLDSAPublicKey
	psk      webhookenvelope.PSK
	protocol int
	maxBytes int64
	http     *http.Client
}

var _ API = (*Client)(nil)

// NewClient builds the transport with the shared public-egress dialer.
func NewClient(cfg ClientConfig) (*Client, error) {
	return newClient(cfg, net.DefaultResolver, &net.Dialer{Timeout: cfg.Timeout}, cfg.RootCAs)
}

func newClient(cfg ClientConfig, resolver netpolicy.Resolver, dialer netpolicy.Dialer, roots *x509.CertPool) (*Client, error) {
	origin, err := CanonicalOrigin(cfg.Origin)
	if err != nil {
		return nil, err
	}
	if cfg.AckKey.String() == "" {
		return nil, errors.New("encrypted-webhook: a pinned acknowledgement key is required")
	}
	protocol := cfg.Protocol
	if protocol == 0 {
		protocol = 1
	}
	if protocol < 1 || protocol > 3 {
		return nil, fmt.Errorf("encrypted-webhook: unsupported protocol %d", protocol)
	}
	if (protocol >= 2) != (cfg.AckKeyMLDSA65.String() != "") {
		return nil, errors.New("encrypted-webhook: protocols 2 and 3 require, and protocol 1 refuses, the ML-DSA-65 acknowledgement key")
	}
	if (protocol == 3) != cfg.PSK.Valid() {
		return nil, errors.New("encrypted-webhook: protocol 3 requires, and earlier protocols refuse, a pre-shared key")
	}
	if cfg.Timeout <= 0 || cfg.Timeout > MaxTimeout || cfg.Timeout >= adapter.LeaseTime {
		return nil, fmt.Errorf("encrypted-webhook: timeout must be in (0, %s]", MaxTimeout)
	}
	if cfg.MaxResponseBytes <= 0 || cfg.MaxResponseBytes > MaxResponseBytes {
		return nil, fmt.Errorf("encrypted-webhook: max response bytes must be in (0, %d]", MaxResponseBytes)
	}
	if minimum := minResponseBytes(protocol); cfg.MaxResponseBytes < minimum {
		return nil, fmt.Errorf("encrypted-webhook: protocol %d needs max response bytes of at least %d", protocol, minimum)
	}
	publicDialer, err := netpolicy.NewPublicDialer(cfg.AllowedCIDRs, resolver, dialer)
	if err != nil {
		return nil, fmt.Errorf("encrypted-webhook: egress policy: %w", err)
	}
	transport := &http.Transport{
		Proxy:             nil,
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		DialContext:       publicDialer.DialContext,
		ForceAttemptHTTP2: true,
	}
	return &Client{
		origin: origin, ackKey: cfg.AckKey, ackPQ: cfg.AckKeyMLDSA65, psk: cfg.PSK, protocol: protocol, maxBytes: cfg.MaxResponseBytes,
		http: &http.Client{
			Transport: transport,
			Timeout:   cfg.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("encrypted-webhook: redirects are refused")
			},
		},
	}, nil
}

// Forget drops pooled connections when one outbox attempt ends.
func (c *Client) Forget() { c.http.CloseIdleConnections() }

// CanonicalOrigin accepts only a bare https origin: no userinfo, path, query,
// or fragment. The protocol path is fixed and appended by the client.
func CanonicalOrigin(raw string) (string, error) {
	return adapter.CanonicalOrigin(adapter.EncryptedWebhookProvider, raw)
}

// Deliver posts one envelope and verifies the answer. Classification:
//   - transport error, non-200, wrong media type, oversized or malformed
//     body: ErrNoAck (ambiguous, retry with the same idempotency key);
//   - well-formed ack that fails signature, key, digest, or idempotency
//     binding: adapter.ErrAckForged (terminal, attention);
//   - verified ack: returned, whatever its status.
func (c *Client) Deliver(ctx context.Context, d Delivery) (webhookenvelope.Ack, error) {
	op, contentType, ackType := operationRegistry["deliver"], webhookenvelope.ContentType, webhookenvelope.AckContentType
	switch c.protocol {
	case 2:
		op, contentType, ackType = operationRegistry["deliver.v2"], webhookenvelope.ContentTypeV2, webhookenvelope.AckContentTypeV2
	case 3:
		op, contentType, ackType = operationRegistry["deliver.v3"], webhookenvelope.ContentTypeV3, webhookenvelope.AckContentTypeV3
	}
	req, err := http.NewRequestWithContext(ctx, op.Method, c.origin+op.Path, bytes.NewReader(d.Body))
	if err != nil {
		return webhookenvelope.Ack{}, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", ackType)
	resp, err := c.http.Do(req)
	if err != nil {
		return webhookenvelope.Ack{}, fmt.Errorf("%w: %w", ErrNoAck, sanitizeTransport(err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		return webhookenvelope.Ack{}, fmt.Errorf("%w: body could not be read", ErrNoAck)
	}
	if int64(len(raw)) > c.maxBytes {
		return webhookenvelope.Ack{}, fmt.Errorf("%w: %w", ErrNoAck, ErrOversizedResponse)
	}
	if resp.StatusCode != http.StatusOK {
		return webhookenvelope.Ack{}, fmt.Errorf("%w: %w", ErrNoAck, &ResponseError{Status: resp.StatusCode})
	}
	if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || media != ackType {
		return webhookenvelope.Ack{}, fmt.Errorf("%w: unexpected media type", ErrNoAck)
	}
	var ack webhookenvelope.Ack
	switch c.protocol {
	case 3:
		ack, err = webhookenvelope.VerifyAckV3(raw, c.ackKey, c.ackPQ, c.psk, d.Digest, d.IdempotencyKey)
	case 2:
		ack, err = webhookenvelope.VerifyAckV2(raw, c.ackKey, c.ackPQ, d.Digest, d.IdempotencyKey)
	default:
		ack, err = webhookenvelope.VerifyAck(raw, c.ackKey, d.Digest, d.IdempotencyKey)
	}
	switch {
	case err == nil:
		return ack, nil
	case errors.Is(err, webhookenvelope.ErrSignature), errors.Is(err, webhookenvelope.ErrUnknownKey), errors.Is(err, webhookenvelope.ErrAckMismatch), errors.Is(err, webhookenvelope.ErrPSK):
		return webhookenvelope.Ack{}, fmt.Errorf("%w: %w", adapter.ErrAckForged, err)
	default:
		return webhookenvelope.Ack{}, fmt.Errorf("%w: malformed acknowledgement", ErrNoAck)
	}
}

// sanitizeTransport preserves typed error classification without formatting
// any receiver-controlled redirect, status-line or header text.
func sanitizeTransport(err error) error {
	return adapter.SafeTransportError(err)
}
