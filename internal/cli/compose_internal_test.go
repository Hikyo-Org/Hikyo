package cli

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/compose"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// The Compose delivery verbs (#63). These exercise the CLI wiring against a
// fake delivery server (httptest) or through the injected Exec/Env seams, so no
// real server, docker, or exec is touched.

func strPtr(s string) *string { return &s }

// deliveryJSON marshals a DeliveryResponse the fake server returns.
func deliveryJSON(t *testing.T, resp apigen.DeliveryResponse) string {
	t.Helper()
	for index := range resp.Keys {
		if resp.Keys[index].Value != nil && resp.Keys[index].SnapshotReceipt == nil {
			resp.Keys[index].SnapshotReceipt = strPtr("server-receipt-" + resp.Keys[index].KeyId)
		}
	}
	b, err := json.Marshal(resp, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// composeIO builds an IO with the given state dir, workdir, token, and captured
// streams. Refuse unexpected child execution so a broken refusal cannot replace
// the test process and silently skip the rest of the suite. Tests that expect
// execution must inject their own Exec capture.
func composeIO(stateDir, workdir, token string, extra map[string]string) (IO, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	get := func(k string) string {
		switch k {
		case "HIKYO_STATE_DIR":
			return stateDir
		case "HIKYO_TOKEN":
			return token
		}
		if extra != nil {
			return extra[k]
		}
		return ""
	}
	return IO{
		Stdout:  &stdout,
		Stderr:  &stderr,
		Env:     Env{Getenv: get},
		Workdir: workdir,
		Exec: func(string, []string, []string) error {
			return errors.New("unexpected child execution: inject IO.Exec to capture the command")
		},
	}, &stdout, &stderr
}

func machineState(t *testing.T, origin string, pins ...string) (*State, string) {
	t.Helper()
	stateDir := t.TempDir()
	st := &State{dir: stateDir}
	pin := ""
	if len(pins) != 0 {
		pin = pins[0]
	}
	if err := st.Trust().Put(TrustEntry{Name: "local", Origin: origin, SPKIPin: pin}); err != nil {
		t.Fatal(err)
	}
	return st, stateDir
}

func closedPinnedMachineState(t *testing.T) (string, string) {
	t.Helper()
	server := httptest.NewTLSServer(http.NotFoundHandler())
	origin, pin := server.URL, SPKIFingerprint(server.Certificate())
	server.Close()
	_, stateDir := machineState(t, origin, pin)
	return origin, stateDir
}

// Current scope-separated slots cannot be opened by the other delivery mode.
// Preserve the explicit context-refusal test against the supported old slot.
func useLegacySnapshotSlot(t *testing.T, stateDir string) {
	t.Helper()
	slots, err := filepath.Glob(filepath.Join(stateDir, "snapshot-*.bin"))
	if err != nil || len(slots) != 1 {
		t.Fatalf("seeded snapshot slots=%d err=%v", len(slots), err)
	}
	if err := os.Rename(slots[0], filepath.Join(stateDir, "snapshot.bin")); err != nil {
		t.Fatal(err)
	}
}

func composeCommonFlags(t *testing.T, operation AuthOperation) commonFlags {
	t.Helper()
	flags, err := commonFlagsForOperation(string(operation))
	if err != nil {
		t.Fatal(err)
	}
	return flags
}

func TestOpenComposeStackNoConfig(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests++
	}))
	defer server.Close()

	st, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	ios, _, _ := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	runFlags := composeCommonFlags(t, "run")
	runFlags.Flags = Flags{Instance: "local", Org: "org_1", Project: "prj_1", Env: "env_1"}
	stack, err := openComposeStack(t.Context(), st, ios, runFlags, composeStackOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if stack.cfg != nil || stack.stateDir != "" || stack.runtimeDir != "" {
		t.Fatalf("configless stack has cfg=%v stateDir=%q runtimeDir=%q", stack.cfg, stack.stateDir, stack.runtimeDir)
	}
	binding, err := stack.newSnapshotBinding([]string{runGenerationKey})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(binding, crypto.SnapshotBinding{}) {
		t.Fatalf("configless stack created snapshot binding: %+v", binding)
	}
	if err := stack.flushOffline(t.Context(), ios); err != nil {
		t.Fatal(err)
	}
	if requests != 0 {
		t.Fatalf("configless stack made %d requests, want none", requests)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "compose")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configless stack created compose state: %v", err)
	}
}

func TestOpenComposeStackRuntimeDirUnresolved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runtime-dir refusal requires a non-root process")
	}
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()

	projectDir := t.TempDir()
	content := "version: 1\ninstance: " + server.URL + "\norg: org_1\nproject: prj_1\nenvironment: env_1\nslug: acme\ntargets:\n  api:\n    keys: [key_1]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(projectDir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	st, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	ios, _, _ := composeIO(stateDir, projectDir, "wl_token", map[string]string{"HIKYO_COMPOSE_DOCKER": "/usr/bin/false"})
	doctorFlags := composeCommonFlags(t, "compose doctor")
	stack, err := openComposeStack(t.Context(), st, ios, doctorFlags, composeStackOptions{requireConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if stack.runtimeErr == nil || stack.runtimeDir != "" {
		t.Fatalf("runtimeDir=%q runtimeErr=%v, want unresolved runtime carried", stack.runtimeDir, stack.runtimeErr)
	}
	findings, err := composeDoctorGather(t.Context(), ios, st, doctorFlags, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(findings, "runtime_dir_unresolved") {
		t.Fatalf("doctor findings = %+v, want runtime_dir_unresolved", findings)
	}
	_, _, err = composeRenderCore(t.Context(), ios, st, composeCommonFlags(t, "compose render"), "", false)
	if err == nil || !strings.Contains(err.Error(), "no runtime directory") {
		t.Fatalf("render err=%v, want unresolved runtime refusal", err)
	}
}

// An unreachable server during the flush must not hide the local checks: doctor
// reports server_unreachable as a warning and still runs them.
func TestComposeDoctorRunsLocalChecksWhenTheServerIsUnreachable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runtime-dir refusal requires a non-root process")
	}
	server := httptest.NewTLSServer(http.NotFoundHandler())
	st, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	origin := server.URL
	server.Close() // refuse every connection

	projectDir := t.TempDir()
	content := "version: 1\ninstance: " + origin + "\norg: org_1\nproject: prj_1\nenvironment: env_1\nslug: acme\ntargets:\n  api:\n    keys: [key_1]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(projectDir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ios, _, _ := composeIO(stateDir, projectDir, "wl_token", map[string]string{"HIKYO_COMPOSE_DOCKER": "/usr/bin/false"})
	flags := composeCommonFlags(t, "compose doctor")
	stack, err := openComposeStack(t.Context(), st, ios, flags, composeStackOptions{requireConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	// A pending record makes the flush reach for the network.
	if err := compose.Append(stack.stateDir, []compose.OfflineRecord{{
		RecordID: "rec_0", KeyID: "key_1", KeyName: "TOKEN", Classification: "config", CredentialID: "cred_1",
		OccurredAt: time.Now().Add(-time.Minute).Format(time.RFC3339Nano), ServedFrom: time.Now().Add(-time.Hour).Format(time.RFC3339Nano),
		Generation: "v1-00000000000000000000000000000000", SnapshotReceipt: "receipt",
	}}); err != nil {
		t.Fatal(err)
	}
	findings, err := composeDoctorGather(t.Context(), ios, st, flags, "", true)
	if err != nil {
		t.Fatalf("an unreachable server aborted doctor: %v", err)
	}
	var unreachable *compose.Finding
	for i := range findings {
		if findings[i].Code == "server_unreachable" {
			unreachable = &findings[i]
		}
	}
	if unreachable == nil || unreachable.Severity != compose.SeverityWarn {
		t.Fatalf("findings = %+v, want a server_unreachable warning", findings)
	}
	if !hasCode(findings, "docker_missing") && !hasCode(findings, "docker_config_failed") {
		t.Fatalf("local docker checks did not run: %+v", findings)
	}
	// The local never_rendered check still runs offline (nothing was rendered).
	if !hasCode(findings, "never_rendered") {
		t.Fatalf("never_rendered skipped offline: %+v", findings)
	}
}

// With no pending records the flush makes no call, but an unreachable server is
// still a warning, not an error, so the exit does not depend on pending state.
func TestComposeDoctorUnreachableServerWithoutPendingRecordsIsAWarning(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runtime-dir refusal requires a non-root process")
	}
	server := httptest.NewTLSServer(http.NotFoundHandler())
	st, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	origin := server.URL
	server.Close()
	projectDir := t.TempDir()
	content := "version: 1\ninstance: " + origin + "\norg: org_1\nproject: prj_1\nenvironment: env_1\nslug: acme\ntargets:\n  api:\n    keys: [key_1]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(projectDir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ios, _, _ := composeIO(stateDir, projectDir, "wl_token", map[string]string{"HIKYO_COMPOSE_DOCKER": "/usr/bin/false"})
	findings, err := composeDoctorGather(t.Context(), ios, st, composeCommonFlags(t, "compose doctor"), "", true)
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(findings, "catalogue_unavailable") || !hasCode(findings, "server_unreachable") {
		t.Fatalf("findings = %+v", findings)
	}
	for _, f := range findings {
		if f.Code == "server_unreachable" && f.Severity != compose.SeverityWarn {
			t.Fatalf("server_unreachable must warn: %+v", f)
		}
	}
}

func TestTmpfsUnverifiableFindingIsPerPlatform(t *testing.T) {
	if got := tmpfsUnverifiableFinding("linux"); len(got) != 0 {
		t.Fatalf("linux can verify tmpfs: %+v", got)
	}
	for _, goos := range []string{"darwin", "windows", "freebsd"} {
		got := tmpfsUnverifiableFinding(goos)
		if len(got) != 1 || got[0].Severity != compose.SeverityWarn || !strings.Contains(got[0].Message, "tmpfs not verifiable on this platform") {
			t.Fatalf("%s: %+v", goos, got)
		}
	}
}

func TestRunRefusesWithoutMachineCredential(t *testing.T) {
	// A stored human session exists; run must not use it.
	stateDir := t.TempDir()
	st := &State{dir: stateDir}
	if err := st.Trust().Put(TrustEntry{Name: "local", Origin: "https://hikyo.example", SPKIPin: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSession(SessionArtifact{Instance: "local", Origin: "https://hikyo.example", Token: "human-session", Principal: "usr_1"}); err != nil {
		t.Fatal(err)
	}
	ios, _, stderr := composeIO(stateDir, t.TempDir(), "", nil)
	code := Run(t.Context(), ios, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "true"})
	if code != ExitAuth {
		t.Fatalf("exit=%d, want ExitAuth; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "accepts only a machine credential") {
		t.Fatalf("message did not name the machine-only refusal: %s", stderr)
	}
	if !strings.Contains(stderr.String(), "hikyo dev session --instance local --org org_1 --project prj_1 --env env_1") {
		t.Fatalf("run refusal does not name the developer-credential mint command: %s", stderr)
	}
}

func TestRunAllOrNothingRefusal(t *testing.T) {
	server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/delivery") {
			_, _ = w.Write([]byte(deliveryJSON(t, deliveryResp([]apigen.DeliveredKey{
				{KeyId: "key_s", Name: "DB_PASSWORD", Classification: apigen.KeyClassificationSecret, Presence: apigen.DeliveredKeyPresenceSet, Value: nil},
			}))))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	ios, _, stderr := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	code := Run(t.Context(), ios, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "true"})
	if code != ExitRefused {
		t.Fatalf("exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "DB_PASSWORD") || !strings.Contains(stderr.String(), "opt-in") {
		t.Fatalf("all-or-nothing message wrong: %s", stderr)
	}
}

func TestRunLoaderControlRefusal(t *testing.T) {
	server := deliveryServer(t, deliveryResp([]apigen.DeliveredKey{
		{KeyId: "key_p", Name: "LD_PRELOAD", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("/evil.so")},
	}))
	defer server.Close()

	st, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	ios, _, stderr := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	code := Run(t.Context(), ios, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "true"})
	if code != ExitRefused {
		t.Fatalf("exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "LD_PRELOAD") || !strings.Contains(stderr.String(), "acknowledge_loader_control") {
		t.Fatalf("loader-control message wrong: %s", stderr)
	}
	_ = st
}

func TestRunMergeCollisionAndAllowOverride(t *testing.T) {
	// HIKYO_* is stripped before merging, so use a child application variable
	// to exercise an actual collision with the inherited environment.
	const key = "APP_TEST_COLLIDE"
	t.Setenv(key, "inherited")
	server := deliveryServer(t, deliveryResp([]apigen.DeliveredKey{
		{KeyId: "key_c", Name: key, Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("fetched")},
	}))
	defer server.Close()

	st, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))

	// Without --allow-override: hard refusal.
	ios, _, stderr := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	code := Run(t.Context(), ios, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "true"})
	if code != ExitRefused {
		t.Fatalf("collision without override exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), key) || !strings.Contains(stderr.String(), "--allow-override") {
		t.Fatalf("collision message must name key and --allow-override: %s", stderr)
	}

	// With --allow-override: fetched wins, exec proceeds (captured via seam).
	ios2, _, stderr2 := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	var gotEnv []string
	ios2.Exec = func(_ string, _, env []string) error { gotEnv = env; return nil }
	code = Run(t.Context(), ios2, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--allow-override", key, "--", "true"})
	if code != ExitOK {
		t.Fatalf("allow-override exit=%d, want ExitOK; stderr=%s", code, stderr2)
	}
	if !slices.Contains(gotEnv, key+"=fetched") {
		t.Fatalf("fetched value did not win: %v", envFilter(gotEnv, key))
	}
	_ = st
}

func TestRunExecNotFoundAndNotExecutable(t *testing.T) {
	server := deliveryServer(t, deliveryResp(nil))
	defer server.Close()
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))

	// 127: command not found.
	ios, _, stderr := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	code := Run(t.Context(), ios, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "hikyo-nope-xyzzy-cmd"})
	if code != ExitCommandNotFound {
		t.Fatalf("missing command exit=%d, want 127; stderr=%s", code, stderr)
	}

	// 126: found but Exec fails.
	ios2, _, stderr2 := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	ios2.Exec = func(_ string, _, _ []string) error { return os.ErrPermission }
	code = Run(t.Context(), ios2, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "sh"})
	if code != ExitCommandNotExecutable {
		t.Fatalf("non-executable exit=%d, want 126; stderr=%s", code, stderr2)
	}
}

func TestRunConfigResolveDisagreement(t *testing.T) {
	dir := t.TempDir()
	writeComposeConfig(t, dir, "https://hikyo.example", "org_cfg", "prj_1", "env_1", "", "")
	stateDir := t.TempDir()
	st := &State{dir: stateDir}
	if err := st.Trust().Put(TrustEntry{Name: "local", Origin: "https://hikyo.example", SPKIPin: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}); err != nil {
		t.Fatal(err)
	}
	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	// Flag says org_flag; config says org_cfg → disagreement, exit usage.
	code := Run(t.Context(), ios, []string{"run", "--org", "org_flag", "--", "true"})
	if code != ExitUsage {
		t.Fatalf("disagreement exit=%d, want ExitUsage; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "org_flag") || !strings.Contains(stderr.String(), "org_cfg") {
		t.Fatalf("message must name both sources: %s", stderr)
	}
	_ = st
}

func TestResolveMachineTargetRejectsSparseConfigBeforeTrustLookup(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  compose.Config
		want string
	}{
		{
			name: "project without org",
			cfg:  compose.Config{Instance: "https://untrusted.example", Project: "project_one", Environment: "env_one"},
			want: "project",
		},
		{
			name: "environment without project",
			cfg:  compose.Config{Instance: "https://untrusted.example", Org: "org_one", Environment: "env_one"},
			want: "environment",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			ios, _, _ := composeIO(stateDir, t.TempDir(), "", nil)
			st := &State{dir: stateDir}
			_, _, _, _, err := resolveMachineTarget(t.Context(), st, ios, commonFlags{}, &tc.cfg, "hikyo-compose.yaml", "compose")
			if err == nil {
				t.Fatal("sparse config was accepted")
			}
			var cliErr *Error
			if !errors.As(err, &cliErr) || cliErr.Code != ExitUsage {
				t.Fatalf("error = %v, want ExitUsage", err)
			}
			if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "trust store") {
				t.Fatalf("config was not rejected before trust lookup: %v", err)
			}
		})
	}
}

func TestRunArgMaxRefusal(t *testing.T) {
	// A single fetched value larger than the whole exec budget forces the
	// preflight to refuse before any exec.
	// Larger than the clamped ARG_MAX budget (≤ 6 MiB) on any platform, yet
	// under the client's 8 MiB response cap.
	huge := strings.Repeat("x", 7*1024*1024)
	server := deliveryServer(t, deliveryResp([]apigen.DeliveredKey{
		{KeyId: "key_big", Name: "BIG", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr(huge)},
	}))
	defer server.Close()
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	ios, _, stderr := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	ios.Exec = func(_ string, _, _ []string) error {
		t.Fatal("exec must not be reached past an ARG_MAX refusal")
		return nil
	}
	code := Run(t.Context(), ios, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "true"})
	if code != ExitRefused {
		t.Fatalf("ARG_MAX exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "over the") || !strings.Contains(stderr.String(), "budget") {
		t.Fatalf("ARG_MAX message wrong: %s", stderr)
	}
}

func TestComposeRenderCursorEligibility(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	var fetchCount int
	server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/delivery") {
			http.NotFound(w, r)
			return
		}
		fetchCount++
		if r.URL.Query().Get("cursor") == "v1:c1" {
			_, _ = w.Write([]byte(deliveryJSON(t, apigen.DeliveryResponse{
				ChangeToken: "v1:t1", CredentialId: "cred_1", Current: true, Cursor: "v1:c1",
				IssuedAt: time.Now().UTC(), SnapshotExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
				SchemaRevision: 1, Keys: []apigen.DeliveredKey{},
			})))
			return
		}
		_, _ = w.Write([]byte(deliveryJSON(t, apigen.DeliveryResponse{
			ChangeToken: "v1:t1", CredentialId: "cred_1", Current: false, Cursor: "v1:c1",
			IssuedAt: time.Now().UTC(), SnapshotExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
			SchemaRevision: 1,
			Keys: []apigen.DeliveredKey{
				{KeyId: "key_1", Name: "DATABASE_URL", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("postgres://x")},
			},
		})))
	}))
	defer server.Close()

	dir := t.TempDir()
	writeComposeConfig(t, dir, server.URL, "org_1", "prj_1", "env_1", runtimeDir, "acme")
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))

	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	if code := Run(t.Context(), ios, []string{"compose", "render"}); code != ExitOK {
		t.Fatalf("first render exit=%d; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "rendered api generation v1-") {
		t.Fatalf("first render did not report a generation: %s", stderr)
	}

	ios2, _, stderr2 := composeIO(stateDir, dir, "wl_token", nil)
	if code := Run(t.Context(), ios2, []string{"compose", "render"}); code != ExitOK {
		t.Fatalf("second render exit=%d; stderr=%s", code, stderr2)
	}
	if !strings.Contains(stderr2.String(), "up to date (generation v1-") {
		t.Fatalf("second render did not present the cursor: %s", stderr2)
	}
	if fetchCount != 2 {
		t.Fatalf("fetchCount=%d, want 2", fetchCount)
	}
}

func TestRunStaleLineOnOfflineServe(t *testing.T) {
	// Save a snapshot + offline meta, then point the fetch at a closed server so
	// the offline path serves and prints the stale line.
	origin, stateDir := closedPinnedMachineState(t)
	dir := t.TempDir()
	writeComposeConfigOffline(t, dir, origin, "org_1", "prj_1", "env_1", "acme")

	// Pre-seed the snapshot for slug "acme".
	slug := "acme"
	sd := filepath.Join(stateDir, "compose", slug)
	seedRunSnapshot(t, sd, origin, "wl_token")

	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	var captured []string
	ios.Exec = func(_ string, _, env []string) error { captured = env; return nil }
	code := Run(t.Context(), ios, []string{"run", "--", "true"})
	if code != ExitOK {
		t.Fatalf("offline run exit=%d; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "serving stale from ") || !strings.Contains(stderr.String(), "generation v1-") {
		t.Fatalf("stale line missing/wrong: %s", stderr)
	}
	if !slices.Contains(captured, "DATABASE_URL=postgres://cached") {
		t.Fatalf("offline value not delivered to child env: %v", captured)
	}
	records, _, err := compose.Pending(sd)
	if err != nil || len(records) != 1 || records[0].SnapshotReceipt != "server-receipt" {
		t.Fatalf("offline run dropped receipt: records=%+v err=%v", records, err)
	}
}

// Only a run without a config declines receipts: with one it saves a snapshot,
// and SaveSnapshot refuses a row without its receipt.
func TestRunDeclinesReceiptsOnlyWithoutASnapshot(t *testing.T) {
	for _, withConfig := range []bool{false, true} {
		t.Run(fmt.Sprintf("config=%t", withConfig), func(t *testing.T) {
			var omit []string
			server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				omit = append(omit, r.URL.Query().Get("omit_snapshot_receipts"))
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(deliveryJSON(t, deliveryResp([]apigen.DeliveredKey{
					{KeyId: "key_1", Name: "APP_URL", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("x")},
				}))))
			}))
			defer server.Close()
			_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
			dir, args, want := t.TempDir(), []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "true"}, "true"
			if withConfig {
				writeComposeConfigOffline(t, dir, server.URL, "org_1", "prj_1", "env_1", "acme")
				args, want = []string{"run", "--", "true"}, ""
			}
			ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
			ios.Exec = func(string, []string, []string) error { return nil }
			if code := Run(t.Context(), ios, args); code != ExitOK {
				t.Fatalf("exit=%d; stderr=%s", code, stderr)
			}
			if !slices.Equal(omit, []string{want}) {
				t.Fatalf("omit_snapshot_receipts = %q, want one fetch with %q", omit, want)
			}
		})
	}
}

func TestDeliveryReceiptsSurviveSnapshotAndReconciliationAdapters(t *testing.T) {
	rows := deliveredRows([]apigen.DeliveredKey{
		{KeyId: "key_valued", Name: "TOKEN", Classification: apigen.KeyClassificationSecret, Value: strPtr("value"), SnapshotReceipt: strPtr("authenticated-receipt")},
		{KeyId: "key_presence", Name: "PRESENCE", Classification: apigen.KeyClassificationSecret},
	})
	if len(rows) != 1 || rows[0].Receipt != "authenticated-receipt" {
		t.Fatalf("delivered receipt lost: %+v", rows)
	}
	records := toAPIRecords([]compose.OfflineRecord{{SnapshotReceipt: rows[0].Receipt}})
	if len(records) != 1 || records[0].SnapshotReceipt != "authenticated-receipt" {
		t.Fatalf("reconciliation receipt lost: %+v", records)
	}
}

func TestRunOfflineExpiredRefused(t *testing.T) {
	origin, stateDir := closedPinnedMachineState(t)
	dir := t.TempDir()
	writeComposeConfigOffline(t, dir, origin, "org_1", "prj_1", "env_1", "acme")
	seedRunSnapshot(t, filepath.Join(stateDir, "compose", "acme"), origin, "wl_token")

	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	// The snapshot was issued ~1h ago; advance the clock past the 7 d maximum.
	ios.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	ios.Exec = func(_ string, _, _ []string) error { t.Fatal("exec must not run past an expired snapshot"); return nil }
	code := Run(t.Context(), ios, []string{"run", "--", "true"})
	if code != ExitRefused {
		t.Fatalf("expired offline run exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "maximum stale age") {
		t.Fatalf("expiry refusal message wrong: %s", stderr)
	}
}

// TestRunOfflineRefusesRotatedToken: a snapshot saved under token A is refused
// offline when token B is presented, BY NAME on the credential coordinate — the
// binding is the LOCAL fingerprint of the presented token in the AEAD-
// authenticated header, so a rotated credential cannot serve the old snapshot
// even fully offline, with nothing mutable on disk supplying the expectation
// (R1-3). No `server-credential` record exists to rewrite.
func TestRunOfflineRefusesRotatedToken(t *testing.T) {
	origin, stateDir := closedPinnedMachineState(t)
	dir := t.TempDir()
	writeComposeConfigOffline(t, dir, origin, "org_1", "prj_1", "env_1", "acme")
	// Snapshot bound to token A.
	seedRunSnapshot(t, filepath.Join(stateDir, "compose", "acme"), origin, "token-A")
	useLegacySnapshotSlot(t, filepath.Join(stateDir, "compose", "acme"))

	// Present token B offline.
	ios, _, stderr := composeIO(stateDir, dir, "token-B", nil)
	ios.Exec = func(_ string, _, _ []string) error {
		t.Fatal("exec must not run off a snapshot bound to a different token")
		return nil
	}
	code := Run(t.Context(), ios, []string{"run", "--", "true"})
	if code != ExitRefused {
		t.Fatalf("rotated-token offline run exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "different context") || !strings.Contains(stderr.String(), "credential") {
		t.Fatalf("refusal did not name the credential binding: %s", stderr)
	}
}

// TestComposeRenderOfflineRefusesMissingKey: after LoadSnapshot the offline path
// verifies per-target membership — every configured target key id must be
// present in the sealed payload rows. A configured key absent from the snapshot
// is refused BY ID (R1-3, the render-target set check at key granularity).
func TestComposeRenderOfflineRefusesMissingKey(t *testing.T) {
	origin, stateDir := closedPinnedMachineState(t)
	dir := t.TempDir()
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	// The config target declares key_1 AND key_absent; the seeded snapshot only
	// carries key_1.
	content := "version: 1\ninstance: " + origin + "\norg: org_1\nproject: prj_1\nenvironment: env_1\n" +
		"slug: acme\nruntime_dir: " + runtimeDir + "\nsnapshot:\n  offline_serve: true\n" +
		"targets:\n  api:\n    keys: [key_1, key_absent]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(dir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	seedRenderSnapshot(t, filepath.Join(stateDir, "compose", "acme"), origin, "wl_token", "api",
		[]compose.SnapshotRow{{Receipt: "server-receipt", Name: "DATABASE_URL", KeyID: "key_1", Classification: "config", Value: "postgres://cached"}})

	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	code := Run(t.Context(), ios, []string{"compose", "render"})
	if code != ExitRefused {
		t.Fatalf("offline render missing key exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "key_absent") || !strings.Contains(stderr.String(), "not present in the last snapshot") {
		t.Fatalf("refusal did not name the missing key id: %s", stderr)
	}
}

func TestRunOfflineNotEnabledRefused(t *testing.T) {
	origin, stateDir := closedPinnedMachineState(t)
	dir := t.TempDir()
	// offline_serve defaults false.
	writeComposeConfig(t, dir, origin, "org_1", "prj_1", "env_1", "", "acme")
	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	code := Run(t.Context(), ios, []string{"run", "--", "true"})
	if code != ExitUnavailable {
		t.Fatalf("closed-server run exit=%d, want ExitUnavailable; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "offline serve is not enabled") {
		t.Fatalf("not-enabled message wrong: %s", stderr)
	}
}

// TestRunStripsHikyoNamespaceFromChildEnv proves Hikyo control-plane variables
// in the REAL process environment never reach the child. It uses a
// real os.Setenv (t.Setenv), not the injected Env getter, because sanitizedEnviron
// reads the process environment the child would inherit.
func TestRunStripsHikyoNamespaceFromChildEnv(t *testing.T) {
	t.Setenv("HIKYO_TOKEN", "super-secret-workload-token")
	t.Setenv("HIKYO_ROOT_KEY", "root-key")
	t.Setenv("HIKYO_DB", "postgres://user:password@db/hikyo")
	t.Setenv("Hikyo_Token", "mixed-case-token")
	t.Setenv("WORKLOAD_MARKER", "kept")
	server := deliveryServer(t, deliveryResp([]apigen.DeliveredKey{
		{KeyId: "key_c", Name: "APP_CONFIG", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("v")},
	}))
	defer server.Close()
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	ios, _, stderr := composeIO(stateDir, t.TempDir(), "super-secret-workload-token", nil)
	var gotEnv []string
	ios.Exec = func(_ string, _, env []string) error { gotEnv = env; return nil }
	code := Run(t.Context(), ios, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "true"})
	if code != ExitOK {
		t.Fatalf("exit=%d; stderr=%s", code, stderr)
	}
	for _, e := range gotEnv {
		name, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(strings.ToUpper(name), "HIKYO_") {
			t.Fatalf("Hikyo control variable leaked into the child environment: %q", e)
		}
	}
	if !slices.Contains(gotEnv, "WORKLOAD_MARKER=kept") {
		t.Fatalf("a non-Hikyo env var was dropped: %v", envFilter(gotEnv, "WORKLOAD_MARKER"))
	}
	if !slices.Contains(gotEnv, "APP_CONFIG=v") {
		t.Fatalf("delivered value missing from child env: %v", envFilter(gotEnv, "APP_CONFIG"))
	}
}

// TestRunNonExecutableIs126 puts a real non-executable file on PATH and asserts
// the found-but-not-executable classification (126), which exec.LookPath alone
// does not report for a bare name (finding 13).
func TestRunNonExecutableIs126(t *testing.T) {
	server := deliveryServer(t, deliveryResp(nil))
	defer server.Close()
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))

	binDir := t.TempDir()
	prog := filepath.Join(binDir, "hikyo-nox-prog")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o644); err != nil { // no +x
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ios, _, stderr := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	ios.Exec = func(_ string, _, _ []string) error { t.Fatal("exec must not run a non-executable"); return nil }
	code := Run(t.Context(), ios, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "hikyo-nox-prog"})
	if code != ExitCommandNotExecutable {
		t.Fatalf("non-executable exit=%d, want 126; stderr=%s", code, stderr)
	}
}

// TestRunRefusesRelativePathEntry: a command that resolves ONLY through a
// relative PATH entry (`.`) yields exec.ErrDot; resolveChildCommand treats it as
// NOT FOUND (127) naming the relative entry and never executes the cwd-controlled
// script (NEW-1).
func TestRunRefusesRelativePathEntry(t *testing.T) {
	server := deliveryServer(t, deliveryResp(nil))
	defer server.Close()
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))

	cwd := t.TempDir()
	prog := filepath.Join(cwd, "cwd-prog")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o755); err != nil { // executable, in cwd
		t.Fatal(err)
	}
	t.Chdir(cwd)
	t.Setenv("PATH", ".") // only a relative entry resolves the command

	ios, _, stderr := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	ios.Exec = func(_ string, _, _ []string) error {
		t.Fatal("exec must not run a command resolved via a relative PATH entry")
		return nil
	}
	code := Run(t.Context(), ios, []string{"run", "--instance", "local", "--org", "org_1", "--project", "prj_1", "--env", "env_1", "--", "cwd-prog"})
	if code != ExitCommandNotFound {
		t.Fatalf("relative-PATH command exit=%d, want 127; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "relative PATH entry") {
		t.Fatalf("refusal did not name the relative PATH entry: %s", stderr)
	}
}

// TestComposeRenderCursorRebindsOnCredentialChange: rendering with token A then
// token B must NOT present the cursor — the cursor binds to a local fingerprint
// of the presented token, so a different token forces a full fetch (finding 8).
func TestComposeRenderCursorRebindsOnCredentialChange(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/delivery") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("cursor") == "v1:c1" {
			_, _ = w.Write([]byte(deliveryJSON(t, apigen.DeliveryResponse{
				ChangeToken: "v1:t1", CredentialId: "cred_1", Current: true, Cursor: "v1:c1",
				IssuedAt: time.Now().UTC(), SnapshotExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
				SchemaRevision: 1, Keys: []apigen.DeliveredKey{},
			})))
			return
		}
		_, _ = w.Write([]byte(deliveryJSON(t, apigen.DeliveryResponse{
			ChangeToken: "v1:t1", CredentialId: "cred_1", Current: false, Cursor: "v1:c1",
			IssuedAt: time.Now().UTC(), SnapshotExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
			SchemaRevision: 1,
			Keys: []apigen.DeliveredKey{
				{KeyId: "key_1", Name: "DATABASE_URL", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("postgres://x")},
			},
		})))
	}))
	defer server.Close()

	dir := t.TempDir()
	writeComposeConfig(t, dir, server.URL, "org_1", "prj_1", "env_1", runtimeDir, "acme")
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))

	// Token A: full fetch → render.
	iosA, _, stderrA := composeIO(stateDir, dir, "token-A", nil)
	if code := Run(t.Context(), iosA, []string{"compose", "render"}); code != ExitOK {
		t.Fatalf("render A exit=%d; stderr=%s", code, stderrA)
	}
	// Token B: the cursor fingerprint differs → no cursor presented → full fetch,
	// NOT "up to date".
	iosB, _, stderrB := composeIO(stateDir, dir, "token-B", nil)
	if code := Run(t.Context(), iosB, []string{"compose", "render"}); code != ExitOK {
		t.Fatalf("render B exit=%d; stderr=%s", code, stderrB)
	}
	if strings.Contains(stderrB.String(), "up to date") {
		t.Fatalf("cursor was presented after a credential change: %s", stderrB)
	}
}

// TestOfflineSnapshotModeBinding proves a run snapshot cannot be served for a
// render (and the context refusal is by name) — the snapshot's TargetNames bind
// its delivery mode (finding 3).
func TestOfflineSnapshotModeBinding(t *testing.T) {
	origin, stateDir := closedPinnedMachineState(t)
	dir := t.TempDir()
	// Explicit runtime_dir so render does not stop at runtime resolution / the
	// default-tmpfs gate before it reaches the snapshot's context check.
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	content := "version: 1\ninstance: " + origin + "\norg: org_1\nproject: prj_1\nenvironment: env_1\n" +
		"slug: acme\nruntime_dir: " + runtimeDir + "\nsnapshot:\n  offline_serve: true\n" +
		"targets:\n  api:\n    keys: [key_1]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(dir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// Seed a RUN snapshot (TargetNames ["__run__"]) at the render slug.
	seedRunSnapshot(t, filepath.Join(stateDir, "compose", "acme"), origin, "wl_token")
	useLegacySnapshotSlot(t, filepath.Join(stateDir, "compose", "acme"))

	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	code := Run(t.Context(), ios, []string{"compose", "render"})
	if code != ExitRefused {
		t.Fatalf("render off a run snapshot exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "different context") {
		t.Fatalf("mode-mismatch refusal not surfaced by name: %s", stderr)
	}
}

// TestComposeRenderConfigOnlyMixedTarget: under --config-only a target that
// declares both a config and a secret key renders from the config alone — the
// server omits the secret entirely, and its absence is a SKIP, not a refusal
// (finding 7).
func TestComposeRenderConfigOnlyMixedTarget(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/delivery") {
			http.NotFound(w, r)
			return
		}
		// config-only projection: the config key carries a value, and an unset
		// config key carries no value. The configured secret key_sec is OMITTED
		// ENTIRELY by the server under config-only (#64's locked rule), so it is
		// simply absent from the delivery — the target must SKIP it, not refuse.
		_, _ = w.Write([]byte(deliveryJSON(t, apigen.DeliveryResponse{
			ChangeToken: "v1:t1", CredentialId: "cred_1", Current: false, Cursor: "v1:c1",
			IssuedAt: time.Now().UTC(), SnapshotExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
			SchemaRevision: 1,
			Keys: []apigen.DeliveredKey{
				{KeyId: "key_cfg", Name: "DATABASE_URL", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("postgres://x")},
				// A delivered config key with NO value (genuinely unset): must never
				// be emitted as OPTIONAL= (finding 7).
				{KeyId: "key_opt", Name: "OPTIONAL", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceOptional, Value: nil},
			},
		})))
	}))
	defer server.Close()

	dir := t.TempDir()
	content := "version: 1\ninstance: " + server.URL + "\norg: org_1\nproject: prj_1\nenvironment: env_1\n" +
		"slug: acme\nruntime_dir: " + runtimeDir + "\n" +
		"targets:\n  api:\n    keys: [key_cfg, key_opt, key_sec]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(dir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	code := Run(t.Context(), ios, []string{"compose", "render", "--config-only"})
	if code != ExitOK {
		t.Fatalf("config-only mixed render exit=%d, want ExitOK; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "rendered api generation v1-") {
		t.Fatalf("config-only render did not render the target: %s", stderr)
	}
	// The rendered env holds the config value and NOT an empty secret line.
	var envBody string
	_ = filepath.WalkDir(runtimeDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, "api.env") {
			b, _ := os.ReadFile(p)
			envBody = string(b)
		}
		return nil
	})
	if !strings.Contains(envBody, "DATABASE_URL=") {
		t.Fatalf("config value not rendered: %q", envBody)
	}
	if strings.Contains(envBody, "DB_PASSWORD") || strings.Contains(envBody, "key_sec") || strings.Contains(envBody, "=\n\n") {
		t.Fatalf("a presence-only secret produced an env entry: %q", envBody)
	}
	if strings.Contains(envBody, "OPTIONAL") {
		t.Fatalf("an unset delivered value was emitted as NAME=: %q", envBody)
	}
}

// TestComposeRenderConfigOnlySkipsUndeliveredKey: under --config-only a
// configured key id the server does not deliver AT ALL is a SKIP, not a refusal.
// #64's config-only projection omits secrets ENTIRELY — from the delivery and
// from the manifest — so a projected-out secret is indistinguishable from a
// deleted config id; the render proceeds and `compose doctor`'s drift checks are
// the compensating control. (The full-projection undelivered-id refusal is
// covered separately.)
func TestComposeRenderConfigOnlySkipsUndeliveredKey(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/delivery") {
			http.NotFound(w, r)
			return
		}
		// key_gone is configured but not delivered at all (omitted secret or
		// deleted config — the client cannot tell, and under config-only skips).
		_, _ = w.Write([]byte(deliveryJSON(t, apigen.DeliveryResponse{
			ChangeToken: "v1:t1", CredentialId: "cred_1", Current: false, Cursor: "v1:c1",
			IssuedAt: time.Now().UTC(), SnapshotExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
			SchemaRevision: 1,
			Keys: []apigen.DeliveredKey{
				{KeyId: "key_cfg", Name: "DATABASE_URL", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("postgres://x")},
			},
		})))
	}))
	defer server.Close()

	dir := t.TempDir()
	content := "version: 1\ninstance: " + server.URL + "\norg: org_1\nproject: prj_1\nenvironment: env_1\n" +
		"slug: acme\nruntime_dir: " + runtimeDir + "\n" +
		"targets:\n  api:\n    keys: [key_cfg, key_gone]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(dir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	code := Run(t.Context(), ios, []string{"compose", "render", "--config-only"})
	if code != ExitOK {
		t.Fatalf("undelivered key id under config-only exit=%d, want ExitOK (skip); stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "rendered api generation v1-") {
		t.Fatalf("config-only render did not render the surviving config key: %s", stderr)
	}
	// The rendered env holds the config value and nothing for the skipped id.
	var envBody string
	_ = filepath.WalkDir(runtimeDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, "api.env") {
			b, _ := os.ReadFile(p)
			envBody = string(b)
		}
		return nil
	})
	if !strings.Contains(envBody, "DATABASE_URL=") {
		t.Fatalf("config value not rendered: %q", envBody)
	}
	if strings.Contains(envBody, "key_gone") {
		t.Fatalf("an undelivered key produced an env entry: %q", envBody)
	}
}

// TestComposeRenderFlushesBeforeFetch asserts the reconciliation POST precedes
// every GET on a render (finding 9): the fake server records method+path order.
func TestComposeRenderFlushesBeforeFetch(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	var order []string
	server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		order = append(order, r.Method+" "+r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/offline-records"):
			_, _ = w.Write([]byte(`{"accepted":1,"duplicates":0}`))
		case strings.HasSuffix(r.URL.Path, "/delivery"):
			_, _ = w.Write([]byte(deliveryJSON(t, deliveryResp([]apigen.DeliveredKey{
				{KeyId: "key_1", Name: "DATABASE_URL", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("postgres://x")},
			}))))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	writeComposeConfig(t, dir, server.URL, "org_1", "prj_1", "env_1", runtimeDir, "acme")
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))

	// Seed a pending offline record under the stack's state dir.
	sd := filepath.Join(stateDir, "compose", "acme")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	rid, err := compose.NewRecordID()
	if err != nil {
		t.Fatal(err)
	}
	if err := compose.Append(sd, []compose.OfflineRecord{{
		RecordID: rid, KeyID: "key_1", KeyName: "DATABASE_URL", Classification: "config",
		OccurredAt: "2026-08-19T10:00:00Z", CredentialID: "cred_1",
		Generation: "v1-00000000000000000000000000000000", ServedFrom: "2026-08-19T10:00:00Z",
		SnapshotReceipt: "server-receipt-key_1",
	}}); err != nil {
		t.Fatal(err)
	}

	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	if code := Run(t.Context(), ios, []string{"compose", "render"}); code != ExitOK {
		t.Fatalf("render exit=%d; stderr=%s", code, stderr)
	}
	if len(order) < 2 {
		t.Fatalf("expected at least a POST and a GET, got %v", order)
	}
	if !strings.HasPrefix(order[0], "POST ") || !strings.Contains(order[0], "/offline-records") {
		t.Fatalf("reconciliation POST did not precede the fetch: %v", order)
	}
	// No GET may appear before the reconciliation POST.
	for _, req := range order {
		if strings.HasPrefix(req, "GET ") {
			t.Fatalf("a GET preceded the reconciliation POST: %v", order)
		}
		if strings.Contains(req, "/offline-records") {
			break
		}
	}
}

// TestComposeRenderIdenticalContentDistinctStamps: two targets that render
// byte-identical content get DISTINCT stamps and DISTINCT generation dirs — the
// stamp binds the target name (finding 5).
func TestComposeRenderIdenticalContentDistinctStamps(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	server := deliveryServer(t, deliveryResp([]apigen.DeliveredKey{
		{KeyId: "key_a", Name: "SHARED", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("v")},
		{KeyId: "key_b", Name: "SHARED", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("v")},
	}))
	defer server.Close()

	dir := t.TempDir()
	content := "version: 1\ninstance: " + server.URL + "\norg: org_1\nproject: prj_1\nenvironment: env_1\n" +
		"slug: acme\nruntime_dir: " + runtimeDir + "\n" +
		"targets:\n  api:\n    keys: [key_a]\n    services: [api]\n  worker:\n    keys: [key_b]\n    services: [worker]\n"
	if err := os.WriteFile(filepath.Join(dir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stateDir := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	if code := Run(t.Context(), ios, []string{"compose", "render"}); code != ExitOK {
		t.Fatalf("render exit=%d; stderr=%s", code, stderr)
	}
	// Two distinct generation directories under the runtime dir.
	dirs := map[string]bool{}
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			dirs[e.Name()] = true
		}
	}
	if len(dirs) != 2 {
		t.Fatalf("identical content did not produce two distinct generation dirs: %v", dirs)
	}
}

func TestComposeRenderSnapshotFailureLeavesPublishedGenerationUsable(t *testing.T) {
	projectDir := t.TempDir()
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keys, err := crypto.LoadOrCreateLocalKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := compose.NewWriter(stateDir, nil).BeginRender(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	stack := &composeStack{
		entry: TrustEntry{Origin: "https://hikyo.example"}, org: "org_1", project: "prj_1", env: "env_1",
		token: "wl_token", stateDir: stateDir, runtimeDir: runtimeDir, cfgDir: projectDir,
	}
	binding, err := stack.newSnapshotBinding([]string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	storageKey, err := binding.StorageKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(stateDir, "snapshot-"+storageKey+".bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	resp := deliveryResp([]apigen.DeliveredKey{{
		KeyId: "key_1", Name: "DATABASE_URL", Classification: apigen.KeyClassificationConfig,
		Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("postgres://x"),
		SnapshotReceipt: strPtr("server-receipt-key_1"),
	}})
	binding, err = bindSnapshotDelivery(binding, resp)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &compose.Config{Targets: map[string]compose.Target{"api": {Keys: []string{"key_1"}}}}
	stack.cfg = cfg
	ios, _, _ := composeIO(stateDir, projectDir, "wl_token", nil)

	moved, err := stack.renderApply(ios, lock, keys, binding, resp, map[string]string{})
	if err == nil || moved {
		t.Fatalf("composeRenderApply moved=%v err=%v, want post-publish snapshot failure", moved, err)
	}
	if !strings.Contains(err.Error(), "save snapshot") {
		t.Fatalf("composeRenderApply error = %v, want snapshot boundary", err)
	}
	stamps, err := compose.CurrentStamps(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	stamp := stamps["api"]
	if present, complete := compose.GenerationState(runtimeDir, stamp); !present || !complete {
		t.Fatalf("published generation present=%v complete=%v after snapshot failure", present, complete)
	}
	if !applyPendingExists(stateDir) {
		t.Fatal("committed publication must persist apply-pending before snapshot bookkeeping")
	}
}

func TestComposeRenderCursorFailureLeavesPublishedGenerationPendingApply(t *testing.T) {
	projectDir := t.TempDir()
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keys, err := crypto.LoadOrCreateLocalKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := compose.NewWriter(stateDir, nil).BeginRender(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := os.Mkdir(filepath.Join(stateDir, "cursor.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	stack := &composeStack{
		entry: TrustEntry{Origin: "https://hikyo.example"}, org: "org_1", project: "prj_1", env: "env_1",
		token: "wl_token", stateDir: stateDir, runtimeDir: runtimeDir, cfgDir: projectDir,
	}
	binding, err := stack.newSnapshotBinding([]string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	resp := deliveryResp([]apigen.DeliveredKey{{
		KeyId: "key_1", Name: "DATABASE_URL", Classification: apigen.KeyClassificationConfig,
		Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("postgres://x"),
		SnapshotReceipt: strPtr("server-receipt-key_1"),
	}})
	binding, err = bindSnapshotDelivery(binding, resp)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &compose.Config{Targets: map[string]compose.Target{"api": {Keys: []string{"key_1"}}}}
	stack.cfg = cfg
	ios, _, _ := composeIO(stateDir, projectDir, "wl_token", nil)

	_, err = stack.renderApply(ios, lock, keys, binding, resp, map[string]string{})
	if err == nil || !strings.Contains(err.Error(), "save cursor") {
		t.Fatalf("composeRenderApply err=%v, want cursor persistence failure", err)
	}
	storageKey, err := binding.StorageKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "snapshot-"+storageKey+".bin")); err != nil {
		t.Fatalf("snapshot must be durable before cursor failure: %v", err)
	}
	if !applyPendingExists(stateDir) {
		t.Fatal("committed publication must remain pending apply after cursor failure")
	}
	stamps, err := compose.CurrentStamps(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	if present, complete := compose.GenerationState(runtimeDir, stamps["api"]); !present || !complete {
		t.Fatalf("published generation present=%v complete=%v after cursor failure", present, complete)
	}
}

// TestComposeSyncRefusesPendingLoaderControlGenerationAfterAckRemoval: a
// generation carrying LD_PRELOAD was published under an acknowledgement but
// never applied. Removing the acknowledgement must make the saved cursor
// ineligible, so sync re-fetches, refuses at render, and never reaches Docker
// even though the server would otherwise answer "current".
func TestComposeSyncRefusesPendingLoaderControlGenerationAfterAckRemoval(t *testing.T) {
	body := func(current bool) string {
		return deliveryJSON(t, apigen.DeliveryResponse{
			ChangeToken: "v1:t1", CredentialId: "cred_1", Current: current, Cursor: "v1:c1",
			IssuedAt: time.Now().UTC(), SnapshotExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
			SchemaRevision: 1,
			Keys: []apigen.DeliveredKey{{
				KeyId: "key_1", Name: "LD_PRELOAD", Classification: apigen.KeyClassificationConfig,
				Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("/tmp/x.so"),
			}},
		})
	}
	server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/delivery") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body(r.URL.Query().Get("cursor") == "v1:c1")))
	}))
	var configPath string
	ios, projectDir, stateDir := syncSecurityFixtureServer(t, server, func(path string) {
		configPath = path
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		raw = []byte(strings.Replace(string(raw), "keys: [key_1]\n", "keys: [key_1]\n    acknowledge_loader_control: [LD_PRELOAD]\n", 1))
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if !applyPendingExists(stateDir) {
		t.Fatal("precondition: seed render must leave the generation pending apply")
	}
	published, err := compose.CurrentStamps(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	// The operator removes the acknowledgement.
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(strings.Replace(string(raw), "    acknowledge_loader_control: [LD_PRELOAD]\n", "", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Run(t.Context(), ios, []string{"compose", "sync"}); code != ExitRefused {
		t.Fatalf("sync exit=%d, want ExitRefused; stderr=%v", code, ios.Stderr)
	}
	if strings.Contains(fmt.Sprint(ios.Stderr), "fixture-docker-apply") {
		t.Fatal("Docker applied a loader-control generation whose acknowledgement was removed")
	}
	if !applyPendingExists(stateDir) {
		t.Fatal("refused sync cleared the pending marker")
	}
	if after, err := compose.CurrentStamps(projectDir); err != nil || !maps.Equal(after, published) {
		t.Fatalf("stamps changed across refused sync: %v err=%v", after, err)
	}
}

func TestComposeRenderOfflineRecordsDisclosureBeforePublishFailure(t *testing.T) {
	origin := "https://hikyo.example"
	projectDir := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "compose-state")
	rows := []compose.SnapshotRow{{Receipt: "server-receipt", Name: "DATABASE_URL", KeyID: "key_1", Classification: "config", Value: "postgres://x"}}
	seedRenderSnapshot(t, stateDir, origin, "wl_token", "api", rows)
	keys, err := crypto.LoadOrCreateLocalKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := compose.NewWriter(stateDir, nil).BeginRender(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	stack := &composeStack{
		entry: TrustEntry{Origin: origin}, org: "org_1", project: "prj_1", env: "env_1",
		token: "wl_token", stateDir: stateDir, cfgDir: projectDir,
	}
	binding, err := stack.newSnapshotBinding([]string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := compose.ParseConfig([]byte("version: 1\ninstance: " + origin + "\norg: org_1\nproject: prj_1\nenvironment: env_1\nsnapshot:\n  offline_serve: true\ntargets:\n  api:\n    keys: [key_1]\n    services: [api]\n"))
	if err != nil {
		t.Fatal(err)
	}
	stack.cfg = cfg
	blockedRuntime := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedRuntime, []byte("block generation materialization"), 0o600); err != nil {
		t.Fatal(err)
	}
	ios, _, _ := composeIO(stateDir, projectDir, "wl_token", nil)

	stack.runtimeDir = filepath.Join(blockedRuntime, "runtime")
	moved, err := stack.renderOffline(t.Context(), ios, lock, keys, binding, failf(ExitUnavailable, "offline"))
	if err == nil || moved {
		t.Fatalf("composeRenderOffline moved=%v err=%v, want publish failure", moved, err)
	}
	records, _, pendingErr := compose.Pending(stateDir)
	if pendingErr != nil {
		t.Fatal(pendingErr)
	}
	if len(records) != 1 || records[0].KeyID != "key_1" || records[0].SnapshotReceipt != rows[0].Receipt {
		t.Fatalf("pending offline records = %+v after err=%v, want disclosure durable before publish", records, err)
	}
	if stamps, stampErr := compose.CurrentStamps(projectDir); stampErr != nil || len(stamps) != 0 {
		t.Fatalf("CurrentStamps = %v err=%v, want no stamp switch after publish failure", stamps, stampErr)
	}
}

func TestComposeApplyStateDetectsCommittedGenerationWithoutPendingMarker(t *testing.T) {
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	current := map[string]string{"api": "v1-11111111111111111111111111111111"}
	applied, err := loadAppliedStamps(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if maps.Equal(current, applied) {
		t.Fatal("missing last-applied record must force apply after a post-commit crash")
	}
	if err := writeAppliedStamps(stateDir, current); err != nil {
		t.Fatal(err)
	}
	applied, err = loadAppliedStamps(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(current, applied) {
		t.Fatal("matching last-applied record should not force a redundant apply")
	}
	current["api"] = "v1-22222222222222222222222222222222"
	if maps.Equal(current, applied) {
		t.Fatal("changed active stamps must force apply without relying on apply-pending")
	}
}

func TestComposeApplyPendingWriteFailureRemainsRetryVisible(t *testing.T) {
	parent := t.TempDir()
	blockedState := filepath.Join(parent, "state-is-a-file")
	if err := os.WriteFile(blockedState, []byte("block marker write"), 0o600); err != nil {
		t.Fatal(err)
	}
	current := map[string]string{"api": "v1-11111111111111111111111111111111"}
	published := compose.PublishResult{
		Phase:        compose.PublishPhaseComplete,
		Stamps:       map[string]string{"api": "v1-22222222222222222222222222222222"},
		Materialized: map[string]bool{"api": true},
	}
	plan := compose.RenderPlan{Targets: []compose.RenderTargetPlan{{Name: "api"}}}
	if err := persistCommittedPublish(blockedState, t.TempDir(), plan, current, published); err == nil {
		t.Fatal("persistCommittedPublish should surface the blocked marker write")
	}
	if err := os.Remove(blockedState); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blockedState, 0o700); err != nil {
		t.Fatal(err)
	}
	applied, err := loadAppliedStamps(blockedState)
	if err != nil {
		t.Fatal(err)
	}
	if maps.Equal(published.Stamps, applied) {
		t.Fatal("missing last-applied record must force retry after marker-write recovery")
	}
}

// TestComposeRenderOfflineRefusesUnacknowledged: a snapshot saved with a
// loader-control key acknowledged, then a config with the ack removed, must be
// refused by name on offline render BEFORE any offline record is written
// (finding 6).
func TestComposeRenderOfflineRefusesUnacknowledged(t *testing.T) {
	origin, stateDir := closedPinnedMachineState(t)
	dir := t.TempDir()
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	// No acknowledge_loader_control for the target.
	content := "version: 1\ninstance: " + origin + "\norg: org_1\nproject: prj_1\nenvironment: env_1\n" +
		"slug: acme\nruntime_dir: " + runtimeDir + "\nsnapshot:\n  offline_serve: true\n" +
		"targets:\n  api:\n    keys: [key_ld]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(dir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	sd := filepath.Join(stateDir, "compose", "acme")
	seedRenderSnapshot(t, sd, origin, "wl_token", "api",
		[]compose.SnapshotRow{{Receipt: "server-receipt", Name: "LD_PRELOAD", KeyID: "key_ld", Classification: "config", Value: "/evil.so"}})

	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	code := Run(t.Context(), ios, []string{"compose", "render"})
	if code != ExitRefused {
		t.Fatalf("offline render with unacknowledged loader-control exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "LD_PRELOAD") || !strings.Contains(stderr.String(), "acknowledge_loader_control") {
		t.Fatalf("refusal did not name the loader-control key: %s", stderr)
	}
	// No offline record was written (the refusal precedes any disclosure).
	if _, files, _ := compose.Pending(sd); len(files) != 0 {
		t.Fatalf("an offline record was written before the refusal: %d files", len(files))
	}
}

// TestOfflineRenderSnapshotRefusedForRun is the review's BLOCKER direction: a
// RENDER snapshot (target-selected rows) must NOT be served to offline `run`,
// which would bypass run's full-manifest all-or-nothing check (finding 3).
func TestOfflineRenderSnapshotRefusedForRun(t *testing.T) {
	origin, stateDir := closedPinnedMachineState(t)
	dir := t.TempDir()
	writeComposeConfigOffline(t, dir, origin, "org_1", "prj_1", "env_1", "acme")
	// Seed a RENDER snapshot (TargetNames ["api"]) at the run slug.
	seedRenderSnapshot(t, filepath.Join(stateDir, "compose", "acme"), origin, "wl_token", "api",
		[]compose.SnapshotRow{{Receipt: "server-receipt", Name: "DATABASE_URL", KeyID: "key_1", Classification: "config", Value: "postgres://cached"}})
	useLegacySnapshotSlot(t, filepath.Join(stateDir, "compose", "acme"))

	ios, _, stderr := composeIO(stateDir, dir, "wl_token", nil)
	ios.Exec = func(_ string, _, _ []string) error { t.Fatal("run must not exec off a render snapshot"); return nil }
	code := Run(t.Context(), ios, []string{"run", "--", "true"})
	if code != ExitRefused {
		t.Fatalf("run off a render snapshot exit=%d, want ExitRefused; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "different context") {
		t.Fatalf("mode-mismatch refusal not surfaced by name: %s", stderr)
	}
}

func TestSnapshotBindingLiveAndOfflineRenderPathsAreEquivalent(t *testing.T) {
	issued := time.Date(2026, 8, 19, 10, 0, 0, 123, time.UTC)
	server := deliveryServer(t, apigen.DeliveryResponse{
		ChangeToken: "v1:tok", CredentialId: "cred_1", Current: false, Cursor: "v1:c1",
		IssuedAt: issued, SnapshotExpiresAt: issued.Add(7 * 24 * time.Hour),
		SchemaRevision: 1,
		Keys: []apigen.DeliveredKey{{
			KeyId: "key_1", Name: "DATABASE_URL", Classification: apigen.KeyClassificationConfig,
			Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("postgres://live"),
		}},
	})
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	projectDir := t.TempDir()
	content := "version: 1\ninstance: " + server.URL + "\norg: org_1\nproject: prj_1\nenvironment: env_1\n" +
		"slug: acme\nruntime_dir: " + runtimeDir + "\nsnapshot:\n  offline_serve: true\n" +
		"targets:\n  api:\n    keys: [key_1]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(projectDir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stateRoot := machineState(t, server.URL, SPKIFingerprint(server.Certificate()))
	now := func() time.Time { return issued.Add(time.Hour) }

	liveIO, _, liveStderr := composeIO(stateRoot, projectDir, "wl_token", nil)
	liveIO.Now = now
	if code := Run(t.Context(), liveIO, []string{"compose", "render"}); code != ExitOK {
		t.Fatalf("live render exit=%d; stderr=%s", code, liveStderr)
	}
	stateDir := filepath.Join(stateRoot, "compose", "acme")
	cfg, err := compose.ParseConfig([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	stack := &composeStack{
		cfg: cfg, entry: TrustEntry{Origin: server.URL}, org: "org_1", project: "prj_1", env: "env_1",
		token: "wl_token", stateDir: stateDir, runtimeDir: runtimeDir,
	}
	base, err := stack.newSnapshotBinding([]string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	_, liveBinding, err := loadOfflineSnapshot(liveIO, cfg, base)
	if err != nil {
		t.Fatal(err)
	}
	liveAAD, err := liveBinding.CanonicalAAD()
	if err != nil {
		t.Fatal(err)
	}

	server.Close()
	offlineIO, _, offlineStderr := composeIO(stateRoot, projectDir, "wl_token", nil)
	offlineIO.Now = now
	if code := Run(t.Context(), offlineIO, []string{"compose", "render"}); code != ExitOK {
		t.Fatalf("offline render exit=%d; stderr=%s", code, offlineStderr)
	}
	if !strings.Contains(offlineStderr.String(), "serving stale from 2026-08-19T10:00:00.000000123Z") {
		t.Fatalf("offline render did not use stored issuance: %s", offlineStderr)
	}
	_, offlineBinding, err := loadOfflineSnapshot(offlineIO, cfg, base)
	if err != nil {
		t.Fatal(err)
	}
	offlineAAD, err := offlineBinding.CanonicalAAD()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(liveAAD, offlineAAD) {
		t.Fatalf("live/offline binding mismatch:\n live %s\noffline %s", liveAAD, offlineAAD)
	}
}

func TestLiveAndOfflineRenderAdaptersAreEquivalent(t *testing.T) {
	tests := []struct {
		name       string
		configOnly bool
		target     compose.Target
		live       []apigen.DeliveredKey
		offline    []compose.SnapshotRow
	}{
		{
			name:   "selected values preserve bytes and row order",
			target: compose.Target{Keys: []string{"key_url", "key_mode"}},
			live: []apigen.DeliveredKey{
				{KeyId: "key_mode", Name: "APP_MODE", Classification: apigen.KeyClassificationConfig, Value: strPtr("production")},
				{KeyId: "key_url", Name: "DATABASE_URL", Classification: apigen.KeyClassificationSecret, Value: strPtr("postgres://db")},
			},
			offline: []compose.SnapshotRow{
				{Name: "APP_MODE", KeyID: "key_mode", Classification: "config", Value: "production"},
				{Name: "DATABASE_URL", KeyID: "key_url", Classification: "secret", Value: "postgres://db"},
			},
		},
		{
			name:   "loader and encoding refusals match",
			target: compose.Target{Keys: []string{"key_path", "key_bad"}},
			live: []apigen.DeliveredKey{
				{KeyId: "key_path", Name: "PATH", Classification: apigen.KeyClassificationConfig, Value: strPtr("/srv/bin")},
				{KeyId: "key_bad", Name: "MULTILINE", Classification: apigen.KeyClassificationConfig, Value: strPtr("a\nb")},
			},
			offline: []compose.SnapshotRow{
				{Name: "PATH", KeyID: "key_path", Classification: "config", Value: "/srv/bin"},
				{Name: "MULTILINE", KeyID: "key_bad", Classification: "config", Value: "a\nb"},
			},
		},
		{
			name:       "config-only projected and unset rows render identically",
			configOnly: true,
			target:     compose.Target{Keys: []string{"key_cfg", "key_unset", "key_secret"}},
			live: []apigen.DeliveredKey{
				{KeyId: "key_cfg", Name: "APP_MODE", Classification: apigen.KeyClassificationConfig, Value: strPtr("production")},
				{KeyId: "key_unset", Name: "OPTIONAL", Classification: apigen.KeyClassificationConfig},
			},
			offline: []compose.SnapshotRow{{Receipt: "server-receipt", Name: "APP_MODE", KeyID: "key_cfg", Classification: "config", Value: "production"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for index := range tt.live {
				if tt.live[index].Value != nil {
					tt.live[index].SnapshotReceipt = strPtr("server-receipt-" + tt.live[index].KeyId)
				}
			}
			for index := range tt.offline {
				tt.offline[index].Receipt = "server-receipt-" + tt.offline[index].KeyID
			}
			cfg := &compose.Config{Targets: map[string]compose.Target{"api": tt.target}}
			live, err := compose.BuildRenderPlan(liveRenderInput(cfg, tt.configOnly, tt.live))
			if err != nil {
				t.Fatal(err)
			}
			offline, err := compose.BuildRenderPlan(offlineRenderInput(cfg, tt.configOnly, tt.offline))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(live.Targets, offline.Targets) {
				t.Fatalf("target plans differ:\n live: %#v\noffline: %#v", live.Targets, offline.Targets)
			}
			if !reflect.DeepEqual(live.Refusals, offline.Refusals) {
				t.Fatalf("refusals differ:\n live: %#v\noffline: %#v", live.Refusals, offline.Refusals)
			}
		})
	}
}

// seedRenderSnapshot writes a render-mode snapshot (TargetNames [target]) with
// the given rows, bound to the fingerprint of `token`, so an offline render that
// presents the SAME token can open it (R1-3 — no server-credential record).
func seedRenderSnapshot(t *testing.T, stateDir, origin, token, target string, rows []compose.SnapshotRow) {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keys, err := crypto.LoadOrCreateLocalKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	issued := time.Now().UTC().Add(-time.Hour)
	aad := crypto.SnapshotAAD{
		InstanceOrigin: origin, OrgID: "org_1", ProjectID: "prj_1", EnvironmentID: "env_1",
		CredentialID: "cred_1", CredentialFingerprint: credentialFingerprint(token),
		ChangeToken: "v1:tok", Projection: []string{"read"},
		TargetNames: []string{target},
		IssuedAt:    issued.Format(time.RFC3339), ExpiresAt: issued.Add(7 * 24 * time.Hour).Format(time.RFC3339),
	}
	payload := compose.SnapshotPayload{Rows: rows, GenerationStamps: map[string]string{target: "v1-00000000000000000000000000000000"}}
	header, err := aad.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	binding, err := crypto.ParseSnapshotBinding(stateDir, header)
	if err != nil {
		t.Fatal(err)
	}
	if err := compose.SaveSnapshot(keys, binding, payload); err != nil {
		t.Fatal(err)
	}
}

// ---- helpers ----

func deliveryResp(keys []apigen.DeliveredKey) apigen.DeliveryResponse {
	return apigen.DeliveryResponse{
		ChangeToken: "v1:tok", CredentialId: "cred_1", Current: false, Cursor: "v1:c1",
		IssuedAt: time.Now().UTC(), SnapshotExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
		SchemaRevision: 1, Keys: keys,
	}
}

func deliveryServer(t *testing.T, resp apigen.DeliveryResponse) *httptest.Server {
	t.Helper()
	body := deliveryJSON(t, resp)
	return newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/delivery") {
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
}

func writeComposeConfig(t *testing.T, dir, instance, org, project, env, runtimeDir, slug string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("version: 1\n")
	b.WriteString("instance: " + instance + "\n")
	b.WriteString("org: " + org + "\n")
	b.WriteString("project: " + project + "\n")
	b.WriteString("environment: " + env + "\n")
	if runtimeDir != "" {
		b.WriteString("runtime_dir: " + runtimeDir + "\n")
	}
	if slug != "" {
		b.WriteString("slug: " + slug + "\n")
	}
	b.WriteString("targets:\n  api:\n    keys: [key_1]\n    services: [api]\n")
	if err := os.WriteFile(filepath.Join(dir, composeConfigName), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeComposeConfigOffline(t *testing.T, dir, instance, org, project, env, slug string) {
	t.Helper()
	content := "version: 1\ninstance: " + instance + "\norg: " + org + "\nproject: " + project +
		"\nenvironment: " + env + "\nslug: " + slug + "\nsnapshot:\n  offline_serve: true\n" +
		"targets:\n  api:\n    keys: [key_1]\n    services: [api]\n"
	if err := os.WriteFile(filepath.Join(dir, composeConfigName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func seedRunSnapshot(t *testing.T, stateDir, origin, token string) {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keys, err := crypto.LoadOrCreateLocalKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	rows := []compose.SnapshotRow{{Receipt: "server-receipt", Name: "DATABASE_URL", KeyID: "key_1", Classification: "config", Value: "postgres://cached"}}
	// run's generation stamp is keyed to the run generation sentinel.
	stamp := compose.TargetStamp(keys, runGenerationKey, canonicalRows(rows))
	issued := time.Now().UTC().Add(-time.Hour)
	aad := crypto.SnapshotAAD{
		InstanceOrigin: origin, OrgID: "org_1", ProjectID: "prj_1", EnvironmentID: "env_1",
		CredentialID: "cred_1", CredentialFingerprint: credentialFingerprint(token),
		PinnedRevision: 0, ChangeToken: "v1:tok",
		Projection: []string{"read"}, TargetNames: []string{runGenerationKey},
		IssuedAt: issued.Format(time.RFC3339), ExpiresAt: issued.Add(7 * 24 * time.Hour).Format(time.RFC3339),
	}
	payload := compose.SnapshotPayload{Rows: rows, GenerationStamps: map[string]string{runGenerationKey: stamp}}
	header, err := aad.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	binding, err := crypto.ParseSnapshotBinding(stateDir, header)
	if err != nil {
		t.Fatal(err)
	}
	if err := compose.SaveSnapshot(keys, binding, payload); err != nil {
		t.Fatal(err)
	}
}

func envFilter(env []string, prefix string) []string {
	var out []string
	for _, e := range env {
		if strings.HasPrefix(e, prefix+"=") {
			out = append(out, e)
		}
	}
	return out
}

// The saved and presented binding must carry the loader-ack marker, or a
// legacy cursor (marker absent) would match again.
func TestLocalCursorBindingMarksLoaderAcks(t *testing.T) {
	s := &composeStack{cfg: &compose.Config{}}
	if !s.localCursorBinding().LoaderAcksBound {
		t.Fatal("localCursorBinding does not set LoaderAcksBound")
	}
}

func TestRuntimeExitRefusesCustodyOnly(t *testing.T) {
	custody := fmt.Errorf("publish: %w", fmt.Errorf("%w: runtime dir /r is not a directory", compose.ErrRuntimeCustody))
	if got := runtimeExit(custody); got != ExitRefused {
		t.Errorf("custody refusal exit = %d, want ExitRefused", got)
	}
	if got := runtimeExit(errors.New("disk full")); got != ExitInternal {
		t.Errorf("other runtime error exit = %d, want ExitInternal", got)
	}
}
