package cli

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestTargetingEchoesOnlyPassedFlagsInFixedOrder(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags Flags
		want  string
	}{
		{"none", Flags{}, ""},
		{"context", Flags{Context: "ctx"}, " --context ctx"},
		{"all", Flags{Context: "ctx", Instance: "https://hikyo.example", Org: "org_1", Project: "prj_1", Env: "env_1"},
			" --context ctx --instance https://hikyo.example --org org_1 --project prj_1 --env env_1"},
		{"quoted when unsafe", Flags{Context: "my ctx"}, onPlatform(" --context 'my ctx'", ` --context "my ctx"`)},
		{"leading equals quoted", Flags{Context: "=ls"}, onPlatform(" --context '=ls'", " --context =ls")},
	} {
		if got := tc.flags.Targeting(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPrintedAuthHintsNameWorkingPaths(t *testing.T) {
	_, err := selectAuthKind("values list", authAllowsHumanSession, "", false, false)
	if err == nil {
		t.Fatal("no refusal without a session")
	}
	for _, want := range []string{"hikyo login <url>", "--device", "asks for an authenticator code when one is enrolled", "only passkeys"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no-session hint lacks %q: %v", want, err)
		}
	}
}

func TestTrustLookupByURL(t *testing.T) {
	a, b := httptest.NewTLSServer(nil), httptest.NewTLSServer(nil)
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	write := func(t *testing.T, entries map[string]TrustEntry) *TrustStore {
		t.Helper()
		st := &State{dir: t.TempDir()}
		if err := os.Chmod(st.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.Trust().path(), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return st.Trust()
	}
	entry := func(name string, s *httptest.Server) TrustEntry {
		return TrustEntry{Name: name, Origin: s.URL, SPKIPin: SPKIFingerprint(s.Certificate())}
	}

	t.Run("match", func(t *testing.T) {
		store := write(t, map[string]TrustEntry{"one": entry("one", a), "two": entry("two", b)})
		before, _ := os.ReadFile(store.path())
		got, err := store.Lookup(strings.ToUpper(a.URL[:5]) + a.URL[5:] + "/")
		if err != nil || got.Name != "one" {
			t.Fatalf("got %+v, err %v", got, err)
		}
		if after, _ := os.ReadFile(store.path()); !bytes.Equal(before, after) {
			t.Fatal("a URL lookup wrote the trust store")
		}
	})
	t.Run("no match is refused and creates nothing", func(t *testing.T) {
		store := write(t, map[string]TrustEntry{"one": entry("one", a)})
		before, _ := os.ReadFile(store.path())
		_, err := store.Lookup(b.URL)
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != ExitRefused || !errors.Is(err, ErrUntrusted) {
			t.Fatalf("err %v, want an untrusted refusal", err)
		}
		if after, _ := os.ReadFile(store.path()); !bytes.Equal(before, after) {
			t.Fatal("a refused URL lookup wrote the trust store")
		}
	})
	t.Run("two matches are refused", func(t *testing.T) {
		store := write(t, map[string]TrustEntry{"one": entry("one", a), "uno": entry("uno", a)})
		_, err := store.Lookup(a.URL)
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != ExitRefused || !strings.Contains(err.Error(), "one, uno") {
			t.Fatalf("err %v, want an ambiguity refusal naming both entries", err)
		}
	})
	t.Run("refusal names the working provisioning command", func(t *testing.T) {
		_, err := write(t, nil).Lookup("nowhere")
		if err == nil || !strings.Contains(err.Error(), "hikyo context create <name> --instance <url> --trust-file <bundle>") {
			t.Fatalf("err %v", err)
		}
	})
}

// A URL reference selects a trust entry, but sessions and settings are keyed by
// the entry's name, so the same login state must answer to the URL.
func TestInstanceURLUsesTheEntryNameForSessionsAndSettings(t *testing.T) {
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
	newIO := func(instanceEnv string) IO {
		return IO{
			Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Workdir: t.TempDir(),
			Env: Env{Getenv: func(key string) string {
				switch key {
				case "HIKYO_STATE_DIR":
					return stateDir
				case "HIKYO_INSTANCE":
					return instanceEnv
				}
				return ""
			}},
		}
	}
	for _, tc := range []struct{ name, flag, env string }{
		{"flag", origin, ""},
		{"HIKYO_INSTANCE", "", origin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := commonFlags{Flags: Flags{Instance: tc.flag}, operation: "values list", kinds: humanOnly}
			ios := newIO(tc.env)
			_, artifact, _, err := authenticatedTarget(context.Background(), st, ios, flags)
			if err != nil {
				t.Fatalf("authenticatedTarget: %v", err)
			}
			if _, ok := artifact.(HumanSession); !ok {
				t.Fatalf("artifact = %T, want HumanSession", artifact)
			}
			args := []string{"config", "set", "reauth.method", "browser"}
			if tc.flag != "" {
				args = append(args, "--instance", tc.flag)
			}
			if code := Run(context.Background(), ios, args); code != 0 {
				t.Fatalf("config set exit %d: %s", code, ios.Stderr)
			}
			if m, err := st.ReauthMethodFor("local"); err != nil || m != ReauthBrowser {
				t.Fatalf("setting under the entry name = %v, %v; want browser", m, err)
			}
			if m, err := st.ReauthMethodFor(origin); err != nil || m != ReauthAuto {
				t.Fatalf("setting leaked under the URL key: %v, %v", m, err)
			}
			if err := st.SetReauthMethod("local", ReauthAuto); err != nil {
				t.Fatal(err)
			}
		})
	}
}
