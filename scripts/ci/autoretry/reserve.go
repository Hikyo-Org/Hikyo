package autoretry

import "fmt"

// groupReserve and jobCost mirror groupReserve and nonGroupCost in
// scripts/ci/pr-gate/reserve.go (docs/development/ci.md, "API reserve for
// merge-queue groups"): no job here gates a merge-queue head, so each but the toggle defers
// while the shared GITHUB_TOKEN window would be left below the reserve.
// TestReserveConstantsAgreeAcrossGoAndShell pins them to that source.
const (
	groupReserve = 502
	jobCost      = 45
)

// deferForReserve reads the free rate_limit endpoint and reports a deferral
// when either the core or the graphql bucket would drop below groupReserve
// after this job's own cost. A failed read does not block, as in pr-gate.
func (c ctl) deferForReserve() (string, bool) {
	var limits struct {
		Resources map[string]struct {
			Remaining *int `json:"remaining"`
		} `json:"resources"`
	}
	if c.api.Get("rate_limit", &limits) != nil {
		return "", false
	}
	for _, name := range []string{"core", "graphql"} {
		if b, ok := limits.Resources[name]; ok && b.Remaining != nil && *b.Remaining-jobCost < groupReserve {
			return fmt.Sprintf("deferred: the %s rate limit has %d requests left, too few to leave the %d kept for merge-group jobs after this job's own %d; nothing was spent", name, *b.Remaining, groupReserve, jobCost), true
		}
	}
	return "", false
}
