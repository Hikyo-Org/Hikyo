package isolation

import (
	"context"
	"errors"
	"strings"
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
