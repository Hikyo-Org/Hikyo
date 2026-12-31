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
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/parameters"
	"github.com/Hikyo-Org/hikyo/internal/scanning"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// The flat value model (#50, flat-model ADR + encryption-model ADR + the locked
// permission-model formula table).
//
// A Value attaches to a `(key, environment)`. There are no other layers, so
// RESOLUTION IS A LOOKUP: a key in an environment is that environment's `set`
// entry, or it is unresolved. Nothing is inherited, nothing defaults, and
// there is no third presence state — `masked` was deleted with the graph it
// existed to explain, and it has no representation in this file, the store,
// the API or the CLI.
//
// The ergonomics inheritance used to provide are three EXPLICIT operations,
// each independent and each producing values with no ongoing relationship to
// their source:
//
//   - Declare-into-environments (Declare) — the caller SUPPLIES one plaintext
//     and it lands in several environments at once.
//   - Copy-to / bulk-apply (Copy) — the server duplicates STORED material into
//     chosen destinations. One key or many, one destination or many; the ADR's
//     "copy-to" and "bulk apply" are the same operation over different sized
//     inputs, so they are one method.
//   - Clone-at-creation (Environments.Clone) — the same duplication, with the
//     destination being an environment that does not exist yet.
//
// The difference that MATTERS is not how many cells move: it is whether the
// actor supplied the plaintext. Supplied material needs no `reveal` (they
// already have it — they typed it). Server-side duplication is "authorized
// duplication, never supply" and carries the locked formula in full:
// `reveal(source)` ∧ `reveal(destination)` ∧ `publish(destination)`.

// valueFieldTag is the AAD's field tag for the value column. One column, one
// tag; a second sealed column on this row would take its own.
const valueFieldTag = "value"

// MaxPendingPerProject is the ops-spec § 8 loud cap on pending versions per
// project. Per-user working state is separately UNIQUE per (user, project,
// env, key) by the pending_changes constraint; this bounds the project-wide
// total so a script cannot flood the draft space.
const MaxPendingPerProject = 100

// The copy-operation labels for the audit trail: which ergonomic operation a
// duplication was. The three share one authorization story and must still be
// distinguishable in the record. They are plain strings — the audit payload's
// `operation` field is an open string, so a named type would buy only a
// conversion at every use.
const (
	copyOpCopy      = "copy"
	copyOpBulkApply = "bulk-apply"
	copyOpClone     = "clone"
)

// Values owns the value surface. Every method addresses an environment or the
// project that holds several of them.
//
// The Keyring is here rather than in the store because the store never sees
// plaintext: this layer seals before writing and opens after reading, and the
// AAD it builds names exactly the row the ciphertext is allowed to live on.
type Values struct {
	DB      *store.DB
	Keyring *crypto.Keyring
	// Advisory receives the metadata-only staging events, AFTER commit. Nil
	// disables the channel; correctness never depends on delivery.
	Advisory *Advisory
	// Auth supplies the reveal guard (#58): every route in the formula table
	// that carries a `reveal` conjunct consumes this session's reauthentication
	// window over the environment it discloses in, for exactly the keys it
	// discloses. Nil is a wiring fault and refuses every disclosure loudly
	// (ErrNoCeremonySeam) rather than disclosing without a ceremony.
	Auth *Auth
	// Scan is the secret-scanning ruleset (#74). The Surface-1 config-value
	// ingresses (stage/declare/copy/clone/import) run it after authorization and
	// ride any findings on the response. Nil disables the scan (pre-#74 tests); a
	// booted server always wires it.
	Scan *scanning.Ruleset
	// Budget applies the §179 fail-closed default (60/min·principal, 8/org) to
	// the bulk value fan-outs with no named category — Import, Copy and Discard. Nil
	// disables it.
	Budget *Budget
	// ProjectStorageHighWater tightens the storage high-water Copy's preflight
	// checks, as Revisions.ProjectStorageHighWater does for publish; zero means
	// MaxProjectStorageBytes.
	ProjectStorageHighWater int64
	// CopyDeadline bounds one whole Copy, preflight and every destination
	// write, while it holds its org admission slot; zero means
	// DefaultCopyDeadline.
	CopyDeadline time.Duration
	// CopyProbe is a conformance seam: Copy calls it with the context it hands
	// to the preflight and to each destination write, just before that
	// transaction. Production leaves it nil; it decides no behavior.
	CopyProbe func(ctx context.Context)
}

// DefaultCopyDeadline is the total time one Copy may run. Each transaction
// still has its own, shorter bound; this one caps their sum.
const DefaultCopyDeadline = 2 * time.Minute

// ValueCell is one `(key, environment)` cell as reported to a reader.
//
// Presence is the single boolean `Set`. That is the whole presence model —
// there is no mode, no enum with a third member, and no "masked" anything. A
// cell that is not `Set` carries no value from any source, which is what "no
// fallback source exists" means once inheritance is gone.
//
// Value carries plaintext ONLY where the reader was authorized to see it:
// `config` under `read`, `secret` under `read ∧ reveal`. Revealed says which
// happened, so a caller can tell "" (an empty value the operator set) from ""
// (a secret they may not read) without guessing.
type ValueCell struct {
	KeyID          string
	Name           string
	Classification string
	Set            bool
	Value          string
	Revealed       bool
	UpdatedAt      time.Time
	UpdatedBy      string
	// UpdatedByName is the writer's display name, resolved only for a cell the
	// caller already reads. Empty when unresolved.
	UpdatedByName string
	// CanEdit and CanEditDeclaration say what the caller may do to this key
	// here: a display affordance, meaningful only when Affordances is set, which
	// is the human listing. Plain values, so equal listings compare equal.
	Affordances        bool
	CanEdit            bool
	CanEditDeclaration bool
	folderPath         string
	// Deprecated is the key's catalogue flag, for a client to warn on.
	Deprecated bool
}

// DiffRow is one key's two-sided comparison. Same disclosure rules as
// ValueCell, applied per side: without the reveal gate a `secret` row reports
// write-presence only, and Equal is left unanswered — whether two secrets match
// is itself material a non-revealer may not have.
type DiffRow struct {
	KeyID          string
	Name           string
	Classification string
	Left           ValueCell
	Right          ValueCell
	// Equal is nil where the comparison could not be made without disclosing
	// something the caller may not see.
	Equal *bool
}

// CopyRequest is one copy-to / bulk-apply. Keys and destinations are both
// explicit: "copy everything" is what clone-at-creation is for, and an empty
// list quietly meaning "all" is how a mistyped bulk apply becomes an incident.
type CopyRequest struct {
	SourceEnvironmentID       string
	KeyNames                  []string
	DestinationEnvironmentIDs []string
	// ConfirmProtected is the protected-environment confirmation. A protected
	// destination refuses the copy without it, by name.
	ConfirmProtected bool
}

// CopyResult enumerates what moved, one entry per (key, destination).
type CopyResult struct {
	Copied []CopiedValue
	// Findings are the Surface-1 warnings the copied CONFIG values produced
	// (#74), warn-not-block: the copy succeeds and each finding names its rule
	// and key locator. Secret material is never scanned. No dismissal token —
	// keep-as-config lives on the stage path.
	Findings []Finding
}

// CopyPartialError is a copy that failed after at least one destination had
// committed. Result is what is now live, with the findings the writer must hear
// about (secret-scanning ADR §6.2). It names keys and environments, never values.
type CopyPartialError struct {
	Result CopyResult
	Err    error
}

func (e *CopyPartialError) Error() string { return e.Err.Error() }

func (e *CopyPartialError) Unwrap() error { return e.Err }

// CopiedValue is one cell that landed.
type CopiedValue struct {
	KeyName                string
	DestinationEnvironment string
}

// CloneResult is what a clone-at-creation produced. UncopiedSecrets names,
// BY NAME, every `secret` the source held that this actor's authority could
// not duplicate: the ADR requires them enumerated in the creation result
// rather than left for the operator to discover as an empty cell.
type CloneResult struct {
	Copied          []string
	UncopiedSecrets []string
	// Findings are the Surface-1 warnings the cloned CONFIG values produced
	// (#74), warn-not-block. Secret material is never scanned.
	Findings []Finding
}

// ErrProtectedDestination refuses a copy into a protected environment that
// carries no confirmation. It is a distinct sentinel because the caller CAN
// see the environment — the refusal is a ceremony, not an authorization
// answer, so masking it as nonexistent would be a lie.
//
// It wraps domain.ErrConflict: a protected destination is a POST-authorization
// state refusal (the caller passed the destination formula, the environment's
// protection flag then refused the act), which is exactly what conflict is —
// "the current state of this resource refuses the request". Wrapping no
// sentinel would classify() it as an internal fault and answer 500 for a
// documented refusal. The conflict message is uniform on the wire, but the
// refusal carries the destination environment id as a SafeDetail (see
// ProtectedDestinationRefusal): the id came from the caller's OWN request and
// the refusal is post-authorization, so naming it discloses nothing.
var ErrProtectedDestination = fmt.Errorf("%w: destination environment is protected", domain.ErrConflict)

// ProtectedDestinationRefusal builds the protected-destination refusal for a
// destination environment. It wraps ErrProtectedDestination (so errors.Is and
// classify() see the conflict sentinel) and rides the destination id on the
// SafeDetail channel the uniform writer honours for conflict — the id is
// caller-supplied and the refusal is post-authorization, so it identifies the
// destination without disclosing anything the caller could not already see.
func ProtectedDestinationRefusal(envID domain.EnvID) error {
	return &detailErr{
		detail: string(envID),
		err: fmt.Errorf("%w: %s — confirm the protected destination explicitly",
			ErrProtectedDestination, envID),
	}
}

// detailErr wraps a domain sentinel with a caller-safe detail string. The
// transport's uniform writer honours the detail only for `bad_request` and
// `conflict`, and every detail it carries is caller-supplied text that discloses
// nothing tenancy-scoped: key or environment names the caller already named, or
// the destination id of a protected-destination refusal — never anything the
// caller could not already see. classify() routes it by the wrapped sentinel.
type detailErr struct {
	detail string
	err    error
}

func (e *detailErr) Error() string      { return e.err.Error() }
func (e *detailErr) Unwrap() error      { return e.err }
func (e *detailErr) SafeDetail() string { return e.detail }

// invalidDetail is a domain.ErrInvalid whose message is safe to return on the
// wire verbatim (see detailErr): a refusal naming keys or environments the
// caller already holds.
func invalidDetail(format string, args ...any) error { return newDetail(format, args...) }

func newDetail(format string, args ...any) *detailErr {
	msg := fmt.Sprintf(format, args...)
	return &detailErr{detail: msg, err: fmt.Errorf("%w: %s", domain.ErrInvalid, msg)}
}

// firstDuplicate reports the first value that appears more than once. A
// duplicate in an environment or key list is a request for the same logical
// cell twice — repeated writes, repeated events and a doubled response row for
// one intent — so the value surface refuses it rather than silently applying
// the write more than once.
func firstDuplicate(names []string) (string, bool) {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			return name, true
		}
		seen[name] = true
	}
	return "", false
}

// valueAAD binds a ciphertext to exactly one row: org, project, environment,
// key, THIS row id, and the column. Every component is a column on the row
// being decrypted, so a ciphertext lifted anywhere else stops opening.
func valueAAD(e store.ValueEntry) crypto.ValueAAD {
	return crypto.ValueAAD{
		OrgID: e.OrgID, ProjectID: e.ProjectID, EnvID: e.EnvironmentID,
		KeyID: e.KeyID, RowID: e.ID, FieldTag: valueFieldTag,
	}
}

// requireBoundKey refuses to act on any key other than the one a
// rule-decided proof was minted for. A proof no rule decided binds nothing.
// The refusal is the uniform nonexistent outcome.
func requireBoundKey(p authz.Proof, keyID string) error {
	if bk, ok := authz.BoundKey(p); ok && bk.ID != keyID {
		return domain.ErrNotFound
	}
	return nil
}

// findKey resolves a key by NAME within the proof's project. The CLI and API
// address values by key name (`values set DATABASE_URL`) because the name is
// what an operator has; the id is server vocabulary that only ever appears in
// responses and audit records.
func findKey(ctx context.Context, cat store.CatalogueReader, p authz.Proof, name string) (store.CatalogueKey, error) {
	keys, err := cat.List(ctx, p)
	if err != nil {
		return store.CatalogueKey{}, err
	}
	return keyByName(keys, name)
}

// keyByName resolves a key by NAME in an already-listed catalogue — findKey
// without the second List, for a caller that holds the list already.
//
// A key that is not declared is NOT a value write — typing a name that does not
// exist is a key creation, an explicit act elsewhere (schema-model ADR § Closed
// schema). Never auto-declare.
func keyByName(keys []store.CatalogueKey, name string) (store.CatalogueKey, error) {
	for _, k := range keys {
		if k.Name == name {
			return k, nil
		}
	}
	return store.CatalogueKey{}, fmt.Errorf("%w: no key %q is declared in this project", domain.ErrNotFound, name)
}

// presenceOfKey rebuilds one key's presence rules from the project's rows.
func presenceOfKey(key store.CatalogueKey, rows []store.KeyPresence) schema.PresenceRules {
	return presenceOf(key.ID, key.RequiredMode, key.ForbiddenMode, rows)
}

func validateValueWithParameters(key store.CatalogueKey, value string, declarations map[string]string) error {
	if key.Classification != string(schema.Config) || len(declarations) == 0 || !strings.Contains(value, "${") {
		return validateLiteralValue(key, value)
	}
	if len(value) > schema.MaxValueBytes {
		return invalidDetail("key %q exceeds the value byte limit", key.Name)
	}
	refs, err := parameters.References(value)
	if err != nil {
		return invalidDetail("key %q: %s", key.Name, err)
	}
	for _, name := range refs {
		if _, ok := declarations[name]; !ok {
			return invalidDetail("key %q: undeclared parameter %s", key.Name, name)
		}
	}

	if len(refs) > 0 {
		return nil
	} // Caller-dependent schema checks run at delivery.
	// An escaped-only value is deterministic, so validate its delivered literal now.
	resolved, err := parameters.Resolve(value, nil, schema.MaxValueBytes)
	if err != nil {
		return invalidDetail("key %q: %s", key.Name, err)
	}
	return validateLiteralValue(key, resolved)
}

// schemaRefusal is a failed type or schema rule. It also carries the wording
// that quotes nothing from the value, for the draft verdict.
type schemaRefusal struct {
	*detailErr
	valueFree string
}

func validateLiteralValue(key store.CatalogueKey, value string) error {
	decl, err := schema.ParseDeclaration([]byte(key.Declaration))
	if err != nil {
		return fmt.Errorf("service: key %s: stored declaration unreadable: %w", key.ID, err)
	}
	compiled, err := schema.CompileClassified(schema.Classification(key.Classification), decl)
	if err != nil {
		return fmt.Errorf("service: key %s: stored declaration does not compile: %w", key.ID, err)
	}
	verdict := compiled.Validate(value)
	if verdict.Valid {
		return nil
	}
	// Failure text is schema-derived; for a `secret` key the engine never puts
	// instance data in it in the first place, so this carries nothing the
	// caller may not see.
	//
	// It is a SAFE DETAIL rather than a log-only cause, for the same reason the
	// presence vetoes beside it are: mvp-boundary C5 requires a schema-failing
	// restore to block "loud, naming the keys", and a bare 400 leaves the human
	// with a refusal and no key to act on. It is decided after authorization on
	// a key the caller already named, so it discloses nothing they could not
	// read from the catalogue.
	parts := make([]string, 0, len(verdict.Errors))
	free := make([]string, 0, len(verdict.Errors))
	for _, f := range verdict.Errors {
		parts = append(parts, f.Keyword+": "+f.Message)
		// A config key's JSON Schema message quotes the value; the keyword
		// path is schema text. A secret key's message never does.
		if key.Classification == string(schema.Config) && strings.HasPrefix(f.Keyword, "json_schema") {
			f.Message = "value failed the declared JSON Schema"
		}
		free = append(free, f.Keyword+": "+f.Message)
	}
	return &schemaRefusal{
		detailErr: newDetail("value for %q is invalid (%s)", key.Name, strings.Join(parts, "; ")),
		valueFree: fmt.Sprintf("value for %q is invalid (%s)", key.Name, strings.Join(slices.Compact(free), "; ")),
	}
}

// checkNotForbidden refuses a write where the schema says the key must never
// exist. `forbidden_in` is the flat model's ONLY "this key must not be here"
// mechanism — it changes under schema authority, not per-environment publish
// authority, which is precisely why it survived and `masked` did not.
//
// The refusal is a wire-safe detail, like the `required_in` veto beside it: it
// is decided after authorization on a key the caller already named.
func checkNotForbidden(key store.CatalogueKey, rules schema.PresenceRules, envID string) error {
	if rules.Forbidden.Covers(envID) {
		return invalidDetail("key %q is `forbidden_in` environment %s", key.Name, envID)
	}
	return nil
}

// cellWrite is one value to publish into the environment a scope resolved to.
type cellWrite struct{ keyID, value string }

// putCells seals values under the project DEK and writes them, replacing
// whatever the cells held. It returns the row ids in write order: each is
// minted here and bound into the AAD, so every occurrence gets its own id and
// no id is ever reused.
//
// The environment is scope.Env: a value addresses exactly the environment its
// scope resolved to, and there is no second environment a cell could be written
// into.
func putCells(ctx context.Context, r store.Repos, p authz.Proof, sealer *crypto.ProjectSealer,
	scope domain.Scope, principal domain.PrincipalID, now time.Time, writes []cellWrite) ([]string, error) {
	if len(writes) == 0 {
		return nil, nil // Put verifies its licence even for no entries, and a schema publish has none
	}
	ids := make([]string, 0, len(writes))
	entries := make([]store.NewValueEntry, 0, len(writes))
	for _, write := range writes {
		id, err := newID("val")
		if err != nil {
			return nil, err
		}
		sealed, err := sealer.SealValue(valueAAD(store.ValueEntry{
			ID: id, OrgID: string(scope.Org), ProjectID: string(scope.Project),
			EnvironmentID: string(scope.Env), KeyID: write.keyID,
		}), []byte(schema.Normalize(write.value)))
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
		entries = append(entries, store.NewValueEntry{
			ID: id, KeyID: write.keyID, Ciphertext: sealed,
			UpdatedAt: store.CanonTime(now), UpdatedBy: string(principal),
		})
	}
	// Writer fence (invariant 7): refuse if a rotate-dek retired the sealer's
	// DEK version since it was built. The fence's row lock is held to commit, so
	// one assert covers every cell sealed under that version.
	if err := fenceProject(ctx, r, p, sealer, scope); err != nil {
		return nil, err
	}
	return ids, r.Values().Put(ctx, p, entries...)
}

// openCell decrypts one stored cell. It is an internal server operation and is
// never itself a disclosure: whether the caller may SEE the result was decided
// by the operation's formula before this was reached.
func openCell(sealer *crypto.ProjectSealer, entry store.ValueEntry) (string, error) {
	plain, err := sealer.OpenValue(valueAAD(entry), entry.Ciphertext)
	if err != nil {
		return "", fmt.Errorf("service: value %s: %w", entry.ID, err)
	}
	return string(plain), nil
}

// StagedChange is one draft as reported to its owner.
type StagedChange struct {
	// VersionID is the immutable version id a selective publish names.
	VersionID          string
	KeyID              string
	Name               string
	Classification     string
	Operation          string
	StagedFromRevision int64
	CreatedAt          time.Time
	// Findings are the secret-scanning warnings this save produced (#74,
	// Surface 1). The save SUCCEEDS regardless; each finding names its rule and
	// key locator and carries a keep-as-config acknowledgement token. Empty on a
	// clean save, an unscanned (secret) key, or an Unset.
	Findings []Finding
	// Advisory is the verdict on the draft just saved (#1799). Nil where a
	// path stages without judging, such as a restore.
	Advisory *DraftVerdict
}

// Set stages one edit into the caller's own working state.
//
// IT PUBLISHES NOTHING. An edit to a `(key, environment)` is saved immediately
// as a pending change owned by the caller, recorded against the published
// revision it was staged from, and delivery does not move until a publish names
// its version id. The formula is therefore `edit` ALONE -- `edit` confers no
// delivery power, and edit-without-publish IS the propose-and-review flow the
// permission-model ADR says it is.
//
// SAVING IS FREE. The value is judged but never refused here, and a
// `required_in` key may be cleared here: the verdict rides back as Advisory. A
// draft is the user's scratchpad, and blocking a save pushes work in progress
// into external notepads, which for secrets is exactly where it must not go.
// Every one of those refusals lives at publish instead.
func (s *Values) Set(ctx context.Context, actor Actor, scope domain.Scope, keyName, value string, acks []string) (StagedChange, error) {
	return s.stage(ctx, actor, scope, keyName, store.PendingSet, value, acks, authz.OpValueStage)
}

// Initialize stages the first value under Define keys and Publish. It does
// not replace a published cell or another principal's pending work.
func (s *Values) Initialize(ctx context.Context, actor Actor, scope domain.Scope, keyName, value string, acks []string) (StagedChange, error) {
	return s.stage(ctx, actor, scope, keyName, store.PendingSet, value, acks, authz.OpValueInitialize)
}

// Unset stages a clear: the cell goes to `absent` when the draft is published.
// It writes no value, so it never scans and takes no acknowledgements.
func (s *Values) Unset(ctx context.Context, actor Actor, scope domain.Scope, keyName string) (StagedChange, error) {
	return s.stage(ctx, actor, scope, keyName, store.PendingUnset, "", nil, authz.OpValueStage)
}

// Discard drops the caller's own pending drafts in one environment, all or
// none. A version the caller does not own, another environment's, and one that
// never existed are the same not-found answer. An approval request that pins a
// discarded draft is invalidated as draft_edited at its next vote or merge.
func (s *Values) Discard(ctx context.Context, actor Actor, scope domain.Scope, versionIDs []string) ([]string, error) {
	if scope.Env == "" {
		return nil, fmt.Errorf("%w: a value addresses an environment", domain.ErrInvalid)
	}
	if len(versionIDs) == 0 {
		return nil, fmt.Errorf("%w: a discard names the pending changes it drops", domain.ErrInvalid)
	}
	if dup, ok := firstDuplicate(versionIDs); ok {
		return nil, invalidDetail("pending change %q is named more than once", dup)
	}
	var owner domain.PrincipalID
	var dropped []store.PendingChange
	var names map[string]string
	// §179 default. Taken once, after the first id proved the caller may
	// discard here (so a stranger cannot hold the org's slots) and before the
	// per-id work, which resolves scope and grants again for each id.
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		dropped, names = nil, map[string]string{}
		caller, err := actor.resolve(ctx, az, time.Now().UTC())
		if err != nil {
			return err
		}
		owner = caller.Principal
		// Every draft is authorized on its own key, so a key-narrowed rule
		// admits exactly the drafts it covers.
		var p authz.Proof
		for _, id := range versionIDs {
			if p, err = az.AuthorizeKey(ctx, caller, authz.OpValueDiscard, scope, authz.KeyPendingVersion(id)); err != nil {
				return err
			}
			if release == nil {
				if release, err = s.Budget.acquire(budgetDefault, budgetKeys{Principal: caller.Principal, Org: scope.Org}); err != nil {
					return err
				}
			}
		}
		if err := r.Projects().Lock(ctx, p); err != nil {
			return err
		}
		mine, err := r.Pending().ListForOwnerInEnvironment(ctx, p, string(caller.Principal))
		if err != nil {
			return err
		}
		keys, err := r.Catalogue().List(ctx, p)
		if err != nil {
			return err
		}
		keyByID := make(map[string]store.CatalogueKey, len(keys))
		for _, key := range keys {
			keyByID[key.ID] = key
		}
		byID := make(map[string]store.PendingChange, len(mine))
		for _, change := range mine {
			byID[change.ID] = change
		}
		events := make([]audit.Event, 0, len(versionIDs))
		for _, id := range versionIDs {
			change, ok := byID[id]
			if !ok {
				return domain.ErrNotFound
			}
			key, ok := keyByID[change.KeyID]
			if !ok {
				return fmt.Errorf("service: pending change %s references missing key %s", change.ID, change.KeyID)
			}
			ev, err := domainEvent(ctx, audit.EventValueDiscarded, caller.Principal,
				audit.Object{Type: "key", ID: key.ID}, audit.Payload{
					"key_id":         key.ID,
					"name":           audit.SanitizeFreeText(key.Name),
					"classification": key.Classification,
					"operation":      string(change.Operation),
					"version_id":     change.ID,
				})
			if err != nil {
				return err
			}
			events = append(events, ev)
			dropped, names[key.ID] = append(dropped, change), key.Name
		}
		discarded, err := r.Pending().Discard(ctx, p, versionIDs...)
		if err != nil {
			return err
		}
		if discarded != int64(len(versionIDs)) {
			return fmt.Errorf("%w: a selected draft vanished mid-discard", domain.ErrConflict)
		}
		return r.Audit().InsertTenant(ctx, p, events...)
	})
	if err != nil {
		return nil, err
	}
	// Post-commit, as for stage: the other editors' "pending change here" marker
	// is re-read from this cell hint.
	for _, change := range dropped {
		s.Advisory.staged(scope, change.KeyID, names[change.KeyID], owner)
	}
	return versionIDs, nil
}

type stageWriteResult struct {
	change  StagedChange
	keyID   string
	keyName string
	owner   domain.PrincipalID
}

func (s *Values) stage(ctx context.Context, actor Actor, scope domain.Scope, keyName string,
	operation store.PendingOperation, value string, acks []string, op authz.Operation) (StagedChange, error) {
	if scope.Env == "" {
		return StagedChange{}, fmt.Errorf("%w: a value addresses an environment", domain.ErrInvalid)
	}
	result, err := sealedWriteResult(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) (stageWriteResult, error) {
		caller, err := actor.resolve(ctx, az, time.Now().UTC())
		if err != nil {
			return stageWriteResult{}, err
		}
		return s.stageWithin(ctx, r, az, caller, scope, keyName, operation, value, acks, op, projectSealer)
	})
	if err != nil {
		return StagedChange{}, err
	}
	// Post-commit: the matrix's quieter "another user has a pending change here"
	// marker is exactly this fact, and it must not be announced for a draft
	// whose transaction rolled back.
	s.Advisory.staged(scope, result.keyID, result.keyName, result.owner)
	return result.change, nil
}

// stageWithin is the body of one stage inside a caller's open transaction: it
// authorizes the key under op, takes the project lock, and writes the draft with
// its audit event. stage runs it as its own transaction; the rotation executor
// runs it inside a publish transaction, so a candidate credential is staged,
// published and recorded atomically and is never a durable draft.
func (s *Values) stageWithin(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, scope domain.Scope, keyName string,
	operation store.PendingOperation, value string, acks []string, op authz.Operation, projectSealer sealerFunc) (stageWriteResult, error) {
	// A draft addresses exactly one key, so a key-narrowed member access rule
	// may admit it.
	keyTarget := authz.KeyByName(keyName)
	p, err := az.AuthorizeKey(ctx, caller, op, scope, keyTarget)
	if err != nil {
		return stageWriteResult{}, err
	}
	sealer, err := projectSealer(p)
	if err != nil {
		return stageWriteResult{}, err
	}
	// One serialization domain per project: the draft records the published
	// entry it was staged against, and a concurrent publish must not slip
	// between reading that entry and writing the row that pins it.
	if err := r.Projects().Lock(ctx, p); err != nil {
		return stageWriteResult{}, err
	}
	// Recheck initial-cell metadata after serializing with publishers and
	// other draft writers. The check above cannot authorize a later overwrite.
	if op == authz.OpValueInitialize {
		p, err = az.AuthorizeKey(ctx, caller, op, scope, keyTarget)
		if err != nil {
			return stageWriteResult{}, err
		}
	}
	key, err := findKey(ctx, r.Catalogue(), p, keyName)
	if err != nil {
		return stageWriteResult{}, err
	}
	if err := requireBoundKey(p, key.ID); err != nil {
		return stageWriteResult{}, err
	}
	// The per-project pending cap (ops-spec § 8: ≤ 100 pending versions per
	// project, loud). Counted under the project lock, excluding this cell:
	// staging is delete-then-insert, so re-staging an existing draft never
	// grows the count, and only a genuinely new cell can breach the cap.
	pending, err := r.Pending().CountForProjectExcludingCell(ctx, p, key.ID, string(caller.Principal))
	if err != nil {
		return stageWriteResult{}, err
	}
	if pending >= MaxPendingPerProject {
		return stageWriteResult{}, fmt.Errorf("%w: a project holds at most %d pending changes",
			domain.ErrLimitExceeded, MaxPendingPerProject)
	}
	revision, err := currentRevision(ctx, r, p)
	if err != nil {
		return stageWriteResult{}, err
	}
	baseline := ""
	switch entry, err := r.Values().Get(ctx, p, key.ID); {
	case errors.Is(err, domain.ErrNotFound):
	// `absent` at staging time. The empty string is the baseline, and it
	// is a real value here rather than a missing one: a cell that gains
	// a published value after this point makes the draft stale.
	case err != nil:
		return stageWriteResult{}, err
	default:
		baseline = entry.ID
	}
	versionID, err := newID("pcv")
	if err != nil {
		return stageWriteResult{}, err
	}
	// Saving never blocks on validity; the verdict only annotates the answer.
	presence, err := r.Catalogue().ListPresence(ctx, p)
	if err != nil {
		return stageWriteResult{}, err
	}
	// No parameters here: saving needs edit on one key, and the verdict must not
	// tell that caller which parameter names the environment declares. The
	// drafts list, which needs read on the environment, judges templates.
	verdict, err := draftVerdict(key, presenceOfKey(key, presence), string(scope.Env), operation, schema.Normalize(value), nil)
	if err != nil {
		return stageWriteResult{}, err
	}
	var sealed []byte
	if operation == store.PendingSet {
		if sealed, err = sealer.SealField(
			pendingAAD(string(scope.Org), string(scope.Project), string(scope.Env), key.ID, versionID),
			[]byte(schema.Normalize(value))); err != nil {
			return stageWriteResult{}, err
		}
		// Writer fence: refuse if the sealer's DEK version was retired by a
		// rotate-dek since it was built (invariant 7).
		if err := fenceProject(ctx, r, p, sealer, scope); err != nil {
			return stageWriteResult{}, err
		}
	}
	now := store.CanonTime(time.Now())
	if err := r.Pending().Stage(ctx, p, store.NewPendingChange{
		ID: versionID, KeyID: key.ID, OwnerID: string(caller.Principal),
		Operation: operation, Ciphertext: sealed,
		StagedFromRevision: revision, StagedFromEntry: baseline, CreatedAt: now,
		Source:         store.PendingSourceValues,
		Secret:         key.Classification == string(schema.Secret),
		MaterialSecret: key.Classification == string(schema.Secret),
	}); err != nil {
		return stageWriteResult{}, err
	}
	ev, err := domainEvent(ctx, audit.EventValueStaged, caller.Principal,
		audit.Object{Type: "key", ID: key.ID}, audit.Payload{
			"key_id":         key.ID,
			"name":           audit.SanitizeFreeText(key.Name),
			"classification": key.Classification,
			"operation":      string(operation),
			"version_id":     versionID,
		})
	if err != nil {
		return stageWriteResult{}, err
	}
	events := []audit.Event{ev}
	// Surface-1 warn (#74). Only a Set of a config-classified key scans; the
	// dismissal store ops this path authorizes make stage the sole dismissal-
	// capable ingress, so keep-as-config is honoured here. The warn events
	// commit in this transaction with the staged write (ADR §7).
	var findings []Finding
	if operation == store.PendingSet {
		total := 0
		var scanned []audit.Event
		findings, scanned, err = scanConfigValue(ctx, r, p, s.Keyring, s.Scan, scope, key.ID,
			key.Classification, []byte(schema.Normalize(value)), surfaceValueWrite,
			caller.Principal, newAckSet(acks), true, &total)
		if err != nil {
			return stageWriteResult{}, err
		}
		events = append(events, scanned...)
	}
	if err := r.Audit().InsertTenant(ctx, p, events...); err != nil {
		return stageWriteResult{}, err
	}
	return stageWriteResult{
		change: StagedChange{
			VersionID: versionID, KeyID: key.ID, Name: key.Name,
			Classification: key.Classification, Operation: string(operation),
			StagedFromRevision: revision, CreatedAt: now,
			Findings: findings,
			Advisory: &verdict,
		},
		keyID: key.ID, keyName: key.Name, owner: caller.Principal,
	}, nil
}

// Declare is declare-into-environments: ONE supplied plaintext into several
// environments in one transaction. It is the flat model's answer to "I don't
// want to type this 4 times", and it creates no relationship between the
// copies — each is an independent value, and editing one later changes nothing
// elsewhere, by design.
//
// It is authorized per DESTINATION, exactly as a single write is: holding
// `edit ∧ publish` on two of three environments does not buy the third, and
// the whole call is refused rather than partially applied.
func (s *Values) Declare(ctx context.Context, actor Actor, scope domain.Scope, envIDs []string, keyName, value string) ([]ValueCell, []Finding, error) {
	// The empty/blank/duplicate checks live in declare (below), which Set shares:
	// stating them twice invites the two spellings to drift.
	return s.declare(ctx, actor, scope, envIDs, keyName, value)
}

type declareWriteResult struct {
	cells     []ValueCell
	findings  []Finding
	published []PublishedEnvironment
}

func (s *Values) declare(ctx context.Context, actor Actor, scope domain.Scope, envIDs []string, keyName, value string) ([]ValueCell, []Finding, error) {
	if len(envIDs) == 0 {
		return nil, nil, fmt.Errorf("%w: a value addresses an environment", domain.ErrInvalid)
	}
	if slices.Contains(envIDs, "") {
		return nil, nil, fmt.Errorf("%w: a value addresses an environment", domain.ErrInvalid)
	}
	if dup, ok := firstDuplicate(envIDs); ok {
		return nil, nil, invalidDetail("environment %q is named more than once", dup)
	}
	// One key per call: a key-narrowed member access rule may admit the write
	// itself. The materializing publish below is authorized without naming a
	// key, so a key-narrowed publish rule never satisfies it: such a rule alone
	// never completes a declare, though publish itself may be key-narrowed.
	keyTarget := authz.KeyByName(keyName)
	result, err := sealedWriteResult(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) (declareWriteResult, error) {
		var result declareWriteResult
		total := 0
		caller, err := actor.resolve(ctx, az, time.Now().UTC())
		if err != nil {
			return declareWriteResult{}, err
		}
		// The approval gate in republish would refuse a covered destination
		// anyway; check every destination first so no protected destination
		// asks for, or consumes, a ceremony in a call that cannot complete.
		for _, envID := range envIDs {
			envScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}
			if _, err := az.AuthorizeKey(ctx, caller, authz.OpValueSet, envScope, keyTarget); err != nil {
				return declareWriteResult{}, err
			}
			publishProof, err := az.Authorize(ctx, caller, authz.OpValuePublish, envScope)
			if err != nil {
				return declareWriteResult{}, err
			}
			if err := refuseCoveredEnvironment(ctx, r, publishProof, envScope.Env); err != nil {
				return declareWriteResult{}, err
			}
		}
		for _, envID := range envIDs {
			envScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}
			p, err := az.AuthorizeKey(ctx, caller, authz.OpValueSet, envScope, keyTarget)
			if err != nil {
				return declareWriteResult{}, err
			}
			sealer, err := projectSealer(p)
			if err != nil {
				return declareWriteResult{}, err
			}
			// One serialization domain per project: the value is validated
			// against the key's declaration, and a concurrent declaration
			// change must not slip between the read and the write.
			if err := r.Projects().Lock(ctx, p); err != nil {
				return declareWriteResult{}, err
			}
			key, err := findKey(ctx, r.Catalogue(), p, keyName)
			if err != nil {
				return declareWriteResult{}, err
			}
			if err := requireBoundKey(p, key.ID); err != nil {
				return declareWriteResult{}, err
			}
			rows, err := r.Catalogue().ListPresence(ctx, p)
			if err != nil {
				return declareWriteResult{}, err
			}
			if err := checkNotForbidden(key, presenceOfKey(key, rows), envID); err != nil {
				return declareWriteResult{}, err
			}
			declarations, err := environmentParameters(ctx, r.Environments(), p)
			if err != nil {
				return declareWriteResult{}, err
			}
			if err := validateValueWithParameters(key, value, declarations); err != nil {
				return declareWriteResult{}, err
			}
			// Declare delivers like a publish, so a protected destination takes the
			// same ceremony (human) or refusal (machine: this call has no field to
			// confirm a protected set) that an ordinary publish enforces.
			settings, err := az.EnvironmentReauthSettings(ctx, envID)
			if err != nil {
				return declareWriteResult{}, err
			}
			if settings.Protected {
				if skipsCeremony(caller) {
					return declareWriteResult{}, ProtectedDestinationRefusal(envScope.Env)
				}
				intent, err := NewPublishReauthIntent(envID, []string{key.ID})
				if err != nil {
					return declareWriteResult{}, err
				}
				if err := requireCeremony(ctx, s.Auth, az, caller, intent); err != nil {
					return declareWriteResult{}, err
				}
			}
			// The caller reports the same instant the row carries.
			updatedAt := store.CanonTime(time.Now())
			if _, err := putCells(ctx, r, p, sealer, envScope, caller.Principal, updatedAt,
				[]cellWrite{{keyID: key.ID, value: value}}); err != nil {
				return declareWriteResult{}, err
			}
			ev, err := domainEvent(ctx, audit.EventValueSet, caller.Principal,
				audit.Object{Type: "key", ID: key.ID}, audit.Payload{
					"key_id":         key.ID,
					"name":           audit.SanitizeFreeText(key.Name),
					"classification": key.Classification,
				})
			if err != nil {
				return declareWriteResult{}, err
			}
			// Surface-1 warn (#74), warn-only: declare's operation does not
			// authorize the dismissal store ops, so a finding rides the response
			// and emits finding_warned but carries no keep-as-config token.
			envFindings, warned, err := scanConfigValue(ctx, r, p, s.Keyring, s.Scan, envScope, key.ID,
				key.Classification, []byte(schema.Normalize(value)), surfaceValueWrite,
				caller.Principal, nil, false, &total)
			if err != nil {
				return declareWriteResult{}, err
			}
			if err := r.Audit().InsertTenant(ctx, p, append([]audit.Event{ev}, warned...)...); err != nil {
				return declareWriteResult{}, err
			}
			result.findings = append(result.findings, envFindings...)
			// Declare is a supplied-plaintext write that DELIVERS -- its locked
			// formula carries `publish` on every destination, and #50 shipped it
			// as an immediate write. It therefore materializes each destination
			// rather than staging: a value that is authorized as delivered and
			// then does not deliver would be a third state nobody asked for.
			env, err := republish(ctx, r, az, caller, sealer, s.Keyring, envScope, time.Now().UTC(), "declare", &groupIndexPhase{})
			if err != nil {
				return declareWriteResult{}, err
			}
			result.published = append(result.published, env)
			result.cells = append(result.cells, ValueCell{
				KeyID: key.ID, Name: key.Name, Classification: key.Classification,
				Set: true, UpdatedAt: updatedAt, UpdatedBy: string(caller.Principal),
				Deprecated: key.Deprecated,
			})
		}
		return result, nil
	})
	if err != nil {
		return nil, nil, err
	}
	s.Advisory.published(scope, result.published)
	return result.cells, result.findings, nil
}

// Get reads one cell. reveal asks for `secret` plaintext and carries the
// locked disclosure formula plus one audit event; without it a `secret` cell
// reports write-presence only, and a `config` cell reports its value under
// plain `read` because classification IS the sensitivity boundary.
func (s *Values) Get(ctx context.Context, actor Actor, scope domain.Scope, keyName string, reveal bool) (ValueCell, error) {
	cells, err := s.read(ctx, actor, scope, keyName, reveal)
	if err != nil {
		return ValueCell{}, err
	}
	return cells[0], nil
}

// List reads the environment's whole resolved set: one row per DECLARED key,
// each `set` or `absent`. In the flat model this IS the resolution — a lookup
// per key with nothing underneath — so an absent row carries no value from
// anywhere, which is the property C2 asks to see.
func (s *Values) List(ctx context.Context, actor Actor, scope domain.Scope, reveal bool) ([]ValueCell, error) {
	return s.read(ctx, actor, scope, "", reveal)
}

// read is Get and List: keyName "" means every declared key. The disclosure
// surface these emit is always "cell" — the copy, clone and diff surfaces write
// their disclosure events on their own paths — so it is a constant here rather
// than a parameter both call sites pass identically.
//
// A revealing read runs in a WRITE transaction, because it writes its
// disclosure events: the record must be durable before the plaintext leaves
// the server, never after.
func (s *Values) read(ctx context.Context, actor Actor, scope domain.Scope, keyName string, reveal bool) ([]ValueCell, error) {
	op := authz.OpValueList
	switch {
	case reveal:
		op = authz.OpValueReveal
	case keyName != "":
		op = authz.OpValueRead
	}
	// A single-cell reveal addresses exactly one key, so a key-narrowed member
	// access rule may admit it. A bulk reveal names no key and never can.
	var keyTarget *authz.KeyTarget
	if reveal && keyName != "" {
		k := authz.KeyByName(keyName)
		keyTarget = &k
	}
	var out []ValueCell
	var err error
	if reveal {
		out, err = sealedWriteResult(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) ([]ValueCell, error) {
			caller, err := actor.resolve(ctx, az, time.Now().UTC())
			if err != nil {
				return nil, err
			}
			var p authz.Proof
			if keyTarget != nil {
				p, err = az.AuthorizeKey(ctx, caller, op, scope, *keyTarget)
			} else {
				p, err = az.Authorize(ctx, caller, op, scope)
			}
			if err != nil {
				return nil, err
			}
			sealer, err := projectSealer(p)
			if err != nil {
				return nil, err
			}
			cells, err := readCells(ctx, r.Catalogue(), r.Values(), az, newPrincipalNames(), p, sealer, keyName, true,
				ceremonyGate(ctx, s.Auth, az, caller, disclosureIntent(PurposeReveal, string(scope.Env))))
			if err != nil {
				return nil, err
			}
			if err := auditDisclosures(ctx, r.Audit(), p, caller.Principal, cells, "cell"); err != nil {
				return nil, err
			}
			return cells, nil
		})
	} else {
		err = sealedRead(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
			caller, p, err := authorize(ctx, az, actor, op, scope, time.Now().UTC())
			if err != nil {
				return err
			}
			sealer, err := projectSealer(p)
			if err != nil {
				return err
			}
			out, err = readCells(ctx, r.Catalogue(), r.Values(), az, newPrincipalNames(), p, sealer, keyName, false, nil)
			if err != nil || keyName != "" || caller.Class != domain.ClassHuman && caller.Class != "" {
				return err
			}
			return fillAffordances(ctx, az, caller, scope, out)
		})
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// readCells assembles the resolved view for one environment.
// gate is the reveal ceremony's insertion point (#58). It is called with the
// enumerated unit — the `secret` keys that are `set`, and therefore exactly the
// keys this act will decrypt and emit a disclosure event for — BEFORE the first
// ciphertext is opened. Nil on a non-revealing read, where there is no unit and
// nothing to gate.
//
// It takes the key ids rather than being folded into the decrypt loop because
// the ceremony is ONE decision over the whole unit: a per-key gate inside the
// loop would let a bulk reveal open half its keys and then refuse, which is
// neither the prototype's "one decision over exactly the keys below" nor a
// trail anyone can read.
type discloseGate func(keyIDs []string) error

// fillAffordances marks what the caller may do to each listed cell, so a client
// offers only that. The writes themselves authorize on their own.
func fillAffordances(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, scope domain.Scope, cells []ValueCell) error {
	keys := make([]domain.RuleKey, len(cells))
	for i, cell := range cells {
		keys[i] = domain.RuleKey{ID: cell.KeyID, Folder: cell.folderPath}
	}
	edit, err := az.CallerHoldsKeys(ctx, caller, authz.OpValueStage, scope, keys)
	if err != nil {
		return err
	}
	declare, err := az.CallerHoldsKeys(ctx, caller, authz.OpKeyUpdateMetadata,
		domain.Scope{Org: scope.Org, Project: scope.Project}, keys)
	if err != nil {
		return err
	}
	for i := range cells {
		cells[i].Affordances, cells[i].CanEdit, cells[i].CanEditDeclaration = true, edit[i], declare[i]
	}
	return nil
}

func readCells(ctx context.Context, cat store.CatalogueReader, vals store.ValueReader, az *authz.TxAuthorizer, names *principalNames,
	p authz.Proof, sealer *crypto.ProjectSealer, keyName string, reveal bool, gate discloseGate) ([]ValueCell, error) {
	keys, err := cat.List(ctx, p)
	if err != nil {
		return nil, err
	}
	if keyName != "" {
		// The catalogue is already listed; resolve within it rather than listing
		// it a second time.
		key, err := keyByName(keys, keyName)
		if err != nil {
			return nil, err
		}
		keys = []store.CatalogueKey{key}
	}
	// A proof a key-narrowed rule decided vouches for one key: decrypt that
	// key and nothing else, never the catalogue.
	if _, bound := authz.BoundKey(p); bound {
		if len(keys) != 1 {
			return nil, domain.ErrNotFound
		}
		if err := requireBoundKey(p, keys[0].ID); err != nil {
			return nil, err
		}
	}
	entries := map[string]store.ValueEntry{}
	if keyName == "" {
		rows, err := vals.List(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			entries[row.KeyID] = row
		}
	} else {
		row, err := vals.Get(ctx, p, keys[0].ID)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			// `absent`. Not an error, not a fallback, not a lookup elsewhere.
		case err != nil:
			return nil, err
		default:
			entries[row.KeyID] = row
		}
	}
	// The ceremony runs here: after the catalogue and the rows are resolved (so
	// the unit is known exactly) and before any cell is opened (so a refusal
	// discloses nothing and writes no disclosure event).
	if reveal && gate != nil {
		unit := make([]string, 0, len(keys))
		for _, key := range keys {
			if key.Classification != string(schema.Secret) {
				continue
			}
			if _, ok := entries[key.ID]; ok {
				unit = append(unit, key.ID)
			}
		}
		if err := gate(unit); err != nil {
			return nil, err
		}
	}
	out := make([]ValueCell, 0, len(keys))
	for _, key := range keys {
		cell := ValueCell{
			KeyID: key.ID, Name: key.Name, Classification: key.Classification, folderPath: key.FolderPath,
			Deprecated: key.Deprecated,
		}
		entry, ok := entries[key.ID]
		if ok {
			cell.Set = true
			cell.UpdatedAt = entry.UpdatedAt
			cell.UpdatedBy = entry.UpdatedBy
			// The cell is readable, so its writer is already disclosed.
			name, err := names.label(ctx, az, domain.PrincipalID(entry.UpdatedBy))
			if err != nil {
				return nil, err
			}
			cell.UpdatedByName = name
			// `config` plaintext rides `read`; `secret` plaintext needs the
			// gate the caller either passed or did not ask for.
			if key.Classification == string(schema.Config) || reveal {
				plain, err := openCell(sealer, entry)
				if err != nil {
					return nil, err
				}
				cell.Value = plain
				cell.Revealed = true
			}
		}
		out = append(out, cell)
	}
	return out, nil
}

// auditDisclosures writes one event per key whose `secret` plaintext was
// rendered. Never one event for a bulk reveal: "revealed 40 secrets" as a
// single row is exactly what the audit-model ADR forbids.
func auditDisclosures(ctx context.Context, trail store.AuditRepo, p authz.Proof,
	principal domain.PrincipalID, cells []ValueCell, surface string) error {
	var events []audit.Event
	for _, cell := range cells {
		if cell.Classification != string(schema.Secret) || !cell.Set {
			continue
		}
		ev, err := domainEvent(ctx, audit.EventValueRevealed, principal,
			audit.Object{Type: "key", ID: cell.KeyID}, audit.Payload{
				"key_id":  cell.KeyID,
				"name":    audit.SanitizeFreeText(cell.Name),
				"surface": surface,
			})
		if err != nil {
			return err
		}
		events = append(events, ev)
	}
	return trail.InsertTenant(ctx, p, events...)
}

// Diff compares two environments on demand.
//
// This is NOT the ambient drift signal the flat model deleted: divergence
// between environments is the point of the model, so equality is not a health
// signal and nothing watches it. This is an explicit, authorized, per-
// invocation comparison, under the oracle rules — write-presence without the
// reveal gate, plaintext only with it, and one disclosure event per key per
// side that was actually disclosed.
func (s *Values) Diff(ctx context.Context, actor Actor, scope domain.Scope, leftEnv, rightEnv string, reveal bool) ([]DiffRow, error) {
	if leftEnv == "" || rightEnv == "" {
		return nil, fmt.Errorf("%w: diff names two environments", domain.ErrInvalid)
	}
	if leftEnv == rightEnv {
		return nil, fmt.Errorf("%w: diff names two DIFFERENT environments", domain.ErrInvalid)
	}
	var out []DiffRow
	var err error
	// Like a revealing read, a revealing diff writes one disclosure event per
	// key per side, so it takes a write transaction; the presence-only diff
	// stays on the read pool.
	sides := func(ctx context.Context, cat store.CatalogueReader, vals store.ValueReader, trail store.AuditRepo,
		az *authz.TxAuthorizer, projectSealer sealerFunc, caller authz.Identity) ([]DiffRow, error) {
		names := newPrincipalNames()
		read := func(envID string) ([]ValueCell, error) {
			envScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}
			op := authz.OpValueList
			if reveal {
				op = authz.OpValueReveal
			}
			// Authorized PER SIDE: `read` on staging says nothing about prod,
			// and a diff that showed one side under the other side's grant
			// would be exactly the oracle the formula table exists to close.
			p, err := az.Authorize(ctx, caller, op, envScope)
			if err != nil {
				return nil, err
			}
			sealer, err := projectSealer(p)
			if err != nil {
				return nil, err
			}
			// One ceremony PER SIDE, over that side's own unit. A diff
			// discloses in two environments, and the reveal guard is
			// per-environment: a window open on staging authorizes nothing in
			// production, which is the whole point of capping production at 0.
			cells, err := readCells(ctx, cat, vals, az, names, p, sealer, "", reveal,
				ceremonyGate(ctx, s.Auth, az, caller, disclosureIntent(PurposeReveal, envID)))
			if err != nil {
				return nil, err
			}
			if reveal {
				if err := auditDisclosures(ctx, trail, p, caller.Principal, cells, "diff"); err != nil {
					return nil, err
				}
			}
			return cells, nil
		}
		left, err := read(leftEnv)
		if err != nil {
			return nil, err
		}
		right, err := read(rightEnv)
		if err != nil {
			return nil, err
		}
		return diffRows(left, right), nil
	}
	if reveal {
		out, err = sealedWriteResult(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) ([]DiffRow, error) {
			caller, err := actor.resolve(ctx, az, time.Now().UTC())
			if err != nil {
				return nil, err
			}
			return sides(ctx, r.Catalogue(), r.Values(), r.Audit(), az, projectSealer, caller)
		})
	} else {
		err = sealedRead(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
			caller, err := actor.resolve(ctx, az, time.Now().UTC())
			if err != nil {
				return err
			}
			out, err = sides(ctx, r.Catalogue(), r.Values(), nil, az, projectSealer, caller)
			return err
		})
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// diffRows pairs two resolved views. Both sides list every declared key, so
// the pairing is positional by key id and no row can be missing from one side.
func diffRows(left, right []ValueCell) []DiffRow {
	byKey := map[string]ValueCell{}
	for _, cell := range right {
		byKey[cell.KeyID] = cell
	}
	out := make([]DiffRow, 0, len(left))
	for _, l := range left {
		r := byKey[l.KeyID]
		row := DiffRow{
			KeyID: l.KeyID, Name: l.Name, Classification: l.Classification,
			Left: l, Right: r,
		}
		switch {
		case !l.Set && !r.Set:
			// Both absent: equal, and saying so discloses nothing.
			equal := true
			row.Equal = &equal
		case l.Set != r.Set:
			// Presence differs. Write-presence is readable under `read`, so
			// this answer is available to every reader.
			equal := false
			row.Equal = &equal
		case l.Revealed && r.Revealed:
			equal := l.Value == r.Value
			row.Equal = &equal
			// Otherwise: both set, at least one side unreadable. Equal stays
			// nil — "are these two secrets the same?" is material, and a
			// caller without the gate does not get it as a yes/no either.
		}
		out = append(out, row)
	}
	return out
}

// Copy is copy-to and bulk-apply: server-side duplication of STORED material
// into one or more destinations. Every copy produces an INDEPENDENT value —
// the ciphertext is never carried over, the plaintext is re-sealed under the
// destination row's own AAD, and no ongoing relationship is created, so
// editing the source later changes nothing downstream.
//
// The locked formula, split across the scopes and the classifications it
// names (see materialSet):
//
//	secret material: reveal(source) ∧ reveal(destination) ∧ publish(destination)
//	config material:   read(source) ∧                       publish(destination)
//
// A named `secret` the caller cannot read out of the source REFUSES the copy.
// Only clone-at-creation tolerates a failed source gate, because only clone is
// specified to proceed with what it could take and enumerate the rest.
func (s *Values) Copy(ctx context.Context, actor Actor, scope domain.Scope, req CopyRequest) (CopyResult, error) {
	switch {
	case req.SourceEnvironmentID == "":
		return CopyResult{}, fmt.Errorf("%w: copy names a source environment", domain.ErrInvalid)
	case len(req.KeyNames) == 0:
		return CopyResult{}, fmt.Errorf("%w: copy names at least one key", domain.ErrInvalid)
	case len(req.DestinationEnvironmentIDs) == 0:
		return CopyResult{}, fmt.Errorf("%w: copy names at least one destination environment", domain.ErrInvalid)
	case slices.Contains(req.DestinationEnvironmentIDs, req.SourceEnvironmentID):
		return CopyResult{}, fmt.Errorf("%w: an environment cannot be its own copy destination", domain.ErrInvalid)
	}
	if dup, ok := firstDuplicate(req.KeyNames); ok {
		return CopyResult{}, invalidDetail("key %q is named more than once", dup)
	}
	if dup, ok := firstDuplicate(req.DestinationEnvironmentIDs); ok {
		return CopyResult{}, invalidDetail("destination environment %q is named more than once", dup)
	}
	operation := copyOpCopy
	if len(req.KeyNames) > 1 || len(req.DestinationEnvironmentIDs) > 1 {
		operation = copyOpBulkApply
	}
	// Gated on the source read, which every copy needs whatever it carries.
	sourceScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(req.SourceEnvironmentID)}
	// §179 fail-closed default: a value fan-out across environments/keys with no
	// named category. Authorized (source read) then acquired at entry (rate +
	// concurrency), so an unauthorized caller cannot occupy the org's slots. The
	// rate is charged by size, so a large copy cannot ride on one charge.
	release, err := chargeDefaultAtEntryWeighted(ctx, s.DB, s.Budget, actor, authz.OpValueList, authz.OpValueCopySource, sourceScope,
		bulkWriteWeight(len(req.KeyNames)*len(req.DestinationEnvironmentIDs)), func() time.Time { return time.Now().UTC() })
	if err != nil {
		return CopyResult{}, err
	}
	defer release()
	deadline := cmp.Or(s.CopyDeadline, DefaultCopyDeadline)
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	// Phase 1 decides everything that can refuse the copy, in one transaction.
	// Phase 2 then writes each destination in its own short transaction, so a
	// large copy never holds the single SQLite writer for the whole batch.
	if s.CopyProbe != nil {
		s.CopyProbe(ctx)
	}
	prep, err := sealedWriteResult(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) (copyPrepared, error) {
		prep := copyPrepared{protectedAtPreflight: map[string]bool{}, protectionGeneration: map[string]int64{}}
		caller, err := actor.resolve(ctx, az, time.Now().UTC())
		if err != nil {
			return copyPrepared{}, err
		}
		// Resolve every named source key ONCE into a metadata-only plan under
		// the source read. Destination authorization consumes that metadata
		// before the same plan is handed to the opener below.
		plan, err := resolveCopySourcePlan(ctx, r, az, caller, sourceScope, req.KeyNames)
		if err != nil {
			return copyPrepared{}, err
		}
		sealer, err := projectSealer(plan.readProof)
		if err != nil {
			return copyPrepared{}, err
		}
		prep.keyIDs, prep.secretKeyIDs, prep.hasConfig = plan.keyIDs, plan.secretKeyIDs, plan.hasConfig
		// PREFLIGHT every destination (the copy formula and the protected-
		// destination ceremony) BEFORE any source secret is opened. A
		// destination refused here lands ahead of openSourceMaterial's ceremony
		// gate, so a refused copy opens no material and writes no disclosure
		// record. The ceremony is consumed here, once per protected destination;
		// phase 2 must not re-run it, so it records which destinations were
		// protected and cleared.
		for _, destID := range req.DestinationEnvironmentIDs {
			destScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(destID)}
			// Phase 2 publishes each destination, so that is refused here too.
			if _, err := az.Authorize(ctx, caller, authz.OpValuePublish, destScope); err != nil {
				return copyPrepared{}, err
			}
			gate := ceremonyGate(ctx, s.Auth, az, caller, disclosureIntent(PurposePublish, destID))
			protected, generation, err := authorizeDestination(ctx, r, az, caller, destScope,
				req.ConfirmProtected, plan.hasConfig, len(plan.secretKeyIDs) > 0, plan.keyIDs, gate)
			if err != nil {
				return copyPrepared{}, err
			}
			prep.protectedAtPreflight[destID] = protected
			prep.protectionGeneration[destID] = generation
		}
		// Copy reads live cells, so template preflight uses the live declarations
		// and config values too. A delivery snapshot can predate either one.
		prep.templateKey, err = copySourceTemplateKey(ctx, r, sealer, plan)
		if err != nil {
			return copyPrepared{}, err
		}
		for _, destID := range req.DestinationEnvironmentIDs {
			destScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(destID)}
			if err := requireDestinationParameters(ctx, r, az, caller, destScope, prep.templateKey); err != nil {
				return copyPrepared{}, err
			}
		}
		// The SOURCE ceremony. A copy carries `reveal(source E)` in the locked
		// formula, so it takes the same enumerated-key ceremony a cell reveal
		// does — including copy-without-display, which discloses to a
		// destination rather than to a screen and is a disclosure either way.
		prep.material, err = openCopySourcePlan(ctx, r, az, caller, sealer, sourceScope, plan, copyOpCopy,
			ceremonyGate(ctx, s.Auth, az, caller, disclosureIntent(PurposeCopy, req.SourceEnvironmentID)))
		if err != nil {
			return copyPrepared{}, err
		}
		// Refuse forbidden keys and invalid values for every destination now,
		// so phase 2 fails only on a race or a fault, not on the request.
		for _, destID := range req.DestinationEnvironmentIDs {
			destScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(destID)}
			if err := forEachMaterialLeg(prep.material, func(op authz.Operation, material []sourceValue) error {
				return withDestination(ctx, r, az, caller, op, destScope, func(p authz.Proof, _ bool) error {
					return checkMaterial(ctx, r, p, destID, material)
				})
			}); err != nil {
				return copyPrepared{}, err
			}
		}
		// Run every publish check on each destination's resulting state too, so
		// a refusal that depends on the whole environment (a key group's
		// all-or-none presence, the parameter contract and render caps, the
		// storage high-water) refuses before any destination is written.
		// Destinations commit in request order, so the storage check runs on the
		// running total: an earlier destination's shrink makes room for a later one.
		var projectedStorage int64
		applies := copyApplies(prep.material)
		for _, destID := range req.DestinationEnvironmentIDs {
			destScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(destID)}
			p, err := az.Authorize(ctx, caller, authz.OpValuePublish, destScope)
			if err != nil {
				return copyPrepared{}, err
			}
			groups, err := (&groupIndexPhase{}).snapshot(ctx, r.Catalogue(), p)
			if err != nil {
				return copyPrepared{}, err
			}
			if _, err := resolvePublish(ctx, r, p, sealer, destScope, applies, tightenedStorageLimit(s.ProjectStorageHighWater), groups, nil, &projectedStorage); err != nil {
				return copyPrepared{}, nameRefusedEnvironment(ctx, r, az, caller, destScope, err)
			}
		}
		// The per-request findings cap is a request refusal too. Copy findings
		// are never dismissable, so every destination repeats the same count.
		if s.Scan != nil {
			perDestination := 0
			for _, m := range prep.material.config {
				matches, err := s.Scan.Scan(ctx, []byte(schema.Normalize(m.plaintext)))
				if err != nil {
					return copyPrepared{}, err
				}
				perDestination += len(matches)
			}
			if perDestination*len(req.DestinationEnvironmentIDs) > MaxRequestFindings {
				return copyPrepared{}, errFindingCap
			}
		}
		return prep, nil
	})
	if err != nil {
		return CopyResult{}, err
	}

	// Phase 2. Each destination commits on its own; a failure leaves earlier
	// destinations written, and a repeat copies to every destination again.
	// It refuses only on a change made since phase 1, a fault, or the storage
	// high-water crossed by this copy's own earlier destinations.
	var out CopyResult
	findingCount := 0 // MaxRequestFindings stays a per-request bound across destinations.
	for _, destID := range req.DestinationEnvironmentIDs {
		destScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(destID)}
		wasProtected := prep.protectedAtPreflight[destID]
		if s.CopyProbe != nil {
			s.CopyProbe(ctx)
		}
		result, err := sealedWriteResult(ctx, s.DB, s.Keyring, scope, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, projectSealer sealerFunc) (copyDestinationResult, error) {
			result := copyDestinationResult{findingCount: findingCount}
			caller, err := actor.resolve(ctx, az, time.Now().UTC())
			if err != nil {
				return copyDestinationResult{}, err
			}
			// The plaintext outlives phase 1's proofs, so the source legs are
			// authorized again before it is written anywhere. A key whose
			// classification changed since phase 1 would be written through the
			// wrong leg, so that refuses the rest of the copy.
			plan, err := resolveCopySourcePlan(ctx, r, az, caller, sourceScope, req.KeyNames)
			if err != nil {
				return copyDestinationResult{}, err
			}
			sealer, err := projectSealer(plan.readProof)
			if err != nil {
				return copyDestinationResult{}, err
			}
			if !slices.Equal(plan.keyIDs, prep.keyIDs) || !slices.Equal(plan.secretKeyIDs, prep.secretKeyIDs) {
				return copyDestinationResult{}, fmt.Errorf("%w: a copied key changed while the copy ran; repeat the request", domain.ErrConflict)
			}
			// Write under the keys as they are now, so the destination checks
			// see a declaration or forbidden rule changed since phase 1.
			current := map[string]store.CatalogueKey{}
			for _, cell := range slices.Concat(plan.config, plan.secret) {
				current[cell.key.ID] = cell.key
			}
			rekey := func(in []sourceValue) []sourceValue {
				out := make([]sourceValue, len(in))
				for i, m := range in {
					out[i] = sourceValue{key: current[m.key.ID], plaintext: m.plaintext}
				}
				return out
			}
			material := materialSet{config: rekey(prep.material.config), secret: rekey(prep.material.secret)}
			if len(material.secret) > 0 {
				if _, err := az.Authorize(ctx, caller, authz.OpValueCopySource, sourceScope); err != nil {
					return copyDestinationResult{}, err
				}
			}
			// Re-clear the destination under this transaction's project lock.
			// The ceremony is not run again, and a machine's confirmation counts
			// only for a destination already protected in phase 1: one that
			// became protected since, or whose protection flipped since, is
			// refused for every caller.
			protectedNow, generationNow, err := authorizeDestination(ctx, r, az, caller, destScope,
				req.ConfirmProtected && wasProtected, prep.hasConfig, len(prep.secretKeyIDs) > 0, prep.keyIDs,
				func([]string) error {
					if wasProtected {
						return nil
					}
					return ProtectedDestinationRefusal(destScope.Env)
				})
			if err != nil {
				return copyDestinationResult{}, err
			}
			if protectedNow && generationNow != prep.protectionGeneration[destID] {
				return copyDestinationResult{}, ProtectedDestinationRefusal(destScope.Env)
			}
			// Without declared parameters a template would publish as a literal.
			if err := requireDestinationParameters(ctx, r, az, caller, destScope, prep.templateKey); err != nil {
				return copyDestinationResult{}, err
			}
			// Another publisher may have committed since phase 1, so judge this
			// destination on the live total again, under the project lock the
			// re-clearance above took and with the snapshot it will publish.
			p, err := az.Authorize(ctx, caller, authz.OpValuePublish, destScope)
			if err != nil {
				return copyDestinationResult{}, err
			}
			groups, err := (&groupIndexPhase{}).snapshot(ctx, r.Catalogue(), p)
			if err != nil {
				return copyDestinationResult{}, err
			}
			if _, err := resolvePublish(ctx, r, p, sealer, destScope, copyApplies(material),
				tightenedStorageLimit(s.ProjectStorageHighWater), groups, nil, new(int64)); err != nil {
				return copyDestinationResult{}, nameRefusedEnvironment(ctx, r, az, caller, destScope, err)
			}
			result.copied, result.findings, err = applyMaterial(ctx, r, az, caller, sealer, s.Keyring, s.Scan, destScope,
				req.SourceEnvironmentID, material, operation, &result.findingCount)
			if err != nil {
				return copyDestinationResult{}, err
			}
			result.published, err = republish(ctx, r, az, caller, sealer, s.Keyring, destScope,
				store.CanonTime(time.Now()), operation, &groupIndexPhase{})
			if err != nil {
				return copyDestinationResult{}, err
			}
			return result, nil
		})
		if err != nil {
			if len(out.Copied) > 0 {
				err = &CopyPartialError{Result: out, Err: err}
			}
			return CopyResult{}, err
		}
		findingCount = result.findingCount
		out.Copied = append(out.Copied, result.copied...)
		out.Findings = append(out.Findings, result.findings...)
		s.Advisory.published(scope, []PublishedEnvironment{result.published})
	}
	return out, nil
}

// copyApplies is the publish selection a copy's material makes in a destination.
func copyApplies(m materialSet) []pendingApply {
	applies := make([]pendingApply, 0, len(m.config)+len(m.secret))
	for _, v := range slices.Concat(m.config, m.secret) {
		applies = append(applies, pendingApply{keyID: v.key.ID, set: true, value: v.plaintext})
	}
	return applies
}

// copyPrepared is what Copy's first phase hands to its per-destination writes.
// It holds no proof: each destination's transaction authorizes again.
type copyPrepared struct {
	keyIDs       []string
	secretKeyIDs []string
	hasConfig    bool
	material     materialSet
	// templateKey names a copied config key that uses template syntax, "" when none does.
	templateKey string
	// protectedAtPreflight names the destinations phase 1 found protected and
	// cleared, by ceremony for a person or by confirmation for a machine.
	protectedAtPreflight map[string]bool
	// protectionGeneration is each destination's protection generation when
	// phase 1 cleared it; a later flip of protection voids that clearance even
	// when the destination is protected again.
	protectionGeneration map[string]int64
}

// copyDestinationResult is one destination's committed share of a copy.
type copyDestinationResult struct {
	copied       []CopiedValue
	findings     []Finding
	findingCount int
	published    PublishedEnvironment
}

// requireDestinationParameters refuses a copy carrying templateKey, a config
// key that uses template syntax, into a destination that declares no
// environment parameters. An empty templateKey passes.
func requireDestinationParameters(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	destScope domain.Scope, templateKey string) error {
	if templateKey == "" {
		return nil
	}
	p, err := az.Authorize(ctx, caller, authz.OpValueCopyDestinationConfig, destScope)
	if err != nil {
		return err
	}
	declarations, err := environmentParameters(ctx, r.Environments(), p)
	if err != nil {
		return err
	}
	if len(declarations) == 0 {
		return invalidDetail("key %q uses template syntax; declare destination environment parameters before copying", templateKey)
	}
	return nil
}

// authorizeDestination clears one copy destination up front: the destination
// legs the material requires (config, secret, or both) and the protected-
// environment ceremony, writing NOTHING. Running it for every destination
// before openSourceMaterial is what keeps the disclosure trail truthful — a
// destination refusal lands before any secret is opened. Each leg is authorized
// only where its classification is present, preserving the non-empty-batch rule
// the copy formula split depends on. Copy calls it again in each destination's
// own write transaction, with a gate that runs no ceremony.
func authorizeDestination(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	destScope domain.Scope, confirmProtected, hasConfig, hasSecret bool, allKeyIDs []string,
	protectedGate discloseGate) (protected bool, generation int64, err error) {
	var legs []authz.Operation
	if hasConfig {
		legs = append(legs, authz.OpValueCopyDestinationConfig)
	}
	if hasSecret {
		legs = append(legs, authz.OpValueCopyDestination)
	}
	for i, op := range legs {
		if err := withDestination(ctx, r, az, caller, op, destScope, func(p authz.Proof, isProtected bool) error {
			if i == 0 {
				protected = isProtected
				settings, err := r.Environments().Settings(ctx, p)
				if err != nil {
					return err
				}
				generation = settings.ProtectionGeneration
				_, covered, err := r.Approvals().CoveringPolicy(ctx, p, string(destScope.Env))
				if err != nil {
					return err
				}
				if covered {
					return errApprovalRequiredFor(destScope.Env)
				}
			}
			return nil
		}); err != nil {
			return false, 0, err
		}
	}
	if !protected {
		return false, 0, nil
	}
	// THE PROTECTED-DESTINATION DECISION, made exactly once per destination and
	// over EVERY key the copy carries — `config` included.
	//
	// A machine gets the ADR's explicit plan field: "an explicit field in the
	// immutable plan… never an interactive prompt". A HUMAN gets the ceremony,
	// and the boolean is not an alternative for them — a caller-supplied `true`
	// is the one thing that must never satisfy protection, or the UI can delete
	// the guard by sending a constant. That was the hole: the ceremony hung on
	// the secret leg, so a config-only copy into a protected environment went
	// through on the flag alone.
	if skipsCeremony(caller) {
		if !confirmProtected {
			return true, generation, ProtectedDestinationRefusal(destScope.Env)
		}
		return true, generation, nil
	}
	if protectedGate == nil {
		return true, generation, ProtectedDestinationRefusal(destScope.Env)
	}
	return true, generation, protectedGate(allKeyIDs)
}

// sourceValue is one piece of source material, carried in memory between the
// source read and the destination write. The PLAINTEXT is here because the
// ciphertext cannot be reused: the destination row has a different id, a
// different environment and therefore a different AAD, so duplication is
// always decrypt-and-reseal.
type sourceValue struct {
	key       store.CatalogueKey
	plaintext string
}

// materialSet splits what is being duplicated by classification, because the
// two halves carry different authorization stories end to end.
//
// THE SPLIT IS FORCED, not chosen. Grants inherit DOWNWARD only, so `reveal`
// on an environment that does not exist yet can come only from a
// project-or-wider grant — which necessarily covers every source environment
// in that project. Were `config` material to need destination `reveal` too, a
// clone's source gate could never fail while its destination gate passed, and
// the flat-model ADR's "otherwise creation proceeds and the uncopied secrets
// land `absent`, enumerated by name" — with mvp-boundary C2's clone abort —
// would be text describing an unreachable state. The gate is classification-
// scoped in its own wording ("begin delivering a **`secret`** value occurrence
// the publisher did not supply"), and the permission-model ADR files `config` values
// under `read`.
type materialSet struct {
	config []sourceValue
	secret []sourceValue
}

func (m materialSet) empty() bool { return len(m.config) == 0 && len(m.secret) == 0 }

// sourceCell is one resolved-but-unopened piece of source material. Resolution
// first records the key; loading later adds its ciphertext row without
// decrypting. Splitting those phases lets explicit copy authorize destinations
// before acquiring source material, while clone can run its born-invalid abort
// before any plaintext is touched or disclosure event is written.
type sourceCell struct {
	key   store.CatalogueKey
	entry store.ValueEntry
}

func sourceCellKeyIDs(cells []sourceCell) []string {
	ids := make([]string, 0, len(cells))
	for _, cell := range cells {
		ids = append(ids, cell.key.ID)
	}
	return ids
}

// copySourcePlan is the transaction-local representation shared by resolution,
// destination preflight, source loading, and opening: cells, classification
// facts and key ids in request order, clone-only skipped names, and required
// proofs. It never contains plaintext.
type copySourcePlan struct {
	config       []sourceCell
	secret       []sourceCell
	hasConfig    bool
	keyIDs       []string
	secretKeyIDs []string
	skipped      []string
	readProof    authz.Proof
	revealProof  authz.Proof // non-nil iff at least one secret cell is planned
}

// copySourceTemplateKey inspects only live config cells under the source read.
// Secret cells remain unopened until every destination preflight has passed.
// The predicate matches validateValueWithParameters, including escaped syntax:
// without declarations the same bytes are literals and can copy unchanged.
func copySourceTemplateKey(ctx context.Context, r store.Repos, sealer *crypto.ProjectSealer, plan copySourcePlan) (string, error) {
	declarations, err := environmentParameters(ctx, r.Environments(), plan.readProof)
	if err != nil || len(declarations) == 0 {
		return "", err
	}
	entries, err := r.Values().ListForKeys(ctx, plan.readProof, sourceCellKeyIDs(plan.config))
	if err != nil {
		return "", err
	}
	for _, cell := range plan.config {
		entry, ok := entries[cell.key.ID]
		if !ok {
			return "", domain.ErrNotFound
		}
		value, err := openCell(sealer, entry)
		if err != nil {
			return "", err
		}
		if strings.Contains(value, "${") {
			return cell.key.Name, nil
		}
	}
	return "", nil
}

// copySourceKeyResolver snapshots the source catalogue once, then resolves
// every requested name against that snapshot. The injectable list function is
// the query-count seam: one plan performs one catalogue query regardless of
// how many names it carries.
type copySourceKeyResolver struct {
	list func(context.Context, authz.Proof) ([]store.CatalogueKey, error)
}

func catalogueCopySourceKeyResolver(cat store.CatalogueReader) copySourceKeyResolver {
	return copySourceKeyResolver{list: cat.List}
}

func resolvedCopySourceKeyResolver(keys []store.CatalogueKey) copySourceKeyResolver {
	return copySourceKeyResolver{
		list: func(context.Context, authz.Proof) ([]store.CatalogueKey, error) { return keys, nil },
	}
}

func (r copySourceKeyResolver) resolve(ctx context.Context, p authz.Proof, names []string) ([]store.CatalogueKey, error) {
	keys, err := r.list(ctx, p)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]store.CatalogueKey, len(keys))
	for _, key := range keys {
		byName[key.Name] = key
	}
	resolved := make([]store.CatalogueKey, 0, len(names))
	for _, name := range names {
		key, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("%w: no key %q is declared in this project", domain.ErrNotFound, name)
		}
		resolved = append(resolved, key)
	}
	return resolved, nil
}

// resolveCopySourcePlan resolves and classifies every named source key once,
// opening and loading NOTHING. Explicit copy runs destination preflight against
// this metadata-only plan before openCopySourcePlan acquires source proofs or
// ciphertext. Clone reuses its existing catalogue snapshot at the same seam.
func resolveCopySourcePlan(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	sourceScope domain.Scope, keyNames []string) (copySourcePlan, error) {
	readProof, err := az.Authorize(ctx, caller, authz.OpValueList, sourceScope)
	if err != nil {
		return copySourcePlan{}, err
	}
	return resolveCopySourcePlanWithResolver(ctx, readProof, keyNames,
		catalogueCopySourceKeyResolver(r.Catalogue()))
}

func resolveCopySourcePlanWithResolver(ctx context.Context, readProof authz.Proof, keyNames []string,
	resolver copySourceKeyResolver) (copySourcePlan, error) {
	plan := copySourcePlan{readProof: readProof}
	keys, err := resolver.resolve(ctx, readProof, keyNames)
	if err != nil {
		return plan, err
	}
	for _, key := range keys {
		plan.keyIDs = append(plan.keyIDs, key.ID)
		if key.Classification == string(schema.Secret) {
			plan.secretKeyIDs = append(plan.secretKeyIDs, key.ID)
			plan.secret = append(plan.secret, sourceCell{key: key})
			continue
		}
		plan.hasConfig = true
		plan.config = append(plan.config, sourceCell{key: key})
	}
	return plan, nil
}

// loadCopySourcePlan acquires the source proof and ciphertext rows, still
// opening no plaintext. Explicit copy calls it only from openCopySourcePlan,
// after every destination passed. Clone calls it before its born-invalid abort
// because that abort must know which secret cells can actually land.
//
// tolerateGateFailure is clone-only: source-gate refusal enumerates secrets as
// skipped, and absent source cells are omitted. Explicit copy returns either
// condition as a refusal.
func loadCopySourcePlan(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	sourceScope domain.Scope, plan copySourcePlan, tolerateGateFailure bool) (copySourcePlan, error) {
	entries, err := r.Values().ListForKeys(ctx, plan.readProof, sourceCellKeyIDs(plan.config))
	if err != nil {
		return plan, err
	}
	config := make([]sourceCell, 0, len(plan.config))
	for _, cell := range plan.config {
		entry, ok := entries[cell.key.ID]
		if !ok {
			if tolerateGateFailure {
				continue
			}
			return plan, fmt.Errorf("%w: key %q is absent in the source environment",
				domain.ErrNotFound, cell.key.Name)
		}
		cell.entry = entry
		config = append(config, cell)
	}
	plan.config = config
	if len(plan.secret) == 0 {
		return plan, nil
	}
	// The source-material gate, evaluated only because secret material is in
	// play. Its refusal is the whole operation's refusal for an explicit copy,
	// and a narrowing for a clone.
	revealProof, gateErr := az.Authorize(ctx, caller, authz.OpValueCopySource, sourceScope)
	if gateErr != nil {
		if !tolerateGateFailure {
			return plan, gateErr
		}
		plan.skipped = make([]string, 0, len(plan.secret))
		for _, cell := range plan.secret {
			plan.skipped = append(plan.skipped, cell.key.Name)
		}
		plan.secret = nil
		return plan, nil
	}
	plan.revealProof = revealProof
	// Its own read, never merged with the config one: secret ciphertext is
	// loaded only under the reveal proof.
	entries, err = r.Values().ListForKeys(ctx, revealProof, sourceCellKeyIDs(plan.secret))
	if err != nil {
		return plan, err
	}
	secret := make([]sourceCell, 0, len(plan.secret))
	for _, cell := range plan.secret {
		entry, ok := entries[cell.key.ID]
		if !ok {
			// A secret named by the clone's key list but absent at source (gate
			// passed): neither copied nor skipped. It lands nowhere, and the
			// stranded computation in cloneInto is what decides whether that is
			// fatal — this plan just declines to open a cell that holds nothing.
			if tolerateGateFailure {
				continue
			}
			return plan, fmt.Errorf("%w: key %q is absent in the source environment",
				domain.ErrNotFound, cell.key.Name)
		}
		cell.entry = entry
		secret = append(secret, cell)
	}
	plan.secret = secret
	return plan, nil
}

// openCopySourcePlan is explicit copy's sole source consumer. It runs only
// after destination preflight, loads ciphertext under source proofs, performs
// the source ceremony, decrypts, and records disclosures in that order.
func openCopySourcePlan(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	sealer *crypto.ProjectSealer, sourceScope domain.Scope, plan copySourcePlan,
	surface string, gate discloseGate) (materialSet, error) {
	loaded, err := loadCopySourcePlan(ctx, r, az, caller, sourceScope, plan, false)
	if err != nil {
		return materialSet{}, err
	}
	return openSourceMaterial(ctx, r, sealer, caller.Principal, loaded, surface, gate)
}

// openSourceMaterial decrypts a preflight's planned cells into a materialSet and
// records the source-side disclosure — one EventValueRevealed per `secret` cell
// it opens. This is the ONLY place secret plaintext leaves the sealer and the
// only place the source disclosure trail is written, so a caller that must abort does
// so against the plan (before calling this), never against opened material: a
// rollback past this point is a real fault, never an abort erasing a disclosure
// it should have stood behind. `config` opens no event — reading it discloses
// nothing beyond the `read` the caller already holds.
// The ceremony runs between the plan and the open, on EVERY caller of this
// pair: `gate` is handed the planned `secret` unit, and a refusal lands before
// the first secret ciphertext is touched, so a copy or clone whose source ceremony
// is missing opens no secret and writes no disclosure event, which is the same
// ordering the destination preflight already establishes.
func openSourceMaterial(ctx context.Context, r store.Repos, sealer *crypto.ProjectSealer,
	principal domain.PrincipalID, plan copySourcePlan, surface string, gate discloseGate) (materialSet, error) {
	var out materialSet
	if gate != nil && len(plan.secret) > 0 {
		unit := make([]string, 0, len(plan.secret))
		for _, c := range plan.secret {
			unit = append(unit, c.key.ID)
		}
		if err := gate(unit); err != nil {
			return out, err
		}
	}
	for _, c := range plan.config {
		plain, err := openCell(sealer, c.entry)
		if err != nil {
			return out, err
		}
		out.config = append(out.config, sourceValue{key: c.key, plaintext: plain})
	}
	for _, c := range plan.secret {
		plain, err := openCell(sealer, c.entry)
		if err != nil {
			return out, err
		}
		out.secret = append(out.secret, sourceValue{key: c.key, plaintext: plain})
	}
	if len(plan.secret) > 0 {
		if err := auditSourceDisclosures(ctx, r.Audit(), plan.revealProof, principal, out.secret, surface); err != nil {
			return out, err
		}
	}
	return out, nil
}

// auditSourceDisclosures records the source half of a duplication.
func auditSourceDisclosures(ctx context.Context, trail store.AuditRepo, p authz.Proof,
	principal domain.PrincipalID, material []sourceValue, surface string) error {
	cells := make([]ValueCell, 0, len(material))
	for _, m := range material {
		cells = append(cells, ValueCell{
			KeyID: m.key.ID, Name: m.key.Name,
			Classification: m.key.Classification, Set: true,
		})
	}
	return auditDisclosures(ctx, trail, p, principal, cells, surface)
}

// withDestination authorizes one destination leg, locks the project and hands
// the proof and the destination's protected flag to fn.
//
// It takes a callback rather than returning the proof because a helper that
// returns a proof has to return SOMETHING on the error path, and the only
// value available is a nil Proof — the one forgeable value the proof guard
// refuses outright. Handing the proof to a callback never constructs one.
// It reports the destination's PROTECTED flag to the callback rather than
// deciding on it: the decision is one per destination and belongs where the
// whole batch is known (authorizeDestination), not once per classification
// leg. The project row is locked for the rest of the transaction here, so the
// flag this reports cannot move underneath a later step in the same
// transaction. Copy writes each destination in a later transaction, so it
// re-clears the destination there (Copy, phase 2).
func withDestination(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	op authz.Operation, destScope domain.Scope, fn func(authz.Proof, bool) error) error {
	p, err := az.Authorize(ctx, caller, op, destScope)
	if err != nil {
		return err
	}
	if err := r.Projects().Lock(ctx, p); err != nil {
		return err
	}
	settings, err := r.Environments().Settings(ctx, p)
	if err != nil {
		return err
	}
	return fn(p, settings.Protected)
}

// applyMaterial writes one destination's share, one leg per classification and
// each leg authorized ONLY where it carries something: a config-only copy must
// never evaluate the reveal-gated destination operation, or the unreachability
// the split exists to avoid comes straight back.
func applyMaterial(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	sealer *crypto.ProjectSealer, kr *crypto.Keyring, rs *scanning.Ruleset, destScope domain.Scope, sourceEnvID string,
	material materialSet, operation string, total *int) ([]CopiedValue, []Finding, error) {
	var out []CopiedValue
	var findings []Finding
	err := forEachMaterialLeg(material, func(op authz.Operation, legMaterial []sourceValue) error {
		// The protected decision was made and CONSUMED in the preflight; a
		// protected window authorises exactly one decision, so re-deciding here
		// would be a double-spend.
		return withDestination(ctx, r, az, caller, op, destScope, func(p authz.Proof, _ bool) error {
			copied, f, err := writeMaterial(ctx, r, p, sealer, kr, rs, caller, destScope, sourceEnvID, legMaterial, operation, total)
			out = append(out, copied...)
			findings = append(findings, f...)
			return err
		})
	})
	return out, findings, err
}

// forEachMaterialLeg calls fn once per classification that carries material,
// with the destination operation that classification needs. A config-only copy
// must never evaluate the reveal-gated destination operation.
func forEachMaterialLeg(material materialSet, fn func(authz.Operation, []sourceValue) error) error {
	legs := []struct {
		op       authz.Operation
		material []sourceValue
	}{
		{authz.OpValueCopyDestinationConfig, material.config},
		{authz.OpValueCopyDestination, material.secret},
	}
	for _, leg := range legs {
		if len(leg.material) == 0 {
			continue
		}
		if err := fn(leg.op, leg.material); err != nil {
			return err
		}
	}
	return nil
}

// checkMaterial refuses material that one destination cannot accept: a key the
// destination forbids, or a value its parameters make invalid. It writes nothing.
func checkMaterial(ctx context.Context, r store.Repos, p authz.Proof, destID string, material []sourceValue) error {
	presence, err := r.Catalogue().ListPresence(ctx, p)
	if err != nil {
		return err
	}
	declarations, err := environmentParameters(ctx, r.Environments(), p)
	if err != nil {
		return err
	}
	for _, m := range material {
		if err := checkNotForbidden(m.key, presenceOfKey(m.key, presence), destID); err != nil {
			return err
		}
		if err := validateValueWithParameters(m.key, m.plaintext, declarations); err != nil {
			return err
		}
	}
	return nil
}

// writeMaterial re-seals every piece of material into one destination and
// records one event per key. The ciphertext is never carried over: the
// destination row has its own id, its own environment and therefore its own
// AAD, so duplication is always decrypt-and-reseal (encryption-model ADR).
func writeMaterial(ctx context.Context, r store.Repos, p authz.Proof, sealer *crypto.ProjectSealer,
	kr *crypto.Keyring, rs *scanning.Ruleset, caller authz.Identity, destScope domain.Scope, sourceEnvID string,
	material []sourceValue, operation string, total *int) ([]CopiedValue, []Finding, error) {
	destID := string(destScope.Env)
	// Copy already checked this in its first phase; check again because the
	// destination may have changed since.
	if err := checkMaterial(ctx, r, p, destID, material); err != nil {
		return nil, nil, err
	}
	out := make([]CopiedValue, 0, len(material))
	var findings []Finding
	writes := make([]cellWrite, 0, len(material))
	events := make([]audit.Event, 0, len(material))
	for _, m := range material {
		writes = append(writes, cellWrite{keyID: m.key.ID, value: m.plaintext})
		ev, err := domainEvent(ctx, audit.EventValueCopied, caller.Principal,
			audit.Object{Type: "key", ID: m.key.ID}, audit.Payload{
				"key_id":                m.key.ID,
				"name":                  audit.SanitizeFreeText(m.key.Name),
				"classification":        m.key.Classification,
				"source_environment_id": sourceEnvID,
				"operation":             operation,
			})
		if err != nil {
			return nil, nil, err
		}
		// Surface-1 warn (#74), warn-only: a copied/cloned CONFIG value is
		// scanned (scanConfigValue no-ops on a secret key). The config leg runs
		// under OpValueCopyDestinationConfig, which licenses finding_warned.
		f, warned, err := scanConfigValue(ctx, r, p, kr, rs, destScope, m.key.ID,
			m.key.Classification, []byte(schema.Normalize(m.plaintext)), surfaceValueWrite,
			caller.Principal, nil, false, total)
		if err != nil {
			return nil, nil, err
		}
		events = append(append(events, ev), warned...)
		findings = append(findings, f...)
		out = append(out, CopiedValue{KeyName: m.key.Name, DestinationEnvironment: destID})
	}
	if _, err := putCells(ctx, r, p, sealer, destScope, caller.Principal, time.Now(), writes); err != nil {
		return nil, nil, err
	}
	return out, findings, r.Audit().InsertTenant(ctx, p, events...)
}

// cloneInto is clone-at-creation's value half, running in the transaction that
// created the destination environment (hierarchy.go's Environments.Clone).
//
// The preflight the ADR requires, in order. Steps 1–3 resolve and abort against
// a PLAN (planSourceMaterial) that opens no plaintext and writes no disclosure
// event; only step 4, reached once no abort can fire, opens the material and
// records the disclosures — so an aborted clone rolls back nothing it opened:
//
//  1. `config` values copy FREELY — freely meaning without the reveal gate on
//     either side, not without authorization: reading them needs `read(source)`
//     and writing them needs `publish(destination)`.
//  2. `secret` values copy only where the source-material gate passes. A caller
//     without `reveal(source)` is not refused the creation — the gate is
//     evaluated and its failure narrows what moves, which is the ADR's
//     "otherwise creation proceeds and the uncopied secrets land absent,
//     enumerated by name".
//  3. A `secret` that would be ABSENT in the new environment and is
//     `required_in` it ABORTS the creation, naming the keys — whether the
//     source-material gate blocked it OR the source never held it. Only a
//     `mode: all` rule can reach a brand-new environment (an explicit list could
//     not have named an id that did not exist), and an environment born invalid
//     is the partially-valid creation the atomicity rule forbids.
//  4. The planned material is opened and its source disclosures written, then
//     each destination leg copies its share.
func cloneInto(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	sealer *crypto.ProjectSealer, kr *crypto.Keyring, rs *scanning.Ruleset, scope domain.Scope, sourceEnvID, destEnvID string,
	gate discloseGate) (CloneResult, error) {
	var out CloneResult
	sourceScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(sourceEnvID)}
	destScope := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(destEnvID)}

	// Everything the source environment holds, named: a clone copies the whole
	// environment, so its key list IS the source's `set` cells.
	readProof, err := az.Authorize(ctx, caller, authz.OpValueList, sourceScope)
	if err != nil {
		return out, err
	}
	// Clone cannot declare parameters on its new destination before its first
	// publication. Refuse live parameter declarations explicitly; do not let
	// a template silently become a literal in a zero-declaration destination.
	declarations, err := environmentParameters(ctx, r.Environments(), readProof)
	if err != nil {
		return out, err
	}
	if len(declarations) > 0 {
		return out, invalidDetail("cannot clone a parameterized environment; create the destination, declare its parameters and copy explicitly")
	}
	present, err := r.Values().List(ctx, readProof)
	if err != nil {
		return out, err
	}
	keys, err := r.Catalogue().List(ctx, readProof)
	if err != nil {
		return out, err
	}
	nameByID := map[string]store.CatalogueKey{}
	for _, k := range keys {
		nameByID[k.ID] = k
	}
	names := make([]string, 0, len(present))
	for _, entry := range present {
		if key, ok := nameByID[entry.KeyID]; ok {
			names = append(names, key.Name)
		}
	}
	slices.Sort(names)

	// PREFLIGHT ONLY — resolve the gate and what would land WITHOUT decrypting
	// anything or writing a disclosure event. The born-invalid abort below runs
	// against the resolved-and-loaded plan, so an aborted clone rolls back
	// nothing it opened: the
	// OpValueCopySource promise is one durable disclosure event per secret
	// OPENED, and a secret the abort strands is never opened.
	plan, err := resolveCopySourcePlanWithResolver(ctx, readProof, names, resolvedCopySourceKeyResolver(keys))
	if err != nil {
		return out, err
	}
	plan, err = loadCopySourcePlan(ctx, r, az, caller, sourceScope, plan, true)
	if err != nil {
		return out, err
	}
	slices.Sort(plan.skipped)
	out.UncopiedSecrets = plan.skipped

	// The abort, BEFORE anything is opened or written: a `mode: all` required
	// SECRET that would be absent in the new environment leaves it born invalid,
	// which the atomicity rule forbids. "Absent" is the superset the ADR names,
	// reached two ways and BOTH must abort: the source-material gate blocked the
	// secret (it is in `plan.skipped`), OR the source never held it at all (it is
	// not among the source's `set` cells, so the plan never saw it and it is
	// neither planned nor skipped). Deciding on what will actually LAND — the
	// secret cells about to be opened — catches both without enumerating the causes.
	landed := make(map[string]bool, len(plan.secret))
	for _, c := range plan.secret {
		landed[c.key.Name] = true
	}
	presence, err := r.Catalogue().ListPresence(ctx, plan.readProof)
	if err != nil {
		return out, err
	}
	var stranded []string
	for _, key := range keys {
		if key.Classification != string(schema.Secret) || landed[key.Name] {
			continue
		}
		if presenceOfKey(key, presence).Required.Covers(destEnvID) {
			stranded = append(stranded, key.Name)
		}
	}
	slices.Sort(stranded)
	if len(stranded) > 0 {
		return CloneResult{}, invalidDetail(
			"cloning %s would leave required secret(s) absent in the new environment: %s",
			sourceEnvID, strings.Join(stranded, ", "))
	}

	// Preflight passed — NOW open the planned material and write the source-side
	// disclosure events. Any failure past here is a genuine fault where rollback
	// is correct, not an abort erasing a disclosure it had already written.
	material, err := openSourceMaterial(ctx, r, sealer, caller.Principal, plan, copyOpClone, gate)
	if err != nil {
		return out, err
	}
	if material.empty() {
		return out, nil
	}
	// A brand-new environment cannot be protected — the flag is set after
	// creation — so the ceremony has nothing to confirm here.
	total := 0
	copied, findings, err := applyMaterial(ctx, r, az, caller, sealer, kr, rs, destScope, sourceEnvID, material, copyOpClone, &total)
	if err != nil {
		return CloneResult{}, err
	}
	for _, c := range copied {
		out.Copied = append(out.Copied, c.KeyName)
	}
	out.Findings = findings
	return out, nil
}
