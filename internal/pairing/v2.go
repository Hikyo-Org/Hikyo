package pairing

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
)

// Label is the DEC-07 domain-separation label of pairing protocol v2.
const Label = "hikyo.pairing.v2/hkdf-sha256/hmac-sha256"

const (
	keyBytes = sha256.Size
	// ChannelBindingLabel and an empty context are RFC 9266 tls-exporter.
	channelBindingLabel = "EXPORTER-Channel-Binding"
	channelBindingBytes = 32

	requestProofPrefix = "v2"
	jtiBytes           = 24
	// MaxRequestProofBytes bounds a v2 request proof, far below MaxProofBytes.
	MaxRequestProofBytes = 128
	// ResponseProofField is the directory listing member that carries the
	// remote's proof on an authenticated answer.
	ResponseProofField = "pairing_proof"
	// Distinct direction labels: neither proof can be reflected as the other.
	requestLabel  = Label + "/request"
	responseLabel = Label + "/response"
)

// ErrChannel refuses any connection that cannot carry the v2 channel binding.
var ErrChannel = errors.New("pairing: connection is not strict hybrid TLS")

// shortcut: both dates are fixed in source; move V1Deadline when the first
// release containing v2 ships and E01Expiry when E-01 is renewed.
var (
	// V1Deadline is the DEC-05 (amended) limit for v1 connections: 180 days from
	// the first release containing v2. No such release exists yet, so it counts
	// from 2026-12-04, which can only be early.
	V1Deadline = time.Date(2027, time.June, 2, 0, 0, 0, 0, time.UTC)
	// E01Expiry is when exception E-01, which covers v1 connections, lapses.
	E01Expiry = time.Date(2027, time.May, 3, 0, 0, 0, 0, time.UTC)
)

// V1DegradedFrom is when live v1 connections are reported degraded: the earlier
// of the DEC-05 limit and the E-01 expiry.
func V1DegradedFrom() time.Time {
	if E01Expiry.Before(V1Deadline) {
		return E01Expiry
	}
	return V1Deadline
}

// ChannelBinding exports the RFC 9266 value of a completed handshake. It refuses
// anything but TLS 1.3 with the hybrid group, so both ends enforce the strict
// profile on the connection that is actually being authenticated.
func ChannelBinding(state *tls.ConnectionState) ([]byte, error) {
	if state == nil || !state.HandshakeComplete || state.Version != tls.VersionTLS13 || state.CurveID != tls.X25519MLKEM768 {
		return nil, ErrChannel
	}
	binding, err := state.ExportKeyingMaterial(channelBindingLabel, nil, channelBindingBytes)
	if err != nil {
		return nil, ErrChannel
	}
	return binding, nil
}

// Transcript names everything both sides must agree on before the channel value.
type Transcript struct{ InviteID, Origin, SPKIPin, Capability string }

// Session holds the values one redemption derives. RequestKey and TokenBody are
// derived independently by both sides and never transmitted.
type Session struct {
	ClientMAC  []byte
	RequestKey []byte
	TokenBody  []byte
	serverKey  []byte
	transcript []byte
}

// ServerMAC is the remote's key confirmation over the transcript and its answer.
func (s Session) ServerMAC(connectionID string) ([]byte, error) {
	id, err := encode(connectionID)
	if err != nil {
		return nil, err
	}
	return crypto.HMACSHA256(s.serverKey, append(bytes.Clone(s.transcript), id...)), nil
}

// Equal compares two MACs in constant time.
func Equal(a, b []byte) bool { return crypto.EqualMAC(a, b) }

// Clear erases the derived secrets.
func (s Session) Clear() { clear(s.RequestKey); clear(s.TokenBody); clear(s.serverKey) }

// Derive runs the v2 key schedule for one TLS connection.
func Derive(code []byte, t Transcript, binding []byte) (Session, error) {
	if len(code) != CodeBytes || len(binding) != channelBindingBytes || t.InviteID == "" || t.Origin == "" || t.SPKIPin == "" || t.Capability == "" {
		return Session{}, ErrInvalidProof
	}
	var failed, err error
	key := func(info string) []byte {
		out, err := crypto.HKDFSHA256(code, Label+info)
		failed = errors.Join(failed, err)
		return out
	}
	clientKey := key("/client-confirm")
	defer clear(clientKey)
	s := Session{
		serverKey:  key("/server-confirm"),
		RequestKey: key("/request-proof\x00" + string(binding)),
		TokenBody:  key("/connection-token\x00" + string(binding)),
	}
	s.transcript, err = encode(Label, t.InviteID, t.Origin, t.SPKIPin, t.Capability, string(binding))
	if failed = errors.Join(failed, err); failed != nil {
		return Session{}, failed
	}
	s.ClientMAC = crypto.HMACSHA256(clientKey, s.transcript)
	return s, nil
}

// encode length-prefixes every field, so no two field lists share an encoding.
func encode(fields ...string) ([]byte, error) {
	var out []byte
	for _, field := range fields {
		size := uint64(len(field))
		if size > math.MaxUint32 {
			return nil, ErrInvalidProof
		}
		out = binary.BigEndian.AppendUint32(out, uint32(size))
		out = append(out, field...)
	}
	return out, nil
}

// mac is HMAC-SHA256 over the length-prefixed fields.
func mac(key []byte, fields ...string) ([]byte, error) {
	message, err := encode(fields...)
	if err != nil {
		return nil, err
	}
	return crypto.HMACSHA256(key, message), nil
}

// RequestClaims describes one request to authenticate on one TLS connection.
// An empty JTI is drawn.
type RequestClaims struct {
	Method, URL, AccessToken, JTI string
	IssuedAt                      time.Time
	Binding                       []byte
}

func requestMAC(key, binding []byte, method, target, token, jti, issuedAt string) ([]byte, error) {
	hash := sha256.Sum256([]byte(token))
	return mac(key, requestLabel, method, target, string(hash[:]), jti, issuedAt, string(binding))
}

// GenerateRequestProof authenticates one request with the pairing-derived key
// over the tls-exporter value of the connection that will carry it.
func GenerateRequestProof(key []byte, claims RequestClaims) (string, error) {
	target, err := proofTarget(claims.URL)
	if err != nil || len(key) != keyBytes || len(claims.Binding) != channelBindingBytes || claims.Method == "" || claims.AccessToken == "" || claims.IssuedAt.IsZero() {
		return "", ErrInvalidProof
	}
	if claims.JTI == "" {
		value := make([]byte, jtiBytes)
		if _, err := rand.Read(value); err != nil {
			return "", err
		}
		claims.JTI = base64.RawURLEncoding.EncodeToString(value)
	} else if jti, err := base64.RawURLEncoding.Strict().DecodeString(claims.JTI); err != nil || len(jti) != jtiBytes {
		return "", ErrInvalidProof
	}
	issuedAt := strconv.FormatInt(claims.IssuedAt.Unix(), 10)
	tag, err := requestMAC(key, claims.Binding, claims.Method, target, claims.AccessToken, claims.JTI, issuedAt)
	if err != nil {
		return "", err
	}
	proof := strings.Join([]string{requestProofPrefix, claims.JTI, issuedAt, base64.RawURLEncoding.EncodeToString(tag)}, ".")
	if len(proof) > MaxRequestProofBytes {
		return "", ErrInvalidProof
	}
	return proof, nil
}

// VerifyRequestProof applies the same age and skew bounds as VerifyDPoP. binding
// is the verifier's own exporter value. The caller must atomically consume the
// JTI before granting authority; this stateless verifier alone does not prevent
// replay.
func VerifyRequestProof(raw string, key, binding []byte, expected DPoPExpectation) (VerifiedDPoP, error) {
	fail := func() (VerifiedDPoP, error) { return VerifiedDPoP{}, ErrInvalidProof }
	if len(raw) > MaxRequestProofBytes || len(key) != keyBytes || len(binding) != channelBindingBytes || expected.Method == "" || expected.AccessToken == "" || expected.Now.IsZero() {
		return fail()
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 4 || parts[0] != requestProofPrefix {
		return fail()
	}
	jti, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil || len(jti) != jtiBytes {
		return fail()
	}
	seconds, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || strconv.FormatInt(seconds, 10) != parts[2] {
		return fail()
	}
	tag, err := base64.RawURLEncoding.Strict().DecodeString(parts[3])
	target, targetErr := proofTarget(expected.URL)
	if err != nil || targetErr != nil {
		return fail()
	}
	want, err := requestMAC(key, binding, expected.Method, target, expected.AccessToken, parts[1], parts[2])
	if err != nil || !crypto.EqualMAC(tag, want) {
		return fail()
	}
	issuedAt := time.Unix(seconds, 0)
	if issuedAt.After(expected.Now.Add(MaxFutureSkew)) || issuedAt.Before(expected.Now.Add(-MaxProofAge)) {
		return fail()
	}
	return VerifiedDPoP{JTI: parts[1], IssuedAt: issuedAt}, nil
}

// ResponseProof is the remote's answer to one verified request: it holds the
// pairing key and sits at the far end of this very TLS connection.
func ResponseProof(key, binding []byte, jti string) (string, error) {
	if len(key) != keyBytes || len(binding) != channelBindingBytes || jti == "" {
		return "", ErrInvalidProof
	}
	tag, err := mac(key, responseLabel, jti, string(binding))
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(tag), nil
}

// VerifyResponseProof checks the remote's proof for the request raw, which the
// caller generated for this connection.
func VerifyResponseProof(response string, key, binding []byte, raw string) error {
	parts := strings.Split(raw, ".")
	if len(parts) != 4 || len(response) != base64.RawURLEncoding.EncodedLen(keyBytes) {
		return ErrInvalidProof
	}
	expected, err := ResponseProof(key, binding, parts[1])
	if err != nil || !crypto.EqualMAC([]byte(response), []byte(expected)) {
		return ErrInvalidProof
	}
	return nil
}
