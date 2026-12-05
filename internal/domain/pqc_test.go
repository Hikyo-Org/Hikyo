package domain

import (
	"testing"
	"time"
)

// Every other test compares the DEC-05 date with itself; this one pins it.
func TestPQCompatDegradedFrom(t *testing.T) {
	if want := time.Date(2027, time.June, 2, 0, 0, 0, 0, time.UTC); !PQCompatDegradedFrom.Equal(want) {
		t.Fatalf("PQCompatDegradedFrom = %s, want %s", PQCompatDegradedFrom, want)
	}
}
