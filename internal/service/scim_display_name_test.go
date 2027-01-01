package service

import (
	"strings"
	"testing"
)

func TestAccountDisplayName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{" Dana Doe ", "Dana Doe"},
		{"", "dana"},
		{"Dana\nDoe", "dana"},
		{"Dana\u202eDoe", "dana"},
		{strings.Repeat("d", 257), "dana"},
	} {
		got := accountDisplayName(DesiredUser{UserName: "dana", Attributes: map[string]any{"DisplayName": tc.in}})
		if got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}
