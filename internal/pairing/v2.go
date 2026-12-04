package pairing

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strconv"
	"strings"
	"time"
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

// V1Deadline is when live v1 connections are reported degraded: 180 days after
// the DEC-05 amendment of 2026-12-04.
var V1Deadline = time.Date(2027, time.June, 2, 0, 0, 0, 0, time.UTC)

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
func (s Session) ServerMAC(connectionID string) []byte {
	return sum(s.serverKey, append(append([]byte(nil), s.transcript...), encode(connectionID)...))
}

// Equal compares two MACs in constant time.
func Equal(a, b []byte) bool { return hmac.Equal(a, b) }

// Clear erases the derived secrets.
func (s Session) Clear() { clear(s.RequestKey); clear(s.TokenBody); clear(s.serverKey) }

// Derive runs the v2 key schedule for one TLS connection.
func Derive(code []byte, t Transcript, binding []byte) (Session, error) {
	if len(code) != CodeBytes || len(binding) != channelBindingBytes || t.InviteID == "" || t.Origin == "" || t.SPKIPin == "" || t.Capability == "" {
		return Session{}, ErrInvalidProof
	}
	var failed error
	key := func(info string) []byte {
		out, err := hkdf.Key(sha256.New, code, nil, Label+info, keyBytes)
		failed = errors.Join(failed, err)
		return out
	}
	clientKey := key("/client-confirm")
	defer clear(clientKey)
	s := Session{
		serverKey:  key("/server-confirm"),
		RequestKey: key("/request-proof\x00" + string(binding)),
		TokenBody:  key("/connection-token\x00" + string(binding)),
		transcript: encode(Label, t.InviteID, t.Origin, t.SPKIPin, t.Capability, string(binding)),
	}
	if failed != nil {
		return Session{}, failed
	}
	s.ClientMAC = sum(clientKey, s.transcript)
	return s, nil
}

// encode length-prefixes every field, so no two field lists share an encoding.
func encode(fields ...string) []byte {
	var out []byte
	for _, field := range fields {
		out = binary.BigEndian.AppendUint32(out, uint32(len(field)))
		out = append(out, field...)
	}
	return out
}

func sum(key, message []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(message)
	return mac.Sum(nil)
}

// RequestClaims describes one request to authenticate on one TLS connection.
// An empty JTI is drawn.
type RequestClaims struct {
	Method, URL, AccessToken, JTI string
	IssuedAt                      time.Time
	Binding                       []byte
}

func requestMAC(key, binding []byte, method, target, token, jti, issuedAt string) []byte {
	hash := sha256.Sum256([]byte(token))
	return sum(key, encode(requestLabel, method, target, string(hash[:]), jti, issuedAt, string(binding)))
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
	}
	issuedAt := strconv.FormatInt(claims.IssuedAt.Unix(), 10)
	mac := requestMAC(key, claims.Binding, claims.Method, target, claims.AccessToken, claims.JTI, issuedAt)
	proof := strings.Join([]string{requestProofPrefix, claims.JTI, issuedAt, base64.RawURLEncoding.EncodeToString(mac)}, ".")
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
	mac, err := base64.RawURLEncoding.Strict().DecodeString(parts[3])
	target, targetErr := proofTarget(expected.URL)
	if err != nil || targetErr != nil || !hmac.Equal(mac, requestMAC(key, binding, expected.Method, target, expected.AccessToken, parts[1], parts[2])) {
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
	return base64.RawURLEncoding.EncodeToString(sum(key, encode(responseLabel, jti, string(binding)))), nil
}

// VerifyResponseProof checks the remote's proof for the request raw, which the
// caller generated for this connection.
func VerifyResponseProof(response string, key, binding []byte, raw string) error {
	parts := strings.Split(raw, ".")
	if len(parts) != 4 || len(response) != base64.RawURLEncoding.EncodedLen(keyBytes) {
		return ErrInvalidProof
	}
	expected, err := ResponseProof(key, binding, parts[1])
	if err != nil || !hmac.Equal([]byte(response), []byte(expected)) {
		return ErrInvalidProof
	}
	return nil
}
