package webhookenvelope

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// testPSK is a deterministic pre-shared key. Deterministic keys exist in tests only.
func testPSK(t testing.TB, b byte) PSK {
	t.Helper()
	psk, err := ParsePSK([]byte("psk256:" + strings.Repeat(fmt.Sprintf("%02x", b), PSKSize)))
	if err != nil {
		t.Fatal(err)
	}
	return psk
}

type fixtureV3 struct {
	fixtureV2
	psk     PSK
	sealer3 *SealerV3
	opener3 *OpenerV3
	pins    []PinnedSenderV2
}

func newFixtureV3(t testing.TB) fixtureV3 {
	t.Helper()
	f := fixtureV3{fixtureV2: newFixtureV2(t), psk: testPSK(t, 0x42)}
	f.pins = []PinnedSenderV2{{Ed: f.senderEd.Public(), PQ: f.senderPQ.Public()}}
	var err error
	if f.sealer3, err = NewSealerV3(f.recipient, f.psk, f.sender); err != nil {
		t.Fatal(err)
	}
	if f.opener3, err = NewOpenerV3(f.identity, []PinnedPSK{{PSK: f.psk}}, f.pins, f.now); err != nil {
		t.Fatal(err)
	}
	return f
}

func draftV3(now time.Time) Draft {
	d := draftV2(now)
	d.TargetID, d.InstanceID = "payments", "hikyo-eu"
	d.IdempotencyKey = IdempotencyKeyV3(IdempotencyParts{TargetID: "payments", Route: "tgt_1", Generation: 1, Revision: 7, Op: OpUpsert, Surface: "secret", Name: "DB_PASSWORD"})
	return d
}

func (f fixtureV3) seal(t testing.TB) (Sealed, EnvelopeV3) {
	t.Helper()
	sealed, err := f.sealer3.Seal(draftV3(f.now))
	if err != nil {
		t.Fatal(err)
	}
	e, err := ParseEnvelopeV3(sealed.Body)
	if err != nil {
		t.Fatal(err)
	}
	return sealed, e
}

// wrap seals arbitrary inner bytes in a well-formed PSK layer, as a holder of
// the pre-shared key could.
func (f fixtureV3) wrap(t testing.TB, inner []byte, edit func(*EnvelopeV3)) []byte {
	t.Helper()
	salt, nonce := bytes.Repeat([]byte{5}, pskSaltSize), bytes.Repeat([]byte{6}, chacha20poly1305.NonceSizeX)
	e := EnvelopeV3{V: VersionV3, Suite: SuiteV3, PSKID: f.psk.ID(), TargetID: "payments", InstanceID: "hikyo-eu",
		Salt: base64.StdEncoding.EncodeToString(salt), Nonce: base64.StdEncoding.EncodeToString(nonce)}
	if edit != nil {
		edit(&e)
	}
	key, err := f.psk.derive(sealKeyDomainV3, salt)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		t.Fatal(err)
	}
	e.Ciphertext = base64.StdEncoding.EncodeToString(aead.Seal(nil, nonce, inner, sealAADV3(&e)))
	body, err := json.Marshal(e, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func marshalV3(t testing.TB, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestV3RoundTrip(t *testing.T) {
	f := newFixtureV3(t)
	sealed, e := f.seal(t)
	for _, leak := range []string{plaintextMarker, "DB_PASSWORD", "sig_mldsa65"} {
		if bytes.Contains(sealed.Body, []byte(leak)) {
			t.Fatalf("%s is visible outside the pre-shared key layer", leak)
		}
	}
	opened, err := f.opener3.Open(sealed.Body, f.now)
	if err != nil || opened.Envelope.V != VersionV3 || opened.Payload.Values[0].Value != plaintextMarker || opened.Digest != sealed.Digest || opened.PSKID != e.PSKID {
		t.Fatalf("open = %+v, %v", opened.Envelope, err)
	}
	ack, err := f.opener3.SignAck(f.acker, opened, AckApplied, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyAckV3(ack, f.ackEd.Public(), f.ackPQ.Public(), f.psk, sealed.Digest, sealed.IdempotencyKey)
	if err != nil || got.Status != AckApplied || got.V != VersionV3 {
		t.Fatalf("ack = %+v, %v", got, err)
	}
	if _, err := VerifyAckV3(ack, f.ackEd.Public(), f.ackPQ.Public(), f.psk, Digest(nil), sealed.IdempotencyKey); !errors.Is(err, ErrAckMismatch) {
		t.Errorf("ack for another request = %v", err)
	}
}

// TestV3KeyDerivation is a known answer for both derived keys, cross-checked
// against HKDF written out as its two HMACs.
func TestV3KeyDerivation(t *testing.T) {
	psk := testPSK(t, 0x22)
	for _, c := range []struct {
		label  string
		salt   []byte
		frozen string
	}{
		{"hikyo/sealed-webhook/psk-seal-key/v3", bytes.Repeat([]byte{0x11}, 32), "f19e552dc492f26fda6729cb68a85b7de09b7208c930104fa6442b106628ac48"},
		{"hikyo/sealed-webhook/psk-ack-key/v3", nil, "cf8829c7d926b6836c736d9b6b87a2d8687ce238645cec995248b5b028b2eb4c"},
	} {
		got, err := psk.derive(c.label, c.salt)
		if err != nil {
			t.Fatal(err)
		}
		salt := c.salt
		if salt == nil {
			salt = make([]byte, sha256.Size) // RFC 5869: an absent salt is HashLen zeros
		}
		extract := hmac.New(sha256.New, salt)
		extract.Write(bytes.Repeat([]byte{0x22}, 32))
		expand := hmac.New(sha256.New, extract.Sum(nil))
		expand.Write(newLP(c.label).str("3").str(psk.ID()))
		expand.Write([]byte{1})
		if want := expand.Sum(nil); !bytes.Equal(got, want) {
			t.Fatalf("%s = %x, HMAC construction gives %x", c.label, got, want)
		}
		if hex.EncodeToString(got) != c.frozen {
			t.Errorf("%s drifted: %x. Any change is a protocol version bump", c.label, got)
		}
	}
	if _, err := (PSK{}).derive(sealKeyDomainV3, nil); err == nil {
		t.Error("derived a key without a pre-shared key")
	}
}

func TestV3PreSharedKeyIsRequired(t *testing.T) {
	f := newFixtureV3(t)
	good := strings.Repeat("ab", PSKSize)
	for name, raw := range map[string]string{
		"empty": "", "no prefix": good, "short": "psk256:" + good[2:], "long": "psk256:" + good + "ab",
		"upper case": "psk256:" + strings.ToUpper(good), "not hex": "psk256:" + strings.Repeat("zz", PSKSize),
		"two keys": "psk256:" + good + "\npsk256:" + good,
	} {
		if _, err := ParsePSK([]byte(raw)); err == nil {
			t.Errorf("%s accepted", name)
		} else if strings.Contains(strings.ToLower(err.Error()), good[:16]) {
			t.Errorf("%s: error repeats the input: %v", name, err)
		}
	}
	generated, err := GeneratePSK()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePSK([]byte(generated + "\n")); err != nil {
		t.Fatalf("generated key refused: %v", err)
	}
	if _, err := NewSealerV3(f.recipient, PSK{}, f.sender); err == nil {
		t.Error("sealer without a pre-shared key")
	}
	for name, keys := range map[string][]PinnedPSK{"none": nil, "zero value": {{}}} {
		if _, err := NewOpenerV3(f.identity, keys, f.pins, f.now); err == nil {
			t.Errorf("opener with %s", name)
		}
	}
	// Formatting a key, or a struct holding one, prints no key bytes.
	for _, s := range []string{fmt.Sprintf("%v %+v %#v", f.psk, f.psk, f.psk), fmt.Sprintf("%+v", struct{ K PSK }{f.psk})} {
		if strings.Contains(s, "66 66") || strings.Contains(s, "0x42, 0x42") || strings.Contains(s, "42424242") {
			t.Errorf("formatted key leaks: %s", s)
		}
	}
}

func TestV3WrongAndTamperedKeyLayer(t *testing.T) {
	f := newFixtureV3(t)
	sealed, e := f.seal(t)
	other, err := NewOpenerV3(f.identity, []PinnedPSK{{PSK: testPSK(t, 0x43)}}, f.pins, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Open(sealed.Body, f.now); !errors.Is(err, ErrPSK) {
		t.Errorf("receiver with another key = %v", err)
	}
	x := e
	x.PSKID = testPSK(t, 0x43).ID()
	if _, err := other.Open(marshalV3(t, x), f.now); !errors.Is(err, ErrPayload) {
		t.Errorf("substituted psk_id = %v", err)
	}
	for name, edit := range map[string]func(*EnvelopeV3){
		"target": func(x *EnvelopeV3) { x.TargetID = "billing" },
		"sender": func(x *EnvelopeV3) { x.InstanceID = "hikyo-us" },
		"salt":   func(x *EnvelopeV3) { x.Salt = base64.StdEncoding.EncodeToString(make([]byte, pskSaltSize)) },
		"nonce": func(x *EnvelopeV3) {
			x.Nonce = base64.StdEncoding.EncodeToString(make([]byte, chacha20poly1305.NonceSizeX))
		},
	} {
		x := e
		edit(&x)
		if _, err := f.opener3.Open(marshalV3(t, x), f.now); !errors.Is(err, ErrPayload) {
			t.Errorf("edited %s = %v", name, err)
		}
	}
	// A key holder cannot relabel the outer identities over another message,
	// and the inner message still needs both of its signatures.
	inner, err := f.sealer.Seal(draftV3(f.now))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.opener3.Open(f.wrap(t, inner.Body, nil), f.now); err != nil {
		t.Fatalf("control: %v", err)
	}
	if _, err := f.opener3.Open(f.wrap(t, inner.Body, func(x *EnvelopeV3) { x.TargetID = "billing" }), f.now); !errors.Is(err, ErrPayload) {
		t.Errorf("outer target differs from inner = %v", err)
	}
	ie, _ := ParseEnvelopeV2(inner.Body)
	ie.Route = "tgt_2"
	if _, err := f.opener3.Open(f.wrap(t, marshalV3(t, ie), nil), f.now); !errors.Is(err, ErrSignature) {
		t.Errorf("tampered inner = %v", err)
	}
}

func TestV3Downgrades(t *testing.T) {
	f := newFixtureV3(t)
	sealed, e := f.seal(t)
	v2, err := f.sealer.Seal(draftV3(f.now))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.opener3.Open(v2.Body, f.now); !errors.Is(err, ErrMalformed) {
		t.Errorf("version 2 body at version 3 = %v", err)
	}
	if _, err := f.opener.Open(sealed.Body, f.now); !errors.Is(err, ErrMalformed) {
		t.Errorf("version 3 body at version 2 = %v", err)
	}
	for name, edit := range map[string]func(*EnvelopeV3){
		"v 2":      func(x *EnvelopeV3) { x.V = 2 },
		"suite v2": func(x *EnvelopeV3) { x.Suite = SuiteV2 },
		"no psk":   func(x *EnvelopeV3) { x.PSKID = "" },
	} {
		x := e
		edit(&x)
		if _, err := f.opener3.Open(marshalV3(t, x), f.now); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s = %v", name, err)
		}
	}
	// A signature-only acknowledgement, however validly signed, is never a
	// version 3 acknowledgement.
	ack2, err := f.acker.SignAck(sealed.Digest, sealed.IdempotencyKey, AckApplied, "")
	if err != nil {
		t.Fatal(err)
	}
	verify := func(body []byte) error {
		_, err := VerifyAckV3(body, f.ackEd.Public(), f.ackPQ.Public(), f.psk, sealed.Digest, sealed.IdempotencyKey)
		return err
	}
	if err := verify(ack2); !errors.Is(err, ErrMalformed) {
		t.Errorf("version 2 ack at version 3 = %v", err)
	}
	opened, err := f.opener3.Open(sealed.Body, f.now)
	if err != nil {
		t.Fatal(err)
	}
	good, err := f.opener3.SignAck(f.acker, opened, AckApplied, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAckV2(good, f.ackEd.Public(), f.ackPQ.Public(), sealed.Digest, sealed.IdempotencyKey); !errors.Is(err, ErrMalformed) {
		t.Errorf("version 3 ack at version 2 = %v", err)
	}
	// Forged signatures without the pre-shared key: valid inner ack, wrong MAC.
	forged, err := wrapAckV3(testPSK(t, 0x43), ack2)
	if err != nil {
		t.Fatal(err)
	}
	var a AckV3
	if err := json.Unmarshal(forged, &a); err != nil {
		t.Fatal(err)
	}
	if err := verify(forged); !errors.Is(err, ErrPSK) {
		t.Errorf("ack under another key = %v", err)
	}
	a.PSKID = f.psk.ID()
	if err := verify(marshalV3(t, a)); !errors.Is(err, ErrSignature) {
		t.Errorf("relabelled ack = %v", err)
	}
}

func TestV3Rotation(t *testing.T) {
	f := newFixtureV3(t)
	next := testPSK(t, 0x43)
	retire := f.now.Add(time.Hour)
	for name, keys := range map[string][]PinnedPSK{
		"both open ended": {{PSK: f.psk}, {PSK: next}},
		"both retiring":   {{PSK: f.psk, NotAfter: retire}, {PSK: next, NotAfter: retire}},
		"window too long": {{PSK: f.psk, NotAfter: f.now.Add(MaxPSKOverlap + time.Hour)}, {PSK: next}},
		"same key twice":  {{PSK: f.psk, NotAfter: retire}, {PSK: f.psk}},
		"three keys":      {{PSK: f.psk, NotAfter: retire}, {PSK: next}, {PSK: testPSK(t, 0x44), NotAfter: retire}},
	} {
		if _, err := NewOpenerV3(f.identity, keys, f.pins, f.now); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	both, err := NewOpenerV3(f.identity, []PinnedPSK{{PSK: next}, {PSK: f.psk, NotAfter: retire}}, f.pins, f.now)
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := f.seal(t)
	opened, err := both.Open(sealed.Body, f.now)
	if err != nil {
		t.Fatalf("retiring key inside the window: %v", err)
	}
	// The acknowledgement is keyed by the key the request used.
	ack, err := both.SignAck(f.acker, opened, AckApplied, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAckV3(ack, f.ackEd.Public(), f.ackPQ.Public(), f.psk, sealed.Digest, sealed.IdempotencyKey); err != nil {
		t.Fatal(err)
	}
	if _, err := both.Open(sealed.Body, retire.Add(time.Second)); !errors.Is(err, ErrPSK) {
		t.Errorf("retired key after the window = %v", err)
	}
}

func TestV3Bounds(t *testing.T) {
	f := newFixtureV3(t)
	_, e := f.seal(t)
	if _, err := ParseEnvelopeV3(make([]byte, MaxEnvelopeV3+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized body = %v", err)
	}
	for name, edit := range map[string]func(*EnvelopeV3){
		"short salt":      func(x *EnvelopeV3) { x.Salt = base64.StdEncoding.EncodeToString(make([]byte, pskSaltSize-3)) },
		"long nonce":      func(x *EnvelopeV3) { x.Nonce += "AAAA" },
		"long ciphertext": func(x *EnvelopeV3) { x.Ciphertext = strings.Repeat("A", MaxCiphertextBase64V3+4) },
		"no ciphertext":   func(x *EnvelopeV3) { x.Ciphertext = "" },
	} {
		x := e
		edit(&x)
		raw := marshalV3(t, x)
		if _, err := ParseEnvelopeV3(raw); !errors.Is(err, ErrMalformed) && !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s = %v", name, err)
		}
	}
	// The largest legal version 2 envelope still fits once sealed.
	if sealedMax := MaxCiphertextBase64V3 + 1<<10; sealedMax != MaxEnvelopeV3 || base64.StdEncoding.EncodedLen(MaxEnvelopeV2+chacha20poly1305.Overhead) != MaxCiphertextBase64V3 {
		t.Errorf("bound arithmetic: %d", sealedMax)
	}
	opened, err := f.opener3.Open(f.largest(t), f.now)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := f.opener3.SignAck(f.acker, opened, AckRejected, strings.Repeat("r", 64))
	if err != nil {
		t.Fatal(err)
	}
	if len(ack) > MinResponseBytesV3 || len(ack) <= MinResponseBytesV3-512 {
		t.Errorf("largest acknowledgement is %d bytes against MinResponseBytesV3 %d", len(ack), MinResponseBytesV3)
	}
}

// largest seals a request with the largest plaintext protocol 2 accepts.
func (f fixtureV3) largest(t testing.TB) []byte {
	t.Helper()
	d := draftV3(f.now)
	d.Values[0].Value = strings.Repeat("x", MaxCiphertext-4096)
	sealed, err := f.sealer3.Seal(d)
	if err != nil {
		t.Fatal(err)
	}
	return sealed.Body
}

// vectorFileV3 is the published version 3 vector (docs/spec/encrypted-webhook.md
// section 12). Keys marked test-only exist only here.
type vectorFileV3 struct {
	Description string            `json:"description"`
	Now         string            `json:"now"`
	Identity    string            `json:"receiver_identity_test_only"`
	Recipient   string            `json:"receiver_recipient"`
	PSK         string            `json:"pre_shared_key_test_only"`
	SenderEd    string            `json:"sender_ed25519"`
	SenderPQ    string            `json:"sender_mldsa65"`
	AckEd       string            `json:"ack_ed25519"`
	AckPQ       string            `json:"ack_mldsa65"`
	Derived     map[string]string `json:"derived"`
	Envelope    string            `json:"envelope"`
	AAD         string            `json:"seal_aad_hex"`
	SealKey     string            `json:"seal_key_hex"`
	AckKey      string            `json:"ack_mac_key_hex"`
	Ack         string            `json:"ack"`
	AckDigest   string            `json:"ack_envelope_digest"`
}

const vectorPathV3 = "testdata/sealed-webhook-v3-vectors.json"

func vectorKeysV3(t testing.TB, psk PSK, e EnvelopeV3) (seal, ack string) {
	t.Helper()
	salt, err := base64.StdEncoding.DecodeString(e.Salt)
	if err != nil {
		t.Fatal(err)
	}
	s, err1 := psk.derive(sealKeyDomainV3, salt)
	a, err2 := psk.derive(ackKeyDomainV3, nil)
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(s), hex.EncodeToString(a)
}

func TestV3GenerateVectors(t *testing.T) {
	if os.Getenv("HIKYO_UPDATE_VECTORS") != "1" {
		t.Skip("set HIKYO_UPDATE_VECTORS=1 to regenerate " + vectorPathV3)
	}
	f := newFixtureV3(t)
	sealed, e := f.seal(t)
	opened, err := f.opener3.Open(sealed.Body, f.now)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := f.opener3.SignAck(f.acker, opened, AckApplied, "")
	if err != nil {
		t.Fatal(err)
	}
	fp, err := FingerprintV3("https://receiver.example", f.recipient, f.ackEd.Public(), f.ackPQ.Public(), 3)
	if err != nil {
		t.Fatal(err)
	}
	sealKey, ackKey := vectorKeysV3(t, f.psk, e)
	vf := vectorFileV3{
		Description: "Encrypted webhook protocol v3. Derive both keys from the pre-shared key, open the envelope with the receiver identity and pinned sender pair at `now`, and verify the acknowledgement MAC and then both signatures. Keys marked test-only exist for these vectors only.",
		Now:         f.now.Format(time.RFC3339), Identity: f.identity, Recipient: f.recipient, PSK: "psk256:" + strings.Repeat("42", PSKSize),
		SenderEd: f.senderEd.Public().String(), SenderPQ: f.senderPQ.Public().String(), AckEd: f.ackEd.Public().String(), AckPQ: f.ackPQ.Public().String(),
		Derived: map[string]string{
			"psk_id": f.psk.ID(), "fingerprint": fp, "fingerprint_inputs": "origin=https://receiver.example generation=3",
			"destination_id_namespace_prod": strconv.FormatInt(DestinationIDV3(fp, "prod"), 10), "idempotency_key": opened.Envelope.IdempotencyKey,
		},
		Envelope: string(sealed.Body), AAD: hex.EncodeToString(sealAADV3(&e)), SealKey: sealKey, AckKey: ackKey,
		Ack: string(ack), AckDigest: sealed.Digest,
	}
	raw, err := json.Marshal(vf, jsonwire.Stable, jsontext.WithIndent("  "))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vectorPathV3, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestV3PublishedVectors proves the committed vector file verifies with this
// implementation. It is the same file an independent implementation reads.
func TestV3PublishedVectors(t *testing.T) {
	raw, err := os.ReadFile(vectorPathV3)
	if err != nil {
		t.Fatal(err)
	}
	var vf vectorFileV3
	if err := json.Unmarshal(raw, &vf); err != nil {
		t.Fatal(err)
	}
	now, err0 := time.Parse(time.RFC3339, vf.Now)
	senderEd, err1 := ParsePublicKey(vf.SenderEd)
	senderPQ, err2 := ParseMLDSAPublicKey(vf.SenderPQ)
	ackEd, err3 := ParsePublicKey(vf.AckEd)
	ackPQ, err4 := ParseMLDSAPublicKey(vf.AckPQ)
	psk, err5 := ParsePSK([]byte(vf.PSK))
	if err := errors.Join(err0, err1, err2, err3, err4, err5); err != nil {
		t.Fatal(err)
	}
	opener, err := NewOpenerV3(vf.Identity, []PinnedPSK{{PSK: psk}}, []PinnedSenderV2{{Ed: senderEd, PQ: senderPQ}}, now)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := opener.Open([]byte(vf.Envelope), now)
	if err != nil || opened.Payload.Values[0].Value != plaintextMarker {
		t.Fatalf("published envelope does not open: %v", err)
	}
	e, err := ParseEnvelopeV3([]byte(vf.Envelope))
	if err != nil {
		t.Fatal(err)
	}
	sealKey, ackKey := vectorKeysV3(t, psk, e)
	if sealKey != vf.SealKey || ackKey != vf.AckKey || hex.EncodeToString(sealAADV3(&e)) != vf.AAD {
		t.Error("key derivation or AAD drifted: any change is a protocol version bump")
	}
	if a, err := VerifyAckV3([]byte(vf.Ack), ackEd, ackPQ, psk, vf.AckDigest, opened.Envelope.IdempotencyKey); err != nil || a.Status != AckApplied {
		t.Fatalf("published acknowledgement does not verify: %v", err)
	}
	d := vf.Derived
	fp, err := FingerprintV3("https://receiver.example", vf.Recipient, ackEd, ackPQ, 3)
	if err != nil || fp != d["fingerprint"] || strconv.FormatInt(DestinationIDV3(fp, "prod"), 10) != d["destination_id_namespace_prod"] ||
		psk.ID() != d["psk_id"] || Digest([]byte(vf.Envelope)) != vf.AckDigest {
		t.Errorf("identifiers drifted: %q %v", fp, err)
	}
}
