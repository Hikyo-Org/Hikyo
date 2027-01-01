package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/federationhttp"
	"github.com/Hikyo-Org/hikyo/internal/mcpserver"
	"github.com/Hikyo-Org/hikyo/internal/oidcfed"
	"github.com/Hikyo-Org/hikyo/internal/remotefetch"
	"github.com/Hikyo-Org/hikyo/internal/scanning"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/storagehealth"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/transit"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/webui"
)

// applicationGeneration owns only replaceable services. Database, keyring,
// listeners and the configuration worker belong to the containing server.
type applicationGeneration struct {
	cfg                               *config.Config
	auth                              *service.Auth
	limiter                           *admission.Limiter
	retention                         *service.Retention
	refusals                          *service.RefusalSignals
	certificate                       *managedCertificate
	closeIdleConnections              func()
	publicHandler, operationalHandler http.Handler
	scheduler                         *Scheduler
	adapterWorker                     *adapter.Worker
	dynamicWorker                     *dynamicWorker
	rotationWorker                    *rotationWorker
	sshSweeper                        *sshSweeper
	pkiWorker                         *pkiWorker
	updateReconciler                  *service.Updates
}

// prepareGeneration constructs the graph without serving, starting workers,
// binding listeners or registering HA membership. Every fallible constructor
// completes before the active generation can be retired.
func (owner *ownerRuntime) prepareGeneration(ctx context.Context, cfg *config.Config) (*applicationGeneration, error) {
	rotationSource, err := owner.rotationRootSource(ctx, cfg)
	if err != nil {
		return nil, err
	}
	certificate, err := newManagedCertificate(cfg.TLSCertPEM, cfg.TLSKeyPEM, tlspolicy.Profile(cfg.TLSProfile))
	if err != nil {
		return nil, fmt.Errorf("managed TLS certificate: %w", err)
	}
	if certificate, err = certificate.withPQ(cfg.TLSPQCertPEM, cfg.TLSPQKeyPEM); err != nil {
		return nil, fmt.Errorf("managed post-quantum TLS certificate: %w", err)
	}
	db, kr, log, resources := owner.server.db, owner.server.keyring, owner.server.log, owner.resources
	certificate.observeTo(log)
	sc := storeConfig(cfg)
	// The secret-scanning ruleset compiles once at boot; a Load error refuses to
	// serve (#74, ADR §7 fail-fast; a binary that ships a half-compiled ruleset
	// is a scanner that silently is not one).
	ruleset, err := scanning.Load()
	if err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: secret-scanning ruleset: %w", err)
	}

	kdf, limiter, err := AuthComponents(cfg)
	if err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: %w", err)
	}
	reportAdmissionBudget(cfg, log)
	// The advisory channel is in-process fan-out: one per server, wired into
	// every surface that announces a change.
	advisory := owner.advisory
	// The expensive-path budget (ops-spec § 179 / § 20 / § 151): one per server,
	// in-memory like admission, wired into every surface that owns a named
	// expensive category; export, publish, adapter sync, machine fetch, and
	// schema revision.
	budget := owner.budget
	federationPolicy := federationhttp.Policy{AllowedCIDRs: cfg.OIDCEgressPolicy, Development: cfg.Dev}
	authSvc := &service.Auth{
		DB: db, Keyring: kr, KDF: kdf, Admission: limiter, Log: log,
		ExternalOrigin: cfg.ExternalOrigin, ReauthWindow: cfg.ReauthWindow,
		FederationPolicy:     federationPolicy,
		SecondFactorRequired: cfg.SecondFactor == "required",
	}
	if err := authSvc.CheckPasswordConfiguration(ctx); err != nil {
		return nil, fmt.Errorf("boot: password configuration: %w", err)
	}
	selfConfig := owner.selfConfig
	authSvc.SelfConfig = selfConfig
	samlProviders := service.NewSAMLProviders(db, kr, cfg.ExternalOrigin)
	// RP ID + expected origins are instance config derived from the
	// configured external origin, never a request header (human-auth ADR §5). An
	// origin that cannot yield a valid relying party is a boot refusal, not a
	// first-ceremony surprise.
	if err := authSvc.ConfigureWebAuthnRP(); err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: webauthn relying party: %w", err)
	}
	if warning, err := authSvc.InstanceStepUpWarning(ctx); err != nil {
		return nil, fmt.Errorf("boot: instance-admin step-up posture: %w", err)
	} else if warning != "" {
		log.Warn(warning)
	}
	workspaceSvc := &service.Workspace{DB: db, Version: Version, Reauth: authSvc, Keyring: kr, Log: log}
	if err := workspaceSvc.PrimeOriginAllowlist(ctx); err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: workspace origin allowlist: %w", err)
	}

	proxies, err := parseCIDRs(cfg.TrustedProxyCIDRs)
	if err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: %w", err)
	}

	federationClient, err := federationhttp.NewClient(federationPolicy, federationhttp.DocumentBytes)
	if err != nil {
		return nil, fmt.Errorf("boot: machine federation transport: %w", err)
	}
	federation := &service.Federation{
		DB: db, Auth: authSvc, Admission: limiter,
		Cache: &oidcfed.Cache{Limiter: limiter, HTTP: federationClient},
	}
	scimSvc := &service.SCIM{DB: db, Auth: authSvc}
	fetchCfg := remotefetch.DefaultConfig()
	if cfg.DirectoryProxy != "" {
		// Explicit configuration is the ONLY way egress traverses a forward
		// proxy. config.Load has already refused a non-https or hostless value,
		// so a parse failure here would be an internal inconsistency rather
		// than operator input; it still fails the boot loudly rather than
		// silently reverting to direct egress, because "the proxy I configured
		// is being bypassed" is exactly the surprise this control exists to
		// prevent.
		proxy, err := url.Parse(cfg.DirectoryProxy)
		if err != nil {
			return nil, fmt.Errorf("boot: directory proxy: %w", err)
		}
		fetchCfg.Proxy = proxy
	}
	fetcher, err := resources.newDirectoryClient(fetchCfg)
	if err != nil {
		return nil, fmt.Errorf("boot: outbound directory client: %w", err)
	}
	pairingConfigurationError, pairingSPKIPin := newPairingIdentity(cfg, certificate, fetcher)
	diagnostics := &service.Diagnostics{Passwords: &kdf, CompatRolloutAuthority: compatRolloutAuthority(selfConfig.Deployment), RefusePublicAdmin: cfg.RefusePublicAdmin, LoopbackIsHost: cfg.LoopbackIsHost}
	if certificate != nil {
		diagnostics.ListenerTLS = certificate.profile
	}
	var postgresStorage *storagehealth.Kubernetes
	if cfg.Store.Engine == config.EngineSQLite {
		diagnostics.Volume = func() (storagehealth.Capacity, error) { return storagehealth.Read(filepath.Dir(cfg.Store.Path)) }
	} else if cfg.Store.PostgresStorage.KubeletURL != "" {
		storage := cfg.Store.PostgresStorage
		postgresStorage, err = storagehealth.NewKubernetes(storagehealth.KubernetesOptions{KubeletURL: storage.KubeletURL, Namespace: storage.Namespace, PVC: storage.PVC, Node: storage.Node})
		if err != nil {
			return nil, fmt.Errorf("boot: PostgreSQL volume measurement: %w", err)
		}
		diagnostics.Volume = postgresStorage.Read
	}
	pkiRuntime := store.NewPKIRuntime(db)
	rotationRuntime := store.NewRotationRuntime(db)
	var pruneFloor store.AuditRetentionPolicy
	if cfg.Store.RuntimeDSN != "" {
		access, security, err := owner.base.HostAuditRetention()
		if err != nil {
			return nil, err
		}
		pruneFloor = store.AuditRetentionPolicy{AccessDays: access, SecurityDays: security}
		if cfg.AuditAccessRetainDays != access || cfg.AuditSecurityRetainDays != security {
			log.Warn("managed audit retention differs from the host environment, which sets the minimum that SQL cannot change", "host_access_days", access, "host_security_days", security, "managed_access_days", cfg.AuditAccessRetainDays, "managed_security_days", cfg.AuditSecurityRetainDays)
		}
	}
	retentionSvc := &service.Retention{DB: db, PKI: pkiRuntime, Rotation: rotationRuntime, AuditPolicy: store.AuditRetentionPolicy{AccessDays: cfg.AuditAccessRetainDays, SecurityDays: cfg.AuditSecurityRetainDays}, PruneFloor: pruneFloor, Backup: backupPolicy(cfg), Diagnostics: diagnostics}
	backupSvc := &service.Backup{DB: db, Options: backup.Options{Recipients: cfg.BackupRecipients}, Log: log}
	approvalsSvc := &service.Approvals{DB: db, Auth: authSvc, Keyring: kr}
	accessSvc := &service.Access{DB: db, Auth: authSvc}
	updateHTTP, err := updatecheck.NewHTTPClient(3 * time.Second)
	if err != nil {
		return nil, fmt.Errorf("boot: update release client: %w", err)
	}
	updateSource, err := updatecheck.NewCachedSource(updatecheck.NewGitHubSource(updateHTTP), 6*time.Hour, nil)
	if err != nil {
		return nil, fmt.Errorf("boot: update release cache: %w", err)
	}
	reencryptSvc := &service.Reencrypt{DB: db, Keyring: kr, Budget: budget}
	adapterRuntime := store.NewAdapterRuntime(db, func(ctx context.Context, job adapter.Job, _ adapter.Effect) error {
		return tx.Read(ctx, db, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
			_, err := az.Authorize(ctx, authz.Identity{Principal: domain.PrincipalID(job.AuthorityPrincipal), Class: domain.ClassHuman}, authz.OpAdapterPush, domain.Scope{
				Org: domain.OrgID(job.OrgID), Project: domain.ProjectID(job.ProjectID), Env: domain.EnvID(job.EnvironmentID),
			})
			return err
		})
	})
	sealedEndpoints, err := activateEncryptedWebhookEndpoints(cfg.EncryptedWebhook)
	if err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: %w", err)
	}
	webhookFloors, err := adapterRuntime.WebhookProtocolFloors(ctx)
	if err != nil {
		return nil, fmt.Errorf("boot: read encrypted webhook protocol floors: %w", err)
	}
	if err := checkWebhookProtocolFloors(sealedEndpoints, webhookFloors); err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: %w", err)
	}
	if diagnostics.Protocol1Webhooks, err = checkProtocol1Webhooks(ctx, cfg.EncryptedWebhook, db.InstallProfile, log); err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: %w", err)
	}
	var moduleFactory adapter.ModuleFactory = newAdapterModuleFactory(cfg.AdapterEgressPolicy, sealedEndpoints, adapterProviderPolicy{awsWorkloadIdentity: cfg.AdapterAWSWorkloadIdentity}).Build
	if cfg.Dev && cfg.DevAdapterFakeProvider {
		// The browser flow suite's stand-in provider (#157): config.Load has
		// already refused this switch on anything but a --dev server.
		moduleFactory = owner.fakeProvider.factory
		log.Warn("deployment adapters use the in-process development fake provider; no provider is contacted")
	}
	adapterWorker := &adapter.Worker{
		Store: &configurationAdapterStore{AdapterRuntime: adapterRuntime, selfConfig: selfConfig}, Loader: &adapterLoader{runtime: adapterRuntime, keyring: kr, moduleFactory: moduleFactory},
		ID: "adapter-worker-" + uuid.Must(uuid.NewV7()).String(), Poll: time.Second, Log: log,
	}
	adapterService := &service.Adapters{DB: db, Auth: authSvc, Keyring: kr, Budget: budget, ModuleFactory: moduleFactory}
	definitionsService := &service.Definitions{DB: db, Keyring: kr, Auth: authSvc, Advisory: advisory, Budget: budget, Scan: ruleset, MaxKeysPerProject: cfg.MaxKeysPerProject, DefaultKeysPerProject: cfg.DefaultKeysPerProject}
	dynamicRuntime := store.NewDynamicRuntime(db)
	dynamicService := &service.Dynamic{
		DB: db, Auth: authSvc, Keyring: kr, Budget: budget, Runtime: dynamicRuntime,
		ProviderFactory: newDynamicFactory(cfg.DynamicEgressPolicy), LeaseDeadline: dynamicProviderDeadline,
	}
	rotationExecutor := &service.RotationExecutor{
		DB: db, Runtime: rotationRuntime, Keyring: kr,
		ProviderFactory: newDynamicFactory(cfg.DynamicEgressPolicy), ProviderDeadline: dynamicProviderDeadline, Log: log,
	}
	sshService := &service.SSH{DB: db, Auth: authSvc, Keyring: kr, Budget: budget, Runtime: store.NewSSHRuntime(db)}

	// Transit (#156): software custody only. The external-custody seam has no
	// production provider in this release, so an external key is refused at
	// creation rather than served from anywhere else.
	transitRuntime := store.NewTransitRuntime(db)
	transitService := &service.Transit{
		DB: db, Keyring: kr, Budget: budget,
		Custody: transit.NewRegistry(&transit.Software{}),
	}
	if owner.haCoord != nil {
		// Installation-wide transit rate counters under HA (transit ADR D9).
		transitService.Shared = owner.haCoord
	}

	updatesService := &service.Updates{DB: db, Source: updateSource, Version: Version, Channel: updatecheck.Channel(cfg.UpdateChannel), Log: log, SelfConfig: selfConfig, SecurityStatusFile: cfg.SecurityMaintenanceStatusFile}
	// One RED collector shared by the API middleware (writer) and the
	// operational /metrics handler (reader) (#513). The limiter supplies its
	// admission-pressure gauges at scrape time.
	metrics := server.NewMetrics(limiter)
	if owner.refusals == nil {
		owner.refusals = service.NewRefusalSignals(db)
	}
	refusals := owner.refusals
	metrics.SetRefusalSource(refusals)
	// Secret-change approvals (#151): the two label-free approval gauges read
	// their counts at scrape time under scheduler authority (#151, mirroring the
	// storage high-water gauge's shared-door read).
	metrics.SetApprovalSource(approvalMetricsSource{svc: approvalsSvc, log: log})
	// Temporary access (#152): open requests and grants in force, same shape.
	metrics.SetAccessSource(accessMetricsSource{svc: accessSvc, log: log})
	metrics.SetDynamicSource(dynamicGaugeSource{runtime: dynamicRuntime, log: log})
	metrics.SetSSHSource(sshGaugeSource{svc: sshService, log: log})
	metrics.SetTransitSource(transitGaugeSource{runtime: transitRuntime, log: log})
	pkiService := &service.PKI{DB: db, Auth: authSvc, Keyring: kr, Budget: budget, Runtime: pkiRuntime}
	metrics.SetPKISource(pkiGaugeSource{runtime: pkiRuntime, log: log})
	metrics.SetRotationSource(rotationGaugeSource{runtime: rotationRuntime, log: log})
	// The hierarchy, value, and revision services are named here so the read-only
	// MCP tools (#629) map onto the SAME instances the REST surface uses: one
	// keyring, one budget, one authorization path.
	environmentsSvc := &service.Environments{DB: db, Keyring: kr, Auth: authSvc, Advisory: advisory, Budget: budget, Scan: ruleset}
	keysSvc := &service.Keys{DB: db, Keyring: kr, Advisory: advisory, Budget: budget, Scan: ruleset, MaxKeysPerProject: cfg.MaxKeysPerProject, DefaultKeysPerProject: cfg.DefaultKeysPerProject}
	valuesSvc := &service.Values{DB: db, Keyring: kr, Auth: authSvc, Advisory: advisory, Scan: ruleset, Budget: budget}
	// One Delivery across the fetch surface and the delivery-target reports:
	// they ride the same credential, federation cache and budget.
	deliverySvc := &service.Delivery{DB: db, Keyring: kr, Federation: federation, Budget: budget}
	revisionsSvc := &service.Revisions{DB: db, Keyring: kr, Auth: authSvc, Advisory: advisory, Budget: budget}
	rotationExecutor.Values, rotationExecutor.Revisions = valuesSvc, revisionsSvc
	// The registration policy (#606): reauth through the one Auth; the
	// `no-public-origin` and `mailer-unconfigured` preconditions read the
	// operator's explicit origin and the active runtime mail transport. A
	// missing predicate is a boot refusal, never a silent "unconfigured".
	mailConfigured, err := service.SelfConfigMailConfigured(selfConfig)
	if err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: %w", err)
	}
	registrationSvc, err := service.NewRegistration(service.RegistrationConfig{
		DB: db, Auth: authSvc, PublicOriginExplicit: cfg.ExternalOriginExplicit, MailConfigured: mailConfigured,
	})
	if err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: %w", err)
	}
	// The federated sign-up leg (#607) consults the policy from the OIDC
	// callback and charges the one `signup` budget.
	if err := authSvc.EnableSignup(registrationSvc, budget); err != nil {
		return nil, fmt.Errorf("boot: refusing to serve: %w", err)
	}
	authSvc.EnableLocalSignup(selfConfig.Capture)
	authSvc.MailFailed = metrics.RecordSignupMailFailure
	// Sends outlive the generation that started them, so the join, the
	// cancellation and the failure count are the owner's, like the refusals.
	if owner.emailSends == nil {
		owner.emailSends = service.NewMailSends()
	}
	metrics.SetEmailInvitationFailureSource(owner.emailSends.Failures)
	emailInvitationsSvc := &service.EmailInvitations{
		DB: db, ExternalOrigin: cfg.ExternalOrigin, ExternalOriginExplicit: cfg.ExternalOriginExplicit, Mail: selfConfig.Capture,
		Budget: budget, Log: log, Sends: owner.emailSends,
	}
	// The incident ledger resumes through owner functions that reuse the same
	// tenant services, so a containment cannot run on a second configuration.
	incidentsSvc := newIncidents(db, log, authSvc, adapterService, dynamicService, scimSvc, emailInvitationsSvc)
	api := &server.API{
		Mail:     &service.InstanceMail{DB: db, Auth: authSvc, Capture: selfConfig.Capture},
		Runtime:  &service.System{DB: db, Store: sc},
		Auth:     authSvc,
		SAMLAuth: authSvc,
		Orgs:     &service.Orgs{DB: db},
		Projects: &service.Projects{DB: db},
		// The keyring reaches the value surface (#50): clone-at-creation and
		// every value write re-seal under the project data key, in the
		// transaction that writes the row. The ruleset (#74) reaches every
		// surface that writes a config value or a declaration leaf.
		Environments: environmentsSvc,
		Folders:      &service.Folders{DB: db, Keyring: kr, Scan: ruleset},
		Keys:         keysSvc,
		Definitions:  definitionsService,
		// The reveal ceremony (#58): the value surface's disclosure routes
		// consume the SAME reauthentication window machinery the passkey and
		// TOTP reauth endpoints open, so both sides take the one Auth. A
		// Values without it refuses every disclosure rather than disclosing
		// without a ceremony.
		// One Advisory across the value and revision surfaces: staging and
		// publishing both announce on the same channel, and two channels would
		// mean a subscriber saw half the events.
		Values:    valuesSvc,
		Revisions: revisionsSvc,
		Rotation:  &service.Rotation{DB: db, Keyring: kr, RootKey: rotationSource, Custody: unattendedRootCustody(cfg), Budget: budget},
		Reencrypt: reencryptSvc,
		Pins:      &service.Pins{DB: db, Keyring: kr, Auth: authSvc},
		Reveal:    &service.Reveal{DB: db, Auth: authSvc},
		KeyGroups: &service.KeyGroups{DB: db, Keyring: kr, Advisory: advisory, Budget: budget, Scan: ruleset},
		// One Auth across the grant surface, the settings knob and the machine
		// identity surface: the reauthentication conjunct a machine widening
		// carries is the SAME window machinery human disclosure consumes, so
		// they cannot come from two configurations.
		Grants:               &service.Grants{DB: db, Auth: authSvc},
		EmailInvitations:     emailInvitationsSvc,
		Rules:                &service.Rules{DB: db, Auth: authSvc},
		Registration:         registrationSvc,
		Identities:           &service.Identities{DB: db, Auth: authSvc},
		DeveloperCredentials: &service.DeveloperCredentials{DB: db, Auth: authSvc},
		PersonalValues:       &service.PersonalValues{DB: db, Keyring: kr, Auth: authSvc},
		// One Federation across the issuer surface and the delivery surface, and
		// one JWKS cache inside it: the cache's staleness bound is an instance
		// property, so two caches would mean two answers to "are this issuer's
		// keys fresh". Its unknown-`kid` refresh rides the SAME admission limiter
		// every other pre-authentication path rides, which is what the ADR means
		// by putting the trigger under the instance-wide budget.
		Federation: federation,
		Delivery:   deliverySvc,
		// The settings knob calls LowerEffectiveWindow, which is the Auth
		// service's library; one Auth, so the window the knob writes and the
		// window the reveal guard reads cannot come from two configurations.
		Settings:        &service.ProjectSettings{DB: db, Auth: authSvc, MaxKeysPerProject: cfg.MaxKeysPerProject, DefaultKeysPerProject: cfg.DefaultKeysPerProject},
		Retention:       retentionSvc,
		RetentionHealth: retentionSvc,
		Updates:         updatesService,
		SelfConfig:      selfConfig,
		Providers: &service.Providers{
			DB: db, Keyring: kr, ExternalOrigin: cfg.ExternalOrigin, Log: log,
			FederationPolicy: federationPolicy,
		},
		OAuth2Providers:     &service.OAuth2Providers{DB: db, Keyring: kr, ExternalOrigin: cfg.ExternalOrigin},
		SAMLProviders:       samlProviders,
		Adapters:            adapterService,
		FileTargets:         &service.FileTargets{DB: db},
		Dynamic:             dynamicService,
		CredentialRotations: &service.CredentialRotations{DB: db, Auth: authSvc},
		SSH:                 sshService,
		Transit:             transitService,
		PKI:                 pkiService,
		Audits:              &service.Audits{DB: db, Budget: budget},
		Approvals:           approvalsSvc,
		Access:              accessSvc,
		Incidents:           incidentsSvc,
		// ONE SCIM service behind both surfaces: the administration verbs and
		// the identity provider's wire read the same bindings, the same mapping
		// table and the same bounds. Two instances would let the wire clamp a
		// page against a different number than the one the discovery document
		// advertises.
		SCIM:     scimSvc,
		SCIMWire: scimSvc,
		// Multi-instance (#71). The outbound client is built from the
		// owner-ratified bounds table (2026-08-13) and is the ONLY door to a
		// foreign directory instance. Creating a pairing invitation can also
		// explicitly probe this instance's configured public TLS identity;
		// startup, listing and local preparation never trigger that probe.
		Remotes:           &service.Remotes{DB: db, Keyring: kr, Fetch: fetcher, Log: log},
		Workspace:         workspaceSvc,
		Pairings:          &service.RemotePairings{DB: db, Keyring: kr, Remotes: &service.Remotes{DB: db, Keyring: kr, Fetch: fetcher}, Origin: cfg.ExternalOrigin, ResolveSPKIPin: pairingSPKIPin, ConfigurationError: pairingConfigurationError},
		Admission:         limiter,
		RequestBudget:     budget,
		Metrics:           metrics,
		Refusals:          refusals,
		Version:           Version,
		Log:               log,
		TrustedProxies:    proxies,
		RefusePublicAdmin: cfg.RefusePublicAdmin,
		LoopbackIsHost:    cfg.LoopbackIsHost,
	}

	var mcpHandler http.Handler
	if cfg.MCPEnabled {
		registry := mcpserver.NewRegistry()
		if err := mcpserver.RegisterProductionTools(registry, mcpserver.ProductionServices{
			Admission:     &service.MCPAdmission{DB: db},
			Definitions:   keysSvc,
			Environments:  environmentsSvc,
			Configuration: valuesSvc,
			Pending:       revisionsSvc,
			Revisions:     revisionsSvc,
		}); err != nil {
			return nil, fmt.Errorf("boot: refusing to serve: MCP tools: %w", err)
		}
		// Registration-time exclusion (mcp-write ADR § 5): with the write flag
		// off the write tools are never installed, so they appear in no
		// tools/list and cannot be called.
		if cfg.MCPWriteEnabled {
			if err := mcpserver.RegisterWriteTools(registry, mcpserver.WriteServices{
				Admission:  &service.MCPAdmission{DB: db},
				Staging:    valuesSvc,
				Validation: valuesSvc,
			}); err != nil {
				return nil, fmt.Errorf("boot: refusing to serve: MCP write tools: %w", err)
			}
		}
		cursorSealer, err := kr.MCPCursorSealer()
		if err != nil {
			return nil, fmt.Errorf("boot: refusing to serve: MCP cursor sealer: %w", err)
		}
		mcpHandler, err = mcpserver.New(mcpserver.Options{
			Registry:          registry,
			ExternalOrigin:    cfg.ExternalOrigin,
			AllowedOrigins:    cfg.MCPAllowedOrigins,
			TrustedProxies:    proxies,
			RefusePublicAdmin: cfg.RefusePublicAdmin,
			LoopbackIsHost:    cfg.LoopbackIsHost,
			Admission:         limiter,
			Refusals:          budget,
			Version:           Version,
			CursorSealer:      cursorSealer,
			RecordMachineUse: func(ctx context.Context, presented string, activity service.CallerActivity) {
				if err := authSvc.SlideIdleClock(ctx, presented, activity); err != nil {
					log.Warn("mcp credential last-use stamp failed", "err", err)
				}
			},
			OnRecordFailure: func(tool string, err error) {
				log.Warn("mcp read refused: its audit event was not written", "tool", tool, "err", err)
			},
			// The MCP package owns no telemetry sink; a failed slot release is
			// surfaced through the app's logger here.
			OnReleaseFailure: func(operation string, err error) {
				log.Warn("mcp admission release failed", "operation", operation, "err", err)
			},
		})
		if err != nil {
			return nil, fmt.Errorf("boot: refusing to serve: MCP transport: %w", err)
		}
		mcpHandler = metrics.ObserveMCP(mcpHandler, log, mcpserver.AllToolNames())
		mcpHandler = requireMCPRuntime(selfConfig, mcpHandler)
	}

	// The operational readiness check is the datastore-and-schema probe, plus
	// an optional HA lease-datastore probe attached below when HA is enabled so
	// /readyz fails closed if the lease table becomes unreachable.
	readyChk := &readyChecker{base: &service.System{DB: db, Store: sc}, selfConfig: selfConfig}
	// Construct the complete owner before disarming: future fallible work added
	// to construction stays inside the guard's protection.
	srv := &applicationGeneration{
		cfg:         cfg,
		auth:        authSvc,
		limiter:     limiter,
		retention:   retentionSvc,
		refusals:    refusals,
		certificate: certificate,
		closeIdleConnections: func() {
			updateHTTP.CloseIdleConnections()
			if postgresStorage != nil {
				postgresStorage.CloseIdleConnections()
			}
		},
		publicHandler: server.NewPublic(api, webui.Assets(), server.PublicOptions{
			HSTS:           config.EmitHSTS(cfg.ExternalOrigin),
			ExternalOrigin: cfg.ExternalOrigin,
			MCP:            mcpHandler,
		}),
		operationalHandler: server.NewOperational(readyChk, operationalHealth{retention: retentionSvc, tls: certificate}, metrics),
		scheduler: &Scheduler{Log: log, Jobs: []ScheduledJob{{
			Name: "registration_signup_expiry",
			Run:  authSvc.ReapSignups,
		}, {
			Name: "payload_gc",
			Run: func(ctx context.Context) error {
				_, err := retentionSvc.Sweep(ctx)
				return err
			},
			LastSuccess: retentionSvc.LastPruneSuccess,
		}, {
			// Secret-change approvals (#151): resolve requests past their expiry
			// across all tenants, fail closed, and emit a per-request expiry
			// event. Idempotent and cross-tenant, like payload_gc beside it.
			Name: "approval_expiry_sweep",
			Run:  approvalsSvc.ExpireDue,
		}, {
			// Temporary access (#152): release grants past their absolute expiry
			// and requests past their review window, settle holders' sessions,
			// and record per-request expiry events. The chokepoint already
			// stopped honouring expired rows; this is bookkeeping and evidence.
			Name: "access_expiry_sweep",
			Run:  accessSvc.DrainExpired,
		}, {
			// Personal-value retention (#1235, personal-values ADR): suspend
			// values whose owner lost read, reveal or qualification, restore
			// them when it returns, and delete them 14 days on with a notice.
			Name: "personal_value_retention",
			Run:  (&service.PersonalValues{DB: db, Keyring: kr, Auth: authSvc}).SweepRetention,
		}, {
			// Delivery-target condition reporting (#788, ADR D6): purge rows
			// with no accepted report for 30 days, across all tenants, each
			// with its tenant-trail purge event.
			Name: "delivery_target_purge",
			Run:  deliverySvc.PurgeExpiredTargets,
		}, {
			// Transit automatic rotation (#156, transit ADR D5): append a
			// version to every active key whose rotation period elapsed. Under
			// HA this is a singleton job; each append is a guarded compare-
			// and-swap, so even a stale leader cannot duplicate a version.
			Name: "transit_rotation",
			Run: func(ctx context.Context) error {
				_, err := transitService.RotateDue(ctx)
				return err
			},
		}, {
			// Transit deletion purge (#156, transit ADR D6): erase the material
			// of every key past its deletion delay and tombstone it.
			Name: "transit_purge",
			Run: func(ctx context.Context) error {
				_, err := transitService.PurgeDue(ctx)
				return err
			},
		}, {
			// Read-only operator nudge (#75/#187, scheduler option A): warn when a
			// scope still carries a retiring DEK version so an operator runs
			// `reencrypt`. It writes nothing and holds no write grant on any
			// ciphertext table; reencrypt itself stays an operator act.
			Name: "reencrypt_retiring_sweep",
			Run: func(ctx context.Context) error {
				scopes, err := reencryptSvc.SweepRetiring(ctx)
				if err != nil {
					return err
				}
				for _, sc := range scopes {
					log.Warn("DEK scope has a retiring version awaiting reencrypt",
						"purpose", sc.Purpose, "org", sc.OrgID, "project", sc.ProjectID,
						"openable_versions", sc.OpenableVersions)
				}
				return nil
			},
		}}},
		adapterWorker:    adapterWorker,
		dynamicWorker:    &dynamicWorker{svc: dynamicService, id: "dynamic-worker-" + uuid.Must(uuid.NewV7()).String(), log: log, selfConfig: selfConfig},
		rotationWorker:   &rotationWorker{svc: rotationExecutor, id: "rotation-worker-" + uuid.Must(uuid.NewV7()).String(), log: log, selfConfig: selfConfig},
		sshSweeper:       &sshSweeper{svc: sshService, log: log, selfConfig: selfConfig},
		pkiWorker:        &pkiWorker{svc: pkiService, log: log, selfConfig: selfConfig},
		updateReconciler: updatesService,
	}
	if cfg.BackupScheduled() {
		srv.scheduler.Jobs = append(srv.scheduler.Jobs, backupJobs(cfg, log, backupSvc)...)
	}
	for i := range srv.scheduler.Jobs {
		srv.scheduler.Jobs[i] = gateOnRuntimeConfig(srv.scheduler.Jobs[i], defaultCaptureGrace, func(ctx context.Context) error {
			_, err := selfConfig.Capture(ctx)
			return err
		})
	}
	if owner.haCoord != nil {
		srv.scheduler.Lease = owner.haCoord
		srv.scheduler.NodeID = cfg.NodeID
		srv.scheduler.OnTick = owner.haTick
		metrics.SetHASource(&generationHAStatus{status: owner.haStatus, scheduler: srv.scheduler})
		readyChk.setHAProbe(haReadinessProbe(owner.haCoord))
		limiter.UseShared(owner.haCoord, log)
	}
	return srv, nil
}

func requireMCPRuntime(selfConfig *service.SelfConfig, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := selfConfig.Capture(r.Context()); err != nil {
			w.Header().Set("Retry-After", "2")
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Existing claims may complete under their captured graph. A stale graph must
// not admit another job after the durable configuration generation changes.
type configurationAdapterStore struct {
	*store.AdapterRuntime
	selfConfig *service.SelfConfig
}

func (s *configurationAdapterStore) ClaimDue(ctx context.Context, worker string, now, deadline time.Time) (adapter.Job, bool, error) {
	if _, err := s.selfConfig.Capture(ctx); err != nil {
		return adapter.Job{}, false, err
	}
	return s.AdapterRuntime.ClaimDue(ctx, worker, now, deadline)
}

// newIncidents builds the incident ledger service with its owner map installed,
// so a production Resume finds the owner of every item it enumerates.
func newIncidents(db *store.DB, log *slog.Logger, auth *service.Auth, adapters *service.Adapters, dynamic *service.Dynamic, scim *service.SCIM, invites *service.EmailInvitations) *service.Incidents {
	svc := &service.Incidents{DB: db, Auth: auth, Adapters: adapters, Dynamic: dynamic, SCIM: scim, Identities: &service.Identities{DB: db, Auth: auth}, Keys: &service.Keys{DB: db}, Log: log}
	svc.Owners = service.NewIncidentOwners(svc, service.IncidentOwnerServices{
		Identities: &service.Identities{DB: db, Auth: auth}, Invites: invites, SCIM: scim,
		Dynamic: dynamic, Adapters: adapters,
	})
	return svc
}
