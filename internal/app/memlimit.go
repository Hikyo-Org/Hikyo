package app

import (
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/config"
)

// cgroupMemoryFiles are the container memory ceilings, cgroup v2 then v1.
// shortcut: reads only the process's root cgroup view (a container with a cgroup
// namespace, the common case); a host service capped by a nested cgroup such as
// systemd MemoryMax= is not detected and needs GOMEMLIMIT and
// HIKYO_ADMISSION_BUDGET_MIB set explicitly.
var cgroupMemoryFiles = []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"}

// workingSetMiB is what the server needs beside admitted Argon2id work: 55 to
// 60 MiB resident when idle, about 110 MiB while it answers a login flood, and
// room for ordinary requests.
const workingSetMiB = 120

// admissionBudgetKey is the operator's explicit override of the derived budget.
const admissionBudgetKey = "HIKYO_ADMISSION_BUDGET_MIB"

// goMemoryLimit leaves a fifth of the container outside the Go limit for memory
// the runtime does not count: the mapped binary and SQLite's own allocations.
func goMemoryLimit(ceiling int64) int64 { return ceiling - ceiling/5 }

// verificationMiB is the smallest budget that admits one Argon2id verification.
func verificationMiB(cfg *config.Config) int64 {
	return (int64(cfg.Argon2MemoryKiB)+1023)/1024 + admission.HeadroomMiB
}

// minimumContainerMiB inverts goMemoryLimit for one verification.
func minimumContainerMiB(cfg *config.Config) int64 {
	return ((verificationMiB(cfg)+workingSetMiB)*5 + 3) / 4
}

// ApplyMemoryLimit fits the process to its container. It sets the Go memory
// limit unless the operator set GOMEMLIMIT, and lowers the default admission
// budget to what the container can hold unless the operator set one. It refuses
// a container that cannot hold a single password verification.
func ApplyMemoryLimit(cfg *config.Config, log *slog.Logger) error {
	ceiling, ok := cgroupMemoryCeiling()
	if !ok {
		log.Info("no container memory limit detected; if the process runs under one, set GOMEMLIMIT and " + admissionBudgetKey)
		return nil
	}
	limit := goMemoryLimit(ceiling)
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(limit)
		log.Info("go memory limit set from the container memory limit", "container_bytes", ceiling, "limit_bytes", limit)
	}
	if _, explicit := cfg.ManagedNodeInputs[admissionBudgetKey]; explicit {
		return nil // checkAdmissionMemory reports whether it fits
	}
	budget := min(admission.DefaultBudgetMiB, limit>>20-workingSetMiB)
	if budget < verificationMiB(cfg) {
		return fmt.Errorf("container memory limit of %d MiB cannot hold one password verification: give the container at least %d MiB, or set %s to accept the risk of being killed for memory",
			ceiling>>20, minimumContainerMiB(cfg), admissionBudgetKey)
	}
	cfg.AdmissionBudgetMiB = int(budget)
	if budget < admission.DefaultBudgetMiB {
		log.Info("admission budget lowered to fit the container memory limit; concurrent sign-ins beyond it are answered 429",
			"admission_budget_mib", budget, "default_mib", admission.DefaultBudgetMiB, "container_bytes", ceiling)
	}
	return nil
}

// checkAdmissionMemory compares the budget and Argon2id cost in effect, after
// any managed configuration, with the container.
func checkAdmissionMemory(cfg *config.Config, log *slog.Logger) error {
	ceiling, ok := cgroupMemoryCeiling()
	if !ok {
		return nil
	}
	budget := int64(cfg.AdmissionBudgetMiB)
	if budget <= 0 {
		budget = admission.DefaultBudgetMiB
	}
	if budget < verificationMiB(cfg) {
		return fmt.Errorf("admission budget of %d MiB cannot hold one password verification at %d KiB of Argon2id memory: give the container at least %d MiB, and raise %s if it is set",
			budget, cfg.Argon2MemoryKiB, minimumContainerMiB(cfg), admissionBudgetKey)
	}
	if limit, need := goMemoryLimit(ceiling), (budget+workingSetMiB)<<20; limit < need {
		log.Warn("container memory limit cannot hold the pre-authentication admission budget plus the working set; a sign-in flood can get the server killed for memory",
			"admission_budget_mib", budget, "limit_bytes", limit, "needed_bytes", need)
	}
	return nil
}

func cgroupMemoryCeiling() (int64, bool) {
	for _, path := range cgroupMemoryFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		return parseCgroupMemory(string(raw))
	}
	return 0, false
}

// parseCgroupMemory reads one ceiling file. "max" (v2) and the near-MaxInt64
// page-rounded sentinel (v1) both mean unlimited.
func parseCgroupMemory(raw string) (int64, bool) {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || value <= 0 || value >= 1<<62 {
		return 0, false
	}
	return value, true
}
