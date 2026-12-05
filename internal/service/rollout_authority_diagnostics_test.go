package service

import (
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/configrollout"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

func TestCompatRolloutAuthorityDegradedAfterDeadline(t *testing.T) {
	deadline := configrollout.CompatDegradedFrom
	for _, c := range []struct {
		name   string
		compat bool
		now    time.Time
		want   bool
	}{
		{"compat before", true, deadline.Add(-time.Second), false},
		{"compat at deadline", true, deadline, true},
		{"strict or unenrolled after", false, deadline.AddDate(1, 0, 0), false},
	} {
		s := &Retention{DB: &store.DB{}, Now: func() time.Time { return c.now }, Diagnostics: &Diagnostics{CompatRolloutAuthority: c.compat}}
		got := false
		for _, finding := range s.diagnosticHealth(store.OpsMetadata{}, time.Time{}, authz.InstanceStepUp{}, "i", "n").Findings {
			if finding.Code == "rollout-authority" {
				got = finding.Severity == "warn"
			}
		}
		if got != c.want {
			t.Errorf("%s: degraded = %v, want %v", c.name, got, c.want)
		}
	}
}
