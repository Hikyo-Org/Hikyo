package service

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Only the runtime worker derives this metadata from authenticated snapshots.
// Apply reads it atomically inside its final transaction, never acquiring the
// worker mutex or minting runtime payload authority on the request stack.
type selfConfigOriginReview struct {
	owner, incarnation, oldSnapshot, candidateSnapshot string
	generation, candidateRevision                      int64
	oldOrigin, candidateOrigin                         string
	// tlsCause is the downgrade audit cause, "" when there is nothing to audit.
	tlsCause string
}

type selfConfigRepairOrigin struct {
	owner, incarnation, origin string
}

// RecordRepairOrigin records the RP of a validated, app-owned repair graph for
// an unconfigured joining node. It grants no active bundle or acknowledgement.
// A network caller cannot replace this evidence with a claimed request origin.
func (s *SelfConfig) RecordRepairOrigin(ctx context.Context, origin string) error {
	if operation.IsNetwork(ctx) {
		return domain.ErrUnauthorized
	}
	if _, ok := selfConfigRPHost(origin); !ok {
		return domain.ErrInvalid
	}
	owner, incarnation, err := s.DB.RecoveryIdentity()
	if err != nil {
		return err
	}
	s.repairOrigin.Store(&selfConfigRepairOrigin{owner: owner, incarnation: incarnation, origin: origin})
	return nil
}

func (s *SelfConfig) prepareOriginReview(ctx context.Context, binding store.SelfConfigBinding, job store.SelfConfigJob, candidate *runtimeconfig.Bundle) error {
	active := s.installed.Load()
	var previous *runtimeconfig.Bundle
	var oldOrigin string
	if active != nil && active.owner == binding.OwnerInstanceID && active.incarnation == binding.Incarnation {
		// A failed installation can leave the usable graph behind the durable
		// target. Retrying that target still retires this graph's RP hostname.
		previous = active.bundle
		oldOrigin = previous.OwnerValues()["HIKYO_EXTERNAL_ORIGIN"]
		// A replica behind a partial first rollout serves no origin while the
		// committed target may hold one. Leaving it out is still a removal.
		if oldOrigin == "" && candidate.OwnerValues()["HIKYO_EXTERNAL_ORIGIN"] == "" {
			desired, err := s.prepareRuntimeSnapshot(ctx, binding, binding.DesiredSnapshotID, binding.DesiredRevision)
			if err != nil {
				return err
			}
			oldOrigin = desired.OwnerValues()["HIKYO_EXTERNAL_ORIGIN"]
		}
	} else if repair := s.repairOrigin.Load(); repair != nil && repair.owner == binding.OwnerInstanceID && repair.incarnation == binding.Incarnation {
		oldOrigin = repair.origin
	} else {
		// A restored/suspended instance keeps no active outbound bundle. Read
		// its retained desired policy here so recovery does not depend on
		// stale process environment or on resuming outgoing work first.
		var err error
		previous, err = s.prepareRuntimeSnapshot(ctx, binding, binding.DesiredSnapshotID, binding.DesiredRevision)
		if err != nil {
			return err
		}
		oldOrigin = previous.OwnerValues()["HIKYO_EXTERNAL_ORIGIN"]
	}
	cause, err := s.tlsDowngrade(ctx, binding, previous, candidate)
	if err != nil {
		return err
	}
	s.originReview.Store(&selfConfigOriginReview{tlsCause: cause, owner: binding.OwnerInstanceID, incarnation: binding.Incarnation,
		oldSnapshot: binding.DesiredSnapshotID, generation: binding.Generation, candidateSnapshot: job.SnapshotID, candidateRevision: job.Revision,
		oldOrigin: oldOrigin, candidateOrigin: candidate.OwnerValues()["HIKYO_EXTERNAL_ORIGIN"]})
	return nil
}

// tlsDowngrade returns the audit cause when committing candidate weakens, or may
// weaken, the transport profile, and "" otherwise. It compares effective
// profiles: an absent key means the persisted install default, never a literal
// missing string.
func (s *SelfConfig) tlsDowngrade(ctx context.Context, binding store.SelfConfigBinding, previous, candidate *runtimeconfig.Bundle) (string, error) {
	if previous == nil {
		// An unreadable previous policy leaves previous nil, which is audited
		// below: a spare event is recoverable, a missing one is not.
		loaded, err := s.prepareRuntimeSnapshot(ctx, binding, binding.DesiredSnapshotID, binding.DesiredRevision)
		if err == nil {
			previous = loaded
		}
	}
	_, selected := candidate.OwnerValues()[config.TLSProfileKey]
	var lost, proven bool
	if previous != nil {
		lost, proven = candidate.CertificateLoss(previous)
		// Unselected on both sides with every certificate kept changes nothing.
		if _, before := previous.OwnerValues()[config.TLSProfileKey]; !selected && !before && !lost {
			return "", nil
		}
	}
	installDefault, err := s.DB.Coordination().TLSInstallDefault(ctx)
	if err != nil {
		return "", err
	}
	effective := func(b *runtimeconfig.Bundle) string {
		if profile, selected := b.OwnerValues()[config.TLSProfileKey]; selected {
			return profile
		}
		return installDefault
	}
	if effective(candidate) == config.TLSProfileCompat {
		if previous == nil || effective(previous) == config.TLSProfileStrict {
			return "profile_selected", nil
		}
		return "", nil
	}
	// Strict by omission does not refuse a plaintext listener, so a revision
	// that also drops a node's certificate ends strict on that node.
	switch {
	case selected:
		return "", nil
	case previous == nil:
		return "certificate_unproven", nil
	case effective(previous) != config.TLSProfileStrict || !lost:
		return "", nil
	case proven:
		return "certificate_removed", nil
	default:
		return "certificate_unproven", nil
	}
}

// requireOriginRecovery protects against retiring the RP hostname that makes
// the initiating administrator's passkeys usable. It proves an independent
// local credential path exists, not that DNS, TLS or the new URL is reachable.
// Existing workspace handoff authenticates at an existing owner origin and
// cannot establish that a not-yet-active target origin is reachable.
func (s *SelfConfig) requireOriginRecovery(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, binding store.SelfConfigBinding, job store.SelfConfigJob, intent ReauthIntent, now time.Time) (*selfConfigOriginReview, error) {
	review := s.originReview.Load()
	if review == nil || review.owner != binding.OwnerInstanceID || review.incarnation != binding.Incarnation || review.oldSnapshot != binding.DesiredSnapshotID || review.generation != binding.Generation || review.candidateSnapshot != job.SnapshotID || review.candidateRevision != job.Revision {
		return nil, domain.ErrConflict
	}
	// An unchanged absent value means this revision leaves node-derived origin
	// selection untouched. Neither side of a change is guessed from a request
	// Host header or current process environment. With no managed current origin
	// the passkeys' hostname is unknown, so setting one needs the same
	// independent credential proof as replacing a hostname.
	if review.oldOrigin == review.candidateOrigin {
		return review, nil
	}
	oldHost, oldOK := selfConfigRPHost(review.oldOrigin)
	newHost, newOK := selfConfigRPHost(review.candidateOrigin)
	if !newOK || (!oldOK && review.oldOrigin != "") {
		return nil, invalidDetail("The selected revision must set a valid external origin: a managed origin cannot be removed")
	}
	if oldHost == newHost {
		return review, nil
	}
	window, err := az.ReauthWindowFor(ctx, caller.SessionID, intent.environmentID)
	if err != nil {
		return nil, err
	}
	if window.FactorClass != "totp" {
		return nil, invalidDetail("Setting or changing the passkey hostname requires fresh TOTP reauthentication and a current local password credential")
	}
	if err := validateExactIntentFactor(window, now); err != nil {
		return nil, err
	}
	account, err := az.AccountByPrincipal(ctx, caller.Principal)
	if err != nil {
		return nil, err
	}
	epoch, err := az.CredentialEpoch(ctx)
	if err != nil {
		return nil, err
	}
	password, err := az.PasswordCredentialFor(ctx, account.ID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	if err != nil || password.CredentialEpoch != epoch || len(password.Verifier) == 0 {
		return nil, invalidDetail("Setting or changing the passkey hostname requires a current local password credential on the applying account")
	}
	factor, err := az.ConfirmedTOTP(ctx, account.ID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	if err != nil || !factor.Confirmed || factor.CredentialEpoch != epoch || len(factor.Seed) == 0 {
		return nil, invalidDetail("Setting or changing the passkey hostname requires a current confirmed TOTP factor on the applying account")
	}
	// The normal consumer immediately following this guard still checks the
	// exact owner/revision/schema/generation binding, epoch and single-use CAS.
	return review, nil
}

func selfConfigRPHost(origin string) (string, bool) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return strings.ToLower(u.Hostname()), true
}
