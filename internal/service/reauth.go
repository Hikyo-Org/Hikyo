package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Reauthentication-window CONSUMPTION at disclosure, the effective-window
// transition, and TOTP reauth (#54, human-auth ADR - Reauthentication). The
// OIDC and WebAuthn verticals already OPEN windows; this file adds the
// disclosure-time consumption and the window-lowering ceremony.
//
// There is no `reveal` operation to call ConsumeReauthWindow yet (it lands with
// #50/#58) and no `project-settings` knob to call LowerEffectiveWindow yet (it
// lands with #55). Both ship here as the library those verticals consume, wired
// against fixtures that exercise them directly rather than a live endpoint.

var (
	// ErrNoReauthWindow refuses a disclosure with no live window for (session,
	// environment). Fail-closed: at a 0 effective window with no WebAuthn ceremony
	// there is no window at all, which is the default state (B18).
	ErrNoReauthWindow = errors.New("service: no live reauthentication window for this disclosure")
	// ErrReauthWindowExpired refuses a disclosure whose window has lapsed (idle or
	// hard cap) or whose credential epoch is inert.
	ErrReauthWindowExpired = errors.New("service: the reauthentication window has expired")
	// ErrReauthUnitMismatch refuses a single-decision window presented for a
	// different enumerated unit than its ceremony bound (B11).
	ErrReauthUnitMismatch = errors.New("service: this reauthentication authorized a different disclosure")
	// ErrReauthWindowSpent refuses a single-decision window already consumed (B11
	// double-spend).
	ErrReauthWindowSpent = errors.New("service: this reauthentication has already been spent")
)

type reauthWindowBindingKind uint8

const (
	reauthWindowUnbound reauthWindowBindingKind = iota + 1
	reauthWindowOperationBound
	reauthWindowAdapterBound
	reauthWindowIntentBound
)

// windowBindingKind parses the four persisted binding columns as one closed
// shape. Rows outside these three modes are corrupt or contradictory and must
// never inherit unbound-window authority through a partial string match.
func windowBindingKind(w authz.ReauthWindow) (reauthWindowBindingKind, reauthIntentBinding, error) {
	binding := reauthIntentBinding{
		purpose:        ReauthPurpose(w.BoundPurpose),
		operation:      authz.Operation(w.BoundOperation),
		environmentID:  w.EnvironmentID,
		keySet:         w.BoundKeySet,
		environmentSet: w.BoundEnvironmentSet,
	}
	switch {
	case (w.BoundPurpose == "self-config" || w.BoundPurpose == string(PurposeDeveloperCredential)) && w.BoundOperation != "" && w.BoundKeySet != "" && w.BoundEnvironmentSet == "" && w.SingleDecision:
		return reauthWindowIntentBound, binding, nil
	case w.BoundPurpose == "" && w.BoundOperation == "" && w.BoundKeySet == "" && w.BoundEnvironmentSet == "":
		return reauthWindowUnbound, binding, nil
	case w.BoundPurpose == "" && w.BoundOperation != "" && w.BoundEnvironmentSet == "":
		return reauthWindowOperationBound, binding, nil
	case w.BoundPurpose != "" && w.BoundOperation != "" && w.BoundKeySet == "" && w.BoundEnvironmentSet != "":
		return reauthWindowAdapterBound, binding, nil
	default:
		return 0, reauthIntentBinding{}, fmt.Errorf("%w: invalid reauthentication window binding", ErrReauthUnitMismatch)
	}
}

// ConsumeReauthWindow is the disclosure-time half of the reauthentication gate.
// It runs inside the disclosure's own transaction; the future reveal path calls
// it before disclosing the enumerated keys in one environment.
//
// A disclosure on environment E requires a live window for (session, E):
// now < hard_expires_at AND now < window_expires_at, at the current credential
// epoch. A single_decision window — opened by a 0-window WebAuthn ceremony bound
// to an enumerated unit — authorizes exactly the unit its ceremony pinned and is
// consumed by exactly one decision through the consumed_at NULL guard. A sliding
// window slides window_expires_at forward per disclosure, never past the hard cap.
//
// `operation` names the operation this disclosure is being authorized for. A
// window carrying an EXACT BINDING — today, one opened by a workspace step-up,
// where the human consented to one named operation over one named key set —
// authorizes that pair and refuses everything else. An UNBOUND window (every
// #54 opener: TOTP, OIDC, WebAuthn) keeps the environment-wide semantics it was
// designed with. The asymmetry is the point: a consent that named an operation
// must not become a consent for whatever the holder asks next.
func (s *Auth) ConsumeReauthWindow(ctx context.Context, az *authz.TxAuthorizer, sessionID string,
	intent ReauthIntent, now time.Time) error {
	adapter, err := intent.isAdapter()
	if err != nil {
		return err
	}
	if adapter || intent.isSelfConfig() {
		return ErrReauthUnitMismatch
	}
	binding, err := intent.bindingFor("")
	if err != nil {
		return err
	}
	return s.consumeReauthWindow(ctx, az, sessionID, binding, now)
}

// ConsumeAdapterReauthWindow consumes one environment's share of an adapter
// ceremony. Every share is bound to the same full environment set, purpose and
// operation, so independently consumed per-environment windows cannot be mixed
// across adapter acts or assembled from partial ceremonies.
func (s *Auth) ConsumeAdapterReauthWindow(ctx context.Context, az *authz.TxAuthorizer, sessionID, environmentID string,
	intent ReauthIntent, now time.Time) error {
	adapter, err := intent.isAdapter()
	if err != nil {
		return err
	}
	if !adapter {
		return ErrReauthUnitMismatch
	}
	binding, err := intent.bindingFor(environmentID)
	if err != nil {
		return err
	}
	return s.consumeReauthWindow(ctx, az, sessionID, binding, now)
}

func (s *Auth) consumeReauthWindow(ctx context.Context, az *authz.TxAuthorizer, sessionID string,
	binding reauthIntentBinding, now time.Time) error {
	// Callers capture now when the request starts and do their authority
	// reads after it; the window must still be live when it is consumed.
	if clock := s.now(); clock.After(now) {
		now = clock
	}
	w, err := az.ReauthWindowFor(ctx, sessionID, binding.environmentID)
	if errors.Is(err, domain.ErrNotFound) {
		return ErrNoReauthWindow
	}
	if err != nil {
		return err
	}
	epoch, err := az.CredentialEpoch(ctx)
	if err != nil {
		return err
	}
	// Fail closed on lapsed clocks or an inert epoch: an artifact from an earlier
	// epoch cannot authenticate or be reauthenticated against (ADR - Restore).
	if w.CredentialEpoch != epoch || !now.Before(w.HardExpiresAt) || !now.Before(w.WindowExpiresAt) {
		return ErrReauthWindowExpired
	}
	// Checked on the very row this decision consumes.
	if binding.possessionOnly && w.FactorClass != "webauthn" && w.FactorClass != "totp" {
		if err := admitFederatedPersonalWindow(ctx, az, w, now); err != nil {
			return err
		}
	}
	// Classify all four persisted columns together before applying the mode's
	// policy. A partial row cannot fall through as an unbound window.
	kind, windowBinding, err := windowBindingKind(w)
	if err != nil {
		return err
	}
	if (binding.purpose == PurposeSelfConfig || binding.purpose == PurposeDeveloperCredential) && kind != reauthWindowIntentBound {
		return ErrReauthUnitMismatch
	}
	switch kind {
	case reauthWindowIntentBound:
		if (binding.purpose != PurposeSelfConfig && binding.purpose != PurposeDeveloperCredential) || binding.purpose != windowBinding.purpose || binding.operation != windowBinding.operation || binding.keySet != windowBinding.keySet {
			return ErrReauthUnitMismatch
		}
		if err := validateExactIntentFactor(w, now); err != nil {
			return err
		}
		if binding.purpose == PurposeDeveloperCredential && w.FactorClass != "webauthn" {
			if err := s.requireDeveloperTOTPWindow(ctx, az, binding.environmentID); err != nil {
				return err
			}
		}
		claimed, err := az.ConsumeSingleDecisionWindow(ctx, w.ID, now)
		if err != nil {
			return err
		}
		if !claimed {
			return ErrReauthWindowSpent
		}
		return nil
	case reauthWindowUnbound:
	case reauthWindowOperationBound:
		if binding.operation != windowBinding.operation || binding.keySet != windowBinding.keySet {
			return ErrReauthUnitMismatch
		}
	case reauthWindowAdapterBound:
		if binding.purpose != windowBinding.purpose || binding.operation != windowBinding.operation ||
			binding.environmentSet != windowBinding.environmentSet {
			return ErrReauthUnitMismatch
		}
	default:
		return ErrReauthUnitMismatch
	}
	if w.SingleDecision {
		// The unit is fixed before the ceremony and cannot grow after it, and it
		// includes the PURPOSE: the ceremony's pinned binding is matched
		// byte-exact against this decision, so an assertion given to one act is
		// not spendable on another over the same keys.
		ceremony, err := az.WebAuthnCeremonyByID(ctx, w.CeremonyID)
		if err != nil {
			return err
		}
		if ceremony.OperationBinding != binding.challengeBinding {
			return ErrReauthUnitMismatch
		}
		claimed, err := az.ConsumeSingleDecisionWindow(ctx, w.ID, now)
		if err != nil {
			return err
		}
		if !claimed {
			return ErrReauthWindowSpent
		}
		return nil
	}
	// Sliding window: refresh the idle clock by the environment's EFFECTIVE window,
	// resolved through the same seam the openers use — never the global
	// s.ReauthWindow (A2). Once #55 lowers an environment, the slide cannot extend
	// the window past that environment's effective idle policy. At effective-0 a
	// sliding window is not extendable at all: the only valid 0-window is a
	// single_decision WebAuthn one, which is consumed above, not slid — so fail
	// closed rather than sliding it into the future.
	effWin, err := s.effectiveReauthWindow(ctx, az, binding.environmentID)
	if err != nil {
		return err
	}
	if effWin <= 0 {
		return ErrReauthWindowExpired
	}
	windowExpires := now.Add(effWin)
	if windowExpires.After(w.HardExpiresAt) {
		windowExpires = w.HardExpiresAt
	}
	// A losing CAS — the slide matches 0 rows because a concurrent
	// LowerEffectiveWindow invalidation or a single-decision claim deleted/consumed
	// the window between the liveness read above and this update — means the window
	// this disclosure read is no longer live, so the disclosure fails closed rather
	// than proceeding against an invalidated window (A1).
	slid, err := az.SlideReauthWindow(ctx, w.ID, windowExpires)
	if err != nil {
		return err
	}
	if !slid {
		return ErrReauthWindowExpired
	}
	return nil
}

// authorizeEnvironmentRead resolves an environment from its id alone and
// requires `read` on it.
//
// The reauth routes address an environment by id rather than by chain, because
// a ceremony is about a session and an environment and not about a path. That
// makes the chain something to LOOK UP rather than something to trust, which is
// exactly what this does — and the lookup's own miss is indistinguishable from
// a refusal, which is the property the uniform nonexistent rule wants.
func authorizeEnvironmentRead(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, envID string) error {
	scope, missing := environmentScope(ctx, az, envID)
	if scope == (domain.Scope{}) {
		return missing
	}
	_, err := az.Authorize(ctx, caller, authz.OpRevealWindowRead, scope)
	return cmp.Or(err, missing)
}

// authorizeEnvironmentWindow is authorizeEnvironmentRead for a disclosure
// window: reveal or reveal-history there admits its holder without `read`.
func authorizeEnvironmentWindow(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, envID string) error {
	scope, missing := environmentScope(ctx, az, envID)
	if scope == (domain.Scope{}) {
		return missing
	}
	_, _, err := authorizeRevealWindow(ctx, az, caller, scope)
	return cmp.Or(err, missing)
}

// authorizeRevealWindow admits to one environment's window the holders of
// `read`, `reveal` or `reveal-history` there; everyone else meets the uniform
// nonexistent. It grants nothing: each disclosure and widening checks its own
// capability before it consumes a window.
func authorizeRevealWindow(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, scope domain.Scope) (authz.Proof, authz.Operation, error) {
	return az.AuthorizeFirst(ctx, caller, scope,
		authz.OpRevealWindowRead, authz.OpRevealWindowReadReveal, authz.OpRevealWindowReadHistory)
}

// A missing environment still gets a scope, against a project no row can match,
// so the caller's check runs and the work done does not say whether the ID
// exists. Its denial record therefore carries these placeholder org and project
// ids. The caller returns the lookup's error after that check.
func environmentScope(ctx context.Context, az *authz.TxAuthorizer, envID string) (domain.Scope, error) {
	chain, err := az.EnvironmentChainByID(ctx, envID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Scope{Org: "org_absent", Project: "prj_absent", Env: domain.EnvID(envID)}, err
	}
	if err != nil {
		return domain.Scope{}, err
	}
	return domain.Scope{Org: domain.OrgID(chain.Org), Project: domain.ProjectID(chain.Project), Env: domain.EnvID(chain.Env)}, nil
}

// CanonicalKeySet is the one spelling of an enumerated key set: sorted and
// newline-joined. Both the consent (written onto the window at approval) and
// the disclosure (presented at consumption) go through it, so the comparison
// is a SET comparison and not an ordering accident. An empty set canonicalizes
// to "", which is what a consent naming no keys stores.
func CanonicalKeySet(keyIDs []string) string {
	if len(keyIDs) == 0 {
		return ""
	}
	sorted := slices.Sorted(slices.Values(keyIDs))
	return strings.Join(sorted, "\n")
}

// CanonicalEnvironmentSet is the one spelling of the full adapter ceremony
// scope: sorted, de-duplicated and newline-joined.
func CanonicalEnvironmentSet(environmentIDs []string) string {
	if len(environmentIDs) == 0 {
		return ""
	}
	sorted := slices.Sorted(slices.Values(environmentIDs))
	sorted = slices.Compact(sorted)
	return strings.Join(sorted, "\n")
}

func adapterReauthOperation(operation authz.Operation) bool {
	switch operation {
	case authz.OpAdapterConfigure, authz.OpAdapterCredentialSet, authz.OpAdapterAdopt, authz.OpAdapterSync:
		return true
	}
	return false
}

// LowerEffectiveWindow performs, in one transaction, the five ADR items on an
// environment's effective-window transition to newValue (human-auth ADR -
// Reauthentication; finding B6). It is the library #55's project-settings knob
// calls; this vertical ships it plus a fixture, with #55 named as the caller.
//
// The five items: (1) invalidate every open window on the environment; (2)
// RETAIN grants — a settings change never revokes a capability; (3) enumerate
// the principals a 0 effective window strands (reveal/reveal-history there
// without an enrolled WebAuthn authenticator) and return them so the caller can
// surface them before commit; (4) disclosure fails closed for them until they
// enrol — a consequence of the invalidation plus the 0-window rule, not a
// separate write; (5) factor enrolment stays reachable — it is an
// account-security mutation, never gated by the reveal window, so nothing to do.
// The audit event carries the stranded list.
//
// Stranded principals are computed only when newValue <= 0: at a smaller
// non-zero window TOTP still opens a window, so no reveal holder is locked out.
//
// newValue is the SAME per-environment quantity effectiveReauthWindow resolves
// for the window openers — this is the writer, that is the reader, one value —
// so once #55 persists per-environment overrides, a lowering here is what
// ReauthTOTP/OIDC read there; they cannot diverge onto the global window (A2).
func (s *Auth) LowerEffectiveWindow(ctx context.Context, az *authz.TxAuthorizer, envID string, newValue time.Duration) ([]domain.PrincipalID, int, error) {
	invalidated, err := az.InvalidateReauthWindowsForEnvironment(ctx, envID)
	if err != nil {
		return nil, 0, err
	}
	var stranded []domain.PrincipalID
	if newValue <= 0 {
		chain, err := az.EnvironmentChainByID(ctx, envID)
		if err != nil {
			return nil, 0, err
		}
		stranded, err = az.StrandedRevealPrincipals(ctx, chain.Org, chain.Project, chain.Env)
		if err != nil {
			return nil, 0, err
		}
	}
	ids := make([]string, 0, len(stranded))
	for _, p := range stranded {
		ids = append(ids, string(p))
	}
	// The actor is the settings mutation #55 wraps this in; that operation carries
	// its own actor-attributed settings-change event. This event records the
	// security-relevant transition itself, with the surfaced stranded list.
	e, err := newAuditEvent(ctx, audit.EventAuthEffectiveWindowLowered, "",
		audit.Object{Type: "environment", ID: envID}, audit.OutcomeSuccess, "",
		audit.Payload{
			"environment_id":      envID,
			"new_window_seconds":  int(newValue / time.Second),
			"windows_invalidated": int(invalidated),
			"stranded_count":      len(ids),
			"stranded_principals": strings.Join(ids, ","),
		})
	if err != nil {
		return nil, 0, err
	}
	if err := az.RecordAuthEvent(ctx, e); err != nil {
		return nil, 0, err
	}
	return stranded, int(invalidated), nil
}

// effectiveReauthWindow is the SINGLE source of an environment's effective
// reauthentication window. Every window opener — ReauthTOTP, OIDC reauth and
// ReauthPasskeyFinish (WebAuthn) — resolves it through here rather than reading
// the global s.ReauthWindow directly, so an environment lowered by
// LowerEffectiveWindow cannot be bypassed by a reader that consulted a different
// window (A2). LowerEffectiveWindow's newValue is this same per-environment
// quantity: one function, so the writer and the readers cannot diverge.
//
// #55 supplied the per-environment storage: the environment's own window when
// it has one, the protected cap when it is protected, and the instance default
// s.ReauthWindow otherwise. The read happens inside the caller's own
// transaction, so it is consistent with the window the caller is about to
// open, and it shares `effectiveWindow` with the project-settings writer —
// one rule, so a protected environment cannot answer differently to the two.
//
// An environment that does not resolve fails CLOSED at 0 rather than falling
// back to the instance default: a window opener addressing an environment that
// is not there must not be handed the most permissive answer in the system.
func (s *Auth) effectiveReauthWindow(ctx context.Context, az *authz.TxAuthorizer, environmentID string) (time.Duration, error) {
	instanceDefault := s.ReauthWindow
	if environmentID == "" {
		return instanceDefault, nil
	}
	st, err := az.EnvironmentReauthSettings(ctx, environmentID)
	if errors.Is(err, domain.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return effectiveWindow(st.Protected, st.HasWindow, st.Window, instanceDefault), nil
}

// hardCap is the absolute age bound on a reauthentication window. An unset
// (zero) configuration is not "no bound" and is not "the idle window" — with
// both at zero a 0-window WebAuthn ceremony mints a window that is already
// expired, which is #54's disposition item 1. The default is a real bound.
func (s *Auth) hardCap() time.Duration {
	if s.ReauthHardCap > 0 {
		return s.ReauthHardCap
	}
	return DefaultReauthHardCap
}

// ReauthTOTP opens a reauthentication window over one environment by presenting
// a TOTP code, the possession-factor analog of OIDC reauth. Like OIDC, TOTP
// cannot bind the challenge to the enumerated unit, so it opens a window only
// where the effective window is > 0 and refuses at a 0 window naming the remedy
// (a WebAuthn ceremony); only WebAuthn opens a single-decision 0-window gate.
//
// It ships as a service method exercised by fixtures: the HTTP endpoint the
// design lists (POST /auth/reauth/totp) waits on the reveal surface (#50/#58),
// since there is no disclosure yet for a TOTP window to gate.
func (s *Auth) ReauthTOTP(ctx context.Context, presented string, intent ReauthIntent, code string) (ReauthResult, error) {
	unbound, err := intent.isUnbound()
	if err != nil {
		return ReauthResult{}, err
	}
	if !unbound && !intent.isSelfConfig() && !intent.isDeveloperCredential() {
		return ReauthResult{}, ErrReauthUnitMismatch
	}
	results, err := s.reauthTOTP(ctx, presented, intent, code)
	if err != nil {
		return ReauthResult{}, err
	}
	return results[0], nil
}

// ReauthAdapterTOTP proves one adapter ceremony with one TOTP code and opens
// one purpose-bound window for every environment in the full set whose
// effective window is non-zero. Effective-zero environments are deliberately
// omitted: each needs its own signed WebAuthn assertion, but every resulting
// window is still bound to this exact full environment set.
func (s *Auth) ReauthAdapterTOTP(ctx context.Context, presented string, intent ReauthIntent, code string) ([]ReauthResult, error) {
	adapter, err := intent.isAdapter()
	if err != nil {
		return nil, err
	}
	if !adapter {
		return nil, ErrReauthUnitMismatch
	}
	return s.reauthTOTP(ctx, presented, intent, code)
}

func (s *Auth) reauthTOTP(ctx context.Context, presented string, intent ReauthIntent, code string) ([]ReauthResult, error) {
	environmentIDs := intent.EnvironmentIDs()
	unbound, err := intent.isUnbound()
	if err != nil {
		return nil, err
	}
	if len(environmentIDs) == 0 || (unbound && len(environmentIDs) != 1) {
		return nil, ErrNoReauthWindow
	}
	adapter, err := intent.isAdapter()
	if err != nil {
		return nil, err
	}
	if !unbound && !adapter && !intent.isSelfConfig() && !intent.isDeveloperCredential() {
		return nil, ErrReauthUnitMismatch
	}
	binding, err := intent.bindingFor(environmentIDs[0])
	if err != nil {
		return nil, err
	}
	// Phase 1 - read the acting session and confirmed factor.
	var (
		account            authz.Account
		confirmed          authz.TOTPCredential
		windowEnvironments []string
	)
	err = tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		id, err := az.Authenticate(ctx, presented, s.now())
		if err != nil {
			return err
		}
		account, err = az.AccountByPrincipal(ctx, id.Principal)
		if err != nil {
			return err
		}
		// AUTHORIZE THE ENVIRONMENT BEFORE LOOKING AT ITS POLICY.
		//
		// Without this the route is an oracle: the window check runs before any
		// code is verified, so a signed-in principal with no access to an
		// environment could tell a protected one (409) from an unreachable or
		// nonexistent one (401) by presenting nonsense. Resolving the chain and
		// requiring `read(E)`, `reveal(E)` or `reveal-history(E)` first collapses both into the same refusal, and
		// the chokepoint's own uniform nonexistent outcome does the collapsing.
		for _, environmentID := range environmentIDs {
			if intent.isDeveloperCredential() {
				if err := authorizeDeveloperCredentialCeremony(ctx, az, id, environmentID); err != nil {
					return err
				}
				if err := s.requireDeveloperTOTPWindow(ctx, az, environmentID); err != nil {
					return err
				}
				windowEnvironments = append(windowEnvironments, environmentID)
				continue
			}
			if intent.isSelfConfig() {
				if err := authorizeSelfConfigCeremony(ctx, az, id, environmentID); err != nil {
					return err
				}
				windowEnvironments = append(windowEnvironments, environmentID)
				continue
			}
			if err := authorizeEnvironmentWindow(ctx, az, id, environmentID); err != nil {
				return err
			}
			// THE ENVIRONMENT'S POLICY BEFORE THE CALLER'S FACTORS. Legacy
			// disclosure TOTP still refuses at zero. An adapter ceremony skips
			// zero-window members here because they require their own WebAuthn
			// proof; the TOTP proof covers the remaining members once.
			effWin, err := s.effectiveReauthWindow(ctx, az, environmentID)
			if err != nil {
				return err
			}
			if effWin <= 0 {
				if unbound {
					return ErrReauthWindowClosed
				}
				continue
			}
			windowEnvironments = append(windowEnvironments, environmentID)
		}
		if len(windowEnvironments) == 0 {
			return ErrReauthWindowClosed
		}
		confirmed, err = liveConfirmedTOTP(ctx, az, account.ID)
		return err
	})
	if err != nil {
		return nil, err
	}

	release, err := s.enterFactorBudget(ctx, account.ID)
	if err != nil {
		return nil, err
	}
	defer release()

	// Phase 2 - verify the code.
	step, err := s.verifyTOTP(ctx, account, confirmed.ID, confirmed.Seed, code)
	if err != nil {
		return nil, err
	}
	s.Admission.RecordSuccess(account.ID)

	// Phase 3 - consume the step, rotate the acting session (every reauth rotates)
	// and open the window over the environment.
	now := s.now()
	out, err := writeCommittedReauthResults(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer, out *[]ReauthResult) error {
		// Re-authenticate inside the write tx: a revoked session may not open a
		// window (mirrors StepUpTOTP's HIGH-2 fix).
		live, err := az.Authenticate(ctx, presented, now)
		if err != nil {
			return err
		}
		if _, err := liveConfirmedTOTP(ctx, az, account.ID); err != nil {
			return err
		}
		windowEnvironments = windowEnvironments[:0]
		effectiveWindows := make(map[string]time.Duration, len(environmentIDs))
		for _, environmentID := range environmentIDs {
			if intent.isDeveloperCredential() {
				if err := authorizeDeveloperCredentialCeremony(ctx, az, live, environmentID); err != nil {
					return err
				}
				if err := s.requireDeveloperTOTPWindow(ctx, az, environmentID); err != nil {
					return err
				}
				windowEnvironments = append(windowEnvironments, environmentID)
				effectiveWindows[environmentID] = 5 * time.Minute
				continue
			}
			if intent.isSelfConfig() {
				if err := authorizeSelfConfigCeremony(ctx, az, live, environmentID); err != nil {
					return err
				}
				windowEnvironments = append(windowEnvironments, environmentID)
				effectiveWindows[environmentID] = 5 * time.Minute
				continue
			}
			if err := authorizeEnvironmentWindow(ctx, az, live, environmentID); err != nil {
				return err
			}
			effWin, err := s.effectiveReauthWindow(ctx, az, environmentID)
			if err != nil {
				return err
			}
			if effWin <= 0 {
				if unbound {
					return ErrReauthWindowClosed
				}
				continue
			}
			windowEnvironments = append(windowEnvironments, environmentID)
			effectiveWindows[environmentID] = effWin
		}
		if len(windowEnvironments) == 0 {
			return ErrReauthWindowClosed
		}
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		hardCap := s.hardCap()
		hardExpires := now.Add(hardCap)
		// CAS on the row whose seed was verified in phase 1, so a code proved
		// against a since-replaced factor cannot apply to its successor.
		consumed, err := az.AdvanceTOTPStep(ctx, confirmed.ID, confirmed.RowVersion, step)
		if err != nil {
			return err
		}
		if !consumed {
			// A step already spent on the same row is named; a moved row stays the
			// uniform refusal.
			if s.totpStepConsumed(ctx, az, account.ID, confirmed.ID, step) {
				return totpStepAlreadyUsed()
			}
			return domain.ErrUnauthenticated
		}
		completion, err := s.completeSession(ctx, az, RotateSession{
			session: live, account: account, factors: live.Assurance.Factors,
		}, now)
		if err != nil {
			return err
		}
		for _, environmentID := range windowEnvironments {
			windowID, err := newID("raw")
			if err != nil {
				return err
			}
			windowExpires := now.Add(effectiveWindows[environmentID])
			if windowExpires.After(hardExpires) {
				windowExpires = hardExpires
			}
			if err := az.OpenReauthWindow(ctx, authz.NewReauthWindow{
				// CeremonyID carries the confirmed TOTP credential id (TOTP has no
				// challenge row of its own; totp_challenges is dormant, see B8): it is
				// provenance only. Exact configuration decisions are single-use.
				ID: windowID, SessionID: live.SessionID, EnvironmentID: environmentID,
				CeremonyID: confirmed.ID, FactorClass: "totp", SingleDecision: intent.isSelfConfig() || intent.isDeveloperCredential(),
				AuthenticatedAt: now, WindowExpiresAt: windowExpires, HardExpiresAt: hardExpires,
				CredentialEpoch: epoch, CreatedAt: now, BoundPurpose: string(binding.purpose),
				BoundOperation: string(binding.operation), BoundEnvironmentSet: binding.environmentSet, BoundKeySet: binding.keySet,
			}); err != nil {
				return err
			}
			*out = append(*out, ReauthResult{
				SessionToken: completion.SessionToken, CSRFToken: completion.CSRFToken, SessionID: live.SessionID, EnvironmentID: environmentID,
				SingleDecision: intent.isSelfConfig() || intent.isDeveloperCredential(), WindowExpires: windowExpires,
			})
		}
		e, err := newAuditEvent(ctx, audit.EventAuthReauthenticated, account.PrincipalID,
			audit.Object{Type: "session", ID: live.SessionID}, audit.OutcomeSuccess, "",
			audit.Payload{"session_id": live.SessionID, "factor": "totp"})
		if err != nil {
			return err
		}
		return az.RecordAuthEvent(ctx, e)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReauthEvidence is a VERIFIED but NOT YET CONSUMED reauthentication proof.
//
// Verification is an Argon2 or TOTP check and must not hold a write
// transaction open, so it runs first and hands back this. Consumption — the
// single-use CAS on the TOTP row, and the binding of the evidence to the
// principal the transaction actually authenticated — happens INSIDE the
// operation's own transaction, so evidence and act commit together and a code
// cannot be replayed against a second mint.
type reauthEvidenceKind uint8

const (
	reauthEvidenceInvalid reauthEvidenceKind = iota
	reauthEvidenceExempt
	reauthEvidenceTOTP
	reauthEvidencePassword
	reauthEvidenceEstablish
)

type ReauthEvidence struct {
	// Principal is who the proof was verified FOR. The consuming transaction
	// compares it against the principal IT authenticated, so a proof obtained
	// on one session cannot be spent by another.
	sessionID  string
	Principal  domain.PrincipalID
	kind       reauthEvidenceKind
	factorID   string
	rowVersion int64
	step       int64
	epoch      int64
}

// ConsumeReauthEvidence spends the proof inside the caller's transaction. It
// fails closed on a replayed TOTP step and on evidence belonging to a different
// principal than the one this transaction authenticated.
func (s *Auth) ConsumeReauthEvidence(ctx context.Context, az *authz.TxAuthorizer, ev ReauthEvidence, caller domain.PrincipalID) error {
	if ev.kind == reauthEvidenceExempt {
		return nil
	}
	if ev.Principal != caller {
		return domain.ErrUnauthenticated
	}
	switch ev.kind {
	case reauthEvidencePassword:
		account, err := az.AccountByPrincipal(ctx, caller)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return domain.ErrUnauthenticated
			}
			return err
		}
		current, err := az.PasswordCredentialFor(ctx, account.ID)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return domain.ErrUnauthenticated
			}
			return err
		}
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		if current.RowVersion != ev.rowVersion || current.CredentialEpoch != ev.epoch || ev.epoch != epoch {
			return domain.ErrUnauthenticated
		}
		return nil
	case reauthEvidenceTOTP:
		// Continue below and atomically spend the verified step.
	default:
		return domain.ErrUnauthenticated
	}
	// The epoch the factor was verified under must still be live, exactly as
	// the password evidence above demands.
	epoch, err := az.CredentialEpoch(ctx)
	if err != nil {
		return err
	}
	if ev.epoch != epoch {
		return domain.ErrUnauthenticated
	}
	// CAS on the row whose seed was verified, so a code proved against a
	// since-replaced factor cannot apply to its successor — and a code already
	// spent cannot be spent again.
	consumed, err := az.AdvanceTOTPStep(ctx, ev.factorID, ev.rowVersion, ev.step)
	if err != nil {
		return err
	}
	if !consumed {
		// A code re-presented in the SAME step it was already spent in is named
		// (the evidence carries no account id, so resolve it from the caller this
		// transaction authenticated); a moved row stays the uniform refusal.
		if account, aerr := az.AccountByPrincipal(ctx, caller); aerr == nil &&
			s.totpStepConsumed(ctx, az, account.ID, ev.factorID, ev.step) {
			return totpStepAlreadyUsed()
		}
		return domain.ErrUnauthenticated
	}
	return nil
}

// factorClass names the credential class the evidence was verified against:
// the string every reissued session and audit payload carries. Exempt
// evidence (local host authority) has no class.
func (ev ReauthEvidence) factorClass() string {
	switch ev.kind {
	case reauthEvidenceTOTP:
		return "totp"
	case reauthEvidencePassword:
		return "password"
	case reauthEvidenceEstablish:
		return "establish"
	default:
		return ""
	}
}

// VerifyReauthProof re-proves the acting human inside a request that performs a
// REAUTHENTICATION-GATED operation whose scope is not an environment.
//
// The environment-keyed window machinery above is the disclosure gate: it keys
// on (session, environment) because that is what a reveal addresses. An
// org-scoped act like minting a provisioning credential has no environment, so
// it takes the shape the account-security mutations already use — a proof
// presented WITH the request and verified in it, `GenerateRecoveryCodes`'s
// pattern, extracted here so there is one implementation rather than two.
//
// A caller with no session is LOCAL HOST AUTHORITY (the fixtures, and the
// below-the-network paths). It has nothing to reauthenticate and is exempt, the
// same exemption authorize() already makes for the MFA-mandatory rule.
//
// The single proof field is read as whichever class the selection picks (the
// confirmed TOTP where one stands, else the password), so it is handed to the
// shared selector as both candidates.
func (s *Auth) VerifyReauthProof(ctx context.Context, presented, proof string) (ReauthEvidence, error) {
	if presented == "" {
		return ReauthEvidence{kind: reauthEvidenceExempt}, nil
	}
	if proof == "" {
		return ReauthEvidence{}, ErrReauthProofRequired
	}
	_, ev, err := s.verifyAccountSecurityProof(ctx, presented, proof, proof)
	return ev, err
}

// VerifyReauthProofNamingNoCredential is VerifyReauthProof for a caller that must
// tell an account with no proof credential from one that omitted its proof: the
// empty proof reaches the credential selection, which answers ErrNoProofCredential
// first and otherwise ErrReauthProofRequired, before any throttle or spend.
func (s *Auth) VerifyReauthProofNamingNoCredential(ctx context.Context, presented, proof string) (ReauthEvidence, error) {
	if presented == "" {
		return ReauthEvidence{kind: reauthEvidenceExempt}, nil
	}
	_, ev, err := s.verifyAccountSecurityProof(ctx, presented, proof, proof)
	return ev, err
}

// verifyAccountSecurityProof is the ONE selection of the proof an
// account-security mutation runs under (human-auth ADR § Account-security
// mutations, step 1): possession-first over the account's PRE-EXISTING
// credentials. A confirmed TOTP factor is the proof where one stands and the
// code is required; a password alone does not satisfy such an account
// (ErrReauthProofRequired, a loud 400 naming the class the request lacks: the
// caller owns the account and can already read its factor state). Only an
// account with no confirmed factor proves with its password; an account with
// neither has no pre-existing credential to authorize the change
// (ErrNoProofCredential). The field the selection did not pick is ignored.
//
// Exclusion of the mutation's own target (B7) is the caller's: a mutation whose
// target IS the confirmed factor (RemoveTOTP) does not route through here and
// proves with the password; a passkey mutation's target is never a password or
// TOTP row, so nothing is excluded. Passkeys are not yet a proof class here.
//
// The returned evidence is VERIFIED, NOT CONSUMED. The caller spends it with
// ConsumeReauthEvidence inside the mutation's write transaction, so a TOTP
// step is single-use across every mutation that accepts one and a replayed
// code cannot open a second ceremony. A bad proof is throttled exactly like
// every other account-security proof.
func (s *Auth) verifyAccountSecurityProof(ctx context.Context, presented, password, code string) (authz.Account, ReauthEvidence, error) {
	return s.verifySecurityProof(ctx, presented, password, code, false, false)
}

// Identity and password mutations retain their pinned password-first selection.
func (s *Auth) verifyIdentityProof(ctx context.Context, presented, proof string) (authz.Account, ReauthEvidence, error) {
	return s.verifySecurityProof(ctx, presented, proof, proof, true, false)
}

func (s *Auth) verifySecurityProof(ctx context.Context, presented, password, code string, passwordFirst, admitted bool) (authz.Account, ReauthEvidence, error) {
	var (
		account   authz.Account
		cred      authz.PasswordCredential
		confirmed authz.TOTPCredential
		hasTOTP   bool
	)
	if err := tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		id, err := az.Authenticate(ctx, presented, s.now())
		if err != nil {
			return err
		}
		account, err = az.AccountByPrincipal(ctx, id.Principal)
		if err != nil {
			return err
		}
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		if passwordFirst {
			cred, err = az.PasswordCredentialFor(ctx, account.ID)
			if err == nil && cred.CredentialEpoch == epoch {
				return nil
			}
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				return err
			}
		}
		// A confirmed factor from a superseded epoch (a restored row) is inert
		// like every other pre-bump credential: it is not a live possession
		// factor, so it neither proves nor blocks the password from proving.
		confirmed, err = az.ConfirmedTOTP(ctx, account.ID)
		switch {
		case err == nil && confirmed.CredentialEpoch == epoch:
			hasTOTP = true
			return nil
		case err == nil || errors.Is(err, domain.ErrNotFound):
			cred, err = az.PasswordCredentialFor(ctx, account.ID)
			if errors.Is(err, domain.ErrNotFound) || (err == nil && cred.CredentialEpoch != epoch) {
				return ErrNoProofCredential
			}
			return err
		default:
			return err
		}
	}); err != nil {
		return authz.Account{}, ReauthEvidence{}, err
	}
	proof := password
	if hasTOTP {
		proof = code
	}
	if proof == "" {
		return authz.Account{}, ReauthEvidence{}, ErrReauthProofRequired
	}

	// A bad proof here is a takeover primitive on a stolen session, so it is
	// throttled exactly like the account-security mutations are.
	if !admitted {
		release, err := s.enterFactorBudget(ctx, account.ID)
		if err != nil {
			return authz.Account{}, ReauthEvidence{}, err
		}
		defer release()
	}

	out := ReauthEvidence{Principal: account.PrincipalID}
	if hasTOTP {
		step, err := s.verifyTOTP(ctx, account, confirmed.ID, confirmed.Seed, proof)
		if err != nil {
			return authz.Account{}, ReauthEvidence{}, err
		}
		out.kind, out.factorID, out.rowVersion, out.step, out.epoch = reauthEvidenceTOTP, confirmed.ID, confirmed.RowVersion, step, confirmed.CredentialEpoch
	} else if !s.verifyPassword(ctx, account.ID, cred, proof) {
		s.recordFactorFailure(ctx, account.PrincipalID, account.ID)
		return authz.Account{}, ReauthEvidence{}, domain.ErrUnauthenticated
	} else {
		out.kind, out.rowVersion, out.epoch = reauthEvidencePassword, cred.RowVersion, cred.CredentialEpoch
	}
	s.Admission.RecordSuccess(account.ID)
	return account, out, nil
}

// ErrReauthProofRequired refuses a reauthentication-gated operation presented
// without its proof. It is `invalid`, not `unauthenticated`: the session is
// fine, the request is incomplete.
var ErrReauthProofRequired = fmt.Errorf(
	"%w: service: this operation requires reauthentication; present your TOTP code, or your password if you have no factor",
	domain.ErrInvalid)
