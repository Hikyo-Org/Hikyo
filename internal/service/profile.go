package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// AccountProfile is the authenticated holder's profile. Username and display
// name are editable (ProfileUpdate); Email is read-only, nil when none. When
// EmailVerified it is the login email, written only by verified local sign-up
// (#608) and never here; otherwise it is a legacy contact address, display-only
// and never used to sign in. It is never a recovery or linking identifier.
type AccountProfile struct {
	Username         string
	DisplayName      string
	Email            *string
	EmailVerified    bool
	Managed          bool
	UsernameEditable bool
}

// ProfileUpdate is everything the profile surface may change. It carries no
// email by construction.
type ProfileUpdate struct {
	Username    string
	DisplayName string
}

// MyProfile reads the authenticated account's editable names and read-only email.
func (s *Auth) MyProfile(ctx context.Context, presented string) (AccountProfile, error) {
	var out AccountProfile
	err := tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		id, err := az.Authenticate(ctx, presented, s.now())
		if err != nil {
			return err
		}
		account, err := az.AccountByPrincipal(ctx, id.Principal)
		if err != nil {
			return err
		}
		profile, err := az.AccountProfile(ctx, account.ID)
		if err != nil {
			return err
		}
		out = AccountProfile(profile)
		return nil
	})
	return out, err
}

// validateAccountProfile checks the names of a new account.
func validateAccountProfile(profile ProfileUpdate) error {
	if err := validateProfileText(profile); err != nil {
		return err
	}
	return refuseDirectionControls(profile, AccountProfile{})
}

// refuseDirectionControls checks names that differ from the stored ones, so a
// name stored before the rule existed does not block an unrelated edit.
func refuseDirectionControls(profile ProfileUpdate, stored AccountProfile) error {
	if profile.Username != stored.Username && hasDirectionControl(profile.Username) {
		return fmt.Errorf("%w: username contains a text direction control", domain.ErrInvalid)
	}
	if profile.DisplayName != stored.DisplayName && hasDirectionControl(profile.DisplayName) {
		return fmt.Errorf("%w: display name contains a text direction control", domain.ErrInvalid)
	}
	return nil
}

// refuseAtUsername is the one rule that keeps every username reachable by
// username: sign-in and recovery treat an identifier containing "@" as an email
// address only, so an account holding such a username could never be found by
// it. Every path that writes a username applies it.
func refuseAtUsername(username string) error {
	if strings.Contains(username, "@") {
		return fmt.Errorf("%w: username must not contain @", domain.ErrInvalid)
	}
	return nil
}

// validateProfileText rejects malformed or out-of-bounds editable names.
func validateProfileText(profile ProfileUpdate) error {
	for label, value := range map[string]string{"username": profile.Username, "display name": profile.DisplayName} {
		if !utf8.ValidString(value) || strings.TrimSpace(value) != value || len(value) > 256 {
			return fmt.Errorf("%w: %s must be valid text with no surrounding whitespace and at most 256 bytes", domain.ErrInvalid, label)
		}
		for _, r := range value {
			if unicode.IsControl(r) {
				return fmt.Errorf("%w: %s contains a control character", domain.ErrInvalid, label)
			}
		}
	}
	if err := refuseAtUsername(profile.Username); err != nil {
		return err
	}
	if profile.Username == "" {
		return fmt.Errorf("%w: username is required", domain.ErrInvalid)
	}
	return nil
}

// Username change attempts per clock hour, per account and for the whole instance.
const (
	usernameChangesPerHour         = 10
	usernameChangesPerHourInstance = 100
)

// chargeUsernameChange counts one attempt in the datastore, so the limit holds
// across replicas and restarts.
func (s *Auth) chargeUsernameChange(ctx context.Context, principal domain.PrincipalID, accountID string) error {
	coord := s.DB.Coordination()
	now := s.now().UTC()
	// Keyed by the window's end: the HA sweep drops counters by window_start.
	window := now.Truncate(time.Hour).Add(time.Hour)
	limited := &admission.RateLimitedError{Cause: fmt.Errorf("%w: service: too many username changes", admission.ErrOverloaded), Wait: window.Sub(now)}
	for _, bucket := range []struct {
		subject string
		limit   int64
		scope   string
	}{
		{string(principal), usernameChangesPerHour, "account"},
		{"instance", usernameChangesPerHourInstance, "instance"},
	} {
		count, err := coord.BumpWindow(ctx, "username-change", bucket.subject, window)
		if err != nil {
			return err
		}
		if count <= bucket.limit {
			continue
		}
		if count == bucket.limit+1 {
			// Only this attempt records the crossing, so a disconnect must not drop it.
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tx.CallDeadline)
			defer cancel()
			err = tx.Write(recordCtx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
				event, err := newAuditEvent(ctx, audit.EventAuthThrottleCrossed, principal, audit.Object{Type: "account", ID: accountID}, audit.OutcomeFailure, "",
					audit.Payload{"scope": bucket.scope, "subject_resolved": true, "account_id": accountID})
				if err != nil {
					return err
				}
				return az.RecordAuthEvent(ctx, event)
			})
			if err != nil {
				return err
			}
		}
		return limited
	}
	return nil
}

// UpdateMyProfile requires fresh proof for username changes and preserves sessions: no credential,
// assurance, immutable principal, or grant changes. Provider subject keys and
// SCIM-owned names are never rewritten through this surface.
func (s *Auth) UpdateMyProfile(ctx context.Context, presented string, profile ProfileUpdate, proof string) (AccountProfile, error) {
	if err := validateProfileText(profile); err != nil {
		return AccountProfile{}, err
	}
	// Resolve self before the proof helper's host-local empty-bearer exemption.
	before, err := s.MyProfile(ctx, presented)
	if err != nil {
		return AccountProfile{}, err
	}
	var evidence ReauthEvidence
	hasEvidence := before.Username != profile.Username
	if hasEvidence {
		evidence, err = s.VerifyReauthProof(ctx, presented, proof)
		if err != nil {
			if err == ErrReauthProofRequired {
				err = domain.ErrUnauthenticated
			}
			return AccountProfile{}, err
		}
		// Outside the write transaction: a retry must not count twice.
		self, err := s.Identity(ctx, presented)
		if err != nil {
			return AccountProfile{}, err
		}
		var accountID string
		err = tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
			account, err := az.AccountByPrincipal(ctx, self.Principal)
			accountID = account.ID
			return err
		})
		if err != nil {
			return AccountProfile{}, err
		}
		// A managed account is always refused, so it spends nobody's allowance.
		if !before.Managed {
			if err := s.chargeUsernameChange(ctx, self.Principal, accountID); err != nil {
				return AccountProfile{}, err
			}
		}
	}
	var out AccountProfile
	var takenBy domain.PrincipalID
	var takenAccount string
	err = tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		id, err := az.Authenticate(ctx, presented, s.now())
		if err != nil {
			return err
		}
		if err := az.LockTargetPrincipal(ctx, id.Principal); err != nil {
			return err
		}
		account, err := az.AccountByPrincipal(ctx, id.Principal)
		if err != nil {
			return err
		}
		current, err := az.AccountProfile(ctx, account.ID)
		if err != nil {
			return err
		}
		if current.Managed && (current.Username != profile.Username || current.DisplayName != profile.DisplayName) {
			return domain.ErrUnauthorized
		}
		if err := refuseDirectionControls(profile, AccountProfile(current)); err != nil {
			return err
		}
		if current.Username != profile.Username {
			if !hasEvidence || !current.UsernameEditable {
				return domain.ErrUnauthenticated
			}
			if err := s.ConsumeReauthEvidence(ctx, az, evidence, id.Principal); err != nil {
				return err
			}
		}
		next := authz.AccountProfile{Username: profile.Username, DisplayName: profile.DisplayName, Email: current.Email, EmailVerified: current.EmailVerified, Managed: current.Managed, UsernameEditable: current.UsernameEditable}
		if err := az.UpdateAccountProfile(ctx, account.ID, next); err != nil {
			if errors.Is(err, domain.ErrConflict) {
				takenBy, takenAccount = id.Principal, account.ID
			}
			return err
		}
		event, err := newAuditEvent(ctx, audit.EventAuthProfileUpdated, id.Principal, audit.Object{Type: "account", ID: account.ID}, audit.OutcomeSuccess, "", audit.Payload{"account_id": account.ID})
		if err != nil {
			return err
		}
		if err := az.RecordAuthEvent(ctx, event); err != nil {
			return err
		}
		out = AccountProfile(next)
		return nil
	})
	if takenAccount != "" && errors.Is(err, domain.ErrConflict) {
		// Its own transaction: the refused rename has rolled back.
		if auditErr := s.recordRefusedRename(ctx, takenBy, takenAccount); auditErr != nil {
			return AccountProfile{}, auditErr
		}
	}
	return out, err
}

func (s *Auth) recordRefusedRename(ctx context.Context, principal domain.PrincipalID, accountID string) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tx.CallDeadline)
	defer cancel()
	return tx.Write(recordCtx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		event, err := newAuditEvent(ctx, audit.EventAuthProfileUpdated, principal, audit.Object{Type: "account", ID: accountID}, audit.OutcomeFailure, "", audit.Payload{"account_id": accountID})
		if err != nil {
			return err
		}
		return az.RecordAuthEvent(ctx, event)
	})
}
