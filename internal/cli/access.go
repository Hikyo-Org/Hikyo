package cli

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/disclose"
)

// templateWire maps the CLI spelling `instance-admin` to the v1 wire name
// `operator`; both are accepted on input.
func templateWire(name string) apigen.RoleTemplate {
	if name == "instance-admin" {
		return apigen.RoleTemplate("operator")
	}
	return apigen.RoleTemplate(name)
}

// templateLabel is the CLI output spelling of a wire template name.
func templateLabel[T ~string](wire T) string {
	if wire == "operator" {
		return "instance-admin"
	}
	return string(wire)
}

// The access verbs (#55): `hikyo access grant list|add|remove|template` and
// `hikyo access member list|remove`, plus `hikyo project-settings get|set`.
//
// Spelling note, same shape as #48's. The api-cli-surface ADR's access group
// is `grant list | add | remove`, `member list | invite | remove`,
// `credential-reset`, and puts "project-settings get/set" in the org/project
// lifecycle group. Two departures, both declared additive joins under the
// ADR's own grammar rather than new grammar:
//
//   - `grant template` — the ADR fixes no spelling for applying a role
//     template, and the acceptance criteria require one. It joins the grant
//     noun because a template IS grants: the expansion happens at grant time
//     and nothing stores the template name.
//   - `member invite` (#568) is the human-auth ADR's local-credential
//     invitation: create the account, expand an optional template at that
//     scope, mint the credential-establishment authority and deliver it
//     display-once under the print triad — the same delivery `account
//     reset-credential` uses. Org or instance scope only: a project has no
//     accounts of its own. External invitation claiming is a separate
//     post-1.0 registration feature.
//   - `invitation send|list|revoke|accept` (#1207) is the email invitation of
//     an existing account (docs/spec/email-invitations.md section 6); accept
//     reads its token from standard input, never argv.
//   - `registration show|set|delete` (#606) is the registration policy of
//     api-cli-spellings section 8, at org or instance scope (registration.go).
//
// Scope is addressed the ordinary way — `--org`/`--project`/`--env` through the
// same per-dimension precedence every other verb uses — and the DEEPEST
// dimension resolved decides the route, because the grant's scope is the route
// and the formula differs per depth. `--instance-scope` is the explicit opt-in
// for an instance-wide grant, since "no org resolved" must never silently mean
// "grant it to the whole instance".

// runAccess dispatches grant, rule, member, registration, policy, and request commands,
// returning syntax errors or the selected command's error.
func runAccess(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("access", args, "grant", "rule", "who-can", "member", "invitation", "registration", "policy", "request")
	if err != nil {
		return err
	}
	switch sub {
	case "grant":
		return runAccessGrant(ctx, ios, rest)
	case "invitation":
		return runAccessInvitation(ctx, ios, rest)
	case "rule":
		return runAccessRule(ctx, ios, rest)
	case "who-can":
		return runAccessWhoCan(ctx, ios, rest)
	case "policy":
		return runAccessPolicy(ctx, ios, rest)
	case "request":
		return runAccessRequest(ctx, ios, rest)
	case "registration":
		return runAccessRegistration(ctx, ios, rest)
	default:
		return runAccessMember(ctx, ios, rest)
	}
}

// accessScope is the resolved grant scope plus the route it addresses.
type accessScope struct {
	// path is the collection route: .../grants
	path string
	// label renders the scope for a human, matching the audit rendering.
	label string
}

// resolveAccessScope turns the resolved dimensions into the route the grant
// lives at. The DEEPEST dimension wins, because a grant addressed at project
// depth is a different authorization question from one at org depth, and
// silently widening it to the org would be the surface handing out more than
// the operator asked for.
func resolveAccessScope(resolved Resolved, flags commonFlags, instanceScope bool, verb string) (accessScope, error) {
	var tenant TenantScope
	var err error
	if instanceScope {
		if flags.Org != "" || flags.Project != "" || flags.Env != "" {
			return accessScope{}, failf(ExitUsage,
				"hikyo %s: --instance-scope and --org/--project/--env name two different scopes; choose one", verb)
		}
		// --instance-scope explicitly overrides lower-precedence tenant selections.
		// Still construct the Instance variant through the one scope validator.
		tenant, err = NewTenantScope(Resolved{})
	} else {
		tenant, err = NewTenantScope(resolved)
	}
	if err != nil {
		return accessScope{}, err
	}
	if tenant.Kind() == TenantScopeInstance {
		if instanceScope {
			return accessScope{path: api.PathPrefix + "/instance/grants", label: "instance"}, nil
		}
		_, err := resolved.Require(DimOrg)
		return accessScope{}, err
	}
	org := tenant.Get(DimOrg)
	path := api.PathPrefix + "/orgs/" + url.PathEscape(org)
	label := org
	if project := tenant.Get(DimProject); project != "" {
		path += "/projects/" + url.PathEscape(project)
		label += "/" + project
		if env := tenant.Get(DimEnv); env != "" {
			path += "/environments/" + url.PathEscape(env)
			label += "/" + env
		}
	}
	return accessScope{path: path + "/grants", label: label}, nil
}

func runAccessGrant(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("access grant", args, "list", "add", "remove", "template")
	if err != nil {
		return err
	}

	var format, principal, capability, template string
	var instanceScope bool
	st, flags, err := parseCommon("access grant "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		fs.BoolVar(&instanceScope, "instance-scope", false, "address instance scope rather than an org")
		if sub != "list" {
			fs.StringVar(&principal, "principal", "", "the principal receiving or losing the grant")
		}
		if sub == "add" || sub == "remove" {
			fs.StringVar(&capability, "capability", "", "the capability atom")
		}
		if sub == "template" {
			fs.StringVar(&template, "template", "", "the role template to expand")
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	// Syntax before resolution and before any session lookup, so an exit code
	// never depends on login state (#48's rule, unchanged).
	if err := flags.checkNoPositionals("access grant " + sub); err != nil {
		return err
	}
	switch {
	case sub != "list" && principal == "":
		return failf(ExitUsage, "usage: hikyo access grant %s --principal <id> ...", sub)
	case (sub == "add" || sub == "remove") && capability == "":
		return failf(ExitUsage, "usage: hikyo access grant %s --principal <id> --capability <atom>", sub)
	case sub == "template" && template == "":
		return failf(ExitUsage, "usage: hikyo access grant template --principal <id> --template <name>")
	}

	resolved, err := Resolve(st, ios.Env, flags.Flags, ios.Workdir)
	if err != nil {
		return err
	}
	scope, err := resolveAccessScope(resolved, flags, instanceScope, "access grant "+sub)
	if err != nil {
		return err
	}
	client, artifact, resolved, err := authenticatedNamedTarget(ctx, st, ios, flags, resolved, instanceScope)
	if err != nil {
		return err
	}
	if scope, err = resolveAccessScope(resolved, flags, instanceScope, "access grant "+sub); err != nil {
		return err
	}

	switch sub {
	case "list":
		var list apigen.GrantList
		if err := client.Do(ctx, http.MethodGet, scope.path, nil, &list); err != nil {
			return err
		}
		return Render(ios.Stdout, f, grantTable(list))

	case "add":
		var res apigen.GrantResult
		body := apigen.CreateGrantRequest{Principal: principal, Capability: capability}
		if capability == "reveal" {
			if _, err := requireHumanSession("hikyo access grant add --capability reveal", artifact); err != nil {
				return err
			}
		}
		attempt := func() error { return client.Do(ctx, http.MethodPost, scope.path, body, &res) }
		if err := grantWithCeremony(ctx, client, st, ios, artifact, resolved, instanceScope,
			"grant the capability on the browser's Members page", attempt); err != nil {
			return err
		}
		row, err := grantResultRow(res)
		if err != nil {
			return err
		}
		return Render(ios.Stdout, f, Table{
			Columns: grantResultColumns, Rows: [][]string{row}, JSON: res,
		})

	case "remove":
		q := url.Values{"principal": {principal}, "capability": {capability}}
		if err := client.Do(ctx, http.MethodDelete, scope.path+"?"+q.Encode(), nil, nil); err != nil {
			return err
		}
		return nil

	default: // template
		var res apigen.GrantResultList
		body := apigen.ApplyTemplateRequest{
			Principal: principal, Template: templateWire(template),
		}
		attempt := func() error { return client.Do(ctx, http.MethodPost, scope.path+"/template", body, &res) }
		// The browser applies no template with a ceremony, only single capabilities.
		if err := grantWithCeremony(ctx, client, st, ios, artifact, resolved, instanceScope,
			"grant the template's capabilities one at a time on the browser's Members page, which is not all or nothing", attempt); err != nil {
			return err
		}
		rows := make([][]string, 0, len(res.Items))
		for _, r := range res.Items {
			row, err := grantResultRow(r)
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return Render(ios.Stdout, f, Table{Columns: grantResultColumns, Rows: rows, JSON: res})
	}
}

// runAccessMember is the same grant data read and written by PRINCIPAL rather
// than by capability line: `member list` collapses the lines into one row per
// principal, `member remove` takes away what that principal holds at the scope.
//
// At org scope removal is one server-side operation, all or nothing (#1832).
// Membership is an org fact, so a project and the instance have no such
// operation: there the command revokes the listed capabilities one by one, and a
// failure part-way leaves the earlier ones revoked. It reports how far it got.
func runAccessMember(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("access member", args, "list", "invite", "remove")
	if err != nil {
		return err
	}
	if sub == "invite" {
		return runAccessMemberInvite(ctx, ios, rest)
	}
	var format, principal string
	var instanceScope bool
	st, flags, err := parseCommon("access member "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		fs.BoolVar(&instanceScope, "instance-scope", false, "address instance scope rather than an org")
		if sub == "remove" {
			fs.StringVar(&principal, "principal", "", "the principal to remove from this scope")
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("access member " + sub); err != nil {
		return err
	}
	if sub == "remove" && principal == "" {
		return failf(ExitUsage, "usage: hikyo access member remove --principal <id>")
	}

	resolved, err := Resolve(st, ios.Env, flags.Flags, ios.Workdir)
	if err != nil {
		return err
	}
	if _, err = resolveAccessScope(resolved, flags, instanceScope, "access member "+sub); err != nil {
		return err
	}
	client, _, resolved, err := authenticatedNamedTarget(ctx, st, ios, flags, resolved, instanceScope)
	if err != nil {
		return err
	}
	scope, err := resolveAccessScope(resolved, flags, instanceScope, "access member "+sub)
	if err != nil {
		return err
	}
	// The membership listing is only served at org, project and instance
	// scope. "Who can reach this environment" must include the org- and
	// project-scoped grants that reach it, which an environment-only listing
	// would silently omit — so an env-addressed member verb is a usage error,
	// not a narrower answer.
	if strings.Contains(scope.path, "/environments/") {
		return failf(ExitUsage,
			"hikyo access member %s lists at org or project scope: an environment-only membership view would omit the org- and project-scoped grants that reach it", sub)
	}
	if sub == "remove" && !instanceScope && !strings.Contains(scope.path, "/projects/") {
		return removeOrgMember(ctx, ios, client, scope, principal, f)
	}

	var list apigen.GrantList
	if err := client.Do(ctx, http.MethodGet, scope.path, nil, &list); err != nil {
		return err
	}
	if sub == "list" {
		return Render(ios.Stdout, f, memberTable(list))
	}

	revoked := 0
	for _, g := range list.Items {
		if g.PrincipalId != principal {
			continue
		}
		q := url.Values{"principal": {principal}, "capability": {g.Capability}}
		path := grantRouteFor(g, scope.path)
		if err := client.Do(ctx, http.MethodDelete, path+"?"+q.Encode(), nil, nil); err != nil {
			return failf(ExitRefused,
				"revoked %d capability line(s) before %q failed: %v — authority already removed stays removed",
				revoked, g.Capability, err)
		}
		revoked++
	}
	if revoked == 0 {
		return failf(ExitNotFound, "no grants for %s at %s", principal, scope.label)
	}
	if !instanceScope && flags.Project == "" {
		_, _ = fmt.Fprintf(ios.Stderr, "Revoked the grants at %s only: the project comes from HIKYO_PROJECT, a pin file or a context. To remove the member from the whole organisation, run this again with no project selected.\n", scope.label)
	}
	return nil
}

// removeOrgMember removes a member from an org and lists the personal values
// they leave behind, by name and place.
func removeOrgMember(ctx context.Context, ios IO, client *Client, scope accessScope, principal string, f Format) error {
	var res apigen.MemberRemoval
	path := strings.TrimSuffix(scope.path, "/grants") + "/members/" + url.PathEscape(principal)
	if err := client.Do(ctx, http.MethodDelete, path, nil, &res); err != nil {
		return err
	}
	if f == FormatJSON {
		return Render(ios.Stdout, f, Table{JSON: res})
	}
	if res.Grants+res.Rules+res.TemporaryAccess == 0 {
		_, _ = fmt.Fprintf(ios.Stdout, "Cancelled the open access requests of %s in %s. They held no other access given here, so their sessions and developer credentials stay.\n", principal, scope.label)
	} else {
		_, _ = fmt.Fprintf(ios.Stdout, "Removed %s from %s: %d grants, %d access rules, %d temporary access, %d developer credentials. They may have to sign in again and mint new developer credentials in other organisations. Grants outside this organisation stay, and an instance-wide grant can still give access here.\n",
			principal, scope.label, res.Grants, res.Rules, res.TemporaryAccess, res.DeveloperCredentials)
	}
	_, _ = fmt.Fprintf(ios.Stdout, "Rotate the shared secrets they could read. For each project, list them with: hikyo personal offboarding-report %s --org %s --project PROJECT_ID\n", principal, scope.label)
	if len(res.PersonalValues) == 0 {
		return nil
	}
	_, _ = fmt.Fprintf(ios.Stdout, "\nThey still have %d personal values here. Hikyo stops delivering them when the person's access ends and deletes them 14 days later unless they regain access.\n"+
		"To delete one now: hikyo personal set KEY --org %s --project PROJECT_ID --env ENVIRONMENT_ID --clear --member %s\n\n", len(res.PersonalValues), scope.label, principal)
	rows := make([][]string, len(res.PersonalValues))
	for i, v := range res.PersonalValues {
		rows[i] = []string{v.KeyName, v.ProjectName, v.EnvironmentName, v.ProjectId, v.EnvironmentId, v.UpdatedAt.UTC().Format(time.RFC3339)}
	}
	return Render(ios.Stdout, f, Table{Columns: []string{"KEY", "PROJECT", "ENVIRONMENT", "PROJECT ID", "ENVIRONMENT ID", "UPDATED"}, Rows: rows})
}

// runAccessMemberInvite is `hikyo access member invite <name>` (#568): the
// human-auth ADR's account-creation path, delivered display-once exactly like
// `account reset-credential`. The sink is prepared BEFORE the request so a
// refused destination never leaves an unrecoverable authority behind.
func runAccessMemberInvite(ctx context.Context, ios IO, args []string) (returnErr error) {
	var displayName, template, outputFile string
	var dangerous, instanceScope bool
	st, flags, err := parseCommon("access member invite", ios, args, func(fs *flag.FlagSet) {
		fs.BoolVar(&instanceScope, "instance-scope", false, "address instance scope rather than an org")
		fs.StringVar(&displayName, "display-name", "", "display name (overrides <name>)")
		fs.StringVar(&template, "template", "", "role template to expand at this scope (optional)")
		fs.StringVar(&outputFile, "output-file", "", "write the authority to a file this command creates (0600)")
		fs.BoolVar(&dangerous, "dangerously-print", false, "print the authority to stdout")
	})
	if err != nil {
		return err
	}
	if len(flags.positionals) != 1 {
		return failf(ExitUsage, "usage: hikyo access member invite <name> [--display-name NAME] [--template T] [--org O | --instance-scope] [--output-file PATH | --dangerously-print]")
	}
	displayName = cmp.Or(displayName, flags.positionals[0])
	deliver := disclose.Options{OutputFile: outputFile, DangerouslyPrint: dangerous, Stdout: ios.Stdout}
	sink, err := ios.prepareDisclosure(deliver)
	if err != nil {
		return failf(ExitRefused, "the invitation authority has nowhere to go: %v", err)
	}
	defer sink.AbortOnReturn(&returnErr)
	resolved, err := Resolve(st, ios.Env, flags.Flags, ios.Workdir)
	if err != nil {
		return err
	}
	scope, err := resolveAccessScope(resolved, flags, instanceScope, "access member invite")
	if err != nil {
		return err
	}
	// Membership is an organisation or instance fact: a project has no
	// accounts of its own, so a deeper address is a usage error, never a
	// silently widened invitation.
	if strings.Contains(scope.path, "/projects/") {
		return failf(ExitUsage,
			"hikyo access member invite addresses an organisation (--org) or the instance (--instance-scope): a project has no accounts of its own")
	}
	client, _, resolved, err := authenticatedNamedTarget(ctx, st, ios, flags, resolved, instanceScope)
	if err != nil {
		return err
	}
	if scope, err = resolveAccessScope(resolved, flags, instanceScope, "access member invite"); err != nil {
		return err
	}
	// The server generates the login handle.
	body := apigen.InviteMemberRequest{DisplayName: &displayName}
	if template != "" {
		tmpl := templateWire(template)
		body.Template = &tmpl
	}
	var result apigen.InvitationResult
	path := strings.TrimSuffix(scope.path, "/grants") + "/invitations"
	if err := client.Do(ctx, http.MethodPost, path, body, &result); err != nil {
		return err
	}
	if _, err := sink.WriteOnce(
		fmt.Sprintf("credential-establishment authority for %s (single-use, expires %s)",
			result.Username, result.ExpiresAt.UTC().Format(time.RFC3339)),
		result.Authority); err != nil {
		return failf(ExitRefused, "disclosing the invitation authority: %v", err)
	}
	fmt.Fprintf(ios.Stderr,
		"invited %s (principal %s) at %s; their username is %s. Hand them the username and the authority above out of band.\n"+
			"They establish their credential with:  hikyo account establish-credential --instance %s --as %s\n"+
			"or in the browser at %s/establish\n",
		displayName, result.PrincipalId, scope.label, result.Username, client.Entry.Origin, result.Username, client.Entry.Origin)
	return nil
}

// grantRouteFor is the revoke route for one listed grant line. A listing at
// org scope returns project- and environment-scoped lines too, and each must be
// revoked at ITS OWN depth — revoking an environment-scoped grant through the
// org route would address a triple that is not held.
func grantRouteFor(g apigen.Grant, listPath string) string {
	base := strings.TrimSuffix(listPath, "/grants")
	if g.Scope.OrgId == nil {
		return base + "/grants"
	}
	path := api.PathPrefix + "/orgs/" + url.PathEscape(*g.Scope.OrgId)
	if g.Scope.ProjectId != nil {
		path += "/projects/" + url.PathEscape(*g.Scope.ProjectId)
		if g.Scope.EnvironmentId != nil {
			path += "/environments/" + url.PathEscape(*g.Scope.EnvironmentId)
		}
	}
	return path + "/grants"
}

// runProjectSettings is the `project-settings get|set` pair. Both knobs are
// written together because they are one fact: marking an environment protected
// CAPS its window, so a surface that wrote them apart would have an observable
// state with the flag set and the window not yet capped.
func runProjectSettings(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("project-settings", args, "get", "set", "machine-reveal")
	if err != nil {
		return err
	}
	if sub == "machine-reveal" {
		return runMachineReveal(ctx, ios, rest)
	}
	var format, window, protected string
	st, flags, err := parseCommon("project-settings "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		if sub == "set" {
			// TRI-STATE, not a bool. A bool flag defaults to false and is sent
			// on every `set`, so `--reauth-window-seconds 60` on a protected
			// environment silently unprotects it — a security control removed
			// by a command that never mentioned it. Unspecified means "leave
			// the stored value alone"; the PUT is a full replacement, so this
			// verb reads the current settings first and overlays what was
			// actually named.
			fs.StringVar(&protected, "protected", "",
				"true|false; omit to leave the environment's protection state unchanged")
			fs.StringVar(&window, "reauth-window-seconds", "",
				"the environment's own reauthentication window in seconds; omit to leave it unchanged, `inherit` to clear it")
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("project-settings " + sub); err != nil {
		return err
	}
	client, _, resolved, err := authenticatedTarget(ctx, st, ios, flags)
	if err != nil {
		return err
	}
	base, err := projectBase(resolved)
	if err != nil {
		return err
	}
	env, err := resolved.Require(DimEnv)
	if err != nil {
		return err
	}
	path := base + "/environments/" + url.PathEscape(env) + "/settings"

	var out apigen.EnvironmentSettings
	if sub == "get" {
		if err := client.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, settingsTable(out))
	}

	if protected == "" && window == "" {
		return failf(ExitUsage,
			"usage: hikyo project-settings set --env E [--protected true|false] [--reauth-window-seconds N|inherit]")
	}
	// Read-then-overlay: the route is a full replacement, so an unnamed knob
	// has to be carried over rather than defaulted. The read runs under the
	// same session and the same authorization as the write.
	var current apigen.EnvironmentSettings
	if err := client.Do(ctx, http.MethodGet, path, nil, &current); err != nil {
		return err
	}
	body := current
	switch protected {
	case "":
		// unchanged
	case "true":
		body.Protected = true
	case "false":
		body.Protected = false
	default:
		return failf(ExitUsage, "--protected takes true or false, got %q", protected)
	}
	switch {
	case window == "":
		// unchanged
	case window == "inherit":
		body.ReauthWindowSeconds = nil
	default:
		seconds, err := strconv.Atoi(window)
		if err != nil || seconds < 0 {
			return failf(ExitUsage,
				"--reauth-window-seconds takes a non-negative whole number of seconds or `inherit`, got %q", window)
		}
		body.ReauthWindowSeconds = &seconds
	}
	if err := client.Do(ctx, http.MethodPut, path, body, &out); err != nil {
		return err
	}
	return Render(ios.Stdout, f, settingsTable(out))
}

// runMachineReveal is the per-project machine-reveal opt-in (source-of-truth
// ADR: "an explicit, documented, per-project operator opt-in, never a
// default"). `get` reads it; `set --enabled true|false` flips it, which is a
// project-settings write carrying `reveal` at project depth and therefore
// MFA-mandatory: step up first. Enabling admits `reveal` grants onto workload
// and automation principals of the project - a standing decryption capability
// - and the verb says so before it writes. Withdrawing stops every machine
// secret delivery on the next fetch without touching any grant row.
func runMachineReveal(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("project-settings machine-reveal", args, "get", "set")
	if err != nil {
		return err
	}
	var format, enabled string
	st, flags, err := parseCommon("project-settings machine-reveal "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		if sub == "set" {
			fs.StringVar(&enabled, "enabled", "", "true to admit reveal onto this project's machine principals, false to withdraw it")
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("project-settings machine-reveal " + sub); err != nil {
		return err
	}
	var want bool
	if sub == "set" {
		switch enabled {
		case "true":
			want = true
		case "false":
			want = false
		default:
			return failf(ExitUsage, "usage: hikyo project-settings machine-reveal set --enabled true|false")
		}
	}
	client, artifact, resolved, err := authenticatedTarget(ctx, st, ios, flags)
	if err != nil {
		return err
	}
	if sub == "set" {
		if _, err := requireHumanSession("hikyo project-settings machine-reveal set", artifact); err != nil {
			return err
		}
	}
	base, err := projectBase(resolved)
	if err != nil {
		return err
	}
	path := base + "/machine-reveal"
	var out apigen.MachineRevealSettings
	if sub == "get" {
		if err := client.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, machineRevealTable(out))
	}
	if want {
		fmt.Fprintln(ios.Stderr, "enabling the machine-reveal opt-in: a machine principal holding reveal is a standing decryption capability, "+
			"and a CI runner holding it is that capability in the most-attacked box in the system. Each reveal grant still runs its own widening ceremony.")
	}
	if err := client.Do(ctx, http.MethodPut, path, apigen.MachineRevealSettings{Enabled: want}, &out); err != nil {
		return err
	}
	if !want {
		fmt.Fprintln(ios.Stderr, "machine-reveal opt-in withdrawn: every machine reveal grant in this project is inert from the next fetch; grant rows are untouched.")
	}
	return Render(ios.Stdout, f, machineRevealTable(out))
}

func machineRevealTable(s apigen.MachineRevealSettings) Table {
	return Table{Columns: []string{"MACHINE REVEAL"}, Rows: [][]string{{strconv.FormatBool(s.Enabled)}}, JSON: s}
}

var (
	grantColumns       = []string{"PRINCIPAL", "CAPABILITY", "SCOPE", "ORIGINS"}
	grantResultColumns = []string{"CAPABILITY", "GRANT", "OUTCOME"}
	memberColumns      = []string{"PRINCIPAL", "CAPABILITIES"}
	settingsColumns    = []string{"PROTECTED", "REAUTH WINDOW"}
)

// renderGrantScope matches the audit trail's rendering, so the same scope reads
// the same way in `access grant list` and in `audit query`.
func renderGrantScope(s apigen.GrantScope) string {
	parts := make([]string, 0, 3)
	for _, p := range []*string{s.OrgId, s.ProjectId, s.EnvironmentId} {
		if p == nil {
			break
		}
		parts = append(parts, *p)
	}
	if len(parts) == 0 {
		return "instance"
	}
	return strings.Join(parts, "/")
}

var quoteEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// renderOrigins is the origin chip row: the kind, with the subject for a
// manual grant so "who granted this" is answerable without a second lookup.
// names holds only principals the same listing already names.
func renderOrigins(origins []apigen.GrantOrigin, names map[string]*string) string {
	chips := make([]string, 0, len(origins))
	for _, o := range origins {
		if o.Kind == "manual" {
			chip := o.Subject
			// Quoted: a display name may hold ")" and ",", which would read as more origins.
			if name := names[o.Subject]; name != nil && *name != "" {
				chip += ` "` + cleanText(shortControls.Replace(quoteEscaper.Replace(*name))) + `"`
			}
			chips = append(chips, "manual("+chip+")")
			continue
		}
		chips = append(chips, string(o.Kind))
	}
	return strings.Join(chips, ",")
}

func grantTable(list apigen.GrantList) Table {
	rows := make([][]string, 0, len(list.Items))
	names := make(map[string]*string, len(list.Items))
	for _, g := range list.Items {
		names[g.PrincipalId] = g.PrincipalName
	}
	for _, g := range list.Items {
		rows = append(rows, []string{
			idWithName(g.PrincipalId, g.PrincipalName), g.Capability, renderGrantScope(g.Scope), renderOrigins(g.Origins, names),
		})
	}
	return Table{Columns: grantColumns, KeepBackslashes: []string{"PRINCIPAL", "ORIGINS"}, Rows: rows, JSON: list}
}

func grantResultRow(r apigen.GrantResult) ([]string, error) {
	var outcome string
	switch r.Outcome {
	case api.GrantOutcomeCreated():
		outcome = "created"
	case api.GrantOutcomeOriginAdded():
		outcome = "origin added"
	case api.GrantOutcomeUnchanged():
		outcome = "unchanged"
	default:
		return nil, fmt.Errorf("server returned invalid grant outcome")
	}
	return []string{r.Capability, r.GrantId, outcome}, nil
}

// memberTable collapses the capability lines into one row per principal — the
// `member list` view. The per-capability lines are still the truth; this is a
// reading of them, which is why it never offers a revoke handle of its own.
func memberTable(list apigen.GrantList) Table {
	byPrincipal := map[string][]string{}
	names := map[string]*string{}
	for _, g := range list.Items {
		byPrincipal[g.PrincipalId] = append(byPrincipal[g.PrincipalId],
			g.Capability+"@"+renderGrantScope(g.Scope))
		if g.PrincipalName != nil {
			names[g.PrincipalId] = g.PrincipalName
		}
	}
	principals := slices.Sorted(maps.Keys(byPrincipal))
	rows := make([][]string, 0, len(principals))
	for _, p := range principals {
		caps := byPrincipal[p]
		slices.Sort(caps)
		rows = append(rows, []string{idWithName(p, names[p]), strings.Join(caps, ",")})
	}
	return Table{Columns: memberColumns, KeepBackslashes: []string{"PRINCIPAL"}, Rows: rows, JSON: list}
}

func settingsTable(s apigen.EnvironmentSettings) Table {
	// "inherited" rather than an empty cell: 0 is a legal window meaning every
	// disclosure reauthenticates, and a blank would read as that.
	window := "inherited"
	if s.ReauthWindowSeconds != nil {
		window = strconv.Itoa(*s.ReauthWindowSeconds) + "s"
	}
	return Table{
		Columns: settingsColumns,
		Rows:    [][]string{{strconv.FormatBool(s.Protected), window}},
		JSON:    s,
	}
}

// grantWithCeremony sends a grant. One that makes plaintext newly reachable to
// a machine principal is refused until the grantor has reauthenticated over
// each environment it reaches. The server names them one at a time and writes
// nothing until all are covered, one added meanwhile included, so this opens a
// window per named environment and sends the same grant again. Only that
// refusal opens a ceremony; any other is the server's answer. No browser
// handoff: an environment the CLI cannot open a window on is granted in the
// browser, which runs the mint-purpose passkey ceremony itself.
func grantWithCeremony(ctx context.Context, client *Client, st *State, ios IO, artifact AuthArtifact,
	resolved Resolved, instanceScope bool, page string, attempt func() error) error {
	// A machine grant has a project; anything wider is refused outright.
	base, err := projectBase(resolved)
	if instanceScope || err != nil {
		return attempt()
	}
	return withWideningCeremony(ctx, client, st, ios, artifact, base,
		disclosure{purpose: "grant", authorized: true, browser: page}, attempt)
}
