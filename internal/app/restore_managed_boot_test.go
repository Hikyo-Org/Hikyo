package app

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/pquerna/otp/totp"
)

// A restored instance must come back through the real server start, with the real
// configuration check (#1791). It serves no tenant data before the administrator
// confirms the restored configuration with an Apply.
func TestRestoredManagedInstanceServesOnlyAfterApply(t *testing.T) {
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		for _, configuration := range []string{"never changed", "changed and applied", "from an older release"} {
			t.Run(string(engine)+"/"+configuration, func(t *testing.T) {
				t.Parallel()
				testRestoredManagedInstance(t, engine, configuration)
			})
		}
	}
}

func testRestoredManagedInstance(t *testing.T, engine store.Engine, configuration string) {
	cfg := engineDevConfig(t, engine == store.EnginePostgres)
	stateDirectory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.Upgrade.StateDirectory = stateDirectory
	root, err := crypto.GenerateRootKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg.RootKeyFile = filepath.Join(stateDirectory, "root-key")
	if err := os.WriteFile(cfg.RootKeyFile, []byte(crypto.EncodeRootKey(root)), 0o600); err != nil {
		t.Fatal(err)
	}

	var admin service.BootstrapResult
	source := startRestoreServer(t, cfg, func(srv *Server) {
		if admin, err = srv.selfConfig.Auth.BootstrapAdmin(t.Context(), "operator", "Operator", "stdout"); err != nil {
			t.Fatal(err)
		}
	})
	auth := source.srv.selfConfig.Auth
	local := service.LocalPrincipal(admin.PrincipalID)
	org, err := (&service.Orgs{DB: source.srv.db}).Create(t.Context(), local, "tenant", true, jsontext.Value("{}"))
	if err != nil {
		t.Fatal(err)
	}
	project, err := (&service.Projects{DB: source.srv.db}).Create(t.Context(), local, domain.OrgID(org.ID), "shop")
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.Scope{Org: domain.OrgID(org.ID), Project: domain.ProjectID(project.ID)}
	environment, err := (&service.Environments{DB: source.srv.db, Keyring: source.srv.keyring, Auth: auth}).CreateConfirming(t.Context(), local, scope, "prod", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tenant := domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(environment.ID)}
	if _, err := (&service.Keys{DB: source.srv.db, Keyring: source.srv.keyring}).Create(t.Context(), local, scope, service.KeySpec{
		Name: "SHOP_NAME", Classification: "config", Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}, Presence: schema.DefaultPresenceRules(),
	}, nil); err != nil {
		t.Fatal(err)
	}
	const tenantValue = "set before the restore"
	stagedValue, err := (&service.Values{DB: source.srv.db, Keyring: source.srv.keyring, Auth: auth}).Set(t.Context(), local, tenant, "SHOP_NAME", tenantValue, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&service.Revisions{DB: source.srv.db, Keyring: source.srv.keyring, Auth: auth}).PublishPlanned(t.Context(), local, tenant, service.PublishRequest{VersionIDs: []string{stagedValue.VersionID}}); err != nil {
		t.Fatal(err)
	}
	tenantValues := "/orgs/" + org.ID + "/projects/" + project.ID + "/environments/" + environment.ID + "/values"
	revision, generation := int64(1), int64(1)
	switch configuration {
	case "changed and applied":
		source.signIn(admin.Authority)
		status := source.configStatus()
		managed := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
		staged, err := (&service.Values{DB: source.srv.db, Keyring: source.srv.keyring, Auth: auth}).Set(t.Context(), local, managed, "HIKYO_AUDIT_ACCESS_RETAIN_DAYS", "30", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&service.Revisions{DB: source.srv.db, Keyring: source.srv.keyring, Auth: auth}).PublishPlanned(t.Context(), local, managed, service.PublishRequest{VersionIDs: []string{staged.VersionID}}); err != nil {
			t.Fatal(err)
		}
		source.apply(2, 1, false)
		revision, generation = 2, 2
	case "from an older release":
		// 1.0.0 had no TLS profile setting. The restoring release adds it before
		// anybody can Apply, in a new revision that the fence must still hold back.
		for _, query := range []string{
			"DELETE FROM snapshot_entries WHERE key_name='HIKYO_TLS_PROFILE'",
			"DELETE FROM value_entries WHERE key_id IN (SELECT id FROM keys WHERE name='HIKYO_TLS_PROFILE')",
			"DELETE FROM keys WHERE name='HIKYO_TLS_PROFILE'",
			"UPDATE self_config_binding SET migration_version=5",
			// Deleting entries by hand leaves the stored size of their snapshot behind.
			"UPDATE snapshots SET payload_bytes=" + heldPayloadBytes,
		} {
			drillExec(t, source.srv.db, query)
		}
		revision, generation = 2, 2
	}
	source.stop()

	identity, recipient, err := backup.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	identityFile := filepath.Join(t.TempDir(), "identity")
	if err := os.WriteFile(identityFile, []byte(identity), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := runRestoreExport(t, cfg, "export", recipient)

	restored := *cfg
	if engine == store.EnginePostgres {
		restored.Store.DSN = upgradeDrillDatabase(t, engine).DSN
	} else {
		restored.Store.Path = filepath.Join(t.TempDir(), "restored.db")
	}
	if err := RunRestoreTo(t.Context(), &restored, testLogger(), []string{"run", "--from", archive, "--identity-file", identityFile}, io.Discard, io.Discard, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := RunRestoreTo(t.Context(), &restored, testLogger(), []string{"reconcile", "--principal", string(admin.PrincipalID)}, io.Discard, io.Discard, nil, nil); err != nil {
		t.Fatal(err)
	}
	if srv, err := Boot(t.Context(), &restored, testLogger()); err == nil {
		_ = srv.Close()
		t.Fatal("restored instance booted without fresh evidence")
	}
	freshRestoreEvidence(t, &restored, recipient, identity, root)

	target := startRestoreServer(t, &restored)
	if _, err := target.srv.selfConfig.Capture(t.Context()); err == nil {
		t.Fatal("restored configuration became active before Apply")
	}
	reset, err := target.srv.selfConfig.Auth.BreakGlassResetCredential(t.Context(), string(admin.PrincipalID), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	target.signIn(reset.Authority)
	status := target.configStatus()
	if status.State != "recovery_required" || status.Generation != generation || status.DesiredRevision != revision {
		t.Fatalf("restored configuration status = %+v", status)
	}
	if code := target.call(http.MethodGet, tenantValues, nil, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("tenant values before Apply = %d", code)
	}
	target.stop()

	// Later starts need no evidence. The fence outlives them until the Apply.
	ordinary := restored
	ordinary.Upgrade.EvidenceDirectory, ordinary.Upgrade.CiphertextPath = "", ""
	restarted := startRestoreServer(t, &ordinary)
	restarted.token, restarted.uri = target.token, target.uri
	if code := restarted.call(http.MethodGet, tenantValues, nil, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("tenant values before Apply, after a restart = %d", code)
	}
	restarted.apply(revision, generation, true)
	var values struct {
		Items []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"items"`
	}
	checkStoredSizes(t, restarted.srv.db)
	if code := restarted.call(http.MethodGet, tenantValues, nil, &values); code != http.StatusOK || len(values.Items) != 1 || values.Items[0].Name != "SHOP_NAME" || values.Items[0].Value != tenantValue {
		t.Fatalf("tenant values after Apply = %d %+v", code, values)
	}
}

// heldPayloadBytes is what a snapshots row really holds, for its payload_bytes.
const heldPayloadBytes = "(SELECT COALESCE(SUM(OCTET_LENGTH(e.ciphertext)),0) FROM snapshot_entries e WHERE e.snapshot_id=snapshots.id)+CASE WHEN parameter_contract='{}' THEN 0 ELSE OCTET_LENGTH(parameter_contract) END"

// checkStoredSizes compares the stored snapshot sizes and project totals with the
// payload tables, which a restore and the configuration migration both write.
func checkStoredSizes(t *testing.T, db *store.DB) {
	t.Helper()
	sized := drillCount(t, db, "SELECT COUNT(*) FROM snapshots WHERE payload_bytes>0")
	wrongSnapshots := drillCount(t, db, "SELECT COUNT(*) FROM snapshots WHERE payload_bytes<>"+heldPayloadBytes)
	wrongProjects := drillCount(t, db, `SELECT COUNT(*) FROM projects p LEFT JOIN project_storage held ON held.org_id=p.org_id AND held.project_id=p.id
		WHERE held.project_id IS NULL
		OR held.snapshot_bytes<>(SELECT COALESCE(SUM(payload_bytes),0) FROM snapshots s WHERE s.org_id=p.org_id AND s.project_id=p.id)
		OR held.value_bytes<>(SELECT COALESCE(SUM(OCTET_LENGTH(ciphertext)),0) FROM value_entries v WHERE v.org_id=p.org_id AND v.project_id=p.id)`)
	if sized == 0 || wrongSnapshots != 0 || wrongProjects != 0 {
		t.Fatalf("stored sizes: %d snapshots have one, %d snapshots and %d projects have a wrong one", sized, wrongSnapshots, wrongProjects)
	}
}

type restoreServer struct {
	t   *testing.T
	srv *Server
	// address is srv.Addr from before serving: an Apply writes that field again.
	address string
	cancel  context.CancelFunc
	done    chan error
	token   string
	uri     string
}

// startRestoreServer boots and serves cfg. beforeServing runs on the booted server.
func startRestoreServer(t *testing.T, cfg *config.Config, beforeServing ...func(*Server)) *restoreServer {
	t.Helper()
	copied := *cfg
	srv, err := Boot(t.Context(), &copied, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range beforeServing {
		run(srv)
	}
	ctx, cancel := context.WithCancel(t.Context())
	s := &restoreServer{t: t, srv: srv, address: srv.Addr, cancel: cancel, done: make(chan error, 1)}
	ready := make(chan struct{})
	go func() { s.done <- srv.ServeWithReady(ctx, func() { close(ready) }) }()
	t.Cleanup(s.stop)
	select {
	case <-ready:
	case err := <-s.done:
		s.done <- err
		t.Fatalf("serve before ready: %v", err)
	}
	return s
}

func (s *restoreServer) stop() {
	if s.cancel == nil {
		return
	}
	s.cancel()
	s.cancel = nil
	if err := <-s.done; err != nil {
		s.t.Errorf("server shutdown: %v", err)
	}
	if s.srv.Addr != s.address {
		s.t.Errorf("public address moved from %s to %s", s.address, s.srv.Addr)
	}
}

func (s *restoreServer) call(method, path string, body, out any) int {
	s.t.Helper()
	code, answer := s.send(method, path, body)
	if out != nil {
		if code/100 != 2 {
			s.t.Fatalf("%s %s = %d %s", method, path, code, answer)
		}
		if len(answer) > 0 {
			if err := json.Unmarshal(answer, out); err != nil {
				s.t.Fatal(err)
			}
		}
	}
	return code
}

func (s *restoreServer) send(method, path string, body any) (int, []byte) {
	s.t.Helper()
	raw := []byte("{}")
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			s.t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(s.t.Context(), method, "http://"+s.address+"/api/v1"+path, bytes.NewReader(raw))
	if err != nil {
		s.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if s.token != "" {
		request.Header.Set("Authorization", "Bearer "+s.token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return response.StatusCode, answer
}

type restoreSession struct {
	SessionToken string `json:"session_token"`
}

func (s *restoreServer) code(at time.Time) string {
	s.t.Helper()
	parsed, err := url.Parse(s.uri)
	if err != nil {
		s.t.Fatal(err)
	}
	code, err := totp.GenerateCode(parsed.Query().Get("secret"), at)
	if err != nil {
		s.t.Fatal(err)
	}
	return code
}

// signIn establishes the password, enrols an authenticator and steps the session
// up through the real services. A code is single-use per 30-second step, so the
// ceremony runs on a clock two minutes behind and leaves the present step to Apply.
func (s *restoreServer) signIn(authority string) {
	s.t.Helper()
	const password = "restore correct horse battery"
	clock := time.Now().Add(-2 * time.Minute)
	serving := s.srv.owner.current.graph.auth
	auth := &service.Auth{DB: serving.DB, Keyring: serving.Keyring, KDF: serving.KDF, Admission: serving.Admission, SelfConfig: serving.SelfConfig, Log: serving.Log, Now: func() time.Time { return clock }}
	if err := auth.EstablishCredential(s.t.Context(), authority, password); err != nil {
		s.t.Fatal(err)
	}
	session, err := auth.LocalLogin(s.t.Context(), "operator", password, service.ArtifactCLI)
	if err != nil {
		s.t.Fatal(err)
	}
	if s.uri, err = auth.EnrolTOTPStart(s.t.Context(), session.SessionToken, password); err != nil {
		s.t.Fatal(err)
	}
	for _, step := range []func(context.Context, string, string) (service.LoginResult, error){auth.EnrolTOTPConfirm, auth.StepUpTOTP} {
		clock = clock.Add(30 * time.Second)
		if session, err = step(s.t.Context(), session.SessionToken, s.code(clock)); err != nil {
			s.t.Fatal(err)
		}
	}
	s.token = session.SessionToken
}

type restoreConfigStatus struct {
	OwnerInstanceID string `json:"owner_instance_id"`
	State           string `json:"state"`
	Generation      int64  `json:"generation"`
	DesiredRevision int64  `json:"desired_revision"`
	Binding         struct {
		OrgID         string `json:"org_id"`
		ProjectID     string `json:"project_id"`
		EnvironmentID string `json:"environment_id"`
		SchemaVersion int    `json:"schema_version"`
	} `json:"binding"`
}

func (s *restoreServer) configStatus() restoreConfigStatus {
	s.t.Helper()
	var status restoreConfigStatus
	s.call(http.MethodGet, "/instance/config", nil, &status)
	return status
}

func (s *restoreServer) apply(revision, generation int64, restored bool) {
	s.t.Helper()
	status := s.configStatus()
	var session restoreSession
	s.call(http.MethodPost, "/auth/reauth/totp", map[string]any{"purpose": "self-config", "code": s.code(time.Now()), "self_config": map[string]any{
		"action": "apply", "owner_instance_id": status.OwnerInstanceID, "revision": revision, "schema_version": status.Binding.SchemaVersion,
		"expected_generation": generation, "preview_token": "", "to": "", "confirm_restored_credentials": restored,
	}}, &session)
	if session.SessionToken != "" {
		s.token = session.SessionToken
	}
	var answer restoreConfigStatus
	s.call(http.MethodPost, "/instance/config/apply", map[string]any{
		"revision": revision, "expected_generation": generation, "idempotency_key": fmt.Sprintf("restore-apply-%t", restored), "schema_version": status.Binding.SchemaVersion, "confirm_restored_credentials": restored,
	}, &answer)
	deadline := time.Now().Add(30 * time.Second)
	for {
		code, raw := s.send(http.MethodGet, "/instance/config", nil)
		var current struct {
			State string `json:"state"`
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		err := json.Unmarshal(raw, &current)
		// While an Apply installs, the server refuses new requests with this 503.
		installing := code == http.StatusServiceUnavailable && current.Error.Code == "service_unavailable"
		if err != nil || code != http.StatusOK && !installing {
			s.t.Fatalf("configuration status during Apply = %d %s: %v", code, raw, err)
		}
		if code == http.StatusOK && current.State == "active" {
			break
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("configuration did not become active: %d %s", code, raw)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if status := s.configStatus(); status.State != "active" {
		s.t.Fatalf("configuration status after Apply = %+v", status)
	}
}

// runRestoreExport runs an export command and returns the published archive.
func runRestoreExport(t *testing.T, cfg *config.Config, command, recipient string) string {
	t.Helper()
	out := t.TempDir()
	if err := RunBackup(t.Context(), cfg, testLogger(), []string{command, "--out", out, "--recipient", recipient}, io.Discard, nil, nil); err != nil {
		t.Fatal(err)
	}
	archives, err := filepath.Glob(filepath.Join(out, "*.age"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("published archives = %v, %v", archives, err)
	}
	return archives[0]
}

// freshRestoreEvidence runs the documented evidence steps and configures the
// result. Only the cosign call is replaced, by the fixture's operator key.
func freshRestoreEvidence(t *testing.T, cfg *config.Config, recipient, identity string, root []byte) {
	t.Helper()
	signer := trustfixture.New(t)
	restoreEvidenceSignedBy(t, cfg, recipient, backup.Unlock{Identity: identity}, root, signer.PrimaryPublic, func(raw []byte) []byte {
		return trustfixture.Sign(t, signer.PrimarySigner, raw)
	})
}

func restoreEvidenceSignedBy(t *testing.T, cfg *config.Config, recipient string, unlock backup.Unlock, root, public []byte, sign func([]byte) []byte) {
	t.Helper()
	evidence := t.TempDir()
	write := func(name string, raw []byte) string {
		path := filepath.Join(evidence, name)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cfg.Upgrade.OperatorPublicKeyFile = write("operator.pub", public)
	archive := runRestoreExport(t, cfg, "upgrade-export", recipient)
	receipt, err := os.ReadFile(archive + ".receipt.json")
	if err != nil {
		t.Fatal(err)
	}
	trust, err := configuredBackupTrust(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := upgradebundle.Load(t.Context(), trust.BundleDirectory, trust.Pinned, trust.Floor)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := backupreceipt.ParseReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	var plan upgradecompat.Plan
	for _, candidate := range bundle.Sources(releaseidentity.Engine(cfg.Store.Engine)) {
		if candidate.Identity == parsed.Snapshot.SourceIdentity {
			if plan, err = bundle.Plan(candidate, trust.Target); err != nil {
				t.Fatal(err)
			}
		}
	}
	ciphertext, err := backupreceipt.PinCiphertext(t.Context(), archive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ciphertext.Close() }()
	drill, err := DrillUpgrade(t.Context(), UpgradeDrillRequest{Scratch: upgradeDrillDatabase(t, store.Engine(cfg.Store.Engine)), Ciphertext: ciphertext, Receipt: receipt, Plan: plan, Operator: trust.OperatorPin, Unlock: unlock, RootKey: bytes.Clone(root), Now: time.Now().UTC(), Lifetime: time.Hour, AutoCredentialProof: true})
	if err != nil {
		t.Fatal(err)
	}
	write("receipt.json", receipt)
	write("attestation.json", drill.Attestation)
	write("attestation.sigstore.json", sign(drill.Attestation))
	cfg.Upgrade.EvidenceDirectory, cfg.Upgrade.CiphertextPath = evidence, archive
}
