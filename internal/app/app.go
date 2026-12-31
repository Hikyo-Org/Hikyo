// Package app wires config, store, migrations, service, and the HTTP layer
// into the runnable subcommands.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/remotefetch"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/updater"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// Version is the build's version string, set from main's linker-stamped
// value. It is what /api/v1/meta advertises, so a client that refuses an
// operation above the server's API revision can name the version it refused.
var Version = "dev"

// Logger builds the process logger: text in dev, JSON in production.
func Logger(dev bool) *slog.Logger {
	if dev {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, nil))
}

func storeConfig(cfg *config.Config) store.Config {
	return store.Config{
		Engine:          store.Engine(cfg.Store.Engine),
		Path:            cfg.Store.Path,
		DSN:             cfg.Store.DSN,
		PostgresPoolMax: cfg.Store.PostgresPoolMax,
	}
}

// RunMigrate is `hikyo migrate`: explicit migration application. Loads no
// keyring (DDL only). Signed public evidence authorizes schema application;
// maintenance remains until the exact candidate boot proves hierarchy health.
func RunMigrate(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	diagnostics.Printf(ctx, 1, "Preparing explicit schema migration")
	defer diagnostics.Time(ctx, "explicit schema migration")()
	result, err := databaseGate(ctx, cfg, nil, upgradegate.Migrate)
	if err != nil {
		return err
	}
	if err := grantRuntimeRole(ctx, cfg); err != nil {
		return err
	}
	diagnostics.Printf(ctx, 1, "Schema migration finished")
	diagnostics.Printf(ctx, 2, "Migration result: maintenance=%t schema_only=%t", result.State.Maintenance, result.SchemaOnly)
	log.Info("verified schema application complete", "phase", result.State.Pending.Phase, "maintenance", result.State.Maintenance)
	return nil
}

// grantRuntimeRole prepares the restricted role in HIKYO_DB_RUNTIME, if set. The
// minimum audit ages come from the host environment: SQL cannot change them.
func grantRuntimeRole(ctx context.Context, cfg *config.Config) error {
	if cfg.Store.RuntimeDSN == "" {
		return nil
	}
	diagnostics.Printf(ctx, 1, "Granting rights to the server's database role")
	access, security, err := cfg.HostAuditRetention()
	if err != nil {
		return err
	}
	types, err := store.AuditAccessTypes()
	if err != nil {
		return err
	}
	return upgrade.GrantRuntimeRole(ctx, upgrade.Config{Engine: releaseidentity.Engine(cfg.Store.Engine), DSN: cfg.Store.DSN},
		upgrade.RuntimeRole{DSN: cfg.Store.RuntimeDSN, AccessDays: access, SecurityDays: security, AccessTypes: string(types)})
}

// Server is a booted, listening server that has not started serving yet.
type Server struct {
	Maintenance        bool
	Addr               string
	OperationalAddr    string
	CLISocket          string
	db                 *store.DB
	keyring            *crypto.Keyring // held for the process lifetime
	publicLn           net.Listener
	operationalLn      net.Listener
	cliLn              net.Listener
	publicHandler      http.Handler
	operationalHandler http.Handler
	log                *slog.Logger
	selfConfig         *service.SelfConfig
	owner              *ownerRuntime
}

// devRootKeyName sits beside the dev sqlite database (cwd when no sqlite
// path exists). Dev bootstrap only; a production start never generates a
// root key.
const devRootKeyName = "hikyo-dev.rootkey"

func devRootKeyPath(cfg *config.Config) string {
	if cfg.Store.Engine == config.EngineSQLite && cfg.Store.Path != "" {
		return filepath.Join(filepath.Dir(cfg.Store.Path), devRootKeyName)
	}
	if cfg.Store.Engine == config.EnginePostgres && cfg.Upgrade.StateDirectory != "" {
		return filepath.Join(cfg.Upgrade.StateDirectory, devRootKeyName)
	}
	return devRootKeyName
}

// resolveRootKey reads the operator root key, or — in --dev with no source
// configured — generates and persists a development root key beside the dev
// database.
//
// The dev generation is a recorded deviation from the encryption-model ADR's
// refusal 1 ("the server never auto-generates a root key on first run"),
// forced by the system-architecture ADR's zero-config `--dev` evaluation mode: an
// ephemeral key would brick hikyo-dev.db on every restart, and refusing would
// make --dev not zero-config. The rationale behind refusal 1 (a silent key
// nobody backed up, discovered at restore) does not bite an evaluation
// database sitting next to its own key file, and the generation is loud.
func resolveRootKey(cfg *config.Config, log *slog.Logger) ([]byte, error) {
	file := cfg.RootKeyFile
	if file == "" && !cfg.RootKeyFromEnv && cfg.Dev {
		if cfg.Store.Engine == config.EnginePostgres && cfg.Upgrade.StateDirectory == "" {
			return nil, errors.New("development PostgreSQL requires HIKYO_UPGRADE_STATE_DIR before root-key creation")
		}
		devPath := devRootKeyPath(cfg)
		created, err := ensureDevRootKey(devPath)
		if err != nil {
			return nil, err
		}
		if created {
			log.Warn("generated development root key; evaluation only, back it up with the dev database", "path", devPath)
		} else {
			log.Warn("using development root key", "path", devPath)
		}
		file = devPath
	}
	var envValue string
	if cfg.RootKeyFromEnv {
		envValue = os.Getenv("HIKYO_ROOT_KEY")
		log.Warn("root key delivered via HIKYO_ROOT_KEY: the value stays readable in the process environment for the whole lifetime; prefer --root-key-file or a systemd credential")
	}
	return crypto.ReadRootKey(file, envValue)
}

// rootKeySource re-reads the operator root key for the rotation operations that
// need it — master rotation seals the new master under the current root, root
// rotation reads the primary source at verify. It reuses resolveRootKey, so it
// honours the same file/env/systemd sources boot used; on a live instance the
// source already exists, so no dev generation fires on a re-read.
type rootKeySource struct {
	cfg *config.Config
	log *slog.Logger
}

func (s rootKeySource) Current(context.Context) ([]byte, error) {
	return resolveRootKey(s.cfg, s.log)
}

func (s rootKeySource) Next(context.Context) ([]byte, error) {
	if s.cfg.NewRootKeyFile == "" {
		return nil, service.ErrNoNewRootSource
	}
	// Same file-source validation as the primary root — 64 hex chars, and the
	// file must not be group/world readable.
	return crypto.ReadRootKey(s.cfg.NewRootKeyFile, "")
}

// bootGuard tracks the resources Boot acquires so that any error after
// acquisition releases exactly what was acquired, in reverse order. It is
// armed by default — Boot defers cleanup so it runs on every return — and
// disarmed once ownership transfers to the Server, which then becomes the sole
// steady-state owner. Arming by default is the point: a future post-listen
// constructor that forgets its cleanup on an error return is still released by
// the deferred cleanup, so no error path can bypass it.
type bootGuard struct {
	closers []func() error
	log     *slog.Logger
}

// bootResources is the narrow seam for boot dependencies and resources whose
// acquisition can leave boot or a local-admin command with something to
// release. Service construction and wiring stay local to their caller; tests
// replace only these functions to pin ordering, inject failures at ownership
// boundaries, and count releases.
type bootResources struct {
	openDatabase        func(context.Context, store.Config, upgrade.Admission) (*store.DB, error)
	databaseGate        func(context.Context, *config.Config, []byte, upgradegate.Mode) (upgradegate.Result, error)
	closeDatabase       func(*store.DB) error
	warmOpenAPI         func() error
	listen              func(string, string) (net.Listener, error)
	now                 func() time.Time // boot-deadline clock
	closeListener       func(net.Listener) error
	newDirectoryClient  func(remotefetch.Config) (*remotefetch.Client, error)
	configureDeployment func(context.Context, *config.Config, *store.DB, *crypto.Keyring) (service.BootstrapDeployment, error)
}

func defaultBootResources() bootResources {
	return bootResources{
		openDatabase: func(ctx context.Context, cfg store.Config, admission upgrade.Admission) (*store.DB, error) {
			return store.Open(ctx, cfg, admission)
		},
		databaseGate: databaseGate,
		closeDatabase: func(db *store.DB) error {
			return db.Close()
		},
		warmOpenAPI: api.Warm,
		listen:      net.Listen,
		now:         time.Now,
		closeListener: func(ln net.Listener) error {
			return ln.Close()
		},
		newDirectoryClient:  remotefetch.New,
		configureDeployment: configureBootstrapDeployment,
	}
}

// add registers a resource's release in acquisition order. cleanup runs these
// in reverse, so registering the database before the listener yields the
// listener-before-database shutdown order Server.Close also uses.
func (g *bootGuard) add(closer func() error) {
	g.closers = append(g.closers, closer)
}

// cleanup releases every still-registered resource in reverse acquisition
// order. It is idempotent (clears the list) and never returns an error: a
// cleanup failure is logged, never allowed to mask the primary boot error that
// triggered it.
func (g *bootGuard) cleanup() {
	for i := len(g.closers) - 1; i >= 0; i-- {
		if err := g.closers[i](); err != nil {
			g.log.Warn("boot cleanup: releasing an acquired resource failed", "err", err)
		}
	}
	g.closers = nil
}

// disarm transfers ownership to the Server: the deferred cleanup becomes a
// no-op. Called once, immediately before Boot's success return, with nothing
// between it and the return that can fail.
func (g *bootGuard) disarm() {
	g.closers = nil
}

// openKeyed owns the startup prefix shared by server and local-admin commands:
// harden before key material exists, migrate with the pre-migration safety
// record, verify the exact schema, resolve the root, open the datastore, load
// the keyring, and warn about unfinished root rotation. Callers supply the
// resource guard so every error after datastore acquisition closes it exactly
// once.
func openKeyed(ctx context.Context, cfg *config.Config, log *slog.Logger, sc store.Config, resources bootResources, guard *bootGuard) (*store.DB, *crypto.Keyring, error) {
	diagnostics.Printf(ctx, 2, "Hardening process before key access")
	if err := crypto.HardenProcess(); err != nil {
		return nil, nil, err
	}

	diagnostics.Printf(ctx, 1, "Loading root key from configured custody")
	root, err := resolveRootKey(cfg, log)
	if err != nil {
		return nil, nil, err
	}
	admitted, err := resources.databaseGate(ctx, cfg, root, upgradegate.Boot)
	if err != nil {
		crypto.Zero(root)
		return nil, nil, err
	}
	if err := grantRuntimeRole(ctx, cfg); err != nil {
		crypto.Zero(root)
		return nil, nil, err
	}
	if cfg.Store.RuntimeDSN != "" {
		sc.DSN = cfg.Store.RuntimeDSN
	}
	diagnostics.Printf(ctx, 1, "Opening admitted datastore")
	opened := diagnostics.Time(ctx, "open admitted datastore")
	db, err := resources.openDatabase(ctx, sc, admitted.Admission)
	opened()
	if err != nil {
		crypto.Zero(root)
		return nil, nil, err
	}
	guard.add(func() error { return resources.closeDatabase(db) })
	logDatastorePoolSizes(log, db)
	limits := db.ConnectionPoolLimits()
	diagnostics.Printf(ctx, 2, "Datastore pools: primary=%d read_only=%d", limits.Primary, limits.ReadOnly)

	// LoadKeyring consumes root: it is zeroed before this returns.
	diagnostics.Printf(ctx, 1, "Loading encryption keyring")
	keyed := diagnostics.Time(ctx, "load encryption keyring")
	kr, err := crypto.LoadKeyring(ctx, &keyring.Store{DB: db}, root)
	keyed()
	if err != nil {
		return nil, nil, err
	}
	if kr.RootRotationPending() {
		// A root rotation is half-done — the master is dual-wrapped under two
		// roots. Bootable under either, but warned on every server or admin start
		// until `rotate-root-key --finalize` completes it.
		log.Warn("root key rotation is UNFINISHED: the master is dual-wrapped under the old and new roots; run `hikyo rotate-root-key --verify` then `--finalize` to complete it")
	}
	if err := applyTLSInstallDefault(ctx, cfg, db); err != nil {
		return nil, nil, err
	}
	return db, kr, nil
}

// applyTLSInstallDefault gives an unset HIKYO_TLS_PROFILE the choice persisted
// at initialization. A listener without a certificate serves plaintext and has
// no profile to raise; an explicit value always wins here, and an adopted
// managed value outranks both later.
func applyTLSInstallDefault(ctx context.Context, cfg *config.Config, db *store.DB) error {
	installDefault, err := db.Coordination().TLSInstallDefault(ctx)
	if err != nil {
		return fmt.Errorf("boot: TLS install default: %w", err)
	}
	cfg.TLSInstallDefault = installDefault
	// The server's bootstrap load defers node settings, certificate file included.
	hasCertificate := cfg.TLSCertFile != "" || cfg.TLSCertPEM != "" || cfg.ManagedNodeInputs["HIKYO_TLS_CERT_FILE"] != ""
	if installDefault == config.TLSProfileStrict && hasCertificate && schema.Normalize(cfg.ManagedInputs[config.TLSProfileKey]) == "" {
		cfg.TLSProfile = config.TLSProfileStrict
	}
	return nil
}

// auditEnvironmentTLSDowngrade records an unadopted install whose environment
// selects compat over a strict install default, on a listener that serves TLS.
func auditEnvironmentTLSDowngrade(ctx context.Context, cfg *config.Config, db *store.DB) error {
	if cfg.TLSInstallDefault != config.TLSProfileStrict || cfg.TLSProfile != config.TLSProfileCompat || cfg.TLSCertPEM == "" {
		return nil
	}
	generation, err := db.Coordination().CurrentSelfConfigGeneration(ctx)
	if err != nil || generation.Managed {
		return err
	}
	return service.RecordTLSDowngradeAtBoot(ctx, db)
}

func logDatastorePoolSizes(log *slog.Logger, db *store.DB) {
	limits := db.ConnectionPoolLimits()
	switch db.Engine() {
	case store.EngineSQLite:
		log.Info("datastore connection pools configured",
			"engine", db.Engine(),
			"write_max_connections", limits.Primary,
			"read_max_connections", limits.ReadOnly)
	case store.EnginePostgres:
		log.Info("datastore connection pool configured",
			"engine", db.Engine(),
			"max_connections", limits.Primary)
	}
}

// Boot runs the fail-closed startup sequence: process hardening before any
// key material exists, migrations (auto-apply by default; with auto-apply
// disabled a pending migration state refuses to serve), datastore open with
// the boot-enforced pragma policy, keyring load (root key read, master key
// unwrapped or minted, root key zeroed), then the listener. Any error means the
// process must exit without serving.
func Boot(ctx context.Context, cfg *config.Config, log *slog.Logger) (*Server, error) {
	return boot(ctx, cfg, log, defaultBootResources())
}

func boot(ctx context.Context, cfg *config.Config, log *slog.Logger, resources bootResources) (*Server, error) {
	diagnostics.Printf(ctx, 1, "Resolving server upgrade selection")
	defer diagnostics.Time(ctx, "server boot")()
	var selectionErr error
	cfg, selectionErr = resolveSelectedUpgrade(ctx, cfg, deploymentSelectionDirectory)
	if selectionErr != nil {
		return nil, fmt.Errorf("boot: upgrade selection: %w", selectionErr)
	}
	if cfg.UpdaterSocket != "" {
		return nil, fmt.Errorf("boot: HIKYO_UPDATER_SOCKET: %w", updater.ErrRemoteApplyDisabled)
	}
	sc := storeConfig(cfg)

	// Every resource acquired below has one temporary owner — this guard —
	// until the Server takes over. Armed by default; disarmed only at the
	// ownership transfer immediately before the success return.
	guard := &bootGuard{log: log}
	defer guard.cleanup()

	// Bind and serve the operational listener before migrations so /healthz is
	// live and /readyz says "migrating" instead of refusing connections. The
	// public listener stays unbound until the application graph is prepared.
	// The bootstrap address has no authority until the managed node
	// configuration is adopted, so an unusable one only skips the early
	// listener; the effective address is bound (or refused) in prepareEndpoints.
	srv := &Server{log: log}
	bootstrap := cfg
	now := resources.now
	if now == nil {
		now = time.Now
	}
	owner := &ownerRuntime{server: srv, base: bootstrap, resources: resources,
		endpointErrors: make(chan endpointError, 4), now: now, bootStarted: now(), bootDeadline: cfg.BootDeadline}
	owner.startEarlyOperational(cfg, log)
	guard.add(func() error {
		var err error
		if e := owner.operationalEndpoint; e != nil && !e.retired.Load() {
			err = owner.retireEndpoint(e)
		}
		owner.endpointWG.Wait()
		return err
	})

	db, kr, err := openKeyed(ctx, cfg, log, sc, resources, guard)
	if err != nil {
		if errors.Is(err, upgradegate.ErrRestoreRequired) || errors.Is(err, upgradegate.ErrNextBinary) {
			log.Warn("upgrade refused; serving maintenance only", "err", err)
			diagnostics.Printf(ctx, 1, "Preparing maintenance-only server for upgrade recovery")
			// Maintenance binds its own operational address, which may be this one.
			guard.cleanup()
			return bootMaintenance(cfg, log, resources)
		}
		return nil, fmt.Errorf("boot: refusing to serve: %w", err)
	}

	// The coordinator survives graph replacement. Its Auth owns only the
	// datastore-backed exact reauthentication operations and logging; each
	// serving graph gets its own immutable configuration-dependent Auth.
	bootstrapAuth := &service.Auth{DB: db, Keyring: kr, Log: log}
	selfConfig := newSelfConfig(cfg, db, kr, bootstrapAuth)
	configureDeployment := resources.configureDeployment
	if configureDeployment == nil {
		configureDeployment = configureBootstrapDeployment
	}
	diagnostics.Printf(ctx, 1, "Resolving managed deployment configuration")
	configured := diagnostics.Time(ctx, "resolve deployment configuration")
	selfConfig.Deployment, err = configureDeployment(ctx, cfg, db, kr)
	configured()
	if err != nil {
		return nil, fmt.Errorf("boot: deployment enrollment unavailable")
	}
	bootstrapAuth.SelfConfig = selfConfig
	if err := reportCompatRolloutAuthority(ctx, log, db, selfConfig.Deployment); err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: audit compatibility rollout authority: %w", err)
	}
	bundle, err := selfConfig.ResolveRuntimeBundle(ctx)
	if err != nil {
		return nil, fmt.Errorf("boot: self-configuration: %w", err)
	}
	sourcesPending := bundle.BootstrapSources() != (config.ManagedBootstrapSources{}) &&
		(selfConfig.Deployment == nil || selfConfig.Deployment.VerifyInstalled(ctx, bundle) != nil)
	configurationBundle := bundle
	if sourcesPending {
		configurationBundle, err = selfConfig.ResolveRepairRuntimeBundle(ctx)
		if err != nil {
			return nil, fmt.Errorf("boot: previous configuration required for deployment repair is unavailable")
		}
	}
	effective, ownerValues, nodeValues, missingNode, err := bootNodeConfiguration(cfg, selfConfig, configurationBundle)
	if err != nil {
		return nil, fmt.Errorf("boot: managed configuration is invalid: %w", err)
	}
	cfg = effective
	// After adoption the managed value decides. A differing bootstrap value is
	// ignored, so say so without echoing it (it may be invalid).
	if env := schema.Normalize(bootstrap.ManagedInputs[config.TLSProfileKey]); env != "" && env != effective.TLSProfile {
		log.Warn("HIKYO_TLS_PROFILE in the environment is ignored; the adopted managed value decides", "adopted_profile", effective.TLSProfile)
	}
	// Before adoption the environment does decide, so there is nothing to report.
	// The report is advice: a failed read skips it and does not stop the boot.
	if generation, err := db.Coordination().CurrentSelfConfigGeneration(ctx); err != nil {
		log.Warn("could not check for superseded startup inputs", "error", err)
	} else if generation.Managed {
		warnSupersededInputs(log, bootstrap.SupersededInputs(effective, ownerValues, nodeValues, configurationBundle.DeliveryValues()))
	}
	diagnostics.Printf(ctx, 2, "Validating HTTP API contract")
	if err := resources.warmOpenAPI(); err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: OpenAPI contract: %w", err)
	}

	srv.db, srv.keyring, srv.selfConfig = db, kr, selfConfig
	owner.selfConfig, owner.budget, owner.advisory, owner.fakeProvider = selfConfig, serviceBudget(cfg), service.NewAdvisory(), newDevFakeProvider()
	owner.values, owner.nodeValues, owner.seedNodeValues = ownerValues, nodeValues, nodeValues
	certificate, err := newManagedCertificate(cfg.TLSCertPEM, cfg.TLSKeyPEM, tlspolicy.Profile(cfg.TLSProfile))
	if err != nil {
		return nil, err
	}
	if certificate, err = certificate.withPQ(cfg.TLSPQCertPEM, cfg.TLSPQKeyPEM); err != nil {
		return nil, err
	}
	if err := auditEnvironmentTLSDowngrade(ctx, cfg, db); err != nil {
		return nil, fmt.Errorf("boot: TLS downgrade audit: %w", err)
	}
	certificate.observeTo(log)
	diagnostics.Printf(ctx, 1, "Preparing public and operational listeners")
	listened := diagnostics.Time(ctx, "prepare server listeners")
	endpoints, err := owner.prepareEndpoints(cfg, certificate)
	listened()
	if err != nil {
		return nil, fmt.Errorf("boot: listeners: %w", err)
	}
	endpoints.activate(owner)
	diagnostics.Printf(ctx, 2, "Public and operational sockets are bound")
	guard.add(func() error {
		if e := owner.publicEndpoint; e != nil && !e.retired.Load() {
			return owner.retireEndpoint(e)
		}
		return nil
	})
	if cfg.CLISocket != "" {
		srv.cliLn, err = localsocket.Listen(cfg.CLISocket)
		if err != nil {
			return nil, fmt.Errorf("boot: local CLI socket: %w", err)
		}
		srv.CLISocket = cfg.CLISocket
		owner.cliServer = newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			owner.handler(false).ServeHTTP(w, r.WithContext(localsocket.Mark(r.Context())))
		}))
		guard.add(func() error { return resources.closeListener(srv.cliLn) })
	}
	if cfg.Store.PostgresPoolMax != bootstrap.Store.PostgresPoolMax {
		pool, err := db.PreparePostgresPool(ctx, cfg.Store.PostgresPoolMax)
		if err != nil {
			return nil, err
		}
		err = pool.Activate(ctx)
		closeErr := pool.Close()
		if err != nil || closeErr != nil {
			return nil, errors.Join(err, closeErr)
		}
	}
	selfConfig.Budget = owner.budget
	if cfg.HA {
		diagnostics.Printf(ctx, 1, "Configuring high-availability coordination")
		installedStamp := ""
		if selfConfig.Deployment != nil {
			installedStamp = selfConfig.Deployment.Identity().TemplateStamp
		}
		owner.haCoord, owner.haTick, owner.haStatus, err = configureHA(ctx, cfg, log, db, sc, kr, installedStamp)
		if err != nil {
			return nil, err
		}
		kr.SetHAFreshness(true)
	}
	diagnostics.Printf(ctx, 1, "Preparing runtime services and providers")
	provided := diagnostics.Time(ctx, "prepare runtime services and providers")
	graph, err := owner.prepareGeneration(ctx, cfg)
	provided()
	if err != nil {
		return nil, err
	}
	owner.mu.Lock() // the early operational listener reads current concurrently
	owner.current = newRunningGeneration(graph)
	owner.mu.Unlock()
	graph.certificate.logConfigured(log)
	guard.add(func() error {
		owner.stop()
		return selfConfig.CloseRuntime()
	})
	srv.owner = owner
	srv.publicHandler = owner.handler(false)
	srv.operationalHandler = owner.handler(true)
	selfConfig.Installer = owner
	if missingNode || sourcesPending {
		if err := selfConfig.RecordRepairOrigin(ctx, cfg.ExternalOrigin); err != nil {
			return nil, err
		}
	}
	diagnostics.Printf(ctx, 1, "Activating managed runtime configuration")
	if err := selfConfig.LoadRuntime(ctx); err != nil && !(missingNode && errors.Is(err, runtimeconfig.ErrNodeNotConfigured)) {
		if !sourcesPending {
			return nil, fmt.Errorf("boot: self-configuration: %w", err)
		}
		// The committed rollout worker must survive a pending source or mailbox
		// outage. Capture remains fenced; only the validated repair graph runs.
		log.Warn("deployment sources pending; administrative recovery remains available")
	}
	publicAddress, operationalAddress := endpoints.public.listener.Addr().String(), endpoints.operational.listener.Addr().String()
	log.Info("boot complete", "version", Version, "engine", sc.Engine, "external_origin", cfg.ExternalOrigin,
		"addr", publicAddress, "operational_addr", operationalAddress, "cli_socket", cfg.CLISocket, "dev", cfg.Dev,
		"argon2_memory_kib", cfg.Argon2MemoryKiB, "mcp_enabled", cfg.MCPEnabled, "mcp_write_enabled", cfg.MCPWriteEnabled)

	// Ownership transfers only after the Server is complete. Nothing remains
	// between disarm and return, so Server.Close is now the sole owner.
	guard.disarm()
	diagnostics.Printf(ctx, 1, "Server boot finished; listeners prepared")
	return srv, nil
}

func warnSupersededInputs(log *slog.Logger, inputs []config.SupersededInput) {
	for _, input := range inputs {
		if input.Unreadable {
			log.Warn("this startup file cannot be read and is ignored; managed configuration decides this setting", "input", input.Name)
			continue
		}
		log.Warn("this startup input differs from the managed configuration and is ignored; change the setting in Hikyo configuration and apply it", "input", input.Name)
	}
}

// serviceBudget keeps production policy fail-closed even when a caller builds
// Config directly instead of going through config.Load. The development-only
// off switch exists for the browser flow harness; budget behavior itself is
// covered by service-level conformance and unit tests.
func serviceBudget(cfg *config.Config) *service.Budget {
	budget := service.NewBudget()
	budget.SetDevelopmentDisabled(cfg.Dev && cfg.DevServiceBudgetsDisabled)
	return budget
}

// AuthComponents resolves the two authentication settings and, in doing so,
// runs two boot invariants that must fail fast rather than surface at the
// first login:
//
//   - the Argon2id parameters are checked against the floor the human-auth
//     ADR fixes, and the server refuses to start below it;
//   - the admission budget must hold at least one verification plus the
//     global headroom, so a configuration where one login cannot fit is a
//     config error caught here, never a runtime surprise.
//
// It deliberately does not build the service: the service holds the keyring,
// and the redaction analyzer bans key-bearing types from reaching a log call
// — so the caller assembles it and logs from these values instead.
func AuthComponents(cfg *config.Config) (crypto.PasswordParams, *admission.Limiter, error) {
	kdf := crypto.PasswordParams{
		MemoryKiB:   cfg.Argon2MemoryKiB,
		Time:        cfg.Argon2Time,
		Parallelism: cfg.Argon2Parallelism,
	}
	if err := kdf.CheckFloor(); err != nil {
		return crypto.PasswordParams{}, nil, err
	}
	budget, err := admissionBudget(cfg)
	if err != nil {
		return crypto.PasswordParams{}, nil, err
	}
	limiter, err := admission.New(admission.Config{
		BudgetMiB:      budget,
		ArgonMemoryKiB: kdf.MemoryKiB,
		PerIPPerMinute: cfg.DevAdmissionPerIPPerMinute,
	})
	if err != nil {
		return crypto.PasswordParams{}, nil, err
	}
	return kdf, limiter, nil
}

func parseCIDRs(raw []string) ([]*net.IPNet, error) {
	out := make([]*net.IPNet, 0, len(raw))
	for _, s := range raw {
		_, network, err := net.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy CIDR %q: %w", s, err)
		}
		out = append(out, network)
	}
	return out, nil
}

// newHTTPServer applies the locked slow-client limits. SSE replaces the
// ordinary response deadline with a fresh deadline for each frame.
type managedHTTPServer struct {
	*http.Server
	cancelActive context.CancelFunc
	requests     *requestTracker
}

type requestTracker struct {
	handler http.Handler
	mu      sync.Mutex
	active  sync.WaitGroup
	stopped bool
}

func (t *requestTracker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	t.active.Add(1)
	t.mu.Unlock()
	defer t.active.Done()
	t.handler.ServeHTTP(w, r)
}

func (t *requestTracker) stop() {
	t.mu.Lock()
	t.stopped = true
	t.mu.Unlock()
}

func newHTTPServer(h http.Handler) *managedHTTPServer {
	activeContext, cancelActive := context.WithCancel(context.Background())
	requests := &requestTracker{handler: h}
	return &managedHTTPServer{Server: &http.Server{
		Handler:           requests,
		BaseContext:       func(net.Listener) context.Context { return activeContext },
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      server.ResponseWriteTimeout,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}, cancelActive: cancelActive, requests: requests}
}

// shutdownHTTPServers gives every active request the same drain window. If the
// window expires, Close tears down the connections so request contexts are
// cancelled instead of leaving handlers running after Serve returns.
func shutdownHTTPServers(grace time.Duration, servers ...*managedHTTPServer) error {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	for _, httpServer := range servers {
		httpServer.requests.stop()
	}

	errs := make(chan error, len(servers))
	var shutdownWG sync.WaitGroup
	for _, httpServer := range servers {
		shutdownWG.Add(1)
		go func() {
			defer shutdownWG.Done()
			errs <- httpServer.Shutdown(ctx)
		}()
	}
	shutdownWG.Wait()
	close(errs)
	var joined error
	for err := range errs {
		joined = errors.Join(joined, err)
	}
	if ctx.Err() != nil {
		for _, httpServer := range servers {
			httpServer.cancelActive()
			joined = errors.Join(joined, httpServer.Close())
		}
	} else {
		for _, httpServer := range servers {
			httpServer.cancelActive()
		}
	}
	// Shutdown waits for graceful completions. After forced cancellation,
	// Close only tears down connections, so explicitly wait for deferred
	// request cleanup before the caller releases shared stores and services.
	for _, httpServer := range servers {
		httpServer.requests.active.Wait()
	}
	return joined
}

// Serve blocks until ctx is cancelled, then shuts down gracefully.
// ServeWithReady runs both HTTP serving goroutines and calls ready (when
// non-nil) after they have started. The command uses the ready hook to present
// an accurate startup summary without teaching the application package about
// terminal output; tests pass nil.
func (s *Server) ServeWithReady(ctx context.Context, ready func()) error {
	return s.serve(ctx, ready)
}

func (s *Server) serve(ctx context.Context, ready func()) error {
	if s.Maintenance {
		return s.serveMaintenance(ctx, ready)
	}
	return s.owner.serve(ctx, ready)
}

// ReloadTLS preserves the applied managed certificate when SIGHUP is received.
func (s *Server) ReloadTLS() error {
	// Managed TLS is immutable configuration. A signal must never reread an
	// old bootstrap mount and override the administrator's applied revision.
	return errors.New("TLS certificates are managed by instance configuration; publish and Apply the node certificate from Hikyo")
}

// Close releases resources for a booted server that never served.
func (s *Server) Close() error {
	if s.Maintenance {
		return s.operationalLn.Close()
	}
	if s.owner != nil {
		s.owner.stop()
	}
	var runtimeErr error
	if s.selfConfig != nil {
		runtimeErr = s.selfConfig.CloseRuntime()
	}
	var cliErr error
	if s.cliLn != nil {
		cliErr = s.cliLn.Close()
	}
	// An endpoint may already be serving (the early probe socket, possibly now in
	// the public role): retire every one before joining its goroutine.
	endpointErr := s.owner.retireAll()
	return errors.Join(runtimeErr, cliErr, endpointErr, s.db.Close())
}

// accessMetricsSource adapts the temporary-access service to the metrics
// collector's AccessSnapshot contract (#152), exactly like the approval source.
type accessMetricsSource struct {
	svc *service.Access
	log *slog.Logger
}

// AccessSnapshot reads installation-wide open-request and active-grant counts
// with a five-second timeout, returning service errors to the metrics collector.
func (s accessMetricsSource) AccessSnapshot() (int64, int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	open, active, err := s.svc.OperationalCounts(ctx)
	if err != nil {
		s.log.Warn("temporary-access gauge scrape failed", "err", err)
	}
	return open, active, err
}

// approvalMetricsSource adapts the change-approval service to the metrics
// collector's synchronous ApprovalSnapshot contract (#151): a bounded read
// whose failure is logged and returned, so the collector marks the gauges
// unknown for that scrape rather than rendering zeros.
type approvalMetricsSource struct {
	svc *service.Approvals
	log *slog.Logger
}

func (s approvalMetricsSource) ApprovalSnapshot() (server.ApprovalStats, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	active, expired, err := s.svc.OperationalCounts(ctx)
	if err != nil {
		s.log.Warn("change-approval gauge scrape failed", "err", err)
		return server.ApprovalStats{}, err
	}
	return server.ApprovalStats{Open: float64(active), Expired: float64(expired)}, nil
}
