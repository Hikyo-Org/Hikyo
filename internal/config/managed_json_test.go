package config

import (
	"strings"
	"testing"
)

func TestValidateManagedJSONRefusals(t *testing.T) {
	nest := func(n int, inner string) string { return strings.Repeat("[", n) + inner + strings.Repeat("]", n) }
	objects := func(n int, inner string) string { return strings.Repeat(`{"a":`, n) + inner + strings.Repeat("}", n) }
	for _, tc := range []struct{ name, raw, wantErr string }{
		{"scalar at depth 16", nest(16, "1"), ""},
		{"empty container at depth 16", nest(17, ""), ""},
		{"empty object at depth 16", objects(16, "{}"), ""},
		{"scalar at depth 17", nest(17, "1"), "managed JSON nesting limit"},
		{"member at depth 17", objects(17, "1"), "managed JSON nesting limit"},
		{"container at depth 17", nest(18, ""), "managed JSON nesting limit"},
		{"duplicate", `{"a":1,"a":2}`, "duplicate managed JSON member"},
		{"nested duplicate", `[{"o":{"a":1,"a":2}}]`, "duplicate managed JSON member"},
		{"trailing", `{} {}`, "trailing managed JSON input"},
		{"empty", ``, "invalid managed JSON size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateManagedJSON(tc.raw)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.wantErr {
				t.Fatalf("error = %q, want %q", got, tc.wantErr)
			}
		})
	}
}
