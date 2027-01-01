// Package tx owns the transactional boundary (system-architecture ADR
// § Transaction boundary). Publish-class writes run SERIALIZABLE on postgres
// and BEGIN IMMEDIATE on sqlite; the retried unit is the whole closure, and
// no external effect (adapter push, SSE emit, response write) may escape
// before commit — effects are emitted after Write returns nil.
//
// This package is also where authorization meets the transaction: every
// attempt mints a fresh transaction token, builds the resolution surface
// (internal/store/authn) on the attempt's own transaction, and hands the
// closure a TxAuthorizer bound to both. Proofs minted inside an attempt die
// with it — the token is invalidated at commit or rollback, so a proof
// cannot outlive its transaction or leak into a retry attempt.
package tx

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	sqlite "modernc.org/sqlite"
	sqlitelib "modernc.org/sqlite/lib"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// Ops-spec bounds: an initial try plus 3 retry attempts with jittered
// 10/50/250 ms backoff (one delay per retry); a 15 s overall deadline clamps
// cumulative sqlite busy waits (busy_timeout bounds each lock wait, not the
// transaction).
var backoff = [...]time.Duration{10 * time.Millisecond, 50 * time.Millisecond, 250 * time.Millisecond}

const attempts = len(backoff) + 1

const deadline = 15 * time.Second

// WriteFn is one write-transaction attempt: full repositories plus the
// authorizer minting proofs valid exactly for this attempt.
type WriteFn func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error

// WriteResultFn is one result-bearing write-transaction attempt. Returned
// values must be detached data: repositories, authorizers, proofs, and other
// attempt-owned references must not escape the closure.
type WriteResultFn[T any] func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) (T, error)

// ReadFn is one read-transaction attempt: read-only repositories plus the
// attempt's authorizer. There is no proof-free read path — authorization is
// evaluated in-transaction (permission-model ADR), so reads transact too.
type ReadFn func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error

const serializationLockNamespace int32 = 1212760911

var errRetriesExhausted = errors.New("retries exhausted")

// contendedRounds bounds how many times WriteContended starts its retries again.
const contendedRounds = 5

// Write runs fn inside a write transaction with bounded retries. Retry
// exhaustion surfaces as a loud failure wrapping the last error — never an
// infinite loop or a silent drop.
func Write(ctx context.Context, db *store.DB, fn WriteFn) error {
	_, err := WriteResult(ctx, db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) (struct{}, error) {
		return struct{}{}, fn(ctx, r, az)
	})
	return err
}

// WriteSerialized is Write with a cross-instance admission lock acquired
// before postgres begins the SERIALIZABLE transaction. It is for rare
// control-plane mutations that update a shared row after authorization reads:
// a row lock taken inside the transaction is too late because waiters already
// own stale snapshots and must abort when the shared row changes. SQLite's
// BEGIN IMMEDIATE already provides the same admission ordering.
//
// Names are hashed only to fit postgres's two-int advisory-lock API. A hash
// collision merely serializes two uncommon operations; it cannot admit an
// unsafe interleaving.
func WriteSerialized(ctx context.Context, db *store.DB, name string, fn WriteFn) error {
	return retryLoop(ctx, db.Engine(), func(ctx context.Context) error {
		if db.Engine() != store.EnginePostgres {
			return writeOnce(ctx, db, fn)
		}
		return writePostgresSerializedOnce(ctx, db, serializationKey(name), fn)
	})
}

// CallDeadline bounds one Write, Read or WriteContended call. A caller making
// several of them for one request wraps them in it to keep that bound.
const CallDeadline = deadline

// WriteContended is WriteSerialized for a mutation that must not be held up by
// the named lock or given up on early. It waits at most lockWait, once, for the
// lock, so a stuck owner on another node cannot stall it, and then writes
// without it: the lock only avoids aborts, SERIALIZABLE still decides what may
// commit. Retry exhaustion, which conflicts with unrelated writers on shared
// index pages can still cause, starts another round, up to contendedRounds, all
// within one transaction deadline.
func WriteContended(ctx context.Context, db *store.DB, name string, lockWait time.Duration, fn WriteFn) error {
	if db.Engine() != store.EnginePostgres {
		return Write(ctx, db, fn)
	}
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	var err error
	// One wait budget for the whole call, however many attempts it takes.
	waitUntil := time.Now().Add(lockWait)
	stuck := false
	for range contendedRounds {
		err = retryLoop(ctx, db.Engine(), func(ctx context.Context) error {
			if stuck || !time.Now().Before(waitUntil) {
				return writeOnce(ctx, db, fn)
			}
			lockCtx, cancel := context.WithDeadline(ctx, waitUntil)
			pgtx, err := db.BeginPostgresSerialized(lockCtx, serializationLockNamespace, serializationKey(name))
			stuck = lockCtx.Err() != nil
			cancel()
			if err != nil {
				if stuck && ctx.Err() == nil {
					return writeOnce(ctx, db, fn)
				}
				return err
			}
			return writePostgresHeld(ctx, db, pgtx, fn)
		})
		if !errors.Is(err, errRetriesExhausted) {
			break
		}
	}
	return err
}

func serializationKey(name string) int32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return int32(h.Sum32())
}

// WriteResult runs fn inside a write transaction with bounded retries and
// returns only the value produced by the attempt whose transaction committed.
// Values from rolled-back attempts are discarded, including when Commit itself
// reports the retryable failure.
func WriteResult[T any](ctx context.Context, db *store.DB, fn WriteResultFn[T]) (T, error) {
	return retryResult(ctx, db.Engine(), func(ctx context.Context) (T, error) {
		var result T
		err := writeOnce(ctx, db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			var err error
			result, err = fn(ctx, r, az)
			return err
		})
		return result, err
	})
}

// retryResult publishes an attempt's result only when the complete attempt —
// including commit — succeeds. Keeping this boundary separate makes commit
// failure injection deterministic without driver-specific fault hooks.
func retryResult[T any](ctx context.Context, engine store.Engine, attemptFn func(context.Context) (T, error)) (T, error) {
	var committed T
	err := retryLoop(ctx, engine, func(ctx context.Context) error {
		attemptResult, err := attemptFn(ctx)
		if err != nil {
			return err
		}
		committed = attemptResult
		return nil
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return committed, nil
}

// Read runs fn inside a read-only transaction with the same bounded-retry
// machinery (sqlite can return SQLITE_BUSY on the read pool; postgres
// read-only transactions can still be cancelled).
func Read(ctx context.Context, db *store.DB, fn ReadFn) error {
	return retryLoop(ctx, db.Engine(), func(ctx context.Context) error {
		return readOnce(ctx, db, fn)
	})
}

// retryLoop is the engine-agnostic bounded-retry machinery, separated from
// the driver plumbing so its attempt accounting is unit-testable.
func retryLoop(ctx context.Context, engine store.Engine, attemptFn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	var last error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			d := backoff[attempt-1]
			// Equal jitter in [d/2, d).
			d = d/2 + rand.N(d/2)
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return fmt.Errorf("tx: deadline while retrying: %w", errors.Join(ctx.Err(), last))
			}
		}
		err := attemptFn(ctx)
		if err == nil {
			return nil
		}
		if !retryable(engine, err) {
			return err
		}
		last = err
	}
	return fmt.Errorf("tx: %w after %d attempts: %w", errRetriesExhausted, attempts, last)
}

func writeOnce(ctx context.Context, db *store.DB, fn WriteFn) error {
	tok := authz.NewTxToken()
	defer tok.Invalidate() // the proof dies with the attempt, success or not

	if db.Engine() == store.EnginePostgres {
		return writePostgresOnce(ctx, db, tok, fn)
	}
	// sqlite: the write pool's DSN carries _txlock=immediate, so BeginTx
	// opens BEGIN IMMEDIATE — write intent acquired before reads.
	sqtx, err := db.BeginSQLite(ctx, false)
	if err != nil {
		return err
	}
	defer sqtx.Rollback()
	if err := store.GuardSQLiteSingletonLease(ctx, sqtx); err != nil {
		_ = sqtx.Rollback()
		return err
	}
	if err := store.GuardSQLiteGeneration(ctx, sqtx); err != nil {
		return err
	}
	az := authz.NewTxAuthorizer(authn.NewSQLite(sqtx), tok)
	err = fn(db.WithinTransaction(ctx, nil, sqtx), store.SQLiteTxRepos(sqtx, tok), az)
	if err != nil {
		_ = sqtx.Rollback()
	} else {
		err = sqtx.Commit()
	}
	return settleDenials(ctx, db, az, err)
}

func writePostgresOnce(ctx context.Context, db *store.DB, tok *authz.TxToken, fn WriteFn) error {
	pgtx, err := db.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return err
	}
	az, err := runPostgresTransaction(ctx, db, pgtx, tok, fn)
	if az == nil {
		return err
	}
	return settleDenials(ctx, db, az, err)
}

func runPostgresTransaction(ctx context.Context, db *store.DB, pgtx *store.PostgresTransaction, tok *authz.TxToken, fn WriteFn) (*authz.TxAuthorizer, error) {
	defer pgtx.Rollback(ctx)
	if err := store.GuardPGSingletonLease(ctx, pgtx); err != nil {
		_ = pgtx.Rollback(ctx)
		return nil, err
	}
	if err := store.GuardPGGeneration(ctx, pgtx); err != nil {
		return nil, err
	}
	az := authz.NewTxAuthorizer(authn.NewPG(pgtx), tok)
	err := fn(db.WithinTransaction(ctx, pgtx, nil), store.PGTxRepos(pgtx, tok), az)
	if err != nil {
		_ = pgtx.Rollback(ctx)
	} else {
		err = pgtx.Commit(ctx)
	}
	return az, err
}

func writePostgresSerializedOnce(ctx context.Context, db *store.DB, key int32, fn WriteFn) error {
	pgtx, err := db.BeginPostgresSerialized(ctx, serializationLockNamespace, key)
	if err != nil {
		return err
	}
	return writePostgresHeld(ctx, db, pgtx, fn)
}

// writePostgresHeld runs one attempt on a transaction that owns a named lock.
func writePostgresHeld(ctx context.Context, db *store.DB, pgtx *store.PostgresTransaction, fn WriteFn) error {
	tok := authz.NewTxToken()
	defer tok.Invalidate()
	az, err := runPostgresTransaction(ctx, db, pgtx, tok, fn)
	if az == nil {
		return err
	}
	// Commit/rollback already released the named owner before denial flushing.
	return settleDenials(ctx, db, az, err)
}

func readOnce(ctx context.Context, db *store.DB, fn ReadFn) error {
	tok := authz.NewTxToken()
	defer tok.Invalidate()

	if db.Engine() == store.EnginePostgres {
		// REPEATABLE READ, not the server default: a proof certifies what
		// authorize() saw, so chain resolution, grant evaluation and the
		// store read must observe ONE snapshot. Under READ COMMITTED each
		// statement takes a fresh snapshot, and a grant revoked between the
		// grant lookup and the store query would leave the minted proof
		// certifying a policy no single snapshot ever held. It also matches
		// sqlite's WAL reader snapshot, so the engines agree.
		pgtx, err := db.BeginPostgres(ctx, pgx.TxOptions{
			IsoLevel:   pgx.RepeatableRead,
			AccessMode: pgx.ReadOnly,
		})
		if err != nil {
			return err
		}
		defer pgtx.Rollback(ctx)
		if err := store.GuardPGGeneration(ctx, pgtx); err != nil {
			return err
		}
		az := authz.NewTxAuthorizer(authn.NewPG(pgtx), tok)
		err = fn(db.WithinTransaction(ctx, pgtx, nil), store.PGTxReadRepos(pgtx, tok), az)
		if err != nil {
			_ = pgtx.Rollback(ctx)
		} else {
			err = pgtx.Commit(ctx)
		}
		return settleDenials(ctx, db, az, err)
	}
	// sqlite: plain deferred BEGIN on the read pool (its DSN carries no
	// _txlock=immediate, so a held read transaction never takes write
	// intent); the narrowed ReadRepos interface keeps writes out at compile
	// time.
	sqtx, err := db.BeginSQLite(ctx, true)
	if err != nil {
		return err
	}
	defer sqtx.Rollback()
	if err := store.GuardSQLiteGeneration(ctx, sqtx); err != nil {
		return err
	}
	az := authz.NewTxAuthorizer(authn.NewSQLite(sqtx), tok)
	err = fn(db.WithinTransaction(ctx, nil, sqtx), store.SQLiteTxReadRepos(sqtx, tok), az)
	if err != nil {
		_ = sqtx.Rollback()
	} else {
		err = sqtx.Commit()
	}
	return settleDenials(ctx, db, az, err)
}

// settleDenials makes every denial the attempt captured durable BEFORE the
// attempt's outcome reaches the caller (audit-model ADR § Denials: the
// denial event is durable before the error response is sent; no async path
// exists). The attempt's transaction is already rolled back or committed —
// ordering that matters on sqlite, whose single write connection must be
// free before the flush transaction begins.
//
//   - Retryable attempt errors skip the flush: the retry re-runs
//     authorize(), which re-captures; flushing here would duplicate events.
//   - A flush failure is returned as a loud error wrapping both causes,
//     never the uniform denial — a denial response without its durable
//     record is exactly what fail-closed forbids (the A4 induced-commit-
//     failure criterion).
func settleDenials(ctx context.Context, db *store.DB, az *authz.TxAuthorizer, attemptErr error) error {
	return settleDenialResult(ctx, db.Engine(), az, attemptErr, func(ctx context.Context, denials []authz.Denial) error { return flushOnce(ctx, db, denials) })
}

// settleDenialResult confirms committed dedicated ownership, or durably flushes
// captured refusals after rollback. Retryable attempts receive no commit receipt.
func settleDenialResult(ctx context.Context, engine store.Engine, az *authz.TxAuthorizer, attemptErr error, flush func(context.Context, []authz.Denial) error) error {
	if attemptErr == nil {
		az.CommittedRefusalReceipt(ctx)
	}
	if attemptErr != nil && retryable(engine, attemptErr) {
		return attemptErr // the retry re-runs authorize() and re-captures
	}
	if cerr := az.DenialCaptureError(); cerr != nil {
		// A denial existed but could not even be captured: same fail-closed
		// posture as a flush failure — loud, never the uniform denial.
		return fmt.Errorf("tx: denial audit record not durable — refusing to answer (capture: %w; suppressed outcome: %v)", cerr, attemptErr)
	}
	denials := az.PendingDenials()
	if len(denials) == 0 {
		return attemptErr
	}
	// A caller that hangs up must not take a network refusal's record with it:
	// retryLoop's own deadline still bounds the work.
	if hasNetworkRefusal(denials) {
		ctx = context.WithoutCancel(ctx)
	}
	flushErr := retryLoop(ctx, engine, func(ctx context.Context) error {
		return flush(ctx, denials)
	})
	if flushErr != nil {
		// The suppressed outcome is reported as TEXT (%v), deliberately not
		// wrapped: keeping ErrNotFound/ErrUnauthorized in the chain would let
		// the response layer render the uniform denial after all — exactly
		// the unrecorded-denial answer fail-closed forbids.
		return fmt.Errorf("tx: denial audit record not durable — refusing to answer (flush: %w; suppressed outcome: %v)", flushErr, attemptErr)
	}
	for _, denial := range denials {
		// A machine caller pays for each row that refusing it access wrote. Other
		// captured rows belong to a caller that passed authorization, whose
		// operation has its own budget.
		switch denial.Event.Type {
		case audit.EventGrantDenied, audit.EventAuthArtifactClassRefused, audit.EventKeyRevealGateAttempt:
			if denial.Event.Outcome != audit.OutcomeSuccess {
				operation.ChargeRefusal(ctx)
			}
		}
		if denial.Recorded != nil {
			denial.Recorded()
		}
		if audit.IsDedicatedRefusal(denial.Event) {
			audit.MarkDedicatedRefusal(ctx)
		}
	}
	return attemptErr
}

// flushOnce writes the captured denials through the resolution surface's
// pinned write paths (authn.WriteDenial) in one dedicated transaction.
func flushOnce(ctx context.Context, db *store.DB, denials []authz.Denial) error {
	captured := make([]authn.CapturedDenial, len(denials))
	for i, d := range denials {
		captured[i] = authn.CapturedDenial{Event: d.Event, Trail: d.Trail, Scope: d.Scope, Network: d.Network}
	}
	if !hasNetworkRefusal(denials) {
		return writeDenialsOnce(ctx, db, pgx.Serializable, func(ctx context.Context, w *authn.Resolver) error {
			for _, d := range captured {
				if err := w.WriteDenial(ctx, d.Event, d.Trail, d.Scope); err != nil {
					return err
				}
			}
			return nil
		})
	}
	// Anyone holding a refused token can produce these at will, so they share
	// one connection. The batch outlives any one caller, hence its own deadline.
	return db.NetworkRefusals().Do(ctx, captured, func(items []any) error {
		var batch []authn.CapturedDenial
		for _, item := range items {
			batch = append(batch, item.([]authn.CapturedDenial)...)
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deadline)
		defer cancel()
		return writeDenialsOnce(ctx, db, pgx.ReadCommitted, func(ctx context.Context, w *authn.Resolver) error {
			return w.RecordDenials(ctx, batch)
		})
	})
}

func hasNetworkRefusal(denials []authz.Denial) bool {
	return slices.ContainsFunc(denials, func(d authz.Denial) bool { return d.Network != nil })
}

// SealNetworkRefusals writes the network-refusal summaries that are due.
func SealNetworkRefusals(ctx context.Context, db *store.DB) error {
	return retryLoop(ctx, db.Engine(), func(ctx context.Context) error {
		return writeDenialsOnce(ctx, db, pgx.ReadCommitted, func(ctx context.Context, w *authn.Resolver) error {
			return w.SealNetworkRefusals(ctx)
		})
	})
}

// writeDenialsOnce runs one proof-free audit transaction. The network-refusal
// writers read committed data: they queue on their lock, where serializable
// would fail all but one of the nodes counting at the same time.
func writeDenialsOnce(ctx context.Context, db *store.DB, iso pgx.TxIsoLevel, fn func(context.Context, *authn.Resolver) error) error {
	if db.Engine() == store.EnginePostgres {
		pgtx, err := db.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: iso})
		if err != nil {
			return err
		}
		defer pgtx.Rollback(ctx)
		if err := fn(ctx, authn.NewPG(pgtx)); err != nil {
			_ = pgtx.Rollback(ctx)
			return err
		}
		return pgtx.Commit(ctx)
	}
	sqtx, err := db.BeginSQLite(ctx, false)
	if err != nil {
		return err
	}
	defer sqtx.Rollback()
	if err := fn(ctx, authn.NewSQLite(sqtx)); err != nil {
		_ = sqtx.Rollback()
		return err
	}
	return sqtx.Commit()
}

// retryable classifies engine-specific transient serialization failures:
// postgres SQLSTATE 40001 (serialization_failure) / 40P01 (deadlock_detected);
// sqlite SQLITE_BUSY / SQLITE_LOCKED including extended codes such as
// SQLITE_BUSY_SNAPSHOT.
func retryable(engine store.Engine, err error) bool {
	// A caller that has itself classified an error as a transient race — the
	// SCIM provisioning create's identity-uniqueness loser, today — opts in
	// explicitly. The engine cannot tell that race from a real conflict:
	// postgres answers both 23505, and widening the classifier to every unique
	// violation would make a genuine duplicate spin the full retry budget.
	if errors.Is(err, store.ErrRetrySerialization) {
		return true
	}
	if engine == store.EnginePostgres {
		return store.IsPostgresSerializationFailure(err)
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		primary := se.Code() & 0xff
		return primary == sqlitelib.SQLITE_BUSY || primary == sqlitelib.SQLITE_LOCKED
	}
	return false
}
