package webhookenvelope

// Protocol version 3 (docs/spec/encrypted-webhook.md section 12) is a separate
// outer layer over an unchanged protocol 2 message, keyed by a 256-bit
// receiver pre-shared key (PSK). The complete signed protocol 2 envelope is
// sealed with XChaCha20-Poly1305 under a per-message HKDF-SHA256 key, and the
// signed protocol 2 acknowledgement carries an HMAC-SHA256 under a separately
// derived key. Nothing inside age or protocol 2 changes. The PSK is the hedge
// for broken curves and lattices: without it a recorded request cannot be
// opened, and neither a request nor an acknowledgement can be forged.

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

const (
	// VersionV3 is the pre-shared key protocol version.
	VersionV3 = 3
	// SuiteV3 is the only version 3 suite: the PSK layer over the version 2 suite.
	SuiteV3 = "psk256-hkdf-sha256-xchacha20poly1305-hmac-sha256+mlkem768x25519+ed25519+mldsa65"
	// SyncPathV3, ContentTypeV3 and AckContentTypeV3 separate version 3 on the wire.
	SyncPathV3       = "/hikyo/v3/sync"
	ContentTypeV3    = "application/vnd.hikyo.sealed-envelope.v3+json"
	AckContentTypeV3 = "application/vnd.hikyo.sealed-ack.v3+json"

	// PSKSize is the exact pre-shared key length.
	PSKSize = 32
	// MaxPSKOverlap bounds how long a receiver may keep accepting a retiring
	// pre-shared key beside its successor.
	MaxPSKOverlap = 30 * 24 * time.Hour

	pskSaltSize = 32
	// MaxCiphertextBase64V3 is the encoded form of a sealed maximal version 2 envelope.
	MaxCiphertextBase64V3 = (MaxEnvelopeV2 + chacha20poly1305.Overhead + 2) / 3 * 4
	// MaxEnvelopeV3 bounds a version 3 request body: the sealed version 2
	// envelope plus 1 KiB for the outer members.
	MaxEnvelopeV3 = MaxCiphertextBase64V3 + 1<<10
	// MinResponseBytesV3 is the smallest acknowledgement bound a protocol 3
	// target may configure: the base64 of the largest version 2 acknowledgement
	// plus the outer members.
	MinResponseBytesV3 = 7168

	pskPrefix = "psk256:"

	fingerprintDomainV3 = "hikyo/sealed-webhook/fingerprint/v3"
	destinationDomainV3 = "hikyo/sealed-webhook/destination/v3"
	idempotencyDomainV3 = "hikyo/sealed-webhook/idempotency/v3"
	keyIDDomainV3       = "hikyo/sealed-webhook/key-id/v3"
	sealKeyDomainV3     = "hikyo/sealed-webhook/psk-seal-key/v3"
	sealAADDomainV3     = "hikyo/sealed-webhook/psk-seal-aad/v3"
	ackKeyDomainV3      = "hikyo/sealed-webhook/psk-ack-key/v3"
	ackMACDomainV3      = "hikyo/sealed-webhook/psk-ack-mac/v3"
)

// ErrPSK marks a message under a pre-shared key that is not accepted.
var ErrPSK = errors.New("webhookenvelope: message names a pre-shared key that is not accepted")

var pskIDSyntax = regexp.MustCompile(`^psk256-sha256:[0-9a-f]{64}$`)

// PSK is one parsed 256-bit pre-shared key. The bytes sit behind a pointer so
// that formatting a PSK, or a struct holding one, never prints them.
type PSK struct{ key *[PSKSize]byte }

// ParsePSK accepts exactly "psk256:" followed by 64 lowercase hex characters,
// with optional surrounding whitespace. Errors never repeat the input.
func ParsePSK(raw []byte) (PSK, error) {
	bad := errors.New("webhookenvelope: pre-shared key must be psk256: followed by exactly 64 lowercase hex characters")
	body, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), pskPrefix)
	if !ok || !hexKey.MatchString(body) {
		return PSK{}, bad
	}
	psk := PSK{key: new([PSKSize]byte)}
	if _, err := hex.Decode(psk.key[:], []byte(body)); err != nil {
		return PSK{}, bad
	}
	return psk, nil
}

// GeneratePSK returns a fresh pre-shared key in its text form.
func GeneratePSK() (string, error) {
	var key [PSKSize]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", err
	}
	return pskPrefix + hex.EncodeToString(key[:]), nil
}

// Valid reports whether the key was parsed.
func (p PSK) Valid() bool { return p.key != nil }

// ID is the public identifier of the pre-shared key.
func (p PSK) ID() string {
	if p.key == nil {
		return ""
	}
	sum := newLP(keyIDDomainV3).str("psk256").str(string(p.key[:])).sum()
	return "psk256-sha256:" + hex.EncodeToString(sum[:])
}

// derive is HKDF-SHA256 over the pre-shared key with a purpose label, the
// protocol version and the key id as info.
func (p PSK) derive(label string, salt []byte) ([]byte, error) {
	if p.key == nil {
		return nil, errors.New("webhookenvelope: a pre-shared key is required")
	}
	info := newLP(label).i64(VersionV3).str(p.ID())
	return hkdf.Key(sha256.New, p.key[:], salt, string(info), 32)
}

// FingerprintV3 is the value an instance admin verifies out of band before
// activating a version 3 target: FingerprintV2's inputs under the version 3
// label and suite. The pre-shared key is not an input, so it can rotate inside
// the receiver's overlap window without re-binding targets.
func FingerprintV3(origin, recipient string, ackEd PublicKey, ackPQ MLDSAPublicKey, generation int64) (string, error) {
	canonical, err := CanonicalHybridRecipient(recipient)
	if err != nil {
		return "", err
	}
	if !ackEd.valid() || !ackPQ.valid() {
		return "", errors.New("webhookenvelope: both acknowledgement keys are required")
	}
	if generation < 1 {
		return "", errors.New("webhookenvelope: generation must be positive")
	}
	hash := newLP(fingerprintDomainV3).str(origin).str(canonical).str(ackEd.String()).str(ackPQ.String()).str(SuiteV3).i64(generation).hexSum()
	return "swh3-psk256-mlkem768x25519-ed25519-mldsa65-sha256:" + hash, nil
}

// DestinationIDV3 is DestinationID under the version 3 label.
func DestinationIDV3(fingerprint, namespace string) int64 {
	return destinationID(destinationDomainV3, fingerprint, namespace)
}

// IdempotencyKeyV3 is IdempotencyKey under the version 3 label.
func IdempotencyKeyV3(p IdempotencyParts) string { return idempotencyKey(idempotencyDomainV3, p) }

// EnvelopeV3 is the wire form of one version 3 request. TargetID names the
// destination and InstanceID the sender; both are authenticated by the PSK
// layer and must match the sealed version 2 envelope.
type EnvelopeV3 struct {
	V          int    `json:"v"`
	Suite      string `json:"suite"`
	PSKID      string `json:"psk_id"`
	TargetID   string `json:"target_id"`
	InstanceID string `json:"instance_id"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

func sealAADV3(e *EnvelopeV3) []byte {
	return newLP(sealAADDomainV3).i64(int64(e.V)).str(e.Suite).str(e.PSKID).str(e.TargetID).str(e.InstanceID)
}

var envelopeV3 = &shape{fields: map[string]*shape{
	"v": scalar, "suite": scalar, "psk_id": scalar, "target_id": scalar, "instance_id": scalar,
	"salt": scalar, "nonce": scalar, "ciphertext": scalar,
}}

// ParseEnvelopeV3 decodes and validates the outer layer's structure. It
// authenticates nothing; OpenerV3.Open does.
func ParseEnvelopeV3(body []byte) (EnvelopeV3, error) {
	if len(body) > MaxEnvelopeV3 {
		return EnvelopeV3{}, ErrTooLarge
	}
	var e EnvelopeV3
	if err := checkShape(body, envelopeV3); err != nil {
		return EnvelopeV3{}, err
	}
	if err := strictDecode(body, &e); err != nil {
		return EnvelopeV3{}, err
	}
	if e.V != VersionV3 || e.Suite != SuiteV3 {
		return EnvelopeV3{}, fmt.Errorf("%w: unsupported version or suite", ErrMalformed)
	}
	if !pskIDSyntax.MatchString(e.PSKID) || !ValidID(e.TargetID) || !ValidID(e.InstanceID) {
		return EnvelopeV3{}, fmt.Errorf("%w: invalid outer fields", ErrMalformed)
	}
	if len(e.Salt) != base64.StdEncoding.EncodedLen(pskSaltSize) || len(e.Nonce) != base64.StdEncoding.EncodedLen(chacha20poly1305.NonceSizeX) ||
		len(e.Ciphertext) == 0 || len(e.Ciphertext) > MaxCiphertextBase64V3 {
		return EnvelopeV3{}, fmt.Errorf("%w: salt, nonce or ciphertext size", ErrMalformed)
	}
	return e, nil
}

// SealerV3 builds version 3 requests for one target.
type SealerV3 struct {
	inner *SealerV2
	psk   PSK
}

// NewSealerV3 pins the protocol 2 material and the pre-shared key.
func NewSealerV3(recipient string, psk PSK, signer *SignerV2) (*SealerV3, error) {
	if !psk.Valid() {
		return nil, errors.New("webhookenvelope: protocol 3 needs a pre-shared key")
	}
	inner, err := NewSealerV2(recipient, signer)
	if err != nil {
		return nil, err
	}
	return &SealerV3{inner: inner, psk: psk}, nil
}

// Seal builds the signed version 2 envelope and seals it whole under a key
// derived from the pre-shared key and a fresh salt.
func (s *SealerV3) Seal(d Draft) (Sealed, error) {
	inner, err := s.inner.Seal(d)
	if err != nil {
		return Sealed{}, err
	}
	salt, nonce := make([]byte, pskSaltSize), make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(salt); err != nil {
		return Sealed{}, err
	}
	if _, err := rand.Read(nonce); err != nil {
		return Sealed{}, err
	}
	e := EnvelopeV3{
		V: VersionV3, Suite: SuiteV3, PSKID: s.psk.ID(), TargetID: d.TargetID, InstanceID: d.InstanceID,
		Salt: base64.StdEncoding.EncodeToString(salt), Nonce: base64.StdEncoding.EncodeToString(nonce),
	}
	key, err := s.psk.derive(sealKeyDomainV3, salt)
	if err != nil {
		return Sealed{}, err
	}
	defer clear(key)
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return Sealed{}, err
	}
	e.Ciphertext = base64.StdEncoding.EncodeToString(aead.Seal(nil, nonce, inner.Body, sealAADV3(&e)))
	body, err := json.Marshal(e, jsonwire.Stable)
	if err != nil {
		return Sealed{}, err
	}
	if len(body) > MaxEnvelopeV3 {
		return Sealed{}, ErrTooLarge
	}
	return Sealed{Body: body, Digest: Digest(body), IdempotencyKey: inner.IdempotencyKey}, nil
}

// PinnedPSK is a pre-shared key a receiver accepts. NotAfter retires it.
type PinnedPSK struct {
	PSK      PSK
	NotAfter time.Time
}

// OpenerV3 removes the PSK layer and then opens the version 2 envelope.
type OpenerV3 struct {
	inner *OpenerV2
	keys  map[string]PinnedPSK
}

// NewOpenerV3 pins the protocol 2 material and one pre-shared key, or two
// during a rotation: then exactly one of them carries a NotAfter, no further
// than MaxPSKOverlap after now.
func NewOpenerV3(identity string, keys []PinnedPSK, senders []PinnedSenderV2, now time.Time) (*OpenerV3, error) {
	if len(keys) < 1 || len(keys) > 2 {
		return nil, errors.New("webhookenvelope: protocol 3 needs one pre-shared key, or two during a rotation")
	}
	pinned := make(map[string]PinnedPSK, len(keys))
	retiring := 0
	for _, k := range keys {
		if !k.PSK.Valid() {
			return nil, errors.New("webhookenvelope: protocol 3 needs a pre-shared key")
		}
		if !k.NotAfter.IsZero() {
			retiring++
			if k.NotAfter.After(now.Add(MaxPSKOverlap)) {
				return nil, fmt.Errorf("webhookenvelope: a retiring pre-shared key may be accepted for at most %s", MaxPSKOverlap)
			}
		}
		pinned[k.PSK.ID()] = k
	}
	if len(pinned) != len(keys) {
		return nil, errors.New("webhookenvelope: the same pre-shared key is pinned twice")
	}
	if len(keys) == 2 && retiring != 1 {
		return nil, errors.New("webhookenvelope: of two pre-shared keys exactly one, the retiring one, needs a not_after")
	}
	inner, err := NewOpenerV2(identity, senders)
	if err != nil {
		return nil, err
	}
	return &OpenerV3{inner: inner, keys: pinned}, nil
}

// Open authenticates and decrypts the PSK layer before any inner byte is
// parsed, then applies every version 2 check. The returned Envelope has V 3 and
// Digest is that of the version 3 request body.
func (o *OpenerV3) Open(body []byte, now time.Time) (Opened, error) {
	e, err := ParseEnvelopeV3(body)
	if err != nil {
		return Opened{}, err
	}
	pinned, ok := o.keys[e.PSKID]
	if !ok || (!pinned.NotAfter.IsZero() && now.After(pinned.NotAfter)) {
		return Opened{}, ErrPSK
	}
	salt, ok1 := decodeExact(e.Salt, pskSaltSize)
	nonce, ok2 := decodeExact(e.Nonce, chacha20poly1305.NonceSizeX)
	ct, err := base64.StdEncoding.Strict().DecodeString(e.Ciphertext)
	if !ok1 || !ok2 || err != nil || strings.ContainsAny(e.Salt+e.Nonce+e.Ciphertext, "\r\n") {
		return Opened{}, fmt.Errorf("%w: salt, nonce or ciphertext encoding", ErrMalformed)
	}
	key, err := pinned.PSK.derive(sealKeyDomainV3, salt)
	if err != nil {
		return Opened{}, err
	}
	defer clear(key)
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return Opened{}, err
	}
	inner, err := aead.Open(nil, nonce, ct, sealAADV3(&e))
	if err != nil {
		return Opened{}, fmt.Errorf("%w: pre-shared key layer", ErrPayload)
	}
	opened, err := o.inner.Open(inner, now)
	if err != nil {
		return Opened{}, err
	}
	if opened.Envelope.TargetID != e.TargetID || opened.Envelope.InstanceID != e.InstanceID {
		return Opened{}, fmt.Errorf("%w: outer and inner identities differ", ErrPayload)
	}
	opened.Envelope.V, opened.Digest, opened.PSKID = VersionV3, Digest(body), e.PSKID
	return opened, nil
}

// AckV3 is the wire form of a version 3 acknowledgement: the signed version 2
// acknowledgement, whose envelope digest is that of the version 3 request, and
// a MAC over those exact bytes.
type AckV3 struct {
	V     int    `json:"v"`
	Suite string `json:"suite"`
	PSKID string `json:"psk_id"`
	Ack   string `json:"ack"`
	MAC   string `json:"mac"`
}

var ackV3 = &shape{fields: map[string]*shape{"v": scalar, "suite": scalar, "psk_id": scalar, "ack": scalar, "mac": scalar}}

func ackMACV3(psk PSK, pskID string, inner []byte) ([]byte, error) {
	key, err := psk.derive(ackKeyDomainV3, nil)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	mac := hmac.New(sha256.New, key)
	mac.Write(newLP(ackMACDomainV3).i64(VersionV3).str(SuiteV3).str(pskID).str(string(inner)))
	return mac.Sum(nil), nil
}

func wrapAckV3(psk PSK, inner []byte) ([]byte, error) {
	mac, err := ackMACV3(psk, psk.ID(), inner)
	if err != nil {
		return nil, err
	}
	return json.Marshal(AckV3{
		V: VersionV3, Suite: SuiteV3, PSKID: psk.ID(),
		Ack: base64.StdEncoding.EncodeToString(inner), MAC: base64.StdEncoding.EncodeToString(mac),
	}, jsonwire.Stable)
}

// SignAck signs the acknowledgement of an opened version 3 request with both
// keys and adds the MAC under the pre-shared key that request used.
func (o *OpenerV3) SignAck(s *SignerV2, opened Opened, status AckStatus, reason string) ([]byte, error) {
	pinned, ok := o.keys[opened.PSKID]
	if !ok {
		return nil, ErrPSK
	}
	inner, err := s.SignAck(opened.Digest, opened.Envelope.IdempotencyKey, status, reason)
	if err != nil {
		return nil, err
	}
	return wrapAckV3(pinned.PSK, inner)
}

// VerifyAckV3 accepts an acknowledgement only when its MAC verifies under the
// pre-shared key of the request, checked in constant time before the inner
// bytes are parsed, and the inner acknowledgement passes VerifyAckV2.
func VerifyAckV3(body []byte, ackEd PublicKey, ackPQ MLDSAPublicKey, psk PSK, digest, idempotencyKey string) (Ack, error) {
	if !psk.Valid() {
		return Ack{}, ErrPSK
	}
	if len(body) > MaxAck {
		return Ack{}, ErrTooLarge
	}
	var a AckV3
	if err := checkShape(body, ackV3); err != nil {
		return Ack{}, err
	}
	if err := strictDecode(body, &a); err != nil {
		return Ack{}, err
	}
	if a.V != VersionV3 || a.Suite != SuiteV3 || !pskIDSyntax.MatchString(a.PSKID) {
		return Ack{}, fmt.Errorf("%w: unsupported ack version, suite or key id", ErrMalformed)
	}
	if a.PSKID != psk.ID() {
		return Ack{}, ErrPSK
	}
	mac, ok := decodeExact(a.MAC, sha256.Size)
	inner, err := base64.StdEncoding.Strict().DecodeString(a.Ack)
	if !ok || err != nil || len(inner) == 0 {
		return Ack{}, fmt.Errorf("%w: ack or mac encoding", ErrMalformed)
	}
	want, err := ackMACV3(psk, a.PSKID, inner)
	if err != nil {
		return Ack{}, err
	}
	if !hmac.Equal(mac, want) {
		return Ack{}, ErrSignature
	}
	ack, err := VerifyAckV2(inner, ackEd, ackPQ, digest, idempotencyKey)
	if err != nil {
		return Ack{}, err
	}
	ack.V = VersionV3
	return ack, nil
}
