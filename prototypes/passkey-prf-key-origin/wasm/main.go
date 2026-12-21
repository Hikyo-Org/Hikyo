//go:build js && wasm

// The key origin's only non-JavaScript code: Hikyo-owned Go, standard library only.
package main

import (
	"crypto/hpke"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"syscall/js"
	"time"

	"hikyo.invalid/prototype/passkey-prf-key-origin/envelope"
)

// hikyoSeal(transitPublicKey, holderKey, {method,path,query,org,session,epoch}, body) -> {header} | {error}
func seal(_ js.Value, a []js.Value) any {
	header, err := sealHeader(bytesOf(a[0]), bytesOf(a[1]), a[2], a[3].String())
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	return map[string]any{"header": header}
}

func sealHeader(pub, holder []byte, f js.Value, body string) (string, error) {
	b := envelope.Binding{
		Method: f.Get("method").String(), Path: f.Get("path").String(), Query: f.Get("query").String(),
		Org: f.Get("org").String(), Session: f.Get("session").String(),
		Epoch: int64(f.Get("epoch").Int()), Unix: time.Now().Unix(), Nonce: rand.Text(),
	}
	aad, err := b.AAD([]byte(body))
	if err != nil {
		return "", err
	}
	kem, kdf, aead := envelope.Suite()
	pk, err := kem.NewPublicKey(pub)
	if err != nil {
		return "", err
	}
	enc, s, err := hpke.NewSender(pk, kdf, aead, envelope.Info)
	if err != nil {
		return "", err
	}
	ct, err := s.Seal(aad, holder)
	if err != nil {
		return "", err
	}
	w, err := json.Marshal(envelope.Wire{Epoch: b.Epoch, Unix: b.Unix, Nonce: b.Nonce, Enc: enc, CT: ct})
	return base64.RawURLEncoding.EncodeToString(w), err
}

func bytesOf(v js.Value) []byte {
	b := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(b, v)
	return b
}

func main() {
	js.Global().Set("hikyoSeal", js.FuncOf(seal))
	select {}
}
