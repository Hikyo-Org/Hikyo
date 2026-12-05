package operator

import (
	"log/slog"
	"strings"
	"testing"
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
	for _, pq := range []bool{false, false, true, false} {
		r.warnClassical("ns/primary", "https://hikyo.example", authenticatedBy{pq: pq})
	}
	r.warnClassical("ns/other", "https://hikyo.example", authenticatedBy{})
	if got := strings.Count(out.String(), "degraded"); got != 3 {
		t.Fatalf("degraded reports = %d, want 3:\n%s", got, out.String())
	}
}
