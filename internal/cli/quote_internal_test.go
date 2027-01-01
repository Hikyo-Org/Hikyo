package cli

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/disclose"
)

// onPlatform picks the expected text for the shell the hints are quoted for.
func onPlatform(posix, windows string) string {
	if runtime.GOOS == "windows" {
		return windows
	}
	return posix
}

func TestNoNewTrustEntryAnswersToTheManualPlaceholder(t *testing.T) {
	store := &TrustStore{dir: t.TempDir()}
	err := store.Put(TrustEntry{Name: manualValue, Origin: "https://h.example", TLSMode: TLSModeSystemCA})
	if err == nil || !strings.Contains(err.Error(), "is a placeholder") {
		t.Fatalf("an entry named like the placeholder would make an unfinished hint runnable: %v", err)
	}
	// One an older build wrote stays loadable and removable, but not selectable.
	legacy := TrustEntry{Name: manualValue, Origin: "https://h.example", TLSMode: TLSModeSystemCA}
	if err := store.write(map[string]TrustEntry{manualValue: legacy}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Lookup(manualValue); err == nil || !strings.Contains(err.Error(), "is a placeholder") {
		t.Fatalf("legacy entry selected by the placeholder: %v", err)
	}
	if err := store.Put(legacy); err != nil {
		t.Fatalf("an identical legacy entry: %v", err)
	}
	if err := store.Delete(manualValue); err != nil {
		t.Fatal(err)
	}
}

// The refusal for a prompt without a terminal must not send the reader to the
// disclosure destinations (#1836).
func TestSecretPromptWithoutTerminalNamesTheTerminal(t *testing.T) {
	ios := IO{TerminalError: errors.New("open /dev/tty: device not configured")}
	_, err := ios.readPassword("Password: ")
	if err == nil || !strings.Contains(err.Error(), "interactive terminal") || !strings.Contains(err.Error(), "device not configured") ||
		errors.Is(err, disclose.ErrNoDestination) || strings.Contains(err.Error(), "--output-file") {
		t.Fatalf("prompt err = %v", err)
	}
	// A disclosure without a terminal still lists the destinations.
	if _, err := ios.prepareDisclosure(disclose.Options{}); !errors.Is(err, disclose.ErrNoDestination) {
		t.Fatalf("disclosure err = %v", err)
	}
}
