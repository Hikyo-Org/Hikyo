package crypto_test

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/v2"
	"os"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
)

// The pinned third-party vectors; provenance and licence are in
// testdata/wycheproof/README.md.
const wycheproofMLDSA65SHA256 = "1ca235f61928421a173a171780beb00264ae9155dc33c52a11e1766cc7979034"

func TestTransitMLDSA65Wycheproof(t *testing.T) {
	raw, err := os.ReadFile("testdata/wycheproof/mldsa_65_verify_test.json")
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != wycheproofMLDSA65SHA256 {
		t.Fatal("the vector file differs from the pinned one")
	}
	var file struct {
		Algorithm     string `json:"algorithm"`
		NumberOfTests int    `json:"numberOfTests"`
		TestGroups    []struct {
			PublicKey    string `json:"publicKey"`
			PublicKeyDER string `json:"publicKeyDer"`
			Tests        []struct {
				ID      int    `json:"tcId"`
				Comment string `json:"comment"`
				Message string `json:"msg"`
				Context string `json:"ctx"`
				Sig     string `json:"sig"`
				Result  string `json:"result"`
			} `json:"tests"`
		} `json:"testGroups"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.Algorithm != "ML-DSA-65" {
		t.Fatalf("algorithm %q", file.Algorithm)
	}
	ran := 0
	for _, group := range file.TestGroups {
		rawKey := unhex(t, group.PublicKey)
		pk, keyErr := mldsa.NewPublicKey(mldsa.MLDSA65(), rawKey)
		if keyErr == nil {
			// What Hikyo publishes for this key is the vector's SPKI.
			der, err := crypto.ExposeTransitPublicKey(crypto.TransitMLDSA65, rawKey)
			if err != nil || !bytes.Equal(der, unhex(t, group.PublicKeyDER)) {
				t.Errorf("published SPKI differs from the vector's: %v", err)
			}
		}
		for _, c := range group.Tests {
			ran++
			sig, msg := unhex(t, c.Sig), unhex(t, c.Message)
			if c.Result != "valid" && c.Result != "invalid" {
				t.Fatalf("tcId %d: unknown result %q", c.ID, c.Result)
			}
			accepted := keyErr == nil && mldsa.Verify(pk, msg, sig, &mldsa.Options{Context: string(unhex(t, c.Context))}) == nil
			if accepted != (c.Result == "valid") {
				t.Errorf("tcId %d (%s): accepted=%t, want %s", c.ID, c.Comment, accepted, c.Result)
			}
			// No vector is signed under the transit label, so none may pass the
			// transit verifier, whatever its signature bytes are.
			payload := append(binary.BigEndian.AppendUint16(nil, 0x0905), sig...)
			if crypto.VerifyTransitSignature(crypto.TransitMLDSA65, rawKey, msg, payload) {
				t.Errorf("tcId %d: a foreign signature verified as a transit signature", c.ID)
			}
		}
	}
	if ran == 0 || ran != file.NumberOfTests {
		t.Fatalf("ran %d of %d vectors", ran, file.NumberOfTests)
	}
}
