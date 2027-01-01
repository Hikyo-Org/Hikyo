package transit

import (
	"context"
	"errors"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
)

// MaterialOwnerTable and MaterialFieldTag anchor a software-custody version's
// sealed material: a project_field envelope bound to the version row, the
// environment and the transit key. The reencrypt walk re-seals exactly this
// AAD, so the two must never drift.
const (
	MaterialOwnerTable = "transit_key_versions"
	MaterialFieldTag   = "material"
)

// MaterialAAD is the project_field AAD of one version's sealed material.
func MaterialAAD(t Target) crypto.ProjectFieldAAD {
	b := t.Binding
	return MaterialAADFor(b.OrgID, b.ProjectID, b.EnvID, b.KeyID, t.VersionRowID)
}

// MaterialAADFor is MaterialAAD from the row coordinates alone, for the
// reencrypt walk, which re-seals rows without knowing their algorithm.
func MaterialAADFor(orgID, projectID, envID, keyID, versionRowID string) crypto.ProjectFieldAAD {
	return crypto.ProjectFieldAAD{
		OrgID: orgID, ProjectID: projectID,
		OwnerTable: MaterialOwnerTable, OwnerRowID: versionRowID, FieldTag: MaterialFieldTag,
		EnvironmentID: envID, KeyID: keyID,
	}
}

// Software keeps material sealed under the owning project DEK (transit ADR D3).
// It holds no key access of its own: every target carries its sealer.
type Software struct{}

var _ Custody = (*Software)(nil)

// Kind identifies software custody.
func (s *Software) Kind() CustodyKind { return CustodySoftware }

// Available reports no fault: software custody has no provider to reach.
func (s *Software) Available(context.Context) error { return nil }

// sealer returns the sealer the target carries. It never resolves one: that can
// take a pooled connection, and the caller may hold a transaction.
func (s *Software) sealer(t Target) (*crypto.ProjectSealer, error) {
	if t.Sealer == nil {
		return nil, errors.New("transit: software custody requires the target's project sealer")
	}
	return t.Sealer, nil
}

// Create seals fresh material under the project DEK.
//
// fence:delegated. It returns the DEK version it sealed under
// (Version.SealedDEKVersion); the service fences on exactly that version in the
// transaction that writes the row (service.Transit.fenceSealed), so material
// sealed under a DEK version a concurrent rotate-dek is retiring is refused
// rather than stranded.
func (s *Software) Create(_ context.Context, t Target) (Version, error) {
	if t.VersionRowID == "" {
		return Version{}, errors.New("transit: software custody requires the version row id")
	}
	sealer, err := s.sealer(t)
	if err != nil {
		return Version{}, err
	}
	material, err := crypto.NewTransitMaterial()
	if err != nil {
		return Version{}, err
	}
	defer crypto.Zero(material)
	public, err := PublicKeyFor(material, t)
	if err != nil {
		return Version{}, err
	}
	sealed, err := sealer.SealField(MaterialAAD(t), material)
	if err != nil {
		return Version{}, err
	}
	return Version{Sealed: sealed, SealedDEKVersion: sealer.ActiveVersion(), PublicKey: public}, nil
}

// with opens the sealed material for exactly one operation and zeroes it after.
func (s *Software) with(t Target, v Version, fn func(*crypto.TransitKey) ([]byte, error)) ([]byte, error) {
	if len(v.Sealed) == 0 {
		return nil, ErrMaterialMissing
	}
	sealer, err := s.sealer(t)
	if err != nil {
		return nil, err
	}
	material, err := sealer.OpenField(MaterialAAD(t), v.Sealed)
	if err != nil {
		// Not wrapped: a caller reads ErrDecrypt as a bad ciphertext.
		return nil, errors.New("transit: open sealed key material: " + err.Error())
	}
	defer crypto.Zero(material)
	return Operate(material, t, fn)
}

// Encrypt seals plaintext with this version and binds aad as caller context.
// Missing material, missing sealer, unsealing, and TransitKey.Encrypt errors propagate.
func (s *Software) Encrypt(_ context.Context, t Target, v Version, plaintext, aad []byte) ([]byte, error) {
	return s.with(t, v, func(k *crypto.TransitKey) ([]byte, error) { return k.Encrypt(plaintext, aad) })
}

// Decrypt opens a transit record with matching caller context in aad.
// Missing material, missing sealer, unsealing, and TransitKey.Decrypt errors propagate.
func (s *Software) Decrypt(_ context.Context, t Target, v Version, record, aad []byte) ([]byte, error) {
	return s.with(t, v, func(k *crypto.TransitKey) ([]byte, error) { return k.Decrypt(record, aad) })
}

// Sign returns the signature payload (raw Ed25519, or algorithm-prefixed
// ML-DSA-65) for message under this version.
// Missing material, missing sealer, unsealing, and TransitKey.Sign errors propagate.
func (s *Software) Sign(_ context.Context, t Target, v Version, message []byte) ([]byte, error) {
	return s.with(t, v, func(k *crypto.TransitKey) ([]byte, error) { return k.Sign(message) })
}

// MAC returns a raw HMAC-SHA256 for message under this version.
// Missing material, missing sealer, unsealing, and TransitKey.MAC errors propagate.
func (s *Software) MAC(_ context.Context, t Target, v Version, message []byte) ([]byte, error) {
	return s.with(t, v, func(k *crypto.TransitKey) ([]byte, error) { return k.MAC(message) })
}

// Destroy has nothing to erase at a provider: the material exists only in the
// version row, which the caller nulls or deletes in its own transaction.
func (s *Software) Destroy(context.Context, Target, Version) error { return nil }
