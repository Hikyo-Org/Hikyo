package app

import (
	"fmt"
	"log/slog"
	"strings"
)

// serviceFileRepair is what root does with its own revocation files that an earlier build left
// in the service folder, where they would stop the service's own check after the stop (owner
// decision 2026-12-04, Q10 answer 3). An unattended run hands them to the service user. A run
// with a terminal asks first, and a "no", or no answer, prints the steps and stops. Without a terminal there is
// no repair: the check refuses with the steps. Every change is logged.
func serviceFileRepair(unattended bool, confirm func(string) (bool, error), owner string) func([]string, func() ([]string, error)) error {
	if !unattended && confirm == nil {
		return nil
	}
	return func(files []string, handOver func() ([]string, error)) error {
		if !unattended {
			yes, err := confirm(fmt.Sprintf("Root's revocation files from an earlier build are in the service folder: %s. Hand them to %s with mode 0600 now (no prints the steps and stops)?", strings.Join(files, " "), owner))
			if err != nil {
				// No answer (end of input, a read error) is a no: the check refuses with the steps.
				slog.Warn("no answer at the repair question; root's revocation files were not repaired", "error", err)
				return nil
			}
			if !yes {
				return nil
			}
		}
		changed, err := handOver()
		if len(changed) > 0 {
			slog.Warn("handed root's revocation files in the service folder to the service user", "files", strings.Join(changed, " "), "owner", owner, "mode", "0600", "unattended", unattended)
		}
		return err
	}
}
