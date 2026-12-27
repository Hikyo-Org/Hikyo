package cli_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

func TestDeprecatedKeysWarnOnStderrOnly(t *testing.T) {
	names := newNameServer(t)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/environments/"+nameDevID+"/values") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"count":1,"items":[{"key_id":"`+nameKeyID+`","name":"OLD_HOST","classification":"config","set":false,"revealed":false,"deprecated":true}]}`)
			return
		}
		names.ServeHTTP(w, r)
	})
	ios, stdout, stderr := definitionsTestIO(t, handler)
	code := cli.Run(t.Context(), ios, []string{"values", "list", "-o", "json", "--org", "acme", "--project", "shop", "--env", "development", "--instance", "local"})
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "deprecated key(s): OLD_HOST") {
		t.Errorf("no warning on stderr: %s", stderr)
	}
	if strings.Contains(stdout.String(), "deprecated") {
		t.Errorf("the output carries the flag: %s", stdout)
	}
}

func TestKeyRenameListsWhoSeesTheNewNameFirst(t *testing.T) {
	names := newNameServer(t)
	var order []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/adapters"):
			order = append(order, "adapters")
			_, _ = io.WriteString(w, `{"items":[{"id":"adp_1","provider":"github","targets":[{"id":"adt_1","environment_id":"`+nameDevID+`","destination_owner":"acme","destination_name":"shop","keys":[{"key_id":"`+nameKeyID+`","name":"API_HOST","classification":"config"}]}]}]}`)
		case strings.HasSuffix(r.URL.Path, "/delivery-targets"):
			// A refusal is "not yours to see" and stays quiet.
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":"forbidden","message":"read required"}}`)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/name"):
			// A target that holds the key makes the server refuse.
			order = append(order, "rename")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":{"code":"conflict","message":"the key is pinned by an adapter target"}}`)
		default:
			names.ServeHTTP(w, r)
		}
	})
	ios, _, stderr := definitionsTestIO(t, handler)
	code := cli.Run(t.Context(), ios, []string{"key", "rename", "API_HOST", "--name", "API_URL", "--org", "acme", "--project", "shop", "--instance", "local"})
	if code == cli.ExitOK {
		t.Fatalf("a pinned key was renamed: %s", stderr)
	}
	if strings.Join(order, ",") != "adapters,rename" {
		t.Errorf("order = %v", order)
	}
	if !strings.Contains(stderr.String(), "adapter target adt_1: github acme/shop from development") {
		t.Errorf("stderr: %s", stderr)
	}
	if strings.Contains(stderr.String(), "could not list") {
		t.Errorf("a refusal was reported: %s", stderr)
	}
}
