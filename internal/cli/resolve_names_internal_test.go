package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/compose"
)

func TestMachineTargetRefusesNamesWithIDsRequired(t *testing.T) {
	strictIDShape(t)
	stateDir := t.TempDir()
	ios, _, _ := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	st := &State{dir: stateDir}
	if err := st.Trust().Put(TrustEntry{Name: "local", Origin: "https://hikyo.example", SPKIPin: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}); err != nil {
		t.Fatal(err)
	}
	flags, err := commonFlagsForOperation("compose render")
	if err != nil {
		t.Fatal(err)
	}
	const org, project, env = "org_01989abc-def0-7123-8123-000000000001", "prj_01989abc-def0-7123-8123-000000000002", "env_01989abc-def0-7123-8123-000000000003"
	for _, tc := range []struct {
		cfg  compose.Config
		want string
	}{
		{compose.Config{Instance: "https://hikyo.example", Org: org, Project: "shop", Environment: env}, `needs the project ID (prj_...), not the name "shop"`},
		// A name that merely starts with an ID prefix is still a name.
		{compose.Config{Instance: "https://hikyo.example", Org: org, Project: project, Environment: "env_staging"}, `needs the env ID (env_...), not the name "env_staging"`},
	} {
		_, _, _, _, err = resolveMachineTarget(t.Context(), st, ios, flags, &tc.cfg, "hikyo-compose.yaml", "compose")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("err=%v, want a refusal containing %q", err, tc.want)
		}
	}
}

func TestCandidatesAreCapped(t *testing.T) {
	var items []namedID
	for i := 0; i < 12; i++ {
		items = append(items, namedID{id: "env_" + string(rune('a'+i)), name: "n" + string(rune('a'+i))})
	}
	got := candidates(items)
	if !strings.Contains(got, "and 2 more") || strings.Count(got, "env_") != maxCandidates {
		t.Fatalf("candidates=%q", got)
	}
}

func TestDeferredDimensionCannotBeReadAsResolved(t *testing.T) {
	refusal := failf(ExitNotFound, `env "ghost" matches no env`)
	r := Resolved{
		Values: map[Dimension]string{DimOrg: "org_01989abc-def0-7123-8123-000000000001", DimProject: "prj_01989abc-def0-7123-8123-000000000002", DimEnv: "ghost"},
	}
	r.names = &targetNames{values: r.Values, done: map[Dimension]bool{}, failed: map[Dimension]error{DimEnv: refusal}}
	if v, err := r.Optional(DimEnv); err == nil || v != "" {
		t.Fatalf("Optional=%q,%v, want the deferred refusal", v, err)
	}
	if _, err := r.Require(DimEnv); err == nil {
		t.Fatal("Require accepted a deferred dimension")
	}
	if _, err := NewTenantScope(r); err == nil {
		t.Fatal("a deferred environment narrowed or widened the tenant scope instead of refusing")
	}
	if v, err := r.Optional(DimProject); err != nil || v != "prj_01989abc-def0-7123-8123-000000000002" {
		t.Fatalf("a resolved sibling must stay readable: %q,%v", v, err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("Get on a tenant dimension must refuse so it cannot bypass the deferral")
		}
	}()
	r.Get(DimEnv)
}

func armedNames(values map[Dimension]string, lists map[Dimension][]namedID) Resolved {
	r := Resolved{Values: values}
	r.names = &targetNames{ctx: context.Background(), values: r.Values, done: map[Dimension]bool{}, failed: map[Dimension]error{},
		lists: lists, aliases: map[Dimension]map[string]string{}}
	return r
}

// Only the real ID shape (prefix plus UUID) skips the lookup; a name that merely
// starts with the prefix is matched as a name first.
func TestIDShapeDecidesWhetherAValueIsLookedUp(t *testing.T) {
	strictIDShape(t)
	const real = "env_01989abc-def0-7123-8123-000000000003"
	r := armedNames(map[Dimension]string{DimOrg: "org_01989abc-def0-7123-8123-000000000001", DimProject: "prj_01989abc-def0-7123-8123-000000000002"},
		map[Dimension][]namedID{DimEnv: {{id: real, name: "env_staging"}}})
	if got, err := r.ResolveRef(context.Background(), DimEnv, "env_staging"); err != nil || got != real {
		t.Fatalf("a name starting with the prefix must resolve: %q, %v", got, err)
	}
	if got, err := r.ResolveRef(context.Background(), DimEnv, real); err != nil || got != real {
		t.Fatalf("a real ID must pass through: %q, %v", got, err)
	}
	// A prefixed value that is not a real ID and matches nothing is refused, like
	// any unknown name; it is never passed on as a guessed ID.
	for _, unknown := range []string{"env_nope", "nope", "env_0198", "env_" + strings.ToUpper("0198abcd-def0-7123-8123-000000000003")[:35]} {
		if got, err := r.ResolveRef(context.Background(), DimEnv, unknown); err == nil {
			t.Fatalf("%q resolved to %q", unknown, got)
		}
	}
	// The same rule for key selectors, one catalogue for all of them.
	catalogue := &keyCatalogue{ctx: context.Background(), client: &Client{}, loaded: true,
		items: []namedID{{id: "key_01989abc-def0-7123-8123-0000000000d1", name: "key_plain"}}}
	if got, err := catalogue.resolve("key_plain"); err != nil || got != "key_01989abc-def0-7123-8123-0000000000d1" {
		t.Fatalf("key name with the prefix: %q, %v", got, err)
	}
}

// A name pin resolves against config-supplied parents regardless of the order the
// config is folded in, and a genuinely different target is still a conflict.
// isImmutableID matches the API's ID pattern exactly: uuid.Parse alone also takes
// 32-hex, braced and urn: forms the API never issues.
func TestIsImmutableIDMatchesTheAPIPattern(t *testing.T) {
	const body = "01989abc-def0-7123-8123-000000000003"
	for value, want := range map[string]bool{
		"env_" + body:                              true,
		"env_" + strings.ToUpper(body):             true,
		"env_" + strings.ReplaceAll(body, "-", ""): false,
		"env_{" + body + "}":                       false,
		"env_urn:uuid:" + body:                     false,
		"prj_" + body:                              false,
		"env_staging":                              false,
	} {
		if got := isImmutableID("env_", value); got != want {
			t.Errorf("isImmutableID(%q)=%v, want %v", value, got, want)
		}
	}
}

func TestEnvironmentNameResolvesUnderConfigSuppliedParents(t *testing.T) {
	strictIDShape(t)
	const org, project = "org_01989abc-def0-7123-8123-000000000001", "prj_01989abc-def0-7123-8123-000000000002"
	const dev, staging = "env_01989abc-def0-7123-8123-000000000003", "env_01989abc-def0-7123-8123-000000000004"
	for _, tc := range []struct {
		cfgEnv string
		same   bool
	}{{dev, true}, {staging, false}} {
		r := armedNames(map[Dimension]string{DimEnv: "development"}, map[Dimension][]namedID{DimEnv: {{id: dev, name: "development"}, {id: staging, name: "staging"}}})
		r.Sources = map[Dimension]Source{}
		// Parents arrive from the config after the env name was already present.
		for _, f := range []struct {
			dim Dimension
			val string
		}{{DimOrg, org}, {DimProject, project}, {DimEnv, tc.cfgEnv}} {
			err := foldConfigDim(&r, f.dim, f.val, "hikyo-compose.yaml", SourceConfig)
			if f.dim == DimEnv {
				err = sameAfterResolution(context.Background(), r, err)
				if tc.same != (err == nil) {
					t.Fatalf("config env %s: same=%v err=%v", tc.cfgEnv, tc.same, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		}
		if got, err := r.Require(DimEnv); err != nil || got != dev {
			t.Fatalf("env=%q, %v", got, err)
		}
	}
}

// A config comparison keeps the lookup's own diagnostics (candidates, ambiguity,
// status); only two successful lookups that differ are reported as a conflict.
func TestConfigComparisonKeepsLookupErrors(t *testing.T) {
	strictIDShape(t)
	const dev = "env_01989abc-def0-7123-8123-000000000003"
	r := armedNames(map[Dimension]string{DimOrg: "org_01989abc-def0-7123-8123-000000000001", DimProject: "prj_01989abc-def0-7123-8123-000000000002", DimEnv: dev},
		map[Dimension][]namedID{DimEnv: {{id: dev, name: "development"}}})
	r.Sources = map[Dimension]Source{}
	err := foldConfigDim(&r, DimEnv, "ghost", "hikyo-compose.yaml", SourceConfig)
	err = sameAfterResolution(context.Background(), r, err)
	var failure *Error
	if err == nil || !errors.As(err, &failure) || failure.Code != ExitNotFound || !strings.Contains(err.Error(), `"development"`) {
		t.Fatalf("want the lookup's not-found refusal with candidates, got %v", err)
	}
}
