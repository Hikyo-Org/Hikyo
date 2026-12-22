package app

import (
	"bytes"
	"cmp"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

func TestParseCgroupMemory(t *testing.T) {
	for raw, want := range map[string]int64{
		"536870912\n":           536870912,
		"max\n":                 0, // cgroup v2 unlimited
		"9223372036854771712\n": 0, // cgroup v1 unlimited sentinel
		"":                      0,
		"garbage":               0,
		"0":                     0,
	} {
		got, ok := parseCgroupMemory(raw)
		if got != want || ok != (want != 0) {
			t.Errorf("parseCgroupMemory(%q) = %d, %v; want %d", raw, got, ok, want)
		}
	}
}

func TestApplyMemoryLimit(t *testing.T) {
	previous, saved := debug.SetMemoryLimit(-1), cgroupMemoryFiles
	t.Cleanup(func() { debug.SetMemoryLimit(previous); cgroupMemoryFiles = saved })
	ceilingFile := filepath.Join(t.TempDir(), "memory.max")
	cgroupMemoryFiles = []string{filepath.Join(t.TempDir(), "absent"), ceilingFile}

	for _, tc := range []struct {
		name, gomemlimit, ceiling, budget string
		wantLimit, wantContainer          int64
		wantLog                           string
		wantWarn                          bool
	}{
		{name: "operator value wins", gomemlimit: "400MiB", ceiling: "536870912", wantLimit: math.MaxInt64, wantContainer: 512 << 20},
		{name: "unlimited", ceiling: "max", wantLimit: math.MaxInt64, wantLog: "no container memory limit detected"},
		{name: "detected", ceiling: "536870912", wantLimit: 429496730, wantContainer: 512 << 20, wantLog: "limit_bytes=429496730"},
		{name: "too small", ceiling: "209715200", wantLimit: 167772160, wantContainer: 200 << 20, wantLog: "at least 250 MiB", wantWarn: true},
		{name: "too small with a named budget", ceiling: "209715200", budget: "80", wantLimit: 167772160, wantContainer: 200 << 20, wantLog: "limit_bytes=167772160"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			debug.SetMemoryLimit(math.MaxInt64)
			t.Setenv("GOMEMLIMIT", tc.gomemlimit)
			if err := os.WriteFile(ceilingFile, []byte(tc.ceiling+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			// As main does: LoadBootstrap keeps the environment's budget apart.
			cfg, _, err := config.LoadBootstrap("server", []string{"--dev"}, func(key string) string {
				return map[string]string{"HIKYO_ADMISSION_BUDGET_MIB": tc.budget}[key]
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			ApplyMemoryLimit(cfg, slog.New(slog.NewTextHandler(&logs, nil)))
			if got := debug.SetMemoryLimit(-1); got != tc.wantLimit {
				t.Errorf("memory limit = %d, want %d", got, tc.wantLimit)
			}
			if cfg.ContainerMemoryBytes != tc.wantContainer {
				t.Errorf("container = %d, want %d", cfg.ContainerMemoryBytes, tc.wantContainer)
			}
			if (logs.Len() > 0) != (tc.wantLog != "") || !strings.Contains(logs.String(), tc.wantLog) {
				t.Errorf("logs = %q, want %q", logs.String(), tc.wantLog)
			}
			if warned := strings.Contains(logs.String(), "level=WARN"); warned != tc.wantWarn {
				t.Errorf("warned = %v, want %v: %s", warned, tc.wantWarn, logs.String())
			}
		})
	}
}

func TestAdmissionBudgetFollowsTheContainer(t *testing.T) {
	for _, tc := range []struct {
		name         string
		containerMiB int64
		budget       int
		environment  string
		argonMiB     uint32
		wantBudget   int
		wantSlots    int
		wantErr      string
		wantLog      string
	}{
		{name: "no container", budget: 272, wantBudget: 272, wantSlots: 4},
		{name: "documented size keeps the default", containerMiB: 512, budget: 272, wantBudget: 272, wantSlots: 4},
		{name: "derived", containerMiB: 384, budget: 272, wantBudget: 187, wantSlots: 2, wantLog: "level=INFO"},
		{name: "unset is the default", containerMiB: 256, wantBudget: 84, wantSlots: 1, wantLog: "admission_budget_mib=84"},
		{name: "smallest", containerMiB: 250, budget: 272, wantBudget: 80, wantSlots: 1, wantLog: "level=INFO"},
		{name: "too small", containerMiB: 249, budget: 272, wantErr: "at least 250 MiB"},
		{name: "minimum follows the cost", containerMiB: 256, budget: 272, argonMiB: 128, wantErr: "at least 330 MiB"},
		{name: "chosen value wins", containerMiB: 256, budget: 512, wantBudget: 512, wantSlots: 7, wantLog: "level=WARN"},
		{name: "chosen small value wins below the minimum", containerMiB: 200, budget: 80, wantBudget: 80, wantSlots: 1, wantLog: "level=WARN"},
		{name: "environment insists on the default", containerMiB: 256, budget: 272, environment: " 0272 ", wantBudget: 272, wantSlots: 4, wantLog: "admission_budget_mib=272"},
		{name: "ignored environment does not raise a stored default", containerMiB: 256, budget: 272, environment: "80", wantBudget: 84, wantSlots: 1, wantLog: "in the environment is ignored"},
		{name: "ignored environment does not lift the refusal", containerMiB: 200, budget: 272, environment: "80", wantErr: "at least 250 MiB; HIKYO_ADMISSION_BUDGET_MIB in the environment is ignored", wantLog: "in the environment is ignored"},
		{name: "no container cures an oversized cost", containerMiB: 4096, budget: 272, argonMiB: 300, wantErr: "raise the budget or lower the KDF memory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{AdmissionBudgetMiB: tc.budget, ContainerMemoryBytes: tc.containerMiB << 20,
				Argon2MemoryKiB: max(tc.argonMiB, 64) * 1024, Argon2Time: 3, Argon2Parallelism: 2}
			if tc.environment != "" {
				cfg.ManagedNodeInputs = map[string]string{"HIKYO_ADMISSION_BUDGET_MIB": tc.environment}
			}
			var logs bytes.Buffer
			reportAdmissionBudget(cfg, slog.New(slog.NewTextHandler(&logs, nil)))
			if (logs.Len() > 0) != (tc.wantLog != "") || !strings.Contains(logs.String(), tc.wantLog) {
				t.Errorf("logs = %q, want %q", logs.String(), tc.wantLog)
			}
			_, limiter, err := AuthComponents(cfg)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if budget, err := admissionBudget(cfg); err != nil || budget != tc.wantBudget {
				t.Errorf("budget = %d, %v; want %d", budget, err, tc.wantBudget)
			}
			if got := limiter.Concurrency(); got != tc.wantSlots {
				t.Errorf("concurrent verifications = %d, want %d", got, tc.wantSlots)
			}
		})
	}
}

// Creating the first administrator adopts managed configuration, which stores
// the default budget. That stored default must keep following the container.
func TestStoredDefaultBudgetFollowsTheContainer(t *testing.T) {
	cfg := devConfig(t)
	cfg.ContainerMemoryBytes = 256 << 20
	srv, err := Boot(t.Context(), cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	startOwnerServer(t, srv)
	seed, err := srv.selfConfig.SeedNode()
	if err != nil || seed["HIKYO_ADMISSION_BUDGET_MIB"] != "272" {
		t.Fatalf("adoption would store %q, %v; want the default, not this container's share", seed["HIKYO_ADMISSION_BUDGET_MIB"], err)
	}
	for _, step := range []struct {
		stored string
		slots  int
	}{{"272", 1}, {"208", 3}, {"272", 1}} {
		activateNode(t, srv, nodeCandidate(t, srv, func(_ map[string]string, node map[string]string) {
			node["HIKYO_ADMISSION_BUDGET_MIB"] = step.stored
			node["HIKYO_BACKUP_DIR"] = t.TempDir() // always a change to activate
		}))
		if got := srv.owner.current.graph.limiter.Concurrency(); got != step.slots {
			t.Errorf("stored %s: concurrent verifications = %d, want %d", step.stored, got, step.slots)
		}
	}
}

// The candidate check runs after a migration too, where a refusal means a
// restore. Too little memory must not cost that.
func TestSmallContainerDoesNotFailCandidateHealth(t *testing.T) {
	cfg := devConfig(t)
	cfg.ContainerMemoryBytes = 200 << 20
	effective, err := resolveCandidateConfiguration(t.Context(), cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admissionBudget(effective); err == nil {
		t.Fatal("the resolved configuration lost the container limit")
	}
	if _, err := Boot(t.Context(), cfg, testLogger()); err == nil || !strings.Contains(err.Error(), "at least 250 MiB") {
		t.Fatalf("boot = %v, want a refusal naming the minimum", err)
	}
	cfg.ContainerMemoryBytes = 256 << 20
	srv, err := Boot(t.Context(), cfg, testLogger())
	if err != nil {
		t.Fatalf("a larger limit did not cure the refusal: %v", err)
	}
	startOwnerServer(t, srv)
}

// An unattended upgrade into a container that is too small stops before its
// backup and migration, so the previous image still starts.
// The coordinator runs this check before it writes its backup.
func TestUnattendedUpgradeCheckRefusesASmallContainer(t *testing.T) {
	database := backupGateConfig(upgradeDrillDatabase(t, store.EngineSQLite))
	root := bytes.Repeat([]byte{61}, 32)
	gatefixture.PrepareWithMaterial(t, database, store.MigrationsFS, "migrations/sqlite", bytes.Clone(root))
	cfg := devConfig(t)
	cfg.ContainerMemoryBytes = 200 << 20
	if err := requireUnattendedCustodyMatchesPolicy(t.Context(), cfg, database, bytes.Clone(root), ""); err == nil || !strings.Contains(err.Error(), "at least 250 MiB") {
		t.Fatalf("err = %v, want a refusal naming the minimum", err)
	}
	cfg.ContainerMemoryBytes = 256 << 20
	if err := requireUnattendedCustodyMatchesPolicy(t.Context(), cfg, database, bytes.Clone(root), ""); err != nil {
		t.Fatal(err)
	}
}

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
				overrides, err := runtimeconfig.EncodeNodeOverrides(map[string]map[string]string{cmp.Or(tc.environment["HIKYO_NODE_ID"], "local"): node})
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
