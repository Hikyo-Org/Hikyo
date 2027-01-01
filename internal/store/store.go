// Package store owns datastore access. All generated query code sits behind
// per-aggregate repository interfaces here — no service code ever sees a pgx
// or sqlite type. Canonical cross-engine semantics are fixed in this package:
// timestamps UTC (RFC 3339 text on sqlite, timestamptz on postgres, both
// truncated to microseconds), booleans as integers on sqlite, JSON as text
// validated at the boundary.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "modernc.org/sqlite"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

type Engine string

const (
	EngineSQLite   Engine = "sqlite"
	EnginePostgres Engine = "postgres"
)

// Config selects and locates the datastore. Exactly one of Path (sqlite) or
// DSN (postgres) is used, per Engine.
type Config struct {
	Engine          Engine
	Path            string
	DSN             string
	PostgresPoolMax int32           // zero selects DSN pool_max_conns or the locked default
	SQLiteDriver    string          // optional database/sql driver name for test instrumentation
	PostgresTracer  pgx.QueryTracer // optional pgx tracer for test instrumentation
}

// Org is the tenancy boundary. Creation, listing and counting are
// instance-scoped (cross-tenant by definition: a create has no parent tenant
// and an enumeration spans all of them). Every BY-ID operation is tenant-owned
// at org depth — the addressed id comes from the proof's chain like any other
// tenant address, which is what makes an org the caller may not reach
// indistinguishable from one that does not exist (#48, mvp-boundary C1).
type Org struct {
	ID        string
	Name      string
	Active    bool
	Metadata  jsontext.Value
	CreatedAt time.Time
	Retention RetentionPolicy
	// Origin is how the org came to exist (#585 d8): `manual` (an operator's
	// org.create) or `registration` (a sign-up). Empty on create means manual.
	// RegistrationPolicyID is the minting policy's id, a trail pointer with no
	// foreign key; empty for a manual org.
	Origin               string
	RegistrationPolicyID string
	// Identity is the chrome identity (hue, short mark, image version). The
	// image bytes are never part of the row: they are read by GetIdentityImage
	// only, so lists stay small.
	Identity ChromeIdentity
}

// ChromeIdentity is the editable avatar of an org or project. Mark nil means
// "derive the monogram from the name"; ImageVersion nil means no uploaded image.
type ChromeIdentity struct {
	Hue          int
	Mark         *string
	ImageVersion *string
}

// ChromeImage is an uploaded avatar: the stored bytes with the exact content
// type they were validated under and their content-hash version.
type ChromeImage struct {
	Bytes       []byte
	ContentType string
	Version     string
}

// DefaultChromeHue is the hue every row carries until someone edits it.
const DefaultChromeHue = 195

// Project is a tenant-owned aggregate (chain: org). OrgID appears on reads
// only; writes bind it from the proof.
type Project struct {
	ID                string
	OrgID             string
	Name              string
	CreatedAt         time.Time
	RetentionOverride *RetentionPolicy
	// DefinitionsSource is `db` or `git` (#70). In `git` the definition-write
	// chokepoint refuses every ordinary edit and only definitions apply writes.
	DefinitionsSource string
	// MachineReveal is the per-project machine-reveal opt-in (source-of-truth
	// ADR). False (the default) means no machine principal may be granted
	// `reveal` here and no machine fetch delivers secret plaintext, whatever
	// grant rows exist.
	MachineReveal bool
	// Identity is the chrome identity, as on Org.
	Identity ChromeIdentity
}

// RetentionPolicy is the stored keep-if-either payload policy. Unlimited is
// valid only on an organization row; project overrides are always bounded.
type RetentionPolicy struct {
	Unlimited     bool
	MaxAge        time.Duration
	LastRevisions int64
}

// NewProject carries the caller-suppliable fields of a project insert. It
// deliberately has no chain fields: the org id is bound from the proof by
// the repository layer, so caller arguments structurally cannot reach the
// chain columns (tenant-isolation ADR § row shape and lookup discipline).
type NewProject struct {
	ID        string
	Name      string
	CreatedAt time.Time
}

// Environment is a tenant-owned aggregate (chain: org, project).
//
// DisplayOrder is the user-defined display position within the project. There
// is deliberately no `base` field and no defaults layer of any kind: the
// flat-model ADR deletes both, and a dormant column would be the structure it
// forbids.
type Environment struct {
	ID           string
	OrgID        string
	ProjectID    string
	Name         string
	Note         string
	DisplayOrder int64
	CreatedAt    time.Time
}

// NewEnvironment carries the caller-suppliable fields of an environment
// insert; chain columns are bound from the proof, as with NewProject.
type NewEnvironment struct {
	ID           string
	Name         string
	Note         string
	DisplayOrder int64
	CreatedAt    time.Time
}

// Folder is a tenant-owned aggregate (chain: org, project), organizational
// only: namespace + display grouping. No folder-scoped grants exist
// (permission-model ADR) and no value ever attaches to one (domain-model), so
// the row carries its path and nothing else.
type Folder struct {
	ID        string
	OrgID     string
	ProjectID string
	Path      string
	CreatedAt time.Time
}

// NewFolder carries the caller-suppliable fields of a folder insert; chain
// columns are bound from the proof, as with NewProject.
type NewFolder struct {
	ID        string
	Path      string
	CreatedAt time.Time
}

// Every repository method takes a proof as its first argument (after ctx)
// and verifies it at the store boundary before touching any query — nil,
// foreign-transaction, ended-transaction and operation-mismatched proofs are
// rejected fail-closed. Tenant-owned aggregates take no identifiers at all:
// the addressed chain comes out of the proof, which authorize() resolved
// in this same transaction.

// OrgReader is the read side of the orgs aggregate. Get takes no id: the org
// it returns is the one the proof's chain addresses. List and Count are the
// instance-scoped enumerations and carry no address at all.
type OrgReader interface {
	Get(ctx context.Context, p authz.Proof) (Org, error)
	List(ctx context.Context, p authz.Proof) ([]Org, error)
	Count(ctx context.Context, p authz.Proof) (int64, error)
}

// OrgRepo is the full per-aggregate repository interface. Only transaction
// closures (internal/store/tx) ever hold one.
type OrgRepo interface {
	OrgReader
	// ListIDs skips the self-config filter so recovery classification runs on older source schemas.
	ListIDs(ctx context.Context, p authz.Proof) ([]domain.OrgID, error)
	Create(ctx context.Context, p authz.Proof, org Org) error
	// Rename and Delete address the org through the proof's chain. Rename
	// touches the mutable name only — identity is the immutable id, so a
	// rename never breaks a reference.
	Rename(ctx context.Context, p authz.Proof, name string) error
	// SetIdentity replaces the hue and mark; SetIdentityImage replaces the
	// uploaded image, or clears it when img is nil.
	SetIdentity(ctx context.Context, p authz.Proof, hue int, mark *string) error
	SetIdentityImage(ctx context.Context, p authz.Proof, img *ChromeImage) error
	Lock(ctx context.Context, p authz.Proof) error
	SetRetention(ctx context.Context, p authz.Proof, policy RetentionPolicy) error
	Delete(ctx context.Context, p authz.Proof) error
}

// ProjectReader is the read side of the projects aggregate.
type ProjectReader interface {
	// GetCapacity reads the project policy addressed by the resolved proof chain.
	GetCapacity(ctx context.Context, p authz.Proof) (ProjectCapacity, error)
	// Get returns the project addressed by the proof's resolved chain.
	Get(ctx context.Context, p authz.Proof) (Project, error)
	// GetIdentityImage reads the uploaded avatar bytes; ErrNotFound when the
	// project has none.
	GetIdentityImage(ctx context.Context, p authz.Proof) (ChromeImage, error)
	// List returns every project in the org the proof addresses.
	List(ctx context.Context, p authz.Proof) ([]Project, error)
	// ListIDs returns only the project ids of the org the proof addresses. It
	// selects no later-added columns, so it stays readable on a restored
	// scratch database that predates them (the upgrade drill).
	ListIDs(ctx context.Context, p authz.Proof) ([]string, error)
	// ListAll returns (org id, name) for every project on the instance,
	// under an instance-scope proof addressing no tenant. It exists for the
	// multi-instance directory (#71), whose served listing is org/project
	// names and counts across org boundaries by design. It is deliberately
	// NOT List in a loop: N tenant proofs for one operation would misreport
	// the operation in the boundary check.
	ListAll(ctx context.Context, p authz.Proof) ([]ProjectName, error)
}

// ProjectCapacity is the persisted project key-limit policy, independent of
// the instance owner policy that the service resolves.
type ProjectCapacity struct {
	KeyLimitOverride *int
	Revision         int64
}

// ProjectName is the directory listing's project row: the two fields the
// served listing may carry, and nothing more. A full Project would hand the
// caller an id and a creation time the directory has no licence to publish.
type ProjectName struct {
	OrgID string
	Name  string
}

// ProjectRepo is the full projects aggregate.
type ProjectRepo interface {
	ProjectReader
	// SetCapacity replaces the nullable override and advances its independent
	// revision only if expectedRevision still matches.
	SetCapacity(ctx context.Context, p authz.Proof, override *int, expectedRevision int64) error
	Create(ctx context.Context, p authz.Proof, proj NewProject) error
	Rename(ctx context.Context, p authz.Proof, name string) error
	// SetIdentity and SetIdentityImage are the org methods' project twins.
	SetIdentity(ctx context.Context, p authz.Proof, hue int, mark *string) error
	SetIdentityImage(ctx context.Context, p authz.Proof, img *ChromeImage) error
	SetRetention(ctx context.Context, p authz.Proof, policy *RetentionPolicy) error
	// SetDefinitionsSource writes the git/db definitions mode (#70). It is a
	// project-settings write, off the definitions-edit path.
	SetDefinitionsSource(ctx context.Context, p authz.Proof, source string) error
	// SetMachineReveal writes the per-project machine-reveal opt-in. It is a
	// project-settings write, off every machine-reachable path.
	SetMachineReveal(ctx context.Context, p authz.Proof, enabled bool) error
	Delete(ctx context.Context, p authz.Proof) error
	// Lock takes the project row for the rest of the transaction, so every
	// mutation of that project's environment SET serializes: the cap check and
	// the append position are both read-then-write, and postgres would
	// otherwise let two transactions at cap-1 both pass. ErrNotFound when the
	// project is gone — the uniform outcome, as everywhere.
	Lock(ctx context.Context, p authz.Proof) error
}

// EnvironmentReader is the read side of the environments aggregate.
type EnvironmentReader interface {
	Parameters(ctx context.Context, p authz.Proof) (string, error)
	// Get returns the environment addressed by the proof's resolved chain.
	Get(ctx context.Context, p authz.Proof) (Environment, error)
	// List returns the project's environments in display order.
	List(ctx context.Context, p authz.Proof) ([]Environment, error)
	// ListPage is the bounded keyset read (#629): one page of environments in
	// List's display-order/name order, strictly past the supplied tuple (-1/""
	// for the first page), fetching at most limit rows. It never materializes
	// the whole project to slice a limit afterwards.
	ListPage(ctx context.Context, p authz.Proof, afterDisplayOrder int64, afterName string, limit int) ([]Environment, error)
	// Count is the environment-count cap's input, read inside the same
	// transaction as the insert it bounds.
	Count(ctx context.Context, p authz.Proof) (int64, error)
	// NextOrder is the append position: one past the highest display order in
	// use. It is NOT the count — deleting an environment leaves a gap on
	// purpose, so a count would hand the next create a position another row
	// already holds.
	NextOrder(ctx context.Context, p authz.Proof) (int64, error)
	// Settings reads the environment's protection state and its own
	// reauthentication window (#55). The proof addresses the environment.
	Settings(ctx context.Context, p authz.Proof) (EnvironmentSettings, error)
	// ListProtection reads every environment's protected flag under a PROJECT
	// proof — the definitions plan/apply protected-set pin (#70).
	ListProtection(ctx context.Context, p authz.Proof) ([]EnvironmentProtection, error)
}

// EnvironmentProtection is one environment's identity and protected flag.
type EnvironmentProtection struct {
	ID        string
	Protected bool
}

// EnvironmentSettings is the per-environment half of `project-settings`.
// HasWindow false means the environment inherits the instance default: a
// stored copy of that default would freeze it at creation time.
type EnvironmentSettings struct {
	Protected bool
	HasWindow bool
	Window    time.Duration
	// ProtectionGeneration counts flips of Protected; read-only, SetSettings
	// advances it itself.
	ProtectionGeneration int64
}

// EnvironmentRepo is the full environments aggregate.
type EnvironmentRepo interface {
	SetParameters(ctx context.Context, p authz.Proof, declarations string) error
	EnvironmentReader
	// SetSettings writes the protection state and window together: marking
	// an environment protected CAPS its window, so the two are one fact and
	// must not be writable apart.
	SetSettings(ctx context.Context, p authz.Proof, s EnvironmentSettings) error
	Create(ctx context.Context, p authz.Proof, env NewEnvironment) error
	// UpdateNote mutates the non-chain note column of the environment
	// addressed by the proof's chain. Chain columns are immutable —
	// re-parenting is a new row (tenant-isolation ADR).
	UpdateNote(ctx context.Context, p authz.Proof, note string) error
	Rename(ctx context.Context, p authz.Proof, name string) error
	// SetOrder writes one environment's display position. The whole ordered
	// set is rewritten by one authorized operation in one transaction, so a
	// partial reorder cannot be observed.
	SetOrder(ctx context.Context, p authz.Proof, id string, order int64) error
	Delete(ctx context.Context, p authz.Proof) error
}

// FolderReader is the read side of the folders aggregate. A folder is
// addressed by (proof chain, id): the scope lattice has no folder level, so
// the id is an ordinary argument that can only ever resolve inside the
// project the proof already authorized.
type FolderReader interface {
	Get(ctx context.Context, p authz.Proof, id string) (Folder, error)
	List(ctx context.Context, p authz.Proof) ([]Folder, error)
}

// FolderRepo is the full folders aggregate.
type FolderRepo interface {
	FolderReader
	Create(ctx context.Context, p authz.Proof, folder NewFolder) error
	Rename(ctx context.Context, p authz.Proof, id, path string) error
	Delete(ctx context.Context, p authz.Proof, id string) error
}

// Remote is one connection entry: this instance's named pointer at another
// one (#71, multi-instance ADR § The connection entry).
//
// There is deliberately NO credential field. URL and pin are immutable and the
// sealed credential is write-only after storage, so the ordinary read cannot
// hand it out by accident — reaching it is the separate, greppable
// SealedCredential call, and that call exists so the fetch path can PRESENT the
// value, never so a surface can display it.
type Remote struct {
	ID   string
	Name string
	URL  string
	// SPKIPin is base64(sha256(SubjectPublicKeyInfo)), verified on every
	// connection before any request is written.
	SPKIPin   string
	CreatedAt time.Time
	CreatedBy domain.PrincipalID
	// Kind is what the stored credential is (remotefetch.Kind*), recorded so
	// that a listing need not unseal it. Information only.
	Kind string
}

// NewRemote is one entry insert. It is the only carrier that names the sealed
// credential, and it names it once.
type NewRemote struct {
	ID               string
	Name             string
	URL              string
	SPKIPin          string
	CredentialSealed []byte
	CreatedAt        time.Time
	CreatedBy        domain.PrincipalID
	Kind             string
}

// RemoteSnapshot is one entry's last-known directory listing.
//
// TWO CLOCKS, deliberately separate. LastAttemptAt/LastOutcome record the most
// recent FETCH; ObservedAt and the listing fields record the most recent
// SUCCESS. That split is the whole freshness model: an unreachable remote
// serves its last-known listing marked stale with its age, never silently as
// current, and a credential rejection is a distinct loud state because the
// operator's fix differs.
//
// LastOutcome is a plain string here rather than remotefetch.Outcome: the
// store must not depend on the outbound client, and the column's own CHECK is
// what makes the enum total. A value outside it fails loud at the write.
type RemoteSnapshot struct {
	RemoteID      string
	LastAttemptAt time.Time
	LastOutcome   string
	// ObservedAt is the zero time until the first successful fetch. The
	// listing fields are meaningful IFF it is non-zero — the table's CHECK
	// makes the pairing total, so a zero-count "listing" cannot be stored.
	ObservedAt       time.Time
	InstanceIdentity string
	Version          string
	OrgCount         int64
	ProjectCount     int64
	// Listing is the org/project names as fetched, stored as JSON. It is
	// foreign structure at rest and holds nothing value-bearing: the
	// credential that produced it may read nothing else.
	Listing jsontext.Value
}

// RemoteReader is the read side of the remotes aggregate (viewing side).
// Every method takes an instance-scope proof: remotes address no tenant.
type RemoteReader interface {
	List(ctx context.Context, p authz.Proof) ([]Remote, error)
	Get(ctx context.Context, p authz.Proof, id string) (Remote, error)
	// GetByName is the CLI's addressing mode — `remote show <name>`,
	// `remote remove <name>` — and the uniqueness the schema already enforces
	// is what makes it single-valued.
	GetByName(ctx context.Context, p authz.Proof, name string) (Remote, error)
	// Count is the RemoteCount cap's input, read inside the same transaction
	// as the insert it bounds.
	Count(ctx context.Context, p authz.Proof) (int64, error)
	Snapshots(ctx context.Context, p authz.Proof) ([]RemoteSnapshot, error)
	Snapshot(ctx context.Context, p authz.Proof, remoteID string) (RemoteSnapshot, error)
	// SealedCredential is the ONLY reader of the stored credential. It is a
	// distinct method rather than a field on Remote so that reaching the
	// credential is a greppable act, and it carries its own StoreOp so an
	// operation licensed to LIST remotes is not thereby licensed to present
	// one. It is on the READ side because the on-view fetch reads it in a read
	// transaction — a network fan-out must not hold the write connection.
	SealedCredential(ctx context.Context, p authz.Proof, id string) ([]byte, error)
}

// RemoteRepo is the full remotes aggregate.
type RemoteRepo interface {
	RemoteReader
	Create(ctx context.Context, p authz.Proof, r NewRemote) error
	// Rename touches the display name, the ADR's one mutable field. There is
	// no Repoint: re-pointing a stored credential at a different host is the
	// credential-redirect attack, so it is remove + add, which re-runs the
	// full ceremony including the human fingerprint confirmation.
	Rename(ctx context.Context, p authz.Proof, id, name string) error
	Delete(ctx context.Context, p authz.Proof, id string) error
	// WriteSnapshot records a SUCCESSFUL fetch, listing and all.
	WriteSnapshot(ctx context.Context, p authz.Proof, s RemoteSnapshot) error
	// RecordConnectionKind fills in the kind of an entry still 'unknown'.
	RecordConnectionKind(ctx context.Context, p authz.Proof, remoteID, kind string) error
	// RecordFetchFailure records the attempt and its outcome and PRESERVES the
	// last known listing — that preservation is what makes "unreachable 2h,
	// last known state shown" possible, and it is why failure is its own
	// method rather than WriteSnapshot with empty fields.
	RecordFetchFailure(ctx context.Context, p authz.Proof, remoteID string, at time.Time, outcome string) error
}

// Repos bundles the full repositories bound to one write transaction.
//
// Keys() is the KEYRING (#43, wrapped crypto material); Catalogue() is the KEY
// CATALOGUE (#49, the project's schema). The two are unrelated senses of the
// word and the accessors keep them apart, so no caller can reach one meaning
// to while holding the other.
type Repos interface {
	SelfConfig() SelfConfigRepo
	Orgs() OrgRepo
	Keys() KeyRepo
	Catalogue() CatalogueRepo
	Values() ValueRepo
	Pending() PendingRepo
	Snapshots() SnapshotRepo
	Pins() RevisionPinRepo
	Retention() RetentionRepo
	BackupState() BackupStateRepo
	Projects() ProjectRepo
	Environments() EnvironmentRepo
	Folders() FolderRepo
	Audit() AuditRepo
	// SCIM is the provisioning surface (#73). It is on the WRITE bundle only:
	// every SCIM read the product performs happens inside a transaction that
	// also writes — the wire reads emit `scim.directory_read`, and the
	// administration reads run beside their own lifecycle events — so a
	// read-only twin would be a surface with no caller.
	SCIM() SCIMRepo
	// Remotes is the multi-instance directory's viewing side (#71).
	Remotes() RemoteRepo
	Adapters() AdapterRepo
	// Dynamic is the dynamic-secret provider + lease surface (#147).
	Dynamic() DynamicRepo
	// Rotations is the scheduled credential rotation configuration surface
	// (#148).
	Rotations() RotationRepo
	// SSH is the SSH user-certificate surface (#155).
	SSH() SSHRepo
	// PKI is the private-PKI issuer, profile and certificate surface (#154).
	PKI() PKIRepo
	// Definitions is the plan ledger behind definitions plan/apply (#70).
	Definitions() DefinitionsRepo
	// ScanningDismissals is the secret-scanning "keep as config" dismissal
	// surface (#74). It is on the WRITE bundle only: the sticky-match lookup
	// (Exists) runs inside the same value-write transaction that may record a
	// dismissal, so a read-only twin would have no caller — the shape SCIM took
	// for the same reason.
	ScanningDismissals() ScanningDismissalRepo
	// PersonalValues is the per-developer value surface (#1235). The read
	// bundle carries only the owner's masked list (PersonalValueReader).
	PersonalValues() PersonalValueRepo
	// Reencrypt is the instance-credential reencrypt surface (#75/#187).
	Reencrypt() ReencryptRepo
	// Approvals is the policy-bound secret-change approval engine (#151). It is
	// on the WRITE bundle only: the coverage lookup that admits a publish runs
	// inside the publish transaction, and every read runs beside its own
	// lifecycle event, so a read-only twin would have no caller.
	Approvals() ApprovalRepo
	// Access is the approval-mediated temporary access engine (#152): policies,
	// requests and votes. The time-bound grant rows it writes live on the
	// resolution surface, not here. Operational counts also have a read-only surface.
	Access() AccessRepo
	// DeliveryTargets is the delivery-target condition-report surface (#788).
	DeliveryTargets() DeliveryTargetRepo
	// Transit is the managed-key surface (#156, transit ADR).
	Transit() TransitRepo
	// FileTargets is the generic file-destination surface (#164).
	FileTargets() FileTargetRepo
	// PersonalReport is the personal-values matrix counts and offboarding
	// report surface (#1235): counts and names, never a value.
	PersonalReport() PersonalReportRepo
}

// ScanningDismissalRepo is the proof-bound dismissal-row surface (#74,
// secret-scanning ADR section 4). Every method is authorized against its own
// registered store operation and binds its chain from the proof.
type ScanningDismissalRepo interface {
	// Insert records one "keep as config" acknowledgement. A second insert of
	// the identical (org, project, env, key, rule digest, fingerprint) tuple
	// hits the UNIQUE constraint and surfaces as ErrConflict — the dismissal is
	// already sticky.
	Insert(ctx context.Context, p authz.Proof, d NewDismissal) error
	// Exists is the sticky-match lookup that suppresses a re-warn on a value
	// already accepted for this (key, rule digest, fingerprint) in the proof's
	// environment.
	Exists(ctx context.Context, p authz.Proof, keyID, ruleDigest string, fingerprint []byte) (bool, error)
	// DeleteByKey drops one key's dismissals across every environment
	// (reclassification-to-secret and key deletion; ADR section 4 lifecycle).
	DeleteByKey(ctx context.Context, p authz.Proof, keyID string) (int64, error)
	// DeleteByProject drops a project's dismissals (project deletion; ADR
	// section 4 lifecycle).
	DeleteByProject(ctx context.Context, p authz.Proof) (int64, error)
	// DeleteAll drops every dismissal instance-wide for scanning-key rotation:
	// old fingerprints become unrecomputable and must die.
	DeleteAll(ctx context.Context, p authz.Proof) (int64, error)
}

// ReadRepos bundles the read-only repositories bound to one read
// transaction. There is no proof-free read path: authorization is evaluated
// in-transaction, so reads run under internal/store/tx too.
type ReadRepos interface {
	Access() AccessReader
	Approvals() ApprovalReader
	// SCIM reads group membership only: who an approver group holds.
	SCIM() SCIMMembershipReader
	SelfConfig() SelfConfigReader
	Orgs() OrgReader
	Keys() KeyReader
	Catalogue() CatalogueReader
	Values() ValueReader
	Pending() PendingReader
	Snapshots() SnapshotReader
	Pins() RevisionPinReader
	Retention() RetentionReader
	BackupState() BackupStateReader
	Projects() ProjectReader
	Environments() EnvironmentReader
	Folders() FolderReader
	Audit() AuditReader
	Remotes() RemoteReader
	Adapters() AdapterReader
	Dynamic() DynamicReader
	Rotations() RotationReader
	SSH() SSHReader
	// Transit is the managed-key metadata read side (#156).
	Transit() TransitReader
	PKI() PKIReader
	Definitions() DefinitionsReader
	DeliveryTargets() DeliveryTargetReader
	FileTargets() FileTargetReader
	// PersonalValues is the owner's own masked list (#1235).
	PersonalValues() PersonalValueReader
}

// DefinitionsPlan is a stored plan row (#70). Bundle holds the canonical bundle
// bytes; EnvRevisions, ProtectedEnvs and Diff hold canonical JSON. Applied is
// false until a successful apply stamps AppliedAt/AppliedBy and the display-only
// provenance strings.
type DefinitionsPlan struct {
	ID                 string
	OrgID              string
	ProjectID          string
	CreatedBy          string
	CreatedAt          time.Time
	ExpiresAt          time.Time
	Bundle             string
	Digest             string
	BaseSchemaRevision int64
	EnvRevisions       string
	ProtectedEnvs      string
	Diff               string
	Additive           bool
	// ScanSnapshot is the secret-scanning ruleset SnapshotVersion the plan was
	// scanned under (#74 SS3). Apply re-scans iff it differs from the running
	// ruleset's; empty means scanning was off at plan time.
	ScanSnapshot     string
	Applied          bool
	AppliedAt        time.Time
	AppliedBy        string
	ProvenanceCommit string
	ProvenanceRef    string
	ProvenanceActor  string
}

// NewDefinitionsPlan carries the caller-suppliable fields of a plan insert;
// chain columns are bound from the proof.
type NewDefinitionsPlan struct {
	ID                 string
	CreatedBy          string
	CreatedAt          time.Time
	ExpiresAt          time.Time
	Bundle             string
	Digest             string
	BaseSchemaRevision int64
	EnvRevisions       string
	ProtectedEnvs      string
	Diff               string
	Additive           bool
	ScanSnapshot       string
}

// PlanApplyStamp is the one-shot apply record. Commit/Ref/Actor are the
// length-bounded, sanitized display-only provenance labels.
type PlanApplyStamp struct {
	AppliedAt time.Time
	AppliedBy string
	Commit    string
	Ref       string
	Actor     string
}

// DefinitionsReader is the read side of the plan ledger.
type DefinitionsReader interface {
	// GetPlan returns the plan addressed by (proof chain, id). ErrNotFound when
	// absent — the uniform outcome, so unauthorized ≡ nonexistent on the wire.
	GetPlan(ctx context.Context, p authz.Proof, id string) (DefinitionsPlan, error)
	// LatestAppliedPlan returns the project's most recently applied plan, or
	// ErrNotFound when none has ever been applied.
	LatestAppliedPlan(ctx context.Context, p authz.Proof) (DefinitionsPlan, error)
	// CountOpenPlans is the open-plan quota input: unapplied and unexpired at now.
	CountOpenPlans(ctx context.Context, p authz.Proof, now time.Time) (int64, error)
}

// DefinitionsRepo is the full plan ledger.
type DefinitionsRepo interface {
	DefinitionsReader
	CreatePlan(ctx context.Context, p authz.Proof, plan NewDefinitionsPlan) error
	// MarkPlanApplied stamps the apply record. It returns false when the plan was
	// already applied (the guarded update affected no row), which the service
	// maps to the already-applied conflict.
	MarkPlanApplied(ctx context.Context, p authz.Proof, id string, stamp PlanApplyStamp) (bool, error)
	// PruneExpiredPlans deletes expired, unapplied plans across the instance
	// under an instance-scope proof (the hourly GC).
	PruneExpiredPlans(ctx context.Context, p authz.Proof, now time.Time) (int64, error)
}

type AdapterConflictEntry struct {
	Surface                 string
	EffectiveName           string
	ObservedProviderVersion *int64
	ObservedProviderWitness string `json:"-"`
}

type AdapterConflictArtifact struct {
	ID               string
	TargetID         string
	JobID            string
	DestinationID    int64
	RepositoryID     int64
	TargetGeneration int64
	Entries          []AdapterConflictEntry
	CreatedAt        time.Time
}

// AdapterFinding is the latest unresolved journal finding for one provider name.
type AdapterFinding struct {
	Surface       string
	EffectiveName string
	Finding       string
}

type AdapterTarget struct {
	Findings               []AdapterFinding
	ID                     string
	AdapterID              string
	Provider               string
	EnvironmentID          string
	Origin                 string
	DestinationKind        string
	DestinationOwner       string
	DestinationName        string
	DestinationEnvironment string
	DestinationID          int64
	RepositoryID           int64
	Visibility             string
	SelectedRepositoryIDs  []int64
	NamePrefix             string
	// GitLab only: DestinationScope is the environment_scope and the
	// Variable* flags are the per-target delivery options (#159).
	DestinationScope     string
	VariableProtected    bool
	VariableHidden       bool
	VariableExpand       bool
	Generation           int64
	State                string
	SyncStatus           string
	ConvergedRevision    *int64
	FailureNames         []string
	Warnings             []string
	AuthorityPrincipalID string
	// Multi-target control and health (#157). PausedAt is non-nil while an
	// operator has paused the target. LastAttempted* record the most recent
	// converge attempt whether or not it succeeded; LastErrorClass is the
	// bounded cause of the last failed attempt and empty after a success.
	// DriftAttention is set when the destination disagrees with the ledger in
	// a way only an operator can settle, and cleared by the next success.
	PausedAt              *time.Time
	LastAttemptedRevision *int64
	LastAttemptedAt       *time.Time
	LastErrorClass        adapter.ErrorClass
	DriftAttention        bool
	// ActiveJobState is the outbox state of the target's active job ('' when
	// none); RetryAt is that job's next attempt when it is queued for a retry.
	ActiveJobState string
	RetryAt        *time.Time
	// Keys is the resolved explicit key subset by name, filled by the service
	// for every response that echoes membership.
	Keys []AdapterTargetKey
}

// Health derives the closed operator-facing status from the stored outcome,
// the pause flag, and the active job state.
func (t AdapterTarget) Health() adapter.TargetHealth {
	return adapter.DeriveHealth(t.SyncStatus, t.PausedAt != nil, t.ConvergedRevision != nil, t.ActiveJobState)
}

// AdapterTargetKey is one member of a target's explicit key subset.
type AdapterTargetKey struct {
	ID             string
	Name           string
	Classification string
}

// AdapterPauseResult reports a pause: the job it superseded (if any) and the
// generation the target now carries, which fences any worker still running.
type AdapterPauseResult struct {
	TargetID             string
	SupersededJobID      string
	Generation           int64
	AuthorityPrincipalID string
	AlreadyPaused        bool
}

// AdapterResumeResult is the converge a resume enqueued and the published
// revision it will converge to (0 when the environment has never published).
type AdapterResumeResult struct {
	Enqueue  AdapterEnqueueResult
	Revision int64
}

// AdapterHealthCounts are the instance-wide, label-free operator gauges.
type AdapterHealthCounts struct {
	TargetsFailed    int64
	TargetsPaused    int64
	TargetsAttention int64
	JobsQueued       int64
}

type AdapterRecord struct {
	ID                   string
	Provider             string
	Origin               string
	CredentialPresent    bool
	CredentialSetAt      string
	CredentialExpiresAt  string
	AuthorityPrincipalID string
	State                string
	CreatedAt            string
	// GitLab egress trust and token policy (#159). Public material only.
	SPKIPin            string
	CABundlePEM        string
	AllowPersonalToken bool
}

type AdapterTargetMutation struct {
	ID                     string
	AdapterID              string
	EnvironmentID          string
	DestinationKind        string
	DestinationOwner       string
	DestinationName        string
	DestinationEnvironment string
	DestinationID          int64
	RepositoryID           int64
	Visibility             string
	SelectedRepositoryIDs  []int64
	NamePrefix             string
	KeyIDs                 []string
	DestinationScope       string
	VariableProtected      bool
	VariableHidden         bool
	VariableExpand         bool
}

type AdapterCreate struct {
	ID                   string
	Provider             string
	Origin               string
	CredentialCiphertext []byte
	CredentialExpiresAt  time.Time
	AuthorityPrincipalID string
	Target               AdapterTargetMutation
	At                   time.Time
	SPKIPin              string
	CABundlePEM          string
	AllowPersonalToken   bool
}

type AdapterConfigureFence struct {
	TargetID               string
	EnvironmentID          string
	DestinationKind        string
	DestinationOwner       string
	DestinationName        string
	DestinationEnvironment string
	Generation             int64
	EffectID               string
	LeaseExpiresAt         time.Time
	At                     time.Time
}

type AdapterTargetUpdate struct {
	Target               AdapterTargetMutation
	ExpectedGeneration   int64
	CredentialExpiresAt  time.Time
	AuthorityPrincipalID string
	At                   time.Time
}

type AdapterTargetUpdateResult struct {
	Target                       AdapterTarget
	Enqueue                      AdapterEnqueueResult
	PreviousAuthorityPrincipalID string
	AuthorityPrincipalID         string
}

type AdapterTargetAddResult struct {
	Target                       AdapterTarget
	PreviousAuthorityPrincipalID string
	AuthorityPrincipalID         string
}

type AdapterRouteMoveMutation struct {
	MoveID               string
	Target               AdapterTargetMutation
	ExpectedGeneration   int64
	AuthorityPrincipalID string
	KeepRemote           bool
	At                   time.Time
}

type AdapterRouteMoveResult struct {
	MoveID          string
	TargetID        string
	JobID           string
	SupersededJobID string
	Generation      int64
	Orphaned        []string
}

type AdapterOriginMoveMutation struct {
	MoveID                      string
	AdapterID                   string
	Origin                      string
	PendingCredentialCiphertext []byte
	AuthorityPrincipalID        string
	KeepRemote                  bool
	At                          time.Time
}

type AdapterRouteMoveBatch struct {
	MoveID   string
	Targets  []AdapterRouteMoveResult
	Orphaned []string
}

type AdapterMoveJob struct {
	ID, TargetID, Kind, State string
}

type AdapterMoveTarget struct {
	TargetID, EnvironmentID, DestinationKind, DestinationOwner, DestinationName, DestinationEnvironment, DestinationScope, Visibility, NamePrefix string
	DestinationID, RepositoryID                                                                                                                   int64
	SelectedRepositoryIDs                                                                                                                         []int64
	Orphaned                                                                                                                                      []string
	Jobs                                                                                                                                          []AdapterMoveJob
}

// AdapterScrubRef is the identifier-and-state view of one queued, running or
// failed scrub job that the incident enumeration lists. It carries no remote
// name or secret.
type AdapterScrubRef struct {
	ID, State string
}

type AdapterMove struct {
	ID, AdapterID, Kind, State, PendingOrigin, CreatedAt string
	KeepRemote                                           bool
	Targets                                              []AdapterMoveTarget
	PreviousAuthorityPrincipalID                         string
	AuthorityPrincipalID                                 string
}

type AdapterAdoption struct {
	TargetID             string
	ArtifactID           string
	Entries              []AdapterConflictEntry
	AuthorityPrincipalID string
	LedgerIDs            []string
	JobID                string
	AuditAt              time.Time
}

type AdapterAdoptionResult struct {
	Generation      int64
	JobID           string
	SupersededJobID string
}

type AdapterReader interface {
	Get(ctx context.Context, p authz.Proof, adapterID string) (AdapterRecord, error)
	Configuration(ctx context.Context, p authz.Proof, adapterID string) (AdapterRecord, []byte, error)
	List(ctx context.Context, p authz.Proof) ([]AdapterRecord, error)
	// ListTargets returns the active targets of the given adapters, each adapter's
	// in target id order. TargetKeys and Conflicts answer by target id.
	ListTargets(ctx context.Context, p authz.Proof, adapterIDs []string) ([]AdapterTarget, error)
	TargetKeyIDs(ctx context.Context, p authz.Proof, targetID string) ([]string, error)
	TargetKeys(ctx context.Context, p authz.Proof, targetIDs []string) (map[string][]AdapterTargetKey, error)
	Target(ctx context.Context, p authz.Proof, targetID string) (AdapterTarget, error)
	// TargetExistsInInstance answers whether a target id exists anywhere in the
	// instance; it takes an org proof only, the incident's authorization.
	TargetExistsInInstance(ctx context.Context, p authz.Proof, targetID string) (bool, error)
	// HealthCounts is the instance-wide operator read behind the adapter
	// gauges and `hikyo doctor`; it carries no tenant chain.
	HealthCounts(ctx context.Context, p authz.Proof) (AdapterHealthCounts, error)
	Mapping(ctx context.Context, p authz.Proof, targetID string) ([]adapter.ManifestEntry, error)
	PlanMaterial(ctx context.Context, p authz.Proof, targetID string) (AdapterPlanMaterial, error)
	TargetEnvironments(ctx context.Context, p authz.Proof, targetID string) ([]string, error)
	Environments(ctx context.Context, p authz.Proof, adapterID string) ([]string, error)
	Conflicts(ctx context.Context, p authz.Proof, targetIDs []string) (map[string][]AdapterConflictArtifact, error)
	Move(ctx context.Context, p authz.Proof, moveID string) (AdapterMove, error)
	// ListOpenMoves, ListScrubs and ListOrphanedMoves page one project's
	// non-terminal route move ids, queued, running or failed scrub jobs, and
	// the ids of route moves that stored orphaned remote names, in id order, for
	// the incident enumeration; a non-empty adapterID narrows the page to that
	// adapter and the limit is at most domain.MaxIncidentPage.
	ListOpenMoves(ctx context.Context, p authz.Proof, adapterID, afterID string, limit int) ([]string, error)
	ListScrubs(ctx context.Context, p authz.Proof, adapterID, afterID string, limit int) ([]AdapterScrubRef, error)
	ListOrphanedMoves(ctx context.Context, p authz.Proof, adapterID, afterID string, limit int) ([]string, error)
}

type AdapterPlanMaterial struct {
	Target               AdapterTarget
	Transport            AdapterTransport
	CredentialCiphertext []byte
	Manifest             []adapter.ManifestEntry
	Ledger               []adapter.LedgerEntry
}

type AdapterRepo interface {
	AdapterReader
	ConfigurationForUpdate(ctx context.Context, p authz.Proof, adapterID string) (AdapterRecord, []byte, error)
	Create(ctx context.Context, p authz.Proof, mutation AdapterCreate) (AdapterRecord, AdapterTarget, error)
	BeginConfigureEffect(ctx context.Context, p authz.Proof, fence AdapterConfigureFence) error
	FinishConfigureEffect(ctx context.Context, p authz.Proof, targetID, effectID, outcome string, at time.Time) error
	AddTarget(ctx context.Context, p authz.Proof, mutation AdapterTargetUpdate) (AdapterTargetAddResult, error)
	// GuardEnvironmentDelete is a *LiveRowsError (ErrAdapterTargetsInEnvironment)
	// while the proof's environment has any adapter target (live or tombstoned)
	// or configure fence.
	GuardEnvironmentDelete(ctx context.Context, p authz.Proof) error
	RecordCredentialExpiry(ctx context.Context, p authz.Proof, adapterID string, expiresAt time.Time) error
	UpdateTarget(ctx context.Context, p authz.Proof, mutation AdapterTargetUpdate) (AdapterTargetUpdateResult, error)
	MoveTarget(ctx context.Context, p authz.Proof, mutation AdapterRouteMoveMutation) (AdapterRouteMoveResult, error)
	MoveOrigin(ctx context.Context, p authz.Proof, mutation AdapterOriginMoveMutation) (AdapterRouteMoveBatch, error)
	CancelMove(ctx context.Context, p authz.Proof, moveID, authorityPrincipalID string, at time.Time) (AdapterMove, error)
	ReplaceMoveTarget(ctx context.Context, p authz.Proof, moveID string, target AdapterTargetMutation, authorityPrincipalID string, at time.Time) (AdapterMove, error)
	ReplaceMoveOrigin(ctx context.Context, p authz.Proof, moveID, origin string, pendingCredential []byte, authorityPrincipalID string, at time.Time) (AdapterMove, error)
	RecordPlan(ctx context.Context, p authz.Proof, targetID, artifactID string, expectedGeneration, expectedRepositoryID, expectedDestinationID int64, entries []AdapterConflictEntry, at time.Time) error
	Adopt(ctx context.Context, p authz.Proof, adoption AdapterAdoption) (AdapterAdoptionResult, error)
	EnqueuePublished(ctx context.Context, p authz.Proof, at time.Time) ([]AdapterEnqueueResult, error)
	TeardownTarget(ctx context.Context, p authz.Proof, targetID string, keepRemote bool, at time.Time) (AdapterTeardownResult, error)
	TeardownAdapter(ctx context.Context, p authz.Proof, adapterID string, keepRemote bool, at time.Time) (AdapterTeardownBatch, error)
	ReplaceCredential(ctx context.Context, p authz.Proof, mutation AdapterCredentialMutation) (AdapterCredentialResult, error)
	RevokeCredential(ctx context.Context, p authz.Proof, adapterID string, at time.Time) (AdapterCredentialResult, error)
	EnqueueManual(ctx context.Context, p authz.Proof, targetID, authorityPrincipalID string, at time.Time) (AdapterEnqueueResult, error)
	// PauseTarget stops every push for the target without touching its
	// ledger: it supersedes the active job, bumps the generation so a running
	// worker is fenced at its next Gate, and marks paused_at. Idempotent.
	PauseTarget(ctx context.Context, p authz.Proof, targetID string, at time.Time) (AdapterPauseResult, error)
	// ResumeTarget clears paused_at and enqueues one converge under the given
	// authority, reporting the published revision that converge will reach.
	ResumeTarget(ctx context.Context, p authz.Proof, targetID, authorityPrincipalID string, at time.Time) (AdapterResumeResult, error)
	// ListAdaptersForReencrypt / ReencryptAdapter and the route-move pair are
	// the reencrypt walk's page + in-place re-seal of adapter credential
	// ciphertext (project-wide, keyset by id). Both credential columns are
	// nullable; empty rows are skipped by the walker. The AAD owner_row_id is the
	// adapter id — carried as ReencryptFieldRow.Owner for the route moves, which
	// key by their own id but seal under the adapter's.
	ListAdaptersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptFieldRow, error)
	ReencryptAdapter(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error)
	ListRouteMovesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptFieldRow, error)
	ReencryptRouteMove(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error)
}

type AdapterEnqueueResult struct {
	TargetID             string
	JobID                string
	SupersededJobID      string
	AuthorityPrincipalID string
	Generation           int64
}

type AdapterTeardownResult struct {
	TargetID             string
	JobID                string
	SupersededJobID      string
	AuthorityPrincipalID string
	Generation           int64
	Orphaned             []string
}

type AdapterTeardownBatch struct {
	AuthorityPrincipalID string
	Targets              []AdapterTeardownResult
}

type AdapterCredentialMutation struct {
	AdapterID            string
	CredentialCiphertext []byte
	AuthorityPrincipalID string
	At                   time.Time
}

type AdapterCredentialResult struct {
	PreviousAuthorityPrincipalID string
	AuthorityPrincipalID         string
	TargetCount                  int
}

// ErrRetrySerialization marks an error a caller has classified as a TRANSIENT
// race that the bounded retry loop should re-run the whole transaction for.
//
// It exists because the engine-level classifier cannot tell a race from a real
// conflict: postgres answers both with 23505. The SCIM provisioning create is
// the one caller today — §5.2's "the loser retries and attaches" — and the
// loser cannot simply re-read, because its failed statement has already
// aborted the transaction.
var ErrRetrySerialization = errors.New("store: transient race; retry the transaction")

// ErrNotFound is the canonical cross-engine "no such row" — aliased from
// domain so every layer shares one sentinel for the unauthorized ≡
// nonexistent rule without importing the store.
var ErrNotFound = domain.ErrNotFound

// ErrConflict is the canonical cross-engine constraint refusal — a duplicate
// name among live siblings, or a parent still referenced by children.
var ErrConflict = domain.ErrConflict

// DB holds the open datastore. SQLite keeps a single write connection
// (pool of one) and a separate read pool, per the boot-enforced connection
// policy; postgres uses one pgx pool.
type DB struct {
	admission          upgrade.Admission
	engine             Engine
	durabilityVerified bool

	sqWrite *sql.DB // sqlite only, MaxOpenConns(1), BEGIN IMMEDIATE via _txlock
	sqRead  *sql.DB // sqlite only
	pool    *postgresPool

	rowSecurity     sync.Map // PostgreSQL login to whether policies bind it
	networkRefusals WriteBatcher
}

// Engine, SQLiteWrite, SQLiteRead, and PG are the doors internal/store/tx
// and the test harness need; Go has no friend packages, so the "service
// never sees a pgx or sqlite type" rule is carried by the import-boundary
// test and review, not the type system.
func (d *DB) Engine() Engine       { return d.engine }
func (d *DB) SQLiteWrite() *sql.DB { return d.sqWrite }
func (d *DB) SQLiteRead() *sql.DB  { return d.sqRead }
func (d *DB) PG() *pgxpool.Pool {
	if d.pool == nil {
		return nil
	}
	return d.pool.raw()
}

// RecoveryIdentity is immutable admitted metadata. The caller's transaction
// guard pins it against restore before any diagnostic record is read or written.
func (d *DB) RecoveryIdentity() (string, string, error) { return d.admission.RecoveryIdentity() }

// DurabilityVerified reports successful actual boot checks, not configuration
// defaults. A zero or partially opened datastore cannot claim verification.
func (d *DB) DurabilityVerified() bool { return d.durabilityVerified }

// ConnectionPoolLimits reports the effective datastore-owned limits without
// requiring callers to reach through the raw driver accessors. Primary is the
// PostgreSQL general pool or SQLite write pool; ReadOnly is the SQLite read
// pool and zero for PostgreSQL.
type ConnectionPoolLimits struct {
	Primary  int
	ReadOnly int
}

func (d *DB) ConnectionPoolLimits() ConnectionPoolLimits {
	switch d.engine {
	case EngineSQLite:
		return ConnectionPoolLimits{
			Primary:  d.sqWrite.Stats().MaxOpenConnections,
			ReadOnly: d.sqRead.Stats().MaxOpenConnections,
		}
	case EnginePostgres:
		return ConnectionPoolLimits{Primary: int(d.pool.Config().MaxConns)}
	default:
		return ConnectionPoolLimits{}
	}
}

// AuditExportSnapshotTime returns the authoritative upper time bound for an
// unbounded audit export. Postgres event inserts use the same server clock, so
// a transaction that inserted before this cutoff remains in the snapshot even
// when it commits after paging starts. The fixed bound also keeps live writes
// from turning an export into an endless chase.
func (d *DB) AuditExportSnapshotTime(ctx context.Context) (time.Time, error) {
	switch d.engine {
	case EnginePostgres:
		// Hold the exclusive writer gate THROUGH cutoff capture. A pruning
		// receipt stamped before this cutoff must already have committed. A
		// later pruner cannot stamp its receipt until this transaction releases
		// the gate, so page guards cannot miss a delayed pruning commit.
		tx, err := d.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return time.Time{}, err
		}
		defer tx.Rollback(ctx)
		if err := pggen.New(tx).AuditExportWriterBarrier(ctx); err != nil {
			return time.Time{}, err
		}
		now, err := pggen.New(tx).AuditExportSnapshotClock(ctx)
		if err != nil {
			return time.Time{}, fmt.Errorf("store: postgres audit export snapshot time: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return time.Time{}, err
		}
		return CanonTime(now.Time), nil
	case EngineSQLite:
		// SQLite audit timestamps are assigned under the single writer. Capture
		// this cutoff under that same writer lock, before allowing another prune.
		tx, err := d.BeginSQLite(ctx, false)
		if err != nil {
			return time.Time{}, err
		}
		defer tx.Rollback()
		now := CanonTime(time.Now())
		if err := tx.Commit(); err != nil {
			return time.Time{}, err
		}
		return now, nil
	default:
		return time.Time{}, fmt.Errorf("store: audit export snapshot time: unknown engine %q", d.engine)
	}
}

// AwaitAuditExportWriters is the final-page barrier for a fixed audit
// snapshot. Postgres writers acquire the shared side of this lock before
// INSERT; taking the exclusive side waits until every pre-cutoff writer has
// committed. The autocommit statement releases the transaction lock after it
// establishes that barrier. sqlite's single writer needs no extra barrier.
func (d *DB) AwaitAuditExportWriters(ctx context.Context) error {
	if d.engine == EngineSQLite {
		tx, err := d.BeginSQLite(ctx, true)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		return tx.Commit()
	}
	if d.engine != EnginePostgres {
		return fmt.Errorf("store: audit export writer barrier: unknown engine %q", d.engine)
	}
	tx, err := d.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := pggen.New(tx).AuditExportWriterBarrier(ctx); err != nil {
		return fmt.Errorf("store: postgres audit export writer barrier: %w", err)
	}
	return tx.Commit(ctx)
}

// sqlitePragmas is the boot-enforced connection policy
// (system-architecture ADR § Data layer). _pragma parameters apply on every
// new connection.
const sqlitePragmas = "_pragma=foreign_keys(1)" +
	"&_pragma=journal_mode(wal)" +
	"&_pragma=synchronous(FULL)" +
	"&_pragma=busy_timeout(5000)"

// SQLiteDSN builds the canonical WRITE connection string for a database
// file: _txlock=immediate makes write transactions BEGIN IMMEDIATE, so
// write intent is acquired before any read.
func SQLiteDSN(path string) string {
	return "file:" + url.PathEscape(path) + "?_txlock=immediate&" + sqlitePragmas
}

// sqliteReadDSN is the read-pool connection string: same enforced pragmas,
// but NO _txlock=immediate — read transactions open plain deferred BEGINs,
// and under WAL a reader never blocks the writer. With the write-pool DSN a
// held read transaction would take sqlite's write intent and starve the
// single writer through its whole busy_timeout.
func sqliteReadDSN(path string) string {
	return "file:" + url.PathEscape(path) + "?mode=ro&" + sqlitePragmas + "&_pragma=query_only(1)"
}

// Open opens the datastore and, for sqlite, verifies the pragma policy took
// effect — if any pragma cannot be established, boot refuses (no silent
// downgrade).
func Open(ctx context.Context, cfg Config, admission upgrade.Admission) (*DB, error) {
	if err := admission.CheckTarget(releaseidentity.Engine(cfg.Engine), cfg.Path); err != nil {
		return nil, err
	}
	db, err := openConfigured(ctx, cfg)
	if err != nil {
		return nil, err
	}
	db.admission = admission
	if err := db.CheckAdmission(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func openConfigured(ctx context.Context, cfg Config) (*DB, error) {
	switch cfg.Engine {
	case EngineSQLite:
		return openSQLite(ctx, cfg.Path, cfg.SQLiteDriver)
	case EnginePostgres:
		if cfg.PostgresPoolMax < 0 {
			return nil, errors.New("store: postgres pool maximum must be positive when configured")
		}
		return openPostgres(ctx, cfg.DSN, cfg.PostgresPoolMax, cfg.PostgresTracer)
	default:
		return nil, fmt.Errorf("store: unknown engine %q", cfg.Engine)
	}
}

func openSQLite(ctx context.Context, path, driverName string) (*DB, error) {
	if path == "" {
		return nil, errors.New("store: sqlite path is empty")
	}
	if driverName == "" {
		driverName = cachedSQLiteDriver
	}
	write, err := sql.Open(driverName, SQLiteDSN(path))
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite write pool: %w", err)
	}
	write.SetMaxOpenConns(1)
	read, err := sql.Open(driverName, sqliteReadDSN(path))
	if err != nil {
		write.Close()
		return nil, fmt.Errorf("store: open sqlite read pool: %w", err)
	}
	// The ops-spec fixes the SQLite engine shape at one writer plus four WAL
	// readers. The finite read pool prevents bursts from opening unbounded
	// connections that can retain WAL snapshots.
	read.SetMaxOpenConns(sqliteReadPoolMaxConnections)
	// database/sql keeps two idle connections by default. Reopening the others
	// reads the whole schema again and drops their prepared statements.
	read.SetMaxIdleConns(sqliteReadPoolMaxConnections)
	d := &DB{engine: EngineSQLite, sqWrite: write, sqRead: read}
	// Establish WAL on the writer before opening the read-only connection.
	for _, entry := range []struct {
		name string
		pool *sql.DB
	}{{"write", write}, {"read", read}} {
		if err := verifySQLitePragmas(ctx, entry.pool); err != nil {
			d.Close()
			return nil, fmt.Errorf("store: sqlite %s pool: %w", entry.name, err)
		}
	}
	var queryOnly int
	if err := read.QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly); err != nil {
		d.Close()
		return nil, err
	}
	if queryOnly != 1 {
		d.Close()
		return nil, errors.New("store: SQLite read pool must enforce query_only")
	}
	d.durabilityVerified = true
	return d, nil
}

// verifySQLitePragmas re-reads the policy pragmas and refuses on mismatch.
// Pragmas are per-connection; the DSN applies them to every new connection,
// so verifying one connection per pool proves the DSN is effective.
func verifySQLitePragmas(ctx context.Context, db *sql.DB) error {
	checks := []struct {
		query string
		want  string
	}{
		{"PRAGMA foreign_keys", "1"},
		{"PRAGMA journal_mode", "wal"},
		{"PRAGMA synchronous", "2"}, // FULL
		{"PRAGMA busy_timeout", "5000"},
		{"PRAGMA read_uncommitted", "0"}, // prohibited by the tx boundary contract
	}
	for _, c := range checks {
		var got string
		if err := db.QueryRowContext(ctx, c.query).Scan(&got); err != nil {
			return fmt.Errorf("%s: %w", c.query, err)
		}
		if got != c.want {
			return fmt.Errorf("%s = %q, want %q — refusing to boot without the enforced pragma policy", c.query, got, c.want)
		}
	}
	return nil
}

func openPostgres(ctx context.Context, dsn string, configuredMax int32, tracer pgx.QueryTracer) (*DB, error) {
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("store: parse postgres pool config: %w", err)
	}
	poolConfig.ConnConfig.Tracer = tracer
	defaultMax := poolConfig.MaxConns
	if !postgresDSNHasPoolMax(dsn) {
		defaultMax = postgresPoolDefaultMaxConnections
	}
	if configuredMax > 0 {
		poolConfig.MaxConns = configuredMax
	} else if !postgresDSNHasPoolMax(dsn) {
		poolConfig.MaxConns = postgresPoolDefaultMaxConnections
	}
	poolConfig.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		// Normalize at the decoding boundary for both binary and text queries.
		// A session TimeZone alone does not change pgx's binary use of time.Local.
		timestamp := &pgtype.Type{
			Name: "timestamptz", OID: pgtype.TimestamptzOID,
			Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
		}
		conn.TypeMap().RegisterType(timestamp)
		// Array codecs hold their element type directly, so replace that binding
		// too instead of leaving arrays on pgx's default local-time decoder.
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name: "_timestamptz", OID: pgtype.TimestamptzArrayOID,
			Codec: &pgtype.ArrayCodec{ElementType: timestamp},
		})
		return upgrade.SetPostgresSessionTimeouts(ctx, conn)
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("store: open postgres pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: postgres ping: %w", err)
	}
	if err := verifyPGDurability(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return &DB{engine: EnginePostgres, pool: newPostgresPool(pool, defaultMax), durabilityVerified: true}, nil
}

// Locked by ops-spec §10: larger PostgreSQL deployments use explicit
// instance configuration; SQLite keeps its fixed single-writer/four-reader
// engine shape on every host.
const (
	postgresPoolDefaultMaxConnections int32 = 10
	sqliteReadPoolMaxConnections      int   = 4
)

func postgresDSNHasPoolMax(dsn string) bool {
	u, err := url.Parse(dsn)
	return err == nil && u.Query().Has("pool_max_conns")
}

// pgSettingQuerier is the seam verifyPGDurability tests through: the fsync
// leg cannot be exercised against a live server without restarting it, so
// the unit test injects a fake.
type pgSettingQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// verifyPGDurability is the audit-model ADR's boot check (CI invariant 7):
// sqlite runs synchronous=FULL precisely so audit commits are durable, and
// postgres gets the same no-silent-downgrade posture — a server with
// fsync=off or synchronous_commit=off would make "denial durable before the
// response" a fiction, so boot refuses. A deployment wanting async commit
// for other workloads runs Hikyo against a database configured for durable
// commits or does not run it. The store never issues SET synchronous_commit
// at any level (lint-banned).
func verifyPGDurability(ctx context.Context, q pgSettingQuerier) error {
	for _, setting := range []string{"fsync", "synchronous_commit"} {
		var v string
		if err := q.QueryRow(ctx, "SHOW "+setting).Scan(&v); err != nil {
			return fmt.Errorf("store: postgres SHOW %s: %w", setting, err)
		}
		if v != "on" {
			return fmt.Errorf("store: postgres %s = %q — audit durability requires it on; refusing to boot without durable commits (audit-model ADR)", setting, v)
		}
	}
	return nil
}

func (d *DB) Ping(ctx context.Context) error {
	if d.engine == EnginePostgres {
		return d.pool.Ping(ctx)
	}
	return d.sqRead.PingContext(ctx)
}

func (d *DB) Close() error {
	var errs []error
	if d.sqWrite != nil {
		errs = append(errs, d.sqWrite.Close())
	}
	if d.sqRead != nil {
		errs = append(errs, d.sqRead.Close())
	}
	if d.pool != nil {
		d.pool.Close()
	}
	return errors.Join(errs...)
}

var errPostgresPoolClosed = errors.New("store: postgres pool is closed")

// postgresPool keeps DB identity stable. A generation is pinned until driver
// acquisition completes; afterwards pgx owns the acquired connection/transaction
// and its Close waits for settlement. Retirement cannot race the gap between
// choosing a pool and acquiring from it. No lock spans a database operation.
type postgresPool struct {
	mu         sync.Mutex
	current    *postgresPoolGeneration
	defaultMax int32
	closed     bool
	closeDone  chan struct{}
	retiring   map[*postgresPoolGeneration]struct{}
	prepared   map[*PreparedPostgresPool]struct{}
}

type postgresPoolGeneration struct {
	pool      *pgxpool.Pool
	acquiring sync.WaitGroup
	done      chan struct{}
}

func newPostgresPool(pool *pgxpool.Pool, defaultMax int32) *postgresPool {
	return &postgresPool{
		current:    &postgresPoolGeneration{pool: pool, done: make(chan struct{})},
		defaultMax: defaultMax,
		closeDone:  make(chan struct{}),
		retiring:   make(map[*postgresPoolGeneration]struct{}),
		prepared:   make(map[*PreparedPostgresPool]struct{}),
	}
}

func (p *postgresPool) pin() (*postgresPoolGeneration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errPostgresPoolClosed
	}
	p.current.acquiring.Add(1)
	return p.current, nil
}

func (p *postgresPool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	generation, err := p.pin()
	if err != nil {
		return nil, err
	}
	defer generation.acquiring.Done()
	return generation.pool.Acquire(ctx)
}

func (p *postgresPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	generation, err := p.pin()
	if err != nil {
		return nil, err
	}
	defer generation.acquiring.Done()
	return generation.pool.BeginTx(ctx, options)
}

func (p *postgresPool) Ping(ctx context.Context) error {
	generation, err := p.pin()
	if err != nil {
		return err
	}
	defer generation.acquiring.Done()
	return generation.pool.Ping(ctx)
}

func (p *postgresPool) Config() *pgxpool.Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current.pool.Config()
}

// raw is only for the existing test/driver inspection door. Production
// transaction and backup paths acquire through this forwarding owner.
func (p *postgresPool) raw() *pgxpool.Pool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current.pool
}

// retireLocked starts bounded ownership bookkeeping, not a timeout on a live
// transaction. Existing borrowers settle normally; new callers use current.
func (p *postgresPool) retireLocked(generation *postgresPoolGeneration) {
	p.retiring[generation] = struct{}{}
	go func() {
		generation.acquiring.Wait()
		generation.pool.Close()
		p.mu.Lock()
		delete(p.retiring, generation)
		close(generation.done)
		p.mu.Unlock()
	}()
}

func (p *postgresPool) Close() {
	p.mu.Lock()
	if p.closed {
		done := p.closeDone
		p.mu.Unlock()
		<-done
		return
	}
	p.closed = true
	p.retireLocked(p.current)
	pending := make([]*PreparedPostgresPool, 0, len(p.prepared))
	for prepared := range p.prepared {
		pending = append(pending, prepared)
	}
	done := make([]<-chan struct{}, 0, len(p.retiring))
	for generation := range p.retiring {
		done = append(done, generation.done)
	}
	p.mu.Unlock()
	for _, candidate := range pending {
		_ = candidate.Close()
	}
	for _, retired := range done {
		<-retired
	}
	close(p.closeDone)
}

// PreparedPostgresPool owns a verified replacement until Activate transfers it
// to DB, or Close disposes it. It never changes connection credentials, source,
// schema selection, admission, keyring, or coordination identity.
type PreparedPostgresPool struct {
	mu                sync.Mutex
	db                *DB
	previous          *postgresPoolGeneration
	candidate         *pgxpool.Pool
	identity          postgresPoolIdentity
	closed, activated bool
}

type postgresPoolIdentity struct{ database, schema string }

// PreparePostgresPool opens and checks a candidate without changing the current
// pool or writing database state. Zero restores the original DSN's pool limit,
// or Hikyo's default when absent. SQLite accepts only zero as a no-op.
func (d *DB) PreparePostgresPool(ctx context.Context, maximum int32) (*PreparedPostgresPool, error) {
	if d == nil || !d.admission.Valid() {
		return nil, upgrade.ErrConflict
	}
	if maximum < 0 {
		return nil, errors.New("store: postgres pool maximum must be positive or zero for default")
	}
	if d.engine == EngineSQLite {
		if maximum != 0 {
			return nil, errors.New("store: postgres pool maximum cannot configure sqlite")
		}
		if err := d.CheckAdmission(ctx); err != nil {
			return nil, err
		}
		return &PreparedPostgresPool{db: d}, nil
	}
	if d.engine != EnginePostgres || d.pool == nil {
		return nil, upgrade.ErrConflict
	}
	previous, err := d.pool.pin()
	if err != nil {
		return nil, err
	}
	defer previous.acquiring.Done()
	identity, err := d.checkPostgresPool(ctx, previous.pool)
	if err != nil {
		return nil, err
	}
	cfg := previous.pool.Config()
	if maximum == 0 {
		maximum = d.pool.defaultMax
	}
	prepared := &PreparedPostgresPool{db: d, previous: previous, identity: identity}
	if cfg.MaxConns != maximum {
		cfg.MaxConns = maximum
		if cfg.MinConns > maximum || cfg.MinIdleConns > maximum {
			return nil, errors.New("store: postgres pool maximum is below configured minimum")
		}
		candidate, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			return nil, errors.New("store: postgres replacement pool could not open")
		}
		got, err := d.checkPostgresPool(ctx, candidate)
		if err != nil || got != identity {
			candidate.Close()
			return nil, errors.New("store: postgres replacement pool identity or durability check failed")
		}
		prepared.candidate = candidate
	}
	d.pool.mu.Lock()
	if d.pool.closed || d.pool.current != previous {
		d.pool.mu.Unlock()
		if prepared.candidate != nil {
			prepared.candidate.Close()
		}
		return nil, errors.New("store: postgres pool changed during preparation")
	}
	d.pool.prepared[prepared] = struct{}{}
	d.pool.mu.Unlock()
	return prepared, nil
}

// checkPostgresPool checks actual settings and the original migration admission
// under its transaction fence. Admission compares owner, recovery
// incarnation, release, schema/migration digests, and maintenance generation.
func (d *DB) checkPostgresPool(ctx context.Context, pool *pgxpool.Pool) (postgresPoolIdentity, error) {
	tx, err := d.beginPostgresOn(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return postgresPoolIdentity{}, err
	}
	defer tx.Rollback(ctx)
	if err := verifyPGDurability(ctx, tx); err != nil {
		return postgresPoolIdentity{}, err
	}
	var identity postgresPoolIdentity
	if err := tx.QueryRow(ctx, "SELECT current_database(), current_schema()").Scan(&identity.database, &identity.schema); err != nil {
		return postgresPoolIdentity{}, err
	}
	return identity, tx.Commit(ctx)
}

// Activate redirects subsequent acquisitions before returning success. Callers
// drain application work first. Existing coordination transactions may finish
// on the old pool; retirement waits for them without blocking new transactions.
// A candidate prepared against an earlier pool generation cannot overwrite a
// newer replacement. Cancellation or validation failure leaves current intact.
func (p *PreparedPostgresPool) Activate(ctx context.Context) error {
	if p == nil {
		return errors.New("store: postgres pool preparation is missing")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("store: postgres pool preparation is closed")
	}
	if p.activated {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.db.engine == EngineSQLite {
		if err := p.db.CheckAdmission(ctx); err != nil {
			return err
		}
		p.activated = true
		return nil
	}
	owner := p.db.pool
	candidate := p.candidate
	if candidate == nil {
		// Pin the prior generation for a no-op's validation too.
		generation, err := owner.pin()
		if err != nil {
			return err
		}
		defer generation.acquiring.Done()
		if generation != p.previous {
			return errors.New("store: postgres pool preparation is stale")
		}
		candidate = generation.pool
	}
	// Retain the migration exclusion through publication. This read-only
	// transaction has no durable state to commit after the pointer changes.
	tx, err := p.db.beginPostgresOn(ctx, candidate, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if err := verifyPGDurability(ctx, tx); err != nil {
		return err
	}
	var identity postgresPoolIdentity
	if err := tx.QueryRow(ctx, "SELECT current_database(), current_schema()").Scan(&identity.database, &identity.schema); err != nil {
		return err
	}
	if identity != p.identity {
		return errors.New("store: postgres replacement pool source changed")
	}
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.closed {
		return errPostgresPoolClosed
	}
	if owner.current != p.previous {
		return errors.New("store: postgres pool preparation is stale")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.candidate != nil {
		owner.current = &postgresPoolGeneration{pool: p.candidate, done: make(chan struct{})}
		p.candidate = nil
		owner.retireLocked(p.previous)
	}
	p.activated = true
	delete(owner.prepared, p)
	return nil
}

// Close is idempotent. After activation the DB owns the pool and this handle
// cannot close it. Before activation all candidate connections are released.
func (p *PreparedPostgresPool) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	if p.db.pool != nil {
		p.db.pool.mu.Lock()
		delete(p.db.pool.prepared, p)
		p.db.pool.mu.Unlock()
	}
	if p.candidate != nil {
		p.candidate.Close()
		p.candidate = nil
	}
	return nil
}

// VerifiedPostgresSource is a short-lived in-process proof of an alternate
// connection descriptor for this exact live datastore. It grants no migration
// or deployment authority and retains no credential or raw locator. Its digest
// becomes useful only when an authorized coordinator signs the exact rollout.
type VerifiedPostgresSource struct {
	owner           *DB
	descriptor      [32]byte
	issued, expires time.Time
	digest          string
}

const postgresSourceProofLifetime = 5 * time.Minute

var errPostgresSourceProof = errors.New("store: candidate source does not prove the current datastore")

// Digest returns opaque evidence, never the raw or unsalted descriptor hash.
func (p *VerifiedPostgresSource) Digest() string {
	if p == nil {
		return ""
	}
	return p.digest
}

// VerifyPostgresSource proves an alias/credential change for the same live
// PostgreSQL database. Cloned installation metadata is insufficient: a separate
// candidate connection must also observe two unpredictable transaction locks
// held by this DB. Both transactions roll back without durable writes.
func (d *DB) VerifyPostgresSource(ctx context.Context, candidateDSN string) (*VerifiedPostgresSource, error) {
	if d == nil || d.engine != EnginePostgres || d.pool == nil || !d.admission.Valid() || candidateDSN == "" {
		return nil, errPostgresSourceProof
	}
	if err := config.ValidatePostgresDSN(candidateDSN); err != nil {
		return nil, errPostgresSourceProof
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, errPostgresSourceProof
	}
	if err := d.provePostgresSource(ctx, candidateDSN, nonce[:16]); err != nil {
		return nil, errPostgresSourceProof
	}
	instance, incarnation, err := d.RecoveryIdentity()
	if err != nil {
		return nil, errPostgresSourceProof
	}
	issued := time.Now().UTC()
	proof := &VerifiedPostgresSource{
		owner: d, descriptor: sha256.Sum256([]byte(candidateDSN)),
		issued: issued, expires: issued.Add(postgresSourceProofLifetime),
	}
	// The private random salt prevents the public evidence digest from serving
	// as an offline oracle for guessed DSN passwords or hostnames.
	hash := sha256.New()
	_, _ = hash.Write([]byte("hikyo-same-postgres-source-v1\x00"))
	_, _ = hash.Write(nonce[:])
	_, _ = hash.Write(proof.descriptor[:])
	_, _ = hash.Write([]byte(instance + "\x00" + incarnation + "\x00" + issued.Format(time.RFC3339Nano)))
	proof.digest = hex.EncodeToString(hash.Sum(nil))
	return proof, nil
}

// ValidateFor must run immediately before signing/submitting the exact rollout
// and after rereading the immutable installed alias. It rechecks the live
// challenge, not only immutable admission metadata, so changed recovery state
// or a changed DNS destination cannot reuse earlier evidence. Expiry is never
// extended by validation. The installed rollout authority owns execution.
func (p *VerifiedPostgresSource) ValidateFor(ctx context.Context, current *DB, candidateDSN string, now time.Time) error {
	if p == nil || p.owner == nil || p.owner != current || p.digest == "" || now.Before(p.issued) || !now.Before(p.expires) {
		return errPostgresSourceProof
	}
	descriptor := sha256.Sum256([]byte(candidateDSN))
	if subtle.ConstantTimeCompare(descriptor[:], p.descriptor[:]) != 1 {
		return errPostgresSourceProof
	}
	if _, err := current.VerifyPostgresSource(ctx, candidateDSN); err != nil {
		return errPostgresSourceProof
	}
	if !time.Now().Before(p.expires) {
		return errPostgresSourceProof
	}
	return nil
}

func (d *DB) provePostgresSource(ctx context.Context, candidateDSN string, challenge []byte) error {
	// Connection parsing errors can contain credentials and locators. None may
	// cross this private helper's public, non-distinguishing error boundary.
	cfg, err := pgxpool.ParseConfig(candidateDSN)
	if err != nil {
		return err
	}
	source, err := d.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer rollbackPostgresSourceProof(ctx, source)
	if err := verifyPGDurability(ctx, source); err != nil {
		return err
	}
	var identity postgresPoolIdentity
	if err := source.QueryRow(ctx, "SELECT pg_catalog.current_database(), pg_catalog.current_schema()").Scan(&identity.database, &identity.schema); err != nil {
		return err
	}
	candidate, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = candidate.Close(cleanup)
	}()
	checked, err := d.beginPostgresOn(ctx, candidate, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer rollbackPostgresSourceProof(ctx, checked)
	if err := verifyPGDurability(ctx, checked); err != nil {
		return err
	}
	if err := proveSharedPostgresLocks(ctx, source, checked, challenge); err != nil {
		return err
	}
	var candidateIdentity postgresPoolIdentity
	if err := checked.QueryRow(ctx, "SELECT pg_catalog.current_database(), pg_catalog.current_schema()").Scan(&candidateIdentity.database, &candidateIdentity.schema); err != nil {
		return err
	}
	if candidateIdentity != identity {
		return errPostgresSourceProof
	}
	if err := verifyPostgresRuntimePrivileges(ctx, source, checked, identity.schema); err != nil {
		return err
	}
	return ctx.Err()
}

// proveSharedPostgresLocks takes the locks of challenge in source and refuses a
// candidate that can take them too. Only a session on the same database of the same
// running server cannot: a clone or a byte copy has locks of its own.
func proveSharedPostgresLocks(ctx context.Context, source, candidate *PostgresTransaction, challenge []byte) error {
	var keys [2][2]int32
	if _, err := binary.Decode(challenge, binary.BigEndian, &keys); err != nil {
		return err
	}
	for _, key := range keys {
		for _, side := range []struct {
			tx   *PostgresTransaction
			free bool
		}{{source, true}, {candidate, false}} {
			var acquired bool
			if err := side.tx.QueryRow(ctx, "SELECT pg_catalog.pg_try_advisory_xact_lock($1,$2)", key[0], key[1]).Scan(&acquired); err != nil {
				return err
			}
			if acquired != side.free {
				return errPostgresSourceProof
			}
		}
	}
	return nil
}

func rollbackPostgresSourceProof(ctx context.Context, tx *PostgresTransaction) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = tx.Rollback(cleanup)
}

// verifyPostgresRuntimePrivileges reads ACLs without exercising writes. Resolve
// relation OIDs from the admitted source transaction, not a candidate-controlled
// search path. Ordinary runtime CRUD and consistent backups need the grants
// below; migrations, restore, and DDL retain their separate operator authority.
func verifyPostgresRuntimePrivileges(ctx context.Context, source, candidate *PostgresTransaction, schema string) error {
	var allowed, single bool
	var owner uint32
	if err := candidate.QueryRow(ctx, "SELECT pg_catalog.has_schema_privilege($1, 'USAGE')", schema).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return errPostgresSourceProof
	}
	rows, err := source.Query(ctx, `SELECT c.oid, c.relname, c.relkind::text FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=$1 AND c.relkind IN ('r','p','S') ORDER BY c.relname`, schema)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var oid uint32
		var name, kind string
		if err := rows.Scan(&oid, &name, &kind); err != nil {
			return err
		}
		count++
		privileges := []string{"SELECT", "INSERT", "UPDATE", "DELETE"}
		function := "pg_catalog.has_table_privilege"
		if kind == "S" {
			function = "pg_catalog.has_sequence_privilege"
			privileges = []string{"SELECT", "USAGE"}
			if name == "goose_db_version_id_seq" {
				privileges = []string{"SELECT"}
			}
		} else {
			switch name {
			case "goose_db_version", "upgrade_nonces", "audit_prune_floor":
				privileges = []string{"SELECT"}
			case "upgrade_control", "upgrade_pending":
				// Admission's ROW SHARE table lock and every boot's trust refresh need UPDATE.
				privileges = []string{"SELECT", "UPDATE"}
			}
		}
		for _, privilege := range privileges {
			// PostgreSQL's comma-separated privilege argument means ANY, not ALL.
			// One call per privilege makes the conjunction explicit.
			if err := candidate.QueryRow(ctx, "SELECT "+function+"($1::oid,$2::text)", oid, privilege).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return errPostgresSourceProof
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count == 0 {
		return errPostgresSourceProof
	}
	// Audit pruning deletes in functions. A source that cannot change audit rows is a
	// separate server role: then HIKYO_DB must stay the owner, which grants its rights.
	if err := source.QueryRow(ctx, `SELECT c.relowner, pg_catalog.has_table_privilege(c.oid, 'UPDATE') FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname='audit_tenant_events'`, schema).Scan(&owner, &single); err != nil {
		return err
	}
	// Ordinary functions, of which the server calls some, and the two that prune.
	if err := candidate.QueryRow(ctx, `SELECT (($1 AND pg_catalog.bool_and(pg_catalog.has_function_privilege(p.oid, 'EXECUTE')))
 OR pg_catalog.pg_has_role($2::oid, 'MEMBER')) FROM pg_catalog.pg_proc p WHERE p.pronamespace=pg_catalog.to_regnamespace(pg_catalog.quote_ident($3))
 AND p.proname <> 'audit_prune_limits' AND (NOT p.prosecdef OR p.proname IN ('prune_tenant_audit','prune_instance_audit'))`, single, owner, schema).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return errPostgresSourceProof
	}
	return nil
}
