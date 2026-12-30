package encryptedwebhook

import (
	"crypto/x509"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
	"github.com/Hikyo-Org/hikyo/internal/federationhttp"
)

// EndpointConfig is one instance-admin configured receiver. It is never
// tenant-supplied: tenants may only bind an adapter to an existing origin.
type EndpointConfig struct {
	ID                   string
	InstanceID           string
	Origin               string
	RecipientKey         string
	AckKey               string
	Generation           int64
	Timeout              time.Duration
	MaxResponseBytes     int64
	ConfirmedFingerprint string
	// Signer is the Ed25519 envelope signing key. Protocol 2 also requires
	// SignerPQ (ML-DSA-65) and AckKeyMLDSA65; both signatures are always
	// required and there is no single-algorithm version 2 target.
	Signer        *webhookenvelope.Signer
	SignerPQ      *webhookenvelope.MLDSASigner
	AckKeyMLDSA65 string
	// Protocol is 0 or 1 for the version 1 protocol, 2, or 3.
	Protocol int
	// PreSharedKey is the protocol 3 receiver pre-shared key in its text form,
	// required exactly for protocol 3.
	PreSharedKey []byte
	// CABundlePEM replaces the system roots for this endpoint. Empty keeps them.
	CABundlePEM string
}

// sealer is the version-specific half of an endpoint.
type sealer interface {
	Seal(webhookenvelope.Draft) (webhookenvelope.Sealed, error)
}

// Endpoint is an activated receiver: its origin, keys, and generation were
// confirmed by an instance admin typing the independently verified
// fingerprint. Trust-on-first-use is refused.
type Endpoint struct {
	id          string
	instanceID  string
	origin      string
	ackKey      webhookenvelope.PublicKey
	generation  int64
	timeout     time.Duration
	maxResponse int64
	fingerprint string
	sealer      sealer
	protocol    int
	ackPQ       webhookenvelope.MLDSAPublicKey
	psk         webhookenvelope.PSK
	roots       *x509.CertPool
}

// ErrFingerprintUnconfirmed refuses activation without an exact match.
var ErrFingerprintUnconfirmed = errors.New("encrypted-webhook: endpoint fingerprint was not confirmed; verify it out of band and set the confirmed fingerprint")

// NewEndpoint validates and activates one receiver.
func NewEndpoint(cfg EndpointConfig) (*Endpoint, error) {
	if !webhookenvelope.ValidID(cfg.ID) || !webhookenvelope.ValidID(cfg.InstanceID) {
		return nil, errors.New("encrypted-webhook: endpoint and instance ids must match [a-z0-9][a-z0-9._-]{0,62}")
	}
	protocol := cfg.Protocol
	if protocol == 0 {
		protocol = 1
	}
	if protocol < 1 || protocol > 3 {
		return nil, fmt.Errorf("encrypted-webhook: endpoint %s: unsupported protocol %d", cfg.ID, protocol)
	}
	origin, err := CanonicalOrigin(cfg.Origin)
	if err != nil {
		return nil, fmt.Errorf("endpoint %s: %w", cfg.ID, err)
	}
	if origin != cfg.Origin {
		return nil, fmt.Errorf("encrypted-webhook: endpoint %s: origin must be written canonically as %s", cfg.ID, origin)
	}
	ackKey, err := webhookenvelope.ParsePublicKey(cfg.AckKey)
	if err != nil {
		return nil, fmt.Errorf("endpoint %s: ack key: %w", cfg.ID, err)
	}
	if cfg.Timeout <= 0 || cfg.Timeout > MaxTimeout {
		return nil, fmt.Errorf("encrypted-webhook: endpoint %s: timeout must be in (0, %s]", cfg.ID, MaxTimeout)
	}
	if cfg.MaxResponseBytes <= 0 || cfg.MaxResponseBytes > MaxResponseBytes {
		return nil, fmt.Errorf("encrypted-webhook: endpoint %s: max response bytes must be in (0, %d]", cfg.ID, MaxResponseBytes)
	}
	if cfg.Signer == nil {
		return nil, errors.New("encrypted-webhook: an instance signing key is required")
	}
	e := &Endpoint{
		id: cfg.ID, instanceID: cfg.InstanceID, origin: origin, ackKey: ackKey, generation: cfg.Generation,
		timeout: cfg.Timeout, maxResponse: cfg.MaxResponseBytes, protocol: protocol,
	}
	if protocol != 3 && len(cfg.PreSharedKey) != 0 {
		return nil, fmt.Errorf("encrypted-webhook: endpoint %s: a pre-shared key needs protocol 3", cfg.ID)
	}
	switch protocol {
	case 1:
		// Version 2 material on a version 1 target would be silently ignored:
		// refuse instead, so a typo cannot leave a target classical.
		if cfg.SignerPQ != nil || cfg.AckKeyMLDSA65 != "" {
			return nil, fmt.Errorf("encrypted-webhook: endpoint %s: ML-DSA material needs protocol 2", cfg.ID)
		}
		if e.fingerprint, err = webhookenvelope.Fingerprint(origin, cfg.RecipientKey, ackKey.String(), cfg.Generation); err != nil {
			return nil, fmt.Errorf("endpoint %s: %w", cfg.ID, err)
		}
	case 2, 3:
		if minimum := minResponseBytes(protocol); cfg.MaxResponseBytes < minimum {
			return nil, fmt.Errorf("encrypted-webhook: endpoint %s: a protocol %d acknowledgement is about 5 KB, so max response bytes must be at least %d", cfg.ID, protocol, minimum)
		}
		if e.ackPQ, err = webhookenvelope.ParseMLDSAPublicKey(cfg.AckKeyMLDSA65); err != nil {
			return nil, fmt.Errorf("endpoint %s: ack key (ML-DSA-65): %w", cfg.ID, err)
		}
		if protocol == 2 {
			e.fingerprint, err = webhookenvelope.FingerprintV2(origin, cfg.RecipientKey, ackKey, e.ackPQ, cfg.Generation)
		} else {
			if e.psk, err = webhookenvelope.ParsePSK(cfg.PreSharedKey); err != nil {
				return nil, fmt.Errorf("endpoint %s: %w", cfg.ID, err)
			}
			e.fingerprint, err = webhookenvelope.FingerprintV3(origin, cfg.RecipientKey, ackKey, e.ackPQ, cfg.Generation)
		}
		if err != nil {
			return nil, fmt.Errorf("endpoint %s: %w", cfg.ID, err)
		}
	}
	if strings.TrimSpace(cfg.ConfirmedFingerprint) != e.fingerprint {
		return nil, fmt.Errorf("%w (endpoint %s)", ErrFingerprintUnconfirmed, cfg.ID)
	}
	if cfg.CABundlePEM != "" {
		if e.roots, err = federationhttp.ParseCABundle(cfg.CABundlePEM); err != nil {
			return nil, fmt.Errorf("encrypted-webhook: endpoint %s: ca_bundle_file must contain only PEM CA certificates (maximum 64 KiB)", cfg.ID)
		}
	}
	var signer *webhookenvelope.SignerV2
	switch protocol {
	case 1:
		e.sealer, err = webhookenvelope.NewSealer(cfg.RecipientKey, cfg.Signer)
	case 2:
		if signer, err = webhookenvelope.NewSignerV2(cfg.Signer, cfg.SignerPQ); err == nil {
			e.sealer, err = webhookenvelope.NewSealerV2(cfg.RecipientKey, signer)
		}
	case 3:
		if signer, err = webhookenvelope.NewSignerV2(cfg.Signer, cfg.SignerPQ); err == nil {
			e.sealer, err = webhookenvelope.NewSealerV3(cfg.RecipientKey, e.psk, signer)
		}
	}
	if err != nil {
		return nil, err
	}
	return e, nil
}

// Protocol is the wire protocol version this endpoint speaks, 1, 2 or 3.
func (e *Endpoint) Protocol() int { return e.protocol }

// ConnectionVersion is reported by TestConnection for this endpoint.
func (e *Endpoint) ConnectionVersion() string {
	if e.protocol == 1 {
		return ConnectionVersion
	}
	return "sealed-webhook/v" + strconv.Itoa(e.protocol)
}

// DestinationID is the ledger destination identity of a namespace under this
// endpoint's fingerprint and protocol.
func (e *Endpoint) DestinationID(namespace string) int64 {
	switch e.protocol {
	case 3:
		return webhookenvelope.DestinationIDV3(e.fingerprint, namespace)
	case 2:
		return webhookenvelope.DestinationIDV2(e.fingerprint, namespace)
	}
	return webhookenvelope.DestinationID(e.fingerprint, namespace)
}

func (e *Endpoint) idempotencyKey(p webhookenvelope.IdempotencyParts) string {
	switch e.protocol {
	case 3:
		return webhookenvelope.IdempotencyKeyV3(p)
	case 2:
		return webhookenvelope.IdempotencyKeyV2(p)
	}
	return webhookenvelope.IdempotencyKey(p)
}

func minResponseBytes(protocol int) int64 {
	switch protocol {
	case 3:
		return webhookenvelope.MinResponseBytesV3
	case 2:
		return webhookenvelope.MinResponseBytesV2
	}
	return 1
}

// Origin is the canonical configured origin.
func (e *Endpoint) Origin() string { return e.origin }

// ID is the instance-admin endpoint identity.
func (e *Endpoint) ID() string { return e.id }

// Fingerprint is the confirmed trust-boundary fingerprint.
func (e *Endpoint) Fingerprint() string { return e.fingerprint }

// ClientConfig derives the transport configuration.
func (e *Endpoint) ClientConfig() ClientConfig {
	return ClientConfig{Origin: e.origin, AckKey: e.ackKey, AckKeyMLDSA65: e.ackPQ, PSK: e.psk, Protocol: e.protocol, Timeout: e.timeout, MaxResponseBytes: e.maxResponse, RootCAs: e.roots}
}
