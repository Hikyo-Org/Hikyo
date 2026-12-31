package cli

import (
	"context"
	"flag"
	"net/http"
	"net/url"
	"strings"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// `hikyo access who-can` (member-access-rules ADR D10) is the CLI spelling of
// `rule.resolve`. The server evaluates, including environment selectors that
// bind by name; this verb only prints the answer.
func runAccessWhoCan(ctx context.Context, ios IO, args []string) error {
	var format, permission, key string
	st, flags, err := parseCommon("access who-can", ios, args, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		fs.StringVar(&permission, "permission", "", "the capability to ask about")
		fs.StringVar(&key, "key", "", "the key name or ID to ask about (default: the whole environment)")
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	// Syntax before resolution and before any session lookup.
	if err := flags.checkNoPositionals("access who-can"); err != nil {
		return err
	}
	// An empty --key is a mistake, not a question about the whole environment.
	if permission == "" || (flags.provided["key"] && key == "") {
		return failf(ExitUsage, "usage: hikyo access who-can --permission <atom> [--project <name-or-id>] [--env <name-or-id>] [--key <name-or-id>]")
	}
	resolved, err := Resolve(st, ios.Env, flags.Flags, ios.Workdir)
	if err != nil {
		return err
	}
	// Scope is required before authentication so a usage error never depends on a
	// session; the IDs are read again once names can be looked up (#1776).
	for _, dim := range []Dimension{DimOrg, DimProject, DimEnv} {
		if _, err = resolved.Require(dim); err != nil {
			return err
		}
	}
	client, _, resolved, err := authenticatedNamedTarget(ctx, st, ios, flags, resolved, false)
	if err != nil {
		return err
	}
	var ids [3]string
	for i, dim := range []Dimension{DimOrg, DimProject, DimEnv} {
		if ids[i], err = resolved.Require(dim); err != nil {
			return err
		}
	}
	query := url.Values{"permission": {permission}}
	if key != "" {
		keyIDs, err := resolveKeyRefs(ctx, client, api.PathPrefix+"/orgs/"+url.PathEscape(ids[0])+"/projects/"+url.PathEscape(ids[1])+"/keys", []string{key})
		if err != nil {
			return err
		}
		query.Set("key", keyIDs[0])
	}
	var answer apigen.AccessResolution
	path := api.PathPrefix + "/orgs/" + url.PathEscape(ids[0]) + "/projects/" + url.PathEscape(ids[1]) +
		"/environments/" + url.PathEscape(ids[2]) + "/access?" + query.Encode()
	if err := client.Do(ctx, http.MethodGet, path, nil, &answer); err != nil {
		return err
	}
	return Render(ios.Stdout, f, whoCanTable(answer))
}

func whoCanTable(answer apigen.AccessResolution) Table {
	var rows [][]string
	for _, group := range []struct {
		state      string
		principals []apigen.AccessPrincipal
	}{{"can", answer.Can}, {"excepted", answer.Excepted}, {"needs_see", answer.NeedsSee}, {"none", answer.None}} {
		for _, p := range group.principals {
			rows = append(rows, []string{group.state, idWithName(p.PrincipalId, p.PrincipalName), string(p.Kind), whoCanVia(p)})
		}
	}
	return Table{Columns: []string{"STATE", "PRINCIPAL", "KIND", "VIA"}, KeepBackslashes: []string{"PRINCIPAL", "VIA"}, Rows: rows, JSON: answer}
}

// whoCanVia names what decided a principal's state: the grants and rules that
// give the permission, or each rule that would and what of it leaves this out.
func whoCanVia(p apigen.AccessPrincipal) string {
	var via []string
	for _, g := range p.Grants {
		switch {
		case g.EnvironmentId != nil:
			via = append(via, "environment grant")
		case g.ProjectId != nil:
			via = append(via, "project grant")
		default:
			via = append(via, "org grant")
		}
	}
	for _, r := range p.Rules {
		via = append(via, "rule "+r)
	}
	for _, e := range p.Excepts {
		var out []string
		for _, env := range e.Environments {
			out = append(out, "env:"+env)
		}
		for _, k := range e.Keys {
			switch {
			case k.Folder != nil && *k.Folder == "":
				out = append(out, "folder:(root)")
			case k.Folder != nil:
				out = append(out, "folder:"+displaySafe(*k.Folder))
			case k.Key != nil:
				out = append(out, "key:"+*k.Key)
			}
		}
		text := "rule " + e.Rule
		if len(out) > 0 {
			text += " except " + strings.Join(out, ", ")
		}
		if e.KeyLimited {
			// Not a claim that any current key matches (#1912).
			text += " limited by a folder or key restriction"
			// An except that removes this environment leaves nothing for a key to reach.
			if len(e.Environments) == 0 {
				text += ", check a specific key with --key"
			}
		}
		via = append(via, text)
	}
	if len(via) == 0 {
		return "-"
	}
	return strings.Join(via, "; ")
}
