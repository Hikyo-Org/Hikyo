package cli

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFirstLineCappedKeepsWholeCharacters(t *testing.T) {
	// 199 ASCII bytes then a 3-byte rune straddling the 200-byte limit.
	in := strings.Repeat("a", 199) + "€ tail\nsecond line"
	got := firstLineCapped(in, 200)
	if !utf8.ValidString(got) || got != strings.Repeat("a", 199) {
		t.Fatalf("got %d bytes %q, want 199 a's and no partial rune", len(got), got[len(got)-3:])
	}
	if got := firstLineCapped("  short\nmore", 200); got != "short" {
		t.Fatalf("got %q, want the first line", got)
	}
}
