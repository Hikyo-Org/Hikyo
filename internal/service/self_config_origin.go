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
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Only the runtime worker derives this metadata, from authenticated snapshots and the prepared
// activation.
// Apply reads it atomically inside its final transaction, never acquiring the
// worker mutex or minting runtime payload authority on the request stack.
type selfConfigOriginReview struct {
	owner, incarnation, oldSnapshot, candidateSnapshot string
	generation, candidateRevision                      int64
	oldOrigin, candidateOrigin                         string // the committed and the new managed origin
	// What this node serves before and after the candidate. Without a managed origin it comes from
	// the listener, also when the parser takes the managed one for a derived address.
	servedOrigin, nextOrigin string
	// tlsCause is the downgrade audit cause, "" when there is nothing to audit.
	tlsCause string
}

func (s *SelfConfig) prepareOriginReview(ctx context.Context, binding store.SelfConfigBinding, job store.SelfConfigJob, candidate *runtimeconfig.Bundle) error {
	var committed *runtimeconfig.Bundle
	if active := s.installed.Load(); active != nil && active.owner == binding.OwnerInstanceID && active.incarnation == binding.Incarnation && active.snapshotID == binding.DesiredSnapshotID {
		committed = active.bundle
	}
	if committed == nil {
		// This node can be behind the committed revision, serve a repair graph, or be restored
		// or suspended without an active bundle. Other nodes can serve the committed origin already.
		var err error
		if committed, err = s.prepareRuntimeSnapshot(ctx, binding, binding.DesiredSnapshotID, binding.DesiredRevision); err != nil {
			return err
		}
	}
	// The usable graph of this node can still have an older hostname than the committed revision.
	var servedOrigin, nextOrigin string
	if s.prepared != nil {
		servedOrigin, nextOrigin = s.prepared.activation.Origins()
	}
	cause, err := s.tlsDowngrade(ctx, binding, committed, candidate)
	if err != nil {
		return err
	}
	s.originReview.Store(&selfConfigOriginReview{tlsCause: cause, owner: binding.OwnerInstanceID, incarnation: binding.Incarnation,
		oldSnapshot: binding.DesiredSnapshotID, generation: binding.Generation, candidateSnapshot: job.SnapshotID, candidateRevision: job.Revision,
		oldOrigin: committed.OwnerValues()["HIKYO_EXTERNAL_ORIGIN"], candidateOrigin: candidate.OwnerValues()["HIKYO_EXTERNAL_ORIGIN"], servedOrigin: servedOrigin, nextOrigin: nextOrigin})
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
	// Neither side of a change is guessed from a request Host header. A first
	// managed origin always needs the independent credential proof, as
	// replacing a hostname does.
	oldHost, oldOK := selfConfigRPHost(review.oldOrigin)
	newHost, newOK := selfConfigRPHost(review.candidateOrigin)
	if review.oldOrigin != review.candidateOrigin && (!newOK || (!oldOK && review.oldOrigin != "")) {
		return nil, invalidDetail("The selected revision must set a valid external origin: a managed origin cannot be removed")
	}
	// The hostname that this node serves can change while the managed origin does not,
	// and the managed origin can change to a hostname that this node serves already.
	servedHost, _ := selfConfigRPHost(review.servedOrigin)
	nextHost, _ := selfConfigRPHost(review.nextOrigin)
	if oldHost == newHost && servedHost == nextHost {
		return review, nil
	}
	// Passkeys belong to the exact text of the hostname, but a browser writes it in lower case.
	// A node that serves capitals already goes on doing so until its hostname changes.
	if nextHost != servedHost && nextHost != strings.ToLower(nextHost) {
		return nil, invalidDetail("The passkey hostname must be in lower case. It comes from HIKYO_EXTERNAL_ORIGIN or HIKYO_LISTEN")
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
	return u.Hostname(), true
}
