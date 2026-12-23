package service

import (
	"context"
	"crypto/subtle"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/delivery"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/parameters"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Revisions, drafts and publishing (#51, revision-model ADR as amended by the
// flat-model ADR; schema-model ADR for validation timing and key groups).
//
// THE SHAPE OF THE SLICE, stated once because everything below follows from it:
//
//	value_entries   is the PUBLISHED state. Only this pipeline writes it.
//	pending_changes is per-user WORKING state. `values set` writes it, and
//	                nothing reads another owner's material.
//	snapshots       is the immutable per-environment materialization that
//	                delivery reads. Publish is the only thing that creates one.
//
// PUBLISH IS THE AUTHORITY. Saving is free -- a draft may hold a type-invalid
// value, may clear a `required_in` key, may sit against a stale baseline. Every
// one of those is refused at publish, loud, naming what failed. That is the
// schema-model ADR's "advisory on save, authoritative at publish" made structural:
// there is exactly one place where validation decides anything.

// The AAD field tags and owner tables for the two sealed columns this slice
// adds. Both ride the project-field envelope kind and bind row, environment,
// and key; snapshots bind their parent snapshot too.
const (
	snapshotFieldTag = "snapshot_value"
	pendingFieldTag  = "pending_value"
	snapshotTable    = "snapshot_entries"
	pendingTable     = "pending_changes"
)

// Revisions owns the publish pipeline, the revision history, and the matrix
// signals derived from both.
type Revisions struct {
	DB      *store.DB
	Keyring *crypto.Keyring
	// Advisory receives the metadata-only live-update events, AFTER commit.
	// Nil disables the channel entirely, which is safe by construction:
	// correctness never depends on delivery (revision-model ADR, Live updates).
	Advisory *Advisory
	// Auth supplies the reveal guard for the one disclosing method here,
	// Export. Nil refuses every disclosure loudly.
	Auth *Auth
	// Budget applies the § 179 expensive-path concurrency bounds: publish 4 per
	// org, values export 2 per org / 6 per instance. Nil disables it. The
	// per-principal rate half of these two categories is deferred (the principal
	// resolves inside the transaction; see budget.go).
	Budget *Budget
	Now    func() time.Time
	// PublishProbe is the service-layer conformance seam for forcing two real
	// publish transactions to overlap around the project lock. Production
	// leaves it nil; it decides no behavior and sees no material.
	PublishProbe PublishConformanceProbe
	// ProjectStorageHighWater overrides the per-project storage high-water for
	// the cross-engine conformance test, which cannot seed 4 GiB. Zero (the
	// production default) means MaxProjectStorageBytes; the override can only
	// TIGHTEN the bound — a value at or above MaxProjectStorageBytes is ignored,
	// so no misconfiguration can relax the ops-spec refusal in production.
	ProjectStorageHighWater int64
}

// storageLimit is the effective per-project storage high-water: the pinned
// MaxProjectStorageBytes, unless a conformance override tightens it below that.
func (s *Revisions) storageLimit() int64 { return tightenedStorageLimit(s.ProjectStorageHighWater) }

func tightenedStorageLimit(override int64) int64 {
	if override > 0 && override < MaxProjectStorageBytes {
		return override
	}
	return MaxProjectStorageBytes
}

// PublishConformanceProbe exposes only the two checkpoints needed to prove
// publish serialization against both real engines.
type PublishConformanceProbe interface {
	BeforeProjectLock(versionIDs []string)
	AfterBaselineRead(versionIDs []string)
}

func (s *Revisions) now() time.Time {
	return nowOr(s.Now)
}

// PublishedEnvironment is one environment a materialization advanced.
type PublishedEnvironment struct {
	EnvironmentID string
	Revision      int64
	// ChangeToken is derived from the CURRENT root token key over this
	// snapshot's delivery manifest, never stored -- see the migration.
	ChangeToken string
	// SchemaRevision is the pinned input this snapshot was validated at.
	SchemaRevision int64
	ChangedKeys    []ChangedKey
}

// ChangedKey is one lineage row as reported. It carries no value in any form --
// not the plaintext, not a length, not a digest, not a changed-from marker.
type ChangedKey struct {
	KeyID  string
	Name   string
	Change string
}

// PublishResult is one publish.
type PublishResult struct {
	// Published names every version id that committed, INCLUDING the ones
	// key-group closure pulled in; ClosedIn names just the latter, so a caller
	// can tell what it asked for from what the coupling required.
	Published    []string
	ClosedIn     []string
	Environments []PublishedEnvironment
	// CreatedApprovalRequest is set, and every other field empty, when the
	// publish addressed a policy-covered environment with no approval presented:
	// a request was staged instead of a revision published (#151). The transport
	// answers 202 with the request rather than a publish result.
	CreatedApprovalRequest *ApprovalRequestSummary
}

// ApprovalRequestSummary is the created-request summary a gated publish returns.
type ApprovalRequestSummary struct {
	ID            string
	EnvironmentID string
	PolicyID      string
	State         string
	ExpiresAt     time.Time
}

// PublishRequest carries the reviewed selection and the protected-environment
// decision. PreviewToken is required when any selected draft came from restore.
type PublishRequest struct {
	VersionIDs                     []string
	PreviewToken                   string
	ConfirmedProtectedEnvironments []string
	// Secret-change approvals (#151). When a policy covers the addressed
	// environment, a bare publish is refused: the caller either creates a
	// request (both fields empty), merges an approved one (ApprovalRequestID
	// set), or emergency-bypasses one (ApprovalRequestID + Bypass set). Ignored
	// where no policy covers the environment. Purpose is the requester's
	// free-text reason, recorded on the created request.
	ApprovalRequestID string
	Bypass            *ApprovalBypass
	Purpose           string

	// rotation, when set, makes this publish a scheduled rotation's own
	// transaction (#148, S2): the executor stages the candidate credential, the
	// publish materializes it and the run row records it in ONE transaction, so a
	// candidate is never a durable draft and a crash leaves no half-published
	// state. Unexported: no transport can set it.
	rotation *rotationPublish
}

// rotationPublish carries the executor's three in-transaction steps. Each runs
// inside the publish transaction and so must be safe to re-run when the
// transaction retries on a serialization failure.
type rotationPublish struct {
	// key is the first rotated key, used for the sealer preflight and the first
	// per-key authorization.
	key authz.KeyTarget
	// begin runs after authorization and BEFORE the project lock: the run row's
	// fenced touch, so a takeover's fenced claim write waits for this commit.
	begin func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, now time.Time) error
	// stage stages the candidate values (under the project lock) and returns the
	// pending version ids this publish commits.
	stage func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, now time.Time) ([]string, error)
	// commit records the publish on the run row once every environment has
	// published, in the same transaction.
	commit func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, now time.Time, out PublishResult) error
}

// errRotationNotPublished reports a rotation publish that would have created an
// approval request or been refused by the approval gate: it publishes nothing and
// rolls the staged candidate back.
var errRotationNotPublished = fmt.Errorf("%w: a scheduled rotation cannot publish into an environment with an approval policy", domain.ErrConflict)

// ApprovalBypass carries an emergency bypasser's mandatory reason (#151).
type ApprovalBypass struct {
	Reason string
}

// ImpactPreview is the reveal-safe before/after plan shown before a restore is
// published. Secret-bearing rows never carry plaintext.
type ImpactPreview struct {
	Token        string
	Environments []ImpactEnvironment
}

type ImpactEnvironment struct {
	EnvironmentID  string
	BaseRevision   int64
	SchemaRevision int64
	Protected      bool
	Changes        []ImpactChange
}

type ImpactChange struct {
	VersionID      string
	KeyID          string
	Name           string
	Classification string
	Operation      string
	Status         string
	Before         *string
	After          *string
}

// ErrStalePending reports the optimistic freshness check failing: the
// environment advanced after the draft was staged, or the named version was
// superseded by a newer edit from its owner. Loud, never a silent rebase --
// binding to version ids rather than to entry identity is what stops a
// publisher committing a value they never previewed.
// It wraps domain.ErrConflict so the wire answers 409, the code the contract
// declares for it -- an unmapped sentinel here answered 500 and read as a
// server fault rather than the caller's stale selection.
var ErrStalePending = fmt.Errorf("%w: service: pending change is stale", domain.ErrConflict)

var ErrStalePreview = fmt.Errorf("%w: service: publish preview is missing or stale", domain.ErrConflict)

// errStalePreviewDetail is ErrStalePreview with the way out, for the caller who
// staged the restore.
func errStalePreviewDetail() error {
	return &detailErr{
		detail: "the publish preview is missing or stale; re-run with the --preview-token printed by `hikyo revision rollback`",
		err:    ErrStalePreview,
	}
}

// pendingApply is one draft's effect on one cell during a materialization.
type pendingApply struct {
	versionID  string
	keyID      string
	set        bool
	value      string
	sealed     []byte
	stagedFrom int64
	// stagedFromEntry is the published value-entry id the cell held when the
	// draft was staged, "" for a cell that was absent. The freshness check
	// compares exactly this.
	stagedFromEntry string
	source          store.PendingSource
	secret          bool
	materialSecret  bool
}

// resolvedCell is one key's outcome in one environment after the selected
// drafts are applied to the published state.
type resolvedCell struct {
	key   store.CatalogueKey
	set   bool
	value string
	// entryID is the published value-entry row this outcome materialized from
	// -- the snapshot's pinned value-entry revision. Filled after the writes.
	entryID string
	// materialSecret follows an applied value that was historically secret,
	// even when the current key schema is config.
	materialSecret bool
}

// Publish commits a selection of the caller's own pending changes.
//
// The whole operation runs in ONE serializable transaction that also holds the
// per-project lock: conflict checking, closure, validation, snapshot
// construction, revision allocation and the latest-pointer advance are all
// inside it. Without that, two publishes computed from the same baseline can
// both commit and the later materialization silently reverts the other's key --
// unique revision numbers alone do not linearize the outcome.
//
// SELECTION ISOLATION: each affected environment's snapshot is computed from
// the last published state plus the SELECTED versions only. The publisher's
// unselected drafts and every other principal's are invisible to it, so the
// materialized snapshot always corresponds to a state the publisher previewed.
// PublishPlanned commits a selection after checking its bound preview and any
// protected-environment confirmation inside the same serialized transaction.
func (s *Revisions) PublishPlanned(ctx context.Context, actor Actor, scope domain.Scope, request PublishRequest) (PublishResult, error) {
	versionIDs := request.VersionIDs
	if scope.Env == "" {
		return PublishResult{}, fmt.Errorf("%w: a publish addresses an environment", domain.ErrInvalid)
	}
	// A merge or bypass names an approval request, not a selection: the reviewed
	// version ids are loaded from the request inside the transaction (#151).
	if len(versionIDs) == 0 && request.ApprovalRequestID == "" && request.rotation == nil {
		return PublishResult{}, fmt.Errorf("%w: a publish names the pending changes it commits", domain.ErrInvalid)
	}
	if dup, ok := firstDuplicate(versionIDs); ok {
		return PublishResult{}, invalidDetail("pending change %q is named more than once", dup)
	}
	// § 179 publish concurrency: 4 per org, held for the duration of the publish
	// fan-out. Acquired at entry, before the sealer preflight opens its own
	// transactions, so the bound cannot be multiplied by the tx retry loop.
	release, err := s.Budget.acquire(budgetPublish, budgetKeys{Org: scope.Org})
	if err != nil {
		return PublishResult{}, err
	}
	defer release()
	// Resolve only the first selected key's metadata before the sealer preflight.
	// The complete change set, including approval-pinned selections, is proved
	// inside the transaction before any detail or material is returned.
	var publishKey *authz.KeyTarget
	if request.rotation != nil {
		key := request.rotation.key
		publishKey = &key
	} else if request.ApprovalRequestID != "" {
		key := authz.KeyApprovalRequest(request.ApprovalRequestID)
		publishKey = &key
	} else if len(versionIDs) > 0 {
		key := authz.KeyPendingVersion(versionIDs[0])
		publishKey = &key
	}
	sealer, err := sealerForKey(ctx, s.DB, s.Keyring, actor, authz.OpValuePublish, scope, publishKey)
	if err != nil {
		return PublishResult{}, err
	}

	var out PublishResult
	var rateCharged bool
	var publishRefusal error
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		out = PublishResult{}
		publishRefusal = nil
		// The clock is read INSIDE the transaction: the sealer preflight can
		// take real time, and a credential expiring during it must be refused
		// by the authentication this publish actually rides.
		now := s.now()
		// The addressed environment is authorized FIRST: a caller who may not
		// publish here learns nothing from the selection read, and the uniform
		// nonexistent answer is the only thing they see.
		var caller authz.Identity
		var p authz.Proof
		var err error
		if publishKey != nil {
			caller, p, err = authorizeKey(ctx, az, actor, authz.OpValuePublish, scope, *publishKey, now)
		} else {
			caller, p, err = authorize(ctx, az, actor, authz.OpValuePublish, scope, now)
		}
		if err != nil {
			return err
		}
		// § 179 publish rate: 10/min per principal, charged here (the principal is
		// only known now) and once across the retry loop. The per-org concurrency
		// was already taken at entry.
		if err := s.Budget.chargeOnce(&rateCharged, budgetPublishRate, budgetKeys{Principal: caller.Principal}); err != nil {
			return err
		}
		if request.rotation != nil && request.rotation.begin != nil {
			if err := request.rotation.begin(ctx, r, az, caller, now); err != nil {
				return err
			}
		}
		if s.PublishProbe != nil {
			s.PublishProbe.BeforeProjectLock(slices.Clone(versionIDs))
		}
		// One serialization domain per project, acquired BEFORE the freshness
		// and authorization re-checks (schema-model ADR).
		if err := r.Projects().Lock(ctx, p); err != nil {
			return err
		}
		if request.rotation != nil {
			// The project lock can take a long time. A scheduled rotation's budget
			// check and publish stamps use the time the lock was won, not the time
			// the transaction began. (Its overlap deadline is anchored later still,
			// in the commit hook and after the commit.) The authorization above
			// keeps the earlier read: that is the authentication this publish rides.
			now = s.now()
		}
		if request.rotation != nil && request.rotation.stage != nil {
			staged, err := request.rotation.stage(ctx, r, az, caller, now)
			if err != nil {
				return err
			}
			versionIDs = staged
		}

		// Secret-change approvals (#151): a merge or bypass names an existing
		// request and publishes EXACTLY its stored selection, not a
		// caller-supplied one. Load it here, before version resolution, so the
		// change set materialized is the reviewed change set.
		var loadedApproval *store.ApprovalRequest
		if request.ApprovalRequestID != "" {
			req, err := r.Approvals().GetRequest(ctx, p, request.ApprovalRequestID)
			if err != nil {
				return err
			}
			loadedApproval = &req
			versionIDs = req.VersionIDs
		}

		selected, byID, err := resolveVersions(ctx, r, p, caller.Principal, versionIDs)
		if err != nil {
			// Secret-change approvals (#151): a merge whose pinned drafts were
			// edited (superseded) or discarded after the request cannot commit
			// the reviewed change set. Invalidate the request (draft_edited) and
			// surface the refusal after commit, rather than returning the raw
			// stale-pending error against a request that stays open forever.
			if loadedApproval != nil && isActiveRequest(loadedApproval.State) && errors.Is(err, ErrStalePending) {
				if cErr := commitInvalidation(ctx, r, p, caller.Principal, *loadedApproval, "draft_edited", now); cErr != nil {
					return cErr
				}
				publishRefusal = staleRefusal("draft_edited")
				return nil
			}
			return err
		}

		// Authorize EVERY explicitly selected environment before group closure
		// reads catalogue membership or another owner's write-presence. Closure
		// is environment-local and therefore cannot add an environment.
		envs := make([]string, 0, len(selected))
		for _, change := range selected {
			if !slices.Contains(envs, change.EnvironmentID) {
				envs = append(envs, change.EnvironmentID)
			}
		}
		slices.Sort(envs)
		proofs := make(map[string]authz.Proof, len(envs))
		// Every selected cell needs Publish on its key and its actual environment.
		// A first-key proof alone never authorizes a multi-key selection.
		for _, change := range selected {
			envScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(change.EnvironmentID)}
			ep, err := az.AuthorizeKey(ctx, caller, authz.OpValuePublish, envScope, authz.KeyByID(change.KeyID))
			if err != nil {
				return err
			}
			proofs[change.EnvironmentID] = ep
		}

		groupIndex, err := loadGroupIndex(ctx, r.Catalogue(), p)
		if err != nil {
			return err
		}
		selection, closed, err := selectVersions(ctx, r, p, caller.Principal, selected, byID, groupIndex, func(envID, keyID string) error {
			_, err := az.AuthorizeKey(ctx, caller, authz.OpValuePublish, domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}, authz.KeyByID(keyID))
			return err
		})
		if err != nil {
			if loadedApproval != nil && isActiveRequest(loadedApproval.State) && errors.Is(err, ErrStalePending) {
				if cErr := commitInvalidation(ctx, r, p, caller.Principal, *loadedApproval, "draft_edited", now); cErr != nil {
					return cErr
				}
				publishRefusal = staleRefusal("draft_edited")
				return nil
			}
			return err
		}
		for envID, applies := range selection {
			if _, authorized := proofs[envID]; !authorized {
				return fmt.Errorf("service: key-group closure added environment %s", envID)
			}
			// Group closure may add keys. Check the complete change set before any
			// approval, decryption, snapshot, value write or draft discard.
			envScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}
			keyIDs := make([]string, 0, len(applies))
			for _, apply := range applies {
				keyIDs = append(keyIDs, apply.keyID)
			}
			ep, err := az.AuthorizePublishKeys(ctx, caller, envScope, keyIDs)
			if err != nil {
				return err
			}
			proofs[envID] = ep
		}

		// A stable environment order, so a multi-environment publish writes its
		// rows the same way every time.
		envs = envs[:0]
		for envID := range selection {
			envs = append(envs, envID)
		}
		slices.Sort(envs)

		// Restore drafts carry a one-shot impact-preview token. Validate it before
		// approvalGate can persist a request and return 202. A later merge names
		// the already-pinned request, so it deliberately does not replay the token.
		restoreSelected := false
		for _, applies := range selection {
			for _, apply := range applies {
				if apply.source == store.PendingSourceRestore {
					restoreSelected = true
				}
			}
		}
		if restoreSelected && request.ApprovalRequestID == "" {
			token, err := publishPreviewToken(ctx, r, proofs, s.Keyring, az, caller.Principal, scope, selection)
			if err != nil {
				return err
			}
			if request.PreviewToken == "" || subtle.ConstantTimeCompare([]byte(request.PreviewToken), []byte(token)) != 1 {
				return errStalePreviewDetail()
			}
		}

		// Secret-change approvals (#151): the live conjunct. Where a policy
		// covers the addressed environment this either stages a request (and
		// returns before any materialize), validates a merge, or admits a
		// bypass. A gated publish addresses one environment.
		approval, err := approvalGate(ctx, r, az, s.Auth, s.Keyring, caller, scope, request, loadedApproval, selection, closed, proofs, now)
		if err != nil {
			return err
		}
		if request.rotation != nil && (approval.refusal != nil || approval.created != nil) {
			return errRotationNotPublished
		}
		if approval.refusal != nil {
			// The gate committed an invalidation; commit the transaction so it
			// persists, then surface the refusal after the tx returns.
			publishRefusal = approval.refusal
			out = PublishResult{}
			return nil
		}
		if approval.created != nil {
			out = PublishResult{CreatedApprovalRequest: &ApprovalRequestSummary{
				ID: approval.created.ID, EnvironmentID: approval.created.EnvironmentID,
				PolicyID: approval.created.PolicyID, State: string(approval.created.State),
				ExpiresAt: approval.created.ExpiresAt,
			}}
			return nil
		}

		protectedEnvironments := make([]string, 0, len(envs))
		for _, envID := range envs {
			settings, err := az.EnvironmentReauthSettings(ctx, envID)
			if err != nil {
				return err
			}
			if !settings.Protected {
				continue
			}
			protectedEnvironments = append(protectedEnvironments, envID)
		}
		if skipsCeremony(caller) {
			confirmed := slices.Clone(request.ConfirmedProtectedEnvironments)
			slices.Sort(confirmed)
			if dup, ok := firstDuplicate(confirmed); ok {
				return invalidDetail("protected environment %q is confirmed more than once", dup)
			}
			for _, envID := range protectedEnvironments {
				if !slices.Contains(confirmed, envID) {
					return ProtectedDestinationRefusal(domain.EnvID(envID))
				}
			}
			if !slices.Equal(confirmed, protectedEnvironments) {
				return invalidDetail("protected-environment confirmation does not match the reviewed protected set")
			}
		} else if len(request.ConfirmedProtectedEnvironments) != 0 {
			return invalidDetail("human protected-environment confirmation is supplied by the bound ceremony")
		}
		for _, envID := range protectedEnvironments {
			// Emergency bypass already consumed a PurposeBypass decision over this
			// exact environment and key set in approvalBypassGate.
			if skipsCeremony(caller) || approval.bypass {
				continue
			}
			unit := make([]string, 0, len(selection[envID]))
			for _, apply := range selection[envID] {
				unit = append(unit, apply.keyID)
			}
			intent, err := NewPublishReauthIntent(envID, unit)
			if err != nil {
				return err
			}
			if err := requireCeremony(ctx, s.Auth, az, caller, intent); err != nil {
				return err
			}
		}

		for _, envID := range envs {
			envScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}
			ep := proofs[envID]
			applies := selection[envID]
			if err := checkFreshness(ctx, r, ep, applies, groupIndex); err != nil {
				return err
			}
			if s.PublishProbe != nil {
				s.PublishProbe.AfterBaselineRead(slices.Clone(versionIDs))
			}
			for i := range applies {
				if !applies[i].set {
					continue
				}
				plain, err := sealer.OpenField(pendingAAD(
					string(scope.Org), string(scope.Project), envID, applies[i].keyID, applies[i].versionID), applies[i].sealed)
				if err != nil {
					return fmt.Errorf("service: pending change %s: %w", applies[i].versionID, err)
				}
				// A draft staged before the trim was uniform may hold padding;
				// normalize here so validation, the snapshot and the live cell
				// (putCell) all see the same value.
				applies[i].value = schema.Normalize(string(plain))
			}
			published, err := materialize(ctx, r, ep, sealer, s.Keyring, envScope,
				caller.Principal, now, applies, s.storageLimit(), groupIndex, nil)
			if err != nil {
				return err
			}
			for _, apply := range applies {
				existed, err := r.Pending().Discard(ctx, ep, apply.versionID)
				if err != nil {
					return err
				}
				if !existed {
					return fmt.Errorf("%w: version %s vanished mid-publish", ErrStalePending, apply.versionID)
				}
				out.Published = append(out.Published, apply.versionID)
			}
			trigger := "values"
			for _, apply := range applies {
				if apply.source == store.PendingSourceRestore {
					trigger = "restore"
					break
				}
			}
			if err := recordPublish(ctx, r, ep, caller.Principal, envID, published, len(applies), trigger, now); err != nil {
				return err
			}
			out.Environments = append(out.Environments, published)
		}
		// Secret-change approvals (#151): a merge or bypass flips its request to
		// its terminal state and emits its event now that the revision has
		// materialized in this same transaction.
		if approval.resolveID != "" {
			var revision int64
			for _, env := range out.Environments {
				if env.EnvironmentID == approval.coveredEnv {
					revision = env.Revision
				}
			}
			if err := resolveApprovalAfterPublish(ctx, r, proofs[approval.coveredEnv], caller.Principal, approval, revision, now); err != nil {
				return err
			}
		}

		out.ClosedIn = closed
		slices.Sort(out.Published)
		if request.rotation != nil && request.rotation.commit != nil {
			return request.rotation.commit(ctx, r, az, caller, now, out)
		}
		return nil
	})
	if err != nil {
		return PublishResult{}, err
	}
	if publishRefusal != nil {
		return PublishResult{}, publishRefusal
	}
	// Post-commit, never inside: no external effect may escape before commit,
	// and an advisory about a publish that rolled back would be a claim clients
	// cannot correct.
	s.Advisory.published(scope, out.Environments)
	return out, nil
}

type previewTokenInput struct {
	PrincipalGeneration int64                     `json:"principal_generation"`
	Environments        []previewTokenEnvironment `json:"environments"`
}

type previewTokenEnvironment struct {
	EnvironmentID  string               `json:"environment_id"`
	BaseRevision   int64                `json:"base_revision"`
	SchemaRevision int64                `json:"schema_revision"`
	Protected      bool                 `json:"protected"`
	Changes        []previewTokenChange `json:"changes"`
}

type previewTokenChange struct {
	VersionID       string `json:"version_id"`
	KeyID           string `json:"key_id"`
	Set             bool   `json:"set"`
	StagedFrom      int64  `json:"staged_from"`
	StagedFromEntry string `json:"staged_from_entry"`
	Source          string `json:"source"`
}

func publishPreviewToken(ctx context.Context, r store.Repos, proofs map[string]authz.Proof,
	keyring *crypto.Keyring, az *authz.TxAuthorizer, principal domain.PrincipalID,
	scope domain.Scope, selection map[string][]pendingApply) (string, error) {
	generation, err := az.PrincipalGeneration(ctx, principal)
	if err != nil {
		return "", err
	}
	input := previewTokenInput{PrincipalGeneration: generation}
	envs := slices.Sorted(maps.Keys(selection))
	for _, envID := range envs {
		p := proofs[envID]
		base, err := currentRevision(ctx, r, p)
		if err != nil {
			return "", err
		}
		schemaRevision, err := r.Catalogue().SchemaRevision(ctx, p)
		if err != nil {
			return "", err
		}
		settings, err := az.EnvironmentReauthSettings(ctx, envID)
		if err != nil {
			return "", err
		}
		env := previewTokenEnvironment{
			EnvironmentID: envID, BaseRevision: base, SchemaRevision: schemaRevision,
			Protected: settings.Protected,
		}
		for _, apply := range selection[envID] {
			env.Changes = append(env.Changes, previewTokenChange{
				VersionID: apply.versionID, KeyID: apply.keyID, Set: apply.set,
				StagedFrom: apply.stagedFrom, StagedFromEntry: apply.stagedFromEntry,
				Source: string(apply.source),
			})
		}
		slices.SortFunc(env.Changes, func(a, b previewTokenChange) int { return strings.Compare(a.VersionID, b.VersionID) })
		input.Environments = append(input.Environments, env)
	}
	encoded, err := json.Marshal(input, jsonwire.Stable)
	if err != nil {
		return "", fmt.Errorf("service: encode publish preview: %w", err)
	}
	return keyring.PublishPreviewToken(string(scope.Org), string(scope.Project), string(scope.Env), encoded)
}

func buildImpactPreview(ctx context.Context, r store.Repos, p authz.Proof, sealer *crypto.ProjectSealer,
	keyring *crypto.Keyring, az *authz.TxAuthorizer, caller authz.Identity, scope domain.Scope,
	versionIDs []string) (ImpactPreview, error) {
	selected, byID, err := resolveVersions(ctx, r, p, caller.Principal, versionIDs)
	if err != nil {
		return ImpactPreview{}, err
	}
	groupIndex, err := loadGroupMembershipIndex(ctx, r.Catalogue(), p)
	if err != nil {
		return ImpactPreview{}, err
	}
	// Restore previews share publish's group closure. Check every member before
	// observing sibling drafts, even when only one key was restored.
	selection, _, err := selectVersions(ctx, r, p, caller.Principal, selected, byID, groupIndex, func(envID, keyID string) error {
		_, err := az.AuthorizeKey(ctx, caller, authz.OpRevisionRestore,
			domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}, authz.KeyByID(keyID))
		return err
	})
	if err != nil {
		return ImpactPreview{}, err
	}
	proofs := map[string]authz.Proof{string(scope.Env): p}
	token, err := publishPreviewToken(ctx, r, proofs, keyring, az, caller.Principal, scope, selection)
	if err != nil {
		return ImpactPreview{}, err
	}
	out := ImpactPreview{Token: token}
	for envID, applies := range selection {
		ep := proofs[envID]
		base, err := currentRevision(ctx, r, ep)
		if err != nil {
			return ImpactPreview{}, err
		}
		schemaRevision, err := r.Catalogue().SchemaRevision(ctx, ep)
		if err != nil {
			return ImpactPreview{}, err
		}
		entries, err := r.Values().List(ctx, ep)
		if err != nil {
			return ImpactPreview{}, err
		}
		entryByKey := make(map[string]store.ValueEntry, len(entries))
		for _, entry := range entries {
			entryByKey[entry.KeyID] = entry
		}
		envScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}
		canRead, err := az.CallerHolds(ctx, caller, authz.OpRevisionShow, envScope)
		if err != nil {
			return ImpactPreview{}, err
		}
		settings, err := az.EnvironmentReauthSettings(ctx, envID)
		if err != nil {
			return ImpactPreview{}, err
		}
		env := ImpactEnvironment{
			EnvironmentID: envID, BaseRevision: base, SchemaRevision: schemaRevision,
			Protected: settings.Protected,
		}
		for _, apply := range applies {
			key, ok := groupIndex.key(apply.keyID)
			if !ok {
				return ImpactPreview{}, fmt.Errorf("service: group index: key %s is not indexed", apply.keyID)
			}
			_, beforeSet := entryByKey[apply.keyID]
			status := "edited"
			switch {
			case apply.set && !beforeSet:
				status = "added"
			case !apply.set && beforeSet:
				status = "removed"
			case !apply.set:
				status = "not-edited"
			}
			secret := apply.secret || key.Classification == string(schema.Secret)
			change := ImpactChange{VersionID: apply.versionID, KeyID: key.ID, Name: key.Name,
				Classification: key.Classification, Operation: map[bool]string{true: string(store.PendingSet), false: string(store.PendingUnset)}[apply.set], Status: status}
			if secret {
				change.Classification = string(schema.Secret)
			} else if canRead {
				if before, ok := entryByKey[apply.keyID]; ok {
					value, err := openCell(sealer, before)
					if err != nil {
						return ImpactPreview{}, err
					}
					change.Before = &value
				}
				if apply.set {
					plain, err := sealer.OpenField(pendingAAD(string(scope.Org), string(scope.Project), envID, apply.keyID, apply.versionID), apply.sealed)
					if err != nil {
						return ImpactPreview{}, err
					}
					// Publish normalizes the draft when it opens it; show that value.
					value := schema.Normalize(string(plain))
					change.After = &value
				}
			}
			env.Changes = append(env.Changes, change)
		}
		slices.SortFunc(env.Changes, func(a, b ImpactChange) int { return strings.Compare(a.Name, b.Name) })
		out.Environments = append(out.Environments, env)
	}
	slices.SortFunc(out.Environments, func(a, b ImpactEnvironment) int { return strings.Compare(a.EnvironmentID, b.EnvironmentID) })
	return out, nil
}

// recordPublish writes the publish audit event. Every materialization goes
// through it -- a value publish, a schema fan-out, an environment creation --
// so there is one event shape for "this environment advanced to revision N"
// and `trigger` says which act produced it.
func recordPublish(ctx context.Context, r store.Repos, p authz.Proof, principal domain.PrincipalID,
	envID string, published PublishedEnvironment, selected int, trigger string, at time.Time) error {
	ev, err := domainEvent(ctx, audit.EventRevisionPublished, principal,
		audit.Object{Type: "environment", ID: envID}, audit.Payload{
			"revision":        published.Revision,
			"schema_revision": published.SchemaRevision,
			"changed_keys":    len(published.ChangedKeys),
			"pending_count":   selected,
			"trigger":         trigger,
		})
	if err != nil {
		return err
	}
	if err := r.Audit().InsertTenant(ctx, p, ev); err != nil {
		return err
	}
	jobs, err := r.Adapters().EnqueuePublished(ctx, p, at)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		requested, err := newAuditEvent(ctx, audit.EventAdapterSyncRequested, principal,
			audit.Object{Type: "adapter-target", ID: job.TargetID}, audit.OutcomeSuccess,
			job.JobID, audit.Payload{"trigger": "on-publish"})
		if err != nil {
			return err
		}
		requested.AuthorityID = job.AuthorityPrincipalID
		if err := r.Audit().InsertTenant(ctx, p, requested); err != nil {
			return err
		}
		if job.SupersededJobID == "" {
			continue
		}
		superseded, err := newAuditEvent(ctx, audit.EventAdapterSuperseded, principal,
			audit.Object{Type: "adapter-target", ID: job.TargetID}, audit.OutcomeSuccess,
			job.JobID, audit.Payload{"previous_job_id": job.SupersededJobID, "job_id": job.JobID})
		if err != nil {
			return err
		}
		superseded.AuthorityID = job.AuthorityPrincipalID
		if err := r.Audit().InsertTenant(ctx, p, superseded); err != nil {
			return err
		}
	}
	return nil
}

// republish re-materializes one environment from its CURRENT published state,
// with no drafts applied.
//
// Every path that writes published cells outside the draft pipeline ends here
// -- declare-into-environments, import, copy / bulk-apply, clone-at-creation,
// an environment's own creation, and a semantic schema change's fan-out. That is
// what makes "delivery reads only committed, valid snapshots" true of all of
// them rather than of the publish verb alone, and it is why validation and
// lineage have exactly one implementation.
//
// The `publish` authorization is evaluated here even where the caller's own
// operation already carried a `publish(destination)` conjunct: the ADR requires
// per-affected-environment publish authorization IMMEDIATELY BEFORE COMMIT, and
// a check performed earlier in the same transaction is not that.
func republish(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	sealer *crypto.ProjectSealer, kr *crypto.Keyring, scope domain.Scope,
	now time.Time, trigger string, groups *groupIndexPhase) (PublishedEnvironment, error) {
	return republishWithStorage(ctx, r, az, caller, sealer, kr, scope, now, trigger, groups, nil)
}

func republishWithStorage(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	sealer *crypto.ProjectSealer, kr *crypto.Keyring, scope domain.Scope,
	now time.Time, trigger string, groups *groupIndexPhase, storage *schemaPublishStorage) (PublishedEnvironment, error) {
	p, err := az.Authorize(ctx, caller, authz.OpValuePublish, scope)
	if err != nil {
		return PublishedEnvironment{}, err
	}
	return republishAuthorized(ctx, r, az, caller, sealer, kr, scope, now, trigger, groups, storage, p)
}

// refuseCoveredEnvironment returns ErrApprovalRequired when an approval policy
// covers env. Callers that ask for a ceremony check it first, so a covered
// environment refuses before prompting for one.
func refuseCoveredEnvironment(ctx context.Context, r store.Repos, p authz.Proof, env domain.EnvID) error {
	_, covered, err := r.Approvals().CoveringPolicy(ctx, p, string(env))
	if err != nil {
		return err
	}
	if covered {
		return errApprovalRequiredFor(env)
	}
	return nil
}

// republishAuthorized materializes after the changed-key authority has been
// checked in this transaction. Schema deletion uses a proof minted before the
// key and its selector rows disappear; no broader authority is substituted.
func republishAuthorized(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	sealer *crypto.ProjectSealer, kr *crypto.Keyring, scope domain.Scope,
	now time.Time, trigger string, groups *groupIndexPhase, storage *schemaPublishStorage, p authz.Proof) (PublishedEnvironment, error) {
	// Secret-change approvals (#151): the out-of-band value-change paths (copy,
	// bulk-apply, clone-onto-an-existing-env, import, supplied-value declare)
	// write cells and publish directly, sidestepping the draft→publish gate.
	// Where a policy covers the destination they are refused with
	// ErrApprovalRequired: a covered environment's changes must go through the
	// reviewed draft flow. The structural fan-outs (`environment-create`, the
	// schema key triggers, and the draft `values`/`restore` publishes that
	// already ran the gate) are exempt.
	if approvalGatedTrigger(trigger) {
		if err := refuseCoveredEnvironment(ctx, r, p, scope.Env); err != nil {
			return PublishedEnvironment{}, err
		}
	}
	groupIndex, err := groups.snapshot(ctx, r.Catalogue(), p)
	if err != nil {
		return PublishedEnvironment{}, err
	}
	// republish covers the non-draft payload-advancing paths (declare-into-env,
	// import, copy, clone, env creation, schema fan-out); each enforces the
	// production high-water — only the direct publish path is conformance-tunable.
	published, err := materialize(ctx, r, p, sealer, kr, scope, caller.Principal, now, nil, MaxProjectStorageBytes, groupIndex, storage)
	if err != nil {
		return PublishedEnvironment{}, err
	}
	if err := recordPublish(ctx, r, p, caller.Principal, string(scope.Env), published, 0, trigger, now); err != nil {
		return PublishedEnvironment{}, err
	}
	return published, nil
}

// fanOutSchemaPublishProofs materializes EVERY environment in the project.
//
// A semantic schema change -- a key created, renamed, deleted, reclassified,
// retyped, re-scoped by presence, or moved between groups -- does NOT narrow to
// a touched set the way a value publish does. The schema-model ADR's locked unit
// stands exactly: such a change validates, requires publish authorization on,
// and materializes a new snapshot for every environment in the project, even
// where no value and no verdict changes, because its PINNED SCHEMA REVISION
// changes and that is a pinned input.
//
// The change token is computed over the delivery manifest, so an environment
// whose delivered content did not move produces an unchanged token and fires no
// rollout: the new revision records that the validation guarantee moved,
// without disturbing anything.
//
// It also carries the authorization the schema-model ADR demands and #49 could not
// yet evaluate: `publish` on every affected environment, immediately before
// commit. A principal holding `definitions-edit` alone can no longer loosen
// production's validation, drop a presence protection or dissolve a key group
// without production authority.
// The environment list is read under the CALLER'S OWN project proof -- the one
// the schema mutation already minted -- rather than under a second operation:
// enumerating the project's environments is something `definitions-edit`
// already reaches, and a synthetic operation whose only job is to widen a
// store-op set is exactly the kind of registry row that stops meaning anything.
//
// The sealer arrives from OUTSIDE the transaction (prepareSchemaPublish) for the
// reason every sealing path in this package shares: resolving one mints the
// project data key on first use, and minting opens a write transaction that
// would wait forever on sqlite's single write connection for the transaction
// that asked for it.
//
// fanOutSchemaPublishProofs uses pre-mutation key-aware proofs only when a
// single-key schema operation supplied them. Bulk schema operations retain
// their whole-environment authorization. Missing supplied proofs fail closed.
func fanOutSchemaPublishProofs(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	p authz.Proof, sealer *crypto.ProjectSealer, kr *crypto.Keyring, scope domain.Scope,
	now time.Time, trigger string, supplied map[string]authz.Proof) ([]PublishedEnvironment, error) {
	environments, err := r.Environments().List(ctx, p)
	if err != nil {
		return nil, err
	}
	out := make([]PublishedEnvironment, 0, len(environments))
	groupPhase := &groupIndexPhase{}
	// This phase changes only snapshot payloads. Account within this attempt,
	// after the schema mutation, and discard the total on rollback or retry.
	storage := &schemaPublishStorage{limit: MaxProjectStorageBytes}
	for _, env := range environments {
		envScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(env.ID)}
		var published PublishedEnvironment
		var err error
		if supplied != nil {
			ep, ok := supplied[env.ID]
			if !ok {
				return nil, domain.ErrNotFound
			}
			published, err = republishAuthorized(ctx, r, az, caller, sealer, kr, envScope, now, trigger, groupPhase, storage, ep)
		} else {
			published, err = republishWithStorage(ctx, r, az, caller, sealer, kr, envScope, now, trigger, groupPhase, storage)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, published)
	}
	return out, nil
}

// selectVersions resolves the named version ids against the caller's own live
// working state and runs key-group closure. It returns the per-environment
// apply set (material still sealed) and the version ids closure pulled in.
func resolveVersions(ctx context.Context, r store.Repos, p authz.Proof,
	principal domain.PrincipalID, versionIDs []string) (map[string]store.PendingChange, map[string]store.PendingChange, error) {
	mine, err := r.Pending().ListForOwner(ctx, p, string(principal))
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]store.PendingChange, len(mine))
	for _, change := range mine {
		byID[change.ID] = change
	}

	selected := make(map[string]store.PendingChange, len(versionIDs))
	for _, id := range versionIDs {
		change, ok := byID[id]
		if !ok {
			// Superseded, already published, discarded with its key, or simply
			// somebody else's. All four are the same answer: this publisher has
			// no live version by that id. Distinguishing them would either leak
			// another principal's draft or silently publish something the
			// caller never previewed.
			return nil, nil, fmt.Errorf("%w: no live pending change %q is owned by this principal",
				ErrStalePending, id)
		}
		selected[id] = change
	}
	return selected, byID, nil
}

func selectVersions(ctx context.Context, r store.Repos, p authz.Proof,
	principal domain.PrincipalID, selected, byID map[string]store.PendingChange, groups *groupIndex, guards ...func(string, string) error) (map[string][]pendingApply, []string, error) {
	markers, err := r.Pending().ListMarkers(ctx, p)
	if err != nil {
		return nil, nil, err
	}

	// KEY-GROUP CLOSURE over (group, environment) pairs, to a fixed point.
	//
	// Selecting a change to any member pulls the owner's changes to the other
	// members of the same group IN THE SAME ENVIRONMENT into the publish.
	// Groups couple entries, and a pending change targets a specific
	// (key, environment), so each environment closes independently.
	//
	// A member with no pending change from anyone is NOT an error: the
	// guarantee is that a publisher cannot publish a SUBSET of the pending
	// changes to a group, not that every member must be touched every time.
	var closed []string
	for grew := true; grew; {
		grew = false
		for _, change := range sortedChanges(selected) {
			key, ok := groups.key(change.KeyID)
			if !ok {
				return nil, nil, fmt.Errorf("%w: pending change %s names key %s, which is no longer declared",
					ErrStalePending, change.ID, change.KeyID)
			}
			if key.GroupID == "" {
				continue
			}
			for _, member := range groups.members(key.GroupID) {
				// A linked group is the atomic publish unit. Check every member before
				// inspecting another owner's presence or returning a named conflict.
				// Requiring the complete group's authority also avoids revealing draft
				// existence by comparing success to refusal outside the selector.
				for _, guard := range guards {
					if err := guard(change.EnvironmentID, member.ID); err != nil {
						return nil, nil, err
					}
				}
				for _, marker := range markers {
					if marker.KeyID != member.ID || marker.EnvironmentID != change.EnvironmentID {
						continue
					}
					if marker.OwnerID != string(principal) {
						// Never silently split, and never a cross-user hand-off:
						// v1 has no mechanism to publish another principal's
						// staged edit, so a group whose pending members span two
						// owners is refused by name.
						return nil, nil, invalidDetail(
							"key group %s couples key %q, whose pending change in environment %s is owned by another principal: publish is refused rather than split",
							key.GroupID, member.Name, change.EnvironmentID)
					}
					if _, already := selected[marker.ID]; already {
						continue
					}
					pull, ok := byID[marker.ID]
					if !ok {
						return nil, nil, fmt.Errorf("%w: group member version %s is no longer live",
							ErrStalePending, marker.ID)
					}
					selected[marker.ID] = pull
					closed = append(closed, marker.ID)
					grew = true
				}
			}
		}
	}

	out := map[string][]pendingApply{}
	for _, change := range sortedChanges(selected) {
		out[change.EnvironmentID] = append(out[change.EnvironmentID], pendingApply{
			versionID:       change.ID,
			keyID:           change.KeyID,
			set:             change.Operation == store.PendingSet,
			sealed:          change.Ciphertext,
			stagedFrom:      change.StagedFromRevision,
			stagedFromEntry: change.StagedFromEntry,
			source:          change.Source,
			secret:          change.Secret,
			materialSecret:  change.MaterialSecret,
		})
	}
	slices.Sort(closed)
	return out, closed, nil
}

// sortedChanges iterates a selection deterministically. Map order would make
// the closure's refusal message depend on Go's hash seed, and a refusal that
// names a different key on every run is not a refusal an operator can act on.
func sortedChanges(selected map[string]store.PendingChange) []store.PendingChange {
	out := make([]store.PendingChange, 0, len(selected))
	for _, change := range selected {
		out = append(out, change)
	}
	slices.SortFunc(out, func(a, b store.PendingChange) int {
		if a.EnvironmentID != b.EnvironmentID {
			if a.EnvironmentID < b.EnvironmentID {
				return -1
			}
			return 1
		}
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	return out
}

// checkFreshness is the optimistic check, PER SELECTED ENTRY: the published
// cell each named version targets must still be the one it was staged against.
//
// Per entry rather than per environment, because that is what the ADR states
// and because the environment-wide reading is unusable -- publishing one key
// would invalidate every outstanding draft in that environment, including
// drafts to keys nothing touched.
//
// The superseded half of the rule needs no code here: a superseded version is
// collected the moment its successor is staged, so it has no id left to name
// and the selection lookup already refused it.
func checkFreshness(ctx context.Context, r store.Repos, p authz.Proof, applies []pendingApply, groups *groupIndex) error {
	entries, err := r.Values().List(ctx, p)
	if err != nil {
		return err
	}
	published := make(map[string]string, len(entries))
	for _, entry := range entries {
		published[entry.KeyID] = entry.ID
	}
	for _, apply := range applies {
		if published[apply.keyID] == apply.stagedFromEntry {
			continue
		}
		key, ok := groups.key(apply.keyID)
		if !ok {
			return fmt.Errorf("%w: version %s names key %s, which is no longer declared",
				ErrStalePending, apply.versionID, apply.keyID)
		}
		return fmt.Errorf("%w: version %s targets key %q, whose published value has changed since the draft was staged at revision %d: restage the edit against the current state",
			ErrStalePending, apply.versionID, key.Name, apply.stagedFrom)
	}
	return nil
}

// currentRevision reads the proof's environment's published revision number,
// 0 when it has never been materialized.
func currentRevision(ctx context.Context, r store.Repos, p authz.Proof) (int64, error) {
	latest, err := r.Snapshots().Latest(ctx, p)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return latest.Revision, nil
}

// materialize is THE publish primitive: it computes one environment's resolved
// state, validates it at the current schema revision, writes the published
// cells, and allocates the immutable snapshot and revision that delivery reads.
//
// Every path that advances an environment goes through it -- a value publish,
// import, a semantic schema publish's fan-out, and an environment's own creation -- so
// there is exactly one implementation of "what does this environment deliver,
// and is that legal".
func materialize(ctx context.Context, r store.Repos, p authz.Proof, sealer *crypto.ProjectSealer,
	kr *crypto.Keyring, scope domain.Scope, publisher domain.PrincipalID, now time.Time,
	applies []pendingApply, storageLimit int64, groups *groupIndex, storage *schemaPublishStorage) (PublishedEnvironment, error) {
	for _, apply := range applies {
		if !authz.PublishKeyAllowed(p, apply.keyID) {
			return PublishedEnvironment{}, domain.ErrNotFound
		}
	}
	if storage != nil && len(applies) != 0 {
		return PublishedEnvironment{}, errors.New("service: schema storage accounting cannot apply value changes")
	}
	resolved, err := resolvePublish(ctx, r, p, sealer, scope, applies, storageLimit, groups, storage, nil)
	if err != nil {
		return PublishedEnvironment{}, err
	}
	schemaRevision, cells, applyByKey, contractJSON := resolved.schemaRevision, resolved.cells, resolved.applyByKey, resolved.contractJSON

	// Only now do the published cells move. Validation ran on the resolved
	// state first so an abort leaves the transaction with nothing to undo
	// beyond what the engine rolls back anyway.
	for i := range cells {
		apply, ok := applyByKey[cells[i].key.ID]
		if !ok {
			continue
		}
		// The per-key delivery events are emitted HERE, because this is where
		// delivery actually starts and stops now. They are emitted only for
		// cells a PENDING APPLY moved -- material the publisher supplied -- so
		// a schema fan-out, which moves no content, emits none, and copy/clone
		// keep emitting their own disclosure.value_copied instead.
		event := audit.EventValueSet
		if !apply.set {
			if _, err := r.Values().Clear(ctx, p, cells[i].key.ID); err != nil {
				return PublishedEnvironment{}, err
			}
			event = audit.EventValueCleared
		} else {
			id, err := putCell(ctx, r, p, sealer, scope, cells[i].key, publisher, cells[i].value, now)
			if err != nil {
				return PublishedEnvironment{}, err
			}
			cells[i].entryID = id
			cells[i].materialSecret = apply.materialSecret
		}
		ev, err := domainEvent(ctx, event, publisher,
			audit.Object{Type: "key", ID: cells[i].key.ID}, audit.Payload{
				"key_id":         cells[i].key.ID,
				"name":           audit.SanitizeFreeText(cells[i].key.Name),
				"classification": cells[i].key.Classification,
			})
		if err != nil {
			return PublishedEnvironment{}, err
		}
		if err := r.Audit().InsertTenant(ctx, p, ev); err != nil {
			return PublishedEnvironment{}, err
		}
	}

	previous, changes, err := lineage(ctx, r, p, scope, cells)
	if err != nil {
		return PublishedEnvironment{}, err
	}

	revision := previous + 1
	snapshotID, err := newID("snp")
	if err != nil {
		return PublishedEnvironment{}, err
	}
	if err := r.Snapshots().Insert(ctx, p, store.NewSnapshot{
		ID: snapshotID, Revision: revision, SchemaRevision: schemaRevision, ParameterContract: string(contractJSON),
		PublishedBy: string(publisher), PublishedAt: now, PayloadBytes: snapshotPayloadBytes(sealer, cells, contractJSON),
	}); err != nil {
		return PublishedEnvironment{}, err
	}

	if storage != nil && string(contractJSON) != "{}" {
		storage.total += int64(len(contractJSON))
	}

	// Writer fence (invariant 7): one assert before the snapshot-entry loop —
	// the sealer's DEK version is constant across it, and the fence's row lock is
	// held to this transaction's commit, covering every InsertEntry below. Refuse
	// the whole publish if a rotate-dek retired the version mid-flight.
	if len(cells) > 0 {
		if err := fenceProject(ctx, r, p, sealer, scope); err != nil {
			return PublishedEnvironment{}, err
		}
	}
	rows := make([]delivery.Row, 0, len(cells))
	for _, cell := range cells {
		if !cell.set {
			continue
		}
		entryID, err := newID("sne")
		if err != nil {
			return PublishedEnvironment{}, err
		}
		sealed, err := sealer.SealField(snapshotAAD(
			string(scope.Org), string(scope.Project), string(scope.Env), cell.key.ID, snapshotID, entryID), []byte(cell.value))
		if err != nil {
			return PublishedEnvironment{}, err
		}
		if err := r.Snapshots().InsertEntry(ctx, p, store.NewSnapshotEntry{
			ID: entryID, SnapshotID: snapshotID, KeyID: cell.key.ID,
			KeyName: cell.key.Name, Classification: cell.key.Classification,
			Ciphertext: sealed, ValueEntryID: cell.entryID,
		}); err != nil {
			return PublishedEnvironment{}, err
		}
		if storage != nil {
			storage.total += int64(len(sealed))
		}
		// The occurrence record is idempotent on the value-entry id, so a
		// publish never reads the environment's lifetime occurrence history
		// to decide whether to write it.
		if cell.key.Classification == string(schema.Secret) || cell.materialSecret {
			if err := r.Snapshots().RecordSecretValueOccurrence(ctx, p, cell.entryID); err != nil {
				return PublishedEnvironment{}, err
			}
		}
		rows = append(rows, delivery.Row{
			Key: cell.key.Name, Classification: cell.key.Classification,
			Occurrence: cell.entryID, Value: cell.value,
		})
	}

	for _, change := range changes {
		if err := r.Snapshots().InsertChange(ctx, p, revision,
			change.KeyID, change.Name, store.RevisionChange(change.Change)); err != nil {
			return PublishedEnvironment{}, err
		}
	}

	token, err := kr.ChangeToken(string(scope.Org), string(scope.Project), string(scope.Env),
		delivery.Manifest(rows))
	if err != nil {
		return PublishedEnvironment{}, err
	}
	return PublishedEnvironment{
		EnvironmentID: string(scope.Env), Revision: revision, ChangeToken: token,
		SchemaRevision: schemaRevision, ChangedKeys: changes,
	}, nil
}

// resolvedPublish is one environment's validated resolved state.
type resolvedPublish struct {
	schemaRevision int64
	cells          []resolvedCell
	applyByKey     map[string]pendingApply
	contractJSON   []byte
}

// resolvePublish computes one environment's resolved state, the published
// cells overridden by applies, and runs every publish validation on it. It
// writes nothing, so a multi-destination path can check each destination
// before committing any. A non-nil projected judges the storage high-water on
// the running total after the selection replaces its cells and publishes its
// snapshot (new ciphertext minus replaced, plus the snapshot's), added to what
// earlier destinations of the same request already carry, for a caller whose authoritative check runs again once the values are
// written. resolvePublish adds this selection's net change to *projected.
func resolvePublish(ctx context.Context, r store.Repos, p authz.Proof, sealer *crypto.ProjectSealer, scope domain.Scope,
	applies []pendingApply, storageLimit int64, groups *groupIndex, storage *schemaPublishStorage, projected *int64) (resolvedPublish, error) {
	keys := groups.catalogueKeys()
	schemaRevision, err := r.Catalogue().SchemaRevision(ctx, p)
	if err != nil {
		return resolvedPublish{}, err
	}
	entries, err := r.Values().List(ctx, p)
	if err != nil {
		return resolvedPublish{}, err
	}
	entryByKey := make(map[string]store.ValueEntry, len(entries))
	for _, entry := range entries {
		entryByKey[entry.KeyID] = entry
	}
	applyByKey := make(map[string]pendingApply, len(applies))
	for _, apply := range applies {
		applyByKey[apply.keyID] = apply
	}

	// The resolved state: published cells, overridden by the selection only.
	cells := make([]resolvedCell, 0, len(keys))
	var delta int64 // projected only: the selection's net payload change, new live ciphertext minus replaced, plus the publication's snapshot entries and parameter contract (added below)
	for _, key := range keys {
		cell := resolvedCell{key: key}
		apply, replaced := applyByKey[key.ID]
		if entry, ok := entryByKey[key.ID]; ok {
			cell.set, cell.entryID = true, entry.ID
			if replaced && projected != nil {
				delta -= int64(len(entry.Ciphertext))
			}
			// A cell the selection replaces is never opened, so an unreadable
			// one can still be overwritten.
			if !replaced {
				plain, err := openCell(sealer, entry)
				if err != nil {
					return resolvedPublish{}, err
				}
				cell.value = plain
			}
		}
		if replaced {
			if projected != nil && apply.set {
				delta += int64(sealer.SealedValueSize(len(schema.Normalize(apply.value))))
			}
			cell.set, cell.value = apply.set, apply.value
			if !apply.set {
				cell.entryID = ""
			}
		}
		cells = append(cells, cell)
	}

	declarations, err := environmentParameters(ctx, r.Environments(), p)
	if err != nil {
		return resolvedPublish{}, err
	}
	contract := parameters.Contract{Declarations: declarations, Schemas: map[string]string{}}
	if len(declarations) > 0 {
		contract.Version = 1
	}
	for _, cell := range cells {
		if len(declarations) == 0 || !cell.set || cell.key.Classification != string(schema.Config) {
			continue
		}
		if err := parameters.CheckReferences(cell.value, declarations); err != nil {
			return resolvedPublish{}, invalidDetail("key %q: %s", cell.key.Name, err)
		}
		refs, err := parameters.References(cell.value)
		if err != nil {
			return resolvedPublish{}, err
		}
		if len(refs) > 0 || strings.Contains(cell.value, "$${") {
			contract.Schemas[cell.key.Name] = cell.key.Declaration
		}
	}
	contractJSON, err := json.Marshal(contract, jsonwire.Stable)
	if err != nil {
		return resolvedPublish{}, err
	}
	if len(contractJSON) > parameters.MaxContractBytes {
		return resolvedPublish{}, invalidDetail("environment parameter contract exceeds %d bytes", parameters.MaxContractBytes)
	}
	if err := groups.validateResolvedPublish(cells, string(scope.Env), contract.Declarations); err != nil {
		return resolvedPublish{}, err
	}
	if err := validateSelfConfigCells(p, cells); err != nil {
		return resolvedPublish{}, err
	}

	// Refused BY NAME at publish, never discovered at delivery: a resolved
	// environment that would render a target larger than a Kubernetes Secret can
	// hold cannot be committed (ops-spec § 8 per-target render cap).
	if err := checkRenderTotal(cells, string(scope.Env)); err != nil {
		return resolvedPublish{}, err
	}

	// Per-project storage high-water (ops-spec § 8 / § 141): a project already
	// holding MaxProjectStorageBytes of stored payload refuses new publishes,
	// naming what holds the space. Every publish path validates here, before
	// this env's bytes move, so a project over the water cannot grow further. The read is project-scoped, so
	// it sees a multi-environment publish's earlier envs already committed in this
	// transaction.
	if storage == nil {
		// A projected selection is judged on the running projected total.
		carried := int64(0)
		if projected != nil {
			// The publication this selection ends in stores one snapshot entry per
			// set cell, so the project grows by that too; counting it keeps a
			// project at the water from growing past it.
			delta += snapshotPayloadBytes(sealer, cells, contractJSON)
			*projected += delta
			carried = *projected
		}
		if err := checkProjectStorage(ctx, r, p, storageLimit, carried); err != nil {
			return resolvedPublish{}, err
		}
	} else if err := storage.check(ctx, r, p, scope); err != nil {
		return resolvedPublish{}, err
	}
	return resolvedPublish{schemaRevision: schemaRevision, cells: cells, applyByKey: applyByKey, contractJSON: contractJSON}, nil
}

// snapshotPayloadBytes sizes the payload a snapshot of cells stores: one entry
// per set cell, and the parameter contract unless it is the empty one. The
// snapshot seals cell.value as it is, unlike the live cell, which is trimmed.
func snapshotPayloadBytes(sealer *crypto.ProjectSealer, cells []resolvedCell, contractJSON []byte) int64 {
	total := int64(0)
	for _, cell := range cells {
		if cell.set {
			total += int64(sealer.SealedValueSize(len(cell.value)))
		}
	}
	if string(contractJSON) != "{}" {
		total += int64(len(contractJSON))
	}
	return total
}

// MaxRenderBytesPerTarget is the ops-spec § 8 per-target render cap: the total
// delivered bytes for one environment must not exceed the Kubernetes Secret
// validation limit (1 MiB). A single value is bounded well under it
// (schema.MaxValueBytes), but even the default project key cap times that is far
// above it, so the sum is a genuine reachable bound — refused at publish, where
// the target is not yet committed, rather than at delivery, where it is.
const MaxRenderBytesPerTarget = 1 << 20

// MaxProjectStorageBytes is the ops-spec § 8 / § 141 per-project storage
// high-water: a project holding this much stored payload (value cells plus
// published snapshot entries, ciphertext bytes) refuses NEW publishes. Pinned,
// cross-checked against the ops-spec value by the bound registry.
const MaxProjectStorageBytes = 4 << 30 // 4 GiB

// ProjectStorageWarnBytes is the ops-spec § 8 / § 141 warn threshold: at this
// much stored payload the operator surfaces (doctor, metric, UI banner) warn,
// well before the hard refusal at MaxProjectStorageBytes.
const ProjectStorageWarnBytes = 1 << 30 // 1 GiB

// schemaPublishStorage belongs to one transaction's schema fan-out, where
// live value cells cannot change between environments. Only successfully
// inserted snapshot ciphertext contributes additional payload bytes. Keeping
// this exact total avoids reading the project's totals for each environment.
type schemaPublishStorage struct {
	limit, total int64
	loaded       bool
	org          domain.OrgID
	project      domain.ProjectID
}

func (s *schemaPublishStorage) check(ctx context.Context, r store.Repos, p authz.Proof, scope domain.Scope) error {
	if s.loaded && (s.org != scope.Org || s.project != scope.Project) {
		return errors.New("service: schema storage accounting belongs to another project")
	}
	if !s.loaded {
		values, err := r.Values().PayloadBytesForProject(ctx, p)
		if err != nil {
			return err
		}
		snapshots, err := r.Snapshots().PayloadBytesForProject(ctx, p)
		if err != nil {
			return err
		}
		s.total = values + snapshots
		s.org, s.project, s.loaded = scope.Org, scope.Project, true
	}
	return checkStorageTotal(s.total, s.limit)
}

// checkProjectStorage refuses a publish into a project already at the storage
// high-water. It adds the project's two stored totals (live value cells and
// snapshot payload) under the publish proof's project chain and, at or
// over the limit, refuses by name — pointing the operator at the retention and
// pin settings that hold the space, since dropping either is how the space comes
// back. change is the net payload the publish (and, for a multi-destination
// caller, the destinations before it) will add, so the projected total is what
// is compared with the water.
func checkProjectStorage(ctx context.Context, r store.Repos, p authz.Proof, limit, change int64) error {
	values, err := r.Values().PayloadBytesForProject(ctx, p)
	if err != nil {
		return err
	}
	snapshots, err := r.Snapshots().PayloadBytesForProject(ctx, p)
	if err != nil {
		return err
	}
	return checkStorageTotal(values+snapshots+change, limit)
}

func checkStorageTotal(total, limit int64) error {
	if total >= limit {
		return fmt.Errorf("%w: project holds %d bytes of stored payload, at the %d-byte storage high-water; lower the project's retention window or release pinned revisions to reclaim space",
			domain.ErrLimitExceeded, total, limit)
	}
	return nil
}

// checkRenderTotal refuses a publish whose resolved environment would render a
// delivery target larger than a Kubernetes Secret can hold. Kubernetes'
// ValidateSecret charges the sum of the data VALUE bytes (not the key names)
// against MaxSecretSize, so that is exactly what is summed — matching the
// grounding limit avoids refusing a target Kubernetes would accept.
func checkRenderTotal(cells []resolvedCell, envID string) error {
	total := 0
	for _, cell := range cells {
		if !cell.set {
			continue
		}
		total += len(cell.value)
		if total > MaxRenderBytesPerTarget {
			return fmt.Errorf("%w: environment %s renders more than the %d-byte per-target limit",
				domain.ErrLimitExceeded, envID, MaxRenderBytesPerTarget)
		}
	}
	return nil
}

// lineage reads the previous snapshot and diffs it against the state about to
// be published, returning the previous revision number and the changed-key
// rows. The diff is over (key name, pinned value-entry id) -- METADATA, never
// plaintext. The pinned id moves on every real write (a cell is
// delete-then-insert), so a publish that wrote a cell records `edited` even
// when the bytes it wrote equal the bytes that were there: lineage is
// write-presence, and per the revision-model ADR write-presence must carry no
// information about the plaintext. A value diff here would hand any
// edit+publish holder a guessing oracle -- stage a guess, publish it, read
// "no lineage row" as `unchanged` -- which is exactly the oracle the ADR
// closes on the diff surface. A rename still records `edited`, and a schema
// publish that moves no content still produces no lineage rows at all: the
// new revision records that the validation guarantee moved, without claiming
// anything changed.
func lineage(ctx context.Context, r store.Repos, p authz.Proof,
	scope domain.Scope, cells []resolvedCell) (int64, []ChangedKey, error) {
	type materialized struct{ name, valueEntryID string }
	previousRevision := int64(0)
	before := map[string]materialized{}

	latest, err := r.Snapshots().Latest(ctx, p)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return 0, nil, err
	default:
		previousRevision = latest.Revision
		entries, err := r.Snapshots().Entries(ctx, p, latest)
		if err != nil {
			return 0, nil, err
		}
		for _, entry := range entries {
			before[entry.KeyID] = materialized{name: entry.KeyName, valueEntryID: entry.ValueEntryID}
		}
	}

	var changes []ChangedKey
	seen := map[string]bool{}
	for _, cell := range cells {
		if !cell.set {
			continue
		}
		seen[cell.key.ID] = true
		prior, existed := before[cell.key.ID]
		switch {
		case !existed:
			changes = append(changes, ChangedKey{KeyID: cell.key.ID, Name: cell.key.Name, Change: string(store.RevisionChangeAdded)})
		case prior.name != cell.key.Name || prior.valueEntryID != cell.entryID:
			changes = append(changes, ChangedKey{KeyID: cell.key.ID, Name: cell.key.Name, Change: string(store.RevisionChangeEdited)})
		}
	}
	for keyID, prior := range before {
		if !seen[keyID] {
			changes = append(changes, ChangedKey{KeyID: keyID, Name: prior.name, Change: string(store.RevisionChangeRemoved)})
		}
	}
	slices.SortFunc(changes, func(a, b ChangedKey) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	return previousRevision, changes, nil
}

// putCell seals one published value and writes it, returning the row id it
// minted -- which is the snapshot's pinned value-entry revision.
func putCell(ctx context.Context, r store.Repos, p authz.Proof, sealer *crypto.ProjectSealer,
	scope domain.Scope, key store.CatalogueKey, principal domain.PrincipalID,
	value string, now time.Time) (string, error) {
	id, err := newID("val")
	if err != nil {
		return "", err
	}
	entry := store.ValueEntry{
		ID: id, OrgID: string(scope.Org), ProjectID: string(scope.Project),
		EnvironmentID: string(scope.Env), KeyID: key.ID,
	}
	sealed, err := sealer.SealValue(valueAAD(entry), []byte(schema.Normalize(value)))
	if err != nil {
		return "", err
	}
	// Writer fence (invariant 7): refuse a published cell sealed under a DEK
	// version a concurrent rotate-dek retired.
	if err := fenceProject(ctx, r, p, sealer, scope); err != nil {
		return "", err
	}
	return id, r.Values().Put(ctx, p, store.NewValueEntry{
		ID: id, KeyID: key.ID, Ciphertext: sealed,
		UpdatedAt: store.CanonTime(now), UpdatedBy: string(principal),
	})
}

// snapshotAAD and pendingAAD bind a ciphertext to exactly one owner coordinate
// in one project. Environment and key prevent same-row metadata relocation;
// snapshot id additionally prevents moving an entry between snapshots.
func snapshotAAD(orgID, projectID, environmentID, keyID, snapshotID, rowID string) crypto.ProjectFieldAAD {
	return crypto.ProjectFieldAAD{
		OrgID: orgID, ProjectID: projectID,
		OwnerTable: snapshotTable, OwnerRowID: rowID, FieldTag: snapshotFieldTag,
		EnvironmentID: environmentID, KeyID: keyID, SnapshotID: snapshotID,
	}
}

func pendingAAD(orgID, projectID, environmentID, keyID, rowID string) crypto.ProjectFieldAAD {
	return crypto.ProjectFieldAAD{
		OrgID: orgID, ProjectID: projectID,
		OwnerTable: pendingTable, OwnerRowID: rowID, FieldTag: pendingFieldTag,
		EnvironmentID: environmentID, KeyID: keyID,
	}
}
