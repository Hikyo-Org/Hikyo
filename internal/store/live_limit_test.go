package store

import (
	"fmt"
	"testing"
	"time"
)

// The caller's own rows inside the oldest LiveRequestLimit do not use up the
// allowance for those beyond it.
func TestTrimLiveAddsOwnBeyondTheBound(t *testing.T) {
	rows := func(n int, requester string) (out []AccessRequest) {
		for i := range n {
			out = append(out, AccessRequest{ID: fmt.Sprintf("%06d", i), RequesterPrincipalID: requester, CreatedAt: time.Unix(int64(i), 0)})
		}
		return out
	}
	for _, tc := range []struct{ own, want int }{{1005, 1005}, {2500, 2000}} {
		kept, total := trimLive(rows(tc.own, "me"), "me")
		if len(kept) != tc.want || total != tc.own {
			t.Errorf("own=%d: kept %d of %d, want %d", tc.own, len(kept), total, tc.want)
		}
	}
	if kept, _ := trimLive(rows(1005, "other"), "me"); len(kept) != LiveRequestLimit {
		t.Errorf("kept %d rows of another, want %d", len(kept), LiveRequestLimit)
	}
}
