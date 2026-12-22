//go:build darwin || linux

package app

import (
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// `hikyo upgrade` on a host starts the service only after the migration, where
// its refusal to serve would be recorded as restore-required.
func TestHostUpgradeRefusesASmallContainerBeforeAnyEffect(t *testing.T) {
	saved := cgroupMemoryFiles
	t.Cleanup(func() { cgroupMemoryFiles = saved })
	ceilingFile := filepath.Join(t.TempDir(), "memory.max")
	cgroupMemoryFiles = []string{ceilingFile}
	_, custody, err := backup.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		ceiling     string
		environment map[string]string
		stored      string // budget; empty is an instance with no stored configuration
		storedNode  string // empty is the node in the environment
		storedArgon string
		wantErr     string
	}{
		{name: "no limit", ceiling: "max"},
		{name: "fits", ceiling: "268435456"},
		{name: "too small", ceiling: "209715200", wantErr: "at least 250 MiB"},
		{name: "chosen in the environment", ceiling: "209715200", environment: map[string]string{"HIKYO_ADMISSION_BUDGET_MIB": "80"}},
		{name: "cost in the environment", ceiling: "268435456", environment: map[string]string{"HIKYO_ARGON2_MEMORY_KIB": "131072"}, wantErr: "at least 330 MiB"},
		{name: "unusable cost is the server's to refuse", ceiling: "268435456", stored: "272", environment: map[string]string{"HIKYO_ARGON2_MEMORY_KIB": "stale"}},
		{name: "stored default", ceiling: "209715200", stored: "272", wantErr: "at least 250 MiB"},
		{name: "stored default beats another environment", ceiling: "209715200", stored: "272", environment: map[string]string{"HIKYO_ADMISSION_BUDGET_MIB": "80"}, wantErr: "at least 250 MiB"},
		{name: "stored choice", ceiling: "209715200", stored: "80"},
		{name: "stored choice of a named node", ceiling: "209715200", stored: "80", environment: map[string]string{"HIKYO_NODE_ID": "node-a"}},
		{name: "stored default of a named node beats the environment", ceiling: "209715200", stored: "272", environment: map[string]string{"HIKYO_NODE_ID": "node-a", "HIKYO_ADMISSION_BUDGET_MIB": "80"}, wantErr: "at least 250 MiB"},
		{name: "node without a stored budget follows the environment", ceiling: "209715200", stored: "272", storedNode: "node-b", environment: map[string]string{"HIKYO_NODE_ID": "node-a", "HIKYO_ADMISSION_BUDGET_MIB": "80"}},
		{name: "node without a stored budget or a choice", ceiling: "209715200", stored: "80", storedNode: "node-b", environment: map[string]string{"HIKYO_NODE_ID": "node-a"}, wantErr: "at least 250 MiB"},
		{name: "environment insists on the stored default", ceiling: "209715200", stored: "272", environment: map[string]string{"HIKYO_ADMISSION_BUDGET_MIB": "272"}},
		{name: "overflowing cost is the server's to refuse", ceiling: "209715200", environment: map[string]string{"HIKYO_ARGON2_MEMORY_KIB": "99999999999"}},
		{name: "stored cost", ceiling: "268435456", stored: "272", storedArgon: "131072", wantErr: "at least 330 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(ceilingFile, []byte(tc.ceiling+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			environment := map[string]string{"HIKYO_DB": "sqlite:/var/lib/hikyo/hikyo.db"}
			maps.Copy(environment, tc.environment)
			cfg, err := loadAutomaticConfiguration(&nativeDriverHost{policy: environment, configuration: hostupgrade.Config{StateDirectory: t.TempDir(), InstallationDirectory: t.TempDir()}})
			if err != nil {
				t.Fatal(err)
			}
			var projection *upgrade.CandidateConfiguration
			var values map[string]string
			if tc.stored != "" {
				node, err := (&config.Config{}).SeedNodeValues()
				if err != nil {
					t.Fatal(err)
				}
				node["HIKYO_ADMISSION_BUDGET_MIB"] = tc.stored
				overrides, err := runtimeconfig.EncodeNodeOverrides(map[string]map[string]string{cmp.Or(tc.storedNode, tc.environment["HIKYO_NODE_ID"], "local"): node})
				if err != nil {
					t.Fatal(err)
				}
				projection, values = storedProjection(t), map[string]string{config.ManagedNodeOverridesKey: overrides}
				if tc.storedArgon != "" {
					values["HIKYO_ARGON2_MEMORY_KIB"] = tc.storedArgon
				}
			}
			err = automaticPolicyCheck(cfg, custody)(t.Context(), projection, values)
			if (err != nil) != (tc.wantErr != "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
