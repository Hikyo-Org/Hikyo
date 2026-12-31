// Package adapter defines the compiled-in deployment-module seam. Provider
// implementations receive plaintext only for the lifetime of Sync; adapter
// configuration, planning, and connection tests cannot carry it.
package adapter

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
)

const SentinelName = "MANAGED_BY_HIKYO"

type Surface string

const (
	Secret   Surface = "secret"
	Variable Surface = "variable"
)

type Classification string

const (
	SecretClassification Classification = "secret"
	ConfigClassification Classification = "config"
)

type DestinationKind string

const (
	Repository   DestinationKind = "repository"
	Organization DestinationKind = "organization"
	Environment  DestinationKind = "environment"
	// JSONObject delivers the whole selected manifest as one AWS Secrets
	// Manager secret holding a canonical JSON object.
	JSONObject DestinationKind = "json-object"
	// PerKey delivers each selected key as its own AWS Secrets Manager secret.
	PerKey DestinationKind = "per-key"
	// WorkersScript is one Cloudflare Workers script: Owner is the account id,
	// Name the script name.
	WorkersScript DestinationKind = "workers-script"
	// PagesProject is one Cloudflare Pages project environment: Owner is the
	// account id, Name the project, Environment preview or production.
	PagesProject DestinationKind = "pages-project"
)

type LedgerState string

const (
	Reserved   LedgerState = "reserved"
	Dispatched LedgerState = "dispatched"
	Owned      LedgerState = "owned"
	Released   LedgerState = "released"
)

type Config struct {
	Origin string
	// Provider transport options. Only GitLab accepts them today; every other
	// provider refuses a non-empty value so a pin is never silently ignored.
	// SPKIPin is base64(sha256(SubjectPublicKeyInfo)) and is checked after
	// normal chain verification. CABundlePEM adds trust anchors for a
	// self-hosted instance. AllowPersonalToken is the documented protected
	// opt-in for a broader personal access token.
	SPKIPin            string
	CABundlePEM        string
	AllowPersonalToken bool
}

// HasProviderOptions reports whether any provider-specific transport option
// is set.
func (c Config) HasProviderOptions() bool {
	return c.SPKIPin != "" || c.CABundlePEM != "" || c.AllowPersonalToken
}

// VariableOptions are per-target delivery flags. Only GitLab accepts them.
// Secret-classified keys are always masked; masking cannot be switched off.
type VariableOptions struct {
	// Protected exposes managed variables only to protected branches and tags.
	Protected bool
	// Hidden creates secret-classified variables as masked and hidden.
	Hidden bool
	// Expand lets the provider expand $VARIABLE references inside values.
	// The default (false) delivers values byte-exactly as raw variables.
	Expand bool
}

func (o VariableOptions) IsZero() bool { return o == VariableOptions{} }

type Destination struct {
	Kind                  DestinationKind
	Owner                 string
	Name                  string
	Environment           string
	NumericID             int64
	RepositoryID          int64
	Visibility            string
	SelectedRepositoryIDs []int64
	// Scope is the GitLab environment_scope ("*" for every environment).
	// It is empty for every other provider.
	Scope string
}

type Target struct {
	ID          string
	Environment string
	Destination Destination
	NamePrefix  string
	Generation  int64
	Options     VariableOptions
}

type Access struct {
	Credential string
}

// CredentialAAD binds an adapter credential ciphertext to its adapter row.
// All seal and open sites share this owner so their byte contract cannot drift.
func CredentialAAD(orgID, projectID, adapterID string) crypto.ProjectFieldAAD {
	return crypto.ProjectFieldAAD{
		OrgID: orgID, ProjectID: projectID,
		OwnerTable: "adapters", OwnerRowID: adapterID, FieldTag: "credential",
	}
}

type ConnectionRequest struct {
	Config                  Config
	Destination             Destination
	Access                  Access
	Gate                    func(context.Context) error
	AllowEnvironmentCreate  bool
	BeforeEnvironmentCreate func(context.Context) error
	AfterEnvironmentCreate  func(context.Context, error) error
}

type Connection struct {
	Version             string
	DestinationID       int64
	RepositoryID        int64
	CredentialExpiresAt time.Time
}

type ManifestEntry struct {
	KeyID          string
	CanonicalName  string
	Classification Classification
	Value          string
}

func (m ManifestEntry) Surface() Surface {
	if m.Classification == ConfigClassification {
		return Variable
	}
	return Secret
}

type LedgerEntry struct {
	Surface       Surface
	EffectiveName string
	State         LedgerState
	// Missing records that Hikyo owns this name but the provider no longer has
	// it. This makes PATCH-404 -> POST crash safe without treating the retry as
	// an unowned capture attempt.
	Missing bool
	// AdoptionPending is durable explicit adoption evidence newer than every
	// successful provider write for this scoped name. Owned alone is not consent
	// to take over a path whose provider ownership markers disappeared.
	AdoptionPending bool
	// AdoptionVersion is the non-secret provider version observed by the fresh
	// plan artifact, never a value hash or a guessed write outcome.
	AdoptionVersion *int64
	// AdoptionWitness binds AWS consent to the complete resource and current version.
	// It is canonical metadata, never plaintext or a value hash.
	AdoptionWitness string
}

type Disposition string

const (
	Create   Disposition = "create"
	Update   Disposition = "update"
	Delete   Disposition = "delete"
	Conflict Disposition = "conflict"
	Unknown  Disposition = "unknown-until-sync"
)

type Change struct {
	Surface       Surface
	EffectiveName string
	Disposition   Disposition
	// ObservedProviderVersion remains internal to plan/adoption custody. The
	// public API still carries only the opaque plan artifact and name selection.
	ObservedProviderVersion *int64
	ObservedProviderWitness string `json:"-"`
}

type PlanRequest struct {
	Config   Config
	Target   Target
	Access   Access
	Manifest []ManifestEntry
	Ledger   []LedgerEntry
	Gate     func(context.Context) error
}

type Plan struct {
	Changes  []Change
	Warnings []string
}

type SyncRequest struct {
	Config   Config
	Target   Target
	Access   Access
	Manifest []ManifestEntry
	Ledger   []LedgerEntry
	// Teardown is explicit and fail-closed. Every ordinary sync desires both
	// sentinels; only a tombstoned target's scrub sets this true.
	Teardown bool
	// Completed names were durably finished earlier in this leased job before
	// an in-job provider-rate wait. Modules skip them when plaintext is reloaded.
	Completed []Change
	// JobID is the outbox job this attempt belongs to. It is identical across
	// every retry of one job, so a provider that supports request idempotency
	// tokens can replay an unknown outcome without writing twice.
	JobID string
	// Source pins the exact source scope and revision this job converges.
	// Providers that carry provenance on the wire (encrypted-webhook) require it.
	Source Source
}

// Source identifies the published revision a sync job delivers.
type Source struct {
	OrgID         string
	ProjectID     string
	EnvironmentID string
	Revision      int64
}

type SyncResult struct {
	Changes   []Change
	Conflicts []Change
	Failed    []Change
	Warnings  []string
}

type Effect struct {
	Surface       Surface
	EffectiveName string
	Disposition   Disposition
	KeyID         string
	// RequireExplicitRecovery durably marks Vault custody uncertain BEFORE a
	// provider mutation. Process death cannot leave an Owned replay authority.
	RequireExplicitRecovery bool
	// InputRevision is worker-bound provenance for acknowledged progress. The
	// worker overrides module input with the admitted loaded source revision.
	InputRevision int64
}

type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeFailure Outcome = "failure"
	OutcomeUnknown Outcome = "unknown"
)

type Completion struct {
	Outcome        Outcome
	State          LedgerState
	ReleaseLedger  bool
	Conflict       bool
	Missing        bool
	ProviderStatus int
	Finding        string
	// ProtocolFloor is what a confirmed encrypted webhook delivery with protocol 2 or 3 proved.
	// Zero for every other completion.
	ProtocolFloor ProtocolFloor
}

// ProtocolFloor is the lowest protocol version that an encrypted webhook origin may still use.
type ProtocolFloor struct {
	Origin   string
	Protocol int
}

// Journal is the durable half of Sync. Prepare runs immediately before each
// external request and must atomically persist the ownership transition and
// INTENT. Complete atomically persists the OUTCOME and resulting ledger state.
// Gate re-authorizes the recorded authority and checks the target generation.
type Journal interface {
	Gate(ctx context.Context, effect Effect) error
	Reserve(ctx context.Context, effect Effect) (LedgerState, error)
	Prepare(ctx context.Context, effect Effect, prior LedgerState) error
	// Finish atomically writes the terminal OUTCOME, applies the final ledger
	// state or explicitly releases the ledger row, records any conflict artifact, and releases
	// the provider-write lease held since Prepare.
	Finish(ctx context.Context, effect Effect, completion Completion) error
	// Refuse atomically records a pre-dispatch conflict artifact and releases a
	// bare reservation. It writes no OUTCOME because no provider call began.
	Refuse(ctx context.Context, effect Effect) error
	// ReleaseReservation drops a bare, undispatched reservation that is no
	// longer desired. It records no conflict or OUTCOME and is fenced to the
	// exact current target generation.
	ReleaseReservation(ctx context.Context, effect Effect) error
}

// Module is the locked four-operation, in-process seam.
type Module interface {
	ValidateConfig(Config) error
	TestConnection(context.Context, ConnectionRequest) (Connection, error)
	Plan(context.Context, PlanRequest) (Plan, error)
	Sync(context.Context, SyncRequest, Journal) (SyncResult, error)
}

var effectiveName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// ValidateManifest enforces byte-exact Forgejo delivery. Refusal names the
// key; no normalization or encoding changes application semantics silently.
func ValidateManifest(prefix string, entries []ManifestEntry) error {
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name := prefix + entry.CanonicalName
		switch {
		case entry.Classification != SecretClassification && entry.Classification != ConfigClassification:
			return fmt.Errorf("adapter: %s: unknown classification %q", entry.CanonicalName, entry.Classification)
		case name == prefix+SentinelName:
			return fmt.Errorf("adapter: %s: effective name is reserved for the management sentinel", entry.CanonicalName)
		case len(name) > 128:
			return fmt.Errorf("adapter: %s: effective name exceeds Forgejo's 128-byte limit", entry.CanonicalName)
		case !effectiveName.MatchString(name):
			return fmt.Errorf("adapter: %s: effective name %q is not uppercase Forgejo identifier syntax", entry.CanonicalName, name)
		case strings.HasPrefix(name, "FORGEJO_"), strings.HasPrefix(name, "GITHUB_"), strings.HasPrefix(name, "GITEA_"):
			return fmt.Errorf("adapter: %s: effective name %q uses a reserved provider prefix", entry.CanonicalName, name)
		case entry.Classification == ConfigClassification && name == "CI":
			return fmt.Errorf("adapter: %s: Forgejo reserves CI on the variable surface", entry.CanonicalName)
		case strings.ContainsRune(entry.Value, '\r'):
			return fmt.Errorf("adapter: %s: Forgejo normalizes carriage returns", entry.CanonicalName)
		}
		normalized := strings.ToUpper(name)
		if _, ok := seen[normalized]; ok {
			return fmt.Errorf("adapter: %s: effective name %q collides case-insensitively", entry.CanonicalName, name)
		}
		seen[normalized] = struct{}{}
	}
	return nil
}

// ValidateGitHubActionsManifest applies GitHub's name and byte contract.
// Unlike Forgejo, GitHub permits FORGEJO_, GITEA_, and CI; only GITHUB_ is
// provider-reserved.
func ValidateGitHubActionsManifest(prefix string, entries []ManifestEntry, values bool) error {
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name := prefix + entry.CanonicalName
		switch {
		case entry.Classification != SecretClassification && entry.Classification != ConfigClassification:
			return fmt.Errorf("github-actions: %s: unknown classification %q", entry.CanonicalName, entry.Classification)
		case name == prefix+SentinelName:
			return fmt.Errorf("github-actions: %s: effective name is reserved for management sentinel", entry.CanonicalName)
		case !effectiveName.MatchString(name):
			return fmt.Errorf("github-actions: %s: effective name %q is not uppercase GitHub Actions identifier syntax", entry.CanonicalName, name)
		case strings.HasPrefix(name, "GITHUB_"):
			return fmt.Errorf("github-actions: %s: effective name %q uses reserved GITHUB_ prefix", entry.CanonicalName, name)
		case values && entry.Classification == ConfigClassification && entry.Value == "":
			return fmt.Errorf("github-actions: %s: GitHub does not accept empty variable values", entry.CanonicalName)
		case values && entry.Classification == SecretClassification && len(entry.Value) > 47952:
			return fmt.Errorf("github-actions: %s: secret value exceeds GitHub's 47952-byte plaintext limit", entry.CanonicalName)
		case values && entry.Classification == ConfigClassification && len(entry.Value) > 48000:
			return fmt.Errorf("github-actions: %s: variable value exceeds GitHub's 48000-byte limit", entry.CanonicalName)
		case values && strings.ContainsRune(entry.Value, '\x00'):
			return fmt.Errorf("github-actions: %s: NUL-containing values are not workflow-byte-exact", entry.CanonicalName)
		case values && !utf8.ValidString(entry.Value):
			return fmt.Errorf("github-actions: %s: non-UTF-8 values cannot be represented byte-exactly by GitHub's JSON API", entry.CanonicalName)
		}
		normalized := strings.ToUpper(name)
		if _, ok := seen[normalized]; ok {
			return fmt.Errorf("github-actions: %s: effective name %q collides case-insensitively", entry.CanonicalName, name)
		}
		seen[normalized] = struct{}{}
	}
	return nil
}

// gitLabKey is GitLab's CI/CD variable key syntax.
var gitLabKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// gitLabMaskable is the one pinned copy of GitLab's documented masked-value
// rule: a single line of at least 8 characters from this alphabet.
var gitLabMaskable = regexp.MustCompile(`^[A-Za-z0-9_@:.~+/=-]{8,}$`)

// GitLabMaskable applies Hikyo's conservative GitLab masking policy. It never returns or
// formats the value.
func GitLabMaskable(value string) bool { return gitLabMaskable.MatchString(value) }

// ValidateGitLabManifest applies GitLab's key and masking contract before any
// job is enqueued. Secret-classified values must be maskable: masking is never
// silently disabled. Refusals name the key and never the value.
func ValidateGitLabManifest(prefix string, entries []ManifestEntry, values bool) error {
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name := prefix + entry.CanonicalName
		switch {
		case entry.Classification != SecretClassification && entry.Classification != ConfigClassification:
			return fmt.Errorf("gitlab: %s: unknown classification %q", entry.CanonicalName, entry.Classification)
		case strings.EqualFold(name, prefix+SentinelName):
			return fmt.Errorf("gitlab: %s: effective name is reserved for the management sentinel", entry.CanonicalName)
		case len(name) > 255:
			return fmt.Errorf("gitlab: %s: effective name exceeds GitLab's 255-character key limit", entry.CanonicalName)
		case !gitLabKey.MatchString(name):
			return fmt.Errorf("gitlab: %s: effective name %q is not GitLab variable key syntax", entry.CanonicalName, name)
		case strings.HasPrefix(strings.ToUpper(name), "CI_"), strings.HasPrefix(strings.ToUpper(name), "GITLAB_"), strings.EqualFold(name, "CI"):
			return fmt.Errorf("gitlab: %s: effective name %q shadows a GitLab predefined variable", entry.CanonicalName, name)
		case values && entry.Classification == SecretClassification && !GitLabMaskable(entry.Value):
			return fmt.Errorf("gitlab: %s: secret value cannot be masked by GitLab (needs a single line of at least 8 characters from A-Z a-z 0-9 _ @ : . ~ + / = -); exclude the key", entry.CanonicalName)
		case values && strings.ContainsRune(entry.Value, '\x00'):
			return fmt.Errorf("gitlab: %s: NUL-containing values are not job-byte-exact", entry.CanonicalName)
		case values && !utf8.ValidString(entry.Value):
			return fmt.Errorf("gitlab: %s: non-UTF-8 values cannot be represented byte-exactly by GitLab's JSON API", entry.CanonicalName)
		}
		normalized := strings.ToUpper(name)
		if _, ok := seen[normalized]; ok {
			return fmt.Errorf("gitlab: %s: effective name %q collides case-insensitively", entry.CanonicalName, name)
		}
		seen[normalized] = struct{}{}
	}
	if prefix != "" {
		seen[strings.ToUpper(prefix+SentinelName)] = struct{}{}
		for _, entry := range entries {
			if _, exists := seen[strings.ToUpper(entry.CanonicalName)]; exists {
				return fmt.Errorf("gitlab: %s: canonical alias collides with a deployed variable; change the prefix or selection", entry.CanonicalName)
			}
		}
	}
	return nil
}

// EncryptedWebhookValueLimit bounds one plaintext value. Each value is encrypted
// into its own envelope, far under the protocol's ciphertext bound.
const EncryptedWebhookValueLimit = 256 << 10

// ValidateEncryptedWebhookManifest applies the receiver protocol's name
// and value contract. Values travel as JSON strings inside the ciphertext,
// so they must be valid UTF-8 to be delivered byte-exactly.
func ValidateEncryptedWebhookManifest(prefix string, entries []ManifestEntry, values bool) error {
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name := prefix + entry.CanonicalName
		switch {
		case entry.Classification != SecretClassification && entry.Classification != ConfigClassification:
			return fmt.Errorf("encrypted-webhook: %s: unknown classification %q", entry.CanonicalName, entry.Classification)
		case name == prefix+SentinelName:
			return fmt.Errorf("encrypted-webhook: %s: effective name is reserved for the management sentinel", entry.CanonicalName)
		case len(name) > 256:
			return fmt.Errorf("encrypted-webhook: %s: effective name exceeds the protocol's 256-byte limit", entry.CanonicalName)
		case !effectiveName.MatchString(name):
			return fmt.Errorf("encrypted-webhook: %s: effective name %q is not uppercase identifier syntax", entry.CanonicalName, name)
		case values && len(entry.Value) > EncryptedWebhookValueLimit:
			return fmt.Errorf("encrypted-webhook: %s: value exceeds the %d-byte limit", entry.CanonicalName, EncryptedWebhookValueLimit)
		case values && !utf8.ValidString(entry.Value):
			return fmt.Errorf("encrypted-webhook: %s: non-UTF-8 values cannot be delivered byte-exactly", entry.CanonicalName)
		}
		normalized := strings.ToUpper(name)
		if _, ok := seen[normalized]; ok {
			return fmt.Errorf("encrypted-webhook: %s: effective name %q collides case-insensitively", entry.CanonicalName, name)
		}
		seen[normalized] = struct{}{}
	}
	return nil
}

// CloudflareValueLimit is the documented per-variable size limit shared by
// Workers secrets and Pages environment variables.
const CloudflareValueLimit = 5 * 1024

var cloudflareName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidateCloudflareManifest applies the Workers binding-name rule shared by
// Workers secrets and Pages variables. Every entry, including config, is
// delivered as secret_text, so classification never selects a plaintext type.
// Effective names are limited to 64 bytes and must be unique ignoring case.
// When values is true, values must be UTF-8 and at most CloudflareValueLimit
// bytes. Invalid classifications, names, or checked values return an error.
func ValidateCloudflareManifest(prefix string, entries []ManifestEntry, values bool) error {
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name := prefix + entry.CanonicalName
		switch {
		case entry.Classification != SecretClassification && entry.Classification != ConfigClassification:
			return fmt.Errorf("cloudflare: %s: unknown classification %q", entry.CanonicalName, entry.Classification)
		case strings.EqualFold(name, prefix+SentinelName):
			return fmt.Errorf("cloudflare: %s: effective name is reserved for the management sentinel", entry.CanonicalName)
		case len(name) > 64:
			return fmt.Errorf("cloudflare: %s: effective name exceeds the 64-byte binding-name limit", entry.CanonicalName)
		case !cloudflareName.MatchString(name):
			return fmt.Errorf("cloudflare: %s: effective name %q is not a Cloudflare binding identifier", entry.CanonicalName, name)
		case values && len(entry.Value) > CloudflareValueLimit:
			return fmt.Errorf("cloudflare: %s: value exceeds Cloudflare's %d-byte variable limit", entry.CanonicalName, CloudflareValueLimit)
		case values && !utf8.ValidString(entry.Value):
			return fmt.Errorf("cloudflare: %s: non-UTF-8 values cannot be represented byte-exactly by Cloudflare's JSON API", entry.CanonicalName)
		}
		// The ledger normalizes names to upper case, so names that differ only
		// by case would share one ownership row.
		normalized := strings.ToUpper(name)
		if _, ok := seen[normalized]; ok {
			return fmt.Errorf("cloudflare: %s: effective name %q collides case-insensitively", entry.CanonicalName, name)
		}
		seen[normalized] = struct{}{}
	}
	return nil
}

// ValidateProviderManifest applies the named provider's manifest rules,
// returning an error for an unknown provider or invalid entries. The values
// flag enables value checks where the provider's validator supports them.
func ValidateProviderManifest(provider, prefix string, entries []ManifestEntry, values bool) error {
	kind, err := ParseProvider(provider)
	if err != nil {
		return err
	}
	switch kind {
	case GitHubActionsProvider:
		return ValidateGitHubActionsManifest(prefix, entries, values)
	case GitLabProvider:
		return ValidateGitLabManifest(prefix, entries, values)
	case ForgejoProvider:
		return ValidateManifest(prefix, entries)
	case AWSSecretsManagerProvider:
		return fmt.Errorf("adapter: %s validation requires the target destination", provider)
	case EncryptedWebhookProvider:
		return ValidateEncryptedWebhookManifest(prefix, entries, values)
	case VaultKVProvider:
		return ValidateVaultKVManifest(prefix, entries, values)
	case CloudflareProvider:
		return ValidateCloudflareManifest(prefix, entries, values)
	default:
		return fmt.Errorf("adapter: unknown provider %q", provider)
	}
}

// ValidateTargetManifest is the destination-aware form of
// ValidateProviderManifest. Cloud secret managers derive effective names from
// the destination as well as the prefix, so they need the whole route.
func ValidateTargetManifest(provider string, destination Destination, prefix string, entries []ManifestEntry, values bool) error {
	kind, err := ParseProvider(provider)
	if err != nil {
		return err
	}
	if kind == AWSSecretsManagerProvider {
		return ValidateAWSSecretsManagerManifest(destination, prefix, entries, values)
	}
	if destination.Kind == JSONObject || destination.Kind == PerKey {
		return fmt.Errorf("adapter: %s does not support destination kind %q", provider, destination.Kind)
	}
	return ValidateProviderManifest(provider, prefix, entries, values)
}

// Claim is one provider name a target configuration will own.
type Claim struct {
	Surface       Surface
	EffectiveName string
	KeyID         string
}

// ClaimedNames lists every provider name a target configuration owns,
// including management sentinels where the provider stores them as names.
// Stores use it to refuse two targets claiming one destination name.
func ClaimedNames(provider string, destination Destination, prefix string, manifest []ManifestEntry) []Claim {
	if Provider(provider) == AWSSecretsManagerProvider {
		return awsClaims(destination, prefix, manifest)
	}
	out := []Claim{{Surface: Secret, EffectiveName: prefix + SentinelName}, {Surface: Variable, EffectiveName: prefix + SentinelName}}
	for _, entry := range manifest {
		out = append(out, Claim{Surface: entry.Surface(), EffectiveName: prefix + entry.CanonicalName, KeyID: entry.KeyID})
	}
	return out
}

// ConsumptionForTarget renders the names-only consumption snippet an operator
// copies into the workload. It never carries values.
func ConsumptionForTarget(provider string, destination Destination, prefix string, entries []ManifestEntry) (string, error) {
	if Provider(provider) == AWSSecretsManagerProvider {
		if err := ValidateAWSSecretsManagerManifest(destination, prefix, entries, false); err != nil {
			return "", err
		}
		return renderAWSConsumption(destination, prefix, entries), nil
	}
	return WorkflowForProvider(provider, prefix, entries)
}

// WorkflowForProvider validates names and renders provider wiring: Cloudflare
// bindings, an empty string for encrypted-webhook, or workflow mappings otherwise.
// Prefixing is provider wiring; applications continue to receive canonical
// names in every environment. Manifest validation errors propagate.
func WorkflowForProvider(provider, prefix string, entries []ManifestEntry) (string, error) {
	// Aliases must take the same branch as their canonical id.
	if kind, err := ParseProvider(provider); err == nil {
		provider = string(kind)
	}
	if provider == string(VaultKVProvider) {
		return "", fmt.Errorf("vault-kv: workflow mapping requires mount and path; use VaultKVMapping")
	}
	if err := ValidateProviderManifest(provider, prefix, entries, false); err != nil {
		return "", err
	}
	if provider == string(GitLabProvider) {
		return renderGitLabJob(prefix, entries), nil
	}
	if provider == string(EncryptedWebhookProvider) {
		// A receiver consumes names directly; there is no CI workflow to wire.
		return "", nil
	}
	if provider == string(CloudflareProvider) {
		return renderCloudflareBindings(prefix, entries), nil
	}
	return renderWorkflow(prefix, entries), nil
}

// VaultKVValueLimit keeps one KV v2 write inside the default 1 MiB integrated
// storage entry after JSON escaping and version metadata.
const VaultKVValueLimit = 512 << 10

var vaultKVName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// ValidateVaultKVManifest applies the Vault/OpenBao KV v2 path contract. Every
// effective name becomes exactly one path segment under the target's path
// prefix, holding a single "value" field. Secret and config classifications
// share that one tree, so names must be unique across both surfaces ignoring
// case. Effective names are limited to 255 bytes. When values is true, values
// must be UTF-8 and at most VaultKVValueLimit bytes. Invalid classifications,
// names, or checked values return an error.
func ValidateVaultKVManifest(prefix string, entries []ManifestEntry, values bool) error {
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name := prefix + entry.CanonicalName
		switch {
		case entry.Classification != SecretClassification && entry.Classification != ConfigClassification:
			return fmt.Errorf("vault-kv: %s: unknown classification %q", entry.CanonicalName, entry.Classification)
		case strings.EqualFold(name, prefix+SentinelName):
			return fmt.Errorf("vault-kv: %s: effective name is reserved for the management sentinel", entry.CanonicalName)
		case len(name) > 255:
			return fmt.Errorf("vault-kv: %s: effective name exceeds the 255-byte path segment limit", entry.CanonicalName)
		case !vaultKVName.MatchString(name) || name == "." || name == "..":
			return fmt.Errorf("vault-kv: %s: effective name %q is not a single safe KV path segment", entry.CanonicalName, name)
		case values && !utf8.ValidString(entry.Value):
			return fmt.Errorf("vault-kv: %s: non-UTF-8 values cannot be represented byte-exactly by the KV v2 JSON API", entry.CanonicalName)
		case values && len(entry.Value) > VaultKVValueLimit:
			return fmt.Errorf("vault-kv: %s: value exceeds the %d-byte KV v2 delivery limit", entry.CanonicalName, VaultKVValueLimit)
		}
		normalized := strings.ToUpper(name)
		if _, ok := seen[normalized]; ok {
			return fmt.Errorf("vault-kv: %s: effective name %q collides case-insensitively", entry.CanonicalName, name)
		}
		seen[normalized] = struct{}{}
	}
	return nil
}

// VaultKVMapping renders names only: the KV v2 path each canonical name is
// delivered to, for Vault Agent, External Secrets, or application wiring.
// Entries are sorted by canonical name without changing the input. Manifest
// name validation errors propagate; mount and pathPrefix must already be valid.
func VaultKVMapping(mount, pathPrefix, prefix string, entries []ManifestEntry) (string, error) {
	if err := ValidateVaultKVManifest(prefix, entries, false); err != nil {
		return "", err
	}
	rows := slices.Clone(entries)
	slices.SortFunc(rows, func(a, b ManifestEntry) int { return strings.Compare(a.CanonicalName, b.CanonicalName) })
	var out strings.Builder
	out.WriteString("# Vault/OpenBao KV v2: one secret per key, field \"value\".\n")
	out.WriteString("env:\n")
	for _, entry := range rows {
		_, _ = fmt.Fprintf(&out, "  %s: %s/%s/%s%s#value\n", entry.CanonicalName, mount, pathPrefix, prefix, entry.CanonicalName)
	}
	return out.String(), nil
}

// RecipientSetNeedsCeremony classifies the exact locked narrowing cases.
// Only all->private, all->selected, and removal from an unchanged selected
// set may skip the full recipient-set authorization ceremony.
func RecipientSetNeedsCeremony(oldVisibility string, oldIDs []int64, newVisibility string, newIDs []int64) bool {
	oldSet := slices.Sorted(slices.Values(oldIDs))
	newSet := slices.Sorted(slices.Values(newIDs))
	if oldVisibility == newVisibility {
		if oldVisibility != "selected" || slices.Equal(oldSet, newSet) {
			return false
		}
		for _, id := range newSet {
			if !slices.Contains(oldSet, id) {
				return true
			}
		}
		return false
	}
	return !(oldVisibility == "all" && (newVisibility == "private" || newVisibility == "selected"))
}

// renderGitLabJob maps prefixed CI/CD variables back to canonical names in a
// .gitlab-ci.yml job. GitLab injects variables directly, so without a prefix
// no mapping is required.
func renderGitLabJob(prefix string, entries []ManifestEntry) string {
	rows := slices.Clone(entries)
	slices.SortFunc(rows, func(a, b ManifestEntry) int { return strings.Compare(a.CanonicalName, b.CanonicalName) })
	var out strings.Builder
	if prefix == "" {
		out.WriteString("# GitLab injects these CI/CD variables into every matching job:\n")
		for _, entry := range rows {
			_, _ = fmt.Fprintf(&out, "#   %s\n", entry.CanonicalName)
		}
		return out.String()
	}
	out.WriteString("variables:\n")
	for _, entry := range rows {
		_, _ = fmt.Fprintf(&out, "  %s: $%s%s\n", entry.CanonicalName, prefix, entry.CanonicalName)
	}
	return out.String()
}

// renderCloudflareBindings shows where each key lands in the Worker or Pages
// Function environment. Every binding is secret_text regardless of class.
func renderCloudflareBindings(prefix string, entries []ManifestEntry) string {
	rows := slices.Clone(entries)
	slices.SortFunc(rows, func(a, b ManifestEntry) int { return strings.Compare(a.CanonicalName, b.CanonicalName) })
	var out strings.Builder
	out.WriteString("# Cloudflare secret_text bindings, read as env.<binding>\n")
	for _, entry := range rows {
		_, _ = fmt.Fprintf(&out, "%s: env.%s%s\n", entry.CanonicalName, prefix, entry.CanonicalName)
	}
	return out.String()
}

func renderWorkflow(prefix string, entries []ManifestEntry) string {
	rows := slices.Clone(entries)
	slices.SortFunc(rows, func(a, b ManifestEntry) int { return strings.Compare(a.CanonicalName, b.CanonicalName) })
	var out strings.Builder
	out.WriteString("env:\n")
	for _, entry := range rows {
		surface := "secrets"
		if entry.Classification == ConfigClassification {
			surface = "vars"
		}
		_, _ = fmt.Fprintf(&out, "  %s: ${{ %s.%s%s }}\n", entry.CanonicalName, surface, prefix, entry.CanonicalName)
	}
	return out.String()
}

var (
	ErrConflict      = errors.New("adapter: exists, unowned")
	ErrSuperseded    = errors.New("adapter: target generation superseded")
	ErrUnauthorized  = errors.New("adapter: recorded authority no longer authorized")
	ErrProviderAuth  = errors.New("adapter: provider credential was refused")
	ErrIndeterminate = errors.New("adapter: provider outcome indeterminate")
	// ErrOperatorReview stops automatic attempts when provider write provenance
	// cannot be established safely. Fresh explicit consent is needed to resume.
	ErrOperatorReview = errors.New("adapter: provider outcome requires operator review")
	ErrVersionFloor   = errors.New("adapter: Forgejo requires version >= 1.21")
	ErrDestinationID  = errors.New("adapter: destination numeric id changed")
	ErrProviderBusy   = errors.New("adapter: provider write is still in flight")
	ErrQueueFull      = errors.New("adapter: target outbox queue limit reached")
	ErrLedgerFull     = errors.New("adapter: target ownership ledger limit reached")
	ErrRateLimited    = errors.New("adapter: provider rate limited")
	// ErrAckForged means a provider answered with an acknowledgement that
	// failed signature or binding verification. It is terminal: the attempt
	// is not retried and the target needs operator attention.
	ErrAckForged = errors.New("adapter: provider acknowledgement failed verification")
)

// RetryAtError lets a provider preserve an authoritative rate-limit deadline
// through the generic outbox boundary without retaining plaintext in memory.
type RetryAtError interface {
	error
	RetryAt() time.Time
}

func ProviderRetryAt(err error) (time.Time, bool) {
	var retry RetryAtError
	if !errors.As(err, &retry) {
		return time.Time{}, false
	}
	return retry.RetryAt(), true
}
