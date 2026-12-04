package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

func TestDiagnosticsReportListenerTLSProfile(t *testing.T) {
	fixture, _ := selfConfigFixtureConfig(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "tls-diagnostics.db")}, nil)
	now := time.Now()
	for name, tc := range map[string]struct {
		policy *ListenerTLSPolicy
		want   string
	}{
		"plaintext":            {nil, ""},
		"strict":               {&ListenerTLSPolicy{Profile: tlspolicy.ProfileStrict, Since: now.Add(-2 * tlspolicy.CompatDeadline)}, "ok"},
		"compat in deadline":   {&ListenerTLSPolicy{Profile: tlspolicy.ProfileCompat, Since: now}, "ok"},
		"compat past deadline": {&ListenerTLSPolicy{Profile: tlspolicy.ProfileCompat, Since: now.Add(-tlspolicy.CompatDeadline - time.Hour)}, "warn"},
	} {
		s := &Retention{DB: fixture.DB, Diagnostics: &Diagnostics{ListenerTLS: tc.policy}}
		got := ""
		for _, finding := range s.diagnosticHealth(store.OpsMetadata{}, "", "").Findings {
			if finding.Code == "listener-tls-profile" {
				got = finding.Severity
			}
		}
		if got != tc.want {
			t.Errorf("%s: severity %q, want %q", name, got, tc.want)
		}
	}
}

// A managed apply that moves the listener from strict to compat is audited once;
// an apply that leaves compat as compat is not a downgrade.
func TestSelfConfigApplyAuditsTLSDowngrade(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from string
		want int
	}{{"strict", 1}, {"compat", 0}} {
		t.Run(tc.from, func(t *testing.T) {
			cfg := store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "tls-downgrade.db")}
			s, local := selfConfigFixtureConfig(t, cfg, map[string]string{"HIKYO_UPDATE_CHANNEL": "off", "HIKYO_TLS_PROFILE": tc.from, "HIKYO_ARGON2_TIME": "3"})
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
			key, value := "HIKYO_TLS_PROFILE", "compat"
			if tc.from == "compat" {
				key, value = "HIKYO_ARGON2_TIME", "4"
			}
			draft, err := values.Set(t.Context(), actor, scope, key, value, nil)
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
		})
	}
}
