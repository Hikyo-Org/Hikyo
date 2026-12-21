// Package envelope is a throwaway copy of the decision 12 envelope, shared by
// the mock API and the key-origin WASM so both build the same AAD.
package envelope

import (
	"crypto/hpke"
	"crypto/sha256"
	"encoding/json"
)

// Info separates this envelope from any other HPKE use.
var Info = []byte("hikyo prototype holder-key envelope v1")

// Binding is everything the envelope is tied to (hosted-service ADR, decision 12).
type Binding struct {
	Method, Path, Query, Org, Session, Nonce string
	Epoch, Unix                              int64
	BodySHA256                               [32]byte
}

// AAD returns the canonical bytes. Struct field order makes the JSON stable.
func (b Binding) AAD(body []byte) ([]byte, error) {
	b.BodySHA256 = sha256.Sum256(body)
	return json.Marshal(b)
}

// Suite is the hybrid suite chosen in the hybrid cryptography ticket.
func Suite() (hpke.KEM, hpke.KDF, hpke.AEAD) {
	return hpke.MLKEM768X25519(), hpke.HKDFSHA256(), hpke.AES256GCM()
}

// Wire is the header value: the clear fields the server needs, plus ciphertext.
type Wire struct {
	Epoch, Unix int64
	Nonce       string
	Enc, CT     []byte
}
