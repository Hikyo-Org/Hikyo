package service

import (
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

func TestDiagnosticHealthReportsProtocol1Webhooks(t *testing.T) {
	deadline := domain.PQCompatDegradedFrom
	for _, c := range []struct {
		now            time.Time
		severity, text string
	}{
		{deadline.Add(-time.Second), "warn", "deprecated"},
		{deadline, "error", "degraded: the migration deadline passed"},
	} {
		s := &Retention{DB: &store.DB{}, Now: func() time.Time { return c.now },
			Diagnostics: &Diagnostics{Protocol1Webhooks: &Protocol1Webhooks{Targets: 2, DegradedAfter: deadline}}}
		var found []DiagnosticFinding
		for _, f := range s.diagnosticHealth(store.OpsMetadata{}, time.Time{}, authz.InstanceStepUp{}, "i", "r").Findings {
			if f.Code == "encrypted-webhook-protocol-1" {
				found = append(found, f)
			}
		}
		if len(found) != 1 || found[0].Severity != c.severity || !strings.Contains(found[0].Message, c.text) {
			t.Fatalf("at %v = %+v", c.now, found)
		}
	}
}
