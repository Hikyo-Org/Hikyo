// Package keyring implements crypto.KeyStore over the datastore: every
// access runs through the transactional boundary, with the
// hierarchy-generation fence acquired in the same transaction as the writes
// it fences.
//
// The keyring runs before any principal exists, so it cannot present an
// ordinary proof. It uses the tenant-isolation ADR's named carve-out
// instead: a SystemProof minted at the boot mint site, whose closed
// operation set is exactly these keyring methods. That is the ADR's own
// wording — "boot to its pragma/keyring checks" — so this is not an
// exemption from the chokepoint but a registered path through it, and a
// keyring call for any unregistered operation dies at the store boundary
// like any other mismatched proof.
package keyring

import (
	"context"
	"errors"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Store adapts *store.DB to crypto.KeyStore.
type Store struct{ DB *store.DB }

var _ crypto.KeyStore = (*Store)(nil)

// operations shares the key repository rules without admitting a recovery DB
// into the ordinary runtime Store.
type operations struct {
	read  func(context.Context, tx.ReadFn) error
	write func(context.Context, tx.WriteFn) error
}

func (s *Store) operations() operations {
	return operations{
		read:  func(ctx context.Context, fn tx.ReadFn) error { return tx.Read(ctx, s.DB, fn) },
		write: func(ctx context.Context, fn tx.WriteFn) error { return tx.Write(ctx, s.DB, fn) },
	}
}

func (s operations) ActiveMasterWrappers(ctx context.Context) ([]crypto.WrappedKey, error) {
	var out []crypto.WrappedKey
	err := s.read(ctx, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		pf, err := authz.SystemAuthority(authz.SiteBoot, az.Token())
		if err != nil {
			return err
		}
		out, err = r.Keys().ActiveMasterWrappers(ctx, pf)
		return err
	})
	return out, err
}

func (s operations) ActiveTier3(ctx context.Context, p crypto.Purpose, orgID, projectID string) (crypto.WrappedKey, error) {
	var out crypto.WrappedKey
	err := s.read(ctx, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		pf, err := authz.SystemAuthority(authz.SiteBoot, az.Token())
		if err != nil {
			return err
		}
		out, err = r.Keys().ActiveTier3(ctx, pf, p, orgID, projectID)
		return err
	})
	return out, err
}

func (s operations) Tier3Versions(ctx context.Context, p crypto.Purpose, orgID, projectID string) ([]crypto.WrappedKey, error) {
	var out []crypto.WrappedKey
	err := s.read(ctx, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		pf, err := authz.SystemAuthority(authz.SiteBoot, az.Token())
		if err != nil {
			return err
		}
		out, err = r.Keys().Tier3Versions(ctx, pf, p, orgID, projectID)
		return err
	})
	return out, err
}

// ProjectVersionsIn is Tier3Versions for one project inside the caller's own
// transaction: the key versions come from the snapshot whose ciphertext they
// open. It is the same boot-site read the keyring makes outside, so it opens no
// tenant path, and it needs this transaction's live proof for that project.
func ProjectVersionsIn(ctx context.Context, keys store.KeyReader, az *authz.TxAuthorizer, authorized authz.Proof, org domain.OrgID, project domain.ProjectID) ([]crypto.WrappedKey, error) {
	if !authz.ProvesProject(authorized, az.Token(), org, project) {
		return nil, errors.New("keyring: project key versions require this transaction's proof for that project")
	}
	pf, err := authz.SystemAuthority(authz.SiteBoot, az.Token())
	if err != nil {
		return nil, err
	}
	return keys.Tier3Versions(ctx, pf, crypto.PurposeProject, string(org), string(project))
}

func (s operations) openableTier3(ctx context.Context, inUse bool) ([]crypto.WrappedKey, error) {
	var out []crypto.WrappedKey
	err := s.read(ctx, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		pf, err := authz.SystemAuthority(authz.SiteBoot, az.Token())
		if err != nil {
			return err
		}
		out, err = r.Keys().AllOpenableTier3(ctx, pf, inUse)
		return err
	})
	return out, err
}

func (s operations) CreateHierarchy(ctx context.Context, master crypto.WrappedKey, tier3 []crypto.WrappedKey) error {
	now := store.CanonTime(time.Now())
	return s.write(ctx, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		pf, err := authz.SystemAuthority(authz.SiteBoot, az.Token())
		if err != nil {
			return err
		}
		keys := r.Keys()
		if err := keys.AcquireHierarchyGeneration(ctx, pf); err != nil {
			return err
		}
		master.CreatedAt = now
		if err := keys.InsertMaster(ctx, pf, master); err != nil {
			return err
		}
		for _, k := range tier3 {
			k.CreatedAt = now
			if err := keys.InsertTier3(ctx, pf, k); err != nil {
				return err
			}
			if err := keys.InsertScopeGeneration(ctx, pf, k.Purpose, k.OrgID, k.ProjectID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s operations) CreateTier3(ctx context.Context, key crypto.WrappedKey) error {
	key.CreatedAt = store.CanonTime(time.Now())
	return s.write(ctx, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		pf, err := authz.SystemAuthority(authz.SiteBoot, az.Token())
		if err != nil {
			return err
		}
		keys := r.Keys()
		if err := keys.AcquireHierarchyGeneration(ctx, pf); err != nil {
			return err
		}
		// The fence's teeth: with the hierarchy generation held, the key's
		// wrapping master must still be the active one. A writer that sealed
		// under a master a rotation has since retired is refused, never
		// committed — CI invariant 9's race, structurally closed.
		wrappers, err := keys.ActiveMasterWrappers(ctx, pf)
		if err != nil {
			return err
		}
		if len(wrappers) == 0 {
			return errors.New("store: no active master key — hierarchy missing")
		}
		for _, w := range wrappers {
			if w.Version != key.MasterKeyVersion {
				return crypto.ErrStaleMaster
			}
		}
		if err := keys.InsertTier3(ctx, pf, key); err != nil {
			return err
		}
		return keys.InsertScopeGeneration(ctx, pf, key.Purpose, key.OrgID, key.ProjectID)
	})
}

func (s *Store) ActiveMasterWrappers(ctx context.Context) ([]crypto.WrappedKey, error) {
	return s.operations().ActiveMasterWrappers(ctx)
}

func (s *Store) ActiveTier3(ctx context.Context, p crypto.Purpose, orgID, projectID string) (crypto.WrappedKey, error) {
	return s.operations().ActiveTier3(ctx, p, orgID, projectID)
}

func (s *Store) Tier3Versions(ctx context.Context, p crypto.Purpose, orgID, projectID string) ([]crypto.WrappedKey, error) {
	return s.operations().Tier3Versions(ctx, p, orgID, projectID)
}

func (s *Store) AllOpenableTier3(ctx context.Context) ([]crypto.WrappedKey, error) {
	return s.operations().openableTier3(ctx, false)
}

// InUse is Store without the keys of projects that do not exist. Only a master
// key rotation needs those.
type InUse struct{ *Store }

func (s InUse) AllOpenableTier3(ctx context.Context) ([]crypto.WrappedKey, error) {
	return s.operations().openableTier3(ctx, true)
}

func (s *Store) CreateHierarchy(ctx context.Context, master crypto.WrappedKey, tier3 []crypto.WrappedKey) error {
	return s.operations().CreateHierarchy(ctx, master, tier3)
}

func (s *Store) CreateTier3(ctx context.Context, key crypto.WrappedKey) error {
	return s.operations().CreateTier3(ctx, key)
}
