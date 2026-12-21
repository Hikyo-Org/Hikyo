package app

import (
	"bytes"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/config"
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

// container points the module at a fake cgroup ceiling and restores the Go
// memory limit the test changes.
func container(t *testing.T, ceiling string) {
	t.Helper()
	previous, saved := debug.SetMemoryLimit(math.MaxInt64), cgroupMemoryFiles
	t.Cleanup(func() { debug.SetMemoryLimit(previous); cgroupMemoryFiles = saved })
	file := filepath.Join(t.TempDir(), "memory.max")
	if err := os.WriteFile(file, []byte(ceiling+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cgroupMemoryFiles = []string{filepath.Join(t.TempDir(), "absent"), file}
}

func bootstrap(t *testing.T, environment map[string]string) *config.Config {
	t.Helper()
	cfg, _, err := config.LoadBootstrap("server", []string{"--dev"}, func(key string) string { return environment[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestApplyMemoryLimit(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		name, gomemlimit, ceiling, budget string
		wantLimit                         int64
		wantBudget                        string
		wantSlots                         int
		wantErr                           string
	}{
		{name: "unlimited", ceiling: "max", wantLimit: math.MaxInt64, wantBudget: "272", wantSlots: 4},
		{name: "roomy", ceiling: strconv.Itoa(1024 * mib), wantLimit: 858993460, wantBudget: "272", wantSlots: 4},
		{name: "documented size keeps the default", ceiling: strconv.Itoa(512 * mib), wantLimit: 429496730, wantBudget: "272", wantSlots: 4},
		{name: "derived", ceiling: strconv.Itoa(384 * mib), wantLimit: 322122548, wantBudget: "187", wantSlots: 2},
		{name: "one slot", ceiling: strconv.Itoa(256 * mib), wantLimit: 214748365, wantBudget: "84", wantSlots: 1},
		{name: "smallest", ceiling: strconv.Itoa(250 * mib), wantLimit: 209715200, wantBudget: "80", wantSlots: 1},
		{name: "too small", ceiling: strconv.Itoa(249 * mib), wantErr: "at least 250 MiB"},
		{name: "explicit budget wins", ceiling: strconv.Itoa(256 * mib), budget: "272", wantLimit: 214748365, wantBudget: "272", wantSlots: 4},
		{name: "explicit budget overrides the refusal", ceiling: strconv.Itoa(200 * mib), budget: "80", wantLimit: 167772160, wantBudget: "80", wantSlots: 1},
		{name: "GOMEMLIMIT wins but the budget still fits", gomemlimit: "150MiB", ceiling: strconv.Itoa(256 * mib), wantLimit: math.MaxInt64, wantBudget: "84", wantSlots: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			container(t, tc.ceiling)
			t.Setenv("GOMEMLIMIT", tc.gomemlimit)
			cfg := bootstrap(t, map[string]string{"HIKYO_ADMISSION_BUDGET_MIB": tc.budget})
			err := ApplyMemoryLimit(cfg, slog.New(slog.DiscardHandler))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := debug.SetMemoryLimit(-1); got != tc.wantLimit {
				t.Errorf("memory limit = %d, want %d", got, tc.wantLimit)
			}
			// The seed is what the running generation is built from.
			seed, err := cfg.SeedNodeValues()
			if err != nil {
				t.Fatal(err)
			}
			if got := seed["HIKYO_ADMISSION_BUDGET_MIB"]; got != tc.wantBudget {
				t.Errorf("effective budget = %s, want %s", got, tc.wantBudget)
			}
			budget, err := strconv.Atoi(seed["HIKYO_ADMISSION_BUDGET_MIB"])
			if err != nil {
				t.Fatal(err)
			}
			limiter, err := admission.New(admission.Config{BudgetMiB: budget, ArgonMemoryKiB: cfg.Argon2MemoryKiB})
			if err != nil {
				t.Fatal(err)
			}
			if got := limiter.Concurrency(); got != tc.wantSlots {
				t.Errorf("concurrent verifications = %d, want %d", got, tc.wantSlots)
			}
		})
	}
}

func TestCheckAdmissionMemoryReportsTheEffectiveBudget(t *testing.T) {
	for _, tc := range []struct {
		name, ceiling     string
		budget            int
		argonKiB          uint32
		wantWarn, wantErr string
	}{
		{name: "no container", ceiling: "max", budget: 2000, argonKiB: 65536},
		{name: "fits", ceiling: "268435456", budget: 84, argonKiB: 65536},
		{name: "managed budget too large", ceiling: "536870912", budget: 512, argonKiB: 65536, wantWarn: "admission_budget_mib=512"},
		{name: "managed cost too large", ceiling: "268435456", budget: 84, argonKiB: 131072, wantErr: "at least 330 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			container(t, tc.ceiling)
			var logs bytes.Buffer
			err := checkAdmissionMemory(&config.Config{AdmissionBudgetMiB: tc.budget, Argon2MemoryKiB: tc.argonKiB}, slog.New(slog.NewTextHandler(&logs, nil)))
			if (err != nil) != (tc.wantErr != "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
			if (logs.Len() > 0) != (tc.wantWarn != "") || !strings.Contains(logs.String(), tc.wantWarn) {
				t.Errorf("logs = %q, want %q", logs.String(), tc.wantWarn)
			}
		})
	}
}
