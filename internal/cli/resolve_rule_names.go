package cli

import (
	"context"
	"net/url"
	"strings"

	"github.com/Hikyo-Org/hikyo/api"
)

// ruleItemShape is the structural, pre-authentication half of ruleItemProject: an
// item without a PROJECT: qualifier needs exactly one project. Whether a
// qualifier names a covered project is decided after names resolve to IDs.
func ruleItemShape(v string, nprojects int, flagName string) error {
	if i := strings.Index(v, ":"); i > 0 {
		return nil
	}
	if nprojects != 1 {
		return failf(ExitUsage, "hikyo access rule add: %s %q must be qualified as PROJECT:ID when the rule covers several projects", flagName, v)
	}
	return nil
}

// resolveRuleNames turns the names an `access rule add` took into IDs once the
// caller is authenticated (#1776): --in-project, the project qualifiers, and
// the environment and key items. Every project reference, in the project list and
// in qualifiers, is resolved to an ID before qualifier membership is checked, so
// `--in-project Backend --only-env prj_X:Prod` and the inverse both work.
// --only-env-name/--except-env-name stay names by design. All key selectors of one
// project resolve against a single catalogue fetch.
func resolveRuleNames(ctx context.Context, client *Client, resolved Resolved, projects []string, envs, folders, keys ruleAxisFlags) ([]string, ruleAxisFlags, ruleAxisFlags, ruleAxisFlags, error) {
	empty := ruleAxisFlags{}
	fail := func(err error) ([]string, ruleAxisFlags, ruleAxisFlags, ruleAxisFlags, error) {
		return nil, empty, empty, empty, err
	}
	byName := map[string]string{}
	ids := make([]string, 0, len(projects))
	for _, p := range projects {
		id, err := resolved.ResolveRef(ctx, DimProject, p)
		if err != nil {
			return fail(err)
		}
		byName[p] = id
		ids = append(ids, id)
	}
	// project maps a qualifier to a project ID. Every `X:` prefix of a folder item
	// is a project qualifier, never part of a literal path: a typo (`shp:secrets`)
	// would otherwise become a folder that matches nothing and silently leave the
	// intended folder reachable. A folder qualifier is accepted only when it is a
	// project ID or is spelled exactly as the rule names that project (--in-project,
	// or the default project's own spelling). A folder whose path contains a colon,
	// and so was never a qualifier, is written with an explicit one (`<project>:a:b`);
	// `shop:secrets` under a project selected by ID is therefore refused instead of
	// quietly changing meaning because `shop` happens to be that project's name.
	project := func(q string, item bool) (string, error) {
		if id, ok := byName[q]; ok {
			return id, nil
		}
		if serverIDShape(idPrefixes[DimProject], q) {
			return q, nil
		}
		if !item {
			return "", failf(ExitUsage, "--only-folder/--except-folder: %q before the colon is not a project this rule names; qualify the folder with a project ID or with the project spelled as in --in-project, write a folder path that contains a colon as PROJECT:a:b, or pass --literal-folders to send every folder item exactly as written", q)
		}
		return resolved.ResolveRef(ctx, DimProject, q)
	}
	qualify := func(v string, item bool) (string, error) {
		if i := strings.Index(v, ":"); i > 0 {
			id, err := project(v[:i], item)
			if err != nil {
				return "", err
			}
			return id + v[i:], nil
		}
		return v, nil
	}
	org, err := resolved.Require(DimOrg)
	if err != nil {
		return fail(err)
	}
	orgBase := api.PathPrefix + "/orgs/" + url.PathEscape(org)
	envCache := map[string][]namedID{}
	keyCatalogues := map[string]*keyCatalogue{}
	resolveItem := func(items []string, flagName string, one func(project, ref string) (string, error)) ([]string, error) {
		out := make([]string, 0, len(items))
		for _, v := range items {
			q, err := qualify(v, true)
			if err != nil {
				return nil, err
			}
			project, ref, err := ruleItemProject(q, ids, flagName)
			if err != nil {
				return nil, err
			}
			id, err := one(project, ref)
			if err != nil {
				return nil, err
			}
			out = append(out, project+":"+id)
		}
		return out, nil
	}
	envOne := func(project, ref string) (string, error) {
		if serverIDShape(idPrefixes[DimEnv], ref) {
			return ref, nil
		}
		list, ok := envCache[project]
		if !ok {
			var err error
			if list, err = fetchNamed(ctx, client, DimEnv, orgBase+"/projects/"+url.PathEscape(project)+"/environments"); err != nil {
				return "", err
			}
			envCache[project] = list
		}
		id, err := pickNamed("env", ref, list)
		if err == nil {
			announceResolved(client, "env", ref, id)
		}
		return id, err
	}
	keyOne := func(project, ref string) (string, error) {
		catalogue, ok := keyCatalogues[project]
		if !ok {
			catalogue = newKeyCatalogue(ctx, client, orgBase+"/projects/"+url.PathEscape(project)+"/keys")
			keyCatalogues[project] = catalogue
		}
		return catalogue.resolve(ref)
	}
	var out [3]ruleAxisFlags
	for i, ax := range []struct {
		in   ruleAxisFlags
		flag string
		one  func(string, string) (string, error)
	}{{envs, "--only-env/--except-env", envOne}, {keys, "--only-key/--except-key", keyOne}} {
		var err error
		if out[i].only, err = resolveItem(ax.in.only, ax.flag, ax.one); err != nil {
			return fail(err)
		}
		if out[i].except, err = resolveItem(ax.in.except, ax.flag, ax.one); err != nil {
			return fail(err)
		}
	}
	if folders.literal {
		out[2] = ruleAxisFlags{only: folders.only, except: folders.except, literal: true}
		return ids, out[0], out[2], out[1], nil
	}
	for _, v := range folders.only {
		q, err := qualify(v, false)
		if err != nil {
			return fail(err)
		}
		out[2].only = append(out[2].only, q)
	}
	for _, v := range folders.except {
		q, err := qualify(v, false)
		if err != nil {
			return fail(err)
		}
		out[2].except = append(out[2].except, q)
	}
	return ids, out[0], out[2], out[1], nil
}
