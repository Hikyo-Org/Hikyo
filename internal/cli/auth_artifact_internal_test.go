package cli

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestVerbAuthKindsCoverEveryVerb(t *testing.T) {
	topLevels := map[string]bool{}
	for operation, kinds := range operationAuthKinds {
		topLevels[topLevelOperation(operation)] = true
		if kinds == 0 {
			t.Errorf("%s has no allowed authentication kind", operation)
		}
	}
	declared := slices.Sorted(maps.Keys(topLevels))
	if !slices.Equal(declared, Verbs) {
		t.Fatalf("auth-kind top-level verbs = %v, want %v", declared, Verbs)
	}

	for _, test := range []struct {
		operation AuthOperation
		kind      AuthKind
		want      bool
	}{
		{operation: "logout", kind: AuthKindHumanSession, want: true},
		{operation: "file-sync doctor", kind: AuthKindUnauthenticated, want: true},
		{operation: "file-sync render", kind: AuthKindHumanSession, want: false},
		{operation: "logout", kind: AuthKindMachineCredential, want: false},
		{operation: "adapter sync", kind: AuthKindMachineCredential, want: false},
		{operation: "definitions export", kind: AuthKindMachineCredential, want: false},
		{operation: "definitions apply", kind: AuthKindMachineCredential, want: true},
		{operation: "key list", kind: AuthKindMachineCredential, want: false},
		{operation: "key update", kind: AuthKindMachineCredential, want: true},
		{operation: "values get", kind: AuthKindMachineCredential, want: false},
		{operation: "values export", kind: AuthKindMachineCredential, want: true},
		{operation: "compose render", kind: AuthKindMachineCredential, want: true},
		{operation: "compose render", kind: AuthKindHumanSession, want: false},
		{operation: "run", kind: AuthKindHumanSession, want: true},
		{operation: "run", kind: AuthKindMachineCredential, want: true},
	} {
		t.Run(string(test.operation)+"/"+string(test.kind), func(t *testing.T) {
			if got := operationAuthKinds[test.operation].Allows(test.kind); got != test.want {
				t.Fatalf("Allows(%s) = %t, want %t", test.kind, got, test.want)
			}
		})
	}
}

func TestEveryAuthOperationReachesItsRule(t *testing.T) {
	original := operationAuthKinds
	t.Cleanup(func() { operationAuthKinds = original })

	operations := documentedLeafOperations(t)
	operationSet := make(map[AuthOperation]bool, len(operations))
	for _, operation := range operations {
		operationSet[operation] = true
		if _, ok := original[operation]; !ok {
			t.Errorf("documented CLI leaf %q has no authentication-kind rule", operation)
		}
	}
	for operation := range original {
		if !operationSet[operation] {
			t.Errorf("authentication-kind rule %q has no documented CLI leaf", operation)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	for _, operation := range operations {
		t.Run(string(operation), func(t *testing.T) {
			// These leaves are local or terminal refusals. They deliberately do not
			// parse common authenticated flags, but still need a drive-through check
			// that the auth table's spelling reaches the declared leaf.
			if operationDoesNotParseCommon(operation) {
				var stderr bytes.Buffer
				code := Run(t.Context(), authOperationTestIO(t, &stderr), strings.Fields(string(operation)))
				if strings.Contains(stderr.String(), "unknown ") {
					t.Fatalf("%s did not reach its declared leaf: exit=%d stderr=%q", operation, code, stderr.String())
				}
				return
			}

			// Emptying the registry turns its lookup into a sentinel. The invocation
			// must reach parseCommon with this exact leaf spelling before state or
			// command-specific validation can change the answer.
			operationAuthKinds = map[AuthOperation]AuthKinds{}
			defer func() { operationAuthKinds = original }()

			args := strings.Fields(string(operation))
			switch operation {
			case "account reset-credential":
				args = append(args, "principal_1")
			case "run":
				args = append(args, "--", "true")
			case "scim binding show", "scim binding delete",
				"scim mapping add", "scim mapping update", "scim mapping remove", "scim mapping list",
				"scim credential mint", "scim credential list",
				"scim user list", "scim group list":
				args = append(args, "binding_1")
			case "scim credential show", "scim credential revoke":
				args = append(args, "binding_1", "credential_1")
			}
			var stderr bytes.Buffer
			code := Run(t.Context(), authOperationTestIO(t, &stderr), args)
			want := "hikyo " + string(operation) + " has no authentication-kind rule"
			wantCode := ExitInternal
			if operation == "definitions check" {
				// `definitions check` deliberately maps every command error to its
				// separate 0/1/2 contract after the leaf has resolved its rule.
				wantCode = ExitUsage
			}
			if code != wantCode || !strings.Contains(stderr.String(), want) {
				t.Fatalf("%s reached exit=%d stderr=%q, want exit=%d containing %q", operation, code, stderr.String(), wantCode, want)
			}
		})
	}
}

func documentedLeafOperations(t *testing.T) []AuthOperation {
	t.Helper()
	var usage bytes.Buffer
	Usage(&usage)
	operations := map[AuthOperation]bool{
		// The scanning-key rotation is intentionally documented by its locked
		// ADR rather than the already-frozen help snapshot.
		"rotate-scanning-key": true,
	}
	for _, line := range strings.Split(usage.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "hikyo ") {
			continue
		}
		command := strings.TrimPrefix(line, "hikyo ")
		if description := strings.Index(command, "  "); description >= 0 {
			command = command[:description]
		}
		fields := strings.Fields(command)
		path := make([]string, 0, len(fields))
		for _, field := range fields {
			if strings.ContainsAny(field[:1], "-[(<") {
				break
			}
			path = append(path, field)
		}
		if len(path) == 0 {
			continue
		}
		choices := strings.Split(path[len(path)-1], "|")
		for _, choice := range choices {
			leaf := append(slices.Clone(path[:len(path)-1]), choice)
			operations[AuthOperation(strings.Join(leaf, " "))] = true
		}
	}
	return slices.Sorted(maps.Keys(operations))
}

func authOperationTestIO(t *testing.T, stderr *bytes.Buffer) IO {
	t.Helper()
	stateDir := t.TempDir()
	return IO{
		Stdout: &bytes.Buffer{}, Stderr: stderr,
		Env: Env{Getenv: func(key string) string {
			if key == "HIKYO_STATE_DIR" {
				return stateDir
			}
			return ""
		}}, Workdir: t.TempDir(),
	}
}

func operationDoesNotParseCommon(operation AuthOperation) bool {
	switch operation {
	case "login",
		"context create", "context list", "context show", "context delete", "context export-trust",
		"account passkey enrol", "account passkey list", "account passkey remove",
		"definitions scaffold", "scan",
		"adapter webhook keygen", "adapter webhook sender-keygen", "adapter webhook psk-keygen", "adapter webhook pubkey", "adapter webhook fingerprint",
		"update channel stable", "update channel nightly", "update channel off", "update check":
		return true
	default:
		return false
	}
}

func TestParseCommonRefusesUnknownOperationBeforeStateRead(t *testing.T) {
	stateReads := 0
	_, _, err := parseCommon("unknown operation", IO{Env: Env{Getenv: func(string) string {
		stateReads++
		return t.TempDir()
	}}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "hikyo unknown operation has no authentication-kind rule") {
		t.Fatalf("error = %v, want missing authentication-kind rule", err)
	}
	if stateReads != 0 {
		t.Fatalf("state environment reads = %d, want 0", stateReads)
	}
}

func TestAuthenticatedTargetReturnsExplicitMachineCredential(t *testing.T) {
	stateDir := t.TempDir()
	st := &State{dir: stateDir}
	if err := st.Trust().Put(TrustEntry{Name: "local", Origin: "https://local.example", SPKIPin: pinnedTestFingerprint}); err != nil {
		t.Fatal(err)
	}
	ios := IO{Env: Env{
		Getenv: func(key string) string {
			if key == "HIKYO_TOKEN" {
				return "hik_1_machine-secret"
			}
			return ""
		},
	}, Stderr: &bytes.Buffer{}}

	_, artifact, _, err := authenticatedTarget(context.Background(), st, ios, commonFlags{
		Flags: Flags{Instance: "local"}, operation: "definitions apply", kinds: humanOrMachine,
	})
	if err != nil {
		t.Fatal(err)
	}
	machine, ok := artifact.(MachineCredential)
	if !ok {
		t.Fatalf("artifact type = %T, want MachineCredential", artifact)
	}
	if machine.Origin != "https://local.example" || machine.CredentialRef != CredentialRefEnvironment {
		t.Fatalf("machine artifact = %+v", machine)
	}
	if strings.Contains(machine.CredentialRef.String(), "machine-secret") {
		t.Fatal("machine artifact contains credential plaintext")
	}
}

func TestDualEligibleOperationRequiresExplicitAuthChoice(t *testing.T) {
	st, ios := authTargetFixture(t)
	_, _, _, err := authenticatedTarget(context.Background(), st, ios, commonFlags{
		Flags: Flags{Instance: "local"}, operation: "values export", kinds: humanOrMachine,
	})
	if err == nil || !strings.Contains(err.Error(), "both a stored human session and a machine credential") || !strings.Contains(err.Error(), "--auth=human") {
		t.Fatalf("error = %v, want explicit artifact-choice refusal", err)
	}
}

func TestExplicitHumanChoiceDoesNotReadMachineCredential(t *testing.T) {
	st, ios := authTargetFixture(t)
	_, artifact, _, err := authenticatedTarget(context.Background(), st, ios, commonFlags{
		Flags: Flags{Instance: "local"}, operation: "values export", kinds: humanOrMachine, Auth: "human",
		TokenFile: filepath.Join(t.TempDir(), "missing-token"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := artifact.(HumanSession); !ok {
		t.Fatalf("artifact type = %T, want HumanSession", artifact)
	}
}

func TestHumanOnlyOperationIgnoresIneligibleAmbientMachineCredential(t *testing.T) {
	st, ios := authTargetFixture(t)
	_, artifact, _, err := authenticatedTarget(context.Background(), st, ios, commonFlags{
		Flags: Flags{Instance: "local"}, operation: "whoami", kinds: humanOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := artifact.(HumanSession); !ok {
		t.Fatalf("artifact type = %T, want HumanSession", artifact)
	}
}

func authTargetFixture(t *testing.T) (*State, IO) {
	t.Helper()
	stateDir := t.TempDir()
	st := &State{dir: stateDir}
	const origin = "https://local.example"
	if err := st.Trust().Put(TrustEntry{Name: "local", Origin: origin, SPKIPin: pinnedTestFingerprint}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSession(SessionArtifact{
		Instance: "local", Origin: origin, Token: "hik_1_human-secret", SessionID: "ses_1",
		Principal: "usr_1", ExpiresAt: "2030-01-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	ios := IO{Env: Env{
		Getenv: func(key string) string {
			if key == "HIKYO_TOKEN" {
				return "hik_1_machine-secret"
			}
			return ""
		},
	}, Stderr: &bytes.Buffer{}}
	return st, ios
}

func TestHumanOnlyVerbRefusesMachineCredentialBeforeNetwork(t *testing.T) {
	stateDir := t.TempDir()
	st := &State{dir: stateDir}
	if err := st.Trust().Put(TrustEntry{Name: "local", Origin: "http://127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	ios := IO{
		Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &stderr, Workdir: t.TempDir(),
		Env: Env{Getenv: func(key string) string {
			if key == "HIKYO_STATE_DIR" {
				return stateDir
			}
			if key == "HIKYO_TOKEN" {
				return "hik_1_machine-secret"
			}
			return ""
		}},
	}
	if code := Run(context.Background(), ios, []string{"logout", "--instance", "local"}); code != ExitRefused {
		t.Fatalf("exit = %d, want %d; stderr=%s", code, ExitRefused, stderr.String())
	}
	if !strings.Contains(stderr.String(), "logout requires a human session") {
		t.Fatalf("refusal = %q", stderr.String())
	}
}

func TestAdapterReauthRefusesMachineCredentialBeforeNetwork(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests++
	}))
	t.Cleanup(server.Close)
	stateDir := t.TempDir()
	st := &State{dir: stateDir}
	if err := st.Trust().Put(TrustEntry{Name: "local", Origin: server.URL}); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	ios := IO{
		Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &stderr, Workdir: t.TempDir(),
		Env: Env{Getenv: func(key string) string {
			if key == "HIKYO_STATE_DIR" {
				return stateDir
			}
			if key == "HIKYO_TOKEN" {
				return "hik_1_machine-secret"
			}
			return ""
		}},
	}
	args := []string{"adapter", "sync", "--target", "target_1", "--instance", "local", "--org", "org_1", "--project", "project_1"}
	if code := Run(context.Background(), ios, args); code != ExitRefused {
		t.Fatalf("exit = %d, want %d; stderr=%s", code, ExitRefused, stderr.String())
	}
	if requests != 0 {
		t.Fatalf("network requests = %d, want 0", requests)
	}
	if !strings.Contains(stderr.String(), "hikyo adapter sync requires a human session") {
		t.Fatalf("refusal = %q", stderr.String())
	}
}

func TestSessionsReadLegacyFixture(t *testing.T) {
	stateDir := t.TempDir()
	raw, err := os.ReadFile(filepath.Join("testdata", "sessions-legacy.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "sessions.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	sessions, err := (&State{dir: stateDir}).Sessions()
	if err != nil {
		t.Fatal(err)
	}
	if got := sessions["local"]; got.Instance != "local" || got.Token != "hik_1_legacy" || got.Principal != "usr_legacy" {
		t.Fatalf("legacy session = %+v", got)
	}
}

func TestSessionsRefuseFutureVersionActionably(t *testing.T) {
	stateDir := t.TempDir()
	raw, err := os.ReadFile(filepath.Join("testdata", "sessions-future.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "sessions.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = (&State{dir: stateDir}).Sessions()
	if err == nil || !strings.Contains(err.Error(), "state version 2") || !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("error = %v, want actionable version refusal", err)
	}
}
