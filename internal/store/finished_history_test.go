package store

import (
	"testing"
	"time"
)

// SQLite orders finished requests by the text of resolved_at, so a whole second
// must still sort before a later fraction of it.
func TestApprovalResolvedAtSortsAsText(t *testing.T) {
	whole := time.Date(2026, 1, 1, 10, 0, 5, 0, time.UTC)
	later := whole.Add(900 * time.Millisecond)
	if a, b := sqliteResolvedAt(&whole).String, sqliteResolvedAt(&later).String; a >= b {
		t.Fatalf("%q does not sort before %q", a, b)
	}
}
