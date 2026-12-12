package githubactions

import (
	"net/http"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
)

func TestRateDeadlineClampsHugeRetryAfter(t *testing.T) {
	now := time.Date(2026, 9, 27, 0, 0, 0, 0, time.UTC)
	client := &Client{credentialState: &credentialState{}}
	for _, raw := range []string{"9223372036854775807", "9223372037", "36000000000"} {
		got, ok := client.rateDeadline(http.StatusTooManyRequests, http.Header{"Retry-After": {raw}}, now)
		if !ok || !got.Equal(now.Add(adapter.RetryCap)) {
			t.Errorf("Retry-After %s: %v %v, want cap %v", raw, got, ok, now.Add(adapter.RetryCap))
		}
	}
}
