package service

import (
	"context"
	"errors"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// An operation that opens or seals project ciphertext takes its sealer INSIDE
// its own transaction, straight after that transaction authorized the caller.
//
//   - A refused caller therefore costs one transaction and the same statements
//     whether the project's key is cached, stored, not minted yet, or the
//     project does not exist.
//   - Nothing is minted before authorization: the sealer needs the live proof.
//   - The key versions come from the transaction's own snapshot unless the cache
//     provably covers it (crypto.ProjectLookup), so a row sealed under a version
//     another node just created always finds its key.
//
// Only a project's first use needs more. Minting its key takes a transaction of
// its own, and SQLite has one write connection, so it cannot happen inside the
// operation's. The attempt is then abandoned with errNoProjectKey, the key is
// minted, and the operation runs again from the start, once. That rerun is
// outside internal/store/tx, so it costs none of its serialization retries.
//
// A closure passed to sealedRead, sealedWrite or sealedWriteResult follows the
// rules of the tx function underneath: it may run again, so it resets what it
// assigns outside itself and reads its clock inside, so a rerun authorizes at
// its own time. It should call its sealerFunc before it does anything worth
// repeating; a charge that must happen once is guarded by a flag declared
// outside, as chargeOnce does. It may also take the sealer out of the closure
// to open or seal between transactions; a write then fences the version as
// usual.

// errNoProjectKey abandons an attempt whose project has no data key yet.
var errNoProjectKey = errors.New("service: the project has no data key")

// sealerFunc returns the operation's project sealer. authorized is the proof the
// operation obtained for that project, or an environment in it, in this
// transaction.
type sealerFunc func(authorized authz.Proof) (*crypto.ProjectSealer, error)

// sealedRead is tx.Read for an operation that opens project ciphertext.
func sealedRead(ctx context.Context, db *store.DB, kr *crypto.Keyring, scope domain.Scope,
	fn func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer, projectSealer sealerFunc) error) error {
	return mintAndRerun(ctx, kr, scope, func(lookup *crypto.ProjectLookup) error {
		return tx.Read(ctx, db, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
			return fn(ctx, r, az, sealerIn(ctx, r.Keys(), az, lookup, scope))
		})
	})
}

// sealedWrite is tx.Write for an operation that opens or seals project ciphertext.
func sealedWrite(ctx context.Context, db *store.DB, kr *crypto.Keyring, scope domain.Scope,
	fn func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) error) error {
	return mintAndRerun(ctx, kr, scope, func(lookup *crypto.ProjectLookup) error {
		return tx.Write(ctx, db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			return fn(ctx, r, az, sealerIn(ctx, r.Keys(), az, lookup, scope))
		})
	})
}

// sealedWriteResult is tx.WriteResult for such an operation: only the attempt
// that committed returns its value, which must be detached data.
func sealedWriteResult[T any](ctx context.Context, db *store.DB, kr *crypto.Keyring, scope domain.Scope,
	fn func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) (T, error)) (T, error) {
	var result T
	err := sealedWrite(ctx, db, kr, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
		var err error
		result, err = fn(ctx, r, az, projectSealer)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

func mintAndRerun(ctx context.Context, kr *crypto.Keyring, scope domain.Scope, attempt func(*crypto.ProjectLookup) error) error {
	if kr == nil {
		return attempt(nil) // refused only if the operation asks for a sealer
	}
	org, project := string(scope.Org), string(scope.Project)
	err := attempt(kr.LookupProject(org, project))
	if !errors.Is(err, errNoProjectKey) {
		return err
	}
	if _, err := kr.ForProject(ctx, org, project); err != nil {
		return err
	}
	return attempt(kr.LookupProject(org, project))
}

func sealerIn(ctx context.Context, keys store.KeyReader, az *authz.TxAuthorizer, lookup *crypto.ProjectLookup, scope domain.Scope) sealerFunc {
	var opened *crypto.ProjectSealer // one sealer per transaction
	return func(authorized authz.Proof) (*crypto.ProjectSealer, error) {
		if !authz.ProvesProject(authorized, az.Token(), scope.Org, scope.Project) {
			return nil, errors.New("service: a project sealer requires this transaction's proof for that project")
		}
		if lookup == nil {
			return nil, errors.New("service: value operations require a keyring")
		}
		if opened != nil {
			return opened, nil
		}
		sealer, err := lookup.Sealer(ctx, func(ctx context.Context) ([]crypto.WrappedKey, error) {
			return keyring.ProjectVersionsIn(ctx, keys, az, authorized, scope.Org, scope.Project)
		})
		if errors.Is(err, crypto.ErrNoKey) {
			return nil, errNoProjectKey
		}
		opened = sealer
		return sealer, err
	}
}
