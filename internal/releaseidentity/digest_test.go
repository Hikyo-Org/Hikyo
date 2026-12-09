package releaseidentity

import (
	"strings"
	"testing"
)

// Callers across the repo rely on exactly this accepted set for SHA-256 hex.
func TestDigestValidateAcceptedSet(t *testing.T) {
	valid := strings.Repeat("0123456789abcdef", 4)
	for _, tc := range []struct {
		name, value string
		ok          bool
	}{
		{"valid", valid, true},
		{"uppercase", strings.ToUpper(valid), false},
		{"63", valid[:63], false},
		{"65", valid + "a", false},
		{"non-hex", valid[:63] + "g", false},
		{"trailing newline", valid + "\n", false},
		{"prefixed", "sha256:" + valid, false},
		{"empty", "", false},
	} {
		if got := Digest(tc.value).Validate() == nil; got != tc.ok {
			t.Errorf("%s: accepted = %v, want %v", tc.name, got, tc.ok)
		}
	}
}
