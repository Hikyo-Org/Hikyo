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

func TestPrintedCommandQuoting(t *testing.T) {
	for _, c := range []struct{ goos, in, want string }{
		{"linux", "plain-1", "plain-1"},
		{"linux", "my ctx", "'my ctx'"},
		{"linux", "a'b", `'a'"'"'b'`},
		{"linux", `C:\x`, `'C:\x'`},
		{"windows", "plain-1", "plain-1"},
		{"windows", "my ctx", `"my ctx"`},
		{"windows", `C:\proj\values.env`, `C:\proj\values.env`},
		{"windows", `C:\My Files\v.env`, `"C:\My Files\v.env"`},
		{"windows", "@name", `"@name"`},
		{"windows", "a&b|c>d^e'f", `"a&b|c>d^e'f"`},
		// cmd.exe and PowerShell read these differently, so none is printed.
		{"windows", `a"b`, manualValue},
		{"windows", "a%PATH%", manualValue},
		{"windows", "$(calc)", manualValue},
		{"windows", "a`b", manualValue},
		{"windows", "a!b", manualValue},
		{"windows", "a\u201cb", manualValue},
		{"windows", "a\nb", manualValue},
		{"windows", `C:\My Files\`, manualValue},
	} {
		if got := wordFor(c.goos, c.in); got != c.want {
			t.Errorf("wordFor(%s, %q) = %s, want %s", c.goos, c.in, got, c.want)
		}
	}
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
