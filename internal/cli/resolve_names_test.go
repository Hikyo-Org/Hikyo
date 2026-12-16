package cli_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

const (
	nameOrgID   = "org_01989abc-def0-7123-8123-0000000000a1"
	nameProjID  = "prj_01989abc-def0-7123-8123-0000000000b1"
	nameDevID   = "env_01989abc-def0-7123-8123-0000000000c1"
	nameStageID = "env_01989abc-def0-7123-8123-0000000000c2"
	nameProdID  = "env_01989abc-def0-7123-8123-0000000000c3"
	nameKeyID   = "key_01989abc-def0-7123-8123-0000000000d1"
	nameProj3ID = "prj_01989abc-def0-7123-8123-0000000000b3"
	nameProj2ID = "prj_01989abc-def0-7123-8123-0000000000b2"
	nameDev2ID  = "env_01989abc-def0-7123-8123-0000000000c9"
	nameBase    = "/api/v1/orgs/" + nameOrgID + "/projects/" + nameProjID
)

// nameServer serves the hierarchy lists the resolver reads and records every
// other request as "METHOD path?query body".
type nameServer struct {
	mu       sync.Mutex
	requests []string
	lists    map[string]int
	envs     string
	raw      []string
	// failEnvList makes the environment list answer 403, as for a caller without read.
	failEnvList bool
}

func newNameServer(t *testing.T) *nameServer {
	t.Helper()
	cli.StrictIDShape(t)
	s := &nameServer{lists: map[string]int{}, envs: `{"count":3,"items":[` +
		`{"id":"` + nameDevID + `","name":"development","display_order":1,"created_at":"2026-01-01T00:00:00Z"},` +
		`{"id":"` + nameStageID + `","name":"staging","display_order":2,"created_at":"2026-01-01T00:00:00Z"},` +
		`{"id":"` + nameProdID + `","name":"production","display_order":3,"created_at":"2026-01-01T00:00:00Z"}]}`}
	// No path may carry a name where an ID belongs: the API addresses by ID, so a
	// raw name would be an API-contract failure on a real server.
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.raw) != 0 {
			t.Errorf("requests addressed an object by name: %q", s.raw)
		}
	})
	return s
}

// rawSegment reports a path whose org, project or environment segment is not an ID.
func rawSegment(path string) bool {
	parts := strings.Split(path, "/")
	for i := 0; i+1 < len(parts); i++ {
		prefix := map[string]string{"orgs": "org_", "projects": "prj_", "environments": "env_"}[parts[i]]
		if prefix != "" && parts[i+1] != "" && parts[i+1] != "order" && !strings.HasPrefix(parts[i+1], prefix) {
			return true
		}
	}
	return false
}

// listKey is the path for the GET routes the fake serves and "" for every other
// request, so a POST to a collection is recorded rather than answered as a list.
func listKey(r *http.Request) string {
	if r.Method == http.MethodGet {
		return r.URL.Path
	}
	return ""
}

func (s *nameServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rawSegment(r.URL.Path) {
		s.raw = append(s.raw, r.Method+" "+r.URL.Path)
	}
	w.Header().Set("Content-Type", "application/json")
	switch listKey(r) {
	case "/api/v1/me/orgs":
		s.lists["orgs"]++
		_, _ = io.WriteString(w, `{"count":1,"items":[{"id":"`+nameOrgID+`","name":"acme"}]}`)
	case "/api/v1/orgs":
		// listOrgs is instance-operator work: an ordinary member is refused.
		s.lists["operator-orgs"]++
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"forbidden","message":"instance-config required"}}`)
	case "/api/v1/orgs/" + nameOrgID + "/projects":
		s.lists["projects"]++
		_, _ = io.WriteString(w, `{"count":1,"items":[{"id":"`+nameProjID+`","name":"shop","created_at":"2026-01-01T00:00:00Z"},{"id":"`+nameProj2ID+`","name":"blog","created_at":"2026-01-01T00:00:00Z"},{"id":"`+nameProj3ID+`","name":"prj_web","created_at":"2026-01-01T00:00:00Z"}]}`)
	case nameBase + "/environments":
		s.lists["environments"]++
		if s.failEnvList {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":"forbidden","message":"read required"}}`)
			return
		}
		_, _ = io.WriteString(w, s.envs)
	case "/api/v1/orgs/" + nameOrgID + "/projects/" + nameProj2ID + "/environments":
		s.lists["environments2"]++
		_, _ = io.WriteString(w, `{"count":1,"items":[{"id":"`+nameDev2ID+`","name":"development","display_order":1,"created_at":"2026-01-01T00:00:00Z"}]}`)
	case nameBase + "/keys":
		s.lists["keys"]++
		_, _ = io.WriteString(w, `{"count":2,"items":[{"id":"`+nameKeyID+`","name":"API_HOST","classification":"config"},{"id":"key_01989abc-def0-7123-8123-0000000000d2","name":"DB_URL","classification":"config"}]}`)
	case "/api/v1/orgs/" + nameOrgID:
		_, _ = io.WriteString(w, `{"id":"`+nameOrgID+`","name":"acme","active":true,"origin":"manual","created_at":"2026-01-01T00:00:00Z"}`)
	case nameBase:
		_, _ = io.WriteString(w, `{"id":"`+nameProjID+`","name":"shop","created_at":"2026-01-01T00:00:00Z"}`)
	case nameBase + "/environments/" + nameDevID:
		_, _ = io.WriteString(w, `{"id":"`+nameDevID+`","name":"development","display_order":1,"created_at":"2026-01-01T00:00:00Z"}`)
	default:
		body, _ := io.ReadAll(r.Body)
		s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		switch {
		case strings.HasSuffix(r.URL.Path, "/values/diff"):
			_, _ = io.WriteString(w, `{"items":[],"left_environment_id":"`+nameDevID+`","right_environment_id":"`+nameProdID+`"}`)
		case strings.HasSuffix(r.URL.Path, "/values/copy"):
			_, _ = io.WriteString(w, `{"copied":[]}`)
		case strings.HasSuffix(r.URL.Path, "/keys/"+nameKeyID):
			_, _ = io.WriteString(w, `{"id":"`+nameKeyID+`","name":"API_HOST","classification":"config"}`)
		default:
			_, _ = io.WriteString(w, `{"count":0,"items":[]}`)
		}
	}
}

func (s *nameServer) saw(t *testing.T, want string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.requests {
		if strings.Contains(r, want) {
			return
		}
	}
	t.Fatalf("no request contains %q; requests=%q", want, s.requests)
}

func runNamed(t *testing.T, server *nameServer, args ...string) (int, string) {
	t.Helper()
	ios, _, stderr := definitionsTestIO(t, server)
	code := cli.Run(t.Context(), ios, append(args, "--instance", "local"))
	return code, stderr.String()
}

func TestValuesDiffAcceptsEnvironmentNames(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "values", "diff", "--org", "acme", "--project", "shop", "--left", "development", "--right", "production")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, "GET "+nameBase+"/values/diff?left="+nameDevID+"&right="+nameProdID)
	if server.lists["orgs"] != 1 || server.lists["projects"] != 1 || server.lists["environments"] != 1 {
		t.Fatalf("one list call per dimension, got %v", server.lists)
	}
}

func TestValuesCopyAcceptsEnvironmentNames(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "values", "copy", "--org", "acme", "--project", "shop",
		"--from", "development", "--to", "staging,production", "--keys", "DB_HOST")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"source_environment_id":"`+nameDevID+`"`)
	server.saw(t, `"destination_environment_ids":["`+nameStageID+`","`+nameProdID+`"]`)
}

func TestValuesDeclareAcceptsEnvironmentNames(t *testing.T) {
	server := newNameServer(t)
	ios, _, stderr := definitionsTestIO(t, server)
	ios.Stdin = strings.NewReader("info\n")
	code := cli.Run(t.Context(), ios, []string{"values", "declare", "LOG_LEVEL", "--org", "acme", "--project", "shop",
		"--envs", "development,staging", "--stdin", "--instance", "local"})
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"environment_ids":["`+nameDevID+`","`+nameStageID+`"]`)
}

func TestKeyVerbsAcceptKeyNames(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "key", "update", "API_HOST", "--deprecated", "--org", "acme", "--project", "shop")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, "PATCH "+nameBase+"/keys/"+nameKeyID)
}

func TestNamePinFileResolves(t *testing.T) {
	server := newNameServer(t)
	ios, _, stderr := definitionsTestIO(t, server)
	if err := os.WriteFile(filepath.Join(ios.Workdir, cli.PinFileName), []byte(`{"org":"acme","project":"shop","env":"development"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := cli.Run(t.Context(), ios, []string{"values", "list", "--instance", "local"}); code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, "GET "+nameBase+"/environments/"+nameDevID+"/values")
}

func TestIDsPassThroughWithoutLookups(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "values", "diff", "--org", nameOrgID, "--project", nameProjID, "--left", nameDevID, "--right", nameProdID)
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if len(server.lists) != 0 {
		t.Fatalf("IDs must not trigger lookups, got %v", server.lists)
	}
}

func TestUnknownAndAmbiguousNamesAreRefusedWithCandidates(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "values", "diff", "--org", "acme", "--project", "shop", "--left", "qa", "--right", "production")
	if code != cli.ExitNotFound || !strings.Contains(stderr, `env "qa" matches no env`) ||
		!strings.Contains(stderr, `"development" (`+nameDevID+`)`) || len(server.requests) != 0 {
		t.Fatalf("code=%d stderr=%s requests=%q", code, stderr, server.requests)
	}

	server = newNameServer(t)
	server.envs = strings.Replace(server.envs, `"name":"staging"`, `"name":"development"`, 1)
	code, stderr = runNamed(t, server, "values", "diff", "--org", "acme", "--project", "shop", "--left", "development", "--right", "production")
	if code != cli.ExitUsage || !strings.Contains(stderr, `env "development" is ambiguous`) ||
		!strings.Contains(stderr, nameDevID) || !strings.Contains(stderr, nameStageID) || len(server.requests) != 0 {
		t.Fatalf("code=%d stderr=%s requests=%q", code, stderr, server.requests)
	}
}

func TestPositionalHierarchyObjectsAcceptNames(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"org", "show", "acme"}, nameOrgID},
		{[]string{"project", "show", "shop", "--org", "acme"}, nameProjID},
		{[]string{"env", "show", "development", "--org", "acme", "--project", "shop"}, nameDevID},
	} {
		server := newNameServer(t)
		ios, stdout, stderr := definitionsTestIO(t, server)
		code := cli.Run(t.Context(), ios, append(tc.args, "--instance", "local", "-o", "json"))
		if code != cli.ExitOK || !strings.Contains(stdout.String(), tc.want) {
			t.Fatalf("%v: code=%d stdout=%s stderr=%s", tc.args, code, stdout, stderr)
		}
	}
}

func TestAccessRuleAddAcceptsNames(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
		"--in-project", "shop", "--only-env", "development", "--only-key", "API_HOST")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"projects":["`+nameProjID+`"]`)
	server.saw(t, `"environment":"`+nameDevID+`"`)
	server.saw(t, `"key":"`+nameKeyID+`"`)
}

func TestIncidentOpenAcceptsNames(t *testing.T) {
	server := newNameServer(t)
	if code, stderr := runNamed(t, server, "incident", "open", "--scope", "project", "--org", "acme", "--project", "shop"); code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `POST /api/v1/incidents`)
	server.saw(t, `"org":"`+nameOrgID+`"`)
	server.saw(t, `"project":"`+nameProjID+`"`)
}

func TestDEKVerbsAcceptNames(t *testing.T) {
	server := newNameServer(t)
	if code, stderr := runNamed(t, server, "reencrypt", "--org", "acme", "--project", "shop"); code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, "POST "+nameBase+"/reencrypt")
}

func TestAccessRuleResolvesEnvironmentsUnderEachProject(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
		"--in-project", "shop", "--in-project", "blog", "--only-env", "shop:development", "--only-env", "blog:development")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"environment":"`+nameDevID+`"`)
	server.saw(t, `"environment":"`+nameDev2ID+`"`)
	if strings.Count(stderr, `resolved names: env "development" is `) != 2 {
		t.Fatalf("each rule environment lookup must be announced: %s", stderr)
	}
	if server.lists["environments"] != 1 || server.lists["environments2"] != 1 {
		t.Fatalf("one env list per project, got %v", server.lists)
	}
}
