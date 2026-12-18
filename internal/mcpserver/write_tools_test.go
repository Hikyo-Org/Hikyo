package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// fakeValues records the last stage or validate call and answers with a fixed
// verdict, so the transport mapping is tested without a datastore.
type fakeValues struct {
	stageErr    error
	validateErr error
	setCalls    int
	lastOp      string
	lastKey     string
	lastValue   string
	lastAcks    []string
	problems    []string
}

func (f *fakeValues) Set(_ context.Context, _ service.Actor, _ domain.Scope, keyName, value string, acks []string) (service.StagedChange, error) {
	f.setCalls++
	f.lastOp, f.lastKey, f.lastValue, f.lastAcks = "set", keyName, value, acks
	if f.stageErr != nil {
		return service.StagedChange{}, f.stageErr
	}
	return service.StagedChange{
		VersionID: "pcv_1", KeyID: "key_1", Name: keyName, Classification: "config", Operation: "set",
		StagedFromRevision: 7, CreatedAt: time.Date(2026, 9, 17, 8, 0, 0, 0, time.UTC),
		Findings: []service.Finding{{RuleID: "aws-access-key", Surface: "value_write", Locator: "key_1", Acknowledgement: "ack-token"}},
	}, nil
}

func (f *fakeValues) Unset(_ context.Context, _ service.Actor, _ domain.Scope, keyName string) (service.StagedChange, error) {
	f.lastOp, f.lastKey, f.lastValue, f.lastAcks = "unset", keyName, "", nil
	if f.stageErr != nil {
		return service.StagedChange{}, f.stageErr
	}
	return service.StagedChange{VersionID: "pcv_2", KeyID: "key_1", Name: keyName, Classification: "secret", Operation: "unset", CreatedAt: time.Unix(0, 0).UTC()}, nil
}

func (f *fakeValues) ValidateSet(_ context.Context, _ service.Actor, _ domain.Scope, keyName, value string) (service.ValidatedChange, error) {
	f.lastOp, f.lastKey, f.lastValue = "validate-set", keyName, value
	if f.validateErr != nil {
		return service.ValidatedChange{}, f.validateErr
	}
	return service.ValidatedChange{
		KeyID: "key_1", Name: keyName, Classification: "config", Operation: "set",
		Valid: len(f.problems) == 0, Problems: f.problems,
		Findings: []service.Finding{{RuleID: "aws-access-key", Surface: "validate", Locator: "key_1"}},
	}, nil
}

func (f *fakeValues) ValidateUnset(_ context.Context, _ service.Actor, _ domain.Scope, keyName string) (service.ValidatedChange, error) {
	f.lastOp, f.lastKey, f.lastValue = "validate-unset", keyName, ""
	if f.validateErr != nil {
		return service.ValidatedChange{}, f.validateErr
	}
	return service.ValidatedChange{KeyID: "key_1", Name: keyName, Classification: "secret", Operation: "unset", Valid: true}, nil
}

type safeDetailError struct{ detail string }

func (e safeDetailError) Error() string      { return "service: " + e.detail }
func (e safeDetailError) SafeDetail() string { return e.detail }

func writeHandler(t *testing.T, values *fakeValues, admission AdmissionService) http.Handler {
	t.Helper()
	registry := NewRegistry()
	if err := RegisterProductionTools(registry, envServices()); err != nil {
		t.Fatal(err)
	}
	if err := RegisterWriteTools(registry, WriteServices{Admission: admission, Staging: values, Validation: values}); err != nil {
		t.Fatal(err)
	}
	return testHandler(t, registry)
}

const stageArgs = `{"org_id":"org_a","project_id":"prj_a","environment_id":"env_a","key_name":"DB_URL","operation":"set","value":"postgres://db"}`

func TestWriteToolsAreUnknownUntilInstalled(t *testing.T) {
	readOnly := toolHandler(t, envServices())
	for _, name := range WriteToolNames() {
		body := bodyString(t, readOnly, name, stageArgs)
		if !strings.Contains(body, "error") || strings.Contains(body, SafeOperationError) {
			t.Fatalf("uninstalled %s answered as a registered tool: %s", name, body)
		}
	}
	response := decodeResponse(t, serve(t, readOnly, request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", modernBody(1, "tools/list", "", ""))))
	for _, tool := range response["result"].(map[string]any)["tools"].([]any) {
		if name := tool.(map[string]any)["name"].(string); name == ToolStageChange || name == ToolValidateChange {
			t.Fatalf("read-only registry advertises %s", name)
		}
	}
}

func TestWriteCatalogAdvertisesExactlyTheTwoWriteTools(t *testing.T) {
	h := writeHandler(t, &fakeValues{}, fakeAdmission{})
	response := decodeResponse(t, serve(t, h, request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", modernBody(1, "tools/list", "", ""))))
	tools := response["result"].(map[string]any)["tools"].([]any)
	want := map[string]bool{}
	for _, name := range AllToolNames() {
		want[name] = true
	}
	if len(tools) != len(want) {
		t.Fatalf("catalog has %d tools, want %d", len(tools), len(want))
	}
	for _, tool := range tools {
		entry := tool.(map[string]any)
		name := entry["name"].(string)
		if !want[name] {
			t.Fatalf("unexpected tool %q", name)
		}
		for property, raw := range entry["inputSchema"].(map[string]any)["properties"].(map[string]any) {
			if description, _ := raw.(map[string]any)["description"].(string); strings.HasPrefix(description, "required,") {
				t.Fatalf("%s.%s description leaks the required tag: %q", name, property, description)
			}
		}
		if name != ToolStageChange && name != ToolValidateChange {
			continue
		}
		description := entry["description"].(string)
		for _, required := range []string{"Requires edit@environment", "ublishes nothing", "no user interaction"} {
			if !strings.Contains(description, required) {
				t.Fatalf("%s description missing %q: %q", name, required, description)
			}
		}
		annotations := entry["annotations"].(map[string]any)
		// Staging is destructive; validation is a dry run and only writes its
		// audit event, so it is not advertised as destructive.
		destructive := name == ToolStageChange
		if annotations["readOnlyHint"] != false || annotations["idempotentHint"] != false || annotations["destructiveHint"] != destructive || annotations["openWorldHint"] != false {
			t.Fatalf("%s annotations = %v", name, annotations)
		}
		schema := entry["inputSchema"].(map[string]any)
		properties := schema["properties"].(map[string]any)
		operation := properties["operation"].(map[string]any)
		if fmt.Sprint(operation["enum"]) != "[set unset]" {
			t.Fatalf("%s operation schema = %v", name, operation)
		}
		if schema["additionalProperties"] != false {
			t.Fatalf("%s input schema allows unknown fields", name)
		}
		if _, ok := properties["acknowledgements"]; ok != (name == ToolStageChange) {
			t.Fatalf("%s acknowledgements presence = %v", name, ok)
		}
	}
}

func TestWriteRegistryRowsArePinned(t *testing.T) {
	registry := NewRegistry()
	if err := RegisterWriteTools(registry, WriteServices{Admission: fakeAdmission{}, Staging: &fakeValues{}, Validation: &fakeValues{}}); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct{ serviceOp, authzOp string }{
		ToolStageChange:    {"service.Values.Set/Unset", "value.stage"},
		ToolValidateChange: {"service.Values.ValidateSet/ValidateUnset", "value.validate"},
	}
	rows := registry.Rows()
	if len(rows) != len(want) {
		t.Fatalf("registry has %d rows, want %d", len(rows), len(want))
	}
	for _, row := range rows {
		expected, ok := want[row.Name]
		if !ok {
			t.Fatalf("unexpected tool %q", row.Name)
		}
		if row.ServiceOperation != expected.serviceOp || row.AuthorizationOperation != expected.authzOp {
			t.Fatalf("%s ops = %q / %q", row.Name, row.ServiceOperation, row.AuthorizationOperation)
		}
		if strings.Join(row.Formula, "+") != "edit@environment" {
			t.Fatalf("%s formula = %v", row.Name, row.Formula)
		}
		if len(row.Artifacts) != 1 || row.Artifacts[0] != "machine-credential" {
			t.Fatalf("%s artifacts = %v", row.Name, row.Artifacts)
		}
		// A write-surface tool is never audited:none, and ReadOnly is derived:
		// both operations insert their audit event, so neither is read-only.
		if row.Class != ToolClassWriteSurface || row.ReadOnly || row.AuditDisposition != AuditDispositionEvents || row.SecretPolicy != SecretPolicyNoSecretMaterial {
			t.Fatalf("%s policy = class %q readOnly %v audit %q secret %q", row.Name, row.Class, row.ReadOnly, row.AuditDisposition, row.SecretPolicy)
		}
		for _, id := range []string{"org_id", "project_id", "environment_id", "key_name", "operation"} {
			if !strings.Contains(string(row.InputSchema), `"`+id+`"`) {
				t.Fatalf("%s input schema missing %s", row.Name, id)
			}
		}
	}
}

func TestWriteToolsRequireCompleteServices(t *testing.T) {
	if err := RegisterWriteTools(NewRegistry(), WriteServices{Admission: fakeAdmission{}, Staging: &fakeValues{}}); err == nil {
		t.Fatal("incomplete write services accepted")
	}
}

func TestStageChangeMapsSetAndUnset(t *testing.T) {
	values := &fakeValues{}
	h := writeHandler(t, values, fakeAdmission{})
	out := structuredContent(t, callTool(t, h, ToolStageChange,
		`{"org_id":"org_a","project_id":"prj_a","environment_id":"env_a","key_name":"DB_URL","operation":"set","value":"postgres://db","acknowledgements":["ack-1"]}`))
	if values.lastOp != "set" || values.lastKey != "DB_URL" || values.lastValue != "postgres://db" || len(values.lastAcks) != 1 {
		t.Fatalf("service call = %+v", values)
	}
	if out["version_id"] != "pcv_1" || out["operation"] != "set" || out["staged_from_revision"] != float64(7) || out["created_at"] != "2026-09-17T08:00:00Z" {
		t.Fatalf("stage output = %v", out)
	}
	if _, echoed := out["value"]; echoed {
		t.Fatal("stage output echoes the proposed value")
	}
	findings := out["findings"].([]any)
	if len(findings) != 1 || findings[0].(map[string]any)["acknowledgement"] != "ack-token" {
		t.Fatalf("findings = %v", findings)
	}

	out = structuredContent(t, callTool(t, h, ToolStageChange,
		`{"org_id":"org_a","project_id":"prj_a","environment_id":"env_a","key_name":"DB_URL","operation":"unset"}`))
	if values.lastOp != "unset" || out["version_id"] != "pcv_2" || out["operation"] != "unset" {
		t.Fatalf("unset = %+v / %v", values, out)
	}
	if findings := out["findings"].([]any); len(findings) != 0 {
		t.Fatalf("unset findings = %v", findings)
	}
}

func TestValidateChangeReportsProblemsWithoutStaging(t *testing.T) {
	values := &fakeValues{problems: []string{`value for "DB_URL" is invalid (type: expected string)`}}
	h := writeHandler(t, values, fakeAdmission{})
	out := structuredContent(t, callTool(t, h, ToolValidateChange, stageArgs))
	if values.lastOp != "validate-set" || values.lastValue != "postgres://db" {
		t.Fatalf("service call = %+v", values)
	}
	if out["valid"] != false || len(out["problems"].([]any)) != 1 || len(out["findings"].([]any)) != 1 {
		t.Fatalf("validate output = %v", out)
	}
	values.problems = nil
	out = structuredContent(t, callTool(t, h, ToolValidateChange,
		`{"org_id":"org_a","project_id":"prj_a","environment_id":"env_a","key_name":"DB_URL","operation":"unset"}`))
	if values.lastOp != "validate-unset" || out["valid"] != true || len(out["problems"].([]any)) != 0 {
		t.Fatalf("validate unset = %+v / %v", values, out)
	}
}

func TestWriteToolArgumentsAreClosedAndBounded(t *testing.T) {
	values := &fakeValues{}
	h := writeHandler(t, values, fakeAdmission{})
	for name, args := range map[string]string{
		"unknown operation": `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"publish"}`,
		"unset with value":  `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"unset","value":"x"}`,
		"missing key name":  `{"org_id":"o","project_id":"p","environment_id":"e","operation":"set","value":"x"}`,
		"unknown field":     `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"set","value":"x","publish":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			values.lastOp = ""
			body := bodyString(t, h, ToolStageChange, args)
			if !strings.Contains(body, "error") && !strings.Contains(body, `"isError":true`) {
				t.Fatalf("accepted: %s", body)
			}
			if values.lastOp != "" {
				t.Fatalf("service reached with %s", name)
			}
		})
	}
}

// TestStageValuePresenceIsExplicit pins the set/unset value contract: a set
// must carry a JSON string (an omitted or null value is a missing proposal,
// not an empty draft that would replace the caller's pending one), an explicit
// empty string is a legitimate proposal, and an unset carries no value at all.
func TestStageValuePresenceIsExplicit(t *testing.T) {
	const prefix = `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K",`
	for _, tool := range WriteToolNames() {
		for name, tc := range map[string]struct {
			args     string
			accepted bool
			value    string
		}{
			"set without value":         {prefix + `"operation":"set"}`, false, ""},
			"set with null value":       {prefix + `"operation":"set","value":null}`, false, ""},
			"set with empty string":     {prefix + `"operation":"set","value":""}`, true, ""},
			"set with ordinary string":  {prefix + `"operation":"set","value":"x"}`, true, "x"},
			"unset with empty string":   {prefix + `"operation":"unset","value":""}`, false, ""},
			"unset with null value":     {prefix + `"operation":"unset","value":null}`, false, ""},
			"unset without value":       {prefix + `"operation":"unset"}`, true, ""},
			"unset with ordinary value": {prefix + `"operation":"unset","value":"x"}`, false, ""},
		} {
			t.Run(tool+"/"+name, func(t *testing.T) {
				values := &fakeValues{}
				h := writeHandler(t, values, fakeAdmission{})
				body := bodyString(t, h, tool, tc.args)
				reached := values.lastOp != ""
				if reached != tc.accepted {
					t.Fatalf("service reached = %v, want %v: %s", reached, tc.accepted, body)
				}
				if tc.accepted && values.lastValue != tc.value {
					t.Fatalf("service value = %q, want %q", values.lastValue, tc.value)
				}
				if !tc.accepted && !strings.Contains(body, ErrInvalidArgument.Error()) && !strings.Contains(body, errValueNotString.Error()) {
					t.Fatalf("refusal is not the named argument error: %s", body)
				}
			})
		}
	}
}

// TestReleaseFailureKeepsCommittedStageResult pins that a stage which the
// service committed is reported as committed even when releasing the admission
// slot afterwards fails: the caller must not be told to retry a write that
// already landed, and the cleanup failure is logged rather than swallowed.
func TestReleaseFailureKeepsCommittedStageResult(t *testing.T) {
	values := &fakeValues{}
	registry := NewRegistry()
	if err := RegisterProductionTools(registry, envServices()); err != nil {
		t.Fatal(err)
	}
	admission := fakeAdmission{releaseErr: errors.New("release boom")}
	if err := RegisterWriteTools(registry, WriteServices{Admission: admission, Staging: values, Validation: values}); err != nil {
		t.Fatal(err)
	}
	var notified []string
	h, err := New(Options{
		Registry: registry, ExternalOrigin: "https://hikyo.example.com", Version: "v-test",
		CursorSealer: testCursorSealer,
		OnReleaseFailure: func(operation string, err error) {
			notified = append(notified, operation+": "+err.Error())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := structuredContent(t, callTool(t, h, ToolStageChange, stageArgs))
	if out["version_id"] != "pcv_1" || values.setCalls != 1 {
		t.Fatalf("committed stage not reported: out=%v setCalls=%d", out, values.setCalls)
	}
	if len(notified) != 1 || notified[0] != "value.stage: release boom" {
		t.Fatalf("release failure not reported once with its operation: %v", notified)
	}
	// A failing call still fails, release error or not.
	values.stageErr = domain.ErrUnauthorized
	if body := bodyString(t, h, ToolStageChange, stageArgs); !strings.Contains(body, SafeOperationError) {
		t.Fatalf("failed call reported as success: %s", body)
	}
}

// TestSchemaRefusalsNeverEchoTheProposedValue pins the reason `value` carries
// no maxLength: the SDK's schema validator quotes the offending value in its
// error, so every schema refusal of a stage call must be produced by a field
// other than the proposal, and the proposal must never appear in the response.
func TestSchemaRefusalsNeverEchoTheProposedValue(t *testing.T) {
	values := &fakeValues{}
	h := writeHandler(t, values, fakeAdmission{})
	canary := "CANARY-" + strings.Repeat("v", 70000)
	for name, args := range map[string]string{
		"oversized value accepted by the schema": `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"set","value":"` + canary + `"}`,
		"unknown operation":                      `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"publish","value":"` + canary + `"}`,
		"unknown field":                          `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"set","value":"` + canary + `","publish":true}`,
		"value is an array":                      `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"set","value":["` + canary + `"]}`,
		"value is an object":                     `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"set","value":{"CANARY-":"` + canary + `"}}`,
		"value is a number":                      `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"set","value":4242424242}`,
		"acknowledgement is not a string":        `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"set","value":"` + canary + `","acknowledgements":[{"CANARY-":1}]}`,
		"too many acknowledgements":              `{"org_id":"o","project_id":"p","environment_id":"e","key_name":"K","operation":"set","value":"` + canary + `","acknowledgements":[` + strings.Repeat(`"CANARY-",`, 100) + `"CANARY-"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			for _, tool := range WriteToolNames() {
				if body := bodyString(t, h, tool, args); strings.Contains(body, "CANARY-") || strings.Contains(body, "4242424242") {
					t.Fatalf("%s echoed the proposed value: %s", tool, body)
				}
			}
		})
	}
}

func TestWriteToolErrorsCollapseExceptSafeDetail(t *testing.T) {
	values := &fakeValues{stageErr: fmt.Errorf("%w: no key declared", domain.ErrNotFound)}
	h := writeHandler(t, values, fakeAdmission{})
	if body := bodyString(t, h, ToolStageChange, stageArgs); !strings.Contains(body, SafeOperationError) || strings.Contains(body, "no key declared") {
		t.Fatalf("not-found did not collapse to the safe error: %s", body)
	}
	values.stageErr = domain.ErrUnauthorized
	if body := bodyString(t, h, ToolStageChange, stageArgs); !strings.Contains(body, SafeOperationError) {
		t.Fatalf("unauthorized did not collapse to the safe error: %s", body)
	}
	// The detail shape the real stage and validate paths emit (invalidDetail):
	// a presence veto naming the key the caller already named.
	values.stageErr = safeDetailError{detail: "key \"DB_URL\" is `forbidden_in` environment env_a"}
	if body := bodyString(t, h, ToolStageChange, stageArgs); !strings.Contains(body, "forbidden_in") || strings.Contains(body, "service:") {
		t.Fatalf("safe detail did not cross verbatim: %s", body)
	}
	values.stageErr = nil
	values.lastOp = ""
	if body := bodyString(t, writeHandler(t, values, fakeAdmission{err: errors.New("admission refused")}), ToolStageChange, stageArgs); !strings.Contains(body, SafeOperationError) {
		t.Fatalf("admission failure did not collapse: %s", body)
	}
	if values.lastOp != "" {
		t.Fatal("service reached without admission")
	}
}

func TestWriteToolInputSchemaDescriptionsAndRequired(t *testing.T) {
	registry := NewRegistry()
	if err := RegisterWriteTools(registry, WriteServices{Admission: fakeAdmission{}, Staging: &fakeValues{}, Validation: &fakeValues{}}); err != nil {
		t.Fatal(err)
	}
	rows := registry.Rows()
	if len(rows) == 0 {
		t.Fatal("expected registered write tools")
	}
	wantRequired := []string{"org_id", "project_id", "environment_id", "key_name", "operation"}
	wantDesc := map[string]string{
		"org_id":         "the organisation immutable id",
		"project_id":     "the project immutable id",
		"environment_id": "the environment immutable id",
		"key_name":       "the declared key name",
		"operation":      "set proposes a value; unset proposes a clear",
	}
	for _, row := range rows {
		schema := decode(t, string(row.InputSchema))
		props, _ := schema["properties"].(map[string]any)
		for propName, raw := range props {
			prop, _ := raw.(map[string]any)
			desc, _ := prop["description"].(string)
			if strings.Contains(desc, "required,") {
				t.Fatalf("%s property %s description leaks required,: %q", row.Name, propName, desc)
			}
		}
		for field, want := range wantDesc {
			prop, ok := props[field].(map[string]any)
			if !ok {
				t.Fatalf("%s input schema missing property %q", row.Name, field)
			}
			if prop["description"] != want {
				t.Fatalf("%s property %s description = %q, want %q", row.Name, field, prop["description"], want)
			}
		}
		reqRaw, _ := schema["required"].([]any)
		reqSet := make(map[string]bool, len(reqRaw))
		for _, item := range reqRaw {
			if name, ok := item.(string); ok {
				reqSet[name] = true
			}
		}
		for _, field := range wantRequired {
			if !reqSet[field] {
				t.Fatalf("%s input schema dropped %q from required: %v", row.Name, field, reqRaw)
			}
		}
	}
}
