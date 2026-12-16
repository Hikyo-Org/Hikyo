package isolation

import (
	"context"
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
		if auth.Admission.AccountDelay("Unknown@example.com") <= 0 {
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
		for i, attempt := range attempts {
			if err := attempt(t.Context()); !errors.Is(err, admission.ErrOverloaded) {
				t.Fatalf("identifier %d after alternating failures = %v, want overload", i, err)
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
}

func newCountingShared() *countingShared {
	return &countingShared{calls: map[string]int{}, failures: map[string]int64{}, last: map[string]time.Time{}}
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
	return n, f.last[subject], time.Now(), ok, nil
}

func (f *countingShared) RecordAccountFailure(_ context.Context, subject string, now time.Time) (int64, error) {
	f.count("RecordAccountFailure")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[subject]++
	f.last[subject] = now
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
