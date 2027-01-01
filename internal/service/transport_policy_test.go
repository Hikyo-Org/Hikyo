package service

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

func TestDiagnosticsReportListenerTLSProfile(t *testing.T) {
	fixture, _ := selfConfigFixtureConfig(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "tls-diagnostics.db")}, nil)
	before, after := domain.PQCompatDegradedFrom.Add(-time.Second), domain.PQCompatDegradedFrom
	for name, tc := range map[string]struct {
		profile tlspolicy.Profile
		now     time.Time
		want    string
	}{
		"plaintext":             {"", after, ""},
		"strict":                {tlspolicy.ProfileStrict, after, "ok"},
		"compat before cut-off": {tlspolicy.ProfileCompat, before, "ok"},
		"compat from cut-off":   {tlspolicy.ProfileCompat, after, "warn"},
	} {
		s := &Retention{DB: fixture.DB, Now: func() time.Time { return tc.now }, Diagnostics: &Diagnostics{ListenerTLS: tc.profile}}
		got := ""
		for _, finding := range s.diagnosticHealth(store.OpsMetadata{}, time.Time{}, authz.InstanceStepUp{}, "", "").Findings {
			if finding.Code == "listener-tls-profile" {
				got = finding.Severity
			}
		}
		if got != tc.want {
			t.Errorf("%s: severity %q, want %q", name, got, tc.want)
		}
	}
}

// applySelfConfigValue publishes one owner value ("" unsets it) and applies the
// new revision through the ordinary reauthenticated path.
func applySelfConfigValue(t *testing.T, s *SelfConfig, local Actor, key, value string) {
	t.Helper()
	actor, sessionID := selfConfigSession(t, s, local)
	status, err := s.Status(t.Context(), actor)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
	values := &Values{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	var draft StagedChange
	if value == "" {
		draft, err = values.Unset(t.Context(), actor, scope, key)
	} else {
		draft, err = values.Set(t.Context(), actor, scope, key, value, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&Revisions{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}).PublishPlanned(t.Context(), actor, scope, PublishRequest{VersionIDs: []string{draft.VersionID}}); err != nil {
		t.Fatal(err)
	}
	status, err = s.Status(t.Context(), actor)
	if err != nil {
		t.Fatal(err)
	}
	req := installerRequest(status, "tls-"+draft.VersionID)
	selfConfigReauthenticate(t, s, sessionID, SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: status.OwnerInstanceID, Revision: req.Revision, ExpectedGeneration: req.ExpectedGeneration, SchemaVersion: runtimeconfig.SchemaVersion})
	done := beginInstallerApply(t, s, actor, req)
	if err := s.ReconcileRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	if result := awaitInstallerApply(t, done); result.err != nil {
		t.Fatal(result.err)
	}
	// The next worker pass acknowledges the target, so a later apply may start.
	if err := s.ReconcileRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func selfConfigEvents(t *testing.T, s *SelfConfig, local Actor, typ audit.EventType) []store.AuditEvent {
	t.Helper()
	status, err := s.Status(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&Grants{DB: s.DB}).Create(t.Context(), local, GrantSpec{Target: local.principal, Capability: domain.CapAuditRead}); err != nil {
		t.Fatal(err)
	}
	page, err := (&Audits{DB: s.DB}).Query(t.Context(), local.principal, domain.Scope{Org: domain.OrgID(status.Binding.OrgID)}, store.AuditFilter{Type: string(typ), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	return page.Events
}

// A managed apply that weakens the effective profile is audited once. An absent
// key means the install default, so dropping it is a downgrade only where that
// default is compat.
func TestSelfConfigApplyAuditsTLSDowngrade(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		seeded, installDefault, key, value string
		serving                            string // what this node still serves when it is behind
		want                               int
	}{
		"strict to compat":                  {"strict", "compat", "HIKYO_TLS_PROFILE", "compat", "", 1},
		"compat stays":                      {"compat", "compat", "HIKYO_ARGON2_TIME", "4", "", 0},
		"strict to unset, existing install": {"strict", "compat", "HIKYO_TLS_PROFILE", "", "", 1},
		"strict to unset, new install":      {"strict", "strict", "HIKYO_TLS_PROFILE", "", "", 0},
		"unset to compat, new install":      {"", "strict", "HIKYO_TLS_PROFILE", "compat", "", 1},
		// Other nodes can serve the committed policy already.
		"strict to compat, node behind": {"strict", "compat", "HIKYO_TLS_PROFILE", "compat", "compat", 1},
		"compat stays, node behind":     {"compat", "compat", "HIKYO_ARGON2_TIME", "4", "strict", 0},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "tls-downgrade.db")}
			seed := map[string]string{"HIKYO_UPDATE_CHANNEL": "off", "HIKYO_ARGON2_TIME": "3"}
			if tc.seeded != "" {
				seed["HIKYO_TLS_PROFILE"] = tc.seeded
			}
			s, local := selfConfigFixtureConfig(t, cfg, seed)
			if _, err := s.DB.SQLiteWrite().ExecContext(t.Context(), "UPDATE instance_identity SET tls_default_profile = ?", tc.installDefault); err != nil {
				t.Fatal(err)
			}
			s.Installer = &installerProbe{activateFailures: make(map[string]int)}
			t.Cleanup(func() {
				if err := s.CloseRuntime(); err != nil {
					t.Error(err)
				}
			})
			if err := s.LoadRuntime(t.Context()); err != nil {
				t.Fatal(err)
			}
			if tc.serving != "" {
				old, err := runtimeconfig.Prepare(map[string]string{"HIKYO_TLS_PROFILE": tc.serving})
				if err != nil {
					t.Fatal(err)
				}
				active := s.installed.Load()
				s.installed.Store(&selfConfigActive{owner: active.owner, incarnation: active.incarnation, generation: active.generation - 1, snapshotID: "behind", bundle: old})
			}
			applySelfConfigValue(t, s, local, tc.key, tc.value)
			events := selfConfigEvents(t, s, local, audit.EventTransportTLSDowngraded)
			if len(events) != tc.want {
				t.Fatalf("downgrade events = %d, want %d: %v", len(events), tc.want, events)
			}
			for _, event := range events {
				if !strings.Contains(event.RawPayload, `"cause":"profile_selected"`) {
					t.Fatalf("downgrade payload = %s", event.RawPayload)
				}
			}
		})
	}
}

// Host recovery to a weaker revision is the same downgrade without a deciding
// principal. It is audited in the recovery's own transaction, and only when the
// effective profile drops.
func TestSelfConfigHostRecoveryAuditsTLSDowngrade(t *testing.T) {
	t.Parallel()
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			cfg := store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "tls-recovery.db")}
			if engine == "postgres" {
				cfg = selfConfigPostgres(t)
			}
			s, local := selfConfigFixtureConfig(t, cfg, map[string]string{"HIKYO_UPDATE_CHANNEL": "off", "HIKYO_ARGON2_TIME": "3"})
			s.Installer = &installerProbe{activateFailures: make(map[string]int)}
			t.Cleanup(func() {
				if err := s.CloseRuntime(); err != nil {
					t.Error(err)
				}
			})
			exec := func(sqlite, postgres string) {
				t.Helper()
				execService(t, s.DB, sqlite, postgres)
			}
			installDefault := func(profile string) {
				t.Helper()
				statement := "UPDATE instance_identity SET tls_default_profile = '" + profile + "'"
				exec(statement, statement)
			}
			installDefault("compat")
			if err := s.LoadRuntime(t.Context()); err != nil {
				t.Fatal(err)
			}
			const unset, compat, strict = 1, 2, 3
			applySelfConfigValue(t, s, local, "HIKYO_TLS_PROFILE", "compat")
			applySelfConfigValue(t, s, local, "HIKYO_TLS_PROFILE", "strict")
			// Recovery needs every replica stopped, so no acknowledgement may be recent.
			const stopped = "DELETE FROM self_config_nodes"
			exec(stopped, stopped)

			before, err := s.Status(t.Context(), local)
			if err != nil {
				t.Fatal(err)
			}
			owner := before.OwnerInstanceID
			recoveries, downgrades := 0, 0
			var recovered []string // the payload each recovery must have recorded, in order
			// Two applies on top of the seed, then one generation per recovery.
			hostStatus := func(revision int64) SelfConfigRecoveryStatus {
				return SelfConfigRecoveryStatus{OwnerInstanceID: owner, Managed: true, Generation: int64(3 + recoveries), DesiredRevision: revision}
			}
			check := func(name string, revision int64) {
				t.Helper()
				status, err := s.Status(t.Context(), local)
				if err != nil {
					t.Fatal(err)
				}
				host, err := s.LocalStatus(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if want := hostStatus(revision); host != want {
					t.Fatalf("%s: host status = %+v, want %+v", name, host, want)
				}
				object := audit.Object{Type: "environment", ID: status.Binding.EnvironmentID}
				for typ, want := range map[audit.EventType]int{audit.EventSelfConfigRecovered: recoveries, audit.EventTransportTLSDowngraded: downgrades} {
					events := selfConfigEvents(t, s, local, typ)
					if len(events) != want {
						t.Fatalf("%s: %s events = %d, want %d: %v", name, typ, len(events), want, events)
					}
					for i, event := range events {
						if event.Actor != (audit.Actor{Class: audit.ActorBreakGlass}) || event.Origin != audit.OriginCLI || event.Object != object || event.Outcome != audit.OutcomeSuccess {
							t.Fatalf("%s: %s names actor %+v, origin %s, object %+v and outcome %s", name, typ, event.Actor, event.Origin, event.Object, event.Outcome)
						}
						if typ == audit.EventSelfConfigRecovered && event.RawPayload != recovered[i] {
							t.Fatalf("%s: payload %d = %s, want %s", name, i, event.RawPayload, recovered[i])
						}
						if payload := `{"cause":"profile_selected","owner_instance_id":"` + owner + `","source":"host_recovery"}`; typ == audit.EventTransportTLSDowngraded && event.RawPayload != payload {
							t.Fatalf("%s: payload = %s, want %s", name, event.RawPayload, payload)
						}
					}
				}
			}
			step := func(name string, revision int64, downgraded int) {
				t.Helper()
				got, err := s.Recover(t.Context(), revision)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				recoveries++
				if want := hostStatus(revision); got != want {
					t.Fatalf("%s: recovery status = %+v, want %+v", name, got, want)
				}
				recovered = append(recovered, fmt.Sprintf(`{"generation":%d,"owner_instance_id":"%s","revision":%d}`, 3+recoveries, owner, revision))
				downgrades += downgraded
				check(name, revision)
			}
			step("strict to compat", compat, 1)
			step("compat stays", compat, 0)
			step("compat to strict", strict, 0)

			exec(`CREATE TRIGGER refuse_downgrade_event BEFORE INSERT ON audit_tenant_events WHEN NEW.type='transport.tls_profile_downgraded' BEGIN SELECT RAISE(ABORT, 'refused'); END`,
				`CREATE FUNCTION refuse_downgrade_event() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN IF NEW.type='transport.tls_profile_downgraded' THEN RAISE EXCEPTION 'refused'; END IF; RETURN NEW; END; $$; CREATE TRIGGER refuse_downgrade_event BEFORE INSERT ON audit_tenant_events FOR EACH ROW EXECUTE FUNCTION refuse_downgrade_event()`)
			if _, err := s.Recover(t.Context(), compat); err == nil {
				t.Fatal("a downgrade that cannot be audited was recovered")
			}
			check("unaudited downgrade refused", strict)
			exec(`DROP TRIGGER refuse_downgrade_event`, `DROP TRIGGER refuse_downgrade_event ON audit_tenant_events`)

			if engine == "postgres" {
				// The first attempt fails to serialize after it moved the target.
				exec("", `CREATE SEQUENCE downgrade_attempts;
					CREATE OR REPLACE FUNCTION refuse_downgrade_event() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN IF nextval('downgrade_attempts')=1 THEN RAISE EXCEPTION 'retry' USING ERRCODE='40001'; END IF; RETURN NEW; END; $$;
					CREATE TRIGGER refuse_downgrade_event BEFORE INSERT ON audit_tenant_events FOR EACH ROW WHEN (NEW.type='transport.tls_profile_downgraded') EXECUTE FUNCTION refuse_downgrade_event()`)
			}
			step("strict to unset, existing install", unset, 1)
			if engine == "postgres" {
				var attempts int64
				if err := s.DB.PG().QueryRow(t.Context(), `SELECT last_value FROM downgrade_attempts`).Scan(&attempts); err != nil {
					t.Fatal(err)
				}
				if attempts != 2 {
					t.Fatalf("downgrade event attempts = %d, want the failed one and its retry", attempts)
				}
			}
			step("unset to strict", strict, 0)
			installDefault("strict")
			step("strict to unset, new install", unset, 0)
		})
	}
}

// The audit cause says what is known: a selected compat profile, a certificate
// proven removed, or one that cannot be proven kept, including when the
// previous policy cannot be read at all.
func TestTLSDowngradeCause(t *testing.T) {
	t.Parallel()
	cfg := store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "tls-cause.db")}
	s, _ := selfConfigFixtureConfig(t, cfg, map[string]string{"HIKYO_UPDATE_CHANNEL": "off"})
	if _, err := s.DB.SQLiteWrite().ExecContext(t.Context(), "UPDATE instance_identity SET tls_default_profile = 'strict'"); err != nil {
		t.Fatal(err)
	}
	cert, key, _ := tlstest.MintServerCert(t, "127.0.0.1")
	bundle := func(profile string, node map[string]string) *runtimeconfig.Bundle {
		t.Helper()
		values := map[string]string{"HIKYO_UPDATE_CHANNEL": "off"}
		if profile != "" {
			values["HIKYO_TLS_PROFILE"] = profile
		}
		if node != nil {
			raw, err := runtimeconfig.EncodeNodeOverrides(map[string]map[string]string{"local": node})
			if err != nil {
				t.Fatal(err)
			}
			values["HIKYO_NODE_OVERRIDES"] = raw
		}
		out, err := runtimeconfig.Prepare(values)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	plain := selfConfigNodeSeedValues("8080", "256")
	certified := selfConfigNodeSeedValues("8080", "256")
	certified["HIKYO_TLS_CERT_PEM"], certified["HIKYO_TLS_KEY_PEM"] = string(cert), string(key)
	for name, tc := range map[string]struct {
		previous, candidate *runtimeconfig.Bundle
		want                string
	}{
		"certificate removed":             {bundle("", certified), bundle("", plain), "certificate_removed"},
		"node document removed":           {bundle("", certified), bundle("", nil), "certificate_unproven"},
		"unreadable previous, unselected": {nil, bundle("", nil), "certificate_unproven"},
		"unreadable previous, compat":     {nil, bundle("compat", nil), "profile_selected"},
		"unreadable previous, strict":     {nil, bundle("strict", nil), ""},
	} {
		// A zero binding has no readable desired snapshot.
		got, err := s.tlsDowngrade(t.Context(), store.SelfConfigBinding{}, tc.previous, tc.candidate)
		if err != nil || got != tc.want {
			t.Errorf("%s: cause %q, %v; want %q", name, got, err, tc.want)
		}
	}
}
