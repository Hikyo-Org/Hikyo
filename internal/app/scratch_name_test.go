package app

import (
	"crypto/rand"
	"strings"
	"testing"
)

// maxIdentifierBytes is PostgreSQL's NAMEDATALEN-1. PostgreSQL silently
// truncates a longer name, which would cut the random suffix off.
const maxIdentifierBytes = 63

// scratchName returns a database or role name that parallel tests cannot share.
// It shortens the prefix, never the random suffix.
func scratchName(prefix string) string {
	suffix := "_" + strings.ToLower(rand.Text())
	return strings.ToValidUTF8(prefix[:min(len(prefix), maxIdentifierBytes-len(suffix))], "") + suffix
}

func TestScratchNameFitsPostgresIdentifier(t *testing.T) {
	for _, prefix := range []string{"hikyo", strings.Repeat("x", 80), strings.Repeat("é", 40)} {
		first, second := scratchName(prefix), scratchName(prefix)
		if len(first) > maxIdentifierBytes || first == second {
			t.Errorf("scratchName(%q) = %q then %q", prefix, first, second)
		}
	}
}
