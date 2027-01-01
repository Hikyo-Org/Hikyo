package cli_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

const draftVersion = "ver_01989abc-def0-7123-8123-0000000000e1"

// valuesOutputServer answers the value routes under test and defers every
// hierarchy list to the name server.
type valuesOutputServer struct {
	names     *nameServer
	pending   string // body of GET .../pending; "" answers 403
	cellClass string
	findings  string // JSON for the declare response's "findings" member, when set
	copyFails int    // status of a copy that fails after its first destination committed

	signalsQuery string // the raw query of the last signals read
}

func (s *valuesOutputServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	env := nameBase + "/environments/" + nameDevID
	w.Header().Set("Content-Type", "application/json")
	cell := `{"key_id":"` + nameKeyID + `","name":"LOG_LEVEL","classification":"` + s.cellClass + `","set":false,"revealed":false}`
	switch {
	case r.Method == http.MethodGet && r.URL.Path == env+"/values/LOG_LEVEL":
		_, _ = io.WriteString(w, cell)
	case r.Method == http.MethodPost && r.URL.Path == env+"/values/LOG_LEVEL/reveal":
		_, _ = io.WriteString(w, `{"key_id":"`+nameKeyID+`","name":"LOG_LEVEL","classification":"secret","set":true,"revealed":true,"value":"s3cret"}`)
	case r.Method == http.MethodGet && r.URL.Path == env+"/pending":
		if s.pending == "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":"forbidden","message":"read required"}}`)
			return
		}
		_, _ = io.WriteString(w, s.pending)
	case r.Method == http.MethodGet && r.URL.Path == env+"/signals":
		// Answers every cell either way, as a server without `sparse` does.
		s.signalsQuery = r.URL.RawQuery
		_, _ = io.WriteString(w, `{"environment_id":"`+nameDevID+`","revision":3,"cells":[`+
			`{"key_id":"`+nameKeyID+`","name":"LOG_LEVEL","classification":"config","pending_version_id":"`+draftVersion+`","pending_operation":"set","pending_by_others":false},`+
			`{"key_id":"key_01989abc-def0-7123-8123-0000000000d2","name":"IDLE","classification":"config","pending_by_others":false}]}`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/values/declare"):
		_, _ = io.WriteString(w, `{"count":2,"items":[`+
			`{"key_id":"`+nameKeyID+`","name":"LOG_LEVEL","classification":"`+s.cellClass+`","set":true,"revealed":false},`+
			`{"key_id":"`+nameKeyID+`","name":"LOG_LEVEL","classification":"`+s.cellClass+`","set":true,"revealed":false}]`+s.findings+`}`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/values/copy"):
		done := `{"copied":[{"key":"LOG_LEVEL","destination_environment_id":"` + nameStageID + `"}]`
		if s.copyFails != 0 {
			code := map[int]string{http.StatusConflict: "conflict", http.StatusNotFound: "not_found"}[s.copyFails]
			w.WriteHeader(s.copyFails)
			_, _ = io.WriteString(w, `{"error":{"code":"`+code+`","message":"refused","partial_copy":`+done+
				`,"findings":[{"rule_id":"aws-access-token","surface":"value_write","locator":"LOG_LEVEL"}]}}}`)
			return
		}
		_, _ = io.WriteString(w, done+`}`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/environments/clone"):
		_, _ = io.WriteString(w, `{"environment":{"id":"`+nameStageID+`","name":"staging","display_order":2,"created_at":"2026-01-01T00:00:00Z"},`+
			`"copied":["API_HOST","DB_URL"],"uncopied_secrets":["TOKEN"]}`)
	default:
		s.names.ServeHTTP(w, r)
	}
}

func runValues(t *testing.T, srv *valuesOutputServer, stdin string, args ...string) (stdout, stderr string) {
	t.Helper()
	srv.names = newNameServer(t)
	ios, out, errBuf := definitionsTestIO(t, srv)
	ios.Stdin = strings.NewReader(stdin)
	if code := cli.Run(t.Context(), ios, append(args, "--org", "acme", "--project", "shop", "--instance", "local")); code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, errBuf)
	}
	return out.String(), errBuf.String()
}

func draftBody(operation string, revealed bool, value string) string {
	return classedDraftBody("config", operation, revealed, value)
}

func classedDraftBody(class, operation string, revealed bool, value string) string {
	body := `{"count":1,"items":[{"version_id":"` + draftVersion + `","key_id":"` + nameKeyID + `","name":"LOG_LEVEL","classification":"` + class + `",` +
		`"operation":"` + operation + `","staged_from_revision":3,"created_at":"2026-01-01T00:00:00Z","revealed":`
	if revealed {
		return body + `true,"value":"` + value + `"}]}`
	}
	return body + `false}]}`
}

func TestValuesGetShowsThePendingDraft(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "config", pending: draftBody("set", true, "debug")}
	out, _ := runValues(t, srv, "", "values", "get", "LOG_LEVEL", "--env", "development")
	if !strings.Contains(out, "DRAFT") || !strings.Contains(out, "set debug [staged "+draftVersion+", not live]") {
		t.Fatalf("table does not show the draft:\n%s", out)
	}
	out, _ = runValues(t, srv, "", "values", "get", "LOG_LEVEL", "--env", "development", "-o", "json")
	if !strings.Contains(out, `"pending_draft"`) || !strings.Contains(out, draftVersion) || !strings.Contains(out, `"value": "debug"`) {
		t.Fatalf("json does not carry the draft:\n%s", out)
	}
}

// A draft is a stored value: Render does not clean it, so its line break stays.
func TestValuesGetKeepsAMultiLineDraftExact(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "config", pending: draftBody("set", true, `one\n\ttwo`)}
	out, _ := runValues(t, srv, "", "values", "get", "LOG_LEVEL", "--env", "development")
	if !strings.Contains(out, "set one\n") || !strings.Contains(out, "two [staged "+draftVersion) {
		t.Fatalf("the draft was altered:\n%q", out)
	}
}

func TestValuesGetClearedDraftAndSecretDraftCarryNoValue(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "secret", pending: draftBody("unset", false, "")}
	out, _ := runValues(t, srv, "", "values", "get", "LOG_LEVEL", "--env", "development")
	if !strings.Contains(out, "unset [staged "+draftVersion+", not live]") {
		t.Fatalf("a staged clear is not shown:\n%s", out)
	}
}

func TestValuesGetSecretSetDraftNeverPrintsMaterial(t *testing.T) {
	// Defense in depth: even a server that wrongly sends the plaintext of a
	// secret draft must not get it printed.
	srv := &valuesOutputServer{cellClass: "secret", pending: classedDraftBody("secret", "set", true, "hunter2")}
	out, _ := runValues(t, srv, "", "values", "get", "LOG_LEVEL", "--env", "development")
	if !strings.Contains(out, "set [staged "+draftVersion+", not live]") || strings.Contains(out, "hunter2") {
		t.Fatalf("a secret set draft shows its operation and version only:\n%s", out)
	}
	out, _ = runValues(t, srv, "", "values", "get", "LOG_LEVEL", "--env", "development", "-o", "json")
	_, draft, ok := strings.Cut(out, `"pending_draft"`)
	if !ok || strings.Contains(draft, `"value"`) || strings.Contains(out, "hunter2") {
		t.Fatalf("a secret draft in json must carry no value member:\n%s", out)
	}
}

func TestValuesGetWithoutADraftKeepsTheCellShape(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "config", pending: `{"count":0,"items":[]}`}
	out, _ := runValues(t, srv, "", "values", "get", "LOG_LEVEL", "--env", "development")
	if strings.Contains(out, "DRAFT") {
		t.Fatalf("no draft, no DRAFT column:\n%s", out)
	}
	out, _ = runValues(t, srv, "", "values", "get", "LOG_LEVEL", "--env", "development", "-o", "json")
	if strings.Contains(out, "pending_draft") {
		t.Fatalf("no draft, no pending_draft member:\n%s", out)
	}
}

func TestValuesGetSurvivesADraftLookupRefusal(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "config"}
	out, errText := runValues(t, srv, "", "values", "get", "LOG_LEVEL", "--env", "development")
	if !strings.Contains(out, "LOG_LEVEL") || !strings.Contains(errText, "could not check for a pending draft") {
		t.Fatalf("out=%s stderr=%s", out, errText)
	}
}

func TestValuesPendingListsOnlyDrafts(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "config"}
	out, _ := runValues(t, srv, "", "values", "pending", "--env", "development")
	if !strings.Contains(out, "LOG_LEVEL") || strings.Contains(out, "IDLE") {
		t.Fatalf("pending must list only drafted keys:\n%s", out)
	}
	if srv.signalsQuery != "sparse=true" {
		t.Fatalf("the draft-only table asked for %q, want the sparse form", srv.signalsQuery)
	}
	out, _ = runValues(t, srv, "", "values", "pending", "--env", "development", "--all")
	if !strings.Contains(out, "LOG_LEVEL") || !strings.Contains(out, "IDLE") {
		t.Fatalf("--all must list every key:\n%s", out)
	}
	if srv.signalsQuery != "" {
		t.Fatalf("--all asked for %q, want every cell", srv.signalsQuery)
	}
	// Pollers read the full signal set from json; it must not be thinned.
	out, _ = runValues(t, srv, "", "values", "pending", "--env", "development", "-o", "json")
	if !strings.Contains(out, "IDLE") || !strings.Contains(out, "LOG_LEVEL") {
		t.Fatalf("json must carry every cell's signals:\n%s", out)
	}
	if srv.signalsQuery != "" {
		t.Fatalf("-o json asked for %q, want every cell", srv.signalsQuery)
	}
}

func TestValuesDeclareNamesEnvironmentsAndSaysLive(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "config"}
	out, errText := runValues(t, srv, "  info  \n", "values", "declare", "LOG_LEVEL", "--envs", "development,staging", "--stdin")
	// The stored value is the trimmed one; the table shows what was stored.
	for _, want := range []string{"ENVIRONMENT", nameDevID + " (development)", nameStageID + " (staging)", " info ", "live"} {
		if !strings.Contains(out, want) {
			t.Fatalf("declare output lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(errText, "live now") || !strings.Contains(errText, "development") {
		t.Fatalf("declare must say it is live: %s", errText)
	}

	srv.cellClass = "secret"
	out, _ = runValues(t, srv, "hunter2\n", "values", "declare", "LOG_LEVEL", "--envs", "development,staging", "--stdin")
	if strings.Contains(out, "hunter2") {
		t.Fatalf("a declared secret must never print:\n%s", out)
	}
}

func TestValuesDeclareWithholdsScannerFlaggedValue(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "config",
		findings: `,"findings":[{"rule_id":"aws-access-token","surface":"value","locator":"` + nameKeyID + `"}]`}
	out, errText := runValues(t, srv, "AKIAIOSFODNN7EXAMPLE\n", "values", "declare", "LOG_LEVEL", "--envs", "development,staging", "--stdin")
	if strings.Contains(out, "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("a scanner-flagged value must not print:\n%s", out)
	}
	if !strings.Contains(errText, "secret-scanning warning") {
		t.Fatalf("the warning must still reach stderr: %s", errText)
	}
}

func TestValuesCopyNamesDestinationsAndSaysLive(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "config"}
	out, errText := runValues(t, srv, "", "values", "copy", "--from", "development", "--to", "staging", "--keys", "LOG_LEVEL")
	if !strings.Contains(out, nameStageID+" (staging)") || !strings.Contains(out, "live") {
		t.Fatalf("copy output:\n%s", out)
	}
	if !strings.Contains(errText, "live now") || !strings.Contains(errText, "(development)") {
		t.Fatalf("copy must say it is live and name the source: %s", errText)
	}
}

func TestValuesCopyPartFailureSaysWhatIsLive(t *testing.T) {
	for _, tc := range []struct{ status, exit int }{
		{http.StatusConflict, cli.ExitRefused},
		{http.StatusNotFound, cli.ExitNotFound},
	} {
		srv := &valuesOutputServer{cellClass: "config", copyFails: tc.status}
		srv.names = newNameServer(t)
		ios, out, errBuf := definitionsTestIO(t, srv)
		code := cli.Run(t.Context(), ios, []string{"values", "copy", "--from", "development", "--to", "staging", "--keys", "LOG_LEVEL",
			"--org", "acme", "--project", "shop", "--instance", "local"})
		if code != tc.exit || out.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%s", code, out, errBuf)
		}
		for _, want := range []string{"1 value(s) were already copied and are live", "LOG_LEVEL in ", "(staging)", "aws-access-token"} {
			if !strings.Contains(errBuf.String(), want) {
				t.Errorf("status %d: stderr lacks %q:\n%s", tc.status, want, errBuf)
			}
		}
	}
}

func TestEnvCreateCloneFromPrintsCopiedKeysAndSnapshotNote(t *testing.T) {
	srv := &valuesOutputServer{cellClass: "config"}
	out, errText := runValues(t, srv, "", "env", "create", "--name", "staging", "--clone-from", nameDevID)
	if !strings.Contains(out, "staging") {
		t.Fatalf("stdout keeps the environment row:\n%s", out)
	}
	for _, want := range []string{"copied 2 keys into", "API_HOST, DB_URL", "TOKEN",
		"snapshot: later changes to " + nameDevID + " (development) do not propagate"} {
		if !strings.Contains(errText, want) {
			t.Fatalf("clone stderr lacks %q:\n%s", want, errText)
		}
	}
}

func TestValuesGetClipboardReportsADraftWithoutLeakingTheCopy(t *testing.T) {
	srv := &valuesOutputServer{names: newNameServer(t), cellClass: "secret", pending: classedDraftBody("secret", "set", false, "")}
	ios, out, errBuf := definitionsTestIO(t, srv)
	var copied string
	ios.PrepareClipboard = func() (func(context.Context, string) error, error) {
		return func(_ context.Context, value string) error { copied = value; return nil }, nil
	}
	code := cli.Run(t.Context(), ios, []string{"values", "get", "LOG_LEVEL", "--reveal", "--clipboard",
		"--org", "acme", "--project", "shop", "--env", "development", "--instance", "local"})
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, errBuf)
	}
	if copied != "s3cret" || out.Len() != 0 || strings.Contains(errBuf.String(), "s3cret") {
		t.Fatalf("copied=%q stdout=%q stderr=%q", copied, out, errBuf)
	}
	if !strings.Contains(errBuf.String(), "a draft is pending (set [staged "+draftVersion+", not live])") {
		t.Fatalf("the draft is not reported:\n%s", errBuf)
	}
}
