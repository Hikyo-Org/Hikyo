package operator

import (
	"log/slog"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"

	hikyov1 "github.com/Hikyo-Org/hikyo/internal/operator/api/v1alpha1"
)

type authenticatedBy struct {
	deliveryClient
	pq bool
}

func (a authenticatedBy) PostQuantum() bool { return a.pq }

// DEC-23: an instance that goes from post-quantum back to classical is reported
// as degraded again.
func TestClassicalInstanceIsReportedAgainAfterPostQuantum(t *testing.T) {
	var out strings.Builder
	r := &HikyoSecretReconciler{Log: slog.New(slog.NewTextHandler(&out, nil))}
	cr := &hikyov1.HikyoSecret{}
	for _, pq := range []bool{false, false, true, false} {
		r.markTrust(cr, "ns/primary", "https://hikyo.example", authenticatedBy{pq: pq})
		if got := meta.FindStatusCondition(cr.Status.Conditions, hikyov1.ConditionTrustDegraded); (got != nil) == pq {
			t.Fatalf("post-quantum %v: TrustDegraded = %v", pq, got)
		}
	}
	r.markTrust(cr, "ns/other", "https://hikyo.example", authenticatedBy{})
	if got := strings.Count(out.String(), "degraded"); got != 3 {
		t.Fatalf("degraded reports = %d, want 3:\n%s", got, out.String())
	}
}
