package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
)

// HIKYO_TRUST_BUNDLE provisions a machine command on a fresh runner (#1822),
// answers only for what it names, and never replaces an established entry.
func TestProvisionFromEnvironment(t *testing.T) {
	pin := func(b byte) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) }
	dir := t.TempDir()
	bundlePath := filepath.Join(dir, "bundle.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(bundlePath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bundle := `{"name":"ci","origin":"https://h.example","tls_mode":"spki","spki_pin":"` + pin(1) + `"}`
	write(bundle)
	stateDir := t.TempDir()
	ios, stdout, stderr := composeIO(stateDir, t.TempDir(), "token", map[string]string{"HIKYO_TRUST_BUNDLE": bundlePath})
	st, err := NewState(ios.Env)
	if err != nil {
		t.Fatal(err)
	}
	entries := func() map[string]TrustEntry {
		t.Helper()
		out, err := st.Trust().Load()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	for _, other := range []string{"", "prod", "https://other.example"} {
		if err := provisionFromEnv(ios, st, other); err != nil || len(entries()) != 0 {
			t.Fatalf("reference %q: err=%v entries=%v", other, err, entries())
		}
	}
	for _, reference := range []string{"https://h.example:443", "ci", "https://h.example"} {
		if err := provisionFromEnv(ios, st, reference); err != nil {
			t.Fatalf("reference %q: %v", reference, err)
		}
	}
	got := entries()
	if len(got) != 1 || got["ci"].SPKIPin != pin(1) || got["ci"].TLSProfile != "strict" {
		t.Fatalf("established %+v", got)
	}

	// A replaced bundle file, under the same name or another, is refused.
	for _, replaced := range []string{
		`{"name":"ci","origin":"https://h.example","tls_mode":"spki","spki_pin":"` + pin(2) + `"}`,
		`{"name":"ci","origin":"https://evil.example","tls_mode":"spki","spki_pin":"` + pin(1) + `"}`,
		`{"name":"ci","origin":"https://h.example","tls_mode":"system-ca"}`,
		`{"name":"new","origin":"https://h.example","tls_mode":"spki","spki_pin":"` + pin(2) + `"}`,
	} {
		write(replaced)
		reference := "ci"
		if strings.Contains(replaced, `"new"`) {
			reference = "new"
		}
		if err := provisionFromEnv(ios, st, reference); err == nil || !strings.Contains(err.Error(), "disagrees") {
			t.Fatalf("%s: err=%v", replaced, err)
		}
		if after := entries(); len(after) != 1 || after["ci"] != got["ci"] {
			t.Fatalf("store changed: %+v", after)
		}
	}
	// The credential goes nowhere the bundle does not describe.
	if err := st.Trust().Put(TrustEntry{Name: "elsewhere", Origin: "https://other.example", TLSMode: TLSModeSystemCA}); err != nil {
		t.Fatal(err)
	}
	write(bundle)
	if err := provisionFromEnv(ios, st, "elsewhere"); err == nil || !strings.Contains(err.Error(), "disagrees") {
		t.Fatalf("another established instance: %v", err)
	}
	if err := st.Trust().Delete("elsewhere"); err != nil {
		t.Fatal(err)
	}
	// Nor to an entry that is only named after the bundle's origin.
	if err := st.Trust().Put(TrustEntry{Name: "https://h.example", Origin: "https://other.example", TLSMode: TLSModeSystemCA}); err != nil {
		t.Fatal(err)
	}
	if err := provisionFromEnv(ios, st, "https://h.example"); err == nil || !strings.Contains(err.Error(), "disagrees") {
		t.Fatalf("mislabelled entry: %v", err)
	}
	if err := st.Trust().Delete("https://h.example"); err != nil {
		t.Fatal(err)
	}
	write("not json")
	if err := provisionFromEnv(ios, st, "ci"); err == nil {
		t.Fatal("an unreadable bundle was ignored")
	}

	// `run` with no instance named falls back to the sole entry, and the bundle
	// is still checked against it.
	write("not json")
	sole, _, soleErr := composeIO(stateDir, t.TempDir(), "token", map[string]string{"HIKYO_TRUST_BUNDLE": bundlePath,
		"HIKYO_ORG": "org_1", "HIKYO_PROJECT": "prj_1", "HIKYO_ENV": "env_1"})
	if code := Run(context.Background(), sole, []string{"run", "--", "true"}); code != ExitRefused || !strings.Contains(soleErr.String(), "not valid JSON") {
		t.Fatalf("run with a sole entry: exit=%d stderr=%s", code, soleErr)
	}

	// A relative path could be a file a checkout supplies.
	write(bundle)
	t.Chdir(dir)
	relative, _, _ := composeIO(t.TempDir(), t.TempDir(), "token", map[string]string{"HIKYO_TRUST_BUNDLE": "bundle.json"})
	relativeState, err := NewState(relative.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := provisionFromEnv(relative, relativeState, "ci"); err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("relative path: %v", err)
	}

	// A session left behind by a deleted entry never follows the bundle.
	stale, _, _ := composeIO(t.TempDir(), t.TempDir(), "token", map[string]string{"HIKYO_TRUST_BUNDLE": bundlePath})
	staleState, err := NewState(stale.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := staleState.PutSession(SessionArtifact{Instance: "ci", Origin: "https://h.example", Token: "HUMAN"}); err != nil {
		t.Fatal(err)
	}
	if err := provisionFromEnv(stale, staleState, "ci"); err == nil || !strings.Contains(err.Error(), "stored session") || !strings.Contains(err.Error(), "context create") || strings.Contains(err.Error(), "repeat this command") {
		t.Fatalf("stored session: %v", err)
	}
	if left, err := staleState.Trust().Load(); err != nil || len(left) != 0 {
		t.Fatalf("stored session provisioned %+v %v", left, err)
	}

	// Nor does it through the commands that read the variable themselves.
	if _, err := establish(stale, staleState, "ci", "", "", ""); err == nil || !strings.Contains(err.Error(), "repeat this command with `--trust-file") {
		t.Fatalf("establish beside a session: %v", err)
	}
	if _, err := establish(relative, relativeState, "ci", "", "", ""); err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("establish from a relative path: %v", err)
	}

	// A developer credential is kept by origin, so it blocks under any name.
	held, _, _ := composeIO(t.TempDir(), t.TempDir(), "token", map[string]string{"HIKYO_TRUST_BUNDLE": bundlePath})
	heldState, err := NewState(held.Env)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := crypto.NewArtifact(crypto.ArtifactDeveloperCredential)
	if err != nil {
		t.Fatal(err)
	}
	if err := heldState.PutDeveloperCredential(DeveloperCredentialArtifact{ID: "dvc_1", Origin: "https://h.example:443", Org: "org_1", Project: "prj_1", Environment: "env_1", Token: token, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := provisionFromEnv(held, heldState, "ci"); err == nil || !strings.Contains(err.Error(), "developer credential") {
		t.Fatalf("developer credential: %v", err)
	}

	// The exported bundle is what the store holds and provisions a fresh runner.
	write(bundle)
	if code := Run(context.Background(), ios, []string{"context", "export-trust", "ci"}); code != 0 {
		t.Fatalf("export: %d %s", code, stderr)
	}
	write(stdout.String())
	fresh, _, _ := composeIO(t.TempDir(), t.TempDir(), "token", map[string]string{"HIKYO_TRUST_BUNDLE": bundlePath})
	freshState, err := NewState(fresh.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := provisionFromEnv(fresh, freshState, "ci"); err != nil {
		t.Fatal(err)
	}
	again, err := freshState.Trust().Load()
	if err != nil || again["ci"] != got["ci"] {
		t.Fatalf("round trip %+v %v", again, err)
	}
}

// compose picks a config origin by origin, so an entry only named after that
// origin cannot stand in for the one the token would reach.
func TestComposeSendsOnlyWhereTheBundleSays(t *testing.T) {
	bundlePath := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(bundlePath, []byte(`{"name":"ci","origin":"https://b.example","tls_mode":"system-ca"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ios, _, _ := composeIO(t.TempDir(), t.TempDir(), "token", map[string]string{"HIKYO_TRUST_BUNDLE": bundlePath,
		"HIKYO_ORG": "org_1", "HIKYO_PROJECT": "prj_1", "HIKYO_ENV": "env_1"})
	st, err := NewState(ios.Env)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []TrustEntry{
		{Name: "https://a.example", Origin: "https://b.example", TLSMode: TLSModeSystemCA},
		{Name: "real-a", Origin: "https://a.example", TLSMode: TLSModeSystemCA},
	} {
		if err := st.Trust().Put(e); err != nil {
			t.Fatal(err)
		}
	}
	_, _, _, _, err = resolveMachineConfigTarget(t.Context(), st, ios, commonFlags{operation: "compose", kinds: authAllowsMachineCredential},
		&machineConfig{Name: "hikyo.yaml", Instance: "https://a.example"}, "hikyo.yaml", "compose")
	if err == nil || !strings.Contains(err.Error(), "disagrees") || !strings.Contains(err.Error(), "real-a") {
		t.Fatalf("err = %v", err)
	}
}
