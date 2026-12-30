// Package config parses flags and environment strictly and fail-fast
// (system-architecture ADR § Tooling defaults): unknown HIKYO_* keys warn,
// missing prod-critical keys refuse to start, nothing silently conjures a
// database.
package config

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Remote apply is retired at configuration admission as well as runtime. Keep
// the shared refusal vocabulary here: config is a leaf package.
const RemoteApplyDisabledReason = "Remote apply is disabled: the legacy updater cannot prove migration-safe rollback. For a nightly on a Linux systemd host with SQLite, run sudo hikyo upgrade. For stable releases and other installs, follow https://hikyo.app/docs/upgrades/."

var ErrRemoteApplyDisabled = errors.New(RemoteApplyDisabledReason)

type Engine string

const (
	EngineSQLite   Engine = "sqlite"
	EnginePostgres Engine = "postgres"
)

// Datastore is the parsed, validated datastore selection.
type Datastore struct {
	Engine          Engine
	Path            string // sqlite file path
	DSN             string // postgres DSN
	RuntimeDSN      string // HIKYO_DB_RUNTIME: the server's restricted role; empty serves with DSN
	PostgresStorage PostgresStorage
	PostgresPoolMax int32 // HIKYO_PG_POOL_MAX override; zero uses DSN/locked default
}

// PostgresStorage identifies the kubelet and PVC hosting the database filesystem.
// Empty fields disable measurement. These are deployment bootstrap inputs.
type PostgresStorage struct {
	KubeletURL string
	Namespace  string
	PVC        string
	Node       string
}

// ReleaseTrustSettings are the release-trust variables as read, unvalidated:
// config is a leaf, so callers convert to releasetrust.ReleaseTrustSettings
// (the conversion breaks the build if the fields drift) and validate there.
type ReleaseTrustSettings struct {
	Mode           string // HIKYO_RELEASE_TRUST
	PQRootFile     string // HIKYO_PQ_ROOT_FILE
	PQRootSHA256   string // HIKYO_PQ_ROOT_SHA256
	PQEvidenceDir  string // HIKYO_PQ_EVIDENCE_DIR
	ApprovedSHA256 string // HIKYO_RELEASE_APPROVED_SHA256
}

// UpgradeConfiguration holds installation paths, public evidence and the
// dedicated scratch database connection. Private custody keys stay in the vault.
type UpgradeConfiguration struct {
	Unattended            bool
	ScratchPostgresDSN    string
	BundleDirectory       string
	StateDirectory        string
	EvidenceDirectory     string
	CiphertextPath        string
	OperatorPublicKeyFile string
	OperatorInstanceID    string
	TargetManifestSHA256  string
	RevocationCheck       string
	RevocationURL         string
	// RevocationProxy, when set, supplies the proxy settings the revocation fetcher honours
	// instead of the process environment. `hikyo upgrade` and the native security service
	// pass the host's own file here. It is never read from the environment itself.
	RevocationProxy *ProxySettings
	// RevocationDirectory, when set, holds the revocation list and floor instead of
	// StateDirectory, and RevocationPeer names the service's own folder, which is read before
	// the service stops. `hikyo upgrade` and the native security service set both from the host
	// configuration. Neither is ever read from the environment.
	RevocationDirectory  string
	RevocationPeer       *RevocationPeer
	LegacyWritersStopped bool
}

// RevocationPeer is the service's revocation folder and the user that owns it.
type RevocationPeer struct {
	Directory string
	UID, GID  int
	// Owner is "user:group", for the command that hands a file back.
	Owner string
	// Repair decides about root's own revocation files left in Directory; see
	// bridgerevocation.Peer.Repair. Nil leaves them, and the check refuses with the steps.
	Repair func(files []string, handOver func() ([]string, error)) error
}

// ProxySettings are the HTTP_PROXY, HTTPS_PROXY and NO_PROXY values of one environment.
type ProxySettings struct{ HTTP, HTTPS, None string }

type Config struct {
	// ManagedInputs are unvalidated one-time seed inputs. The owning service
	// consults them only after the database confirms no managed binding exists.
	// In particular, a stale file must never decide or stop anything after
	// adoption: the boot reads one only to report that it is superseded.
	ManagedInputs     map[string]string
	ManagedNodeInputs map[string]string
	Upgrade           UpgradeConfiguration
	// ReleaseTrust is the operator's local release-trust posture (DEC-14). It is
	// bootstrap-only: nothing managed or downloaded may set a trust anchor.
	ReleaseTrust ReleaseTrustSettings
	// Applied upgrade selection is external bootstrap metadata, never user paths.
	UpgradeSource         string
	UpgradeMaterialDigest string
	Dev                   bool
	Listen                string
	OperationalListen     string
	// CLISocket is an optional same-user Unix socket for credential-bearing
	// local CLI traffic. It is bootstrap-only and never a managed runtime path.
	CLISocket string
	// SecurityMaintenanceStatusFile is an optional public file the separate
	// maintenance coordinator writes. The server only reads it.
	SecurityMaintenanceStatusFile string
	TLSCertFile                   string
	TLSKeyFile                    string
	TLSPQCertFile                 string
	TLSPQKeyFile                  string
	ConfigRolloutEnrollment       string
	ConfigRolloutSigningKey       string
	// TLS PEM contents are consumed only after managed node activation. Runtime
	// callers must never reopen the original bootstrap file paths.
	TLSCertPEM string
	TLSKeyPEM  string
	// TLSPQCertPEM and TLSPQKeyPEM are the optional second listener pair, an
	// ML-DSA-65 chain served to clients that offer that scheme (DEC-23).
	TLSPQCertPEM      string
	TLSPQKeyPEM       string
	TrustedProxyCIDRs []string
	// RefusePublicAdmin is HIKYO_ADMIN_PUBLIC_CHANNEL=refuse: under the
	// instance-admin step-up, only local host access may use instance authority.
	RefusePublicAdmin bool
	// LoopbackIsHost is HIKYO_ADMIN_LOOPBACK_IS_HOST=true: direct loopback TCP
	// counts as host access. A proxy on the same host that adds no forwarding
	// header is then indistinguishable from the operator.
	LoopbackIsHost bool
	AutoMigrate    bool
	Store          Datastore

	// DirectoryProxy is the OPTIONAL forward proxy the outbound directory
	// client tunnels through, from HIKYO_DIRECTORY_PROXY. Empty is the default
	// and means direct egress.
	//
	// It is EXPLICIT CONFIGURATION and nothing else for fleet traffic:
	// http.ProxyFromEnvironment is deliberately not consulted by the directory,
	// pairing or operator clients, because ambient HTTP_PROXY discovery would let
	// a process's environment redirect authenticated fleet traffic. Clients that
	// carry no fleet credentials do honour the proxy environment: the recovery
	// bridge revocation fetcher (internal/bridgerevocation), because a proxy-only
	// host would otherwise see the endpoint as unreachable and fall back to the
	// bridge's not_after, and the CLI and desktop shell transports. Whatever a
	// proxy returns is still verified against the pinned recovery key. https only:
	// the CONNECT request names the remote host, so a plaintext proxy publishes the
	// fleet topology to the path.
	DirectoryProxy string
	// PairingSPKIPin optionally states the externally served TLS public key.
	// Managed owner configuration is its authority after adoption.
	PairingSPKIPin string

	// AdapterEgressPolicy is loaded once at startup from the operator-owned
	// policy file. Entries are keyed by an exact canonical HTTPS origin; a
	// private address is usable only for the origin whose entry contains it.
	AdapterEgressPolicy map[string][]netip.Prefix

	// AdapterAWSWorkloadIdentity is the node operator's opt-in, from
	// HIKYO_ADAPTER_AWS_WORKLOAD_IDENTITY=allow, for AWS Secrets Manager
	// adapters that borrow this node's own AWS identity (ambient, assume-role,
	// web-identity). Off by default: without it only static keys are accepted,
	// so a project administrator cannot act with the server's IAM role.
	AdapterAWSWorkloadIdentity bool

	// OIDCEgressPolicy grants private-network access only to exact federation endpoint origins.
	OIDCEgressPolicy map[string][]netip.Prefix

	// EncryptedWebhook is the instance-admin registry of encrypted webhook
	// receivers (#163), loaded once at startup from the operator-owned file
	// named by HIKYO_ENCRYPTED_WEBHOOK_FILE. Tenants can bind an encrypted-webhook
	// adapter only to an origin listed here; nil means none is configured.
	// Cryptographic validation (fingerprint confirmation, key syntax) happens
	// in the app layer before the server serves.
	EncryptedWebhook *EncryptedWebhookConfig

	// DynamicEgressPolicy is the dynamic-secret (#147) equivalent, keyed by an
	// exact postgres:// origin. A self-hosted PostgreSQL target is normally on a
	// private address, so without an entry the default-deny public-egress rule
	// refuses it; this is the explicit operator allow-list that permits it.
	DynamicEgressPolicy map[string][]netip.Prefix

	// ExternalOrigin is the instance's public origin (scheme + host), used to
	// build per-provider OIDC redirect URIs (A1). Never derived from a request
	// header. When unset, uses the listen scheme and port with localhost for a
	// 127.0.0.1, ::1 or wildcard bind. Other listen hosts are retained.
	ExternalOrigin string
	// ExternalOriginExplicit records whether the operator supplied
	// ExternalOrigin (flag, HIKYO_EXTERNAL_ORIGIN or a managed value) rather
	// than it falling back to the listen-derived local origin. A registration policy
	// refuses to open on a derived origin (#579 d6, `no-public-origin`): a
	// sign-up mail or redirect naming 127.0.0.1 or a container hostname is
	// useless to a stranger.
	ExternalOriginExplicit bool

	// MCPEnabled gates the separately versioned MCP protocol endpoint. It is
	// off unless the operator explicitly enables it. MCPAllowedOrigins is the
	// exact allowlist for requests that carry a browser Origin header; an empty
	// list still permits non-browser clients that omit Origin.
	MCPEnabled        bool
	MCPAllowedOrigins []string
	// MCPWriteEnabled installs the stage-and-validate write tools into the MCP
	// registry (mcp-write ADR § 5). It is a second, independent flag: it
	// requires MCPEnabled, defaults off, and controls availability only; the
	// per-operation authorization formula and audit event stay the gate.
	MCPWriteEnabled bool

	// SecondFactor is the instance's sign-in second-factor policy (#760):
	// "required" gates a password login on an account with no factor into
	// enrolment; "optional" keeps today's local floor. Fresh installs default to
	// "required" (greenfield strict); an upgrade keeps "optional" via the
	// runtimeconfig migration so an existing instance's posture is unchanged.
	SecondFactor string
	// TLSProfile is the native listener's transport key-exchange policy (#1127):
	// "compat" is the parse default and what existing installs keep; a new
	// install's unset value is raised at boot (TLSInstallDefault). "strict" requires TLS 1.3 and
	// the hybrid X25519MLKEM768 group (handshake confidentiality only, not
	// post-quantum authentication). Owner-managed: an adopted value outranks the
	// bootstrap environment, which only seeds it. Vocabulary is owned by
	// tlspolicy.ParseProfile; config stays a leaf package and mirrors the names.
	TLSProfile string
	// TLSInstallDefault is read from the datastore at boot, never from the
	// environment: the profile this install was initialized with. It decides
	// what an unselected profile means on a listener with a certificate.
	TLSInstallDefault string
	// MaxKeysPerProject is shared owner policy, reloaded through managed config.
	MaxKeysPerProject     int
	DefaultKeysPerProject int

	// Root-key source descriptor — never the key material itself; the crypto
	// package reads and validates it at boot. Only `hikyo server` consults it.
	RootKeyFile    string // --root-key-file (also covers systemd LoadCredential paths)
	RootKeyFromEnv bool   // HIKYO_ROOT_KEY is set (documented weakest tier)
	// NewRootKeyFile is the NEW root source consulted only by
	// `rotate-root-key --prepare` (HIKYO_NEW_ROOT_KEY_FILE). Empty means no
	// rotation is configured, and prepare refuses rather than reading the wire —
	// no root key material ever crosses the API.
	NewRootKeyFile string
	// NewRootSource is the managed node alias for explicit root preparation.
	// It never contains a file path or root key.
	NewRootSource string

	// Auth tuning. The Argon2id parameters may be raised for stronger
	// hardware and never lowered: boot verifies them against the floor the
	// human-auth ADR fixes and refuses to start below it, rather than
	// degrading quietly. AdmissionBudgetMiB derives the pre-authentication
	// concurrency, so raising the KDF memory lowers concurrency automatically
	// instead of silently doubling the memory bill.
	Argon2MemoryKiB    uint32
	Argon2Time         uint32
	Argon2Parallelism  uint8
	AdmissionBudgetMiB int
	// ContainerMemoryBytes is the memory limit the server, or `hikyo upgrade` on
	// a host, detected at startup, never an operator input. Zero means none, or
	// another command.
	ContainerMemoryBytes int64

	// Backup export configuration (#76, ops spec section 11). Recipients are
	// PUBLIC age recipients; the private backup identity never touches this
	// process, this configuration or the datastore — it is a separate custody
	// store from the root key by requirement, not by convention.
	//
	// Dir is where automatic exports are published. It is REQUIRED when
	// recipients are configured: an export policy with no destination is a
	// backup that silently goes nowhere, which is the failure mode the loud
	// skip exists to prevent.
	BackupRecipients []string
	BackupDir        string
	// Disaster-recovery schedule (#145, ops spec section 11). Scheduling is
	// enabled exactly when recipients and a destination are configured
	// (BackupScheduled); the knobs below then bound it. Each has a default
	// and a range, and a value outside the range is a startup error rather
	// than a clamp: a retention of 400 days silently becoming 180 is the
	// kind of quiet correction the ops spec forbids.
	BackupInterval          time.Duration // HIKYO_BACKUP_INTERVAL, default 24h, minimum 1h
	BackupRPO               time.Duration // HIKYO_BACKUP_RPO, default 26h, at least the interval
	AuditAccessRetainDays   int           // HIKYO_AUDIT_ACCESS_RETAIN_DAYS, 90 by default
	AuditSecurityRetainDays int           // HIKYO_AUDIT_SECURITY_RETAIN_DAYS, 365 by default
	BackupRetainCount       int           // HIKYO_BACKUP_RETAIN_COUNT, default 7, minimum 1; protects only within 180 days
	BackupRetainDays        int           // HIKYO_BACKUP_RETAIN_DAYS, earlier pruning outside count; default/max 180
	BackupRTOTarget         time.Duration // HIKYO_BACKUP_RTO_TARGET, default 30m; the drill's verdict line

	// DevAdmissionPerIPPerMinute raises the per-source-IP pre-auth allowance.
	// Zero means the locked default.
	//
	// It exists for one caller — the browser flow suite, which drives every
	// login of every flow from one loopback address, a traffic shape the
	// default is deliberately not sized for. It is refused outside development
	// mode (see Load), so no production instance can have its ceiling raised
	// by an environment variable, and the key name says so out loud for anyone
	// who copies it into a compose file.
	DevAdmissionPerIPPerMinute int
	// DevServiceBudgetsDisabled disables the authenticated, in-memory expensive
	// operation budgets for a development server. It exists for the browser flow
	// suite, whose scenarios intentionally reuse one principal while exercising
	// more than the production publish allowance. Load refuses the override
	// outside --dev; false keeps the production budget enabled.
	DevServiceBudgetsDisabled bool
	// DevAdapterFakeProvider replaces the deployment-adapter provider modules
	// with an in-process, in-memory stand-in (#157). It exists for the browser
	// flow suite, which cannot reach a real HTTPS provider from inside the
	// harness; every other part of the adapter path (ceremonies, outbox,
	// ledger, INTENT/OUTCOME journaling, audit) stays real. Load refuses the
	// override outside --dev.
	DevAdapterFakeProvider bool
	// ReauthWindow is the instance-default disclosure reauthentication
	// window (human-auth ADR section Assurance; permission-model ADR's
	// per-environment knob inherits it). Zero - the production default - means
	// every disclosure takes its own ceremony, which only WebAuthn can honour;
	// a non-zero window lets TOTP open a sliding window. --dev sets 15 minutes
	// when the key is absent so an evaluation instance can reveal with an
	// authenticator alone.
	ReauthWindow time.Duration

	// BootDeadline bounds the pre-serving boot phase (migrations included):
	// past it /healthz turns unhealthy so liveness restarts a stalled process.
	// HIKYO_BOOT_DEADLINE, default 30m; 0 disables.
	BootDeadline time.Duration
	// UpdateChannel is this server installation's release notification track.
	UpdateChannel string
	// UpdaterSocket is retained only to reject legacy enablement explicitly.
	// A nonempty value fails config loading and server boot.
	UpdaterSocket string

	// HA enables multi-node application-tier high availability (#146): the
	// scheduler runs singleton work under a fenced datastore lease, admission
	// counters are shared across nodes, and this node registers in the live
	// node table. It requires PostgreSQL, a stable unique NodeID, and an
	// explicitly configured shared root-key authority. It is refused on sqlite
	// and refused when no root-key source is configured, at boot rather than
	// as a degraded single-node fallback.
	HA bool
	// NodeID is this node's stable unique identity (HIKYO_NODE_ID). The chart
	// uses Pod identity for HA and Deployment identity for enrolled singletons.
	// An empty standalone identity is normalized to local by the runtime.
	NodeID string
}

// TLSProfileKey is the managed owner key that carries the profile.
const TLSProfileKey = "HIKYO_TLS_PROFILE"

// TLS profile names. tlspolicy.Profile owns the semantics; a test pins equality.
const (
	TLSProfileCompat = "compat"
	TLSProfileStrict = "strict"
)

// knownEnv is the closed set of HIKYO_* keys this build understands.
var knownEnv = map[string]bool{
	"HIKYO_AUDIT_ACCESS_RETAIN_DAYS":         true,
	"HIKYO_ADMIN_LOOPBACK_IS_HOST":           true,
	"HIKYO_AUDIT_SECURITY_RETAIN_DAYS":       true,
	"HIKYO_DB":                               true,
	"HIKYO_PG_STORAGE_KUBELET_URL":           true,
	"HIKYO_PG_STORAGE_NAMESPACE":             true,
	"HIKYO_PG_STORAGE_PVC":                   true,
	"HIKYO_PG_STORAGE_NODE":                  true,
	"HIKYO_PG_POOL_MAX":                      true,
	"HIKYO_LISTEN":                           true,
	"HIKYO_OPERATIONAL_LISTEN":               true,
	"HIKYO_CLI_SOCKET":                       true,
	"HIKYO_TLS_CERT_FILE":                    true,
	"HIKYO_TLS_KEY_FILE":                     true,
	"HIKYO_TLS_PQ_CERT_FILE":                 true,
	"HIKYO_TLS_PQ_KEY_FILE":                  true,
	"HIKYO_SECURITY_MAINTENANCE_STATUS_FILE": true,
	"HIKYO_TLS_PROFILE":                      true,
	"HIKYO_EXTERNAL_ORIGIN":                  true,
	"HIKYO_MCP_ENABLED":                      true,
	"HIKYO_MCP_WRITE_ENABLED":                true,
	"HIKYO_SECOND_FACTOR":                    true,
	"HIKYO_MAX_KEYS_PER_PROJECT":             true,
	"HIKYO_DEFAULT_KEYS_PER_PROJECT":         true,
	"HIKYO_MCP_ALLOWED_ORIGINS":              true,
	"HIKYO_TRUSTED_PROXY_CIDRS":              true,
	"HIKYO_ADMIN_PUBLIC_CHANNEL":             true,
	"HIKYO_ROOT_KEY_FILE":                    true,
	"HIKYO_ROOT_KEY":                         true,
	"HIKYO_RELEASE_TRUST":                    true,
	"HIKYO_PQ_ROOT_FILE":                     true,
	"HIKYO_PQ_ROOT_SHA256":                   true,
	"HIKYO_PQ_EVIDENCE_DIR":                  true,
	"HIKYO_RELEASE_APPROVED_SHA256":          true,
	"HIKYO_UPGRADE_BUNDLE":                   true,
	"HIKYO_UPGRADE_UNATTENDED":               true,
	"HIKYO_DB_RUNTIME":                       true,
	"HIKYO_UPGRADE_SCRATCH_POSTGRES_DSN":     true,
	"HIKYO_UPGRADE_STATE_DIR":                true,
	"HIKYO_UPGRADE_EVIDENCE":                 true,
	"HIKYO_UPGRADE_BACKUP":                   true,
	"HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY":      true,
	"HIKYO_UPGRADE_OPERATOR_INSTANCE":        true,
	"HIKYO_UPGRADE_TARGET_MANIFEST":          true,
	"HIKYO_UPGRADE_REVOCATION_CHECK":         true,
	"HIKYO_UPGRADE_REVOCATION_URL":           true,
	"HIKYO_UPGRADE_LEGACY_WRITERS_STOPPED":   true,
	"HIKYO_NEW_ROOT_KEY_FILE":                true,
	"HIKYO_DIRECTORY_PROXY":                  true,
	"HIKYO_PAIRING_SPKI_PIN":                 true,
	"HIKYO_ARGON2_MEMORY_KIB":                true,
	"HIKYO_ARGON2_TIME":                      true,
	"HIKYO_ARGON2_PARALLELISM":               true,
	"HIKYO_ADMISSION_BUDGET_MIB":             true,
	"HIKYO_BACKUP_RECIPIENTS":                true,
	"HIKYO_BACKUP_DIR":                       true,
	"HIKYO_BACKUP_INTERVAL":                  true,
	"HIKYO_BACKUP_RPO":                       true,
	"HIKYO_BACKUP_RETAIN_COUNT":              true,
	"HIKYO_BACKUP_RETAIN_DAYS":               true,
	"HIKYO_BACKUP_RTO_TARGET":                true,
	"HIKYO_BOOT_DEADLINE":                    true,
	"HIKYO_ADAPTER_EGRESS_POLICY_FILE":       true,
	"HIKYO_ADAPTER_AWS_WORKLOAD_IDENTITY":    true,
	"HIKYO_OIDC_EGRESS_POLICY_FILE":          true,
	"HIKYO_DYNAMIC_EGRESS_POLICY_FILE":       true,
	"HIKYO_ENCRYPTED_WEBHOOK_FILE":           true,
	"HIKYO_SEALED_WEBHOOK_FILE":              true,
	"HIKYO_REAUTH_WINDOW_SECONDS":            true,
	"HIKYO_UPDATE_CHANNEL":                   true,
	"HIKYO_MAIL_ADDR":                        true,
	"HIKYO_MAIL_TLS":                         true,
	"HIKYO_MAIL_USER":                        true,
	"HIKYO_MAIL_PASSWORD":                    true,
	"HIKYO_MAIL_PASSWORD_FILE":               true,
	"HIKYO_MAIL_FROM":                        true,
	"HIKYO_MAIL_EHLO":                        true,
	"HIKYO_MAIL_ALLOWED_CIDRS":               true,
	"HIKYO_MAIL_CA_FILE":                     true,
	"HIKYO_UPDATER_SOCKET":                   true,
	"HIKYO_HA":                               true,
	"HIKYO_NODE_ID":                          true,

	// Development-only. Named so the deployment it does not belong in is
	// obvious at a glance, and refused at boot outside --dev regardless.
	"HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE": true,
	"HIKYO_DEV_SERVICE_BUDGETS_DISABLED":    true,
	"HIKYO_DEV_ADAPTER_FAKE_PROVIDER":       true,

	// Client-side keys. They configure no server behaviour, but they are
	// listed here because the unknown-key warning is a typo detector: a
	// mistyped HIKYO_PROJEKT that produced no warning would silently target
	// the wrong project, which is the class of mistake the explicit-first
	// context model exists to prevent.
	"HIKYO_STATE_DIR":      true,
	"HIKYO_TRUST_BUNDLE":   true,
	"HIKYO_CONTEXT":        true,
	"HIKYO_INSTANCE":       true,
	"HIKYO_ORG":            true,
	"HIKYO_PROJECT":        true,
	"HIKYO_ENV":            true,
	"HIKYO_TOKEN":          true,
	"HIKYO_COMPOSE_DOCKER": true,
	"XDG_STATE_HOME":       true,
}

const devSQLitePath = "hikyo-dev.db"

// UpgradePolicyVariables are the operator-owned upgrade settings (the revocation
// policy) that every process launched on the installation's behalf inherits, as
// opposed to the per-upgrade evidence variables each launcher sets itself. A
// launcher that filters HIKYO_UPGRADE_* must carry exactly these through.
var UpgradePolicyVariables = []string{"HIKYO_UPGRADE_REVOCATION_CHECK", "HIKYO_UPGRADE_REVOCATION_URL"}

// PolicyEnvironment is the configured value of each UpgradePolicyVariables entry.
func (u UpgradeConfiguration) PolicyEnvironment() map[string]string {
	return map[string]string{
		"HIKYO_UPGRADE_REVOCATION_CHECK": u.RevocationCheck,
		"HIKYO_UPGRADE_REVOCATION_URL":   u.RevocationURL,
	}
}

// Load parses configuration for a subcommand. getenv supplies single keys;
// environ (os.Environ() shape) is scanned for unknown HIKYO_* keys and may be
// nil. Returned warnings are for the caller to log — Load itself never logs.
func Load(subcommand string, args []string, getenv func(string) string, environ []string) (*Config, []string, error) {
	return load(subcommand, args, getenv, environ, false)
}

func load(subcommand string, args []string, getenv func(string) string, environ []string, deferOwner bool) (*Config, []string, error) {
	return loadWithOptions(subcommand, args, getenv, environ, loadOptions{deferOwner: deferOwner})
}

type loadOptions struct {
	deferOwner bool
	// Parser-only managed policy validation has no node context to recognize a
	// legacy derived IP origin. Actual startup and node application still
	// require a hostname after contextual legacy normalization.
	allowIPOrigin bool
	// parseOnly marks managed validation with no listener context, where the
	// absence of a certificate says nothing about a real node.
	parseOnly bool
}

func loadWithOptions(subcommand string, args []string, getenv func(string) string, environ []string, options loadOptions) (*Config, []string, error) {
	deferOwner := options.deferOwner
	fs := flag.NewFlagSet(subcommand, flag.ContinueOnError)
	dev := fs.Bool("dev", false, "development mode: zero-config sqlite, text logs")
	listen, operationalListen, cliSocket, tlsCertFile, tlsKeyFile, autoMigrate, rootKeyFile := new(string), new(string), new(string), new(string), new(string), new(bool), new(string)
	*autoMigrate = true
	*rootKeyFile = getenv("HIKYO_ROOT_KEY_FILE")
	rolloutEnrollment, rolloutSigningKey := new(string), new(string)
	unattended := new(bool)
	if raw := getenv("HIKYO_UPGRADE_UNATTENDED"); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, nil, errors.New("HIKYO_UPGRADE_UNATTENDED: invalid boolean")
		}
		*unattended = value
	}
	if subcommand == "server" {
		unattended = fs.Bool("upgrade-unattended", *unattended, "allow enrolled noninteractive upgrades before serving")
		listen = fs.String("listen", "", "listen address (default 127.0.0.1:8080, env HIKYO_LISTEN)")
		operationalListen = fs.String("operational-listen", "", "operational listen address (default 127.0.0.1:8081, env HIKYO_OPERATIONAL_LISTEN)")
		cliSocket = fs.String("cli-socket", "", "same-user Unix socket for local CLI traffic (env HIKYO_CLI_SOCKET)")
		tlsCertFile = fs.String("tls-cert-file", "", "TLS certificate chain file (env HIKYO_TLS_CERT_FILE)")
		tlsKeyFile = fs.String("tls-key-file", "", "TLS private key file (env HIKYO_TLS_KEY_FILE)")
		autoMigrate = fs.Bool("auto-migrate", true, "apply pending migrations at boot")
		rootKeyFile = fs.String("root-key-file", *rootKeyFile, "path to the 64-hex-char root key file (mode 0600)")
		rolloutEnrollment = fs.String("config-rollout-enrollment", "", "operator-installed rollout enrollment JSON")
		rolloutSigningKey = fs.String("config-rollout-signing-key", "", "private rollout authorization signer file")
	}
	if err := fs.Parse(args); err != nil {
		return nil, nil, err
	}
	if rest := fs.Args(); len(rest) > 0 {
		return nil, nil, fmt.Errorf("unexpected argument %q", rest[0])
	}
	if (*rolloutEnrollment == "") != (*rolloutSigningKey == "") {
		return nil, nil, errors.New("configuration rollout requires both enrollment and signing-key files")
	}

	var warnings []string
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(k, "HIKYO_") && !knownEnv[k] {
			warnings = append(warnings, fmt.Sprintf("unknown environment key %s ignored", k))
		}
	}

	cfg := &Config{
		ReleaseTrust: ReleaseTrustSettings{
			Mode:           getenv("HIKYO_RELEASE_TRUST"),
			PQRootFile:     getenv("HIKYO_PQ_ROOT_FILE"),
			PQRootSHA256:   getenv("HIKYO_PQ_ROOT_SHA256"),
			PQEvidenceDir:  getenv("HIKYO_PQ_EVIDENCE_DIR"),
			ApprovedSHA256: getenv("HIKYO_RELEASE_APPROVED_SHA256"),
		},
		Upgrade: UpgradeConfiguration{
			Unattended:            *unattended,
			ScratchPostgresDSN:    getenv("HIKYO_UPGRADE_SCRATCH_POSTGRES_DSN"),
			BundleDirectory:       getenv("HIKYO_UPGRADE_BUNDLE"),
			StateDirectory:        getenv("HIKYO_UPGRADE_STATE_DIR"),
			EvidenceDirectory:     getenv("HIKYO_UPGRADE_EVIDENCE"),
			CiphertextPath:        getenv("HIKYO_UPGRADE_BACKUP"),
			OperatorPublicKeyFile: getenv("HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY"),
			OperatorInstanceID:    getenv("HIKYO_UPGRADE_OPERATOR_INSTANCE"),
			TargetManifestSHA256:  getenv("HIKYO_UPGRADE_TARGET_MANIFEST"),
			RevocationCheck:       getenv("HIKYO_UPGRADE_REVOCATION_CHECK"),
			RevocationURL:         getenv("HIKYO_UPGRADE_REVOCATION_URL"),
		},
		Dev:                     *dev,
		AutoMigrate:             *autoMigrate,
		Listen:                  *listen,
		OperationalListen:       *operationalListen,
		CLISocket:               *cliSocket,
		TLSCertFile:             *tlsCertFile,
		TLSKeyFile:              *tlsKeyFile,
		ConfigRolloutEnrollment: *rolloutEnrollment,
		ConfigRolloutSigningKey: *rolloutSigningKey,
		RootKeyFile:             *rootKeyFile,
		RootKeyFromEnv:          getenv("HIKYO_ROOT_KEY") != "",
		NewRootKeyFile:          getenv("HIKYO_NEW_ROOT_KEY_FILE"),
	}
	cfg.ManagedNodeInputs = make(map[string]string)
	for _, key := range managedNodeInputKeys() {
		if raw := getenv(key); raw != "" {
			cfg.ManagedNodeInputs[key] = raw
		}
	}
	if subcommand == "server" {
		nodeFlags := map[string]string{"listen": "HIKYO_LISTEN", "operational-listen": "HIKYO_OPERATIONAL_LISTEN", "tls-cert-file": "HIKYO_TLS_CERT_FILE", "tls-key-file": "HIKYO_TLS_KEY_FILE"}
		fs.Visit(func(f *flag.Flag) {
			if key := nodeFlags[f.Name]; key != "" {
				cfg.ManagedNodeInputs[key] = f.Value.String()
			}
		})
		if deferOwner {
			cfg.Listen, cfg.OperationalListen, cfg.TLSCertFile, cfg.TLSKeyFile = "", "", "", ""
		}
	}
	if subcommand == "server" {
		if cfg.CLISocket == "" {
			cfg.CLISocket = strings.TrimSpace(getenv("HIKYO_CLI_SOCKET"))
		}
		if cfg.CLISocket != "" && (!filepath.IsAbs(cfg.CLISocket) || filepath.Clean(cfg.CLISocket) != cfg.CLISocket) {
			return nil, nil, errors.New("HIKYO_CLI_SOCKET must be an absolute canonical path")
		}
		cfg.SecurityMaintenanceStatusFile = strings.TrimSpace(getenv("HIKYO_SECURITY_MAINTENANCE_STATUS_FILE"))
		if file := cfg.SecurityMaintenanceStatusFile; file != "" && (!filepath.IsAbs(file) || filepath.Clean(file) != file) {
			return nil, nil, errors.New("HIKYO_SECURITY_MAINTENANCE_STATUS_FILE must be an absolute canonical path")
		}
		cfg.UpdaterSocket = strings.TrimSpace(getenv("HIKYO_UPDATER_SOCKET"))
		if cfg.UpdaterSocket != "" {
			return nil, nil, fmt.Errorf("HIKYO_UPDATER_SOCKET: %w; remove this setting to start the server", ErrRemoteApplyDisabled)
		}
	}
	updateChannel := getenv("HIKYO_UPDATE_CHANNEL")
	if updateChannel == "" {
		updateChannel = "stable"
	}
	updateChannel = strings.ToLower(strings.TrimSpace(updateChannel))
	switch updateChannel {
	case "stable", "nightly", "off":
		cfg.UpdateChannel = updateChannel
	default:
		return nil, nil, fmt.Errorf("HIKYO_UPDATE_CHANNEL: channel must be stable, nightly, or off, got %q", updateChannel)
	}
	// Second-factor sign-in policy (#760). Fresh-install default is `required`
	// (greenfield strict); an upgraded instance is seeded `optional` by the
	// runtimeconfig migration so its posture is unchanged until an operator opts in.
	secondFactor := strings.ToLower(strings.TrimSpace(getenv("HIKYO_SECOND_FACTOR")))
	if secondFactor == "" {
		secondFactor = "required"
	}
	switch secondFactor {
	case "required", "optional":
		cfg.SecondFactor = secondFactor
	default:
		return nil, nil, fmt.Errorf("HIKYO_SECOND_FACTOR: policy must be required or optional, got %q", secondFactor)
	}
	// The value is matched exactly: a typo in a security setting must be visible
	// rather than normalized into either profile.
	switch profile := getenv("HIKYO_TLS_PROFILE"); profile {
	case "":
		cfg.TLSProfile = TLSProfileCompat
	case TLSProfileCompat, TLSProfileStrict:
		cfg.TLSProfile = profile
	default:
		return nil, nil, fmt.Errorf("HIKYO_TLS_PROFILE: profile must be %s or %s", TLSProfileCompat, TLSProfileStrict)
	}
	keyLimit, err := uintEnv(getenv, "HIKYO_MAX_KEYS_PER_PROJECT", DefaultMaxKeysPerProject)
	if err != nil {
		return nil, nil, err
	}
	if keyLimit < 1 || keyLimit > MaxKeysPerProjectCeiling {
		return nil, nil, fmt.Errorf("HIKYO_MAX_KEYS_PER_PROJECT: must be between 1 and %d", MaxKeysPerProjectCeiling)
	}
	cfg.MaxKeysPerProject = int(keyLimit)
	defaultKeys, err := uintEnv(getenv, "HIKYO_DEFAULT_KEYS_PER_PROJECT", DefaultKeysPerProject)
	if err != nil {
		return nil, nil, err
	}
	if defaultKeys < 1 || defaultKeys > MaxKeysPerProjectCeiling || defaultKeys > keyLimit {
		return nil, nil, fmt.Errorf("HIKYO_DEFAULT_KEYS_PER_PROJECT: must be between 1 and HIKYO_MAX_KEYS_PER_PROJECT (%d)", keyLimit)
	}
	cfg.DefaultKeysPerProject = int(defaultKeys)
	if raw := getenv("HIKYO_UPGRADE_LEGACY_WRITERS_STOPPED"); raw != "" {
		stopped, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("HIKYO_UPGRADE_LEGACY_WRITERS_STOPPED: invalid boolean")
		}
		cfg.Upgrade.LegacyWritersStopped = stopped
	}
	if cfg.RootKeyFile != "" && cfg.RootKeyFromEnv {
		return nil, nil, fmt.Errorf("both --root-key-file and HIKYO_ROOT_KEY are set: configure exactly one root-key source")
	}
	if cfg.Listen == "" {
		cfg.Listen = getenv("HIKYO_LISTEN")
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8080"
	}
	if subcommand == "server" || subcommand == "admin" {
		var err error
		if cfg.Argon2MemoryKiB, err = uintEnv(getenv, "HIKYO_ARGON2_MEMORY_KIB", 64*1024); err != nil {
			return nil, nil, err
		}
		if cfg.Argon2Time, err = uintEnv(getenv, "HIKYO_ARGON2_TIME", 3); err != nil {
			return nil, nil, err
		}
		parallelism, err := uintEnv(getenv, "HIKYO_ARGON2_PARALLELISM", 2)
		if err != nil {
			return nil, nil, err
		}
		if parallelism > 255 {
			return nil, nil, fmt.Errorf("HIKYO_ARGON2_PARALLELISM: %d exceeds the 255 Argon2id allows", parallelism)
		}
		cfg.Argon2Parallelism = uint8(parallelism)
		reauthDefault := uint64(0)
		if cfg.Dev && getenv("HIKYO_REAUTH_WINDOW_SECONDS") == "" {
			reauthDefault = 900
		}
		reauthSeconds, err := uintEnv(getenv, "HIKYO_REAUTH_WINDOW_SECONDS", reauthDefault)
		if err != nil {
			return nil, nil, err
		}
		if reauthSeconds > 86400 {
			return nil, nil, fmt.Errorf("HIKYO_REAUTH_WINDOW_SECONDS: %d exceeds the 24h ceiling", reauthSeconds)
		}
		cfg.ReauthWindow = time.Duration(reauthSeconds) * time.Second
		if cfg.BootDeadline, err = durationEnv(getenv, "HIKYO_BOOT_DEADLINE", DefaultBootDeadline); err != nil {
			return nil, nil, err
		}
		if cfg.BootDeadline < 0 {
			return nil, nil, errors.New("HIKYO_BOOT_DEADLINE: must not be negative (0 disables the deadline)")
		}
		budget, err := uintEnv(getenv, "HIKYO_ADMISSION_BUDGET_MIB", 272)
		if err != nil {
			return nil, nil, err
		}
		// Admission consumes an int in the limiter. Keep the serialized config
		// portable across architectures instead of allowing uint32-to-int wrap on
		// a 32-bit build.
		if budget > math.MaxInt32 {
			return nil, nil, fmt.Errorf(
				"HIKYO_ADMISSION_BUDGET_MIB: %d exceeds the largest portable integer", budget)
		}
		cfg.AdmissionBudgetMiB = int(budget)

		if err := parseDevelopmentOverrides(cfg, getenv); err != nil {
			return nil, nil, err
		}
	}
	if subcommand == "server" {
		if cfg.OperationalListen == "" {
			cfg.OperationalListen = getenv("HIKYO_OPERATIONAL_LISTEN")
		}
		if cfg.OperationalListen == "" {
			cfg.OperationalListen = "127.0.0.1:8081"
		}
		if cfg.TLSCertFile == "" {
			cfg.TLSCertFile = getenv("HIKYO_TLS_CERT_FILE")
		}
		if cfg.TLSKeyFile == "" {
			cfg.TLSKeyFile = getenv("HIKYO_TLS_KEY_FILE")
		}
		if (cfg.TLSCertFile == "") != (cfg.TLSKeyFile == "") {
			return nil, nil, fmt.Errorf("HIKYO_TLS_CERT_FILE and HIKYO_TLS_KEY_FILE must be configured together")
		}
		cfg.TLSPQCertFile, cfg.TLSPQKeyFile = getenv("HIKYO_TLS_PQ_CERT_FILE"), getenv("HIKYO_TLS_PQ_KEY_FILE")
		if (cfg.TLSPQCertFile == "") != (cfg.TLSPQKeyFile == "") {
			return nil, nil, fmt.Errorf("HIKYO_TLS_PQ_CERT_FILE and HIKYO_TLS_PQ_KEY_FILE must be configured together")
		}
		if cfg.TLSPQCertFile != "" && cfg.TLSCertFile == "" {
			return nil, nil, fmt.Errorf("HIKYO_TLS_PQ_CERT_FILE is a second chain and requires the HIKYO_TLS_CERT_FILE pair")
		}
		if cfg.OperationalListen == cfg.Listen {
			return nil, nil, fmt.Errorf("operational listen %q must differ from public listen", cfg.OperationalListen)
		}
		switch raw := getenv("HIKYO_ADMIN_PUBLIC_CHANNEL"); raw {
		case "", "allow":
		case "refuse":
			cfg.RefusePublicAdmin = true
		default:
			return nil, nil, fmt.Errorf("HIKYO_ADMIN_PUBLIC_CHANNEL: want allow or refuse, got %q", raw)
		}
		switch raw := getenv("HIKYO_ADMIN_LOOPBACK_IS_HOST"); raw {
		case "", "false":
		case "true":
			cfg.LoopbackIsHost = true
		default:
			return nil, nil, fmt.Errorf("HIKYO_ADMIN_LOOPBACK_IS_HOST: want true or false, got %q", raw)
		}
		trustedProxyCIDRs, err := parseTrustedProxyCIDRs(getenv("HIKYO_TRUSTED_PROXY_CIDRS"))
		if err != nil {
			return nil, nil, err
		}
		cfg.TrustedProxyCIDRs = trustedProxyCIDRs
		if !deferOwner && !IsLoopbackListen(cfg.Listen) && cfg.TLSCertFile == "" && len(cfg.TrustedProxyCIDRs) == 0 {
			return nil, nil, fmt.Errorf("non-loopback plaintext listen %q requires HIKYO_TRUSTED_PROXY_CIDRS or a TLS certificate pair", cfg.Listen)
		}
		if !deferOwner && !options.parseOnly {
			if err := requireStrictTLS(cfg.TLSProfile, cfg.TLSCertFile != ""); err != nil {
				return nil, nil, err
			}
		}
		if raw := getenv("HIKYO_DIRECTORY_PROXY"); raw != "" {
			u, err := url.Parse(raw)
			if err != nil || u.Host == "" {
				return nil, nil, fmt.Errorf("HIKYO_DIRECTORY_PROXY: %q is not a URL naming a host", raw)
			}
			if u.Scheme != "https" {
				return nil, nil, fmt.Errorf("HIKYO_DIRECTORY_PROXY: %q must be https — a plaintext "+
					"forward proxy publishes which installations this one talks to", raw)
			}
			cfg.DirectoryProxy = raw
		}
		if raw := getenv("HIKYO_PAIRING_SPKI_PIN"); raw != "" {
			decoded, err := base64.StdEncoding.Strict().DecodeString(raw)
			if err != nil || len(decoded) != 32 || base64.StdEncoding.EncodeToString(decoded) != raw {
				return nil, nil, errors.New("HIKYO_PAIRING_SPKI_PIN must be a canonical base64 SHA-256 public-key fingerprint")
			}
			cfg.PairingSPKIPin = raw
		}
		policy, err := loadOriginEgressPolicy(getenv("HIKYO_ADAPTER_EGRESS_POLICY_FILE"), "HIKYO_ADAPTER_EGRESS_POLICY_FILE")
		if err != nil {
			return nil, nil, err
		}
		cfg.AdapterEgressPolicy = policy
		cfg.AdapterAWSWorkloadIdentity, err = parseAWSWorkloadIdentity(getenv("HIKYO_ADAPTER_AWS_WORKLOAD_IDENTITY"))
		if err != nil {
			return nil, nil, err
		}
		encryptedWebhookFile, err := getenvDeprecatedAlias(getenv, "HIKYO_ENCRYPTED_WEBHOOK_FILE", "HIKYO_SEALED_WEBHOOK_FILE", &warnings)
		if err != nil {
			return nil, nil, err
		}
		encryptedWebhook, err := loadEncryptedWebhookConfig(encryptedWebhookFile)
		if err != nil {
			return nil, nil, err
		}
		cfg.EncryptedWebhook = encryptedWebhook
		oidcPolicy, err := loadOIDCEgressPolicy(getenv("HIKYO_OIDC_EGRESS_POLICY_FILE"))
		if err != nil {
			return nil, nil, err
		}
		cfg.OIDCEgressPolicy = oidcPolicy
		dynamicPolicy, err := loadDynamicEgressPolicy(getenv("HIKYO_DYNAMIC_EGRESS_POLICY_FILE"))
		if err != nil {
			return nil, nil, err
		}
		cfg.DynamicEgressPolicy = dynamicPolicy
	}
	if cfg.ExternalOrigin == "" {
		cfg.ExternalOrigin = getenv("HIKYO_EXTERNAL_ORIGIN")
	}
	cfg.ExternalOriginExplicit = cfg.ExternalOrigin != ""
	if cfg.ExternalOrigin == "" {
		scheme := "http://"
		if cfg.TLSCertFile != "" {
			scheme = "https://"
		}
		host := cfg.Listen
		if listenHost, port, err := net.SplitHostPort(cfg.Listen); err == nil {
			ip := net.ParseIP(listenHost)
			// localhost does not resolve to arbitrary aliases in 127.0.0.0/8.
			if listenHost == "" || (ip != nil && (ip.Equal(net.IPv4(127, 0, 0, 1)) || ip.Equal(net.IPv6loopback) || ip.IsUnspecified())) {
				host = net.JoinHostPort("localhost", port)
			}
		}
		cfg.ExternalOrigin = scheme + host
	}
	origin, err := url.Parse(cfg.ExternalOrigin)
	if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") ||
		origin.Hostname() == "" || origin.User != nil || origin.Path != "" ||
		origin.RawQuery != "" || origin.Fragment != "" ||
		cfg.ExternalOrigin != origin.Scheme+"://"+origin.Host {
		return nil, nil, fmt.Errorf("HIKYO_EXTERNAL_ORIGIN must be an exact canonical HTTP(S) origin without credentials, path, query, or fragment")
	}
	if subcommand == "server" && !options.allowIPOrigin {
		host := strings.TrimRight(origin.Hostname(), ".")
		_, browserIP := browserIPv4(strings.ToLower(host))
		if net.ParseIP(host) != nil || browserIP || strings.Contains(host, ":") {
			return nil, nil, errors.New("HIKYO_EXTERNAL_ORIGIN must use a hostname for WebAuthn, not an IP address; use http://localhost:PORT for local development or configure an HTTPS hostname for this server")
		}
	}
	if subcommand == "server" {
		rawEnabled := strings.TrimSpace(getenv("HIKYO_MCP_ENABLED"))
		if rawEnabled != "" {
			enabled, err := strconv.ParseBool(rawEnabled)
			if err != nil {
				return nil, nil, fmt.Errorf("HIKYO_MCP_ENABLED: %q is not a boolean", rawEnabled)
			}
			cfg.MCPEnabled = enabled
		}
		rawOrigins := strings.TrimSpace(getenv("HIKYO_MCP_ALLOWED_ORIGINS"))
		if rawOrigins != "" && !cfg.MCPEnabled {
			return nil, nil, errors.New("HIKYO_MCP_ALLOWED_ORIGINS requires HIKYO_MCP_ENABLED=true")
		}
		rawWrite := strings.TrimSpace(getenv("HIKYO_MCP_WRITE_ENABLED"))
		if rawWrite != "" {
			write, err := strconv.ParseBool(rawWrite)
			if err != nil {
				return nil, nil, fmt.Errorf("HIKYO_MCP_WRITE_ENABLED: %q is not a boolean", rawWrite)
			}
			if write && !cfg.MCPEnabled {
				return nil, nil, errors.New("HIKYO_MCP_WRITE_ENABLED requires HIKYO_MCP_ENABLED=true")
			}
			cfg.MCPWriteEnabled = write
		}
		if cfg.MCPEnabled {
			if origin.Scheme != "https" && (!cfg.Dev || !isLoopbackHost(origin.Hostname())) {
				return nil, nil, errors.New("MCP requires an https HIKYO_EXTERNAL_ORIGIN; plaintext is allowed only for a loopback origin in development mode")
			}
			cfg.MCPAllowedOrigins, err = parseMCPAllowedOrigins(rawOrigins)
			if err != nil {
				return nil, nil, err
			}
		}
	}

	if err := loadAuditRetention(cfg, getenv); err != nil {
		return nil, nil, err
	}
	if err := loadBackupPolicy(cfg, getenv); err != nil {
		return nil, nil, err
	}

	dbURL := getenv("HIKYO_DB")
	switch {
	case dbURL != "":
		ds, err := parseDatastore(dbURL)
		if err != nil {
			return nil, nil, err
		}
		cfg.Store = ds
	case cfg.Dev:
		cfg.Store = Datastore{Engine: EngineSQLite, Path: devSQLitePath}
	default:
		return nil, nil, fmt.Errorf("no datastore configured: set HIKYO_DB (sqlite:PATH or postgres://...) or pass --dev for zero-config sqlite evaluation")
	}
	if raw := getenv("HIKYO_DB_RUNTIME"); raw != "" {
		runtime, err := parseDatastore(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("HIKYO_DB_RUNTIME: %s", strings.TrimPrefix(err.Error(), "HIKYO_DB: "))
		}
		if cfg.Store.Engine != EnginePostgres || runtime.Engine != EnginePostgres {
			return nil, nil, errors.New("HIKYO_DB_RUNTIME requires PostgreSQL DSNs in both HIKYO_DB and HIKYO_DB_RUNTIME")
		}
		cfg.Store.RuntimeDSN = runtime.DSN
	}
	if raw := strings.TrimSpace(getenv("HIKYO_PG_POOL_MAX")); raw != "" {
		if cfg.Store.Engine != EnginePostgres {
			return nil, nil, errors.New("HIKYO_PG_POOL_MAX requires a PostgreSQL datastore")
		}
		poolMax, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || poolMax <= 0 {
			return nil, nil, fmt.Errorf("HIKYO_PG_POOL_MAX: %q is not a positive 32-bit integer", raw)
		}
		cfg.Store.PostgresPoolMax = int32(poolMax)
	}
	if err := loadPostgresStorage(cfg, getenv); err != nil {
		return nil, nil, err
	}
	if subcommand == "server" {
		if err := loadHAConfig(cfg, getenv); err != nil {
			return nil, nil, err
		}
		if err := validateUnattendedConfig(cfg); err != nil {
			return nil, nil, err
		}
	}
	return cfg, warnings, nil
}

func loadPostgresStorage(cfg *Config, getenv func(string) string) error {
	storage := PostgresStorage{KubeletURL: getenv("HIKYO_PG_STORAGE_KUBELET_URL"), Namespace: getenv("HIKYO_PG_STORAGE_NAMESPACE"), PVC: getenv("HIKYO_PG_STORAGE_PVC"), Node: getenv("HIKYO_PG_STORAGE_NODE")}
	values := []string{storage.KubeletURL, storage.Namespace, storage.PVC, storage.Node}
	set := 0
	for _, value := range values {
		if value != "" {
			set++
		}
	}
	if set == 0 {
		return nil
	}
	if set != len(values) {
		return errors.New("HIKYO_PG_STORAGE_KUBELET_URL, HIKYO_PG_STORAGE_NAMESPACE, HIKYO_PG_STORAGE_PVC and HIKYO_PG_STORAGE_NODE must all be configured together")
	}
	if cfg.Store.Engine != EnginePostgres {
		return errors.New("HIKYO_PG_STORAGE_* requires a PostgreSQL datastore")
	}
	if err := storage.Validate(); err != nil {
		return err
	}
	cfg.Store.PostgresStorage = storage
	return nil
}

// Validate checks the complete operator-supplied database volume mapping.
// An empty mapping is only accepted by Load as an explicit disabled state.
func (storage PostgresStorage) Validate() error {
	origin, err := url.Parse(storage.KubeletURL)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil || storage.KubeletURL != "https://"+origin.Host || origin.Host != strings.ToLower(origin.Host) || strings.HasSuffix(origin.Hostname(), ".") {
		return errors.New("HIKYO_PG_STORAGE_KUBELET_URL must be an exact canonical HTTPS origin without path, credentials, query or fragment")
	}
	if net.ParseIP(origin.Hostname()) == nil && len(validation.IsDNS1123Subdomain(origin.Hostname())) != 0 {
		return errors.New("HIKYO_PG_STORAGE_KUBELET_URL must use an IP address or DNS hostname")
	}
	if strings.HasSuffix(origin.Host, ":") {
		return errors.New("HIKYO_PG_STORAGE_KUBELET_URL has an empty port")
	}
	if port := origin.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 || strconv.Itoa(number) != port {
			return errors.New("HIKYO_PG_STORAGE_KUBELET_URL port must be a canonical integer from 1 through 65535")
		}
	}
	if len(validation.IsDNS1123Label(storage.Namespace)) != 0 || len(validation.IsDNS1123Subdomain(storage.PVC)) != 0 || len(validation.IsDNS1123Subdomain(storage.Node)) != 0 {
		return errors.New("HIKYO_PG_STORAGE_NAMESPACE, HIKYO_PG_STORAGE_PVC and HIKYO_PG_STORAGE_NODE must be exact Kubernetes names")
	}
	return nil
}

func validateUnattendedConfig(cfg *Config) error {
	if !cfg.Upgrade.Unattended {
		return nil
	}
	if cfg.Dev {
		return errors.New("unattended upgrades require a signed production release")
	}
	if cfg.HA {
		return errors.New("unattended upgrades require one replica; HIKYO_HA is unsupported")
	}
	if cfg.ConfigRolloutEnrollment != "" {
		return errors.New("unattended upgrades cannot share authority with configuration rollout enrollment")
	}
	if !cfg.AutoMigrate {
		return errors.New("unattended upgrades require --auto-migrate=true")
	}
	if !filepath.IsAbs(cfg.Upgrade.StateDirectory) {
		return errors.New("unattended upgrades require an absolute persistent HIKYO_UPGRADE_STATE_DIR")
	}
	if cfg.RootKeyFile == "" && !cfg.RootKeyFromEnv {
		return errors.New("unattended upgrades require an explicitly configured persistent root key")
	}
	if cfg.Store.Engine == EnginePostgres {
		scratch, err := parseDatastore(cfg.Upgrade.ScratchPostgresDSN)
		if err != nil || scratch.Engine != EnginePostgres {
			return errors.New("unattended PostgreSQL upgrades require HIKYO_UPGRADE_SCRATCH_POSTGRES_DSN selecting a separate empty database")
		}
		if scratch.DSN == cfg.Store.DSN {
			return errors.New("unattended upgrade scratch database must differ from the live database")
		}
	} else if cfg.Upgrade.ScratchPostgresDSN != "" {
		return errors.New("HIKYO_UPGRADE_SCRATCH_POSTGRES_DSN requires a PostgreSQL source")
	}
	return nil
}

func parseMCPAllowedOrigins(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	seen := make(map[string]bool)
	var origins []string
	for _, part := range strings.Split(raw, ",") {
		candidate := strings.TrimSpace(part)
		parsed, err := url.Parse(candidate)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
			parsed.Host == "" || parsed.User != nil || parsed.Path != "" ||
			parsed.RawQuery != "" || parsed.Fragment != "" ||
			candidate != parsed.Scheme+"://"+parsed.Host {
			return nil, fmt.Errorf("HIKYO_MCP_ALLOWED_ORIGINS: %q is not an exact HTTP(S) origin", candidate)
		}
		if candidate == "null" || candidate == "*" || seen[candidate] {
			return nil, fmt.Errorf("HIKYO_MCP_ALLOWED_ORIGINS: %q is not a unique exact origin", candidate)
		}
		seen[candidate] = true
		origins = append(origins, candidate)
	}
	return origins, nil
}

// loadHAConfig parses and validates the multi-node HA switch. Every
// misconfiguration is a boot refusal, never a silent single-node fallback:
// HA requires PostgreSQL, a stable unique node identity, and an explicitly
// configured shared root-key authority.
func loadHAConfig(cfg *Config, getenv func(string) string) error {
	raw := strings.TrimSpace(getenv("HIKYO_HA"))
	nodeID := strings.TrimSpace(getenv("HIKYO_NODE_ID"))
	// A singleton can also pin its identity across controlled Pod replacement.
	// This does not enable HA or relax its datastore/shared-key requirements.
	cfg.NodeID = nodeID
	if raw == "" {
		return nil
	}
	ha, err := strconv.ParseBool(raw)
	if err != nil {
		return fmt.Errorf("HIKYO_HA: %q is not a boolean", raw)
	}
	if !ha {
		return nil
	}
	if cfg.Store.Engine != EnginePostgres {
		return fmt.Errorf("HIKYO_HA requires a PostgreSQL datastore: sqlite is single-writer and cannot back multi-node HA; set HIKYO_DB to a postgres:// DSN or disable HIKYO_HA")
	}
	if nodeID == "" {
		return fmt.Errorf("HIKYO_HA requires HIKYO_NODE_ID: each node needs a stable unique identity (the chart sets it from the pod name)")
	}
	if cfg.RootKeyFile == "" && !cfg.RootKeyFromEnv {
		return fmt.Errorf("HIKYO_HA requires an explicit shared root-key authority: set --root-key-file or HIKYO_ROOT_KEY; a development auto-generated root key is per-node and would split the installation")
	}
	cfg.HA = true
	cfg.NodeID = nodeID
	return nil
}

// Configuration remains a leaf package. The outbound transport independently
// revalidates this policy before use; configuration never constructs a client.
func loadOIDCEgressPolicy(path string) (map[string][]netip.Prefix, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("HIKYO_OIDC_EGRESS_POLICY_FILE: unreadable or invalid canonical HTTPS origin policy")
	}
	return parseOIDCEgressPolicy(raw)
}

func parseOIDCEgressPolicy(raw []byte) (map[string][]netip.Prefix, error) {
	policy, err := parseOriginEgressPolicy(raw, "HIKYO_OIDC_EGRESS_POLICY_FILE")
	refusal := errors.New("HIKYO_OIDC_EGRESS_POLICY_FILE: unreadable or invalid canonical HTTPS origin policy")
	if err != nil {
		return nil, refusal
	}
	for origin := range policy {
		u, err := url.Parse(origin)
		if err != nil || u.ForceQuery || u.String() != origin {
			return nil, refusal
		}
		host := u.Hostname()
		if host == "" || host != strings.ToLower(host) || strings.HasSuffix(host, ".") || strings.Contains(host, "%") {
			return nil, refusal
		}
		if _, err := netip.ParseAddr(host); err != nil {
			for _, label := range strings.Split(host, ".") {
				if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
					return nil, refusal
				}
				for _, c := range label {
					if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
						return nil, refusal
					}
				}
			}
		}
		if port := u.Port(); port != "" {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
				return nil, refusal
			}
		} else if strings.HasSuffix(u.Host, ":") {
			return nil, refusal
		}
	}
	return policy, nil
}

// parseAWSWorkloadIdentity accepts only the explicit words; anything else is a
// startup refusal rather than a silent default.
func parseAWSWorkloadIdentity(raw string) (bool, error) {
	switch strings.TrimSpace(raw) {
	case "", "deny":
		return false, nil
	case "allow":
		return true, nil
	default:
		return false, fmt.Errorf("HIKYO_ADAPTER_AWS_WORKLOAD_IDENTITY: %q must be allow or deny", raw)
	}
}

func loadOriginEgressPolicy(path, setting string) (map[string][]netip.Prefix, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s: read policy: %w", setting, err)
	}
	return parseOriginEgressPolicy(raw, setting)
}

func parseOriginEgressPolicy(raw []byte, setting string) (map[string][]netip.Prefix, error) {
	var encoded map[string][]string
	if err := json.Unmarshal(raw, &encoded); err != nil {
		return nil, fmt.Errorf("%s: invalid JSON: %w", setting, err)
	}
	out := make(map[string][]netip.Prefix, len(encoded))
	for origin, cidrs := range encoded {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || origin != "https://"+u.Host {
			return nil, fmt.Errorf("%s: origin %q is not an exact canonical HTTPS origin", setting, origin)
		}
		// An empty list stays as an entry for subsequent origin validation.
		if out[origin], err = parsePrefixes(setting, origin, cidrs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// parsePrefixes returns the masked CIDRs of one origin, nil when there are none.
func parsePrefixes(setting, origin string, cidrs []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, rawCIDR := range cidrs {
		prefix, err := netip.ParsePrefix(rawCIDR)
		if err != nil {
			return nil, fmt.Errorf("%s: origin %q has invalid CIDR %q", setting, origin, rawCIDR)
		}
		out = append(out, prefix.Masked())
	}
	return out, nil
}

// loadDynamicEgressPolicy resolves the dynamic-secret egress allow-list. Keys
// are exact postgres:// origins (scheme + user + host[:port] + database, no
// password, no query/fragment); values are the private CIDRs a lease mint may
// dial for that origin. It fails loud on a malformed entry rather than silently
// dropping it.
func loadDynamicEgressPolicy(path string) (map[string][]netip.Prefix, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("HIKYO_DYNAMIC_EGRESS_POLICY_FILE: read policy: %w", err)
	}
	return parseDynamicEgressPolicy(raw)
}

func parseDynamicEgressPolicy(raw []byte) (map[string][]netip.Prefix, error) {
	var encoded map[string][]string
	if err := json.Unmarshal(raw, &encoded); err != nil {
		return nil, fmt.Errorf("HIKYO_DYNAMIC_EGRESS_POLICY_FILE: invalid JSON: %w", err)
	}
	out := make(map[string][]netip.Prefix, len(encoded))
	for origin, cidrs := range encoded {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" ||
			u.User == nil || u.User.Username() == "" || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") == "" {
			return nil, fmt.Errorf("HIKYO_DYNAMIC_EGRESS_POLICY_FILE: origin %q is not an exact postgres:// origin (user@host[:port]/db, no password/query)", origin)
		}
		if _, hasPassword := u.User.Password(); hasPassword {
			return nil, fmt.Errorf("HIKYO_DYNAMIC_EGRESS_POLICY_FILE: origin %q must not embed a password", origin)
		}
		if out[origin], err = parsePrefixes("HIKYO_DYNAMIC_EGRESS_POLICY_FILE", origin, cidrs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// loadBackupPolicy resolves the export recipient set and destination. Both
// halves fail loudly rather than degrading: an unparseable recipient list is
// an error, and recipients without a destination are an error, because the
// only quiet alternative is an instance that believes it is taking backups.
func loadBackupPolicy(cfg *Config, getenv func(string) string) error {
	for _, part := range strings.Split(getenv("HIKYO_BACKUP_RECIPIENTS"), ",") {
		if r := strings.TrimSpace(part); r != "" {
			cfg.BackupRecipients = append(cfg.BackupRecipients, r)
		}
	}
	cfg.BackupDir = strings.TrimSpace(getenv("HIKYO_BACKUP_DIR"))
	if len(cfg.BackupRecipients) > 0 && cfg.BackupDir == "" {
		return errors.New("HIKYO_BACKUP_RECIPIENTS is set but HIKYO_BACKUP_DIR is not: an export policy with no destination writes nothing")
	}
	return loadBackupSchedule(cfg, getenv)
}

// Backup schedule bounds (#145). The retention ceiling is ops-spec section 2:
// 180 days, no unlimited option, because the key hierarchy travels in every
// archive and an immortal backup is an immortal ciphertext archive.
const (
	DefaultBackupInterval    = 24 * time.Hour
	MinBackupInterval        = time.Hour
	DefaultBackupRPO         = 26 * time.Hour
	DefaultBackupRetainCount = 7
	// MaxBackupRetainCount is a loud sanity ceiling: a retain count is a small
	// operational number, and bounding it keeps the uint-to-int conversion
	// below safe on every platform.
	MaxBackupRetainCount    = 100_000
	DefaultBackupRetainDays = 180
	MaxBackupRetainDays     = 180
	DefaultBackupRTOTarget  = 30 * time.Minute
	DefaultBootDeadline     = 30 * time.Minute
)

// BackupScheduled reports whether the in-process export schedule runs: it
// does exactly when an export policy is complete. There is no separate
// enable switch, so an instance with a policy cannot have its schedule
// quietly turned off by one more variable.
func (c *Config) BackupScheduled() bool {
	return len(c.BackupRecipients) > 0 && c.BackupDir != ""
}

// loadBackupSchedule resolves the DR schedule knobs. A schedule knob set on
// an instance with no export policy is refused: it would describe a
// schedule that never runs, and the operator who set it believes otherwise.
func loadBackupSchedule(cfg *Config, getenv func(string) string) error {
	var err error
	if cfg.BackupInterval, err = durationEnv(getenv, "HIKYO_BACKUP_INTERVAL", DefaultBackupInterval); err != nil {
		return err
	}
	if cfg.BackupInterval < MinBackupInterval {
		return fmt.Errorf("HIKYO_BACKUP_INTERVAL: %s is below the %s minimum", cfg.BackupInterval, MinBackupInterval)
	}
	if cfg.BackupRPO, err = durationEnv(getenv, "HIKYO_BACKUP_RPO", DefaultBackupRPO); err != nil {
		return err
	}
	if cfg.BackupRPO < cfg.BackupInterval {
		return fmt.Errorf("HIKYO_BACKUP_RPO: %s is shorter than the %s export interval, so every export would already be late", cfg.BackupRPO, cfg.BackupInterval)
	}
	retainCount, err := uintEnv(getenv, "HIKYO_BACKUP_RETAIN_COUNT", DefaultBackupRetainCount)
	if err != nil {
		return err
	}
	if retainCount < 1 || retainCount > MaxBackupRetainCount {
		return fmt.Errorf("HIKYO_BACKUP_RETAIN_COUNT: %d is outside 1..%d", retainCount, MaxBackupRetainCount)
	}
	cfg.BackupRetainCount = int(retainCount)
	retainDays, err := uintEnv(getenv, "HIKYO_BACKUP_RETAIN_DAYS", DefaultBackupRetainDays)
	if err != nil {
		return err
	}
	if retainDays < 1 || retainDays > MaxBackupRetainDays {
		return fmt.Errorf("HIKYO_BACKUP_RETAIN_DAYS: %d is outside 1..%d (ops spec: backup retention is bounded, no unlimited option exists)", retainDays, MaxBackupRetainDays)
	}
	cfg.BackupRetainDays = int(retainDays)
	if cfg.BackupRTOTarget, err = durationEnv(getenv, "HIKYO_BACKUP_RTO_TARGET", DefaultBackupRTOTarget); err != nil {
		return err
	}
	if cfg.BackupRTOTarget <= 0 {
		return errors.New("HIKYO_BACKUP_RTO_TARGET: must be a positive duration")
	}
	if !cfg.BackupScheduled() {
		for _, key := range []string{"HIKYO_BACKUP_INTERVAL", "HIKYO_BACKUP_RPO", "HIKYO_BACKUP_RETAIN_COUNT", "HIKYO_BACKUP_RETAIN_DAYS"} {
			if strings.TrimSpace(getenv(key)) != "" {
				return fmt.Errorf("%s is set but no export policy is configured: set HIKYO_BACKUP_RECIPIENTS and HIKYO_BACKUP_DIR, or remove it", key)
			}
		}
	}
	return nil
}

// durationEnv parses a Go duration tunable ("24h", "90m"), failing loudly on
// a malformed value for the same reason uintEnv does.
func durationEnv(getenv func(string) string, key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a duration (for example 24h or 90m)", key, raw)
	}
	return d, nil
}

// uintEnv parses an unsigned tunable, failing loudly rather than falling back
// to the default on a malformed value: a typo in a security parameter must
// not silently mean "use the default".
func uintEnv(getenv func(string) string, key string, fallback uint64) (uint32, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return uint32(fallback), nil
	}
	v, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a non-negative integer", key, raw)
	}
	return uint32(v), nil
}

func parseTrustedProxyCIDRs(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	cidrs := make([]string, 0, len(parts))
	for _, part := range parts {
		cidr := strings.TrimSpace(part)
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return nil, fmt.Errorf("HIKYO_TRUSTED_PROXY_CIDRS: invalid CIDR %q", cidr)
		}
		cidrs = append(cidrs, cidr)
	}
	return cidrs, nil
}

// EmitHSTS reports whether responses should carry Strict-Transport-Security.
//
// The gate is the CONFIGURED PUBLIC ORIGIN'S SCHEME, not the presence of a
// native certificate (#517). HSTS is a statement about how the browser reached
// this instance, and a reverse proxy terminating TLS in front of a plaintext
// listener is https to the browser in exactly the way native TLS is. The old
// certificate-presence gate silently withheld the header from every
// proxy deployment, which is the majority shape. The origin is operator
// configuration validated at load time, never a request header, so it cannot
// be talked into the header by a client.
//
// Loopback still never promises: `Strict-Transport-Security` is stored per
// browser-visible HOST, so pinning `localhost` to https would break every other
// plaintext development server on the machine for one year. The bind address
// cannot answer that question: a supported same-host proxy uses a loopback bind
// for a non-loopback public origin.
func EmitHSTS(externalOrigin string) bool {
	origin, err := url.Parse(externalOrigin)
	return err == nil && origin.Scheme == "https" && origin.Host != "" && !isLoopbackHost(origin.Hostname())
}

// IsLoopbackListen reports whether a configured TCP listen address is local-only.
func IsLoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	return isLoopbackHost(host)
}

func isLoopbackHost(host string) bool {
	host = strings.TrimRight(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip != nil {
		return ip.IsLoopback()
	}
	ipv4, ok := browserIPv4(host)
	return ok && byte(ipv4>>24) == 127
}

// browserIPv4 parses the legacy one-to-four-part IPv4 spellings accepted by
// the URL Standard. Browsers canonicalize values such as 127.1, 2130706433,
// and 0x7f000001 to 127.0.0.1 before applying HSTS; net.ParseIP deliberately
// accepts only canonical literals, so relying on it alone would pin loopback.
func browserIPv4(host string) (uint32, bool) {
	parts := strings.Split(host, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return 0, false
	}

	numbers := make([]uint64, len(parts))
	for i, part := range parts {
		base := 10
		digits := part
		switch {
		case strings.HasPrefix(part, "0x"):
			base, digits = 16, part[2:]
		case len(part) > 1 && part[0] == '0':
			base, digits = 8, part[1:]
		}
		if digits == "" {
			return 0, false
		}
		n, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return 0, false
		}
		numbers[i] = n
	}

	for _, n := range numbers[:len(numbers)-1] {
		if n > 255 {
			return 0, false
		}
	}
	lastLimit := uint64(1) << (8 * (5 - len(numbers)))
	if numbers[len(numbers)-1] >= lastLimit {
		return 0, false
	}

	value := numbers[len(numbers)-1]
	for i, n := range numbers[:len(numbers)-1] {
		value += n << (8 * (3 - i))
	}
	return uint32(value), true
}

func parseDatastore(raw string) (Datastore, error) {
	switch {
	case strings.HasPrefix(raw, "sqlite:"):
		path := strings.TrimPrefix(raw, "sqlite:")
		if path == "" {
			return Datastore{}, fmt.Errorf("HIKYO_DB sqlite: requires a file path")
		}
		return Datastore{Engine: EngineSQLite, Path: path}, nil
	case strings.HasPrefix(raw, "postgres://"), strings.HasPrefix(raw, "postgresql://"):
		if err := validatePostgresTLS(raw); err != nil {
			return Datastore{}, err
		}
		return Datastore{Engine: EnginePostgres, DSN: raw}, nil
	default:
		// Never echo the raw value: an unrecognized DSN can still carry
		// credentials, and these errors reach stderr and logs.
		scheme, _, hasScheme := strings.Cut(raw, ":")
		if !hasScheme {
			scheme = "<none>"
		}
		return Datastore{}, fmt.Errorf("HIKYO_DB: unsupported datastore scheme %q (want sqlite:PATH or postgres://...)", scheme)
	}
}

// ValidatePostgresDSN applies the exact syntax, explicit-host, and TLS policy
// used by startup. Rollout source proofs call this before attempting a
// connection so a descriptor cannot be approved if the replacement process
// would refuse it as HIKYO_DB.
func ValidatePostgresDSN(raw string) error {
	ds, err := parseDatastore(raw)
	if err != nil {
		return err
	}
	if ds.Engine != EnginePostgres {
		return fmt.Errorf("HIKYO_DB: rollout source must be a PostgreSQL URL")
	}
	return nil
}

// validatePostgresTLS enforces the threat-model boundary restated in the
// system-architecture ADR: remote postgres requires TLS with certificate
// verification or a same-host socket; no plaintext to a non-loopback host.
// The effective host may arrive as the URL authority or as a libpq-style
// ?host= parameter; both are validated, and a DSN naming no host at all is
// refused rather than left to driver/environment defaults (fail-fast, no
// silent resolution through PGHOST).
func validatePostgresTLS(dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil {
		// url.Error embeds the raw URL (credentials included) — report only
		// the underlying cause.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			return fmt.Errorf("HIKYO_DB: invalid postgres DSN: %w", uerr.Err)
		}
		return fmt.Errorf("HIKYO_DB: invalid postgres DSN")
	}
	host := u.Hostname()
	if hostParam := u.Query().Get("host"); hostParam != "" {
		if host != "" && host != hostParam {
			return fmt.Errorf("HIKYO_DB: conflicting hosts %q and ?host=%q", host, hostParam)
		}
		host = hostParam
	}
	if host == "" {
		return fmt.Errorf("HIKYO_DB: postgres DSN must name its host explicitly (no implicit PGHOST/default resolution)")
	}
	if strings.Contains(host, ",") {
		return fmt.Errorf("HIKYO_DB: multi-host DSNs are not supported")
	}
	if strings.HasPrefix(host, "/") {
		return nil // same-host unix socket
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	switch u.Query().Get("sslmode") {
	case "verify-full":
		return nil
	}
	return fmt.Errorf("HIKYO_DB: remote postgres host %q requires sslmode=verify-full (certificate and hostname verification)", host)
}

// Audit retention is host configuration; no tenant can shorten its evidence window.
func loadAuditRetention(cfg *Config, getenv func(string) string) error {
	access, err := uintEnv(getenv, "HIKYO_AUDIT_ACCESS_RETAIN_DAYS", 90)
	if err != nil {
		return err
	}
	security, err := uintEnv(getenv, "HIKYO_AUDIT_SECURITY_RETAIN_DAYS", 365)
	if err != nil {
		return err
	}
	if access < 1 || access > 3650 {
		return fmt.Errorf("HIKYO_AUDIT_ACCESS_RETAIN_DAYS: must be within 1..3650")
	}
	if security < access || security > 3650 {
		return fmt.Errorf("HIKYO_AUDIT_SECURITY_RETAIN_DAYS: must be within access retention..3650")
	}
	cfg.AuditAccessRetainDays, cfg.AuditSecurityRetainDays = int(access), int(security)
	return nil
}

var errStrictWithoutCertificate = errors.New("HIKYO_TLS_PROFILE=strict requires a TLS certificate pair; this listener would serve plaintext")

// requireStrictTLS fails closed: a strict profile on a listener that serves
// plaintext (trusted-proxy mode or loopback development) would claim a
// protection no connection has. Compat is never refused.
func requireStrictTLS(profile string, hasCertificate bool) error {
	if profile == TLSProfileStrict && !hasCertificate {
		return errStrictWithoutCertificate
	}
	return nil
}

// HostAuditRetention is the retention this host's own environment sets, before a
// managed configuration stored in the database replaces it.
func (c *Config) HostAuditRetention() (access, security int, err error) {
	if c.ManagedInputs == nil {
		return c.AuditAccessRetainDays, c.AuditSecurityRetainDays, nil
	}
	host := &Config{}
	if err := loadAuditRetention(host, func(key string) string { return c.ManagedInputs[key] }); err != nil {
		return 0, 0, err
	}
	return host.AuditAccessRetainDays, host.AuditSecurityRetainDays, nil
}
