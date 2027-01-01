package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// TxAuthorizer is the in-transaction face of authorize(). The transaction
// package constructs one per transaction attempt from the resolution surface
// bound to that same transaction; service code receives it inside the
// closure and can only mint proofs through it — the resolver itself is never
// exposed.
type TxAuthorizer struct {
	r                *authn.Resolver
	tok              *TxToken
	denials          []Denial
	captureErr       error // a denial that could not even be captured; fail closed at settle
	dedicatedRefusal bool  // tentative until the transaction owner confirms commit
	// object attributes captured denials to the object they addressed; see
	// AttributeDenials. Empty means the envelope carries no object, which is
	// every path that has not asked for one.
	object                  audit.Object
	developerDenialIdentity Identity
	publicUseCaptured       bool // one E-23 use record per attempt
}

// NewTxAuthorizer binds authorize() to one transaction attempt. Called by
// internal/store/tx only; the concrete *authn.Resolver requirement means no
// other package can supply a fabricated resolution surface.
func NewTxAuthorizer(r *authn.Resolver, tok *TxToken) *TxAuthorizer {
	return &TxAuthorizer{r: r, tok: tok}
}

// Authorize evaluates the named operation's formula for the principal
// against the addressed scope, inside the current transaction, and mints the
// proof every store call requires. Outcomes:
//
//   - Tenant-scoped operation, chain missing at any level OR formula denied:
//     domain.ErrNotFound — unauthorized ≡ nonexistent, one error, one code
//     path, and exactly one chain-resolution query either way. Missing chains
//     also perform caller grant/rule and applicable decoy key reads, matching
//     the refusal work for an existing inaccessible chain without minting a
//     proof from unresolved or decoy data.
//   - Instance-scoped operation, formula denied: domain.ErrUnauthorized —
//     the grant-refusal contract; there is no tenant object whose
//     nonexistence could be mimicked.
//   - Registry or addressing bugs (unknown operation, scope depth mismatch):
//     loud errors, never uniform responses — these are programming errors,
//     not probe outcomes.
//
// The caller is an Identity, not a bare principal, because the MFA-mandatory
// rule is evaluated HERE, in the same transaction and after the grant check:
// session assurance is a property of how this session authenticated, and the
// chokepoint that mints the proof is the one place it cannot diverge from the
// grant table. A session-less caller (Identity.SessionID == "") is local host
// authority — bootstrap, break-glass, `hikyo admin` — and is exempt, presenting
// no session and therefore no factor.
func (a *TxAuthorizer) Authorize(ctx context.Context, caller Identity, op Operation, scope domain.Scope) (Proof, error) {
	spec, ok := registry.authorizationSpec(op)
	if !ok {
		return nil, fmt.Errorf("authz: operation %q is not in the operation registry", op)
	}
	if a.refuseDeveloperReach(ctx, caller, op, spec, scope) {
		return nil, domain.ErrNotFound
	}
	if caller.Principal == "" {
		return nil, errors.New("authz: empty principal")
	}

	// HTTP admission evaluates the exact request operation before reaching
	// here. The instance-connection credential also has a locked in-process
	// confinement invariant from #71, so preserve that one chokepoint guarantee
	// through a view derived from the same embedded OpenAPI registry. Other
	// in-process actors intentionally retain service-level semantics that may be
	// broader than today's public wire declarations (for example machine reveal).
	if !operation.IsNetwork(ctx) && caller.Class == domain.ClassInstanceConn {
		artifact := api.ArtifactInstanceCredential
		admitted, described := api.AuthorizationOperationAdmitsArtifact(string(op), artifact)
		if !described || !admitted {
			a.captureDenial(ctx, caller.Principal, op, spec, resolutionUnresolvable, domain.Scope{}, scope)
			if spec.class == ClassTenant {
				return nil, domain.ErrNotFound
			}
			return nil, domain.ErrUnauthorized
		}
	}

	switch spec.class {
	case ClassTenant:
		return a.authorizeTenant(ctx, caller, op, spec, scope, nil, nil)
	case ClassInstance:
		if scope != (domain.Scope{}) {
			return nil, fmt.Errorf("authz: instance operation %q addressed with a tenant scope", op)
		}
		return a.authorizeInstance(ctx, caller, op, spec)
	default:
		return nil, fmt.Errorf("authz: operation %q (class %d) does not mint proofs via Authorize", op, spec.class)
	}
}

// refuseDeveloperReach refuses a developer credential anything but delivery of
// its own environment, and records the denial. It decides from the asserted
// scope before any read, so a foreign existing scope and a missing one cost the
// same query work (#1713). Every proof-minting entry point (Authorize,
// AuthorizeKey, AuthorizeRule) must pass through it; other helpers rely on
// AdmitOperation confining developers to delivery.
func (a *TxAuthorizer) refuseDeveloperReach(ctx context.Context, caller Identity, op Operation, spec authorizationSpec, scope domain.Scope) bool {
	a.developerDenialIdentity = Identity{}
	if caller.Class != domain.ClassDeveloper {
		return false
	}
	a.developerDenialIdentity = caller
	if op == OpDeliveryFetch && scope == caller.DeveloperScope {
		return false
	}
	a.captureDenial(ctx, caller.Principal, op, spec, resolutionUnresolvable, domain.Scope{}, scope)
	return true
}

// AuthorizeFirst authorizes the first of ops, in order, that the caller holds and
// returns that proof with the operation that passed. A caller that must pick,
// before it knows what to ask for, between operations it may hold (a rotation
// verb is looked up under the verb itself or under inspect) decides from exactly
// the evaluation Authorize makes, member rules included, so the two cannot
// disagree.
//
// A refusal of one op is not recorded, but the refusal of the whole call is:
// when every op refuses, one denial is recorded under ops[0], the operation the
// caller was really asked to do, and its error is returned. Only an authorization
// refusal moves on to the next op; a fault is returned as it is. Keeping the
// unrecorded probe private to this method is what stops a caller from refusing
// quietly.
func (a *TxAuthorizer) AuthorizeFirst(ctx context.Context, caller Identity, scope domain.Scope, ops ...Operation) (Proof, Operation, error) {
	if len(ops) == 0 {
		return nil, "", errors.New("authz: AuthorizeFirst needs an operation")
	}
	for _, op := range ops {
		proof, err := a.authorizeUnrecorded(ctx, caller, op, scope)
		if err == nil {
			return proof, op, nil
		}
		if !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrUnauthorized) {
			return nil, "", err
		}
	}
	_, err := a.Authorize(ctx, caller, ops[0], scope)
	if err == nil {
		err = domain.ErrNotFound
	}
	return nil, "", err
}

// authorizeUnrecorded is Authorize with a refusal's denial dropped from the audit
// capture: the same evaluation, proof and error.
func (a *TxAuthorizer) authorizeUnrecorded(ctx context.Context, caller Identity, op Operation, scope domain.Scope) (Proof, error) {
	denials, captureErr := len(a.denials), a.captureErr
	proof, err := a.Authorize(ctx, caller, op, scope)
	if err != nil {
		a.denials, a.captureErr = a.denials[:denials], captureErr
	}
	return proof, err
}

// AuthorizeDEKRotation authorizes the instance-level rotation capability and,
// for a project DEK, also proves that the addressed project currently exists.
// Project key creation happens outside the transaction, so this check must run
// before any keyring preparation and again in the committing transaction.
func (a *TxAuthorizer) AuthorizeDEKRotation(ctx context.Context, caller Identity, scope domain.Scope) (Proof, error) {
	proof, err := a.Authorize(ctx, caller, OpRotateDEK, domain.Scope{})
	if err != nil {
		return nil, err
	}
	if scope == (domain.Scope{}) {
		return proof, nil
	}
	level, err := scope.Level()
	if err != nil {
		return nil, err
	}
	if level != domain.LevelProject {
		return nil, fmt.Errorf("authz: project DEK rotation requires a project scope")
	}
	if _, err := a.r.ResolveChain(ctx, scope); err != nil {
		return nil, err
	}
	return proof, nil
}

// ContractArtifactClass maps a resolved identity to the vocabulary used by
// x-hikyo-artifacts. Identity class, not bearer spelling, is authoritative.
func ContractArtifactClass(caller Identity) string {
	switch {
	case caller.Class == "":
		return operation.ArtifactLocal
	case caller.Class == domain.ClassHuman:
		return operation.ArtifactHumanSession
	case caller.Class == domain.ClassDeveloper:
		return operation.ArtifactDeveloperCredential
	case caller.Class == domain.ClassInstanceConn:
		return operation.ArtifactInstanceCredential
	case caller.Class == domain.ClassProvisioning:
		return operation.ArtifactSCIMCredential
	case domain.IsServiceAccountKind(caller.Class):
		return operation.ArtifactMachineCredential
	default:
		return ""
	}
}

// assuranceInadequate reports whether an MFA-mandatory operation must be
// refused for want of session assurance. It is evaluated only after the grant
// check succeeds, so a caller who does not hold the capability never learns a
// step-up is what they lack. A session-less caller (local host authority) is
// never gated, since it presents no session assurance to inspect.
func (a *TxAuthorizer) assuranceInadequate(caller Identity, op Operation) bool {
	return caller.SessionID != "" && FormulaDemandsMFA(op) && !AdequateAssurance(caller.Assurance)
}

func (a *TxAuthorizer) authorizeTenant(ctx context.Context, caller Identity, op Operation, spec authorizationSpec, scope domain.Scope, key *KeyTarget, targetRule *domain.Rule) (Proof, error) {
	principal := caller.Principal
	level, err := scope.Level()
	if err != nil {
		return nil, fmt.Errorf("authz: operation %q: %w", op, err)
	}
	if level != spec.level {
		return nil, fmt.Errorf("authz: operation %q requires a depth-%d scope, got depth %d", op, spec.level, level)
	}
	if (op == OpKeySchemaPublishEmpty || op == OpValueInitialize) && key == nil {
		return nil, errors.New("authz: empty-cell operation requires a key target")
	}
	// AuthorizeKey and AuthorizeRule enter here without passing Authorize.
	if a.refuseDeveloperReach(ctx, caller, op, spec, scope) {
		return nil, domain.ErrNotFound
	}

	chain, err := a.r.ResolveChain(ctx, scope)
	if err != nil {
		// domain.ErrNotFound passes through untouched: the uniform
		// nonexistent outcome, before any capability evaluation. The
		// unresolvable denial is captured for the durable flush — foreign
		// tenant or genuinely nonexistent, indistinguishable by design and
		// recorded indistinguishably (instance trail, caller-asserted
		// claims). Any other resolver error is a loud bug, not a probe
		// outcome, and mints no event.
		if errors.Is(err, domain.ErrNotFound) {
			if workErr := a.missingScopeRefusalWork(ctx, caller, op, spec, scope, key, targetRule); workErr != nil {
				return nil, workErr
			}
			a.captureDenial(ctx, principal, op, spec, resolutionUnresolvable, domain.Scope{}, scope)
		}
		return nil, err
	}

	grantPrincipal := principal
	if caller.Class == domain.ClassDeveloper {
		// The resolved chain must still be the credential's own.
		if op != OpDeliveryFetch || chain != caller.DeveloperScope {
			return nil, domain.ErrNotFound
		}
		settings, err := a.r.EnvironmentReauthSettings(ctx, string(chain.Env))
		if err != nil {
			return nil, err
		}
		if settings.Protected {
			a.captureDenial(ctx, caller.Principal, op, spec, resolutionResolvable, chain, scope)
			return nil, domain.ErrNotFound
		}
		grantPrincipal = caller.AuthorityPrincipal
	}
	allGrants, err := a.r.GrantsInOrg(ctx, grantPrincipal, chain.Org)
	if err != nil {
		return nil, err
	}
	grants, withheld, err := a.sessionGrants(ctx, caller, allGrants)
	if err != nil {
		return nil, err
	}
	held := evaluate(spec.formula, chain, grants)
	if caller.Class == domain.ClassDeveloper || op == OpDeveloperCredentialMint {
		rules, err := a.r.Rules(ctx, grantPrincipal)
		if err != nil {
			return nil, err
		}
		held = developerEnvironmentAuthority(chain, grants, rules)
	}
	var bound *domain.RuleKey
	var navigation []domain.Rule
	if op != OpDeveloperCredentialMint && rulesApply(caller) && (ruleSatisfiable(spec.formula) || targetRule != nil || ruleNavigationOperation(op)) && (!held || targetRule != nil) {
		// Rules join ordinary atom evaluation, complete delegation selectors,
		// and explicitly filtered metadata navigation inside this chokepoint.
		// A key-aware call resolves its key from the database on this path
		// whether or not any rule needs it: the denial's query count then
		// depends on the operation, never on which rules or keys exist.
		within := domain.ProjectID("")
		if rulesWithinProject(op, spec) {
			within = chain.Project
		}
		rules, err := a.callerRules(ctx, caller, chain.Org, within)
		if err != nil {
			return nil, err
		}
		var target *domain.RuleKey
		if key != nil {
			resolved, err := a.resolveKeyTarget(ctx, chain, *key, caller.Principal)
			if errors.Is(err, domain.ErrNotFound) {
				a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, domain.Scope{})
				return nil, domain.ErrNotFound
			}
			if err != nil {
				return nil, err
			}
			target = &resolved
			bound = target
		}
		if targetRule != nil {
			held, err = a.ruleDelegationHeld(ctx, spec.formula, chain, grants, rules, *targetRule)
			if errors.Is(err, domain.ErrNotFound) {
				a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, domain.Scope{})
				return nil, domain.ErrNotFound
			}
			if err != nil {
				return nil, err
			}
		} else {
			held = evaluateWithRules(spec.formula, chain, grants, rules, target)
			if !held {
				navigation = ruleNavigationReach(op, chain, rules, grants)
				held = len(navigation) > 0
			}
		}
	}
	if !held && personalOwnerFallback(op, caller) {
		// The owner lists masked and deletes their own personal values
		// whatever their grants (personal-values ADR, Who can do what). The
		// proof owner is the caller; set and reveal never reach this.
		held, err = a.r.PersonalOwnerHolds(ctx, chain, principal)
		if err != nil {
			return nil, err
		}
	}
	if !held && withheld != "" && evaluate(spec.formula, chain, allGrants) {
		// The authority is the caller's, pending a TOTP step-up (DEC-24).
		a.captureStepUpDenial(ctx, principal, op, spec, chain, withheld)
		return nil, domain.ErrUnauthorized
	}
	if !held {
		// Resolvable, unauthorized: the truthful resolved chain, tenant
		// trail.
		a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, domain.Scope{})
		return nil, domain.ErrNotFound
	}
	if op == OpKeySchemaPublishEmpty && key.kind != keyToCreate {
		a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, domain.Scope{})
		return nil, domain.ErrNotFound
	}
	if op == OpKeySchemaPublishEmpty || op == OpValueInitialize {
		if bound == nil {
			resolved, err := a.resolveKeyTarget(ctx, chain, *key, caller.Principal)
			if err != nil {
				if errors.Is(err, domain.ErrNotFound) {
					a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, domain.Scope{})
				}
				return nil, err
			}
			bound = &resolved
		}
		present, err := a.r.RuleKeyHasValue(ctx, chain, bound.ID)
		if err != nil {
			return nil, err
		}
		if !present && op == OpValueInitialize {
			present, err = a.r.RuleKeyHasConflictingDraft(ctx, chain, bound.ID, caller.Principal)
			if err != nil {
				return nil, err
			}
		}
		if present {
			a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, domain.Scope{})
			return nil, domain.ErrNotFound
		}
	}
	// Automation owns topology only within its granted project. Protected
	// environments cannot be deleted by a machine, including through a
	// definitions plan; checking here keeps both lifecycle entry points bound
	// to the same live protection state.
	if domain.IsServiceAccountKind(caller.Class) && op == OpEnvDelete {
		settings, err := a.r.EnvironmentReauthSettings(ctx, string(chain.Env))
		if err != nil {
			return nil, err
		}
		if settings.Protected {
			a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, scope)
			return nil, domain.ErrNotFound
		}
	}
	protected, permitted, err := a.selfConfigProfile(ctx, caller, op, chain, grants)
	if err != nil {
		return nil, err
	}
	if !permitted && withheld != "" {
		if _, unlocked, err := a.selfConfigProfile(ctx, caller, op, chain, allGrants); err != nil {
			return nil, err
		} else if unlocked {
			a.captureStepUpDenial(ctx, principal, op, spec, chain, withheld)
			return nil, domain.ErrUnauthorized
		}
	}
	if !permitted {
		a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, domain.Scope{})
		return nil, domain.ErrNotFound
	}
	// The machine-reveal conjunct (source-of-truth ADR; machine-identities ADR
	// "every fetch re-authorizes against current policy"). A workload or
	// automation principal satisfies a `reveal` atom only while the project's
	// machine-reveal opt-in is on - read live, in this transaction, never from
	// the grant rows. Withdrawing the opt-in therefore stops every machine
	// disclosure on the next request without touching a single grant, and a
	// grant row that outlived the opt-in is inert rather than a standing
	// decryption capability. Humans are untouched: their `reveal` is governed
	// by the reauthentication ceremony, not by this flag.
	if denied, err := a.machineRevealWithdrawn(ctx, caller, spec.formula, chain); err != nil {
		return nil, err
	} else if denied {
		a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, domain.Scope{})
		return nil, domain.ErrNotFound
	}
	// The protected profile adds instance-config to ordinary tenant formulas.
	// Its MFA requirement must follow that grant on reads and edits too.
	if a.assuranceInadequate(caller, op) || protected && caller.SessionID != "" && !AdequateAssurance(caller.Assurance) {
		// The grant is held; only the session's assurance is short. Revealing
		// the object's existence is fine — they can reach it — so this is a
		// grant-class refusal (ErrUnauthorized), not the nonexistent mask.
		a.captureDenial(ctx, principal, op, spec, resolutionResolvable, chain, domain.Scope{})
		return nil, domain.ErrUnauthorized
	}
	used := spec.formula
	if protected {
		// The self-config profile passed on instance authority, however the
		// operation's own formula was met.
		used = Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}
	}
	// After the last refusal: only a use that passes is recorded as E-23.
	if err := a.auditPublicInstanceUse(ctx, caller, used, chain, grants); err != nil {
		return nil, err
	}
	return &proof{kind: kindTenant, op: op, chain: chain, tok: a.tok, owner: grantPrincipal, selfConfig: protected, key: bound, navigation: navigation}, nil
}

// rulesWithinProject reports whether the chokepoint binds the caller's rules
// within the chain's project alone, reading that project's environments
// rather than the org's. It holds for an ordinary project or environment
// check: Reaches consults the chain's project only, and a rule bound within
// it reaches nothing elsewhere, so the narrower read cannot widen reach.
// Delegation compares selectors within the chain's project alone, so it binds
// there too (#1656). Navigation lists every project and keeps the org-wide
// binding. It depends on the operation alone, never on the chain, so a missing
// scope chooses the same.
func rulesWithinProject(op Operation, spec authorizationSpec) bool {
	return spec.level >= domain.LevelProject && !ruleNavigationOperation(op)
}

// missingScopeRefusalWork equalizes application-controlled query work with a
// resolvable grant denial. Only the authenticated caller's grants/rules are
// read; key metadata uses an empty decoy chain, never caller-asserted ancestry.
// The asserted scope only picks, in memory, how many key reads to repeat.
// All results are discarded. The caller retains the original missing result
// and cannot enter formula evaluation or proof construction from this helper.
func (a *TxAuthorizer) missingScopeRefusalWork(ctx context.Context, caller Identity, op Operation, spec authorizationSpec, scope domain.Scope, key *KeyTarget, targetRule *domain.Rule) error {
	// The refused path's statement, keyed by the asserted org so both read the
	// same rows of the caller's own.
	grants, err := a.r.GrantsInOrg(ctx, caller.Principal, scope.Org)
	if err != nil {
		return err
	}
	if _, _, err := a.sessionGrants(ctx, caller, grants); err != nil {
		return err
	}
	if op == OpDeveloperCredentialMint && caller.Class != domain.ClassDeveloper {
		// A refused mint reads the caller's rules unscoped, whatever its
		// class (authorizeTenant), and reads no other rules.
		if _, err := a.r.Rules(ctx, caller.Principal); err != nil {
			return err
		}
	} else if rulesApply(caller) && (ruleSatisfiable(spec.formula) || targetRule != nil || ruleNavigationOperation(op)) {
		// The same read as the refused path's: within the decoy project
		// when that path would bind within the chain's, which holds no
		// environment, so the statements match and nothing is learned.
		within := domain.ProjectID("")
		if rulesWithinProject(op, spec) {
			within = decoyProject
		}
		rules, err := a.callerRules(ctx, caller, "", within)
		if err != nil {
			return err
		}
		// A rule target binds its environment names against the project's
		// environments (#1447): the decoy read over an empty scope, which
		// holds none, so a missing project costs what a refused one does
		// and runs the same per-project statement.
		if targetRule != nil {
			if _, err := a.r.RuleEnvRefs(ctx, "", decoyProject); err != nil {
				return err
			}
			for _, id := range selectorKeyIDs(rules, domain.CapManageMembers, scope, delegatedWhere(*targetRule)) {
				_, err := a.r.ResolveRuleKey(ctx, decoyOrg, decoyProject, id, "")
				if err != nil && !errors.Is(err, domain.ErrNotFound) {
					return err
				}
			}
		}
		if key != nil {
			_, err := a.resolveKeyTarget(ctx, domain.Scope{Org: decoyOrg}, *key, caller.Principal)
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				return err
			}
		}
	}
	if personalOwnerFallback(op, caller) {
		// The decoy owner read in an org that does not exist, which holds nothing.
		if _, err := a.r.PersonalOwnerHolds(ctx, domain.Scope{Org: decoyOrg}, caller.Principal); err != nil {
			return err
		}
	}
	return nil
}

// decoyOrg and decoyProject are ids that nothing holds, for decoy reads that
// must run the statement a resolvable refusal runs. An empty org would be
// refused as forgotten (rowsec), which would tell a missing scope from a
// foreign one.
const (
	decoyOrg     = "-"
	decoyProject = "-"
)

// personalOwnerFallback names the two operations an owner may perform on
// their own personal values without the formula: list masked and delete.
// One predicate serves the resolvable denial and the missing-chain decoy, so
// the two refusals cannot drift apart in work.
func personalOwnerFallback(op Operation, caller Identity) bool {
	return (op == OpPersonalValueList || op == OpPersonalValueDelete) && caller.Class == domain.ClassHuman
}

// machineRevealWithdrawn reports whether a machine caller is reaching for a
// `reveal` atom in a project whose machine-reveal opt-in is off. Formulas
// without a reveal atom, human callers and instance-scoped chains never
// consult the project row.
func (a *TxAuthorizer) machineRevealWithdrawn(ctx context.Context, caller Identity, f Formula, chain domain.Scope) (bool, error) {
	if !domain.IsServiceAccountKind(caller.Class) || chain.Project == "" {
		return false, nil
	}
	// Both disclosure atoms: the opt-in governs machine access to plaintext,
	// current (`reveal`) and superseded (`reveal-history`) alike - the
	// permission model keeps them independent of each other, not of the
	// opt-in.
	demandsReveal := false
	for _, atom := range f {
		if atom.Cap == domain.CapReveal || atom.Cap == domain.CapRevealHistory {
			demandsReveal = true
			break
		}
	}
	if !demandsReveal {
		return false, nil
	}
	st, err := a.r.ProjectMachineReveal(ctx, string(chain.Project))
	if errors.Is(err, domain.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return !st.Enabled, nil
}

// MachineRevealOptIn reports the project's machine-reveal opt-in for callers
// that project grants per key (the delivery path) rather than per formula,
// together with the opt-in's GENERATION - a counter every flip advances, so
// a cursor bound to it moves on every flip (machine-identities ADR: "any
// authorization movement invalidates the cursor", naming the opt-in change),
// including for a principal whose grant rows make the flip invisible and
// across an off-on-off pair between two polls. A machine identity without
// the opt-in is delivered secret presence only, whatever reveal rows it
// holds. Humans always answer true at generation 0: the flag governs machine
// disclosure and nothing else.
func (a *TxAuthorizer) MachineRevealOptIn(ctx context.Context, caller Identity, project domain.ProjectID) (bool, int64, error) {
	if !domain.IsServiceAccountKind(caller.Class) {
		return true, 0, nil
	}
	st, err := a.r.ProjectMachineReveal(ctx, string(project))
	if errors.Is(err, domain.ErrNotFound) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	return st.Enabled, st.Generation, nil
}

func (a *TxAuthorizer) authorizeInstance(ctx context.Context, caller Identity, op Operation, spec authorizationSpec) (Proof, error) {
	if (op == OpSelfConfigStatus || op == OpSelfConfigAdopt || op == OpSelfConfigPreview) && caller.Class != "" && caller.Class != domain.ClassHuman {
		a.captureDenial(ctx, caller.Principal, op, spec, resolutionResolvable, domain.Scope{}, domain.Scope{})
		return nil, domain.ErrUnauthorized
	}
	principal := caller.Principal
	// Only instance-scope grants cover the instance scope.
	allGrants, err := a.r.GrantsInOrg(ctx, principal, "")
	if err != nil {
		return nil, err
	}
	grants, withheld, err := a.sessionGrants(ctx, caller, allGrants)
	if err != nil {
		return nil, err
	}
	if withheld != "" && evaluate(spec.formula, domain.Scope{}, allGrants) && !evaluate(spec.formula, domain.Scope{}, grants) {
		a.captureStepUpDenial(ctx, principal, op, spec, domain.Scope{}, withheld)
		return nil, domain.ErrUnauthorized
	}
	if !evaluate(spec.formula, domain.Scope{}, grants) {
		// Instance-scoped grant refusal: no tenant object exists, the
		// denial lands in the instance trail.
		a.captureDenial(ctx, principal, op, spec, resolutionResolvable, domain.Scope{}, domain.Scope{})
		return nil, domain.ErrUnauthorized
	}
	if a.assuranceInadequate(caller, op) {
		a.captureDenial(ctx, principal, op, spec, resolutionResolvable, domain.Scope{}, domain.Scope{})
		return nil, domain.ErrUnauthorized
	}
	if err := a.auditPublicInstanceUse(ctx, caller, spec.formula, domain.Scope{}, grants); err != nil {
		return nil, err
	}
	return &proof{kind: kindInstance, op: op, tok: a.tok, selfConfigAdmin: selfConfigSessionEligible(caller) && evaluate(Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}, domain.Scope{}, grants)}, nil
}

// SystemAuthority mints a SystemProof for one of the closed no-principal
// mint sites (boot, migration, recovery-mode reconciliation, break-glass,
// scheduler).
// It is not generic store authority: the proof is operation- and
// transaction-bound like every other kind, against the site's closed
// operation set in the system registry — growth of either set fails the
// build until the tenant-isolation ADR is amended (invariant 11).
func SystemAuthority(site SystemSite, tok *TxToken) (Proof, error) {
	if site == SiteSelfConfigRuntime || site == SiteSelfConfigRecovery || site == SiteSelfConfigSeed || site == SiteBreakGlass {
		return nil, fmt.Errorf("authz: %q authority requires its bound resolver", site)
	}
	if _, ok := systemSites[site]; !ok {
		return nil, fmt.Errorf("authz: %q is not a registered system mint site", site)
	}
	if tok == nil {
		return nil, errors.New("authz: system authority requires a live transaction")
	}
	return &proof{kind: kindSystem, op: Operation("system:" + site), site: site, tok: tok}, nil
}

// BreakGlassAuthority is local host authority. No network operation can mint it,
// even with valid admin grants.
func (a *TxAuthorizer) BreakGlassAuthority(ctx context.Context) (Proof, error) {
	if operation.IsNetwork(ctx) {
		return nil, errors.New("authz: break-glass authority is unavailable to network operations")
	}
	return &proof{kind: kindSystem, op: Operation("system:" + SiteBreakGlass), site: SiteBreakGlass, tok: a.tok}, nil
}

// ScopedSystemAuthority mints system authority carrying a database-resolved
// tenant chain. It exists for system jobs whose durable audit rows belong to
// the acted-on tenant trail: callers may supply identifiers, but the proof
// carries only the canonical chain resolved inside this transaction.
func (a *TxAuthorizer) ScopedSystemAuthority(ctx context.Context, site SystemSite, scope domain.Scope) (Proof, error) {
	if site == SiteSelfConfigRuntime || site == SiteSelfConfigRecovery || site == SiteSelfConfigSeed || site == SiteBreakGlass {
		return nil, fmt.Errorf("authz: %q authority requires its bound resolver", site)
	}
	if _, ok := systemSites[site]; !ok {
		return nil, fmt.Errorf("authz: %q is not a registered system mint site", site)
	}
	if a == nil || a.tok == nil {
		return nil, errors.New("authz: scoped system authority requires a live transaction")
	}
	if scope.Org == "" {
		return nil, errors.New("authz: scoped system authority requires a tenant scope")
	}
	chain, err := a.r.ResolveChain(ctx, scope)
	if err != nil {
		return nil, err
	}
	return &proof{
		kind: kindSystem, op: Operation("system:" + site), site: site,
		chain: chain, tok: a.tok,
	}, nil
}

// evaluate answers the formula: every atom must be covered by at least one
// grant. Grants are purely additive and inherit downward, so a grant covers
// an atom when its capability matches and its scope is an ancestor of (or
// equal to) the resolved chain truncated to the atom's level. No deny rules
// exist, so there is no ordering to reason about.
func evaluate(f Formula, chain domain.Scope, grants []domain.Grant) bool {
	for _, atom := range f {
		target := truncate(chain, atom.At)
		held := false
		for _, g := range grants {
			if g.Capability == atom.Cap && covers(g.Scope, target) {
				held = true
				break
			}
		}
		if !held {
			return false
		}
	}
	return true
}

// truncate cuts a resolved chain to the given level. Exhaustive over the
// Level enum: LevelNone is the instance scope (empty chain), and an unknown
// level is a registry programming error, per this package's loud-errors
// doctrine (invariant 6 additionally validates atom levels statically).
func truncate(s domain.Scope, l domain.Level) domain.Scope {
	switch l {
	case domain.LevelNone:
		return domain.Scope{}
	case domain.LevelOrg:
		return domain.Scope{Org: s.Org}
	case domain.LevelProject:
		return domain.Scope{Org: s.Org, Project: s.Project}
	case domain.LevelEnv:
		return s
	default:
		panic(fmt.Sprintf("authz: unknown scope level %d in a formula atom", l))
	}
}

// covers reports whether grant scope g is an ancestor-or-equal of target.
// The instance scope (zero) covers everything — instance grants inherit
// downward like every other scope (permission-model ADR). A grant deeper than the
// target never covers it.
func covers(g, target domain.Scope) bool {
	if g.Org == "" {
		return true
	}
	if g.Org != target.Org {
		return false
	}
	if g.Project == "" {
		return true
	}
	if g.Project != target.Project {
		return false
	}
	if g.Env == "" {
		return true
	}
	return g.Env == target.Env
}

// Token exposes the attempt's transaction identity to the enumerated
// system mint sites (boot's keyring reads and writes and its one compat
// audit insert), which have no
// principal to authorize and therefore call SystemAuthority instead of
// Authorize. A token alone authorizes nothing — minting the proof is what
// is privileged, and SystemAuthority checks the site registry.
func (a *TxAuthorizer) Token() *TxToken { return a.tok }

// CallerHolds answers a UI-affordance question about THE CALLER: would this
// identity satisfy `op` at this scope, right now?
//
// It is deliberately NOT an authorization decision and it mints no denial
// event. Authorize() is still the only thing that produces a proof and the
// only thing that lets an operation proceed; this reads the same grant table
// through the same predicate so the two cannot disagree, and it exists because
// a surface has to know what to OFFER before anyone acts.
//
// Concretely (#58): the write-only editing path is a first-class one — `edit`
// without `reveal` is a valid, supported state the permission model refuses to
// reject — so the value editor has to say "replace without seeing the current
// value" to a principal who cannot reveal, and "leave empty to keep unchanged"
// to one who can. Deriving that from whether a cell happens to be revealed on
// screen would make the affordance a function of what the human last clicked
// rather than of what they may do.
//
// It takes a resolved Identity rather than a bare principal id, and answers
// only about that identity — an exported probe that accepted any principal
// would be an unaudited "what can THEY do?" oracle waiting for its first
// caller. It applies the same session policy the chokepoint does beyond the
// grant check (the MFA-mandatory floor), so a password-only session is not
// told it may reveal while real authorization refuses it.
//
// It discloses only the caller's OWN capability on a scope they already
// resolved, which is exactly what the reveal ceremony's own refusals already
// tell them, and which they can read off their own grants.
func (a *TxAuthorizer) CallerHolds(ctx context.Context, caller Identity,
	op Operation, scope domain.Scope) (bool, error) {
	if caller.Principal == "" {
		return false, errors.New("authz: empty principal")
	}
	_, chain, holds, err := a.principalFormulaEvaluation(ctx, caller, op, scope, nil)
	if err != nil {
		return false, err
	}
	if !holds {
		return false, nil
	}
	// Formula evaluation already checked the profile's grant conjunction.
	// Read its marker from that same grant result without another query.
	protected, err := a.r.IsSelfConfigScope(ctx, chain)
	if err != nil || protected && !selfConfigSessionEligible(caller) {
		return false, err
	}
	// The same assurance floor Authorize() applies after the grant check. A
	// surface that offered `reveal` to a password-only session would be
	// offering something the chokepoint is about to refuse.
	return !a.assuranceInadequate(caller, op), nil
}

// CallerHoldsKeys is CallerHolds for each of many keys and a few operations:
// a listing that says which of its rows the caller may act on. It answers at
// the listing's own proof, so the chain is not resolved again and the grants
// are read once, narrowed to its organisation as Authorize reads them. The
// result holds one row per operation, in the order given, and one answer per
// key. The same checks as CallerHolds with a key target apply, no operation or
// denial is recorded, and it answers only about the caller. The keys are ones
// the caller already listed, so they are not resolved again.
func (a *TxAuthorizer) CallerHoldsKeys(ctx context.Context, caller Identity,
	p Proof, keys []domain.RuleKey, ops ...Operation) ([][]bool, error) {
	if caller.Principal == "" {
		return nil, errors.New("authz: empty principal")
	}
	listing, ok := p.(*proof)
	if !ok || listing == nil || listing.kind != kindTenant || listing.tok != a.tok || !a.tok.alive() {
		return nil, errors.New("authz: key affordances need a tenant proof of this transaction")
	}
	grants, err := a.r.GrantsInOrg(ctx, caller.Principal, listing.chain.Org)
	if err != nil {
		return nil, err
	}
	if grants, _, err = a.sessionGrants(ctx, caller, grants); err != nil {
		return nil, err
	}
	out := make([][]bool, len(ops))
	for i, op := range ops {
		if out[i], err = a.holdsKeys(ctx, caller, op, listing.chain, grants, keys); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// holdsKeys answers CallerHoldsKeys for one operation from grants already read.
func (a *TxAuthorizer) holdsKeys(ctx context.Context, caller Identity, op Operation,
	chain domain.Scope, grants []domain.Grant, keys []domain.RuleKey) ([]bool, error) {
	spec, ok := registry.authorizationSpec(op)
	if !ok {
		return nil, fmt.Errorf("authz: operation %q is not in the operation registry", op)
	}
	chain = truncate(chain, spec.level)
	if level, err := chain.Level(); err != nil || level != spec.level {
		return nil, fmt.Errorf("authz: operation %q requires a depth-%d proof", op, spec.level)
	}
	out := make([]bool, len(keys))
	protected, permitted, err := a.selfConfigProfile(ctx, caller, op, chain, grants)
	if err != nil {
		return nil, err
	}
	if !permitted || protected && !selfConfigSessionEligible(caller) || a.assuranceInadequate(caller, op) {
		return out, nil
	}
	held := evaluate(spec.formula, chain, grants)
	var rules []domain.Rule
	if !held && rulesApply(caller) && ruleSatisfiable(spec.formula) {
		if rules, err = a.callerRules(ctx, caller, chain.Org, chain.Project); err != nil {
			return nil, err
		}
	}
	// Validate each rule once, not once per key: validation is quadratic in a
	// rule's items and this runs for every listed key.
	rules = slices.DeleteFunc(slices.Clone(rules), func(r domain.Rule) bool {
		return !slices.ContainsFunc(spec.formula, func(atom Atom) bool { return atom.Cap == r.Capability }) || r.Validate() != nil
	})
	// Which atoms the grants leave open does not depend on the key.
	open := slices.DeleteFunc(slices.Clone(spec.formula), func(atom Atom) bool {
		return evaluate(Formula{atom}, chain, grants)
	})
	for i := range keys {
		out[i] = held || !slices.ContainsFunc(open, func(atom Atom) bool {
			return !slices.ContainsFunc(rules, func(r domain.Rule) bool { return r.Reaches(atom.Cap, atom.At, chain, &keys[i]) })
		})
	}
	return out, nil
}

// HoldsInstanceCapability reports whether the caller's own grants satisfy an
// INSTANCE-scoped operation's formula and its assurance floor, WITHOUT
// recording an operation or a denial. It is the disclosure-safe "may I even
// attempt this instance surface" check the UI gates on; real authorization is
// still evaluated at the chokepoint per request.
//
// It deliberately mirrors authorizeInstance rather than CallerHolds: an
// instance op evaluates its formula against the empty scope and resolves no
// tenant chain, so routing it through the scoped path (CallerHolds) would ask
// ResolveChain to resolve an empty scope and error. It refuses a non-instance
// op for the same reason — the caller would get a silently wrong answer.
func (a *TxAuthorizer) HoldsInstanceCapability(ctx context.Context, caller Identity, op Operation) (bool, error) {
	if caller.Principal == "" {
		return false, errors.New("authz: empty principal")
	}
	spec, ok := registry.authorizationSpec(op)
	if !ok {
		return false, fmt.Errorf("authz: operation %q is not in the operation registry", op)
	}
	if spec.class != ClassInstance {
		return false, fmt.Errorf("authz: operation %q is not instance-scoped", op)
	}
	if (op == OpSelfConfigStatus || op == OpSelfConfigAdopt || op == OpSelfConfigPreview) && !selfConfigSessionEligible(caller) {
		return false, nil
	}
	holds, err := a.principalInstanceHolds(ctx, caller, spec)
	if err != nil || !holds {
		return false, err
	}
	return !a.assuranceInadequate(caller, op), nil
}

// principalInstanceHolds is the grant half of an instance-scoped evaluation:
// the principal's current grants against the formula at the empty scope.
// Grant resolution returns nothing for a principal that is not active
// (restricted, erased) or not reconciled after a restore, so status is part
// of the answer, not a separate check.
func (a *TxAuthorizer) principalInstanceHolds(ctx context.Context, holder Identity, spec authorizationSpec) (bool, error) {
	grants, err := a.callerGrants(ctx, holder)
	if err != nil {
		return false, err
	}
	return evaluate(spec.formula, domain.Scope{}, grants), nil
}

// RecordedPrincipalHolds checks the grant formula for a principal recorded as
// authority on a standing delegation. It deliberately does not synthesize a
// caller identity or apply session policy: the principal is not the caller,
// and the delegation's own fetch path records the decision and its outcome.
//
// A non-nil key is resolved from the database in this transaction on every call,
// whatever answers the formula: a key that does not exist is "does not hold" even
// for a principal whose environment-wide grants would cover it. It also lets the
// recorded principal's key-narrowed member access rules take part, exactly as
// AuthorizeKey does for a caller.
// The CALLER stays the actor of any denial, and AuthorityID names the principal.
func (a *TxAuthorizer) RecordedPrincipalHolds(ctx context.Context, caller Identity,
	principal domain.PrincipalID, op Operation, scope domain.Scope, key *KeyTarget) (bool, error) {
	if caller.Principal == "" {
		return false, errors.New("authz: empty caller principal")
	}
	if principal == "" {
		return false, errors.New("authz: empty recorded authority principal")
	}
	spec, chain, holds, err := a.principalFormulaEvaluation(ctx, Identity{Principal: principal}, op, scope, key)
	if err != nil {
		return false, err
	}
	if !holds {
		before := len(a.denials)
		if chain == (domain.Scope{}) {
			a.captureDenial(ctx, caller.Principal, op, spec, resolutionUnresolvable, domain.Scope{}, scope)
		} else {
			a.captureDenial(ctx, caller.Principal, op, spec, resolutionResolvable, chain, domain.Scope{})
		}
		if len(a.denials) > before {
			event := &a.denials[len(a.denials)-1].Event
			event.Actor.CredentialID = caller.CredentialID
			event.AuthorityID = string(principal)
		}
	}
	return holds, nil
}

func (a *TxAuthorizer) principalFormulaEvaluation(ctx context.Context, holder Identity,
	op Operation, scope domain.Scope, key *KeyTarget) (authorizationSpec, domain.Scope, bool, error) {
	principal := holder.Principal
	spec, ok := registry.authorizationSpec(op)
	if !ok {
		return authorizationSpec{}, domain.Scope{}, false, fmt.Errorf("authz: operation %q is not in the operation registry", op)
	}
	chain, err := a.r.ResolveChain(ctx, scope)
	if err != nil {
		// Unresolvable is "no", not an error to surface: this is a race with
		// scope deletion, and a missing scope cannot satisfy an affordance or a
		// recorded delegation.
		if errors.Is(err, domain.ErrNotFound) {
			return spec, domain.Scope{}, false, nil
		}
		return authorizationSpec{}, domain.Scope{}, false, err
	}
	grants, err := a.callerGrants(ctx, holder)
	if err != nil {
		return authorizationSpec{}, domain.Scope{}, false, err
	}
	_, permitted, err := a.selfConfigProfile(ctx, Identity{Principal: principal}, op, chain, grants)
	if err != nil {
		return authorizationSpec{}, domain.Scope{}, false, err
	}
	// A key target is resolved on EVERY call, before any grant can answer: a key
	// that no longer exists (deleted, or gone from the project) is "does not hold"
	// even for a principal whose environment-wide grants would otherwise cover it,
	// so a standing delegation never survives the key it was recorded for.
	var resolved domain.RuleKey
	if key != nil {
		var err error
		resolved, err = a.resolveKeyTarget(ctx, chain, *key, principal)
		if errors.Is(err, domain.ErrNotFound) {
			return spec, chain, false, nil
		}
		if err != nil {
			return authorizationSpec{}, domain.Scope{}, false, err
		}
	}
	holds := permitted && evaluate(spec.formula, chain, grants)
	if holds || !permitted || key == nil || !ruleSatisfiable(spec.formula) {
		return spec, chain, holds, nil
	}
	rules, err := a.r.Rules(ctx, principal)
	if err != nil {
		return authorizationSpec{}, domain.Scope{}, false, err
	}
	return spec, chain, evaluateWithRules(spec.formula, chain, grants, rules, &resolved), nil
}
