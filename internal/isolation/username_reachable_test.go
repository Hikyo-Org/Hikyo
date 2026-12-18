package isolation

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Sign-in and recovery read an identifier containing "@" as an email address
// only, so a username holding one could never be reached by it. The host-local
// privacy correction applies the sign-up username rule and leaves the account
// as it was.
func TestPrivacyCorrectionRefusesAtSignUsername(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		factorAdmin := bootstrapFactorAdmin(t, db)
		principal := string(factorAdmin.boot.PrincipalID)
		if _, err := factorAdmin.auth.CorrectPrivacySubject(t.Context(), principal, "alice@example.test", "Alice"); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("correcting to a username with @ = %v, want invalid", err)
		}
		if got := queryString(t, db, "SELECT username FROM accounts WHERE principal_id='"+principal+"'"); got != "factor-admin" {
			t.Fatalf("a refused correction changed the username to %q", got)
		}
		if _, err := factorAdmin.auth.CorrectPrivacySubject(t.Context(), principal, "alice-corrected", "Alice"); err != nil {
			t.Fatalf("a username without @ must still correct: %v", err)
		}
	})
}

// The threshold-crossing audit names the account the attempt selected. Here the
// address is released between the attempt's lookup and its audit, as a privacy
// erasure followed by a new signup would: a second lookup would find nothing (or
// a successor) and misattribute the event.
func TestThrottleCrossingNamesTheSelectedAccount(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		factorAdmin := bootstrapFactorAdmin(t, db)
		auth := factorAdmin.auth
		execRaw(t, db, "UPDATE accounts SET email='User@example.test', email_verified_at=created_at WHERE username='factor-admin'")
		accountID := queryString(t, db, "SELECT id FROM accounts WHERE username='factor-admin'")
		shared := newCountingShared()
		limiter := fixedClockLimiter(t)
		limiter.UseShared(shared, slog.New(slog.DiscardHandler))
		auth.Admission = limiter
		identifier := bucketSubject(identifierKey("User@example.test"))
		released := false
		shared.afterRecord = func(subject string, failures int64) {
			if subject == identifier && failures == admission.FailuresBeforeBackoff+1 && !released {
				released = true
				execRaw(t, db, "UPDATE accounts SET email=NULL, email_verified_at=NULL WHERE username='factor-admin'")
			}
		}
		for range admission.FailuresBeforeBackoff + 1 {
			if _, err := auth.LocalLogin(t.Context(), "User@example.test", "incorrect password", service.ArtifactCLI); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("failed email login = %v, want unauthenticated", err)
			}
		}
		if !released {
			t.Fatal("the identifier bucket never crossed, so the test did not exercise the audit")
		}
		payload := strings.ReplaceAll(queryString(t, db, "SELECT CAST(payload AS TEXT) FROM audit_instance_events WHERE type='auth.throttle_crossed' ORDER BY occurred_at DESC LIMIT 1"), " ", "")
		if !strings.Contains(payload, `"subject_resolved":true`) || !strings.Contains(payload, `"account_id":"`+accountID+`"`) {
			t.Fatalf("crossing payload = %s, want the selected account %s", payload, accountID)
		}
	})
}
