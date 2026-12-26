package releasetrust_test

import (
	"encoding/json/v2"
	"os"
	"regexp"
	"strings"
	"testing"
)

var (
	installerKeyName = regexp.MustCompile(`recovery-[0-9]+(\.pub)?`)
	installerKeyHash = regexp.MustCompile(`recovery_hash = '([0-9a-f]{64})'`)
)

type recoveryPin struct {
	ID        string `json:"id"`
	PublicKey string `json:"public_key"`
	SHA256    string `json:"sha256"`
}

// pinMismatch names how the installer's pinned recovery key differs from root.
func pinMismatch(script string, root recoveryPin) string {
	seen := map[string]bool{}
	for _, name := range installerKeyName.FindAllString(script, -1) {
		if name != root.ID && name != root.PublicKey {
			return "the installer names " + name
		}
		seen[name] = true
	}
	if !seen[root.ID] || !seen[root.PublicKey] {
		return "the installer no longer names the key id and file"
	}
	hash := installerKeyHash.FindStringSubmatch(script)
	if hash == nil || hash[1] != root.SHA256 {
		return "the installer pins another SHA-256"
	}
	return ""
}

// install/upgrade-nightly.sh pins the recovery key instead of trusting a
// downloaded root.json, so a rotation must change both together (#1715).
func TestNightlyInstallerPinsTheTrustRootRecoveryKey(t *testing.T) {
	script, err := os.ReadFile("../../install/upgrade-nightly.sh")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../release/trust/root.json")
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Recovery recoveryPin `json:"recovery"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	pin := root.Recovery
	if got := pinMismatch(string(script), pin); got != "" {
		t.Fatalf("%s; update the pin in install/upgrade-nightly.sh with release/trust/root.json", got)
	}

	// Mutants: one stale occurrence of each pinned item must be noticed.
	for name, old := range map[string]string{"id": "'" + pin.ID + "'", "file": "'" + pin.PublicKey + "'", "hash": pin.SHA256} {
		mutant := strings.Replace(string(script), old, strings.NewReplacer("recovery-1", "recovery-9", pin.SHA256, strings.Repeat("0", 64)).Replace(old), 1)
		if mutant == string(script) || pinMismatch(mutant, pin) == "" {
			t.Errorf("a stale pinned %s goes unnoticed", name)
		}
	}
}
