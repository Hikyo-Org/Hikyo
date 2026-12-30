package app

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// A first installation has no backup to restore, so a refused input stops the
// start without marking it (#1908).
func TestRefusedFirstStartConfigurationBootsOnceCorrected(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"authentication", "tls", "proxy", "next-root"} {
		t.Run(failure, func(t *testing.T) {
			cfg := devConfig(t)
			if err := RunMigrate(t.Context(), cfg, testLogger()); err != nil {
				t.Fatal(err)
			}
			corrected := *cfg
			switch failure {
			case "authentication":
				cfg.Argon2MemoryKiB = 1
			case "tls":
				cfg.TLSCertFile = filepath.Join(t.TempDir(), "missing.crt")
				cfg.TLSKeyFile = filepath.Join(t.TempDir(), "missing.key")
			case "next-root":
				cfg.NewRootKeyFile = filepath.Join(t.TempDir(), "missing-next-root")
			case "proxy":
				cfg.TrustedProxyCIDRs = []string{"invalid CIDR"}
			}
			record := &bootResourceRecord{}
			if server, err := boot(t.Context(), cfg, testLogger(), recordingBootResources(record)); err == nil {
				server.Close()
				t.Fatal("invalid candidate became ready")
			}
			// Only the operational probe listener (bound before migrations) may exist.
			for _, address := range record.listenAddrs {
				if address != cfg.OperationalListen {
					t.Fatalf("invalid candidate bound %q, want only the operational listener", address)
				}
			}
			if record.database != nil {
				t.Fatal("invalid candidate acquired runtime database")
			}
			state, err := upgrade.InspectControl(t.Context(), upgrade.Config{Engine: "sqlite", Path: cfg.Store.Path})
			if err != nil {
				t.Fatal(err)
			}
			if !state.Maintenance || state.Pending.Phase != upgrade.SchemaApplied {
				t.Fatalf("refused first start: phase=%s maintenance=%v", state.Pending.Phase, state.Maintenance)
			}
			server, err := boot(t.Context(), &corrected, testLogger(), recordingBootResources(&bootResourceRecord{}))
			if err != nil {
				t.Fatalf("corrected first start: %v", err)
			}
			if server.Maintenance {
				t.Fatal("corrected first start came up maintenance-only")
			}
			if err := server.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCandidateHealthValidatesSavedNodeBeforeRetiredBootstrap(t *testing.T) {
	cfg := devConfig(t)
	values, err := cfg.ManagedSeed()
	if err != nil {
		t.Fatal(err)
	}
	nodeValues, err := cfg.SeedNodeValues()
	if err != nil {
		t.Fatal(err)
	}
	nodeID := cfg.NodeID
	if nodeID == "" {
		nodeID = "local"
	}
	values[config.ManagedNodeOverridesKey], err = runtimeconfig.EncodeNodeOverrides(map[string]map[string]string{nodeID: nodeValues})
	if err != nil {
		t.Fatal(err)
	}
	projection := &upgrade.CandidateConfiguration{SchemaVersion: runtimeconfig.SchemaVersion}
	for _, key := range runtimeconfig.Catalogue() {
		compiled, err := schema.CompileClassified(key.Classification, key.Declaration)
		if err != nil {
			t.Fatal(err)
		}
		canonical, err := compiled.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		projection.Catalogue = append(projection.Catalogue, upgrade.CandidateConfigurationKey{Name: key.Name, Classification: string(key.Classification), Declaration: string(canonical), RequiredMode: string(schema.PresenceNone), ForbiddenMode: string(schema.PresenceNone)})
	}
	// The persisted complete node projection owns these settings now.
	cfg.TLSCertFile = filepath.Join(t.TempDir(), "retired.crt")
	cfg.TLSKeyFile = filepath.Join(t.TempDir(), "retired.key")
	cfg.Argon2MemoryKiB = 1
	cfg.TrustedProxyCIDRs = []string{"retired invalid CIDR"}
	if err := checkCandidateConfiguration(t.Context(), cfg, projection, values); err != nil {
		t.Fatalf("retired bootstrap overrode saved configuration: %v", err)
	}
	var nodes struct {
		Version int                          `json:"version"`
		Nodes   map[string]map[string]string `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(values[config.ManagedNodeOverridesKey]), &nodes); err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes.Nodes {
		node["HIKYO_TLS_CERT_PEM"] = "invalid managed certificate"
		node["HIKYO_TLS_KEY_PEM"] = "invalid managed key"
	}
	raw, err := json.Marshal(nodes, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	values[config.ManagedNodeOverridesKey] = string(raw)
	if err := checkCandidateConfiguration(t.Context(), cfg, projection, values); err == nil {
		t.Fatal("invalid saved TLS marked candidate healthy")
	}
}

// An empty store refused for its TLS key mode must boot once the mode is fixed,
// not come back as the maintenance server (#2285).
func TestRefusedTLSKeyModeOnEmptyStoreBootsOnceFixed(t *testing.T) {
	t.Parallel()
	for _, postgres := range []bool{false, true} {
		t.Run(map[bool]string{false: "sqlite", true: "postgres"}[postgres], func(t *testing.T) {
			cfg := engineDevConfig(t, postgres)
			certPEM, keyPEM, _ := tlstest.MintServerCert(t, "127.0.0.1")
			cfg.TLSCertFile, cfg.TLSKeyFile = tlstest.WritePair(t, t.TempDir(), certPEM, keyPEM)
			if err := os.Chmod(cfg.TLSKeyFile, 0o644); err != nil {
				t.Fatal(err)
			}
			if server, err := boot(t.Context(), cfg, testLogger(), recordingBootResources(&bootResourceRecord{})); err == nil {
				_ = server.Close()
				t.Fatal("readable TLS key accepted")
			} else if !strings.Contains(err.Error(), "HIKYO_TLS_KEY_FILE: TLS key file requires mode 0400 or 0600") {
				t.Fatalf("refusal does not name the mode: %v", err)
			}
			if err := os.Chmod(cfg.TLSKeyFile, 0o600); err != nil {
				t.Fatal(err)
			}
			record := &bootResourceRecord{}
			server, err := boot(t.Context(), cfg, testLogger(), recordingBootResources(record))
			if err != nil {
				t.Fatalf("corrected first boot: %v", err)
			}
			if record.database == nil {
				t.Fatal("corrected first boot came up without the datastore (maintenance)")
			}
			if err := server.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
