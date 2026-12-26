package releasetrust_test

import (
	"encoding/json/v2"
	"os"
	"regexp"
	"strings"
	"testing"
)

var (
	installerKeyName = regexp.MustCompile(`recovery-[0-9]+[A-Za-z0-9._-]*`)
	installerKeyHash = regexp.MustCompile(`recovery_hash = '([0-9a-f]{64})'`)
	installerDigest  = regexp.MustCompile(`[0-9a-f]{64}`)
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
	hashes := installerKeyHash.FindAllStringSubmatch(script, -1)
	if len(hashes) != 1 || hashes[0][1] != root.SHA256 {
		return "the installer does not pin exactly this SHA-256"
	}
	// Any other literal digest beside the key id would be a second, stale pin.
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, root.ID) && installerDigest.MatchString(line) {
			return "the installer compares the key with a literal SHA-256"
		}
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

	// Mutants: one stale occurrence of each pinned item must be noticed. They
	// derive from the pin, so they still bite after a rotation.
	stale := strings.Repeat("0", 64)
	for name, edit := range map[string][2]string{
		"id":           {"'" + pin.ID + "'", "'" + pin.ID + "9'"},
		"file":         {"'" + pin.PublicKey + "'", "'" + pin.ID + "9.pub'"},
		"hash":         {pin.SHA256, stale},
		"second hash":  {"recovery_hash = '" + pin.SHA256 + "'", "recovery_hash = '" + pin.SHA256 + "'\n    recovery_hash = '" + stale + "'"},
		"literal hash": {"'sha256': recovery_hash}", "'sha256': '" + stale + "'}"},
		"id suffix":    {"'" + pin.ID + "'", "'" + pin.ID + "-old'"},
		"file suffix":  {"'" + pin.PublicKey + "'", "'" + pin.PublicKey + ".bak'"},
		"literal file": {"!= recovery_hash:", "!= '" + stale + "':"},
	} {
		mutant := strings.Replace(string(script), edit[0], edit[1], 1)
		if mutant == string(script) || pinMismatch(mutant, pin) == "" {
			t.Errorf("a stale pinned %s goes unnoticed", name)
		}
	}

	// A rotation that changes both sides is not a mismatch.
	next := recoveryPin{ID: pin.ID + "9", PublicKey: pin.ID + "9.pub", SHA256: stale}
	rotated := strings.NewReplacer(pin.PublicKey, next.PublicKey, pin.ID, next.ID, pin.SHA256, next.SHA256).Replace(string(script))
	if got := pinMismatch(rotated, next); got != "" {
		t.Errorf("a consistent rotation is refused: %s", got)
	}
}
