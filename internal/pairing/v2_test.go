package pairing

import (
	"bytes"
	"crypto/tls"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
)

func TestCodeRoundTripAndRefusals(t *testing.T) {
	code, err := NewCode()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := ParseCode(code)
	if err != nil || len(secret) != CodeBytes {
		t.Fatalf("parse generated code: %v", err)
	}
	if again, err := ParseCode(" " + strings.ToLower(strings.ReplaceAll(code, "-", " "))); err != nil || !bytes.Equal(again, secret) {
		t.Fatalf("human variations changed the code: %v", err)
	}
	typo := "0"
	if code[0] == '0' {
		typo = "1"
	}
	for name, input := range map[string]string{
		"empty": "", "chosen": "correct horse", "short": code[:len(code)-1], "long": code + "0",
		"typo": typo + code[1:], "oversized": code + strings.Repeat(" ", MaxCodeInput),
	} {
		if _, err := ParseCode(input); err == nil {
			t.Fatalf("%s code accepted", name)
		}
	}
}

func TestDeriveBindsCodeTranscriptAndChannel(t *testing.T) {
	code, binding := bytes.Repeat([]byte{1}, CodeBytes), bytes.Repeat([]byte{2}, 32)
	transcript := Transcript{InviteID: "pin_1", Origin: "https://a.example", SPKIPin: "pin", Capability: "cap"}
	base, err := Derive(code, transcript, binding)
	if err != nil {
		t.Fatal(err)
	}
	same, err := Derive(code, transcript, binding)
	if err != nil || !Equal(base.ClientMAC, same.ClientMAC) || !Equal(base.RequestKey, same.RequestKey) || !Equal(base.TokenBody, same.TokenBody) {
		t.Fatal("two sides derived different values")
	}
	// Direction and purpose are separated.
	for _, other := range [][]byte{serverMAC(t, base, ""), base.RequestKey, base.TokenBody} {
		if Equal(base.ClientMAC, other) {
			t.Fatal("derived values collide")
		}
	}
	changed := map[string]func() (Session, error){
		"code":    func() (Session, error) { return Derive(bytes.Repeat([]byte{3}, CodeBytes), transcript, binding) },
		"channel": func() (Session, error) { return Derive(code, transcript, bytes.Repeat([]byte{3}, 32)) },
		"origin": func() (Session, error) {
			changed := transcript
			changed.Origin = "https://b.example"
			return Derive(code, changed, binding)
		},
		"field-boundary": func() (Session, error) {
			changed := transcript
			changed.SPKIPin, changed.Capability = "pinc", "ap"
			return Derive(code, changed, binding)
		},
	}
	for name, derive := range changed {
		got, err := derive()
		if err != nil || Equal(got.ClientMAC, base.ClientMAC) || Equal(serverMAC(t, got, "icn"), serverMAC(t, base, "icn")) {
			t.Fatalf("%s is not bound: %v", name, err)
		}
	}
	for name, args := range map[string][2][]byte{"short-code": {code[1:], binding}, "no-channel": {code, nil}} {
		if _, err := Derive(args[0], transcript, args[1]); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestRequestAndResponseProofs(t *testing.T) {
	key, binding, other := bytes.Repeat([]byte{4}, 32), bytes.Repeat([]byte{5}, 32), bytes.Repeat([]byte{6}, 32)
	now := time.Unix(1_800_000_000, 0)
	claims := RequestClaims{Method: "GET", URL: "https://a.example/api/v1/instance/directory", AccessToken: "token", IssuedAt: now, Binding: binding}
	proof, err := GenerateRequestProof(key, claims)
	if err != nil || len(proof) > MaxRequestProofBytes {
		t.Fatalf("generate: %v", err)
	}
	expected := DPoPExpectation{Method: claims.Method, URL: claims.URL, AccessToken: claims.AccessToken, Now: now}
	if _, err := VerifyRequestProof(proof, key, binding, expected); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		proof   string
		key     []byte
		binding []byte
		change  func(*DPoPExpectation)
	}{
		"key":       {proof, other, binding, func(*DPoPExpectation) {}},
		"channel":   {proof, key, other, func(*DPoPExpectation) {}},
		"method":    {proof, key, binding, func(e *DPoPExpectation) { e.Method = "POST" }},
		"url":       {proof, key, binding, func(e *DPoPExpectation) { e.URL += "x" }},
		"token":     {proof, key, binding, func(e *DPoPExpectation) { e.AccessToken = "other" }},
		"stale":     {proof, key, binding, func(e *DPoPExpectation) { e.Now = now.Add(MaxProofAge + time.Second) }},
		"future":    {proof, key, binding, func(e *DPoPExpectation) { e.Now = now.Add(-MaxFutureSkew - time.Second) }},
		"oversized": {proof + strings.Repeat("A", MaxRequestProofBytes), key, binding, func(*DPoPExpectation) {}},
		"truncated": {proof[:len(proof)-1], key, binding, func(*DPoPExpectation) {}},
	} {
		e := expected
		tc.change(&e)
		if _, err := VerifyRequestProof(tc.proof, tc.key, tc.binding, e); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	response, err := ResponseProof(key, binding, strings.Split(proof, ".")[1])
	if err != nil || VerifyResponseProof(response, key, binding, proof) != nil {
		t.Fatalf("response proof: %v", err)
	}
	for name, err := range map[string]error{
		"channel":   VerifyResponseProof(response, key, other, proof),
		"key":       VerifyResponseProof(response, other, binding, proof),
		"reflected": VerifyResponseProof(strings.Split(proof, ".")[3], key, binding, proof),
		"missing":   VerifyResponseProof("", key, binding, proof),
	} {
		if err == nil {
			t.Fatalf("%s response accepted", name)
		}
	}
}

func TestChannelBindingRequiresStrictHybridTLS13(t *testing.T) {
	for name, state := range map[string]*tls.ConnectionState{
		"plaintext":  nil,
		"unfinished": {Version: tls.VersionTLS13, CurveID: tls.X25519MLKEM768},
		"tls12":      {HandshakeComplete: true, Version: tls.VersionTLS12, CurveID: tls.X25519MLKEM768},
		"classical":  {HandshakeComplete: true, Version: tls.VersionTLS13, CurveID: tls.X25519},
	} {
		if _, err := ChannelBinding(state); err == nil {
			t.Fatalf("%s connection accepted", name)
		}
	}
}

func serverMAC(t *testing.T, s Session, connectionID string) []byte {
	t.Helper()
	tag, err := s.ServerMAC(connectionID)
	if err != nil {
		t.Fatal(err)
	}
	return tag
}

func TestGenerateRequestProofRefusesUnverifiableJTI(t *testing.T) {
	claims := RequestClaims{Method: "GET", URL: "https://peer.example/api/v1/instance/directory", AccessToken: "token", JTI: "request-1", IssuedAt: time.Now(), Binding: make([]byte, channelBindingBytes)}
	if proof, err := GenerateRequestProof(make([]byte, keyBytes), claims); err == nil {
		t.Fatalf("generated a proof the verifier refuses: %q", proof)
	}
}

func TestV1DegradedFromIsTheEarlierDate(t *testing.T) {
	deadline, expiry := V1Deadline, E01Expiry
	t.Cleanup(func() { V1Deadline, E01Expiry = deadline, expiry })
	e01 := time.Date(2027, time.May, 3, 0, 0, 0, 0, time.UTC)
	dec05 := domain.PQCompatDegradedFrom
	if got := V1DegradedFrom(); !got.Equal(e01) {
		t.Fatalf("degraded from %s, want the E-01 expiry", got)
	}
	V1Deadline, E01Expiry = expiry, deadline
	if got := V1DegradedFrom(); !got.Equal(e01) {
		t.Fatalf("degraded from %s with the dates swapped", got)
	}
	// A renewal that moves E-01 past DEC-05 leaves DEC-05 as the earlier date.
	V1Deadline, E01Expiry = deadline, deadline.AddDate(1, 0, 0)
	if got := V1DegradedFrom(); !got.Equal(dec05) {
		t.Fatalf("degraded from %s, want the DEC-05 limit", got)
	}
}
