package cli

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
)

func TestSelfConfigApplyExposesGeneratedRetryKeyBeforePreparation(t *testing.T) {
	for _, failure := range []string{"prepare-error", "prepare-incomplete", "browser-error"} {
		t.Run(failure, func(t *testing.T) {
			var stderr bytes.Buffer
			var dispatchedKey, announcedBeforeDispatch string
			server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/instance/config":
					_, _ = io.WriteString(w, `{"owner_instance_id":"inst_one","managed":true,"generation":1,"binding":{"schema_version":1}}`)
				case "/api/v1/instance/config/apply":
					var request struct {
						IdempotencyKey string `json:"idempotency_key"`
					}
					if err := json.UnmarshalRead(r.Body, &request); err != nil {
						t.Error(err)
					}
					dispatchedKey = request.IdempotencyKey
					announcedBeforeDispatch = stderr.String()
					if failure == "prepare-error" {
						w.WriteHeader(http.StatusConflict)
						_, _ = io.WriteString(w, `{"code":"conflict"}`)
					} else if failure == "prepare-incomplete" {
						_, _ = io.WriteString(w, `{"job":{"prepared":false}}`)
					} else {
						_, _ = io.WriteString(w, `{"job":{"prepared":true}}`)
					}
				case "/api/v1/auth/cli-reauth/start":
					_, _ = io.WriteString(w, `{"state":"hik_1_hs_retry","expires_at":"2030-01-01T00:00:00Z"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			stateDir := t.TempDir()
			state := &State{dir: stateDir}
			if err := state.Trust().Put(pinnedTestEntry("local", server)); err != nil {
				t.Fatal(err)
			}
			if err := state.PutSession(SessionArtifact{Instance: "local", Origin: server.URL, Token: "session-secret", SessionID: "ses_one", Principal: "usr_one", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}
			ios := IO{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &stderr, Env: Env{Getenv: func(name string) string {
				if name == "HIKYO_STATE_DIR" {
					return stateDir
				}
				return ""
			}}, HostOS: "darwin", OpenURL: func(string) error { return errors.New("browser unavailable") }}
			err := runSelfConfig(t.Context(), ios, "apply", []string{"--instance", "local", "--revision", "2", "--expected-generation", "1"})
			if err == nil || dispatchedKey == "" || !strings.Contains(announcedBeforeDispatch, "--idempotency-key "+dispatchedKey) {
				t.Fatalf("retry key unavailable before durable preparation: key=%q err=%v stderr=%s", dispatchedKey, err, stderr.String())
			}
		})
	}
}

func TestRenderSelfConfigShowsLatestRevision(t *testing.T) {
	desired, latest := int64(2), int64(5)
	var out strings.Builder
	status := apigen.InstanceConfigStatus{OwnerInstanceId: "own_1", DesiredRevision: &desired, LatestRevision: &latest}
	if err := renderSelfConfig(IO{Stdout: &out}, FormatTable, status); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"LATEST REVISION", "2", "5"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("status lacks %q:\n%s", want, out.String())
		}
	}
}

// A headless host is refused before any durable request: no prepared job is
// created for a ceremony that cannot be approved here.
func TestSelfConfigApplyRefusesHeadlessBeforePreparing(t *testing.T) {
	var posts int
	server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			posts++
		}
		if r.URL.Path == "/api/v1/instance/config" {
			_, _ = io.WriteString(w, `{"owner_instance_id":"inst_one","managed":true,"generation":1,"binding":{"schema_version":1}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	stateDir := t.TempDir()
	state := &State{dir: stateDir}
	if err := state.Trust().Put(pinnedTestEntry("local", server)); err != nil {
		t.Fatal(err)
	}
	if err := state.PutSession(SessionArtifact{Instance: "local", Origin: server.URL, Token: "session-secret", SessionID: "ses_one", Principal: "usr_one", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	ios := IO{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &stderr, HostOS: "linux", Env: Env{Getenv: func(name string) string {
		if name == "HIKYO_STATE_DIR" {
			return stateDir
		}
		return ""
	}}}
	err := runSelfConfig(t.Context(), ios, "apply", []string{"--instance", "local", "--revision", "2", "--expected-generation", "1"})
	if err == nil || !strings.Contains(err.Error(), "no graphical session") || posts != 0 {
		t.Fatalf("err=%v posts=%d stderr=%s", err, posts, stderr.String())
	}
}

func TestSelfConfigCancelSendsThePendingJob(t *testing.T) {
	var cancelled string
	server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/instance/config":
			_, _ = io.WriteString(w, `{"owner_instance_id":"inst_one","managed":true,"generation":1,"job":{"id":"scj_one","state":"preparing","revision":2,"created_at":"2030-01-01T00:00:00Z"}}`)
		case "/api/v1/instance/config/apply/cancel":
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			cancelled = string(raw)
			_, _ = io.WriteString(w, `{"owner_instance_id":"inst_one","managed":true,"generation":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	stateDir := t.TempDir()
	state := &State{dir: stateDir}
	if err := state.Trust().Put(pinnedTestEntry("local", server)); err != nil {
		t.Fatal(err)
	}
	if err := state.PutSession(SessionArtifact{Instance: "local", Origin: server.URL, Token: "session-secret", SessionID: "ses_one", Principal: "usr_one", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	ios := IO{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard, Env: Env{Getenv: func(name string) string {
		if name == "HIKYO_STATE_DIR" {
			return stateDir
		}
		return ""
	}}}
	if err := runSelfConfig(t.Context(), ios, "cancel", []string{"--instance", "local"}); err != nil {
		t.Fatal(err)
	}
	if cancelled != `{"job_id":"scj_one"}` {
		t.Fatalf("cancel body = %q", cancelled)
	}
	// A retry names its job and leaves a later pending apply alone.
	if err := runSelfConfig(t.Context(), ios, "cancel", []string{"--instance", "local", "--job", "scj_earlier"}); err != nil {
		t.Fatal(err)
	}
	if cancelled != `{"job_id":"scj_earlier"}` {
		t.Fatalf("retried cancel body = %q", cancelled)
	}
	for sub, args := range map[string][]string{"cancel": {"--job", ""}, "status": {"--job", "scj_one"}} {
		cancelled = ""
		if err := runSelfConfig(t.Context(), ios, sub, append([]string{"--instance", "local"}, args...)); err == nil || cancelled != "" {
			t.Fatalf("%s %q = %v, sent %q", sub, args, err, cancelled)
		}
	}
}

func TestApplyResult(t *testing.T) {
	cancelled := "cancelled"
	for _, test := range []struct {
		state apigen.InstanceConfigJobState
		want  string
	}{
		{apigen.InstanceConfigJobStatePreparing, "retry with --idempotency-key key-1"},
		{apigen.InstanceConfigJobStateFailed, "did not commit: cancelled"},
		{apigen.InstanceConfigJobStatePending, ""},
		{apigen.InstanceConfigJobStatePartial, ""},
		{apigen.InstanceConfigJobStateCompleted, ""},
	} {
		err := applyResult(IO{Stderr: io.Discard}, &apigen.InstanceConfigJob{State: test.state, Error: &cancelled}, "key-1")
		if (test.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%s: %v", test.state, err)
		}
	}
	if err := applyResult(IO{}, nil, "key-1"); err != nil {
		t.Fatal(err)
	}
}

// The whole apply command, browser handoff included: a final answer that did
// not commit fails, and the earlier read's job error does not survive into the
// answer of one that did.
func TestSelfConfigApplyReportsItsFinalAnswer(t *testing.T) {
	for _, test := range []struct{ name, retried, job, want string }{
		{"committed", "", `{"id":"scj_two","state":"pending","revision":2}`, ""},
		{"turned partial meanwhile", "", `{"id":"scj_two","state":"partial","revision":2}`, ""},
		{"ended meanwhile", "", `{"id":"scj_two","state":"failed","revision":2,"error":"preparation_timeout"}`, "did not commit: preparation_timeout"},
		{"still preparing", "", `{"id":"scj_two","state":"preparing","revision":2}`, "retry with --idempotency-key"},
		// A retry with the key of a finished apply asks for no authorization.
		{"retry of a committed apply", `{"id":"scj_two","state":"completed","revision":2,"generation":2}`, "", ""},
		{"retry of a pending apply", `{"id":"scj_two","state":"pending","revision":2,"generation":2}`, "", ""},
		{"retry of a restored deployment", `{"id":"scj_two","state":"partial","revision":2,"deployment_restored":true}`, "", "its deployment was restored"},
		{"retry during a deployment restore", `{"id":"scj_two","state":"partial","revision":2,"deployment_restore_pending":true}`, "", "its deployment is being restored"},
		{"retry of an apply the configuration has moved past", `{"id":"scj_two","state":"completed","revision":2,"generation":1}`, "", ""},
		{"retry after a backup restore", `{"id":"scj_two","state":"completed","revision":2,"generation":2},"state":"recovery_required"`, "", "has been restored since"},
		{"retry of a partial apply", `{"id":"scj_two","state":"partial","revision":2,"generation":2}`, "", ""},
		{"retry of a superseded apply", `{"id":"scj_two","state":"failed","revision":2,"error":"superseded"}`, "", "committed but was only partly applied when a later apply was started"},
		{"retry of a restored apply", `{"id":"scj_two","state":"failed","revision":2,"error":"restored"}`, "", "the apply ended: restored"},
		{"retry of a recovered apply", `{"id":"scj_two","state":"failed","revision":2,"error":"recovered"}`, "", "the apply ended: recovered"},
		{"retry of a cancelled apply", `{"id":"scj_two","state":"failed","revision":2,"error":"cancelled"}`, "", "did not commit: cancelled"},
	} {
		t.Run(test.name, func(t *testing.T) {
			const handoff = "hik_1_hs_apply"
			var callbackURI string
			server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/instance/config":
					_, _ = io.WriteString(w, `{"owner_instance_id":"inst_one","managed":true,"generation":1,"binding":{"schema_version":1},"job":{"id":"scj_one","state":"failed","error":"cancelled"}}`)
				case "/api/v1/instance/config/apply":
					var request struct {
						PrepareOnly bool `json:"prepare_only"`
					}
					if err := json.UnmarshalRead(r.Body, &request); err != nil {
						t.Error(err)
					}
					if request.PrepareOnly && test.retried != "" {
						_, _ = io.WriteString(w, `{"owner_instance_id":"inst_one","managed":true,"generation":2,"job":`+test.retried+`}`)
						return
					}
					if test.retried != "" {
						t.Error("a finished apply was sent again")
					}
					if request.PrepareOnly {
						_, _ = io.WriteString(w, `{"job":{"id":"scj_two","state":"preparing","prepared":true}}`)
						return
					}
					_, _ = io.WriteString(w, `{"owner_instance_id":"inst_one","managed":true,"generation":2,"job":`+test.job+`}`)
				case "/api/v1/auth/cli-reauth/start":
					if test.retried != "" {
						t.Error("a finished apply asked for authorization")
					}
					var body struct {
						RedirectURI string `json:"redirect_uri"`
					}
					if err := json.UnmarshalRead(r.Body, &body); err != nil {
						t.Error(err)
					}
					callbackURI = body.RedirectURI
					_, _ = io.WriteString(w, `{"state":"`+handoff+`","expires_at":"2030-01-01T00:00:00Z"}`)
				case "/api/v1/auth/cli-reauth/redeem":
					_, _ = io.WriteString(w, `{"session_id":"ses_new","session_token":"rotated","windows":[]}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			stateDir := t.TempDir()
			state := &State{dir: stateDir}
			if err := state.Trust().Put(pinnedTestEntry("local", server)); err != nil {
				t.Fatal(err)
			}
			if err := state.PutSession(SessionArtifact{Instance: "local", Origin: server.URL, Token: "session-secret", SessionID: "ses_one", Principal: "usr_one", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			ios := IO{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr, HostOS: "darwin", Env: Env{Getenv: func(name string) string {
				if name == "HIKYO_STATE_DIR" {
					return stateDir
				}
				return ""
			}}, OpenURL: func(string) error {
				go func() {
					callback, err := http.NewRequestWithContext(t.Context(), http.MethodGet, callbackURI+"?code=hik_1_hc_apply&state="+handoff, nil)
					if err != nil {
						t.Error(err)
						return
					}
					response, err := http.DefaultClient.Do(callback)
					if err == nil {
						_ = response.Body.Close()
					}
				}()
				return nil
			}}
			// A retry renders the table, which must name the retried job's state.
			format := "json"
			if test.retried != "" {
				format = "table"
			}
			err := runSelfConfig(t.Context(), ios, "apply", []string{"--instance", "local", "--revision", "2", "--expected-generation", "1", "-o", format})
			if test.want != "" {
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("apply = %v, want %q", err, test.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			partial := strings.Contains(test.retried+test.job, `"state":"partial"`) && !strings.Contains(test.retried, "deployment_restored")
			if got := strings.Contains(stderr.String(), "has changed since"); got != strings.Contains(test.retried, `"generation":1`) {
				t.Fatalf("changed note = %v: %s", got, stderr.String())
			}
			if got := strings.Contains(stderr.String(), "only partially applied"); got != partial {
				t.Fatalf("partial note = %v: %s", got, stderr.String())
			}
			if test.retried != "" {
				var job apigen.InstanceConfigJob
				// Some fixtures append a top-level member after the job object.
				object := test.retried[:strings.Index(test.retried, "}")+1]
				if err := json.Unmarshal([]byte(object), &job); err != nil {
					t.Fatal(err)
				}
				// JOB STATE is the last column of the one row.
				if out := stdout.String(); !strings.Contains(out, "JOB STATE") || !strings.HasSuffix(strings.TrimSpace(out), string(job.State)) {
					t.Fatalf("retry table hides the job state %q: %s", job.State, out)
				}
			} else if out := stdout.String(); !strings.Contains(out, "scj_two") || strings.Contains(out, "cancelled") {
				t.Fatalf("answer mixed with the earlier read: %s", out)
			}
		})
	}
}

func TestRenderSelfConfigShowsTheRetriedJobState(t *testing.T) {
	var out strings.Builder
	status := apigen.InstanceConfigStatus{OwnerInstanceId: "own_1", State: apigen.InstanceConfigStatusStatePending}
	if err := renderSelfConfig(IO{Stdout: &out}, FormatTable, status, apigen.InstanceConfigJob{State: apigen.InstanceConfigJobStateCompleted}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"JOB STATE", "completed", "pending"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("retry table lacks %q:\n%s", want, out.String())
		}
	}
}

// A headless retry of a finished apply is answered by a lookup that creates
// nothing; an unfinished or unknown one, or an older server, keeps the refusal
// (#2320).
func TestSelfConfigHeadlessRetryOfAFinishedApply(t *testing.T) {
	for name, tc := range map[string]struct {
		revision, posts int
		reply           string
		status          int
		want            string
	}{
		"completed":    {revision: api.Revision, posts: 1, status: http.StatusAccepted, reply: `{"owner_instance_id":"inst_one","managed":true,"generation":2,"job":{"id":"scj_one","state":"completed","revision":2,"generation":2}}`},
		"preparing":    {revision: api.Revision, posts: 1, status: http.StatusAccepted, reply: `{"job":{"state":"preparing"}}`, want: "no graphical session"},
		"unknown key":  {revision: api.Revision, posts: 1, status: http.StatusNotFound, reply: `{"code":"not_found"}`, want: "no graphical session"},
		"older server": {revision: lookupOnlyRevision - 1, want: "no graphical session"},
	} {
		t.Run(name, func(t *testing.T) {
			posts := 0
			server := newFixtureServerAt(tc.revision, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/v1/instance/config" {
					_, _ = io.WriteString(w, `{"owner_instance_id":"inst_one","managed":true,"generation":2,"binding":{"schema_version":1}}`)
					return
				}
				posts++
				raw, err := io.ReadAll(r.Body)
				if err != nil || !strings.Contains(string(raw), `"lookup_only":true`) || strings.Contains(string(raw), "prepare_only") {
					t.Errorf("request %s %v", raw, err)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer server.Close()
			stateDir := t.TempDir()
			state := &State{dir: stateDir}
			if err := state.Trust().Put(pinnedTestEntry("local", server)); err != nil {
				t.Fatal(err)
			}
			if err := state.PutSession(SessionArtifact{Instance: "local", Origin: server.URL, Token: "session-secret", SessionID: "ses_one", Principal: "usr_one", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}
			var stdout strings.Builder
			ios := IO{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: io.Discard, HostOS: "linux", Env: Env{Getenv: func(name string) string {
				if name == "HIKYO_STATE_DIR" {
					return stateDir
				}
				return ""
			}}}
			err := runSelfConfig(t.Context(), ios, "apply", []string{"--instance", "local", "--revision", "2", "--expected-generation", "1", "--idempotency-key", "k1"})
			if posts != tc.posts {
				t.Fatalf("posts=%d err=%v", posts, err)
			}
			if tc.want == "" && (err != nil || !strings.Contains(stdout.String(), "completed")) || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err=%v out=%s", err, stdout.String())
			}
		})
	}
}
