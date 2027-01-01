package dotenv

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// The browser parser runs the same cases (web/src/routes/import-state.test.ts).
func TestSharedCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/shared-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string `json:"name"`
		Input   string `json:"input"`
		Entries []struct {
			Key        string `json:"key"`
			Value      string `json:"value"`
			InlineHash bool   `json:"inlineHash"`
		} `json:"entries"`
		ErrorLine int    `json:"errorLine"`
		Reason    string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			got, err := Parse([]byte(tc.Input))
			if tc.ErrorLine != 0 {
				if err == nil {
					t.Fatal("expected a refusal")
				}
				msg := err.Error()
				if !strings.HasPrefix(msg, fmt.Sprintf("line %d:", tc.ErrorLine)) && !strings.HasPrefix(msg, fmt.Sprintf("lines %d-", tc.ErrorLine)) {
					t.Fatalf("refusal %q does not start at line %d", msg, tc.ErrorLine)
				}
				if !strings.Contains(msg, tc.Reason) {
					t.Fatalf("refusal %q does not say %q", msg, tc.Reason)
				}
				if strings.Contains(msg, "secretpart") {
					t.Fatalf("refusal echoes the value: %q", msg)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var want []Entry
			for _, e := range tc.Entries {
				want = append(want, Entry{Key: e.Key, Value: e.Value, InlineHash: e.InlineHash})
			}
			if !slices.Equal(got, want) {
				t.Fatalf("got %#v, want %#v", got, want)
			}
		})
	}
}
