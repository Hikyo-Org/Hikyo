package cli

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The server asks for the move's environments to cancel it, and for every active
// target's plus the moving one to replace a pending target route. Adapter reauth
// windows match on the exact set.
func TestAdapterMoveCeremonyNamesTheEnvironmentsTheServerAsksFor(t *testing.T) {
	for name, tt := range map[string]struct {
		args []string
		kind string
		want []string
	}{
		"cancel":                      {args: []string{"--cancel-move"}, kind: "target", want: []string{"env_prod"}},
		"resume origin":               {args: []string{"--origin", "https://api.github.example"}, kind: "origin", want: []string{"env_prod"}},
		"resume origin by credential": {args: []string{"credential"}, kind: "origin", want: []string{"env_prod"}},
		"replace target route": {kind: "target", args: []string{"--env", "env_prod", "--target", "tgt_one", "--kind", "repository", "--owner", "team", "--repo", "next", "--keys", "key_one"},
			want: []string{"env_prod", "env_staging"}},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/adapter-moves/mov_one"):
					_, _ = io.WriteString(w, `{"id":"mov_one","adapter_id":"adp_one","kind":"`+tt.kind+`","state":"attention_required","keep_remote":false,"pending_origin":"https://api.github.example","targets":[{"target_id":"tgt_one","environment_id":"env_prod","destination_kind":"repository","destination_owner":"team","destination_name":"old","visibility":"","selected_repository_ids":[],"name_prefix":"","key_ids":["key_one"],"jobs":[],"orphaned_names":[]}],"created_at":"2026-08-17T00:00:00Z"}`)
				case strings.HasSuffix(r.URL.Path, "/adapters/adp_one"):
					// The moving target is not active, so only its sibling is listed.
					_, _ = io.WriteString(w, `{"id":"adp_one","provider":"github-actions","origin":"https://api.github.com","state":"active","credential_present":true,"targets":[{"id":"tgt_two","adapter_id":"adp_one","environment_id":"env_staging","destination_kind":"repository","destination_owner":"team","destination_name":"other","destination_id":7,"name_prefix":"","generation":1,"state":"active","sync_status":"converged","failure_names":[]}]}`)
				case strings.HasSuffix(r.URL.Path, "/auth/cli-reauth/start"):
					var body struct {
						EnvironmentIDs []string `json:"environment_ids"`
					}
					if err := json.UnmarshalRead(r.Body, &body); err != nil {
						t.Error(err)
					}
					asked = body.EnvironmentIDs
					w.WriteHeader(http.StatusForbidden)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			dir := t.TempDir()
			st := &State{dir: dir}
			if err := st.Trust().Put(pinnedTestEntry("local", server)); err != nil {
				t.Fatal(err)
			}
			if err := st.PutSession(SessionArtifact{Instance: "local", Origin: server.URL, Token: "session-secret", SessionID: "ses_one", Principal: "usr_one", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			common := []string{"--instance", "local", "--org", "org_one", "--project", "prj_one", "--move", "mov_one"}
			args := append(append([]string{"adapter", "update", "adp_one"}, common...), tt.args...)
			if slices.Equal(tt.args, []string{"credential"}) {
				args = append([]string{"adapter", "credential", "set", "--adapter", "adp_one", "--stdin"}, common...)
			}
			Run(t.Context(), IO{
				Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr,
				Env: Env{Getenv: func(key string) string {
					switch key {
					case "HIKYO_STATE_DIR":
						return dir
					case "DISPLAY":
						return ":0"
					}
					return ""
				}},
				OpenURL: func(string) error { return nil },
			}, args)
			slices.Sort(asked)
			if !slices.Equal(asked, tt.want) {
				t.Fatalf("ceremony environments = %v, want %v: %s", asked, tt.want, stderr.String())
			}
		})
	}
}
