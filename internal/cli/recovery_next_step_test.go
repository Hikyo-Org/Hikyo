package cli

import (
	"strings"
	"testing"
)

func TestRecoveryNextStepQuotesTheIdentifier(t *testing.T) {
	got := recoveryNextStep("https://hikyo.example.com", `o'brien$(id)@example.test`)
	want := `--as 'o'"'"'brien$(id)@example.test'` + "\n"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("next step = %q, want it to end with %q", got, want)
	}
}
