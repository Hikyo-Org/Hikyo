package cli

import (
	"strings"
	"testing"
)

func TestRecoveryNextStepQuotesTheIdentifier(t *testing.T) {
	got := recoveryNextStep("https://hikyo.example.com", `o'brien$(id)@example.test`)
	want := onPlatform(`--as 'o'"'"'brien$(id)@example.test'`, "--as "+manualValue) + "\n"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("next step = %q, want it to end with %q", got, want)
	}
}

func TestEstablishedNextStepQuotesTheIdentifier(t *testing.T) {
	got := establishedNextStep("https://hikyo.example.com", `o'brien@example.com`)
	want := onPlatform(`--as 'o'"'"'brien@example.com'`, `--as "o'brien@example.com"`) + "\n"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("next step = %q, want it to end with %q", got, want)
	}
	if got := establishedNextStep("https://hikyo.example.com", ""); !strings.HasSuffix(got, "--as <username>\n") {
		t.Fatalf("placeholder next step = %q, want the unquoted <username>", got)
	}
}
