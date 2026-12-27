package cli_test

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
)

func writeDevPin(t *testing.T, dir, pin string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, cli.PinFileName), []byte(pin), 0o600); err != nil {
		t.Fatal(err)
	}
}

// useRealSessionToken stores a session token of the real artifact shape: the CLI
// words hints only for tokens it recognises, and the fixture's "test-token" is not.
func useRealSessionToken(t *testing.T, ios cli.IO, origin string) {
	t.Helper()
	token, _, err := crypto.NewArtifact(crypto.ArtifactCLISession)
	if err != nil {
		t.Fatal(err)
	}
	st, err := cli.NewState(ios.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSession(cli.SessionArtifact{Instance: "local", Origin: origin, Token: token, SessionID: "ses_70", Principal: "usr_70", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
}

func refuseEverything(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"session ended"}}`))
}

// An ID-pinned directory reaches the developer credential, and the server's
// rejection of it gets the renewal hint.
func TestRunWithAnIDPinGivesTheRenewalHintWhenTheServerRejectsTheDeveloperCredential(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/delivery") {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		refuseEverything(w, r)
	}))
	putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	writeDevPin(t, ios.Workdir, `{"org":"`+developerOrg+`","project":"`+developerProject+`","env":"`+developerEnv+`"}`)
	code := cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"})
	out := stderr.String()
	scope := " --org " + developerOrg + " --project " + developerProject + " --env " + developerEnv
	if code != cli.ExitAuth || !strings.Contains(out, "this developer credential was rejected") ||
		!strings.Contains(out, "`hikyo dev session revoke --id <id> --instance local`, then `hikyo dev session --instance local"+scope+"`") {
		t.Fatalf("code=%d:\n%s", code, out)
	}
}

// A name pin resolves through the human session first. When the server refuses
// THAT session the developer credential was never sent, so the CLI keeps the
// sign-in guidance, does not claim the credential was rejected or tell the
// operator to revoke it, and adds where to mint a new session if it ended too.
func TestRunWithANamePinKeepsTheSignInHintAndNamesDevSessionWhenTheLookupSessionEnded(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(refuseEverything))
	credential, _ := putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	useRealSessionToken(t, ios, credential.Origin)
	writeDevPin(t, ios.Workdir, `{"org":"acme","project":"shop","env":"development"}`)
	execs := 0
	ios.Exec = func(string, []string, []string) error { execs++; return nil }
	code := cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"})
	out := stderr.String()
	if code != cli.ExitAuth || execs != 0 || !strings.Contains(out, "run `hikyo login") ||
		!strings.Contains(out, "if your developer session ended too, mint a new one with `hikyo dev session --instance local --org acme --project shop --env development`") ||
		strings.Contains(out, "developer credential was rejected") || strings.Contains(out, "revoke --id") {
		t.Fatalf("code=%d execs=%d:\n%s", code, execs, out)
	}
}

// With no stored human session at all the refusal is local: it passes through
// unchanged and says nothing about a developer session.
func TestRunWithANamePinAndNoHumanSessionPassesTheLocalRefusalThrough(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a local refusal reached %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	st, err := cli.NewState(ios.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSession("local"); err != nil {
		t.Fatal(err)
	}
	writeDevPin(t, ios.Workdir, `{"org":"acme","project":"shop","env":"development"}`)
	code := cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"})
	out := stderr.String()
	if code != cli.ExitAuth || !strings.Contains(out, "resolving a name needs your human session") || strings.Contains(out, "hikyo dev session") {
		t.Fatalf("code=%d:\n%s", code, out)
	}
}

// A lookup refused because the session lacks instance authority arrives as a
// not-found and keeps the step-up recovery it had before.
func TestRunWithANamePinKeepsTheStepUpHintForALookupRefusedForInstanceAuthority(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/auth/whoami") {
			_, _ = w.Write([]byte(`{"principal_id":"usr_70","instance_authority_withheld":"instance-step-up"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
	}))
	credential, _ := putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	useRealSessionToken(t, ios, credential.Origin)
	writeDevPin(t, ios.Workdir, `{"org":"acme","project":"shop","env":"development"}`)
	code := cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"})
	if out := stderr.String(); code != cli.ExitNotFound || !strings.Contains(out, "hikyo account factor step-up") || strings.Contains(out, "hikyo dev session") {
		t.Fatalf("code=%d:\n%s", code, out)
	}
}

// The pinned values come from the checkout, so they are untrusted: control
// characters must not reach the terminal through the suggested command.
func TestDeveloperSessionNoteRendersUntrustedPinsSafely(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(refuseEverything))
	credential, _ := putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	useRealSessionToken(t, ios, credential.Origin)
	writeDevPin(t, ios.Workdir, `{"org":"acme","project":"shop\u001b[2Jx","env":"dev\u202eelopment"}`)
	cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"})
	var note string
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.HasPrefix(line, "hint: once signed in") {
			note = line
		}
	}
	// cmd.exe and PowerShell get a placeholder for the sanitized (quoted) pin.
	sanitized := `\x1b[2Jx`
	if runtime.GOOS == "windows" {
		sanitized = "--project TYPE-THE-VALUE"
	}
	if note == "" || strings.ContainsAny(note, "\x1b\u202e") || !strings.Contains(note, sanitized) {
		t.Fatalf("the note must quote the control characters, got %q", note)
	}
}

// A control character plus a substitution must stay literal in the pasted command:
// displaySafe's double quotes alone would still expand $().
func TestDeveloperSessionNoteShellQuotesControlBearingPins(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(refuseEverything))
	credential, _ := putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	useRealSessionToken(t, ios, credential.Origin)
	writeDevPin(t, ios.Workdir, `{"org":"acme","project":"shop$(printf INJECTED)\n","env":"development"}`)
	cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"})
	want := `--project '"shop$(printf INJECTED)\n"'`
	if runtime.GOOS == "windows" {
		want = "--project TYPE-THE-VALUE"
	}
	if out := stderr.String(); !strings.Contains(out, want) {
		t.Fatalf("the pin must be single-quoted after sanitizing:\n%s", out)
	}
}
