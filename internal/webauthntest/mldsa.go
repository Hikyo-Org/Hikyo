package webauthntest

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"slices"

	vw "github.com/descope/virtualwebauthn"
	"github.com/fxamacker/cbor/v2"
)

// virtualwebauthn has no ML-DSA key type, so this plays that one authenticator:
// a `none`-attestation registration and an assertion with an AKP (COSE kty 7,
// alg -49, RFC 9964) credential. The server validates both with go-webauthn.
type mldsaCredential struct {
	key        *mldsa.PrivateKey
	id         []byte
	userHandle []byte
}

// NewMLDSA builds a Device holding an ML-DSA-65 passkey.
func NewMLDSA(rpID, origin string) *Device {
	d := New(rpID, origin)
	d.pq = &mldsaCredential{}
	return d
}

const (
	flagUserPresent    = 0x01
	flagUserVerified   = 0x04
	flagBackupEligible = 0x08
	flagBackupState    = 0x10
	flagAttested       = 0x40
)

func (d *Device) authData(flags byte) []byte {
	rpHash := sha256.Sum256([]byte(d.rp.ID))
	flags |= flagUserPresent
	if !d.opts.UserNotVerified {
		flags |= flagUserVerified
	}
	if d.opts.BackupEligible {
		flags |= flagBackupEligible
	}
	if d.opts.BackupState {
		flags |= flagBackupState
	}
	return binary.BigEndian.AppendUint32(append(rpHash[:], flags), d.cred.Counter)
}

func (d *Device) clientData(typ string, challenge []byte) ([]byte, error) {
	return json.Marshal(map[string]string{
		"type": typ, "challenge": base64.RawURLEncoding.EncodeToString(challenge), "origin": d.rp.Origin,
	})
}

// respond frames a response. Extension outputs are registration-only: a browser
// must not report one the assertion options never requested.
func (d *Device) respond(response map[string]string, extensions map[string]any) ([]byte, error) {
	id := base64.RawURLEncoding.EncodeToString(d.pq.id)
	return json.Marshal(map[string]any{
		"id": id, "rawId": id, "type": "public-key", "response": response,
		"clientExtensionResults": extensions,
	})
}

const credentialIDLength = 32

func (d *Device) enrolMLDSA(att *vw.AttestationOptions, credProps bool) ([]byte, error) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		return nil, err
	}
	d.pq.key, d.pq.id, d.pq.userHandle = key, make([]byte, credentialIDLength), []byte(att.UserID)
	if _, err := rand.Read(d.pq.id); err != nil {
		return nil, err
	}
	cose, err := cbor.Marshal(map[int]any{1: 7, 3: -49, -1: key.PublicKey().Bytes()})
	if err != nil {
		return nil, err
	}
	data := append(d.authData(flagAttested), make([]byte, 16)...) // zero AAGUID
	data = binary.BigEndian.AppendUint16(data, credentialIDLength)
	data = slices.Concat(data, d.pq.id, cose)
	object, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": data})
	if err != nil {
		return nil, err
	}
	client, err := d.clientData("webauthn.create", att.Challenge)
	if err != nil {
		return nil, err
	}
	d.enrolled = true
	extensions := map[string]any{}
	if credProps {
		extensions["credProps"] = map[string]any{"rk": true}
	}
	return d.respond(map[string]string{
		"clientDataJSON":    base64.RawURLEncoding.EncodeToString(client),
		"attestationObject": base64.RawURLEncoding.EncodeToString(object),
	}, extensions)
}

func (d *Device) assertMLDSA(as *vw.AssertionOptions) ([]byte, error) {
	client, err := d.clientData("webauthn.get", as.Challenge)
	if err != nil {
		return nil, err
	}
	data := d.authData(0)
	hash := sha256.Sum256(client)
	signature, err := d.pq.key.Sign(nil, slices.Concat(data, hash[:]), &mldsa.Options{})
	if err != nil {
		return nil, err
	}
	enc := base64.RawURLEncoding.EncodeToString
	return d.respond(map[string]string{
		"clientDataJSON": enc(client), "authenticatorData": enc(data),
		"signature": enc(signature), "userHandle": enc(d.pq.userHandle),
	}, map[string]any{})
}
