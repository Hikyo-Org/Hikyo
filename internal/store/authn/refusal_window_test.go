package authn

import "testing"

// A datastore clock reset to the first minute of 1970 must not open a window at
// 0, which means "no window" and would strand its counts.
func TestWindowStartIsNeverZero(t *testing.T) {
	for now, want := range map[int64]int64{0: 60, 59: 60, 60: 60, 119: 60, 120: 120} {
		if got := windowStart(now); got != want {
			t.Errorf("windowStart(%d) = %d, want %d", now, got, want)
		}
	}
}
