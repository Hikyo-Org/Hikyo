package cli

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// `hikyo access rule list|add|remove` (member-access-rules ADR). A rule is one
// capability for one principal with a where of projects, environments and
// keys; an edit is `remove` plus `add`. A machine principal's rule names its
// owning project only and no keys or folders.
//
// Spelling: --org/--project/--env are the scope flags every verb shares, so
// the rule's own axes take distinct names. --in-project (repeatable) names
// the rule's projects and defaults to the resolved project. Environments are
// --only-env or --except-env, keys --only-folder/--only-key or
// --except-folder/--except-key; one axis takes only-items or except-items,
// never both. An environment or key id belongs to one project: qualify it as
// PROJECT:ID when the rule names several. --only-env-name/--except-env-name
// select environments by name in every project of the rule, including ones
// created or renamed to that name later (#1447, API revision 22). A folder
// applies to every project of the rule unless qualified the same way.
//
// --all-projects makes the rule cover every project of the org, including
// projects created later (#1446). The CLI first lists the org's projects and
// sends them with project_mode all; the server refuses the rule if that list
// is stale. Such a rule selects environments by name only and narrows keys
// by unqualified folders only.

// ruleAxisFlags collects one axis's only- and except-items.
type ruleAxisFlags struct {
	only, except stringList
	// literal (folders only) sends every item exactly as written, applied in every
	// project the rule covers, and reads no PROJECT: qualifier.
	literal bool
}

func (a ruleAxisFlags) mode() (apigen.RuleAxisMode, []string) {
	if len(a.only) > 0 {
		return apigen.RuleAxisModeOnly, a.only
	}
	return apigen.RuleAxisModeAll, a.except
}

func runAccessRule(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("access rule", args, "list", "add", "remove")
	if err != nil {
		return err
	}
	var format, principal, capability string
	var allProjects bool
	var projects stringList
	var envs, envNames, folders, keys ruleAxisFlags
	st, flags, err := parseCommon("access rule "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		if sub == "add" {
			fs.StringVar(&principal, "principal", "", "the person or machine principal receiving the rule")
			fs.StringVar(&capability, "capability", "", "the capability the rule carries")
			fs.Var(&projects, "in-project", "repeatable: a project the rule covers (default: the resolved project)")
			fs.BoolVar(&allProjects, "all-projects", false, "cover every project of the org, including projects created later")
			fs.Var(&envs.only, "only-env", "repeatable: cover only this environment ([PROJECT:]ENV)")
			fs.Var(&envs.except, "except-env", "repeatable: cover every environment except this one ([PROJECT:]ENV)")
			fs.Var(&envNames.only, "only-env-name", "repeatable: cover only environments with this name, in every project of the rule")
			fs.Var(&envNames.except, "except-env-name", "repeatable: cover every environment except those with this name, in every project of the rule")
			fs.BoolVar(&folders.literal, "literal-folders", false, "send every --only-folder/--except-folder item exactly as written, in every project the rule covers; no PROJECT: qualifier is read")
			fs.Var(&folders.only, "only-folder", "repeatable: cover only keys in this folder ([PROJECT:]PATH)")
			fs.Var(&folders.except, "except-folder", "repeatable: cover every key except this folder and its subfolders ([PROJECT:]PATH)")
			fs.Var(&keys.only, "only-key", "repeatable: cover only this key ([PROJECT:]KEY)")
			fs.Var(&keys.except, "except-key", "repeatable: cover every key except this one ([PROJECT:]KEY)")
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	// Syntax before resolution and before any session lookup.
	if sub == "remove" {
		if len(flags.positionals) != 1 {
			return failf(ExitUsage, "usage: hikyo access rule remove <rule>")
		}
	} else if err := flags.checkNoPositionals("access rule " + sub); err != nil {
		return err
	}
	if sub == "add" {
		switch {
		case principal == "" || capability == "":
			return failf(ExitUsage, "usage: hikyo access rule add --principal <id> --capability <atom> [--in-project P... | --all-projects] [--only-env|--except-env E]... [--only-folder|--except-folder F]... [--only-key|--except-key K]...")
		case len(envs.only)+len(envNames.only) > 0 && len(envs.except)+len(envNames.except) > 0:
			return failf(ExitUsage, "hikyo access rule add: --only-env/--only-env-name and --except-env/--except-env-name are two readings of one axis; choose one")
		case (len(folders.only) > 0 || len(keys.only) > 0) && (len(folders.except) > 0 || len(keys.except) > 0):
			return failf(ExitUsage, "hikyo access rule add: --only-folder/--only-key and --except-folder/--except-key are two readings of one axis; choose one")
		case len(envs.only)+len(envs.except) > 0 && len(envNames.only)+len(envNames.except) > 0:
			return failf(ExitUsage, "hikyo access rule add: select environments by id (--only-env/--except-env) or by name (--only-env-name/--except-env-name), not both")
		case allProjects && len(projects) > 0:
			return failf(ExitUsage, "hikyo access rule add: --all-projects and --in-project are two readings of the project axis; choose one")
		case allProjects && len(envs.only)+len(envs.except) > 0:
			return failf(ExitUsage, "hikyo access rule add: a rule over all projects selects environments by name; use --only-env-name/--except-env-name")
		case allProjects && len(keys.only)+len(keys.except) > 0:
			return failf(ExitUsage, "hikyo access rule add: a rule over all projects narrows keys by folder only; a key belongs to one project")
		case allProjects && !folders.literal && slices.ContainsFunc(slices.Concat(folders.only, folders.except), func(v string) bool { return strings.Contains(v, ":") }):
			// Such a rule applies its folders in every project, so a qualifier has
			// nothing to select and a colon path cannot be told from a typo. No string
			// is reinterpreted: the caller either drops the colon or opts in to literal
			// folders.
			return failf(ExitUsage, "hikyo access rule add: a rule over all projects applies its folders in every project; drop the PROJECT: qualifier. To send a folder path that contains a colon exactly as written, pass --literal-folders")
		case slices.ContainsFunc(slices.Concat(envs.only, envs.except, keys.only, keys.except), func(v string) bool { return strings.HasPrefix(v, ":") }),
			!folders.literal && slices.ContainsFunc(slices.Concat(folders.only, folders.except), func(v string) bool { return strings.HasPrefix(v, ":") }):
			return failf(ExitUsage, "hikyo access rule add: an item may not start with a colon: the project qualifier before it is empty (to send a folder path exactly as written, pass --literal-folders)")
		}
	}

	resolved, err := Resolve(st, ios.Env, flags.Flags, ios.Workdir)
	if err != nil {
		return err
	}
	if _, err = resolved.Require(DimOrg); err != nil {
		return err
	}
	// The raw spelling is validated before authentication; the request itself
	// is rebuilt from IDs once names can be looked up (#1776).
	var inProject []string
	if sub == "add" && !allProjects {
		if len(projects) == 0 {
			// The default project keeps the spelling it was given in (a name or an
			// ID), so a PROJECT: qualifier written the same way still matches it.
			project, err := resolved.Require(DimProject)
			if err != nil {
				return err
			}
			projects = stringList{project}
		}
		inProject = slices.Clone(projects)
		for _, item := range append(slices.Clone(envs.only), envs.except...) {
			if err = ruleItemShape(item, len(projects), "--only-env/--except-env"); err != nil {
				return err
			}
		}
		for _, item := range append(slices.Clone(keys.only), keys.except...) {
			if err = ruleItemShape(item, len(projects), "--only-key/--except-key"); err != nil {
				return err
			}
		}
	}
	client, artifact, resolved, err := authenticatedNamedTarget(ctx, st, ios, flags, resolved, false)
	if err != nil {
		return err
	}
	org, err := resolved.Require(DimOrg)
	if err != nil {
		return err
	}
	base := api.PathPrefix + "/orgs/" + url.PathEscape(org)
	var body apigen.CreateRuleRequest
	if sub == "add" && !allProjects {
		ids, renv, rfolders, rkeys, err := resolveRuleNames(ctx, client, resolved, inProject, envs, folders, keys)
		if err != nil {
			return err
		}
		if body, err = ruleRequest(principal, capability, ids, renv, rfolders, rkeys); err != nil {
			return err
		}
	}
	if sub == "add" && allProjects {
		if body, err = allProjectsRuleRequest(ctx, client, base, principal, capability, folders); err != nil {
			return err
		}
	}
	// Without --only-env/--except-env the rule is sent by name (an empty list
	// for every environment), so the server can tell it from an old client
	// that cannot show hidden exceptions (#1447).
	if sub == "add" && len(envs.only)+len(envs.except) == 0 {
		meta, err := client.Meta(ctx)
		if err != nil {
			return err
		}
		named := len(envNames.only)+len(envNames.except) > 0
		if named && meta.ApiRevision < envNamesRevision {
			// An all-projects rule takes no id flags, so it is not offered them.
			fallback := "use --only-env/--except-env"
			if allProjects {
				fallback = "create one rule per project with --in-project and --only-env/--except-env"
			}
			return failf(ExitRefused, "this instance is running %s (API revision %d) and does not select environments by name, which needs revision %d. Upgrade the server, or %s.",
				meta.ServerVersion, meta.ApiRevision, envNamesRevision, fallback)
		}
		if meta.ApiRevision >= envNamesRevision {
			withEnvNames(&body, envNames)
		}
	}

	switch sub {
	case "list":
		path := base + "/rules"
		project, err := resolved.Optional(DimProject)
		if err != nil {
			return err
		}
		if project != "" {
			path = base + "/projects/" + url.PathEscape(project) + "/rules"
		}
		var list apigen.RuleList
		if err := client.Do(ctx, http.MethodGet, path, nil, &list); err != nil {
			return err
		}
		return Render(ios.Stdout, f, ruleTable(list))
	case "add":
		if capability == "reveal" {
			if _, err := requireHumanSession("hikyo access rule add --capability reveal", artifact); err != nil {
				return err
			}
		}
		var rule apigen.Rule
		attempt := func() error { return client.Do(ctx, http.MethodPost, base+"/rules", body, &rule) }
		projectBase := base + "/projects/" + url.PathEscape(body.Where.Projects[0])
		if err := withWideningCeremony(ctx, client, st, ios, artifact, projectBase, disclosure{authorized: true,
			browser: "make the change in the browser's Machine access page, which asks for a passkey (its editor lists existing environments only, so add a new name in a separate rule)"}, attempt); err != nil {
			return err
		}
		return Render(ios.Stdout, f, ruleTable(apigen.RuleList{Items: []apigen.Rule{rule}, Count: 1}))
	default: // remove
		return client.Do(ctx, http.MethodDelete, base+"/rules/"+url.PathEscape(flags.positional()), nil, nil)
	}
}

// withWideningCeremony runs a write that may widen a machine principal's
// reach. The server refuses such a widening once per environment without a
// live reauthentication window, naming it; the ceremony opens the window
// there and the write runs again. Every other outcome returns as it is.
// d names the write for the ceremony's prompt and refusals.
func withWideningCeremony(ctx context.Context, client *Client, st *State, ios IO, artifact AuthArtifact,
	projectBase string, d disclosure, attempt func() error) error {
	err := attempt()
	var session *SessionArtifact
	tried := map[string]bool{}
	for {
		env := wideningEnv(err)
		if env == "" {
			return err
		}
		// Named again: that window ran out (one code opens one environment, a
		// code works once) or is bound elsewhere. Another ceremony would loop.
		if tried[env] {
			elsewhere := d.browser
			if elsewhere == "" {
				elsewhere = "make the change in the browser"
			}
			return failf(ExitRefused, "the reauthentication over %s no longer counted when the change was sent again, so nothing was written; "+
				"with many environments the first window expires before the last one opens, so raise the reauthentication window "+
				"or %s", env, elsewhere)
		}
		tried[env] = true
		if session == nil {
			s, serr := requireHumanSession("CLI reauthentication", artifact)
			if serr != nil {
				return serr
			}
			session = &s
		}
		if cerr := ensureRevealWindow(ctx, client, st, ios, session, projectBase, env, d, err); cerr != nil {
			return cerr
		}
		err = attempt()
	}
}

// wideningEnv returns the environment a machine widening refusal asks the
// caller to reauthenticate over, or "" for any other outcome.
func wideningEnv(err error) string {
	var e *Error
	if !errors.As(err, &e) || e.Code != ExitRefused {
		return ""
	}
	const prefix = "reauthenticate over the environments this operation makes reachable, then retry ("
	rest, ok := strings.CutPrefix(e.Detail, prefix)
	if !ok {
		return ""
	}
	env, ok := strings.CutSuffix(rest, ")")
	if !ok {
		return ""
	}
	return env
}

// envNamesRevision is the API revision that selects environments by name.
const envNamesRevision = 22

// withEnvNames selects a create body's environments by rule-wide names.
func withEnvNames(body *apigen.CreateRuleRequest, names ruleAxisFlags) {
	mode, items := names.mode()
	body.Where.Environments.Mode = mode
	list := make([]apigen.EntityName, 0, len(items))
	for _, v := range items {
		list = append(list, apigen.EntityName(v))
	}
	body.Where.Environments.Names = &list
}

// ruleRequest builds the create body from the flags, binding every item to
// one of the rule's projects.
func ruleRequest(principal, capability string, projects []string, envs, folders, keys ruleAxisFlags) (apigen.CreateRuleRequest, error) {
	where := apigen.RuleWhere{
		Projects:     slices.Clone(projects),
		Environments: apigen.RuleEnvironmentAxis{Items: []apigen.RuleEnvironmentItem{}},
		Keys:         apigen.RuleKeyAxis{Items: []apigen.RuleKeyItem{}},
	}
	var items []string
	where.Environments.Mode, items = envs.mode()
	for _, v := range items {
		project, id, err := ruleItemProject(v, projects, "--only-env/--except-env")
		if err != nil {
			return apigen.CreateRuleRequest{}, err
		}
		where.Environments.Items = append(where.Environments.Items, apigen.RuleEnvironmentItem{Project: project, Environment: id})
	}
	folderMode, folderItems := folders.mode()
	keyMode, keyItems := keys.mode()
	where.Keys.Mode = apigen.RuleAxisModeAll
	if folderMode == apigen.RuleAxisModeOnly || keyMode == apigen.RuleAxisModeOnly {
		where.Keys.Mode = apigen.RuleAxisModeOnly
	}
	for _, v := range folderItems {
		targets := projects
		path := v
		if i := strings.Index(v, ":"); i > 0 && !folders.literal {
			switch {
			case slices.Contains(projects, v[:i]):
				targets, path = []string{v[:i]}, v[i+1:]
			case strings.HasPrefix(v[:i], "prj_"):
				// A mistyped or uncovered project qualifier must not become a
				// literal folder name: under --except-folder that would match
				// nothing and silently leave the folder reachable.
				return apigen.CreateRuleRequest{}, failf(ExitUsage,
					"hikyo access rule add: --only-folder/--except-folder %q names project %q, which the rule does not cover", v, v[:i])
			}
		}
		for _, project := range targets {
			folder := path
			where.Keys.Items = append(where.Keys.Items, apigen.RuleKeyItem{Project: project, Folder: &folder})
		}
	}
	for _, v := range keyItems {
		project, id, err := ruleItemProject(v, projects, "--only-key/--except-key")
		if err != nil {
			return apigen.CreateRuleRequest{}, err
		}
		where.Keys.Items = append(where.Keys.Items, apigen.RuleKeyItem{Project: project, Key: &id})
	}
	return apigen.CreateRuleRequest{Principal: principal, Capability: apigen.RuleCapability(capability), Where: where}, nil
}

// allProjectsRuleRequest lists the org's current projects and builds an
// all-projects create over exactly them, the folders repeated under each
// (owner decision R2): the server refuses it if the list is stale by then.
func allProjectsRuleRequest(ctx context.Context, client *Client, base, principal, capability string, folders ruleAxisFlags) (apigen.CreateRuleRequest, error) {
	var list apigen.ProjectList
	if err := client.Do(ctx, http.MethodGet, base+"/projects", nil, &list); err != nil {
		return apigen.CreateRuleRequest{}, err
	}
	if len(list.Items) == 0 {
		return apigen.CreateRuleRequest{}, failf(ExitUsage, "hikyo access rule add: the organisation has no project; create one before a rule over all projects")
	}
	projects := make([]string, 0, len(list.Items))
	for _, p := range list.Items {
		projects = append(projects, p.Id)
	}
	// Folders apply in every project and carry no qualifier, so they are added
	// here and never read as PROJECT: selectors. Items reach this point either
	// colon-free or under --literal-folders, and are sent exactly as written.
	body, err := ruleRequest(principal, capability, projects, ruleAxisFlags{}, ruleAxisFlags{}, ruleAxisFlags{})
	if err != nil {
		return apigen.CreateRuleRequest{}, err
	}
	folderMode, items := folders.mode()
	if folderMode == apigen.RuleAxisModeOnly {
		body.Where.Keys.Mode = apigen.RuleAxisModeOnly
	}
	for _, v := range items {
		for _, project := range projects {
			folder := v
			body.Where.Keys.Items = append(body.Where.Keys.Items, apigen.RuleKeyItem{Project: project, Folder: &folder})
		}
	}
	mode := apigen.RuleProjectModeAll
	body.Where.ProjectMode = &mode
	return body, nil
}

// ruleItemProject resolves an environment or key item to its project: a
// PROJECT:ID qualifier, or the rule's only project.
func ruleItemProject(v string, projects []string, flagName string) (string, string, error) {
	if i := strings.Index(v, ":"); i > 0 {
		if !slices.Contains(projects, v[:i]) {
			return "", "", failf(ExitUsage, "hikyo access rule add: %s %q names project %q, which the rule does not cover", flagName, v, v[:i])
		}
		return v[:i], v[i+1:], nil
	}
	if len(projects) != 1 {
		return "", "", failf(ExitUsage, "hikyo access rule add: %s %q must be qualified as PROJECT:ID when the rule covers several projects", flagName, v)
	}
	return projects[0], v, nil
}

var ruleColumns = []string{"ID", "PRINCIPAL", "CAPABILITY", "PROJECTS", "ENVIRONMENTS", "KEYS"}

func ruleTable(list apigen.RuleList) Table {
	rows := make([][]string, 0, len(list.Items))
	for _, r := range list.Items {
		w := r.Where
		// An all-projects rule reads back expanded over the org's current
		// projects with its folders repeated under each; it shows once.
		all := w.ProjectMode != nil && *w.ProjectMode == apigen.RuleProjectModeAll
		multi := len(w.Projects) > 1 && !all
		qualify := func(project, v string) string {
			if multi {
				return project + ":" + v
			}
			return v
		}
		projects := strings.Join(w.Projects, ", ")
		if all {
			projects = "all projects (now " + projects + ")"
		}
		if r.OtherProjects && !all {
			projects += " (and other projects)"
		}
		envItems := make([]string, 0, len(w.Environments.Items))
		for _, it := range w.Environments.Items {
			envItems = append(envItems, qualify(it.Project, it.Environment))
		}
		if w.Environments.Names != nil {
			// Names are the rule's selector (revision 22); ids are what they match now.
			envItems = envItems[:0]
			for _, name := range *w.Environments.Names {
				envItems = append(envItems, "name:"+string(name))
			}
		}
		keyItems := make([]string, 0, len(w.Keys.Items))
		for _, it := range w.Keys.Items {
			if all && len(w.Projects) > 0 && it.Project != w.Projects[0] {
				continue
			}
			switch {
			case it.Folder != nil && *it.Folder == "":
				keyItems = append(keyItems, qualify(it.Project, "folder:(root)"))
			case it.Folder != nil:
				keyItems = append(keyItems, qualify(it.Project, "folder:"+cleanName(*it.Folder)))
			case it.Key != nil:
				keyItems = append(keyItems, qualify(it.Project, "key:"+*it.Key))
			}
		}
		envText := ruleAxisText(w.Environments.Mode, envItems)
		if r.Fault != nil {
			envText = "disabled: " + *r.Fault
		}
		rows = append(rows, []string{
			r.Id, idWithName(r.PrincipalId, r.PrincipalName), string(r.Capability), projects,
			envText, ruleAxisText(w.Keys.Mode, keyItems),
		})
	}
	return Table{Columns: ruleColumns, KeepBackslashes: []string{"PRINCIPAL", "KEYS"}, Rows: rows, JSON: list}
}

func ruleAxisText(mode apigen.RuleAxisMode, items []string) string {
	switch {
	case mode == apigen.RuleAxisModeOnly:
		return "only " + strings.Join(items, ", ")
	case len(items) == 0:
		return "all"
	default:
		return "all except " + strings.Join(items, ", ")
	}
}
