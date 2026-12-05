package service

import (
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
	before, after := tlspolicy.CompatDegradedAfter.Add(-time.Second), tlspolicy.CompatDegradedAfter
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

// A managed apply that weakens the effective profile is audited once. An absent
// key means the install default, so dropping it is a downgrade only where that
// default is compat.
func TestSelfConfigApplyAuditsTLSDowngrade(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		seeded, installDefault, key, value string
		want                               int
	}{
		"strict to compat":                  {"strict", "compat", "HIKYO_TLS_PROFILE", "compat", 1},
		"compat stays":                      {"compat", "compat", "HIKYO_ARGON2_TIME", "4", 0},
		"strict to unset, existing install": {"strict", "compat", "HIKYO_TLS_PROFILE", "", 1},
		"strict to unset, new install":      {"strict", "strict", "HIKYO_TLS_PROFILE", "", 0},
		"unset to compat, new install":      {"", "strict", "HIKYO_TLS_PROFILE", "compat", 1},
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
			actor, sessionID := selfConfigSession(t, s, local)
			status, err := s.Status(t.Context(), actor)
			if err != nil {
				t.Fatal(err)
			}
			scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
			values := &Values{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
			var draft StagedChange
			if tc.value == "" {
				draft, err = values.Unset(t.Context(), actor, scope, tc.key)
			} else {
				draft, err = values.Set(t.Context(), actor, scope, tc.key, tc.value, nil)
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
			req := installerRequest(status, "tls-downgrade")
			selfConfigReauthenticate(t, s, sessionID, SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: status.OwnerInstanceID, Revision: req.Revision, ExpectedGeneration: req.ExpectedGeneration, SchemaVersion: runtimeconfig.SchemaVersion})
			done := beginInstallerApply(t, s, actor, req)
			if err := s.ReconcileRuntime(t.Context()); err != nil {
				t.Fatal(err)
			}
			if result := awaitInstallerApply(t, done); result.err != nil {
				t.Fatal(result.err)
			}
			if _, err := (&Grants{DB: s.DB}).Create(t.Context(), local, GrantSpec{Target: local.principal, Capability: domain.CapAuditRead}); err != nil {
				t.Fatal(err)
			}
			page, err := (&Audits{DB: s.DB}).Query(t.Context(), local.principal, domain.Scope{Org: scope.Org}, store.AuditFilter{Type: string(audit.EventTransportTLSDowngraded), Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Events) != tc.want {
				t.Fatalf("downgrade events = %d, want %d: %v", len(page.Events), tc.want, page.Events)
			}
			for _, event := range page.Events {
				if !strings.Contains(event.RawPayload, `"cause":"profile_selected"`) {
					t.Fatalf("downgrade payload = %s", event.RawPayload)
				}
			}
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
