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

// ApplyMemoryLimit detects the container's memory limit for the server process
// and gives it to the Go runtime unless the operator set GOMEMLIMIT. The
// admission budget follows from it once managed configuration is resolved.
func ApplyMemoryLimit(cfg *config.Config, log *slog.Logger) {
	ceiling, ok := cgroupMemoryCeiling()
	if !ok {
		log.Info("no container memory limit detected; if the process runs under one, set GOMEMLIMIT and " + admissionBudgetKey)
		return
	}
	cfg.ContainerMemoryBytes = ceiling
	if os.Getenv("GOMEMLIMIT") == "" {
		limit := goMemoryLimit(ceiling)
		debug.SetMemoryLimit(limit)
		log.Info("go memory limit set from the container memory limit", "container_bytes", ceiling, "limit_bytes", limit)
	}
	// Only a warning, and only without a budget in the environment: the node's
	// configuration is not resolved yet and may name a budget that wins.
	if _, named := environmentBudget(cfg); !named {
		if _, err := admissionBudget(cfg); err != nil {
			log.Warn("the server will refuse to serve unless managed configuration sets a smaller budget", "err", err)
		}
	}
}

// environmentBudget is the budget the environment names. After adoption it no
// longer decides, but it is still there to compare.
func environmentBudget(cfg *config.Config) (int, bool) {
	budget, err := strconv.Atoi(strings.TrimSpace(cfg.ManagedNodeInputs[admissionBudgetKey]))
	return budget, err == nil
}

// admissionBudget is the budget in effect. The default is lowered to what the
// container can hold, and refused when that is not even one verification. Any
// other value is the operator's and is taken as it is. Adopting managed
// configuration stores the default without anyone choosing it, so a stored
// default is still the default; only the same value in the environment insists.
func admissionBudget(cfg *config.Config) (int, error) {
	budget := cfg.AdmissionBudgetMiB
	if budget <= 0 {
		budget = admission.DefaultBudgetMiB
	}
	environment, named := environmentBudget(cfg)
	insisted := named && environment == admission.DefaultBudgetMiB
	if verificationMiB(cfg) > admission.DefaultBudgetMiB {
		return budget, nil // no container cures this; admission.New names the remedy
	}
	if cfg.ContainerMemoryBytes == 0 || insisted || budget != admission.DefaultBudgetMiB {
		return budget, nil
	}
	fits := min(admission.DefaultBudgetMiB, goMemoryLimit(cfg.ContainerMemoryBytes)>>20-workingSetMiB)
	if fits < verificationMiB(cfg) {
		ignored := ""
		if named {
			ignored = "; " + admissionBudgetKey + " in the environment is ignored because the adopted managed value decides"
		}
		return 0, fmt.Errorf("container memory limit of %d MiB cannot hold one password verification at %d KiB of Argon2id memory: give the container at least %d MiB%s",
			cfg.ContainerMemoryBytes>>20, cfg.Argon2MemoryKiB, minimumContainerMiB(cfg), ignored)
	}
	return int(fits), nil
}

// reportAdmissionBudget logs the budget in effect when the container shaped it
// or cannot hold it, and an environment value that lost to a stored one.
func reportAdmissionBudget(cfg *config.Config, log *slog.Logger) {
	if environment, named := environmentBudget(cfg); named && environment != cfg.AdmissionBudgetMiB {
		log.Warn(admissionBudgetKey+" in the environment is ignored; the adopted managed value decides", "adopted_budget_mib", cfg.AdmissionBudgetMiB)
	}
	budget, err := admissionBudget(cfg)
	if err != nil || cfg.ContainerMemoryBytes == 0 {
		return // a refusal is the caller's error to report
	}
	limit := goMemoryLimit(cfg.ContainerMemoryBytes)
	if need := int64(budget+workingSetMiB) << 20; limit < need {
		log.Warn("container memory limit cannot hold the pre-authentication admission budget plus the working set; a sign-in flood can get the server killed for memory",
			"admission_budget_mib", budget, "limit_bytes", limit, "needed_bytes", need)
	} else if budget < admission.DefaultBudgetMiB {
		log.Info("admission budget in effect is below the default; more of a sign-in burst is answered 429",
			"admission_budget_mib", budget, "default_mib", admission.DefaultBudgetMiB, "container_bytes", cfg.ContainerMemoryBytes)
	}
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
