package cli

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/clientauth"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// A project-scope reveal grant to a machine runs the ceremony over every
// environment the server names, one added between two refusals included, and
// the server writes it only once all are covered (#1821).
func TestProjectRevealGrantCoversEveryNamedEnvironment(t *testing.T) {
	projectGrant(t, false, "add", "--capability", "reveal")
}

// A template goes through the same ceremonies (#1821).
func TestProjectTemplateGrantCoversEveryNamedEnvironment(t *testing.T) {
	projectGrant(t, false, "template", "--template", "viewer")
}

// A window that ran out before the last one opened is said so, not looped over.
func TestProjectRevealGrantSaysWhenAWindowNoLongerCounts(t *testing.T) {
	projectGrant(t, true, "add", "--capability", "reveal")
}

func projectGrant(t *testing.T, windowsExpire bool, verb string, flags ...string) {
	// The server's view: a grant is written only when every environment has a window.
	environments := []string{"env_a", "env_b"}
	var opened []string
	grants := 0
	bearer := "fixture-human"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if got := r.Header.Get("Authorization"); r.URL.Path != api.PathPrefix+"/meta" && got != "Bearer "+bearer {
			t.Errorf("%s %s sent %q, want the newest session token", r.Method, r.URL.Path, got)
		}
		switch {
		case r.URL.Path == api.PathPrefix+"/meta":
			_ = jsonwire.Encode(w, apigen.Meta{ServerVersion: "fixture-current", ApiRevision: api.Revision})
		case strings.HasSuffix(r.URL.Path, "/reveal-window"):
			_ = jsonwire.Encode(w, apigen.RevealWindow{CanReveal: true, EffectiveWindowSeconds: 300, TotpOffered: true})
		case r.URL.Path == api.PathPrefix+"/auth/totp":
			_ = jsonwire.Encode(w, apigen.TotpStatus{Confirmed: true})
		case r.URL.Path == api.PathPrefix+"/auth/reauth/totp":
			var body struct {
				EnvironmentID string `json:"environment_id"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil {
				t.Error(err)
			}
			opened = append(opened, body.EnvironmentID)
			if len(opened) == 1 {
				environments = append(environments, "env_new")
			}
			if windowsExpire {
				opened = opened[len(opened)-1:]
			}
			token := fmt.Sprintf("hik_1_cli_rotated-grant-%d", len(opened))
			bearer = token
			_ = jsonwire.Encode(w, apigen.ReauthResult{EnvironmentId: apigen.ID(body.EnvironmentID), SessionId: "ses_rotated", SessionToken: &token,
				WindowExpires: apigen.Timestamp(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))})
		case r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/grants") || strings.HasSuffix(r.URL.Path, "/grants/template")):
			for _, env := range environments {
				if !slices.Contains(opened, env) {
					detail := "reauthenticate over the environments this operation makes reachable, then retry (" + env + ")"
					var body apigen.Error
					body.Error.Code, body.Error.Message, body.Error.Detail = apigen.ErrorCodeConflict, "conflict", &detail
					w.WriteHeader(http.StatusConflict)
					_ = jsonwire.Encode(w, body)
					return
				}
			}
			grants++
			w.WriteHeader(http.StatusCreated)
			result := apigen.GrantResult{GrantId: "grt_1", Capability: "reveal", Outcome: api.GrantOutcomeCreated()}
			if strings.HasSuffix(r.URL.Path, "/template") {
				_ = jsonwire.Encode(w, apigen.GrantResultList{Items: []apigen.GrantResult{result}, Count: 1})
				return
			}
			_ = jsonwire.Encode(w, result)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	st, stateDir := machineState(t, srv.URL, SPKIFingerprint(srv.Certificate()))
	if err := st.PutSession(SessionArtifact{Instance: "local", Origin: srv.URL, Token: "fixture-human", SessionID: "ses_fixture", Principal: "usr_fixture", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	ios, stdout, stderr := composeIO(stateDir, t.TempDir(), "", nil)
	ios.ReadPassword = func(string) (string, error) { return "123456", nil }
	code := Run(t.Context(), ios, append([]string{"access", "grant", verb, "--principal", "mch_one",
		"--instance", "local", "--org", "org_one", "--project", "prj_one"}, flags...))
	if windowsExpire {
		if code != ExitRefused || grants != 0 || !strings.Contains(stderr.String(), "no longer counted") {
			t.Fatalf("exit=%d grants=%d; %s", code, grants, stderr)
		}
		return
	}
	if code != ExitOK || grants != 1 || !slices.Equal(opened, []string{"env_a", "env_b", "env_new"}) {
		t.Fatalf("exit=%d grants=%d opened=%v; %s%s", code, grants, opened, stdout, stderr)
	}
}

// A rotation from an older session never takes the slot back from a login that
// happened while the command was waiting for a code.
func TestRefreshSessionLeavesALaterLoginAlone(t *testing.T) {
	ios, _, _ := composeIO(t.TempDir(), t.TempDir(), "", nil)
	st, err := NewState(ios.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSession(SessionArtifact{Instance: "local", Token: "later-login"}); err != nil {
		t.Fatal(err)
	}
	for previous, want := range map[string]string{"older": "later-login", "later-login": "rotated"} {
		if err := st.RefreshSession(previous, SessionArtifact{Instance: "local", Token: "rotated"}); err != nil {
			t.Fatal(err)
		}
		sessions, err := st.Sessions()
		if err != nil || sessions["local"].Token != want {
			t.Fatalf("refresh from %q: token %q %v, want %q", previous, sessions["local"].Token, err, want)
		}
		if err := st.PutSession(SessionArtifact{Instance: "local", Token: "later-login"}); err != nil {
			t.Fatal(err)
		}
	}
}

// A browser handoff takes the session by value, so a second approval in one
// command starts from a stale copy and still has to store its token.
func TestTwoBrowserRotationsKeepTheNewestToken(t *testing.T) {
	state := &State{dir: t.TempDir()}
	artifact := SessionArtifact{Instance: "local", Origin: "https://h.example", Token: "t0"}
	if err := state.PutSession(artifact); err != nil {
		t.Fatal(err)
	}
	client := &Client{Bearer: "t0"}
	for _, token := range []string{"t1", "t2"} {
		if err := storeRotatedSession(client, state, artifact, clientauth.RotatedSession{Token: token, SessionID: "ses_" + token}); err != nil {
			t.Fatal(err)
		}
	}
	sessions, err := state.Sessions()
	if err != nil || sessions["local"].Token != "t2" || client.Bearer != "t2" {
		t.Fatalf("stored %q, live %q, %v", sessions["local"].Token, client.Bearer, err)
	}
}

// An account change takes the slot from the same account, whose other sessions
// it ended, and never from another account that signed in meanwhile.
func TestAccountChangeSessionReplacement(t *testing.T) {
	for _, c := range []struct{ stored, want string }{
		{"usr_a", "replacement"}, // a login the change revoked, or an equal later one
		{"usr_b", "other-login"}, // somebody else signed in
	} {
		state := &State{dir: t.TempDir()}
		if err := state.PutSession(SessionArtifact{Instance: "local", Principal: c.stored, Token: "other-login"}); err != nil {
			t.Fatal(err)
		}
		if err := state.ReplaceAccountSession(SessionArtifact{Instance: "local", Principal: "usr_a", Token: "replacement"}); err != nil {
			t.Fatal(err)
		}
		sessions, err := state.Sessions()
		if err != nil || sessions["local"].Token != c.want {
			t.Errorf("stored %s: token %q %v, want %q", c.stored, sessions["local"].Token, err, c.want)
		}
	}
}
