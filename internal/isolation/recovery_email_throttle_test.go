package isolation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// identifierKey is the limiter key of a presented identifier's own bucket:
// kind "identifier", NUL-framed (service.throttleKey).
func identifierKey(identifier string) string { return "\x00identifier\x00" + identifier }

func fixedClockLimiter(t *testing.T) *admission.Limiter {
	t.Helper()
	now := time.Now()
	limiter, err := admission.New(admission.Config{ArgonMemoryKiB: crypto.PasswordFloor.MemoryKiB, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return limiter
}

// Recovery shares login's canonical failure bucket: domain case variants of an
// address must not buy separate code guesses.
func TestRecoveryEmailCanonicalThrottle(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		auth := authService(t, db)
		auth.Admission = fixedClockLimiter(t)
		for _, email := range []string{"Unknown@EXAMPLE.COM", "Unknown@example.COM", "Unknown@Example.com", "Unknown@eXample.com", "Unknown@example.com", "Unknown@examplE.com"} {
			if _, err := auth.ConsumeRecoveryCode(t.Context(), email, "incorrect code"); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("failed recovery for %q = %v, want unauthenticated", email, err)
			}
		}
		if _, err := auth.ConsumeRecoveryCode(t.Context(), "Unknown@exAMPle.com", "incorrect code"); !errors.Is(err, admission.ErrOverloaded) {
			t.Fatalf("domain case bypass in recovery = %v, want overload", err)
		}
		if auth.Admission.AccountDelay(identifierKey("Unknown@example.com")) <= 0 {
			t.Fatal("canonical email failure bucket has no backoff")
		}
	})
}

// One account, several identifiers (username and email) across login and
// recovery: every failure lands in one account bucket, so alternating buys no
// extra guesses, and the refusal is the overload a single identifier gets.
func TestAccountThrottleSpansIdentifiers(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		factorAdmin := bootstrapFactorAdmin(t, db)
		auth := factorAdmin.auth
		execRaw(t, db, "UPDATE accounts SET email='User@example.test', email_verified_at=created_at WHERE username='factor-admin'")
		attempts := []func(context.Context) error{
			func(ctx context.Context) error {
				_, err := auth.LocalLogin(ctx, "factor-admin", "incorrect password", service.ArtifactCLI)
				return err
			},
			func(ctx context.Context) error {
				_, err := auth.LocalLogin(ctx, "User@example.test", "incorrect password", service.ArtifactCLI)
				return err
			},
			func(ctx context.Context) error {
				_, err := auth.ConsumeRecoveryCode(ctx, "factor-admin", "incorrect code")
				return err
			},
			func(ctx context.Context) error {
				_, err := auth.ConsumeRecoveryCode(ctx, "User@EXAMPLE.test", "incorrect code")
				return err
			},
		}
		auth.Admission = fixedClockLimiter(t)
		for i := range admission.FailuresBeforeBackoff + 1 {
			if err := attempts[i%len(attempts)](t.Context()); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("failure %d = %v, want unauthenticated", i+1, err)
			}
		}
		// Each identifier's own bucket holds only half the failures, but the
		// account bucket holds all six: the account is in backoff, so even the
		// correct password is refused through either identifier (and answers 401,
		// see TestAccountBackoffIsIndistinguishableFromUnknown).
		for _, id := range []string{"factor-admin", "User@example.test"} {
			if _, err := auth.LocalLogin(t.Context(), id, factorAdmin.password, service.ArtifactCLI); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("correct password via %q after alternating failures = %v, want refused", id, err)
			}
		}
	})
}

// A threshold crossing reached through the email identifier resolves the
// account for the audit event (the lookup used to be username-only).
func TestThrottleCrossingResolvesEmailAccount(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		factorAdmin := bootstrapFactorAdmin(t, db)
		auth := factorAdmin.auth
		execRaw(t, db, "UPDATE accounts SET email='User@example.test', email_verified_at=created_at WHERE username='factor-admin'")
		auth.Admission = fixedClockLimiter(t)
		for range admission.FailuresBeforeBackoff + 1 {
			if _, err := auth.LocalLogin(t.Context(), "User@EXAMPLE.test", "incorrect password", service.ArtifactCLI); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("failed email login = %v, want unauthenticated", err)
			}
		}
		payload := queryString(t, db, "SELECT CAST(payload AS TEXT) FROM audit_instance_events WHERE type='auth.throttle_crossed' ORDER BY occurred_at DESC LIMIT 1")
		compact := strings.ReplaceAll(payload, " ", "")
		accountID := queryString(t, db, "SELECT id FROM accounts WHERE username='factor-admin'")
		if !strings.Contains(compact, `"subject_resolved":true`) || !strings.Contains(compact, `"account_id":"`+accountID+`"`) {
			t.Fatalf("throttle crossing payload = %s, want a resolved subject and account %s", payload, accountID)
		}
	})
}

// countingShared is an in-memory admission.SharedStore that counts every call,
// so a test can compare the coordination work two attempts cost.
type countingShared struct {
	mu       sync.Mutex
	calls    map[string]int
	failures map[string]int64
	last     map[string]time.Time
	// clock models the datastore's now(): it advances only on a write, as two
	// consecutive RecordAccountFailure statements stamp different instants.
	clock time.Time
}

func newCountingShared() *countingShared {
	return &countingShared{calls: map[string]int{}, failures: map[string]int64{}, last: map[string]time.Time{}, clock: time.Now()}
}

func (f *countingShared) count(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[name]++
}

func (f *countingShared) snapshot() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.calls)
}

func (f *countingShared) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = map[string]int{}
}

func (f *countingShared) BumpWindow(context.Context, string, string, time.Time) (int64, error) {
	f.count("BumpWindow")
	return 1, nil
}

func (f *countingShared) AccountFailureState(_ context.Context, subject string) (int64, time.Time, time.Time, bool, error) {
	f.count("AccountFailureState")
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.failures[subject]
	return n, f.last[subject], f.clock, ok, nil
}

func (f *countingShared) RecordAccountFailure(_ context.Context, subject string, _ time.Time) (int64, error) {
	f.count("RecordAccountFailure")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[subject]++
	f.clock = f.clock.Add(time.Millisecond)
	f.last[subject] = f.clock
	return f.failures[subject], nil
}

func (f *countingShared) ClearAccount(_ context.Context, subject string) error {
	f.count("ClearAccount")
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.failures, subject)
	delete(f.last, subject)
	return nil
}

func (f *countingShared) remaining() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Values(f.failures))
}

// In HA mode every limiter call is a shared-store round trip, so a refused
// attempt against a real account must cost exactly the calls one against an
// unknown or malformed identifier does, or the work reveals existence.
func TestSharedLimiterWorkIsUniformForKnownAndUnknown(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		factorAdmin := bootstrapFactorAdmin(t, db)
		auth := factorAdmin.auth
		execRaw(t, db, "UPDATE accounts SET email='User@example.test', email_verified_at=created_at WHERE username='factor-admin'")
		shared := newCountingShared()
		limiter := fixedClockLimiter(t)
		limiter.UseShared(shared, slog.New(slog.DiscardHandler))
		auth.Admission = limiter
		flows := map[string]func(string) error{
			"login": func(id string) error {
				_, err := auth.LocalLogin(t.Context(), id, "incorrect password", service.ArtifactCLI)
				return err
			},
			"recovery": func(id string) error {
				_, err := auth.ConsumeRecoveryCode(t.Context(), id, "incorrect code")
				return err
			},
		}
		for name, flow := range flows {
			var want map[string]int
			for _, id := range []string{"factor-admin", "User@example.test", "nobody", "nobody@example.test", "not an@ address"} {
				shared.reset()
				if err := flow(id); !errors.Is(err, domain.ErrUnauthenticated) {
					t.Fatalf("%s %q = %v, want unauthenticated", name, id, err)
				}
				got := shared.snapshot()
				if want == nil {
					want = got
				}
				if !maps.Equal(got, want) {
					t.Fatalf("%s %q made limiter calls %v, want the same as a real account %v", name, id, got, want)
				}
			}
		}
	})
}

// A success clears the presented identifier's bucket and the account's, no
// other identifier's; unknown identifiers never charge a real account.
func TestAttemptBucketsClearOnSuccessAndIgnoreUnknown(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		factorAdmin := bootstrapFactorAdmin(t, db)
		auth := factorAdmin.auth
		execRaw(t, db, "UPDATE accounts SET email='User@example.test', email_verified_at=created_at WHERE username='factor-admin'")
		shared := newCountingShared()
		limiter := fixedClockLimiter(t)
		limiter.UseShared(shared, slog.New(slog.DiscardHandler))
		auth.Admission = limiter
		for range 2 {
			if _, err := auth.LocalLogin(t.Context(), "factor-admin", "incorrect password", service.ArtifactCLI); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatal(err)
			}
		}
		// username bucket 2, account bucket 2.
		if got := shared.remaining(); !slices.Equal(got, []int64{2, 2}) {
			t.Fatalf("buckets after two failures = %v, want [2 2]", got)
		}
		if _, err := auth.LocalLogin(t.Context(), "User@example.test", factorAdmin.password, service.ArtifactCLI); err != nil {
			t.Fatal(err)
		}
		// email bucket and account bucket cleared; the username bucket stays.
		if got := shared.remaining(); !slices.Equal(got, []int64{2}) {
			t.Fatalf("buckets after an email success = %v, want only the username bucket [2]", got)
		}
		auth.Admission = fixedClockLimiter(t)
		for range admission.FailuresBeforeBackoff + 1 {
			if _, err := auth.LocalLogin(t.Context(), "ghost@example.test", "incorrect password", service.ArtifactCLI); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatal(err)
			}
		}
		if _, err := auth.LocalLogin(t.Context(), "factor-admin", factorAdmin.password, service.ArtifactCLI); err != nil {
			t.Fatalf("an unknown identifier's failures throttled a real account: %v", err)
		}
	})
}

// The account (or stand-in) bucket is charged before the identifier's, so its
// backoff deadline never ends after the identifier's. In HA mode the datastore
// stamps each write with its own now(), so with the order swapped an unknown
// identifier retried exactly at its identifier deadline would still be refused
// by the later bucket, a 503 where a real account answers 401.
func TestAttemptBucketChargeOrder(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		auth := authService(t, db)
		shared := newCountingShared()
		limiter := fixedClockLimiter(t)
		limiter.UseShared(shared, slog.New(slog.DiscardHandler))
		auth.Admission = limiter
		attempt := func() error {
			_, err := auth.LocalLogin(t.Context(), "ghost@example.test", "incorrect password", service.ArtifactCLI)
			return err
		}
		for range admission.FailuresBeforeBackoff + 1 {
			if err := attempt(); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("failure = %v, want unauthenticated", err)
			}
		}
		// The identifier bucket's subject is the hex SHA-256 of the presented
		// string; its backoff is 1s at the first failure past the threshold.
		// Retry exactly at that deadline.
		sum := sha256.Sum256([]byte(identifierKey("ghost@example.test")))
		shared.mu.Lock()
		shared.clock = shared.last[hex.EncodeToString(sum[:])].Add(time.Second)
		shared.mu.Unlock()
		if err := attempt(); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("attempt at the identifier deadline = %v, want unauthenticated", err)
		}
	})
}

// A presented identifier is keyed in its own "identifier" kind, so one that
// imitates another kind's framing cannot share a bucket with the stand-in or
// the account key: every attempt below writes two fresh buckets and no count
// ever exceeds one.
func TestForgedIdentifierCannotShareAnotherBucket(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		factorAdmin := bootstrapFactorAdmin(t, db)
		auth := factorAdmin.auth
		shared := newCountingShared()
		limiter := fixedClockLimiter(t)
		limiter.UseShared(shared, slog.New(slog.DiscardHandler))
		auth.Admission = limiter
		accountID := queryString(t, db, "SELECT id FROM accounts WHERE username='factor-admin'")
		attempts := []string{"factor-admin", "ghost", "\x00unresolved\x00ghost", "\x00account\x00" + accountID, "\x00identifier\x00ghost", accountID}
		for i, id := range attempts {
			if _, err := auth.LocalLogin(t.Context(), id, "incorrect password", service.ArtifactCLI); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("login %q = %v, want unauthenticated", id, err)
			}
			got := shared.remaining()
			if len(got) != 2*(i+1) || got[len(got)-1] != 1 {
				t.Fatalf("after %q the buckets are %v, want %d buckets all at 1", id, got, 2*(i+1))
			}
		}
	})
}

// An account in account-wide backoff, reached through one identifier, answers a
// linked identifier exactly like a fresh unknown one (401, never the 429 that
// would reveal the link) and never verifies the real proof meanwhile.
func TestAccountBackoffIsIndistinguishableFromUnknown(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		factorAdmin := bootstrapFactorAdmin(t, db)
		auth := factorAdmin.auth
		execRaw(t, db, "UPDATE accounts SET email='User@example.test', email_verified_at=created_at WHERE username='factor-admin'")
		auth.Admission = fixedClockLimiter(t)
		for range admission.FailuresBeforeBackoff + 1 {
			if _, err := auth.LocalLogin(t.Context(), "factor-admin", "incorrect password", service.ArtifactCLI); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatal(err)
			}
		}
		// The username's own bucket is in backoff: 429, same as any unknown
		// identifier that has been throttled.
		if _, err := auth.LocalLogin(t.Context(), "factor-admin", factorAdmin.password, service.ArtifactCLI); !errors.Is(err, admission.ErrOverloaded) {
			t.Fatalf("own bucket in backoff = %v, want overload", err)
		}
		linked := map[string]func(string) error{
			"login": func(id string) error {
				_, err := auth.LocalLogin(t.Context(), id, factorAdmin.password, service.ArtifactCLI)
				return err
			},
			"recovery": func(id string) error {
				_, err := auth.ConsumeRecoveryCode(t.Context(), id, "incorrect code")
				return err
			},
		}
		for name, flow := range linked {
			errLinked := flow("User@example.test")
			errUnknown := flow("fresh@example.test")
			if !errors.Is(errLinked, domain.ErrUnauthenticated) || !errors.Is(errUnknown, domain.ErrUnauthenticated) || errLinked.Error() != errUnknown.Error() {
				t.Fatalf("%s: linked identifier in account backoff = %v, fresh unknown = %v, want the same 401", name, errLinked, errUnknown)
			}
		}
		// The correct password was refused above (login ran with it): the real
		// proof is not accepted while the account is in backoff, and the refusal
		// carries the account-backoff cause, not a password failure.
		cause := queryString(t, db, "SELECT CAST(payload AS TEXT) FROM audit_instance_events WHERE type='auth.login' AND CAST(payload AS TEXT) LIKE '%account-backoff%' ORDER BY occurred_at DESC LIMIT 1")
		if !strings.Contains(cause, "account-backoff") {
			t.Fatalf("login audit payload = %s, want the account-backoff cause", cause)
		}
	})
}
