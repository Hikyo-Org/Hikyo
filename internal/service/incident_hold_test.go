package service

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// narrows lets a rule replacement past an open incident, so a wrong true would be
// new access (#1835).
func TestNarrows(t *testing.T) {
	rule := func(changes ...func(*domain.Rule)) domain.Rule {
		r := domain.Rule{Principal: "usr_a", Capability: domain.CapEdit, Org: "org_a", Where: domain.Where{
			Projects: []domain.ProjectID{"p1", "p2"}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll, Keys: map[domain.ProjectID][]domain.RuleKeyItem{}}}
		for _, change := range changes {
			change(&r)
		}
		return r
	}
	envs := func(mode domain.AxisMode, names ...string) func(*domain.Rule) {
		return func(r *domain.Rule) { r.Where.EnvMode, r.Where.EnvNames = mode, names }
	}
	keys := func(mode domain.AxisMode, items ...domain.RuleKeyItem) func(*domain.Rule) {
		return func(r *domain.Rule) {
			r.Where.KeyMode = mode
			projects := r.Where.Projects
			if r.Where.AllProjects {
				projects = []domain.ProjectID{domain.AnyProject}
			}
			for _, p := range projects {
				r.Where.Keys[p] = items
			}
		}
	}
	folder := func(f string) domain.RuleKeyItem { return domain.RuleKeyItem{Folder: f, IsFolder: true} }
	key := func(id string) domain.RuleKeyItem { return domain.RuleKeyItem{KeyID: id} }
	all := func(r *domain.Rule) { r.Where.AllProjects, r.Where.Projects = true, nil }
	one := func(r *domain.Rule) { r.Where.Projects = []domain.ProjectID{"p1"} }
	for name, c := range map[string]struct {
		next, old domain.Rule
		want      bool
	}{
		"the same rule":                         {rule(), rule(), true},
		"one of two projects":                   {rule(one), rule(), true},
		"a second project":                      {rule(), rule(one), false},
		"a project of all projects":             {rule(one), rule(all), true},
		"all projects":                          {rule(all), rule(), false},
		"all projects in fewer environments":    {rule(all, envs(domain.AxisOnly, "dev")), rule(all), true},
		"one environment of three":              {rule(envs(domain.AxisOnly, "dev")), rule(envs(domain.AxisOnly, "dev", "test", "prod")), true},
		"another environment":                   {rule(envs(domain.AxisOnly, "prod")), rule(envs(domain.AxisOnly, "dev")), false},
		"all environments":                      {rule(), rule(envs(domain.AxisOnly, "dev")), false},
		"only dev, from all but prod":           {rule(envs(domain.AxisOnly, "dev")), rule(envs(domain.AxisAll, "prod")), true},
		"only prod, from all but prod":          {rule(envs(domain.AxisOnly, "prod")), rule(envs(domain.AxisAll, "prod")), false},
		"one exception less":                    {rule(), rule(envs(domain.AxisAll, "prod")), false},
		"a wider folder exception":              {rule(keys(domain.AxisAll, folder("db"))), rule(keys(domain.AxisAll, folder("db/admin"))), true},
		"a smaller folder exception":            {rule(keys(domain.AxisAll, folder("db/admin"))), rule(keys(domain.AxisAll, folder("db"))), false},
		"a folder inside an exception":          {rule(keys(domain.AxisOnly, folder("db/admin"))), rule(keys(domain.AxisAll, folder("db"))), false},
		"a project without the old exception":   {rule(one), rule(all, keys(domain.AxisAll, folder("db"))), false},
		"a project with the old exception":      {rule(one, keys(domain.AxisAll, folder("db"))), rule(all, keys(domain.AxisAll, folder("db"))), true},
		"one key of two":                        {rule(one, keys(domain.AxisOnly, key("k1"))), rule(one, keys(domain.AxisOnly, key("k1"), key("k2"))), true},
		"one key of a folder":                   {rule(one, keys(domain.AxisOnly, key("k1"))), rule(one, keys(domain.AxisOnly, folder("db"))), true},
		"a key of another folder":               {rule(one, keys(domain.AxisOnly, key("k3"))), rule(one, keys(domain.AxisOnly, folder("db"))), false},
		"a key whose folder is unknown":         {rule(one, keys(domain.AxisOnly, key("k9"))), rule(one, keys(domain.AxisOnly, folder("db"))), false},
		"another key":                           {rule(one, keys(domain.AxisOnly, key("k3"))), rule(one, keys(domain.AxisOnly, key("k1"))), false},
		"a key that may be in an excepted part": {rule(one, keys(domain.AxisOnly, key("k1"))), rule(one, keys(domain.AxisAll, folder("db"))), false},
		"another capability":                    {rule(func(r *domain.Rule) { r.Capability = domain.CapPin }), rule(), false},
		"another person":                        {rule(func(r *domain.Rule) { r.Principal = "usr_b" }), rule(), false},
		"another org":                           {rule(func(r *domain.Rule) { r.Org = "org_b" }), rule(), false},
		"no project":                            {rule(func(r *domain.Rule) { r.Where.Projects = nil }), rule(), false},
	} {
		if got := narrows(c.old, c.next, ruleKeyFolders{"p1": {"k1": "db", "k3": "other"}}); got != c.want {
			t.Errorf("%s: narrows = %v, want %v", name, got, c.want)
		}
	}
}

// A retried transaction asks again, so one attempt must not write its verdict into
// the listing the next one starts from; the lookups of the listing stay usable.
func TestSetReplacementsApartReturnsACopy(t *testing.T) {
	listed := newCollector(0)
	listed.add(domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, "cred", domain.Scope{Org: "org_a", Project: "p1"}, true)
	apart, err := setReplacementsApart(t.Context(), nil, authz.Incident{}, listed)
	if err != nil {
		t.Fatal(err)
	}
	apart.cands[0].owner = domain.OwnerConsumerAdoption
	if listed.cands[0].owner != domain.OwnerMachineCredential {
		t.Fatal("the copy shares its candidates with the listing")
	}
	apart.add(domain.OwnerAdapterTargetPause, domain.ObjectKindAdapterTarget, "target", domain.Scope{Org: "org_a", Project: "p1"}, true)
	if len(apart.cands) != 2 {
		t.Fatalf("candidates after another source = %d, want 2", len(apart.cands))
	}
}

// An org incident leaves people and their linked identities out of a repeated listing;
// an account incident lists what the account gained.
func TestSplitListing(t *testing.T) {
	scope := domain.Scope{Org: "org_a"}
	found := newCollector(0)
	found.add(domain.OwnerAccountContain, domain.ObjectKindAccount, "usr_new", scope, true)
	found.noRevokeOwner(domain.OwnerExternalIdentity, domain.ObjectKindExternalIdentity, "eid_new", scope)
	found.truncated(domain.OwnerExternalIdentity, "usr_new", scope)
	found.truncated(domain.OwnerRotationHalt, "org_a", scope)
	for kind, want := range map[domain.IncidentScopeKind]int{domain.IncidentScopeOrg: 1, domain.IncidentScopeAccount: 4} {
		covered, later := splitListing(authz.Incident{ScopeKind: kind, ScopeID: "org_a", OrgID: "org_a"}, found)
		if len(covered.cands) != 0 || len(later.cands) != want || later.cands[want-1].owner != domain.OwnerRotationHalt {
			t.Errorf("%s incident: covered %+v, later %+v; want %d later, the marker last", kind, covered.cands, later.cands, want)
		}
	}
}

// A lower version bound gives something only when the operation then accepts an older
// version, and a compromised version is good for reading only.
func TestTransitAccessGivesAnOlderVersion(t *testing.T) {
	type bounds struct{ encrypt, decrypt, compromised uint32 }
	for _, tc := range []struct {
		op      string
		was, is bounds
		want    bool
	}{
		{TransitOpEncrypt, bounds{3, 1, 0}, bounds{2, 1, 0}, true},
		{TransitOpEncrypt, bounds{3, 1, 1}, bounds{2, 1, 1}, true},
		{TransitOpEncrypt, bounds{3, 1, 2}, bounds{2, 1, 2}, false},
		{TransitOpSign, bounds{3, 1, 2}, bounds{1, 1, 2}, false},
		{TransitOpHMAC, bounds{4, 1, 2}, bounds{1, 1, 2}, true},
		{TransitOpVerify, bounds{3, 3, 2}, bounds{3, 1, 2}, false},
		{TransitOpHMACVerify, bounds{3, 3, 1}, bounds{3, 1, 1}, true},
		{TransitOpDecrypt, bounds{3, 3, 2}, bounds{3, 1, 2}, true},
		{TransitOpRewrap, bounds{3, 3, 2}, bounds{3, 1, 2}, true},
		{TransitOpDataKey, bounds{3, 3, 0}, bounds{1, 1, 0}, false},
	} {
		access := func(b bounds) transitAccess {
			return transitAccess{state: TransitStateActive, allowed: []string{tc.op}, minEncrypt: b.encrypt, minDecrypt: b.decrypt, compromised: b.compromised}
		}
		if got := access(tc.is).gives("usr_a", access(tc.was)); got != tc.want {
			t.Errorf("%s from %+v to %+v gives = %v, want %v", tc.op, tc.was, tc.is, got, tc.want)
		}
	}
}
