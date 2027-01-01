package lint

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
)

func TestDecodeVetOutput(t *testing.T) {
	const pkg = Module + "/internal/store [" + Module + "/internal/store.test]"
	tree := func(analyzer, result string) string {
		return `{"` + pkg + `":{"` + analyzer + `":` + result + `}}`
	}
	diag := func(extra string) string {
		return `[{"category":"","posn":"/r/a_test.go:1:2","end":"/r/a_test.go:1:3","message":"m"` + extra + `}]`
	}
	summary := func(message string) string {
		return `[{"category":"summary","posn":"/r/a.go:1:1","end":"/r/a.go:1:1","message":"` + message + `"}]`
	}
	tests := []struct {
		name, raw, wantErr string
		check              func(t *testing.T, out *vetOutcome)
	}{
		{name: "empty output", raw: ""},
		{
			name: "a finding after a header line", raw: "# " + pkg + "\n" + tree("handles", diag("")),
			check: func(t *testing.T, out *vetOutcome) {
				if want := "/r/a_test.go:1:2: handles: m"; len(out.Findings) != 1 || out.Findings[0] != want {
					t.Fatalf("findings = %v", out.Findings)
				}
			},
		},
		{
			name: "a skipped-symlink warning is not output", raw: "warning: ignoring symlink /r/docs/site/node_modules/x\n" + tree("handles", diag("")),
			check: func(t *testing.T, out *vetOutcome) {
				if len(out.Findings) != 1 {
					t.Fatalf("findings = %v", out.Findings)
				}
			},
		},
		{
			name: "related and suggested fixes are accepted", raw: tree("forgeguard", diag(`,"related":[{"posn":"x","end":"y","message":"y"}],"suggested_fixes":[{"message":"z","edits":[{"filename":"f","start":1,"end":2,"new":"n"}]}]`)),
			check: func(t *testing.T, out *vetOutcome) {
				if len(out.Findings) != 1 {
					t.Fatalf("findings = %v", out.Findings)
				}
			},
		},
		{name: "unknown related field", raw: tree("forgeguard", diag(`,"related":[{"posn":"x","extra":1}]`)), wantErr: "unknown object member name"},
		{name: "unknown edit field", raw: tree("forgeguard", diag(`,"suggested_fixes":[{"message":"z","edits":[{"filename":"f","extra":1}]}]`)), wantErr: "unknown object member name"},
		{name: "mistyped edit offset", raw: tree("forgeguard", diag(`,"suggested_fixes":[{"message":"z","edits":[{"start":"1"}]}]`)), wantErr: "decode vet output"},
		{name: "analyzer error object", raw: tree("handles", `{"error":"boom"}`), wantErr: "analyzer handles failed"},
		{name: "empty error object", raw: tree("handles", `{}`), wantErr: "neither a diagnostic list nor an error"},
		{name: "unknown diagnostic field", raw: tree("handles", diag(`,"extra":1`)), wantErr: "unknown object member name"},
		{name: "unknown error object field", raw: tree("handles", `{"error":"x","extra":1}`), wantErr: "unknown object member name"},
		{name: "stray non-JSON line", raw: "unexpected tool output\n" + tree("handles", diag("")), wantErr: "decode vet output"},
		{
			name: "target summary", raw: tree("fence", summary("target "+Module+"/internal/service")),
			check: func(t *testing.T, out *vetOutcome) {
				if !out.Targets["fence"][Module+"/internal/service"] || len(out.Findings) != 0 {
					t.Fatalf("targets = %v, findings = %v", out.Targets, out.Findings)
				}
			},
		},
		{
			name: "pin summary from redactpins", raw: tree("redactpins", summary("pin "+Module+"/internal/crypto.Key")),
			check: func(t *testing.T, out *vetOutcome) {
				if len(out.Summaries["redactpins"]) != 1 {
					t.Fatalf("summaries = %v", out.Summaries)
				}
			},
		},
		{name: "pin summary from another analyzer", raw: tree("fence", summary("pin x")), wantErr: "only redactpins may"},
		{name: "gofile summary from another analyzer", raw: tree("fence", summary("gofile /r/a.go")), wantErr: "only jsonv1 may"},
		{name: "exception summary from jsonv1", raw: tree("jsonv1", summary("exception "+Module+"/api/apigen"))},
		{
			name: "rawsql summaries", raw: tree("rawsql", summary("rawowner a.go:F")),
			check: func(t *testing.T, out *vetOutcome) {
				if len(out.Summaries["rawsql"]) != 1 || len(out.Findings) != 0 {
					t.Fatalf("summaries = %v, findings = %v", out.Summaries, out.Findings)
				}
			},
		},
		{name: "rawsql owner summary from another analyzer", raw: tree("fence", summary("rawowner a.go:F")), wantErr: "only rawsql may"},
		{name: "rawsql caller summary from another analyzer", raw: tree("fence", summary("rawcaller a.go:F b.go:G")), wantErr: "only rawsql may"},
		{name: "rawsql helper summary from another analyzer", raw: tree("fence", summary("rawhelper a.go:F")), wantErr: "only rawsql may"},
		{name: "rawsql unreached summary from another analyzer", raw: tree("fence", summary("rawunreached a.go:F b.go:G")), wantErr: "only rawsql may"},
		{name: "unknown summary kind", raw: tree("fence", summary("surprise x")), wantErr: "unknown summary kind"},
		{name: "malformed summary", raw: tree("fence", summary("target")), wantErr: "malformed summary"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := decodeVetOutput([]byte(tc.raw), "")
			if out == nil {
				t.Fatal("no outcome")
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.check != nil {
				tc.check(t, out)
			}
		})
	}
}

// One broken result must not hide the findings beside it.
func TestVetFailuresKeepTheOtherFindings(t *testing.T) {
	const finding = `{"` + Module + `/a":{"handles":[{"category":"","posn":"/r/a.go:1:2","end":"/r/a.go:1:3","message":"m"}]}}`
	const summary = `[{"category":"summary","posn":"/r/b.go:1:1","end":"/r/b.go:1:1","message":"surprise x"}]`
	long := strings.Repeat(" ", 5000) // longer than the excerpt
	for _, tc := range []struct {
		name, stdout, stderr string
		runErr               error
		wantErrs             []string
	}{
		{"compile error", finding + long, "# b\nb.go:1:1: undefined: x\n", errors.New("exit status 1"), []string{"exit status 1", "undefined: x"}},
		{"analyzer errors", `{"b":{"handles":{"error":"boom"},"fence":{"error":"bang"}}}` + finding, "", nil, []string{"boom", "bang"}},
		{"bad summary", `{"b":{"fence":` + summary + `}}` + finding, "", nil, []string{"unknown summary kind"}},
		{"compile error after download progress", finding, strings.Repeat("go: downloading example.invalid/module v1.0.0\n", 200) + "undefined: x\n", errors.New("exit status 1"), []string{"undefined: x"}},
		{"compile error after symlink warnings", finding, strings.Repeat("warning: ignoring symlink /r/node_modules/p\n", 200) + "undefined: x\n", errors.New("exit status 1"), []string{"undefined: x"}},
		{"unknown field before the finding", `{"b":{"fence":{"error":"boom","extra":1}}}` + finding, "", nil, []string{"unknown object member name"}},
		{"malformed output after the finding", finding + "\nnot JSON", "", nil, []string{"decode vet output"}},
		{"compile error and malformed output", finding + "\nnot JSON", "undefined: x\n", errors.New("exit status 1"), []string{"undefined: x", "decode vet output"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := judgeVetRun([]byte(tc.stdout), []byte(tc.stderr), tc.runErr, "")
			for _, want := range tc.wantErrs {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want %q in it", err, want)
				}
			}
			if want := []string{"/r/a.go:1:2: handles: m"}; !slices.Equal(out.Findings, want) {
				t.Errorf("findings = %q, want %q", out.Findings, want)
			}
		})
	}
}

func TestInstallersFlagSet(t *testing.T) {
	tests := []struct {
		name, value, wantErr, wantString string
	}{
		{name: "one owner", value: "a=X", wantString: "a=X"},
		{name: "names and owners", value: "b=Y,Z;a=X", wantString: "a=X;b=Y,Z"},
		{name: "empty value", value: "", wantErr: "is not owner=Name,Name"},
		{name: "no equals", value: "a", wantErr: "is not owner=Name,Name"},
		{name: "empty owner", value: "=X", wantErr: "is not owner=Name,Name"},
		{name: "empty names", value: "a=", wantErr: "is not owner=Name,Name"},
		{name: "trailing separator", value: "a=X;", wantErr: "is not owner=Name,Name"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var f installersFlag
			err := f.Set(tc.value)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := f.String(); got != tc.wantString {
				t.Fatalf("String = %q, want %q", got, tc.wantString)
			}
		})
	}
	var f installersFlag
	if err := f.Set("a=X"); err != nil {
		t.Fatal(err)
	}
	if err := f.Set("b=Y"); err != nil || f.String() != "b=Y" {
		t.Fatalf("second Set replaces the first: %v %q", err, f.String())
	}
}

func TestConfinementFlagRoundTrip(t *testing.T) {
	rules := append(slices.Clone(badRecoveryRules), badSetterRules...)
	var got confinementFlag
	if err := got.Set(rulesFlag(rules)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual([]RecoveryRule(got), normalizeRules(rules)) {
		t.Fatalf("round trip = %v, want %v", got, rules)
	}
	for _, bad := range []string{"NoEquals", "=pkg:Fn", "Name=pkgWithoutColon", "Name=pkg:", "Name=pkg:Fn,"} {
		if err := new(confinementFlag).Set(bad); err == nil {
			t.Errorf("Set(%q) accepted a malformed rule", bad)
		}
	}
}

// normalizeRules gives a rule with no entries the empty map Set produces.
func normalizeRules(rules []RecoveryRule) []RecoveryRule {
	out := slices.Clone(rules)
	for i := range out {
		if out[i].Allowed == nil {
			out[i].Allowed = map[string][]string{}
		}
	}
	return out
}

// A result vet replays from another checkout names that checkout's files; the
// finding must name this one's, or it sends the reader to the wrong tree. Each
// package can come from a different checkout, and no other analyzer need have run.
func TestDecodeVetOutputRebasesAReplayedFinding(t *testing.T) {
	finding := func(pkg, posn, message string) string {
		return fmt.Sprintf(`{%q: {"handles": [{"category":"","posn":%q,"end":"","message":%q}]}}`, Module+pkg, posn, message)
	}
	raw := finding("/internal/x", "/other/internal/x/b.go:7:2", "see /other/internal/y/c.go:1:1 and /other-x/internal/x/b.go") +
		finding("/internal/y [y.test]", "/second/internal/y/c.go:1:1", "m") +
		finding("/internal/y_test [y.test]", "/second/internal/y/c_test.go:1:1", "m") +
		finding("/internal/z", "/this/internal/z/d.go:1:1", "m") +
		finding("", "/other/root.go:1:1", "m") +
		finding("/internal/w", "/other/elsewhere/e.go:1:1", "m")
	out, err := decodeVetOutput([]byte(raw), "/this")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/other/elsewhere/e.go:1:1: handles: m", // not in its package's directory
		"/this/internal/x/b.go:7:2: handles: see /this/internal/y/c.go:1:1 and /other-x/internal/x/b.go",
		"/this/internal/y/c.go:1:1: handles: m",
		"/this/internal/y/c_test.go:1:1: handles: m",
		"/this/internal/z/d.go:1:1: handles: m",
		"/this/root.go:1:1: handles: m",
	}
	if !slices.Equal(out.Findings, want) {
		t.Fatalf("findings = %q\nwant %q", out.Findings, want)
	}
}

// Only the repository's own root is shared, and never in GitHub Actions.
func TestSharedRootFlags(t *testing.T) {
	fixture := "-b.root=" + filepath.Join(moduleRoot(), "testdata")
	flags := []string{"-a.root=" + moduleRoot(), fixture, "-a.inputs=1"}
	for _, local := range []string{"", "false"} {
		t.Setenv("GITHUB_ACTIONS", local)
		if got, want := sharedRootFlags(flags), []string{"-a.root=env", fixture, "-a.inputs=1"}; !slices.Equal(got, want) {
			t.Errorf("local flags = %q, want %q", got, want)
		}
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	if got := sharedRootFlags(flags); !slices.Equal(got, flags) {
		t.Errorf("GitHub Actions flags = %q, want them unchanged", got)
	}
}

// The environment names the root only when the flag asks for it, and an unset
// variable is a missing root, which every analyzer refuses.
func TestResolveRoot(t *testing.T) {
	a := &analysis.Analyzer{Name: "a"}
	provider := flagInputs(a)
	if err := a.Flags.Set("inputs", "digest"); err != nil { // so that only the root can be missing
		t.Fatal(err)
	}
	for _, tc := range []struct{ flag, env, want string }{
		{rootFromEnv, "/repo", "/repo"},
		{"/flag", "/repo", "/flag"},
		{"", "/repo", ""},
		{rootFromEnv, "", ""},
	} {
		t.Setenv(rootEnv, tc.env)
		if tc.env == "" {
			if err := os.Unsetenv(rootEnv); err != nil { // t.Setenv restores it
				t.Fatal(err)
			}
		}
		if err := a.Flags.Set("root", tc.flag); err != nil {
			t.Fatal(err)
		}
		if got := provider.root(); got != tc.want {
			t.Errorf("-root=%q with %s=%q: root %q, want %q", tc.flag, rootEnv, tc.env, got, tc.want)
		}
		if _, _, err := provider.open(); tc.want == "" && (err == nil || !strings.Contains(err.Error(), rootEnv)) {
			t.Errorf("-root=%q with %s=%q: open error = %v, want a refusal that names the variable", tc.flag, rootEnv, tc.env, err)
		}
	}
}
