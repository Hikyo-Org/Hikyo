package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/Hikyo-Org/hikyo/internal/transit"
)

type adapterReauthConsumer interface {
	ConsumeAdapterReauthWindow(context.Context, *authz.TxAuthorizer, string, string, ReauthIntent, time.Time) error
}

type Adapters struct {
	DB      *store.DB
	Auth    *Auth
	Keyring *crypto.Keyring
	// Budget applies the § 179 adapter sync/trigger concurrency bound (4 per
	// org). Nil disables it. The per-principal 10/min rate is deferred (see
	// budget.go).
	Budget         *Budget
	Now            func() time.Time
	ModuleFactory  adapter.ModuleFactory
	reauthConsumer adapterReauthConsumer
}

func (s *Adapters) now() time.Time {
	return nowOr(s.Now)
}

// requireProjectScope enforces the project-scoped precondition shared by the
// adapter and dynamic-provider operations: a project must be addressed, no
// environment may be pinned, and every supplied id must be non-empty. msg is the
// operation's own invalid-argument message, preserved verbatim per call site.
func requireProjectScope(scope domain.Scope, msg string, ids ...string) error {
	bad := scope.Project == "" || scope.Env != ""
	for _, id := range ids {
		bad = bad || id == ""
	}
	if bad {
		return fmt.Errorf("%w: %s", domain.ErrInvalid, msg)
	}
	return nil
}

// auditSuperseded records the EventAdapterSuperseded audit event when a newly
// enqueued job displaced a prior one. prev is the superseded job id; an empty
// prev means nothing was superseded and no event is written.
func auditSuperseded(ctx context.Context, r store.Repos, proof authz.Proof, principal domain.PrincipalID, targetID, prev, next string) error {
	if prev == "" {
		return nil
	}
	event, err := domainEvent(ctx, audit.EventAdapterSuperseded, principal,
		audit.Object{Type: "adapter-target", ID: targetID},
		audit.Payload{"previous_job_id": prev, "job_id": next})
	if err != nil {
		return err
	}
	return r.Audit().InsertTenant(ctx, proof, event)
}

type AdapterTargetView struct {
	Target    store.AdapterTarget
	Conflicts []store.AdapterConflictArtifact
	Mapping   []adapter.ManifestEntry
	Workflow  string
}

type AdapterView struct {
	Adapter         store.AdapterRecord
	Targets         []AdapterTarget
	TargetConflicts map[string][]store.AdapterConflictArtifact
}

// AdapterTarget intentionally shares a store-owned type with transport mapping.
// This sanctioned seam follows the system-architecture ADR; boundary_test.go
// enforces that handlers never import internal/store directly.
type AdapterTarget = store.AdapterTarget

// AdapterTargetKey intentionally shares a store-owned type with transport mapping.
// This sanctioned seam follows the system-architecture ADR; boundary_test.go
// enforces that handlers never import internal/store directly.
type AdapterTargetKey = store.AdapterTargetKey

// AdapterConflictEntry intentionally shares a store-owned type with transport mapping.
// This sanctioned seam follows the system-architecture ADR; boundary_test.go
// enforces that handlers never import internal/store directly.
type AdapterConflictEntry = store.AdapterConflictEntry

// AdapterConflictArtifact intentionally shares a store-owned type with transport mapping.
// This sanctioned seam follows the system-architecture ADR; boundary_test.go
// enforces that handlers never import internal/store directly.
type AdapterConflictArtifact = store.AdapterConflictArtifact

// AdapterRecord intentionally shares a store-owned type with transport mapping.
// This sanctioned seam follows the system-architecture ADR; boundary_test.go
// enforces that handlers never import internal/store directly.
type AdapterRecord = store.AdapterRecord

// AdapterMove intentionally shares a store-owned type with transport mapping.
// This sanctioned seam follows the system-architecture ADR; boundary_test.go
// enforces that handlers never import internal/store directly.
type AdapterMove = store.AdapterMove

// AdapterMoveTarget exposes pending target metadata through the service seam,
// keeping transport mappings and fixtures independent of store imports.
type AdapterMoveTarget = store.AdapterMoveTarget

type AdapterTargetInput struct {
	AllowEnvironmentCreate bool
	EnvironmentID          string
	DestinationKind        string
	DestinationOwner       string
	DestinationName        string
	DestinationEnvironment string
	Visibility             string
	SelectedRepositoryIDs  []int64
	NamePrefix             string
	KeyIDs                 []string
	// GitLab only: the environment_scope ("*" when empty) and per-target
	// variable flags. Every other provider refuses them.
	DestinationScope  string
	VariableProtected bool
	VariableHidden    bool
	VariableExpand    bool
	// KeySelection is resolved into KeyIDs before any ceremony (#157) and is
	// never stored.
	KeySelection *AdapterKeySelection
}

func adapterDestination(input AdapterTargetInput) adapter.Destination {
	return adapter.Destination{
		Kind: adapter.DestinationKind(input.DestinationKind), Owner: input.DestinationOwner,
		Name: input.DestinationName, Environment: input.DestinationEnvironment,
		Visibility: input.Visibility, SelectedRepositoryIDs: append([]int64(nil), input.SelectedRepositoryIDs...),
		Scope: input.DestinationScope,
	}
}

// normalizeTargetInput applies provider-specific target rules before any
// provider call: GitLab defaults its scope to every environment, and every
// other provider refuses GitLab-only fields rather than ignoring them.
func normalizeTargetInput(provider string, input *AdapterTargetInput) error {
	if provider == string(adapter.GitLabProvider) {
		input.DestinationScope = cmp.Or(input.DestinationScope, "*")
		if input.DestinationKind != string(adapter.Repository) && input.DestinationKind != string(adapter.Organization) {
			return fmt.Errorf("%w: a GitLab target is a project (repository) or group (organization)", domain.ErrInvalid)
		}
		if input.AllowEnvironmentCreate {
			return fmt.Errorf("%w: GitLab targets do not create environments; use an environment scope", domain.ErrInvalid)
		}
		return nil
	}
	if input.DestinationScope != "" || input.VariableProtected || input.VariableHidden || input.VariableExpand {
		return fmt.Errorf("%w: environment scope and variable flags apply only to GitLab targets", domain.ErrInvalid)
	}
	if provider == string(adapter.AWSSecretsManagerProvider) {
		if err := adapter.ValidateAWSSecretsManagerDestination(adapterDestination(*input)); err != nil {
			// This validator uses only fixed wording and caller-supplied routing,
			// never a provider response or credential descriptor.
			return invalidDetail("%s", err)
		}
	}
	return nil
}

func targetMutation(id, adapterID string, input AdapterTargetInput, connection adapter.Connection) store.AdapterTargetMutation {
	repositoryID := int64(0)
	if input.DestinationKind == string(adapter.Environment) {
		repositoryID = connection.RepositoryID
	}
	return store.AdapterTargetMutation{
		ID: id, AdapterID: adapterID, EnvironmentID: input.EnvironmentID,
		DestinationKind: input.DestinationKind, DestinationOwner: input.DestinationOwner,
		DestinationName: input.DestinationName, DestinationEnvironment: input.DestinationEnvironment,
		DestinationID: connection.DestinationID, RepositoryID: repositoryID,
		Visibility: input.Visibility, SelectedRepositoryIDs: append([]int64(nil), input.SelectedRepositoryIDs...),
		NamePrefix: input.NamePrefix, KeyIDs: append([]string(nil), input.KeyIDs...),
		DestinationScope: input.DestinationScope, VariableProtected: input.VariableProtected,
		VariableHidden: input.VariableHidden, VariableExpand: input.VariableExpand,
	}
}

func (s *Adapters) environmentCreateAudit(actor Actor, scope domain.Scope, targetID string, input AdapterTargetInput, correlationID string) (func(context.Context) error, func(context.Context, error) error) {
	var effectID string
	payload := audit.Payload{"surface": "environment", "effective_name": input.DestinationEnvironment, "disposition": "create"}
	before := func(ctx context.Context) error {
		return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			now := store.CanonTime(s.now())
			caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
			if err != nil {
				return err
			}
			event, err := newAuditEvent(ctx, audit.EventAdapterPushIntent, caller.Principal, audit.Object{Type: "adapter-target", ID: targetID}, audit.OutcomeIntent, correlationID, payload)
			if err != nil {
				return err
			}
			fence := store.AdapterConfigureFence{
				TargetID: targetID, EnvironmentID: input.EnvironmentID, DestinationKind: input.DestinationKind,
				DestinationOwner: input.DestinationOwner, DestinationName: input.DestinationName, DestinationEnvironment: input.DestinationEnvironment,
				Generation: 1, EffectID: event.ID, LeaseExpiresAt: now.Add(adapter.LeaseTime), At: now,
			}
			if err := r.Adapters().BeginConfigureEffect(ctx, proof, fence); err != nil {
				return err
			}
			if err := r.Audit().InsertTenant(ctx, proof, event); err != nil {
				return err
			}
			effectID = event.ID
			return nil
		})
	}
	after := func(ctx context.Context, providerErr error) error {
		if effectID == "" {
			return fmt.Errorf("%w: environment configure effect has no durable fence", domain.ErrConflict)
		}
		return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			now := store.CanonTime(s.now())
			caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
			if err != nil {
				return err
			}
			outcome, state := audit.OutcomeSuccess, "succeeded"
			if providerErr != nil {
				outcome, state = audit.OutcomeFailure, "failed"
			}
			event, err := newAuditEvent(ctx, audit.EventAdapterPushOutcome, caller.Principal, audit.Object{Type: "adapter-target", ID: targetID}, outcome, correlationID, payload)
			if err != nil {
				return err
			}
			if err := r.Adapters().FinishConfigureEffect(ctx, proof, targetID, effectID, state, now); err != nil {
				return err
			}
			return r.Audit().InsertTenant(ctx, proof, event)
		})
	}
	return before, after
}

type CreateAdapterRequest struct {
	Provider   string
	Origin     string
	Credential []byte
	Target     AdapterTargetInput
	// GitLab-only transport policy (#159). The pin and bundle are public
	// material; AllowPersonalToken is the documented protected opt-in for a
	// broader personal access token and is recorded in the audit payload.
	SPKIPin            string
	CABundlePEM        string
	AllowPersonalToken bool
}

func (r CreateAdapterRequest) config() adapter.Config {
	return adapter.Config{Origin: r.Origin, SPKIPin: r.SPKIPin, CABundlePEM: r.CABundlePEM, AllowPersonalToken: r.AllowPersonalToken}
}

// AdapterTargetFlagPatch preserves omitted transport fields during target updates.
// A nil patch means the caller supplied complete target state.
type AdapterTargetFlagPatch struct {
	VariableProtected, VariableHidden, VariableExpand *bool
}

type UpdateAdapterTargetRequest struct {
	Flags              *AdapterTargetFlagPatch
	TargetID           string
	ExpectedGeneration int64
	Target             AdapterTargetInput
}

// TargetMutationResult is the closed result of applying target intent. Its
// unexported marker keeps callers from inventing a third transport workflow.
type TargetMutationResult interface {
	targetMutationResult()
}

type TargetMutationUpdated struct {
	Target store.AdapterTarget
}

func (TargetMutationUpdated) targetMutationResult() {}

type TargetMutationMoveStarted struct {
	Move store.AdapterRouteMoveResult
}

func (TargetMutationMoveStarted) targetMutationResult() {}

type AdoptAdapterRequest struct {
	TargetID              string
	ArtifactID            string
	ExpectedGeneration    int64
	ExpectedDestinationID int64
	ExpectedRepositoryID  int64
	Entries               []store.AdapterConflictEntry
}

type AdoptAdapterResult struct {
	Generation int64
	JobID      string
}

type AdapterPlanResult struct {
	ArtifactID string
	Plan       adapter.Plan
}

type AdapterTeardownResult struct {
	Targets  []store.AdapterTeardownResult
	Orphaned []string
}

func (s *Adapters) providerGate(actor Actor, operation authz.Operation, projectScope domain.Scope, environmentID string) func(context.Context) error {
	return func(ctx context.Context) error {
		return tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
			caller, _, err := authorize(ctx, az, actor, operation, projectScope, store.CanonTime(s.now()))
			if err != nil {
				return err
			}
			_, err = az.Authorize(ctx, caller, authz.OpAdapterPush, domain.Scope{Org: projectScope.Org, Project: projectScope.Project, Env: domain.EnvID(environmentID)})
			return err
		})
	}
}

// gate builds a provider callback that authorizes op against scope in its own
// read transaction, minted per call. Unlike providerGate it performs no
// separate push check; it is the single-operation gate used by TestTarget and
// Plan, where the addressed scope is the only thing to authorize.
func (s *Adapters) gate(actor Actor, op authz.Operation, scope domain.Scope) func(context.Context) error {
	return func(ctx context.Context) error {
		return preflightAuthorize(ctx, s.DB, actor, op, scope, func() time.Time { return store.CanonTime(s.now()) })
	}
}

func (s *Adapters) enterProviderBudget(ctx context.Context, actor Actor, op authz.Operation, scope domain.Scope) (func(), error) {
	var principal domain.PrincipalID
	if err := tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		caller, _, err := authorize(ctx, az, actor, op, scope, store.CanonTime(s.now()))
		if err != nil {
			return err
		}
		principal = caller.Principal
		return nil
	}); err != nil {
		return nil, err
	}
	release, err := s.Budget.acquire(budgetAdapter, budgetKeys{Org: scope.Org})
	if err != nil {
		return nil, err
	}
	charged := false
	if err := s.Budget.chargeOnce(&charged, budgetAdapterRate, budgetKeys{Principal: principal}); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (s *Adapters) requireAdapterCeremony(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, projectScope domain.Scope, environmentIDs []string, operation authz.Operation, now time.Time) error {
	// Sibling targets may share an environment. One consent unit must consume
	// that environment's single-decision window only once.
	environmentIDs = adapterEnvironmentSet(environmentIDs)
	intent, err := newReauthIntentForAdapterOperation(operation, environmentIDs)
	if err != nil {
		return err
	}
	for _, environmentID := range environmentIDs {
		envScope := domain.Scope{Org: projectScope.Org, Project: projectScope.Project, Env: domain.EnvID(environmentID)}
		if _, err := az.Authorize(ctx, caller, authz.OpAdapterPush, envScope); err != nil {
			return err
		}
		if skipsCeremony(caller) {
			continue
		}
		if s.Auth == nil {
			return ErrNoCeremonySeam
		}
		consumer := s.reauthConsumer
		if consumer == nil {
			consumer = s.Auth
		}
		if err := consumer.ConsumeAdapterReauthWindow(ctx, az, caller.SessionID, environmentID, intent, now); err != nil {
			return adapterCeremonyError(environmentID, err)
		}
	}
	return nil
}

func adapterCeremonyError(environmentID string, err error) error {
	switch {
	case errors.Is(err, ErrNoReauthWindow), errors.Is(err, ErrReauthWindowExpired), errors.Is(err, ErrReauthUnitMismatch), errors.Is(err, ErrReauthWindowSpent):
		return fmt.Errorf("%w (%s)", ErrReauthRequired, environmentID)
	default:
		return err
	}
}

func adapterEnvironmentSet(environmentIDs []string, additional ...string) []string {
	return canonicalSet(slices.Concat(environmentIDs, additional))
}

func moveEnvironments(targets []store.AdapterMoveTarget) []string {
	environments := make([]string, 0, len(targets))
	for _, target := range targets {
		environments = append(environments, target.EnvironmentID)
	}
	return adapterEnvironmentSet(environments)
}

// authorizeAdapterEnvironments rechecks the live delegation authority after
// provider work. Consent was already consumed before dispatch; it is not
// consumed again when the provider response arrives.
func authorizeAdapterEnvironments(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, projectScope domain.Scope, environmentIDs []string) error {
	for _, environmentID := range adapterEnvironmentSet(environmentIDs) {
		envScope := domain.Scope{Org: projectScope.Org, Project: projectScope.Project, Env: domain.EnvID(environmentID)}
		if _, err := az.Authorize(ctx, caller, authz.OpAdapterPush, envScope); err != nil {
			return err
		}
	}
	return nil
}

// consumeAdapterCeremony authorizes the operation, consumes the ceremony and
// takes the project's sealer. A project whose key cannot be used refuses here,
// before a provider is contacted, and the rollback returns the ceremony. The
// sealer is used after this transaction, so the write fences its version.
func (s *Adapters) consumeAdapterCeremony(ctx context.Context, actor Actor, scope domain.Scope, environmentIDs []string, operation authz.Operation) (*crypto.ProjectSealer, error) {
	var sealer *crypto.ProjectSealer
	err := sealedWrite(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
		now := store.CanonTime(s.now())
		caller, proof, err := authorize(ctx, az, actor, operation, scope, now)
		if err != nil {
			return err
		}
		if err := s.requireAdapterCeremony(ctx, az, caller, scope, adapterEnvironmentSet(environmentIDs), operation, now); err != nil {
			return err
		}
		sealer, err = projectSealer(proof)
		return err
	})
	return sealer, err
}

func (s *Adapters) Create(ctx context.Context, actor Actor, scope domain.Scope, request CreateAdapterRequest) (AdapterView, error) {
	request.Provider = cmp.Or(request.Provider, string(adapter.ForgejoProvider))
	provider, err := adapter.ParseProvider(request.Provider)
	if err != nil {
		return AdapterView{}, err
	}
	request.Provider = string(provider) // store the v1 wire id even when the input used the current name
	if scope.Project == "" || scope.Env != "" || request.Origin == "" || len(request.Credential) == 0 || request.Target.EnvironmentID == "" {
		return AdapterView{}, fmt.Errorf("%w: adapter create requires project scope, credential, and first target", domain.ErrInvalid)
	}
	request.Origin, err = adapter.CanonicalOrigin(provider, request.Origin)
	if err != nil {
		return AdapterView{}, fmt.Errorf("%w: %v", domain.ErrInvalid, err)
	}
	if provider != adapter.GitLabProvider && request.config().HasProviderOptions() {
		return AdapterView{}, fmt.Errorf("%w: spki_pin, ca_bundle, and allow_personal_token apply only to GitLab adapters", domain.ErrInvalid)
	}
	if err := normalizeTargetInput(request.Provider, &request.Target); err != nil {
		return AdapterView{}, err
	}
	release, err := s.enterProviderBudget(ctx, actor, authz.OpAdapterConfigure, scope)
	if err != nil {
		return AdapterView{}, err
	}
	defer release()
	if err := s.resolveTargetKeys(ctx, actor, scope, &request.Target); err != nil {
		return AdapterView{}, err
	}
	if len(request.Target.KeyIDs) == 0 {
		return AdapterView{}, fmt.Errorf("%w: adapter create requires project scope, credential, and first target", domain.ErrInvalid)
	}
	sealer, err := s.consumeAdapterCeremony(ctx, actor, scope, []string{request.Target.EnvironmentID}, authz.OpAdapterConfigure)
	if err != nil {
		return AdapterView{}, err
	}
	adapterID, err := newID("adp")
	if err != nil {
		return AdapterView{}, err
	}
	targetID, err := newID("tgt")
	if err != nil {
		return AdapterView{}, err
	}
	plain := slices.Clone(request.Credential)
	defer crypto.Zero(plain)
	sealed, err := sealer.SealField(adapter.CredentialAAD(string(scope.Org), string(scope.Project), adapterID), plain)
	if err != nil {
		return AdapterView{}, err
	}
	lease, err := s.buildModule(provider, request.config(), string(plain))
	if err != nil {
		return AdapterView{}, err
	}
	defer lease.ReleaseContext(ctx)
	if err := lease.Module.ValidateConfig(request.config()); err != nil {
		return AdapterView{}, err
	}
	configureEventID, err := audit.NewEventID()
	if err != nil {
		return AdapterView{}, err
	}
	beforeCreate, afterCreate := s.environmentCreateAudit(actor, scope, targetID, request.Target, configureEventID)
	destination := adapterDestination(request.Target)
	connection, err := testConnection(ctx, provider, lease.Module, adapter.ConnectionRequest{Config: request.config(), Destination: destination, Access: adapter.Access{Credential: string(plain)}, Gate: s.providerGate(actor, authz.OpAdapterConfigure, scope, request.Target.EnvironmentID), AllowEnvironmentCreate: request.Target.AllowEnvironmentCreate, BeforeEnvironmentCreate: beforeCreate, AfterEnvironmentCreate: afterCreate})
	if err != nil {
		return AdapterView{}, invalidInput(err)
	}
	var out AdapterView
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := store.CanonTime(s.now())
		caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
		if err != nil {
			return err
		}
		if err := authorizeAdapterEnvironments(ctx, az, caller, scope, []string{request.Target.EnvironmentID}); err != nil {
			return err
		}
		// Writer fence (invariant 7): refuse if a rotate-dek retired the DEK
		// version the credential was sealed under.
		if err := fenceProject(ctx, r, proof, sealer, scope); err != nil {
			return err
		}
		mutation := store.AdapterCreate{ID: adapterID, Provider: request.Provider, Origin: request.Origin, CredentialCiphertext: sealed, CredentialExpiresAt: connection.CredentialExpiresAt, AuthorityPrincipalID: string(caller.Principal), At: now, Target: targetMutation(targetID, adapterID, request.Target, connection), SPKIPin: request.SPKIPin, CABundlePEM: request.CABundlePEM, AllowPersonalToken: request.AllowPersonalToken}
		record, target, err := r.Adapters().Create(ctx, proof, mutation)
		if err != nil {
			return err
		}
		out = AdapterView{Adapter: record, Targets: []store.AdapterTarget{target}}
		if err := attachTargetKeys(ctx, r.Adapters(), proof, out.Targets); err != nil {
			return err
		}
		payload := audit.Payload{"mutation": "adapter-create", "authority": string(caller.Principal)}
		if request.SPKIPin != "" {
			payload["spki_pin"] = request.SPKIPin
		}
		if request.AllowPersonalToken {
			payload["personal_credential_accepted"] = true
		}
		ev, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal, audit.Object{Type: "adapter", ID: adapterID}, payload)
		if err != nil {
			return err
		}
		ev.ID = configureEventID
		return r.Audit().InsertTenant(ctx, proof, ev)
	})
	return out, err
}

func (s *Adapters) Get(ctx context.Context, actor Actor, scope domain.Scope, adapterID string) (AdapterView, error) {
	if err := requireProjectScope(scope, "adapter show requires project scope and adapter id", adapterID); err != nil {
		return AdapterView{}, err
	}
	var out AdapterView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpAdapterInspect, scope, s.now())
		if err != nil {
			return err
		}
		record, err := r.Adapters().Get(ctx, p, adapterID)
		if err != nil {
			return err
		}
		views, err := adapterViews(ctx, r.Adapters(), p, []store.AdapterRecord{record})
		if err != nil {
			return err
		}
		out = views[0]
		return insertInspected(ctx, r, p, caller.Principal, audit.EventAdapterInspect, audit.Object{Type: "adapter", ID: adapterID}, 1)
	})
	return out, err
}

// adapterViews reads the targets of every given adapter with their keys and
// open conflicts, in a number of statements that does not depend on how many
// adapters or targets there are.
func adapterViews(ctx context.Context, adapters store.AdapterReader, p authz.Proof, records []store.AdapterRecord) ([]AdapterView, error) {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.ID)
	}
	targets, err := adapters.ListTargets(ctx, p, ids)
	if err != nil {
		return nil, err
	}
	if err := attachTargetKeys(ctx, adapters, p, targets); err != nil {
		return nil, err
	}
	conflicts, err := adapters.Conflicts(ctx, p, adapterTargetIDs(targets))
	if err != nil {
		return nil, err
	}
	byAdapter := make(map[string][]store.AdapterTarget, len(records))
	for _, target := range targets {
		byAdapter[target.AdapterID] = append(byAdapter[target.AdapterID], target)
	}
	var out []AdapterView
	for _, record := range records {
		view := AdapterView{Adapter: record, Targets: byAdapter[record.ID], TargetConflicts: map[string][]store.AdapterConflictArtifact{}}
		for _, target := range view.Targets {
			view.TargetConflicts[target.ID] = conflicts[target.ID]
		}
		out = append(out, view)
	}
	return out, nil
}

func (s *Adapters) List(ctx context.Context, actor Actor, scope domain.Scope) ([]AdapterView, error) {
	if err := requireProjectScope(scope, "adapter list requires project scope"); err != nil {
		return nil, err
	}
	var out []AdapterView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpAdapterInspect, scope, s.now())
		if err != nil {
			return err
		}
		records, err := r.Adapters().List(ctx, p)
		if err != nil {
			return err
		}
		out, err = adapterViews(ctx, r.Adapters(), p, records)
		if err != nil {
			return err
		}
		return insertInspected(ctx, r, p, caller.Principal, audit.EventAdapterInspect, audit.Object{Type: "adapter-list", ID: string(scope.Project)}, int64(len(out)))
	})
	return out, err
}

func (s *Adapters) AddTarget(ctx context.Context, actor Actor, scope domain.Scope, adapterID string, input AdapterTargetInput) (store.AdapterTarget, error) {
	if err := requireProjectScope(scope, "target add requires adapter, environment, destination, and keys", adapterID, input.EnvironmentID); err != nil {
		return store.AdapterTarget{}, err
	}
	release, err := s.enterProviderBudget(ctx, actor, authz.OpAdapterConfigure, scope)
	if err != nil {
		return store.AdapterTarget{}, err
	}
	defer release()
	if err := s.resolveTargetKeys(ctx, actor, scope, &input); err != nil {
		return store.AdapterTarget{}, err
	}
	if len(input.KeyIDs) == 0 {
		return store.AdapterTarget{}, fmt.Errorf("%w: target add requires adapter, environment, destination, and keys", domain.ErrInvalid)
	}
	var record store.AdapterRecord
	var ciphertext []byte
	var authorizedEnvironments []string
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := store.CanonTime(s.now())
		caller, p, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
		if err != nil {
			return err
		}
		authorizedEnvironments, err = r.Adapters().Environments(ctx, p, adapterID)
		if err != nil {
			return err
		}
		authorizedEnvironments = adapterEnvironmentSet(authorizedEnvironments, input.EnvironmentID)
		return s.requireAdapterCeremony(ctx, az, caller, scope, authorizedEnvironments, authz.OpAdapterConfigure, now)
	})
	if err != nil {
		return store.AdapterTarget{}, err
	}
	var sealer *crypto.ProjectSealer
	err = sealedRead(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
		_, p, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, s.now())
		if err != nil {
			return err
		}
		if sealer, err = projectSealer(p); err != nil {
			return err
		}
		record, ciphertext, err = r.Adapters().Configuration(ctx, p, adapterID)
		return err
	})
	if err != nil {
		return store.AdapterTarget{}, err
	}
	provider, err := adapter.ParseProvider(record.Provider)
	if err != nil {
		return store.AdapterTarget{}, err
	}
	if len(ciphertext) == 0 {
		return store.AdapterTarget{}, adapter.ConnectionRefusal(provider, adapter.ErrNoStoredCredential)
	}
	plain, err := sealer.OpenField(adapter.CredentialAAD(string(scope.Org), string(scope.Project), adapterID), ciphertext)
	if err != nil {
		return store.AdapterTarget{}, err
	}
	defer crypto.Zero(plain)
	if err := normalizeTargetInput(record.Provider, &input); err != nil {
		return store.AdapterTarget{}, err
	}
	lease, err := s.buildStoredModule(provider, record.Transport().Config(record.Origin), string(plain))
	if err != nil {
		return store.AdapterTarget{}, err
	}
	defer lease.ReleaseContext(ctx)
	targetID, err := newID("tgt")
	if err != nil {
		return store.AdapterTarget{}, err
	}
	configureEventID, err := audit.NewEventID()
	if err != nil {
		return store.AdapterTarget{}, err
	}
	beforeCreate, afterCreate := s.environmentCreateAudit(actor, scope, targetID, input, configureEventID)
	destination := adapterDestination(input)
	connection, err := testConnection(ctx, provider, lease.Module, adapter.ConnectionRequest{Config: record.Transport().Config(record.Origin), Destination: destination, Access: adapter.Access{Credential: string(plain)}, Gate: s.providerGate(actor, authz.OpAdapterConfigure, scope, input.EnvironmentID), AllowEnvironmentCreate: input.AllowEnvironmentCreate, BeforeEnvironmentCreate: beforeCreate, AfterEnvironmentCreate: afterCreate})
	if err != nil {
		return store.AdapterTarget{}, invalidInput(err)
	}
	var out store.AdapterTarget
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := store.CanonTime(s.now())
		_, p, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
		if err != nil {
			return err
		}
		current, currentCiphertext, err := r.Adapters().ConfigurationForUpdate(ctx, p, adapterID)
		if err != nil {
			return err
		}
		// Parent-lock acquisition can wait without changing the configuration
		// or causing a serialization retry. Recheck live authority after that
		// wait, without consuming the already staged consent again.
		now = store.CanonTime(s.now())
		caller, p, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
		if err != nil {
			return err
		}
		if current.Provider != record.Provider || current.Origin != record.Origin || current.Transport() != record.Transport() || current.CredentialSetAt != record.CredentialSetAt || current.CredentialPresent != record.CredentialPresent || !slices.Equal(currentCiphertext, ciphertext) {
			return fmt.Errorf("%w: adapter configuration changed during provider verification", domain.ErrConflict)
		}
		environmentIDs, err := r.Adapters().Environments(ctx, p, adapterID)
		if err != nil {
			return err
		}
		if currentSet := adapterEnvironmentSet(environmentIDs, input.EnvironmentID); !slices.Equal(currentSet, authorizedEnvironments) {
			return ErrReauthUnitMismatch
		}
		if err := authorizeAdapterEnvironments(ctx, az, caller, scope, authorizedEnvironments); err != nil {
			return err
		}
		added, err := r.Adapters().AddTarget(ctx, p, store.AdapterTargetUpdate{CredentialExpiresAt: connection.CredentialExpiresAt, AuthorityPrincipalID: string(caller.Principal), At: now, Target: targetMutation(targetID, adapterID, input, connection)})
		if err != nil {
			return err
		}
		out = added.Target
		if out.Keys, err = targetKeys(ctx, r.Adapters(), p, out.ID); err != nil {
			return err
		}
		ev, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal, audit.Object{Type: "adapter-target", ID: targetID}, audit.Payload{
			"mutation": "target-add", "previous_authority": added.PreviousAuthorityPrincipalID, "authority": added.AuthorityPrincipalID,
		})
		if err != nil {
			return err
		}
		ev.ID = configureEventID
		return r.Audit().InsertTenant(ctx, p, ev)
	})
	return out, err
}

func targetDestinationChanged(current store.AdapterTarget, requested AdapterTargetInput) bool {
	return requested.DestinationKind != current.DestinationKind ||
		requested.DestinationOwner != current.DestinationOwner ||
		requested.DestinationName != current.DestinationName ||
		requested.DestinationEnvironment != current.DestinationEnvironment
}

// prepareTargetMutation performs only the provider-preflight classification.
// ApplyTargetMutation repeats the authoritative decision in its write
// transaction before selecting either result branch.
func (s *Adapters) prepareTargetMutation(ctx context.Context, actor Actor, scope domain.Scope, request *UpdateAdapterTargetRequest) (bool, error) {
	if scope.Project == "" || scope.Env != "" || request.TargetID == "" || request.ExpectedGeneration <= 0 || len(request.Target.KeyIDs) == 0 {
		return false, fmt.Errorf("%w: target mutation requires target, generation, and full keys replacement", domain.ErrInvalid)
	}
	var move bool
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		_, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, s.now())
		if err != nil {
			return err
		}
		current, err := r.Adapters().Target(ctx, proof, request.TargetID)
		if err != nil {
			return err
		}
		if current.Generation != request.ExpectedGeneration {
			return adapter.ErrSuperseded
		}
		if request.Target.EnvironmentID != current.EnvironmentID {
			return fmt.Errorf("%w: target environment is immutable; remove and add the target", domain.ErrConflict)
		}
		resolveTargetFlags(current, request)
		if current.Provider == string(adapter.GitLabProvider) && request.Target.DestinationScope == "" {
			request.Target.DestinationScope = current.DestinationScope
		}
		move = targetDestinationChanged(current, request.Target)
		if move {
			return rejectMoveFlagChanges(current, request.Target)
		}
		return nil
	})
	return move, err
}

func resolveTargetFlags(current store.AdapterTarget, request *UpdateAdapterTargetRequest) {
	if request.Flags != nil {
		request.Target.VariableProtected = current.VariableProtected
		request.Target.VariableHidden = current.VariableHidden
		request.Target.VariableExpand = current.VariableExpand
		if request.Flags.VariableProtected != nil {
			request.Target.VariableProtected = *request.Flags.VariableProtected
		}
		if request.Flags.VariableHidden != nil {
			request.Target.VariableHidden = *request.Flags.VariableHidden
		}
		if request.Flags.VariableExpand != nil {
			request.Target.VariableExpand = *request.Flags.VariableExpand
		}
	}
}

// Destination moves retain variable flags through activation. Reject changed
// flags before starting the move instead of silently discarding requested state.
func rejectMoveFlagChanges(current store.AdapterTarget, target AdapterTargetInput) error {
	if current.Provider != string(adapter.GitLabProvider) {
		return nil
	}
	if current.VariableProtected != target.VariableProtected || current.VariableHidden != target.VariableHidden || current.VariableExpand != target.VariableExpand {
		return fmt.Errorf("%w: update variable flags separately before or after moving the destination", domain.ErrInvalid)
	}
	return nil
}

// ApplyTargetMutation accepts requested target state and owns the update-versus-
// move decision. The decision and selected mutation share one write transaction,
// so a concurrent target mutation cannot bypass scrub-before-switch.
func (s *Adapters) ApplyTargetMutation(ctx context.Context, actor Actor, scope domain.Scope, request UpdateAdapterTargetRequest, keepRemote bool) (TargetMutationResult, error) {
	if err := requireProjectScope(scope, "target mutation requires project scope"); err != nil {
		return nil, err
	}
	if err := s.resolveTargetKeys(ctx, actor, scope, &request.Target); err != nil {
		return nil, err
	}
	preparedMove, err := s.prepareTargetMutation(ctx, actor, scope, &request)
	if err != nil {
		return nil, err
	}
	var rateCharged bool
	if preparedMove {
		// Before the move scrubs the old route.
		if err := s.preflightTargetRouting(ctx, actor, scope, request, nil); err != nil {
			return nil, err
		}
	} else {
		if keepRemote {
			return nil, fmt.Errorf("%w: keep_remote applies only to a destination move", domain.ErrInvalid)
		}
		release, err := s.Budget.acquire(budgetAdapter, budgetKeys{Org: scope.Org})
		if err != nil {
			return nil, err
		}
		defer release()
		if err := s.preflightTargetRouting(ctx, actor, scope, request, &rateCharged); err != nil {
			return nil, err
		}
	}
	// § 179 adapter sync/trigger concurrency: 4 per org, held for the reconfigure
	// exactly as SyncTarget holds it. Preparation acquires it only for an update;
	// generation fencing refuses any classification drift before mutation.
	var result TargetMutationResult
	err = retryAdapterProviderFence(ctx, func() error {
		return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			now := store.CanonTime(s.now())
			caller, p, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
			if err != nil {
				return err
			}
			current, err := r.Adapters().Target(ctx, p, request.TargetID)
			if err != nil {
				return err
			}
			if current.Generation != request.ExpectedGeneration {
				return adapter.ErrSuperseded
			}
			if request.Target.EnvironmentID != current.EnvironmentID {
				return fmt.Errorf("%w: target environment is immutable; remove and add the target", domain.ErrConflict)
			}
			move := targetDestinationChanged(current, request.Target)
			if move != preparedMove {
				return adapter.ErrSuperseded
			}
			if !move && keepRemote {
				return fmt.Errorf("%w: keep_remote applies only to a destination move", domain.ErrInvalid)
			}
			if move {
				started, err := s.applyTargetMove(ctx, r, az, caller, p, scope, request, current, keepRemote, now)
				if err == nil {
					result = TargetMutationMoveStarted{Move: started}
				}
				return err
			}
			updated, err := s.applyTargetUpdate(ctx, r, az, caller, p, scope, request, current, now, &rateCharged)
			if err == nil {
				result = TargetMutationUpdated{Target: updated}
			}
			return err
		})
	})
	return result, err
}

func (s *Adapters) applyTargetUpdate(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, proof authz.Proof, scope domain.Scope, request UpdateAdapterTargetRequest, current store.AdapterTarget, now time.Time, rateCharged *bool) (store.AdapterTarget, error) {
	if current.Provider == "github-actions" && request.Target.DestinationKind == string(adapter.Organization) && request.Target.Visibility == "" {
		return store.AdapterTarget{}, fmt.Errorf("%w: GitHub organization target requires all, private, or selected visibility", domain.ErrInvalid)
	}
	if current.Provider == string(adapter.GitLabProvider) && request.Target.DestinationScope == "" {
		request.Target.DestinationScope = current.DestinationScope
	}
	if err := normalizeTargetInput(current.Provider, &request.Target); err != nil {
		return store.AdapterTarget{}, err
	}
	oldIDs, err := r.Adapters().TargetKeyIDs(ctx, proof, request.TargetID)
	if err != nil {
		return store.AdapterTarget{}, err
	}
	slices.Sort(oldIDs)
	newIDs := slices.Sorted(slices.Values(request.Target.KeyIDs))
	widened := false
	for _, id := range newIDs {
		if !slices.Contains(oldIDs, id) {
			widened = true
			break
		}
	}
	// Dropping GitLab protection widens who can read delivered values to
	// unprotected branches, so it takes the full ceremony like a key widening.
	unprotected := current.VariableProtected && !request.Target.VariableProtected
	unhidden := current.VariableHidden && !request.Target.VariableHidden
	full := widened || unprotected || unhidden || request.Target.NamePrefix != current.NamePrefix ||
		adapter.RecipientSetNeedsCeremony(current.Visibility, current.SelectedRepositoryIDs, request.Target.Visibility, request.Target.SelectedRepositoryIDs)
	authority := current.AuthorityPrincipalID
	if full {
		environmentIDs, err := r.Adapters().Environments(ctx, proof, current.AdapterID)
		if err != nil {
			return store.AdapterTarget{}, err
		}
		if err := s.requireAdapterCeremony(ctx, az, caller, scope, adapterEnvironmentSet(environmentIDs), authz.OpAdapterConfigure, now); err != nil {
			return store.AdapterTarget{}, err
		}
		authority = string(caller.Principal)
	}
	updated, err := r.Adapters().UpdateTarget(ctx, proof, store.AdapterTargetUpdate{ExpectedGeneration: request.ExpectedGeneration, AuthorityPrincipalID: authority, At: now, Target: store.AdapterTargetMutation{ID: request.TargetID, AdapterID: current.AdapterID, EnvironmentID: request.Target.EnvironmentID, DestinationKind: request.Target.DestinationKind, DestinationOwner: request.Target.DestinationOwner, DestinationName: request.Target.DestinationName, DestinationEnvironment: request.Target.DestinationEnvironment, DestinationID: current.DestinationID, RepositoryID: current.RepositoryID, Visibility: request.Target.Visibility, SelectedRepositoryIDs: append([]int64(nil), request.Target.SelectedRepositoryIDs...), NamePrefix: request.Target.NamePrefix, KeyIDs: newIDs, DestinationScope: request.Target.DestinationScope, VariableProtected: request.Target.VariableProtected, VariableHidden: request.Target.VariableHidden, VariableExpand: request.Target.VariableExpand}})
	if err != nil {
		return store.AdapterTarget{}, err
	}
	if updated.Enqueue.JobID != "" {
		if err := s.Budget.chargeOnce(rateCharged, budgetAdapterRate, budgetKeys{Principal: caller.Principal}); err != nil {
			return store.AdapterTarget{}, err
		}
	}
	payload := audit.Payload{"mutation": "target-update", "authority": updated.AuthorityPrincipalID}
	if full {
		payload["previous_authority"] = updated.PreviousAuthorityPrincipalID
	}
	ev, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal, audit.Object{Type: "adapter-target", ID: request.TargetID}, payload)
	if err != nil {
		return store.AdapterTarget{}, err
	}
	if err := r.Audit().InsertTenant(ctx, proof, ev); err != nil {
		return store.AdapterTarget{}, err
	}
	requested, err := newAuditEvent(ctx, audit.EventAdapterSyncRequested, caller.Principal,
		audit.Object{Type: "adapter-target", ID: request.TargetID}, audit.OutcomeSuccess,
		updated.Enqueue.JobID, audit.Payload{"trigger": "manual"})
	if err != nil {
		return store.AdapterTarget{}, err
	}
	requested.AuthorityID = updated.Enqueue.AuthorityPrincipalID
	if err := r.Audit().InsertTenant(ctx, proof, requested); err != nil {
		return store.AdapterTarget{}, err
	}
	if err := auditSuperseded(ctx, r, proof, caller.Principal, request.TargetID, updated.Enqueue.SupersededJobID, updated.Enqueue.JobID); err != nil {
		return store.AdapterTarget{}, err
	}
	if updated.Target.Keys, err = targetKeys(ctx, r.Adapters(), proof, request.TargetID); err != nil {
		return store.AdapterTarget{}, err
	}
	return updated.Target, nil
}

// errDestinationShapeAccepted stops a connection test at its first gate.
var errDestinationShapeAccepted = errors.New("service: adapter destination shape accepted")

// preflightTargetRouting asks the provider module about a changed destination
// before the mutation commits. A GitHub organization recipient change is
// verified at the provider. A destination move (nil rateCharged) and every
// other recipient change are only checked for shape: every module does that
// before its first gate, so no request is made.
func (s *Adapters) preflightTargetRouting(ctx context.Context, actor Actor, scope domain.Scope, request UpdateAdapterTargetRequest, rateCharged *bool) error {
	var current store.AdapterTarget
	var record store.AdapterRecord
	var ciphertext []byte
	var sealer *crypto.ProjectSealer
	move := rateCharged == nil
	shapeOnly := move
	err := sealedRead(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
		// A record left by a discarded attempt would ask for provider work.
		current, record, ciphertext, sealer = store.AdapterTarget{}, store.AdapterRecord{}, nil, nil
		caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, s.now())
		if err != nil {
			return err
		}
		current, err = r.Adapters().Target(ctx, proof, request.TargetID)
		if err != nil {
			return err
		}
		// A replaced pending move carries no generation; its transaction fences it.
		if !move && current.Generation != request.ExpectedGeneration {
			return adapter.ErrSuperseded
		}
		if !move {
			if current.Visibility == request.Target.Visibility && slices.Equal(current.SelectedRepositoryIDs, request.Target.SelectedRepositoryIDs) {
				return nil
			}
			shapeOnly = current.Provider != "github-actions" || current.DestinationKind != string(adapter.Organization)
		}
		record, ciphertext, err = r.Adapters().Configuration(ctx, proof, current.AdapterID)
		if err != nil {
			return err
		}
		// Recipient verification is provider work even when the later ceremony
		// refuses the mutation. Charge before any provider request, once across
		// preflight and the transaction/provider-fence retry loops.
		if !shapeOnly {
			if err := s.Budget.chargeOnce(rateCharged, budgetAdapterRate, budgetKeys{Principal: caller.Principal}); err != nil {
				return err
			}
		}
		sealer, err = projectSealer(proof)
		return err
	})
	if err != nil || record.ID == "" {
		return err
	}
	provider, err := adapter.ParseProvider(record.Provider)
	if err != nil {
		return err
	}
	if len(ciphertext) == 0 {
		return adapter.ConnectionRefusal(provider, adapter.ErrNoStoredCredential)
	}
	plain, err := sealer.OpenField(adapter.CredentialAAD(string(scope.Org), string(scope.Project), current.AdapterID), ciphertext)
	if err != nil {
		return err
	}
	defer crypto.Zero(plain)
	lease, err := s.buildStoredModule(provider, record.Transport().Config(record.Origin), string(plain))
	if err != nil {
		return err
	}
	defer lease.ReleaseContext(ctx)
	destination := adapterDestination(request.Target)
	if shapeOnly {
		if destination.Scope == "" {
			destination.Scope = current.DestinationScope
		}
		_, err = lease.Module.TestConnection(ctx, adapter.ConnectionRequest{
			Config: record.Transport().Config(record.Origin), Destination: destination, Access: adapter.Access{Credential: string(plain)},
			Gate: func(context.Context) error { return errDestinationShapeAccepted },
		})
		if errors.Is(err, errDestinationShapeAccepted) {
			return nil
		}
		// Before the gate only the shape can be refused.
		return invalidInput(err)
	}
	destination.NumericID = current.DestinationID
	destination.RepositoryID = current.RepositoryID
	_, err = testConnection(ctx, provider, lease.Module, adapter.ConnectionRequest{
		Config: record.Transport().Config(record.Origin), Destination: destination, Access: adapter.Access{Credential: string(plain)},
		Gate: s.providerGate(actor, authz.OpAdapterConfigure, scope, current.EnvironmentID),
	})
	return invalidInput(err)
}

// applyTargetMove begins the scrub-before-switch transition for a destination or
// environment move. The current route stays stored for the scrub job; the new
// route is pending and cannot receive a push until activation tests it.
func (s *Adapters) applyTargetMove(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, proof authz.Proof, scope domain.Scope, request UpdateAdapterTargetRequest, current store.AdapterTarget, keepRemote bool, now time.Time) (store.AdapterRouteMoveResult, error) {
	if err := rejectMoveFlagChanges(current, request.Target); err != nil {
		return store.AdapterRouteMoveResult{}, err
	}
	environments, err := r.Adapters().Environments(ctx, proof, current.AdapterID)
	if err != nil {
		return store.AdapterRouteMoveResult{}, err
	}
	environments = adapterEnvironmentSet(environments, request.Target.EnvironmentID)
	if err := s.requireAdapterCeremony(ctx, az, caller, scope, environments, authz.OpAdapterConfigure, now); err != nil {
		return store.AdapterRouteMoveResult{}, err
	}
	out, err := r.Adapters().MoveTarget(ctx, proof, store.AdapterRouteMoveMutation{
		Target: store.AdapterTargetMutation{
			ID: request.TargetID, AdapterID: current.AdapterID, EnvironmentID: request.Target.EnvironmentID,
			DestinationKind: request.Target.DestinationKind, DestinationOwner: request.Target.DestinationOwner,
			DestinationName: request.Target.DestinationName, DestinationEnvironment: request.Target.DestinationEnvironment, DestinationScope: request.Target.DestinationScope,
			Visibility: request.Target.Visibility, SelectedRepositoryIDs: append([]int64(nil), request.Target.SelectedRepositoryIDs...), NamePrefix: request.Target.NamePrefix,
			KeyIDs:            append([]string(nil), request.Target.KeyIDs...),
			VariableProtected: request.Target.VariableProtected, VariableHidden: request.Target.VariableHidden, VariableExpand: request.Target.VariableExpand,
		},
		ExpectedGeneration: request.ExpectedGeneration, AuthorityPrincipalID: string(caller.Principal),
		KeepRemote: keepRemote, At: now,
	})
	if err != nil {
		return store.AdapterRouteMoveResult{}, err
	}
	configured, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal,
		audit.Object{Type: "adapter-target", ID: request.TargetID}, audit.Payload{
			"mutation": "target-move", "previous_authority": current.AuthorityPrincipalID,
			"authority": string(caller.Principal),
		})
	if err != nil {
		return store.AdapterRouteMoveResult{}, err
	}
	if err := r.Audit().InsertTenant(ctx, proof, configured); err != nil {
		return store.AdapterRouteMoveResult{}, err
	}
	if err := auditSuperseded(ctx, r, proof, caller.Principal, request.TargetID, out.SupersededJobID, out.JobID); err != nil {
		return store.AdapterRouteMoveResult{}, err
	}
	if keepRemote {
		scrubbed, err := domainEvent(ctx, audit.EventAdapterScrub, caller.Principal,
			audit.Object{Type: "adapter-target", ID: request.TargetID}, audit.Payload{"orphaned": append([]string(nil), out.Orphaned...)})
		if err != nil {
			return store.AdapterRouteMoveResult{}, err
		}
		if err := r.Audit().InsertTenant(ctx, proof, scrubbed); err != nil {
			return store.AdapterRouteMoveResult{}, err
		}
	}
	return out, nil
}

// MoveOrigin keeps the old credential and origin authoritative through every
// target scrub. New credential remains sealed in the pending move and is used
// only by activation probes after old-route cleanup reaches terminal state.
func (s *Adapters) MoveOrigin(ctx context.Context, actor Actor, scope domain.Scope, adapterID, origin string, credential []byte, keepRemote bool) (store.AdapterRouteMoveBatch, error) {
	if scope.Project == "" || scope.Env != "" || adapterID == "" || origin == "" || len(credential) == 0 {
		return store.AdapterRouteMoveBatch{}, fmt.Errorf("%w: origin move requires adapter, new origin, and new credential", domain.ErrInvalid)
	}
	record, err := s.providerForAdapter(ctx, actor, scope, adapterID)
	if err != nil {
		return store.AdapterRouteMoveBatch{}, err
	}
	provider, err := adapter.ParseProvider(record.Provider)
	if err != nil {
		return store.AdapterRouteMoveBatch{}, err
	}
	origin, err = adapter.CanonicalOrigin(provider, origin)
	if err != nil {
		return store.AdapterRouteMoveBatch{}, fmt.Errorf("%w: %v", domain.ErrInvalid, err)
	}
	plain := slices.Clone(credential)
	defer crypto.Zero(plain)
	// The stored transport policy (GitLab pin and trust bundle) moves with the
	// adapter; the new origin must present the pinned key.
	config := record.Transport().Config(origin)
	lease, err := s.buildModule(provider, config, string(plain))
	if err != nil {
		return store.AdapterRouteMoveBatch{}, err
	}
	defer lease.ReleaseContext(ctx)
	if err := lease.Module.ValidateConfig(config); err != nil {
		return store.AdapterRouteMoveBatch{}, err
	}
	var out store.AdapterRouteMoveBatch
	err = retryAdapterProviderFence(ctx, func() error {
		return sealedWrite(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
			now := store.CanonTime(s.now())
			caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
			if err != nil {
				return err
			}
			sealer, err := projectSealer(proof)
			if err != nil {
				return err
			}
			sealed, err := sealer.SealField(adapter.CredentialAAD(string(scope.Org), string(scope.Project), adapterID), plain)
			if err != nil {
				return err
			}
			current, _, err := r.Adapters().Configuration(ctx, proof, adapterID)
			if err != nil {
				return err
			}
			environments, err := r.Adapters().Environments(ctx, proof, adapterID)
			if err != nil {
				return err
			}
			if err := s.requireAdapterCeremony(ctx, az, caller, scope, adapterEnvironmentSet(environments), authz.OpAdapterConfigure, now); err != nil {
				return err
			}
			// Writer fence (invariant 7): refuse if a rotate-dek retired the DEK
			// version the pending credential was sealed under.
			if err := fenceProject(ctx, r, proof, sealer, scope); err != nil {
				return err
			}
			out, err = r.Adapters().MoveOrigin(ctx, proof, store.AdapterOriginMoveMutation{
				AdapterID: adapterID, Origin: origin, PendingCredentialCiphertext: sealed,
				AuthorityPrincipalID: string(caller.Principal), KeepRemote: keepRemote, At: now,
			})
			if err != nil {
				return err
			}
			configured, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal,
				audit.Object{Type: "adapter", ID: adapterID}, audit.Payload{
					"mutation": "origin-move", "previous_authority": current.AuthorityPrincipalID,
					"authority": string(caller.Principal),
				})
			if err != nil {
				return err
			}
			if err := r.Audit().InsertTenant(ctx, proof, configured); err != nil {
				return err
			}
			for _, target := range out.Targets {
				if err := auditSuperseded(ctx, r, proof, caller.Principal, target.TargetID, target.SupersededJobID, target.JobID); err != nil {
					return err
				}
				if keepRemote {
					scrubbed, err := domainEvent(ctx, audit.EventAdapterScrub, caller.Principal,
						audit.Object{Type: "adapter-target", ID: target.TargetID}, audit.Payload{"orphaned": append([]string(nil), target.Orphaned...)})
					if err != nil {
						return err
					}
					if err := r.Audit().InsertTenant(ctx, proof, scrubbed); err != nil {
						return err
					}
				}
			}
			return nil
		})
	})
	return out, err
}

func (s *Adapters) Move(ctx context.Context, actor Actor, scope domain.Scope, moveID string) (store.AdapterMove, error) {
	if err := requireProjectScope(scope, "adapter move show requires project scope and move id", moveID); err != nil {
		return store.AdapterMove{}, err
	}
	var out store.AdapterMove
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterInspect, scope, s.now())
		if err != nil {
			return err
		}
		out, err = r.Adapters().Move(ctx, proof, moveID)
		if err != nil {
			return err
		}
		return insertInspected(ctx, r, proof, caller.Principal, audit.EventAdapterInspect, audit.Object{Type: "adapter-move", ID: moveID}, 1)
	})
	return out, err
}

func (s *Adapters) CancelMove(ctx context.Context, actor Actor, scope domain.Scope, moveID string) (store.AdapterMove, error) {
	if err := requireProjectScope(scope, "adapter move cancellation requires project scope and move id", moveID); err != nil {
		return store.AdapterMove{}, err
	}
	var out store.AdapterMove
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := store.CanonTime(s.now())
		caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
		if err != nil {
			return err
		}
		current, err := r.Adapters().Move(ctx, proof, moveID)
		if err != nil {
			return err
		}
		environments := moveEnvironments(current.Targets)
		if err := s.requireAdapterCeremony(ctx, az, caller, scope, environments, authz.OpAdapterConfigure, now); err != nil {
			return err
		}
		out, err = r.Adapters().CancelMove(ctx, proof, moveID, string(caller.Principal), now)
		if err != nil {
			return err
		}
		event, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal, audit.Object{Type: "adapter-move", ID: moveID}, audit.Payload{
			"mutation": "move-cancel", "previous_authority": out.PreviousAuthorityPrincipalID, "authority": out.AuthorityPrincipalID,
		})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, proof, event)
	})
	return out, err
}

func (s *Adapters) ResumeTargetMove(ctx context.Context, actor Actor, scope domain.Scope, moveID string, request UpdateAdapterTargetRequest) (store.AdapterMove, error) {
	if scope.Project == "" || scope.Env != "" || moveID == "" || request.TargetID == "" || len(request.Target.KeyIDs) == 0 {
		return store.AdapterMove{}, fmt.Errorf("%w: pending target replacement requires project, move, target, and full keys", domain.ErrInvalid)
	}
	if err := s.preflightTargetRouting(ctx, actor, scope, request, nil); err != nil {
		return store.AdapterMove{}, err
	}
	var out store.AdapterMove
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := store.CanonTime(s.now())
		caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
		if err != nil {
			return err
		}
		move, err := r.Adapters().Move(ctx, proof, moveID)
		if err != nil {
			return err
		}
		if move.Kind != "target" || len(move.Targets) != 1 || move.Targets[0].TargetID != request.TargetID || move.Targets[0].EnvironmentID != request.Target.EnvironmentID {
			return fmt.Errorf("%w: pending target replacement cannot change target identity or environment", domain.ErrConflict)
		}
		environments, err := r.Adapters().Environments(ctx, proof, move.AdapterID)
		if err != nil {
			return err
		}
		// A moving target is not listed, so name its environment here.
		if err := s.requireAdapterCeremony(ctx, az, caller, scope, adapterEnvironmentSet(environments, request.Target.EnvironmentID), authz.OpAdapterConfigure, now); err != nil {
			return err
		}
		current, err := r.Adapters().Target(ctx, proof, request.TargetID)
		if err != nil {
			return err
		}
		resolveTargetFlags(current, &request)
		if err := rejectMoveFlagChanges(current, request.Target); err != nil {
			return err
		}
		if request.Target.DestinationScope == "" {
			request.Target.DestinationScope = move.Targets[0].DestinationScope
		}
		out, err = r.Adapters().ReplaceMoveTarget(ctx, proof, moveID, store.AdapterTargetMutation{
			ID: request.TargetID, AdapterID: move.AdapterID, EnvironmentID: request.Target.EnvironmentID,
			DestinationKind: request.Target.DestinationKind, DestinationOwner: request.Target.DestinationOwner,
			DestinationName: request.Target.DestinationName, DestinationEnvironment: request.Target.DestinationEnvironment,
			DestinationScope: request.Target.DestinationScope, RepositoryID: move.Targets[0].RepositoryID,
			Visibility: request.Target.Visibility, SelectedRepositoryIDs: append([]int64(nil), request.Target.SelectedRepositoryIDs...),
			NamePrefix:        request.Target.NamePrefix,
			VariableProtected: request.Target.VariableProtected, VariableHidden: request.Target.VariableHidden, VariableExpand: request.Target.VariableExpand,
			KeyIDs: append([]string(nil), request.Target.KeyIDs...),
		}, string(caller.Principal), now)
		if err != nil {
			return err
		}
		event, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal, audit.Object{Type: "adapter-move", ID: moveID}, audit.Payload{
			"mutation": "pending-target-replace", "previous_authority": out.PreviousAuthorityPrincipalID, "authority": out.AuthorityPrincipalID,
		})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, proof, event)
	})
	return out, err
}

func (s *Adapters) ResumeOriginMove(ctx context.Context, actor Actor, scope domain.Scope, moveID, origin string, credential []byte) (store.AdapterMove, error) {
	if scope.Project == "" || scope.Env != "" || moveID == "" || origin == "" || len(credential) == 0 {
		return store.AdapterMove{}, fmt.Errorf("%w: pending origin replacement requires project, move, origin, and credential", domain.ErrInvalid)
	}
	record, err := s.providerForMove(ctx, actor, scope, moveID)
	if err != nil {
		return store.AdapterMove{}, err
	}
	provider, err := adapter.ParseProvider(record.Provider)
	if err != nil {
		return store.AdapterMove{}, err
	}
	origin, err = adapter.CanonicalOrigin(provider, origin)
	if err != nil {
		return store.AdapterMove{}, fmt.Errorf("%w: %v", domain.ErrInvalid, err)
	}
	plain := slices.Clone(credential)
	defer crypto.Zero(plain)
	config := record.Transport().Config(origin)
	lease, err := s.buildModule(provider, config, string(plain))
	if err != nil {
		return store.AdapterMove{}, err
	}
	defer lease.ReleaseContext(ctx)
	if err := lease.Module.ValidateConfig(config); err != nil {
		return store.AdapterMove{}, err
	}
	var out store.AdapterMove
	err = sealedWrite(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
		now := store.CanonTime(s.now())
		caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
		if err != nil {
			return err
		}
		move, err := r.Adapters().Move(ctx, proof, moveID)
		if err != nil {
			return err
		}
		if move.Kind != "origin" {
			return fmt.Errorf("%w: pending origin replacement requires an origin move", domain.ErrConflict)
		}
		environments := moveEnvironments(move.Targets)
		if err := s.requireAdapterCeremony(ctx, az, caller, scope, environments, authz.OpAdapterConfigure, now); err != nil {
			return err
		}
		sealer, err := projectSealer(proof)
		if err != nil {
			return err
		}
		sealed, err := sealer.SealField(adapter.CredentialAAD(string(scope.Org), string(scope.Project), move.AdapterID), plain)
		if err != nil {
			return err
		}
		// Writer fence (invariant 7): refuse if a rotate-dek retired the DEK
		// version this replacement credential was sealed under.
		if err := fenceProject(ctx, r, proof, sealer, scope); err != nil {
			return err
		}
		out, err = r.Adapters().ReplaceMoveOrigin(ctx, proof, moveID, origin, sealed, string(caller.Principal), now)
		if err != nil {
			return err
		}
		event, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal, audit.Object{Type: "adapter-move", ID: moveID}, audit.Payload{
			"mutation": "pending-origin-replace", "previous_authority": out.PreviousAuthorityPrincipalID, "authority": out.AuthorityPrincipalID,
		})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, proof, event)
	})
	return out, err
}

func (s *Adapters) SyncTarget(ctx context.Context, actor Actor, scope domain.Scope, targetID string) (store.AdapterEnqueueResult, error) {
	if err := requireProjectScope(scope, "manual adapter sync requires project scope and target id", targetID); err != nil {
		return store.AdapterEnqueueResult{}, err
	}
	if err := preflightAuthorize(ctx, s.DB, actor, authz.OpAdapterSync, scope, func() time.Time { return store.CanonTime(s.now()) }); err != nil {
		return store.AdapterEnqueueResult{}, err
	}
	// § 179 adapter sync/trigger concurrency: 4 per org. Held for the enqueue.
	release, err := s.Budget.acquire(budgetAdapter, budgetKeys{Org: scope.Org})
	if err != nil {
		return store.AdapterEnqueueResult{}, err
	}
	defer release()
	var result store.AdapterEnqueueResult
	var rateCharged bool
	err = retryAdapterProviderFence(ctx, func() error {
		return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			now := store.CanonTime(s.now())
			caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterSync, scope, now)
			if err != nil {
				return err
			}
			// § 179 adapter sync/trigger rate: 10/min per principal, charged once
			// across both the provider-fence and tx retry loops. The per-org
			// concurrency was taken at entry.
			if err := s.Budget.chargeOnce(&rateCharged, budgetAdapterRate, budgetKeys{Principal: caller.Principal}); err != nil {
				return err
			}
			target, err := r.Adapters().Target(ctx, proof, targetID)
			if err != nil {
				return err
			}
			environments, err := r.Adapters().Environments(ctx, proof, target.AdapterID)
			if err != nil {
				return err
			}
			if err := s.requireAdapterCeremony(ctx, az, caller, scope, environments, authz.OpAdapterSync, now); err != nil {
				return err
			}
			result, err = r.Adapters().EnqueueManual(ctx, proof, targetID, string(caller.Principal), now)
			if err != nil {
				return err
			}
			requested, err := newAuditEvent(ctx, audit.EventAdapterSyncRequested, caller.Principal,
				audit.Object{Type: "adapter-target", ID: targetID}, audit.OutcomeSuccess,
				result.JobID, audit.Payload{"trigger": "manual"})
			if err != nil {
				return err
			}
			requested.AuthorityID = result.AuthorityPrincipalID
			if err := r.Audit().InsertTenant(ctx, proof, requested); err != nil {
				return err
			}
			return auditSuperseded(ctx, r, proof, caller.Principal, targetID, result.SupersededJobID, result.JobID)
		})
	})
	return result, err
}

// TargetAbsentIfAuthorized reports whether a target no longer exists, in one
// transaction that authorizes first. The authorizer masks a refusal as ErrNotFound,
// which a read alone cannot tell from a target that is gone, so a caller whose
// authority was lost is ErrUnauthorized, never "absent". A scope that no longer
// resolves cannot be authorized at and is errPlacementGone.
func (s *Adapters) TargetAbsentIfAuthorized(ctx context.Context, actor Actor, scope domain.Scope, targetID string) (bool, error) {
	if err := requireProjectScope(scope, "adapter target read requires project scope and target id", targetID); err != nil {
		return false, err
	}
	absent := false
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		absent = false
		if _, err := az.ResolveChain(ctx, scope); errors.Is(err, domain.ErrNotFound) {
			return errPlacementGone
		} else if err != nil {
			return err
		}
		_, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, store.CanonTime(s.now()))
		if errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("%w: authority over the target was lost", domain.ErrUnauthorized)
		}
		if err != nil {
			return err
		}
		_, err = r.Adapters().Target(ctx, proof, targetID)
		absent = errors.Is(err, domain.ErrNotFound)
		if absent {
			return nil
		}
		return err
	})
	return absent, err
}

// PauseTarget stops every push for one target (#157). It narrows what Hikyo
// does at the destination, so it carries manage-adapters alone and no
// reauthentication ceremony, exactly like credential revocation. The ledger
// is untouched: resume needs no re-adoption.
func (s *Adapters) PauseTarget(ctx context.Context, actor Actor, scope domain.Scope, targetID string) (store.AdapterTarget, error) {
	if err := requireProjectScope(scope, "adapter target pause requires project scope and target id", targetID); err != nil {
		return store.AdapterTarget{}, err
	}
	var out store.AdapterTarget
	err := retryAdapterProviderFence(ctx, func() error {
		return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			now := store.CanonTime(s.now())
			caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, now)
			if err != nil {
				return err
			}
			result, err := r.Adapters().PauseTarget(ctx, proof, targetID, now)
			if err != nil {
				return err
			}
			out, err = r.Adapters().Target(ctx, proof, targetID)
			if err != nil {
				return err
			}
			if out.Keys, err = targetKeys(ctx, r.Adapters(), proof, targetID); err != nil {
				return err
			}
			if result.AlreadyPaused {
				return nil
			}
			ev, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal, audit.Object{Type: "adapter-target", ID: targetID}, audit.Payload{
				"mutation": "target-pause", "authority": result.AuthorityPrincipalID,
			})
			if err != nil {
				return err
			}
			if err := r.Audit().InsertTenant(ctx, proof, ev); err != nil {
				return err
			}
			return auditSuperseded(ctx, r, proof, caller.Principal, targetID, result.SupersededJobID, "")
		})
	})
	if err != nil {
		return store.AdapterTarget{}, err
	}
	return out, nil
}

// ResumeTarget lifts a pause and queues one catch-up converge (#157). It
// pushes again, so it carries the manual-sync formula and ceremony; the
// result names the published revision the converge reaches.
func (s *Adapters) ResumeTarget(ctx context.Context, actor Actor, scope domain.Scope, targetID string) (store.AdapterResumeResult, error) {
	if err := requireProjectScope(scope, "adapter target resume requires project scope and target id", targetID); err != nil {
		return store.AdapterResumeResult{}, err
	}
	if err := preflightAuthorize(ctx, s.DB, actor, authz.OpAdapterSync, scope, func() time.Time { return store.CanonTime(s.now()) }); err != nil {
		return store.AdapterResumeResult{}, err
	}
	release, err := s.Budget.acquire(budgetAdapter, budgetKeys{Org: scope.Org})
	if err != nil {
		return store.AdapterResumeResult{}, err
	}
	defer release()
	var result store.AdapterResumeResult
	var rateCharged bool
	err = retryAdapterProviderFence(ctx, func() error {
		return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			now := store.CanonTime(s.now())
			caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterSync, scope, now)
			if err != nil {
				return err
			}
			if err := s.Budget.chargeOnce(&rateCharged, budgetAdapterRate, budgetKeys{Principal: caller.Principal}); err != nil {
				return err
			}
			target, err := r.Adapters().Target(ctx, proof, targetID)
			if err != nil {
				return err
			}
			environments, err := r.Adapters().Environments(ctx, proof, target.AdapterID)
			if err != nil {
				return err
			}
			if err := s.requireAdapterCeremony(ctx, az, caller, scope, environments, authz.OpAdapterSync, now); err != nil {
				return err
			}
			result, err = r.Adapters().ResumeTarget(ctx, proof, targetID, string(caller.Principal), now)
			if err != nil {
				return err
			}
			requested, err := newAuditEvent(ctx, audit.EventAdapterSyncRequested, caller.Principal,
				audit.Object{Type: "adapter-target", ID: targetID}, audit.OutcomeSuccess,
				result.Enqueue.JobID, audit.Payload{"trigger": "resume"})
			if err != nil {
				return err
			}
			requested.AuthorityID = result.Enqueue.AuthorityPrincipalID
			if err := r.Audit().InsertTenant(ctx, proof, requested); err != nil {
				return err
			}
			return auditSuperseded(ctx, r, proof, caller.Principal, targetID, result.Enqueue.SupersededJobID, result.Enqueue.JobID)
		})
	})
	return result, err
}

func (s *Adapters) TestTarget(ctx context.Context, actor Actor, scope domain.Scope, targetID string) (adapter.Connection, error) {
	if err := requireProjectScope(scope, "adapter connection test requires project scope and target id", targetID); err != nil {
		return adapter.Connection{}, err
	}
	release, err := s.enterProviderBudget(ctx, actor, authz.OpAdapterTest, scope)
	if err != nil {
		return adapter.Connection{}, err
	}
	defer release()
	var sealer *crypto.ProjectSealer
	var material store.AdapterPlanMaterial
	err = sealedRead(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
		_, proof, err := authorize(ctx, az, actor, authz.OpAdapterTest, scope, s.now())
		if err != nil {
			return err
		}
		if sealer, err = projectSealer(proof); err != nil {
			return err
		}
		material, err = r.Adapters().PlanMaterial(ctx, proof, targetID)
		return err
	})
	if err != nil {
		return adapter.Connection{}, err
	}
	provider, err := adapter.ParseProvider(material.Target.Provider)
	if err != nil {
		return adapter.Connection{}, err
	}
	if len(material.CredentialCiphertext) == 0 {
		return adapter.Connection{}, adapter.ConnectionRefusal(provider, adapter.ErrNoStoredCredential)
	}
	credential, err := sealer.OpenField(adapter.CredentialAAD(string(scope.Org), string(scope.Project), material.Target.AdapterID), material.CredentialCiphertext)
	if err != nil {
		return adapter.Connection{}, err
	}
	defer crypto.Zero(credential)
	lease, err := s.buildStoredModule(provider, material.Transport.Config(material.Target.Origin), string(credential))
	if err != nil {
		return adapter.Connection{}, err
	}
	defer lease.ReleaseContext(ctx)
	connection, err := testConnection(ctx, provider, lease.Module, adapter.ConnectionRequest{
		Config: material.Transport.Config(material.Target.Origin), Destination: adapterTarget(material.Target).Destination,
		Access: adapter.Access{Credential: string(credential)}, Gate: s.gate(actor, authz.OpAdapterTest, scope),
	})
	if err != nil {
		return adapter.Connection{}, err
	}
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := store.CanonTime(s.now())
		caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterTest, scope, now)
		if err != nil {
			return err
		}
		current, err := r.Adapters().Target(ctx, proof, targetID)
		if err != nil {
			return err
		}
		if current.Generation != material.Target.Generation || current.DestinationID != material.Target.DestinationID || current.RepositoryID != material.Target.RepositoryID {
			return fmt.Errorf("%w: adapter target changed while testing", domain.ErrConflict)
		}
		if !connection.CredentialExpiresAt.IsZero() {
			if err := r.Adapters().RecordCredentialExpiry(ctx, proof, material.Target.AdapterID, connection.CredentialExpiresAt); err != nil {
				return err
			}
		}
		event, err := domainEvent(ctx, audit.EventAdapterTest, caller.Principal,
			audit.Object{Type: "adapter-target", ID: targetID}, audit.Payload{
				"version": connection.Version, "destination_id": connection.DestinationID,
			})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, proof, event)
	})
	if err != nil {
		return adapter.Connection{}, err
	}
	return connection, nil
}

var ErrAdapterBootstrapCeremonyUnspecified = fmt.Errorf("%w: zero-target adapter credential ceremony is not specified", domain.ErrConflict)

func (s *Adapters) ReplaceCredential(ctx context.Context, actor Actor, scope domain.Scope, adapterID string, credential []byte) (store.AdapterCredentialResult, error) {
	if scope.Project == "" || scope.Env != "" || adapterID == "" || len(credential) == 0 {
		return store.AdapterCredentialResult{}, fmt.Errorf("%w: credential replacement requires project scope, adapter id, and non-empty token", domain.ErrInvalid)
	}
	plain := slices.Clone(credential)
	defer crypto.Zero(plain)
	var result store.AdapterCredentialResult
	err := retryAdapterProviderFence(ctx, func() error {
		committed, err := sealedWriteResult(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) (store.AdapterCredentialResult, error) {
			now := store.CanonTime(s.now())
			caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterCredentialSet, scope, now)
			if err != nil {
				return store.AdapterCredentialResult{}, err
			}
			sealer, err := projectSealer(proof)
			if err != nil {
				return store.AdapterCredentialResult{}, err
			}
			sealed, err := sealer.SealField(adapter.CredentialAAD(string(scope.Org), string(scope.Project), adapterID), plain)
			if err != nil {
				return store.AdapterCredentialResult{}, err
			}
			environments, err := r.Adapters().Environments(ctx, proof, adapterID)
			if err != nil {
				return store.AdapterCredentialResult{}, err
			}
			if len(environments) == 0 {
				return store.AdapterCredentialResult{}, ErrAdapterBootstrapCeremonyUnspecified
			}
			if err := s.requireAdapterCeremony(ctx, az, caller, scope, environments, authz.OpAdapterCredentialSet, now); err != nil {
				return store.AdapterCredentialResult{}, err
			}
			// Writer fence (invariant 7): refuse if a rotate-dek retired the DEK
			// version the new credential was sealed under.
			if err := fenceProject(ctx, r, proof, sealer, scope); err != nil {
				return store.AdapterCredentialResult{}, err
			}
			mutation, err := r.Adapters().ReplaceCredential(ctx, proof, store.AdapterCredentialMutation{
				AdapterID: adapterID, CredentialCiphertext: sealed,
				AuthorityPrincipalID: string(caller.Principal), At: now,
			})
			if err != nil {
				return store.AdapterCredentialResult{}, err
			}
			event, err := domainEvent(ctx, audit.EventAdapterCredentialReplace, caller.Principal,
				audit.Object{Type: "adapter", ID: adapterID}, audit.Payload{
					"credential_present": true, "previous_authority": mutation.PreviousAuthorityPrincipalID, "authority": mutation.AuthorityPrincipalID,
				})
			if err != nil {
				return store.AdapterCredentialResult{}, err
			}
			if err := r.Audit().InsertTenant(ctx, proof, event); err != nil {
				return store.AdapterCredentialResult{}, err
			}
			return mutation, nil
		})
		if err != nil {
			return err
		}
		result = committed
		return nil
	})
	return result, err
}

// RevokeCredential clears the adapter's outbound credential. It refuses while a
// scrub or a route move still needs it to remove remote material, unless
// abandonCleanup accepts that Hikyo can then no longer do so (ADR O6).
func (s *Adapters) RevokeCredential(ctx context.Context, actor Actor, scope domain.Scope, adapterID string, abandonCleanup bool) (store.AdapterCredentialResult, error) {
	if err := requireProjectScope(scope, "credential revocation requires project scope and adapter id", adapterID); err != nil {
		return store.AdapterCredentialResult{}, err
	}
	return tx.WriteResult(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) (store.AdapterCredentialResult, error) {
		now := store.CanonTime(s.now())
		caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterCredentialRevoke, scope, now)
		if err != nil {
			return store.AdapterCredentialResult{}, err
		}
		adapterRecord, _, err := r.Adapters().Configuration(ctx, proof, adapterID)
		if err != nil {
			return store.AdapterCredentialResult{}, err
		}
		result, err := r.Adapters().RevokeCredential(ctx, proof, adapterID, now)
		if err != nil {
			return store.AdapterCredentialResult{}, err
		}
		// Checked after the revoke so an unknown adapter stays not found; a refusal
		// rolls the revoke back. The revoke retires jobs of active targets only, so
		// pending scrubs and open moves read the same here as before it.
		scrubs, moves, err := pendingAdapterCleanup(ctx, r, proof, adapterID)
		if err != nil {
			return store.AdapterCredentialResult{}, err
		}
		payload := audit.Payload{"credential_present": false}
		if adapterRecord.CredentialPresent && (scrubs > 0 || moves > 0) {
			if !abandonCleanup {
				return store.AdapterCredentialResult{}, cleanupPending{fmt.Sprintf("%d scrub job(s) and %d route move(s) still need this credential to remove remote material; let them finish, or abandon cleanup (abandon_cleanup). While the adapter still has an active target, setting a new credential over this one replaces it without clearing", scrubs, moves)}
			}
			payload["abandoned_scrub_count"], payload["abandoned_move_count"] = int64(scrubs), int64(moves)
			if err := recordCleanupAbandoned(ctx, az, caller.Principal, domain.ObjectKindAdapter, adapterID, scope, now); err != nil {
				return store.AdapterCredentialResult{}, err
			}
		}
		event, err := domainEvent(ctx, audit.EventAdapterCredentialRevoke, caller.Principal,
			audit.Object{Type: "adapter", ID: adapterID}, payload)
		if err != nil {
			return store.AdapterCredentialResult{}, err
		}
		if err := r.Audit().InsertTenant(ctx, proof, event); err != nil {
			return store.AdapterCredentialResult{}, err
		}
		return result, nil
	})
}

// pendingAdapterCleanup counts the queued or running scrubs and the unfinished
// route moves of one adapter. A failed scrub is terminal and not counted.
func pendingAdapterCleanup(ctx context.Context, r store.Repos, proof authz.Proof, adapterID string) (scrubs, moves int, err error) {
	jobs, _, err := pageBounded(math.MaxInt, func(j store.AdapterScrubRef) string { return j.ID },
		func(after string) ([]store.AdapterScrubRef, error) {
			return r.Adapters().ListScrubs(ctx, proof, adapterID, after, authz.MaxIncidentPage)
		})
	if err != nil {
		return 0, 0, err
	}
	for _, j := range jobs {
		if j.State != adapterJobFailed {
			scrubs++
		}
	}
	open, _, err := pageBounded(math.MaxInt, func(id string) string { return id },
		func(after string) ([]string, error) {
			return r.Adapters().ListOpenMoves(ctx, proof, adapterID, after, authz.MaxIncidentPage)
		})
	return scrubs, len(open), err
}

// buildModule builds the module for a credential the caller sent, so input the
// provider client refuses by shape is a malformed request.
func (s *Adapters) buildModule(provider adapter.Provider, config adapter.Config, credential string) (*adapter.ModuleLease, error) {
	if s.ModuleFactory == nil {
		return nil, errors.New("service: adapter module factory is not configured")
	}
	lease, err := s.ModuleFactory(provider, config, credential)
	return lease, invalidInput(err)
}

// invalidInput makes input the provider module refuses by shape a malformed
// request. Only for input this request carried. A connection test that reached
// for the provider is already named and stays as it is.
func invalidInput(err error) error {
	var input adapter.InputError
	if errors.As(err, &input) && !errors.Is(err, adapter.ErrConnectionRefused) {
		return errors.Join(domain.ErrInvalid, err)
	}
	return err
}

// buildStoredModule builds the module for a stored credential. Replacing one
// does not check its shape, and a bad one is no fault of this request, so it is
// refused the way a connection test is.
func (s *Adapters) buildStoredModule(provider adapter.Provider, config adapter.Config, credential string) (*adapter.ModuleLease, error) {
	lease, err := s.buildModule(provider, config, credential)
	if errors.Is(err, adapter.ErrServerIdentityDisabled) {
		return nil, adapter.ConnectionRefusal(provider, adapter.ErrServerIdentityDisabled)
	}
	// AWS refuses with its own type, whose text can name the caller's region.
	var refused interface {
		error
		SafeDetail() string
	}
	if errors.Is(err, domain.ErrInvalid) && errors.As(err, &refused) {
		return nil, adapter.ConnectionRefusal(provider, adapter.InputError(refused.SafeDetail()))
	}
	return lease, err
}

// testConnection runs a module's connection test and names its refusal. A
// failure counts as the provider's only once the module passed its gate and so
// may have dialled it; the caller's own authority, audit and input failures,
// and whatever the server already names, pass through unchanged. A bound
// identity that no longer matches is named even without a request.
func testConnection(ctx context.Context, provider adapter.Provider, module adapter.Module, req adapter.ConnectionRequest) (adapter.Connection, error) {
	var dialled bool
	var local error
	keep := func(err error) error {
		if err != nil {
			local = err
		}
		return err
	}
	if gate := req.Gate; gate != nil {
		req.Gate = func(ctx context.Context) error {
			err := keep(gate(ctx))
			dialled = dialled || err == nil
			return err
		}
	}
	if before := req.BeforeEnvironmentCreate; before != nil {
		req.BeforeEnvironmentCreate = func(ctx context.Context) error { return keep(before(ctx)) }
	}
	if after := req.AfterEnvironmentCreate; after != nil {
		req.AfterEnvironmentCreate = func(ctx context.Context, createErr error) error { return keep(after(ctx, createErr)) }
	}
	connection, err := module.TestConnection(ctx, req)
	if err == nil || local != nil || ctx.Err() != nil || namedByServer(err) || (!dialled && !errors.Is(err, adapter.ErrDestinationID)) {
		return connection, err
	}
	return connection, adapter.ConnectionRefusal(provider, err)
}

// namedByServer reports an error class the wire mapping already answers with
// something other than an internal error.
func namedByServer(err error) bool {
	return slices.ContainsFunc([]error{
		domain.ErrInvalid, domain.ErrNotFound, domain.ErrUnauthorized, domain.ErrUnauthenticated,
		domain.ErrConflict, domain.ErrLimitExceeded, domain.ErrEnrolmentRequired, admission.ErrOverloaded,
		adapter.ErrProviderBusy, adapter.ErrSuperseded, transit.ErrUnavailable,
	}, func(class error) bool { return errors.Is(err, class) })
}

// providerFor authorizes OpAdapterConfigure on scope, resolves the adapter id
// via adapterID (which may run its own lookups under the same proof), and
// returns that adapter's provider name. It is the shared body of
// providerForAdapter and providerForMove.
func (s *Adapters) providerFor(ctx context.Context, actor Actor, scope domain.Scope, adapterID func(context.Context, store.ReadRepos, authz.Proof) (string, error)) (store.AdapterRecord, error) {
	var provider store.AdapterRecord
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		_, proof, err := authorize(ctx, az, actor, authz.OpAdapterConfigure, scope, s.now())
		if err != nil {
			return err
		}
		id, err := adapterID(ctx, r, proof)
		if err != nil {
			return err
		}
		record, _, err := r.Adapters().Configuration(ctx, proof, id)
		if err != nil {
			return err
		}
		provider = record
		return nil
	})
	return provider, err
}

func (s *Adapters) providerForAdapter(ctx context.Context, actor Actor, scope domain.Scope, adapterID string) (store.AdapterRecord, error) {
	return s.providerFor(ctx, actor, scope, func(context.Context, store.ReadRepos, authz.Proof) (string, error) {
		return adapterID, nil
	})
}

func (s *Adapters) providerForMove(ctx context.Context, actor Actor, scope domain.Scope, moveID string) (store.AdapterRecord, error) {
	return s.providerFor(ctx, actor, scope, func(ctx context.Context, r store.ReadRepos, proof authz.Proof) (string, error) {
		move, err := r.Adapters().Move(ctx, proof, moveID)
		if err != nil {
			return "", err
		}
		return move.AdapterID, nil
	})
}

func adapterTarget(target store.AdapterTarget) adapter.Target {
	return adapter.Target{
		ID: target.ID, Environment: target.EnvironmentID, NamePrefix: target.NamePrefix, Generation: target.Generation,
		Destination: adapter.Destination{Kind: adapter.DestinationKind(target.DestinationKind), Owner: target.DestinationOwner, Name: target.DestinationName, Environment: target.DestinationEnvironment, NumericID: target.DestinationID, RepositoryID: target.RepositoryID, Visibility: target.Visibility, SelectedRepositoryIDs: append([]int64(nil), target.SelectedRepositoryIDs...), Scope: target.DestinationScope},
		Options:     adapter.VariableOptions{Protected: target.VariableProtected, Hidden: target.VariableHidden, Expand: target.VariableExpand},
	}
}

func (s *Adapters) Plan(ctx context.Context, actor Actor, scope domain.Scope, targetID string) (AdapterPlanResult, error) {
	if err := requireProjectScope(scope, "adapter plan requires project scope and target id", targetID); err != nil {
		return AdapterPlanResult{}, err
	}
	release, err := s.enterProviderBudget(ctx, actor, authz.OpAdapterPlan, scope)
	if err != nil {
		return AdapterPlanResult{}, err
	}
	defer release()
	var sealer *crypto.ProjectSealer
	var material store.AdapterPlanMaterial
	err = sealedRead(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
		_, p, err := authorize(ctx, az, actor, authz.OpAdapterPlan, scope, s.now())
		if err != nil {
			return err
		}
		if sealer, err = projectSealer(p); err != nil {
			return err
		}
		material, err = r.Adapters().PlanMaterial(ctx, p, targetID)
		return err
	})
	if err != nil {
		return AdapterPlanResult{}, err
	}
	provider, err := adapter.ParseProvider(material.Target.Provider)
	if err != nil {
		return AdapterPlanResult{}, err
	}
	if len(material.CredentialCiphertext) == 0 {
		return AdapterPlanResult{}, adapter.ConnectionRefusal(provider, adapter.ErrNoStoredCredential)
	}
	credential, err := sealer.OpenField(adapter.CredentialAAD(string(scope.Org), string(scope.Project), material.Target.AdapterID), material.CredentialCiphertext)
	if err != nil {
		return AdapterPlanResult{}, err
	}
	defer crypto.Zero(credential)
	lease, err := s.buildStoredModule(provider, material.Transport.Config(material.Target.Origin), string(credential))
	if err != nil {
		return AdapterPlanResult{}, err
	}
	defer lease.ReleaseContext(ctx)
	plan, err := lease.Module.Plan(ctx, adapter.PlanRequest{Config: material.Transport.Config(material.Target.Origin), Target: adapterTarget(material.Target), Manifest: material.Manifest, Ledger: material.Ledger, Gate: s.gate(actor, authz.OpAdapterPlan, scope)})
	if err != nil {
		return AdapterPlanResult{}, err
	}
	artifactID, err := newID("apl")
	if err != nil {
		return AdapterPlanResult{}, err
	}
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := store.CanonTime(s.now())
		caller, p, err := authorize(ctx, az, actor, authz.OpAdapterPlan, scope, now)
		if err != nil {
			return err
		}
		current, err := r.Adapters().Target(ctx, p, targetID)
		if err != nil {
			return err
		}
		if current.Generation != material.Target.Generation || current.DestinationID != material.Target.DestinationID || current.RepositoryID != material.Target.RepositoryID {
			return fmt.Errorf("%w: adapter target changed while planning", domain.ErrConflict)
		}
		conflicts := make([]store.AdapterConflictEntry, 0)
		changes := make([]string, 0, len(plan.Changes))
		for _, change := range plan.Changes {
			changes = append(changes, string(change.Surface)+":"+change.EffectiveName+":"+string(change.Disposition))
			if change.Disposition == adapter.Conflict {
				conflicts = append(conflicts, store.AdapterConflictEntry{Surface: string(change.Surface), EffectiveName: change.EffectiveName, ObservedProviderVersion: change.ObservedProviderVersion, ObservedProviderWitness: change.ObservedProviderWitness})
			}
		}
		if len(conflicts) != 0 {
			if err := r.Adapters().RecordPlan(ctx, p, targetID, artifactID, material.Target.Generation, material.Target.RepositoryID, material.Target.DestinationID, conflicts, now); err != nil {
				return err
			}
		}
		ev, err := domainEvent(ctx, audit.EventAdapterPlan, caller.Principal, audit.Object{Type: "adapter-target", ID: targetID}, audit.Payload{"changes": changes})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, p, ev)
	})
	if err != nil {
		return AdapterPlanResult{}, err
	}
	return AdapterPlanResult{ArtifactID: artifactID, Plan: plan}, nil
}

func (s *Adapters) InspectTarget(ctx context.Context, actor Actor, scope domain.Scope, targetID string) (AdapterTargetView, error) {
	if err := requireProjectScope(scope, "adapter target inspection requires project scope and target id", targetID); err != nil {
		return AdapterTargetView{}, err
	}
	var out AdapterTargetView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpAdapterInspect, scope, s.now())
		if err != nil {
			return err
		}
		out.Target, err = r.Adapters().Target(ctx, p, targetID)
		if err != nil {
			return err
		}
		if out.Target.Keys, err = targetKeys(ctx, r.Adapters(), p, targetID); err != nil {
			return err
		}
		conflicts, err := r.Adapters().Conflicts(ctx, p, []string{targetID})
		if err != nil {
			return err
		}
		out.Conflicts = conflicts[targetID]
		out.Mapping, err = r.Adapters().Mapping(ctx, p, targetID)
		if err != nil {
			return err
		}
		if out.Target.Provider == string(adapter.VaultKVProvider) {
			out.Workflow, err = adapter.VaultKVMapping(out.Target.DestinationOwner, out.Target.DestinationName, out.Target.NamePrefix, out.Mapping)
		} else {
			out.Workflow, err = adapter.ConsumptionForTarget(out.Target.Provider, adapterTarget(out.Target).Destination, out.Target.NamePrefix, out.Mapping)
		}
		if err != nil {
			return err
		}
		if out.Target.Provider == "github-actions" && out.Target.DestinationKind == string(adapter.Environment) {
			out.Workflow = "environment: " + strconv.Quote(out.Target.DestinationEnvironment) + "\n" + out.Workflow
		}
		return insertInspected(ctx, r, p, caller.Principal, audit.EventAdapterInspect, audit.Object{Type: "adapter-target", ID: targetID}, 1)
	})
	return out, err
}

func (s *Adapters) Adopt(ctx context.Context, actor Actor, scope domain.Scope, request AdoptAdapterRequest) (AdoptAdapterResult, error) {
	if scope.Project == "" || scope.Env != "" || request.TargetID == "" || request.ArtifactID == "" || request.ExpectedGeneration <= 0 || request.ExpectedDestinationID <= 0 || len(request.Entries) == 0 {
		return AdoptAdapterResult{}, fmt.Errorf("%w: adoption requires project scope, target, artifact, and enumerated entries", domain.ErrInvalid)
	}
	ledgerIDs := make([]string, len(request.Entries))
	for i := range ledgerIDs {
		id, err := newID("adl")
		if err != nil {
			return AdoptAdapterResult{}, err
		}
		ledgerIDs[i] = id
	}
	jobID, err := newID("job")
	if err != nil {
		return AdoptAdapterResult{}, err
	}
	var out AdoptAdapterResult
	err = retryAdapterProviderFence(ctx, func() error {
		return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			now := store.CanonTime(s.now())
			caller, p, err := authorize(ctx, az, actor, authz.OpAdapterAdopt, scope, now)
			if err != nil {
				return err
			}
			target, err := r.Adapters().Target(ctx, p, request.TargetID)
			if err != nil {
				return err
			}
			if target.Provider == string(adapter.EncryptedWebhookProvider) {
				// The sealed protocol carries no adopt intent: a receiver never
				// transfers an unowned name to a route, so adoption could only
				// loop on conflict. The receiver releases the name instead.
				return fmt.Errorf("%w: encrypted-webhook conflicts resolve by releasing the name on the receiver or renaming, not adoption", domain.ErrInvalid)
			}
			if target.Generation != request.ExpectedGeneration || target.RepositoryID != request.ExpectedRepositoryID || target.DestinationID != request.ExpectedDestinationID {
				return fmt.Errorf("%w: adoption target no longer matches the selected artifact", domain.ErrConflict)
			}
			environments, err := r.Adapters().TargetEnvironments(ctx, p, request.TargetID)
			if err != nil {
				return err
			}
			if len(environments) == 0 {
				return domain.ErrNotFound
			}
			if err := s.requireAdapterCeremony(ctx, az, caller, scope, environments, authz.OpAdapterAdopt, now); err != nil {
				return err
			}
			result, err := r.Adapters().Adopt(ctx, p, store.AdapterAdoption{
				TargetID: request.TargetID, ArtifactID: request.ArtifactID, Entries: request.Entries,
				AuthorityPrincipalID: string(caller.Principal), LedgerIDs: ledgerIDs, JobID: jobID, AuditAt: now,
			})
			if err != nil {
				return err
			}
			// Custody scans and ledger locks can wait without a serialization
			// retry. Recheck the live caller and every participating environment
			// before committing this entirely local transaction. A refusal rolls
			// back custody, jobs and staged consent; consent is not consumed twice.
			caller, p, err = authorize(ctx, az, actor, authz.OpAdapterAdopt, scope, store.CanonTime(s.now()))
			if err != nil {
				return err
			}
			if err := authorizeAdapterEnvironments(ctx, az, caller, scope, environments); err != nil {
				return err
			}
			entryNames := make([]string, 0, len(request.Entries))
			for _, entry := range request.Entries {
				entryNames = append(entryNames, entry.Surface+":"+entry.EffectiveName)
			}
			slices.Sort(entryNames)
			ev, err := domainEvent(ctx, audit.EventAdapterAdopt, caller.Principal, audit.Object{Type: "adapter-target", ID: request.TargetID}, audit.Payload{
				"artifact_id": request.ArtifactID, "target_generation": target.Generation, "entries": entryNames,
			})
			if err != nil {
				return err
			}
			if err := r.Audit().InsertTenant(ctx, p, ev); err != nil {
				return err
			}
			if err := auditSuperseded(ctx, r, p, caller.Principal, request.TargetID, result.SupersededJobID, result.JobID); err != nil {
				return err
			}
			out = AdoptAdapterResult{Generation: result.Generation, JobID: result.JobID}
			return nil
		})
	})
	return out, err
}

func (s *Adapters) RemoveTarget(ctx context.Context, actor Actor, scope domain.Scope, targetID string, keepRemote bool) (AdapterTeardownResult, error) {
	if err := requireProjectScope(scope, "adapter target removal requires project scope and target id", targetID); err != nil {
		return AdapterTeardownResult{}, err
	}
	var result store.AdapterTeardownResult
	err := retryAdapterProviderFence(ctx, func() error {
		return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			now := store.CanonTime(s.now())
			caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterDelete, scope, now)
			if err != nil {
				return err
			}
			result, err = r.Adapters().TeardownTarget(ctx, proof, targetID, keepRemote, now)
			if err != nil {
				return err
			}
			if err := insertAdapterTeardownAudits(ctx, r, proof, caller.Principal, "target-remove", result.AuthorityPrincipalID, result); err != nil {
				return err
			}
			return nil
		})
	})
	if err != nil {
		return AdapterTeardownResult{}, err
	}
	return AdapterTeardownResult{Targets: []store.AdapterTeardownResult{result}, Orphaned: append([]string(nil), result.Orphaned...)}, nil
}

func (s *Adapters) Delete(ctx context.Context, actor Actor, scope domain.Scope, adapterID string, keepRemote bool) (AdapterTeardownResult, error) {
	if err := requireProjectScope(scope, "adapter deletion requires project scope and adapter id", adapterID); err != nil {
		return AdapterTeardownResult{}, err
	}
	var batch store.AdapterTeardownBatch
	err := retryAdapterProviderFence(ctx, func() error {
		return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			now := store.CanonTime(s.now())
			caller, proof, err := authorize(ctx, az, actor, authz.OpAdapterDelete, scope, now)
			if err != nil {
				return err
			}
			batch, err = r.Adapters().TeardownAdapter(ctx, proof, adapterID, keepRemote, now)
			if err != nil {
				return err
			}
			configured, err := domainEvent(ctx, audit.EventAdapterConfigure, caller.Principal,
				audit.Object{Type: "adapter", ID: adapterID}, audit.Payload{
					"mutation": "adapter-delete", "authority": batch.AuthorityPrincipalID,
				})
			if err != nil {
				return err
			}
			if err := r.Audit().InsertTenant(ctx, proof, configured); err != nil {
				return err
			}
			for _, target := range batch.Targets {
				if err := insertAdapterTeardownJobAudits(ctx, r, proof, caller.Principal, target); err != nil {
					return err
				}
			}
			return nil
		})
	})
	if err != nil {
		return AdapterTeardownResult{}, err
	}
	out := AdapterTeardownResult{Targets: batch.Targets}
	for _, target := range batch.Targets {
		out.Orphaned = append(out.Orphaned, target.Orphaned...)
	}
	slices.Sort(out.Orphaned)
	return out, nil
}

func retryAdapterProviderFence(ctx context.Context, attempt func() error) error {
	for {
		err := attempt()
		if !errors.Is(err, adapter.ErrProviderBusy) {
			return err
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w: %v", adapter.ErrProviderBusy, ctx.Err())
		case <-timer.C:
		}
	}
}

func insertAdapterTeardownAudits(ctx context.Context, r store.Repos, proof authz.Proof, principal domain.PrincipalID, mutation, authority string, result store.AdapterTeardownResult) error {
	configured, err := domainEvent(ctx, audit.EventAdapterConfigure, principal,
		audit.Object{Type: "adapter-target", ID: result.TargetID}, audit.Payload{
			"mutation": mutation, "authority": authority,
		})
	if err != nil {
		return err
	}
	if err := r.Audit().InsertTenant(ctx, proof, configured); err != nil {
		return err
	}
	return insertAdapterTeardownJobAudits(ctx, r, proof, principal, result)
}

func insertAdapterTeardownJobAudits(ctx context.Context, r store.Repos, proof authz.Proof, principal domain.PrincipalID, result store.AdapterTeardownResult) error {
	if result.SupersededJobID != "" && result.JobID != "" {
		superseded, err := domainEvent(ctx, audit.EventAdapterSuperseded, principal,
			audit.Object{Type: "adapter-target", ID: result.TargetID}, audit.Payload{
				"previous_job_id": result.SupersededJobID, "job_id": result.JobID,
			})
		if err != nil {
			return err
		}
		if err := r.Audit().InsertTenant(ctx, proof, superseded); err != nil {
			return err
		}
	}
	if result.JobID != "" {
		return nil
	}
	orphaned := append([]string{}, result.Orphaned...)
	scrubbed, err := domainEvent(ctx, audit.EventAdapterScrub, principal,
		audit.Object{Type: "adapter-target", ID: result.TargetID}, audit.Payload{"orphaned": orphaned})
	if err != nil {
		return err
	}
	return r.Audit().InsertTenant(ctx, proof, scrubbed)
}
