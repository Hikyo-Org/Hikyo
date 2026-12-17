package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/operation"
)

func TestRegistryRefusesInvalidDuplicateAndLateRows(t *testing.T) {
	registry := NewRegistry()
	valid := ToolSpec{
		Name: "echo", Description: "Echo one value.", ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "echo"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}
	handler := func(context.Context, Bearer, echoInput) (echoOutput, error) { return echoOutput{}, nil }
	if err := Register(registry, valid, handler); err != nil {
		t.Fatal(err)
	}
	if err := Register(registry, valid, handler); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate registration error = %v", err)
	}
	if _, err := New(Options{Registry: registry, ExternalOrigin: "https://hikyo.example.com", CursorSealer: testCursorSealer}); err != nil {
		t.Fatal(err)
	}
	late := valid
	late.Name = "late"
	late.Contract = testContract(t, "late")
	if err := Register(registry, late, handler); err == nil || !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("late registration error = %v", err)
	}

	humanContract, err := operation.NewContract("mcp:human", "key.list", []string{"read@project"}, []string{operation.ArtifactHumanSession})
	if err != nil {
		t.Fatal(err)
	}
	if err := Register(NewRegistry(), ToolSpec{
		Name: "human", Description: "Invalid human tool.", ServiceOperation: "service.Keys.List",
		Contract: humanContract, AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, handler); err == nil || !strings.Contains(err.Error(), "only machine credentials") {
		t.Fatalf("human registration error = %v", err)
	}

	drifted, err := operation.NewContract("mcp:echo", "key.list", []string{"edit@project"}, []string{operation.ArtifactMachineCredential})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(*ToolSpec)
	}{
		{name: "missing service operation", edit: func(spec *ToolSpec) { spec.ServiceOperation = "" }},
		{name: "formula drift", edit: func(spec *ToolSpec) { spec.Contract = drifted }},
		{name: "audit drift", edit: func(spec *ToolSpec) { spec.AuditDisposition = "audited:write" }},
		{name: "secret policy drift", edit: func(spec *ToolSpec) { spec.SecretPolicy = "may-return-secrets" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := valid
			tc.edit(&spec)
			if err := Register(NewRegistry(), spec, handler); err == nil {
				t.Fatal("incomplete or drifted registry row accepted")
			}
		})
	}
}

// TestRegistryGateKeysOffDeclaredToolClass is the mcp-write ADR § 4 gate: a
// read tool must map to an audited-none read; a write-surface tool must map to
// an events-emitting operation and is never audited:none; a declared
// disposition that disagrees with the class is refused.
func TestRegistryGateKeysOffDeclaredToolClass(t *testing.T) {
	handler := func(context.Context, Bearer, echoInput) (echoOutput, error) { return echoOutput{}, nil }
	readContract := testContract(t, "tool")
	stageContract, err := operation.NewContract("mcp:tool", "value.stage", []string{"edit@environment"}, []string{operation.ArtifactMachineCredential})
	if err != nil {
		t.Fatal(err)
	}
	validateContract, err := operation.NewContract("mcp:tool", "value.validate", []string{"edit@environment"}, []string{operation.ArtifactMachineCredential})
	if err != nil {
		t.Fatal(err)
	}
	publishContract, err := operation.NewContract("mcp:tool", "value.publish", []string{"publish@environment"}, []string{operation.ArtifactMachineCredential})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		class       ToolClass
		audit       AuditDisposition
		contract    operation.Contract
		want        string
		readOnly    bool
		destructive bool
	}{
		{name: "read tool on audited-none read", class: ToolClassRead, audit: AuditDispositionNone, contract: readContract, readOnly: true},
		{name: "undeclared class defaults to read", class: "", audit: AuditDispositionNone, contract: readContract, readOnly: true},
		{name: "write-surface tool on events-emitting mutation", class: ToolClassWriteSurface, audit: AuditDispositionEvents, contract: stageContract, destructive: true},
		{name: "write-surface tool on events-emitting validate", class: ToolClassWriteSurface, audit: AuditDispositionEvents, contract: validateContract},
		{name: "write-surface tool on audited-none read", class: ToolClassWriteSurface, audit: AuditDispositionEvents, contract: readContract, want: "audited-none"},
		{name: "read tool on events-emitting mutation", class: ToolClassRead, audit: AuditDispositionNone, contract: stageContract, want: "not an audited-none read"},
		{name: "read tool declaring events", class: ToolClassRead, audit: AuditDispositionEvents, contract: readContract, want: "audited-none disposition"},
		{name: "write-surface tool declaring audited-none", class: ToolClassWriteSurface, audit: AuditDispositionNone, contract: stageContract, want: "events disposition"},
		{name: "unknown class", class: "mutating", audit: AuditDispositionEvents, contract: stageContract, want: "unsupported tool class"},
		{name: "write-surface tool on an unadmitted mutation", class: ToolClassWriteSurface, audit: AuditDispositionEvents, contract: publishContract, want: "outside the admitted write operations"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := NewRegistry()
			err := Register(registry, ToolSpec{
				Name: "tool", Description: "Gate probe.", ServiceOperation: "service.Probe",
				Contract: tc.contract, Class: tc.class, AuditDisposition: tc.audit, SecretPolicy: SecretPolicyNoSecretMaterial,
			}, handler)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Register() error = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			row := registry.Rows()[0]
			if row.ReadOnly != tc.readOnly {
				t.Fatalf("derived ReadOnly = %v, want %v", row.ReadOnly, tc.readOnly)
			}
			if row.AuditDisposition != tc.audit {
				t.Fatalf("row audit = %q", row.AuditDisposition)
			}
			// Annotations derive from the registry policy: a mutating operation
			// is neither read-only nor idempotent, and destructive only when the
			// authorization operation declares it.
			h := testHandler(t, registry)
			response := decodeResponse(t, serve(t, h, request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", modernBody(1, "tools/list", "", ""))))
			tool := response["result"].(map[string]any)["tools"].([]any)[0].(map[string]any)
			annotations := tool["annotations"].(map[string]any)
			if annotations["readOnlyHint"] != tc.readOnly || annotations["idempotentHint"] != tc.readOnly || annotations["destructiveHint"] != tc.destructive {
				t.Fatalf("annotations = %v, want readOnly=%v destructive=%v", annotations, tc.readOnly, tc.destructive)
			}
		})
	}
}

func TestRegistryRowsAreDeterministicAndImmutable(t *testing.T) {
	registry, _ := testRegistry(t, "zeta", "alpha")
	rows := registry.Rows()
	if len(rows) != 2 || rows[0].Name != "alpha" || rows[1].Name != "zeta" {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0].ServiceOperation != "service.Keys.List" || rows[0].AuthorizationOperation != "key.list" ||
		rows[0].AuditDisposition != AuditDispositionNone || !rows[0].ReadOnly ||
		rows[0].ResultBytes != MaxStructuredContentBytes || rows[0].SecretPolicy != SecretPolicyNoSecretMaterial ||
		!rows[0].InputSchema.IsValid() || !rows[0].OutputSchema.IsValid() {
		t.Fatalf("incomplete registry projection: %#v", rows[0])
	}
	rows[0].Formula[0] = "mutated"
	rows[0].Artifacts[0] = operation.ArtifactHumanSession
	rows[0].InputSchema[0] = 'x'
	rows[0].OutputSchema[0] = 'x'
	again := registry.Rows()
	if slices.Contains(again[0].Formula, "mutated") || slices.Contains(again[0].Artifacts, operation.ArtifactHumanSession) ||
		again[0].InputSchema[0] == 'x' || again[0].OutputSchema[0] == 'x' {
		t.Fatalf("registry projection was mutable: %#v", again[0])
	}
}

func TestEncodedToolResultBoundFailsClosed(t *testing.T) {
	registry := NewRegistry()
	if err := Register(registry, ToolSpec{
		Name: "large", Description: "Return an oversized result.", ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "large"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, func(context.Context, Bearer, echoInput) (echoOutput, error) {
		return echoOutput{Value: strings.Repeat("x", MaxStructuredContentBytes)}, nil
	}); err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, registry)
	req := request("POST", "https://hikyo.example.com/mcp", "tools/call", "large", modernBody(1, "tools/call", "large", `{"value":"x"}`))
	req.Header.Set("Authorization", "Bearer token")
	rec := serve(t, h, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), SafeOperationError) {
		t.Fatalf("oversized result = %d %q", rec.Code, rec.Body.String())
	}
}

// mismatchedOutput says object to the schema generator but encodes as a number.
type mismatchedOutput struct{}

func (mismatchedOutput) MarshalJSON() ([]byte, error) { return []byte("5"), nil }

// The owner accepted -32603 here with SDK v1.9.0 (mcp-server ADR); v1.8.0 sent 0.
func TestOutputSchemaMismatchIsAnInternalError(t *testing.T) {
	registry := NewRegistry()
	if err := Register(registry, ToolSpec{
		Name: "mismatch", Description: "Return output its schema refuses.", ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "mismatch"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, func(context.Context, Bearer, echoInput) (mismatchedOutput, error) {
		return mismatchedOutput{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, registry)
	modern := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "mismatch", modernBody(1, "tools/call", "mismatch", `{"value":"x"}`))
	codex := codexRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mismatch","arguments":{"value":"x"}}}`)
	for _, req := range []*http.Request{modern, codex} {
		path := req.URL.Path
		req.Header.Set("Authorization", "Bearer token")
		rec := serve(t, h, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":-32603`) || strings.Contains(rec.Body.String(), `"result"`) {
			t.Errorf("%s mismatched output = %d %q, want 200 -32603 without a result", path, rec.Code, rec.Body.String())
		}
	}
}

func TestAdapterHasNoStoreSQLOrCryptoImports(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Clean(entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"internal/store", "internal/crypto", "api/apigen"} {
			if strings.Contains(string(raw), `"github.com/Hikyo-Org/hikyo/`+forbidden) {
				t.Errorf("%s imports forbidden boundary %s", entry.Name(), forbidden)
			}
		}
	}
}

func TestOfficialSDKIsPinnedExactly(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("build information unavailable")
	}
	for _, dependency := range info.Deps {
		if dependency.Path == "github.com/modelcontextprotocol/go-sdk" {
			if dependency.Version != "v1.9.1" || dependency.Replace != nil {
				t.Fatalf("SDK dependency = %s replacement %#v", dependency.Version, dependency.Replace)
			}
			return
		}
	}
	t.Fatal(errors.New("official MCP SDK dependency missing"))
}
