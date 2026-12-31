package domain

import "testing"

// Within decides whether replacing a rule only narrows, so a wrong true would let
// new access past an open incident (#1835).
func TestRuleWithin(t *testing.T) {
	rule := func(change func(*Rule)) Rule {
		r := Rule{Principal: "usr_a", Capability: CapRead, Org: "org_a", Where: Where{
			Projects: []ProjectID{"p1", "p2"}, EnvMode: AxisAll, KeyMode: AxisAll, Keys: map[ProjectID][]RuleKeyItem{}}}
		change(&r)
		return r
	}
	envs := func(mode AxisMode, names ...string) func(*Rule) {
		return func(r *Rule) { r.Where.EnvMode, r.Where.EnvNames = mode, names }
	}
	keys := func(mode AxisMode, folders ...string) func(*Rule) {
		return func(r *Rule) {
			r.Where.KeyMode = mode
			for _, p := range r.Where.Projects {
				for _, f := range folders {
					r.Where.Keys[p] = append(r.Where.Keys[p], RuleKeyItem{Folder: f, IsFolder: true})
				}
			}
		}
	}
	all := func(r *Rule) { r.Where.AllProjects, r.Where.Projects = true, nil }
	one := func(r *Rule) { r.Where.Projects = []ProjectID{"p1"} }
	same := func(*Rule) {}
	for name, c := range map[string]struct {
		inner, outer func(*Rule)
		want         bool
	}{
		"the same rule":                {same, same, true},
		"one of two projects":          {one, same, true},
		"a second project":             {same, one, false},
		"a project of all projects":    {one, all, true},
		"all projects":                 {all, same, false},
		"one environment of all":       {envs(AxisOnly, "dev"), same, true},
		"one environment of three":     {envs(AxisOnly, "dev"), envs(AxisOnly, "dev", "test", "prod"), true},
		"another environment":          {envs(AxisOnly, "prod"), envs(AxisOnly, "dev"), false},
		"all environments":             {same, envs(AxisOnly, "dev"), false},
		"one more exception":           {envs(AxisAll, "prod", "test"), envs(AxisAll, "prod"), true},
		"one exception less":           {same, envs(AxisAll, "prod"), false},
		"the excepted environment":     {envs(AxisOnly, "prod"), envs(AxisAll, "prod"), false},
		"one folder of all":            {keys(AxisOnly, "db"), same, true},
		"another folder":               {keys(AxisOnly, "api"), keys(AxisOnly, "db"), false},
		"a folder inside an exception": {keys(AxisOnly, "db/admin"), keys(AxisAll, "db"), false},
		"another capability":           {func(r *Rule) { r.Capability = CapEdit }, same, false},
		"another person":               {func(r *Rule) { r.Principal = "usr_b" }, same, false},
		"another org":                  {func(r *Rule) { r.Org = "org_b" }, same, false},
		"no project":                   {func(r *Rule) { r.Where.Projects = nil }, same, false},
	} {
		if got := rule(c.inner).Within(rule(c.outer)); got != c.want {
			t.Errorf("%s within the replaced rule = %v, want %v", name, got, c.want)
		}
	}
}
