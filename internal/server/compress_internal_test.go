package server

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// reviewedGzipShapes records the review behind gzipOperations: every operation
// that may be compressed, with the full shape of its 200 response. Before
// changing an entry, confirm that no member can hold a secret or config value,
// credential, session or CSRF artifact, receipt or token.
var reviewedGzipShapes = map[string]string{
	"getEnvironmentSignals": "{cells{changed_in_revision classification key_id name pending_by_others pending_operation pending_version_id} environment_id revision}",
	"listEnvironments":      "{count items{created_at display_order id name org_id project_id}}",
	"listKeyGroups":         "{count items{created_at id inert members name org_id project_id}}",
	"listKeys":              "{count items{classification created_at declaration{any_of{allow_empty json_schema max max_length members min min_length pattern schemes type} rule{allow_empty json_schema max max_length members min min_length pattern schemes type}} deprecated deprecation_note description findings{acknowledgement locator rule_id surface} folder_path group_id id name org_id presence{forbidden_in{environment_ids mode} personal_required_in{environment_ids mode} required_in{environment_ids mode}} project_id} schema_revision}",
	"listRevisions":         "{count items{changed_keys{change key_id name} collected_policy payload_present published_at published_by published_by_name revision schema_revision} next_before}",
}

// reviewedKeyFields closes the gap the listKeys shape leaves open: the shared
// Key schema has findings with an acknowledgement token, which only the
// reclassification response sets. listKeys renders service.Key, so a new field
// there needs the same review.
const reviewedKeyFields = "ID OrgID ProjectID Name FolderPath Classification Description Deprecated DeprecationNote Declaration Presence PersonalRequired GroupID CreatedAt"

// TestOnlyReviewedOperationsAreCompressed drives the middleware for every
// operation in the contract, so one that nobody reviewed fails if it is ever
// compressed, however the middleware decides.
func TestOnlyReviewedOperationsAreCompressed(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	operations, err := api.Operations()
	if err != nil {
		t.Fatal(err)
	}
	for id, op := range operations {
		recorder := httptest.NewRecorder()
		compressListed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(make([]byte, 2*gzipMinBytes))
		})).ServeHTTP(recorder, operationRequest(t, doc, op))
		reviewed, ok := reviewedGzipShapes[id]
		if compressed := recorder.Header().Get("Content-Encoding") != ""; compressed != ok {
			t.Errorf("%s: compressed %v, reviewed %v", id, compressed, ok)
		}
		if !ok {
			continue
		}
		body := doc.Paths.Value(op.Path).GetOperation(op.Method).Responses.Status(200).Value.Content["application/json"]
		if got := shapeOf(body.Schema); got != reviewed {
			t.Errorf("%s: response shape changed; review it for secrets before compressing\n got %s\nwant %s", id, got, reviewed)
		}
	}
	var fields []string
	for _, field := range reflect.VisibleFields(reflect.TypeFor[service.Key]()) {
		fields = append(fields, field.Name)
	}
	if got := strings.Join(fields, " "); got != reviewedKeyFields {
		t.Errorf("service.Key changed; review what listKeys now renders\n got %s\nwant %s", got, reviewedKeyFields)
	}
}

// shapeOf renders the member tree of a schema, for example {count items{id name}}.
func shapeOf(ref *openapi3.SchemaRef) string {
	if ref == nil {
		return ""
	}
	s := ref.Value
	var out strings.Builder
	if len(s.Properties) > 0 {
		var members []string
		for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
			members = append(members, name+shapeOf(s.Properties[name]))
		}
		out.WriteString("{" + strings.Join(members, " ") + "}")
	}
	out.WriteString(shapeOf(s.Items) + shapeOf(s.AdditionalProperties.Schema))
	for _, part := range slices.Concat(s.AllOf, s.AnyOf, s.OneOf) {
		out.WriteString(shapeOf(part))
	}
	return out.String()
}

// operationRequest builds a request for op that accepts what a browser does and
// carries the operation row, as contract validation leaves it for the middleware.
func operationRequest(t *testing.T, doc *openapi3.T, op api.Operation) *http.Request {
	t.Helper()
	item := doc.Paths.Value(op.Path)
	path, query := op.Path, []string{}
	header := http.Header{"Accept-Encoding": {"gzip, deflate, br, zstd"}}
	for _, ref := range slices.Concat(item.Parameters, item.GetOperation(op.Method).Parameters) {
		p := ref.Value
		if !p.Required {
			continue
		}
		value := ""
		for _, candidate := range append(slices.Clone(p.Schema.Value.Enum), "org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0f11", "API_URL", "x", "1", 1.0) {
			if p.Schema.Value.VisitJSON(candidate) == nil {
				value = fmt.Sprint(candidate)
				break
			}
		}
		switch p.In {
		case openapi3.ParameterInPath:
			path = strings.ReplaceAll(path, "{"+p.Name+"}", value)
		case openapi3.ParameterInQuery:
			query = append(query, p.Name+"="+value)
		case openapi3.ParameterInHeader:
			header.Set(p.Name, value)
		}
	}
	r := httptest.NewRequestWithContext(t.Context(), op.Method, path+"?"+strings.Join(query, "&"), nil)
	r.Header = header
	match, err := api.MatchRequest(r)
	if err != nil || match.Operation().ID != op.ID {
		t.Fatalf("%s: %s %s matched another operation: %v", op.ID, op.Method, path, err)
	}
	validated, err := match.ValidateWithoutBody()
	if err != nil {
		t.Fatalf("%s: %v", op.ID, err)
	}
	return validated.Request()
}

// TestGzipStreamEndings covers what the generated handlers do not produce: a body
// without a status, a late status before a second write, and a panic after the
// body started, which must not look like a complete response.
func TestGzipStreamEndings(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	operations, err := api.Operations()
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("metadata "), gzipMinBytes)
	for _, panics := range []bool{false, true} {
		recorder := httptest.NewRecorder()
		func() {
			defer func() { _ = recover() }()
			compressListed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(body)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(body)
				if panics {
					panic("after the body started")
				}
			})).ServeHTTP(recorder, operationRequest(t, doc, operations["listKeys"]))
		}()
		var decoded []byte
		reader, err := gzip.NewReader(recorder.Body)
		if err == nil {
			decoded, err = io.ReadAll(reader)
		}
		if panics && err == nil {
			t.Error("a panicking response decoded as a complete one")
		}
		if !panics && (err != nil || !bytes.Equal(decoded, slices.Concat(body, body))) {
			t.Errorf("two writes decoded to %d bytes, want %d: %v", len(decoded), 2*len(body), err)
		}
	}
}
