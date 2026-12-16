package cli

import (
	"context"
	"net/url"
	"strings"

	"github.com/Hikyo-Org/hikyo/api"
)

// resolveRuleNames turns the names an `access rule add` took into IDs once the
// caller is authenticated (#1776): --in-project, the project qualifiers, and
// the environment and key items. Folder paths are not objects and only have
// their project qualifier mapped. --only-env-name/--except-env-name stay names
// by design and are not touched.
func resolveRuleNames(ctx context.Context, client *Client, resolved Resolved, projects []string, envs, folders, keys ruleAxisFlags) ([]string, ruleAxisFlags, ruleAxisFlags, ruleAxisFlags, error) {
	empty := ruleAxisFlags{}
	byName := map[string]string{}
	ids := make([]string, 0, len(projects))
	for _, p := range projects {
		id, err := resolved.ResolveRef(ctx, DimProject, p)
		if err != nil {
			return nil, empty, empty, empty, err
		}
		byName[p] = id
		ids = append(ids, id)
	}
	qualify := func(v string) string {
		if i := strings.Index(v, ":"); i > 0 {
			if id, ok := byName[v[:i]]; ok {
				return id + v[i:]
			}
		}
		return v
	}
	org, err := resolved.Require(DimOrg)
	if err != nil {
		return nil, empty, empty, empty, err
	}
	orgBase := api.PathPrefix + "/orgs/" + url.PathEscape(org)
	envCache := map[string][]namedID{}
	resolveItem := func(items []string, flagName string, one func(project, ref string) (string, error)) ([]string, error) {
		out := make([]string, 0, len(items))
		for _, v := range items {
			project, ref, err := ruleItemProject(qualify(v), ids, flagName)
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
		if strings.HasPrefix(ref, idPrefixes[DimEnv]) {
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
		got, err := resolveKeyRefs(ctx, client, orgBase+"/projects/"+url.PathEscape(project)+"/keys", []string{ref})
		if err != nil {
			return "", err
		}
		return got[0], nil
	}
	var out [3]ruleAxisFlags
	for i, ax := range []struct {
		in   ruleAxisFlags
		flag string
		one  func(string, string) (string, error)
	}{{envs, "--only-env/--except-env", envOne}, {keys, "--only-key/--except-key", keyOne}} {
		var err error
		if out[i].only, err = resolveItem(ax.in.only, ax.flag, ax.one); err != nil {
			return nil, empty, empty, empty, err
		}
		if out[i].except, err = resolveItem(ax.in.except, ax.flag, ax.one); err != nil {
			return nil, empty, empty, empty, err
		}
	}
	for _, v := range folders.only {
		out[2].only = append(out[2].only, qualify(v))
	}
	for _, v := range folders.except {
		out[2].except = append(out[2].except, qualify(v))
	}
	return ids, out[0], out[2], out[1], nil
}
