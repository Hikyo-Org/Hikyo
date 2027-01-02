package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/pki"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A key's cost depends on its algorithm, so the default for a machine must not
// tell a missing profile from one closed to machines (docs/adr/pki.md D4).
func TestDefaultLeafAlgorithmHidesProfilesFromMachines(t *testing.T) {
	forMeteredEngines(t, func(t *testing.T, f deliveryPollFixture, _ *txMeter) {
		ctx := t.Context()
		svc := &PKI{DB: f.svc.DB, Keyring: f.svc.Keyring, Runtime: store.NewPKIRuntime(f.svc.DB), IssuingDeadline: time.Minute}
		if _, err := svc.CreateIssuer(ctx, f.admin, PKIIssuerRequest{Mode: "root", Name: "issuing", CommonName: "Root"}); err != nil {
			t.Fatal(err)
		}
		machine := Bearer(deliveryPollCases(t, f)[0].bearer)
		accounts, err := (&Identities{DB: f.svc.DB, Auth: f.values.Auth}).ListServiceAccounts(ctx, f.admin, domain.Scope{Org: f.scope.Org, Project: f.scope.Project})
		if err != nil || len(accounts) == 0 {
			t.Fatalf("service accounts: %d, %v", len(accounts), err)
		}
		for i, account := range accounts {
			grant := `INSERT INTO grants (id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES `
			execService(t, f.svc.DB, grant+`(?,?,'issue-certificate',?,?,?,'2026-08-17T00:00:00Z')`,
				grant+`($1,$2,'issue-certificate',$3,$4,$5,'2026-08-17T00:00:00Z')`,
				fmt.Sprintf("gr_leaf_default_%d", i), string(account.Principal), string(f.scope.Org), string(f.scope.Project), string(f.scope.Env))
		}
		for name, open := range map[string]bool{"open": true, "closed": false} {
			policy := pki.Policy{
				AllowedIssuers: []string{"issuing"}, DNSPatterns: []string{"a.example.com"},
				KeyAlgorithms: []pki.KeyAlgorithm{pki.ECDSAP256}, KeyUsages: []pki.KeyUsage{pki.UsageDigitalSignature},
				ExtKeyUsages: []pki.ExtKeyUsage{pki.ExtUsageServerAuth}, MaxTTL: 72 * time.Hour, DefaultTTL: 24 * time.Hour,
				RenewWindow: 8 * time.Hour, AllowGeneratedKey: true, MachineIssuance: open,
			}
			if _, err := svc.CreateProfile(ctx, f.admin, name, policy); err != nil {
				t.Fatalf("create %s: %v", name, err)
			}
			if _, err := svc.BindProfile(ctx, f.admin, name, string(f.scope.Org), string(f.scope.Project), ""); err != nil {
				t.Fatalf("bind %s: %v", name, err)
			}
		}
		for name, want := range map[string]pki.KeyAlgorithm{"open": pki.ECDSAP256, "closed": pki.ECDSAP384, "missing": pki.ECDSAP384} {
			if got, err := svc.defaultLeafAlgorithm(ctx, machine, f.scope, name); err != nil || got != want {
				t.Errorf("default through a profile that is %s = %s, %v; want %s", name, got, err, want)
			}
		}
	})
}
