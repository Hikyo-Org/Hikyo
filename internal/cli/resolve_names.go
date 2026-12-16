package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// Name resolution (#1776).
//
// Resolve decides WHICH value each dimension carries; this file turns a name
// into the immutable ID the API takes. It runs once per command, right after
// authentication, so every verb sees IDs and `--env production` means the same
// thing in the docs, the pin file and the CLI.
//
// A value that already carries its ID prefix is an ID and passes through with
// no server call. Anything else is a name: one list call per dimension (cached
// for the rest of the command), an exact match, and a refusal that names the
// field and lists the candidates when the name is unknown or ambiguous. Ambiguity
// is never a default, for the same reason Resolve never assumes a dimension.

var idPrefixes = map[Dimension]string{DimOrg: "org_", DimProject: "prj_", DimEnv: "env_"}

const keyIDPrefix = "key_"

// targetNames is the per-command name cache shared by every copy of a Resolved.
type targetNames struct {
	client *Client
	// scope holds the already resolved parent IDs the lists are fetched under.
	org, project string
	lists        map[Dimension][]namedID
	aliases      map[Dimension]map[string]string
	// deferred holds the refusal for a dimension below the verb's depth whose
	// value did not resolve. Require returns it, so such a value can never be
	// sent as a name; a verb that never uses the dimension never sees it.
	deferred map[Dimension]error
}

type namedID struct{ id, name string }

// resolveTargetNames replaces name-valued org, project and env dimensions with
// IDs and arms r for later environment and key lookups.
//
// Dimensions down to depth must resolve or the command is refused. Dimensions
// below it are resolved best effort: a verb that addresses an org must not fail
// on a stale project pin it never uses. A failure there is deferred and returned
// by Require, so a value that did not resolve is never sent as a name. Create
// verbs sit above the dimension they create for the same reason.
func resolveTargetNames(ctx context.Context, client *Client, r Resolved, depth TenantScopeKind) (Resolved, error) {
	cache := &targetNames{client: client, lists: map[Dimension][]namedID{}, aliases: map[Dimension]map[string]string{}, deferred: map[Dimension]error{}}
	out := Resolved{Values: map[Dimension]string{}, Sources: r.Sources, PinFilePath: r.PinFilePath, ContextName: r.ContextName, names: cache}
	for d, v := range r.Values {
		out.Values[d] = v
	}
	for i, d := range []Dimension{DimOrg, DimProject, DimEnv} {
		v := out.Values[d]
		if v == "" {
			continue
		}
		id, err := cache.lookup(ctx, d, v)
		if err != nil {
			if i < int(depth) {
				return Resolved{}, err
			}
			cache.deferred[d] = err
			continue
		}
		out.Values[d] = id
		switch d {
		case DimOrg:
			cache.org = id
		case DimProject:
			cache.project = id
		}
	}
	return out, nil
}

// listPath is the list endpoint for a dimension under the parents resolved so far.
func (c *targetNames) listPath(d Dimension) (string, error) {
	switch d {
	case DimOrg:
		// The caller's own organisations: listOrgs is instance-operator work
		// behind MFA and would dump every org to a typo.
		return api.PathPrefix + "/me/orgs", nil
	case DimProject:
		if c.org == "" {
			return "", failf(ExitUsage, "a project name needs an organisation: pass --org")
		}
		return api.PathPrefix + "/orgs/" + url.PathEscape(c.org) + "/projects", nil
	default:
		if c.org == "" || c.project == "" {
			return "", failf(ExitUsage, "an environment name needs an organisation and a project: pass --org and --project")
		}
		return api.PathPrefix + "/orgs/" + url.PathEscape(c.org) + "/projects/" + url.PathEscape(c.project) + "/environments", nil
	}
}

func (c *targetNames) load(ctx context.Context, d Dimension) ([]namedID, error) {
	if items, ok := c.lists[d]; ok {
		return items, nil
	}
	path, err := c.listPath(d)
	if err != nil {
		return nil, err
	}
	items, err := fetchNamed(ctx, c.client, d, path)
	if err != nil {
		return nil, err
	}
	c.lists[d] = items
	return items, nil
}

// fetchNamed lists one dimension's objects at path as (ID, name) pairs.
func fetchNamed(ctx context.Context, client *Client, d Dimension, path string) ([]namedID, error) {
	var items []namedID
	var err error
	switch d {
	case DimOrg:
		var list apigen.MyOrgList
		if err = client.Do(ctx, http.MethodGet, path, nil, &list); err == nil {
			for _, o := range list.Items {
				items = append(items, namedID{string(o.Id), o.Name})
			}
		}
	case DimProject:
		var list apigen.ProjectList
		if err = client.Do(ctx, http.MethodGet, path, nil, &list); err == nil {
			for _, p := range list.Items {
				items = append(items, namedID{string(p.Id), p.Name})
			}
		}
	default:
		var list apigen.EnvironmentList
		if err = client.Do(ctx, http.MethodGet, path, nil, &list); err == nil {
			for _, e := range list.Items {
				items = append(items, namedID{string(e.Id), e.Name})
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("resolving a %s name (pass the %s ID to skip the lookup): %w", d, d, err)
	}
	return items, nil
}

// lookup maps one reference to an ID. IDs pass through untouched.
func (c *targetNames) lookup(ctx context.Context, d Dimension, ref string) (string, error) {
	if strings.HasPrefix(ref, idPrefixes[d]) {
		return ref, nil
	}
	if id, ok := c.aliases[d][ref]; ok {
		return id, nil
	}
	items, err := c.load(ctx, d)
	if err != nil {
		return "", err
	}
	id, err := pickNamed(string(d), ref, items)
	if err != nil {
		var failure *Error
		if d == DimOrg && errors.As(err, &failure) && failure.Code == ExitNotFound {
			return "", failf(ExitNotFound, "%v; only organisations your own grants name are listed, so pass the org ID if you reach it through an instance grant", err)
		}
		return "", err
	}
	if c.aliases[d] == nil {
		c.aliases[d] = map[string]string{}
	}
	c.aliases[d][ref] = id
	announceResolved(c.client, string(d), ref, id)
	return id, nil
}

// pickNamed finds the single exact-name match, or refuses naming the field and
// every candidate. Names are other people's input, hence %q.
func pickNamed(field, ref string, items []namedID) (string, error) {
	var hits []namedID
	for _, it := range items {
		if it.name == ref {
			hits = append(hits, it)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0].id, nil
	case 0:
		return "", failf(ExitNotFound, "%s %q matches no %s name or ID; candidates: %s", field, ref, field, candidates(items))
	default:
		return "", failf(ExitUsage, "%s %q is ambiguous, pass the ID instead; candidates: %s", field, ref, candidates(hits))
	}
}

// maxCandidates bounds a refusal's candidate list so a large instance does not
// flood the terminal.
const maxCandidates = 10

func candidates(items []namedID) string {
	if len(items) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(items))
	for _, it := range items {
		parts = append(parts, fmt.Sprintf("%q (%s)", it.name, it.id))
	}
	slices.Sort(parts)
	if len(parts) > maxCandidates {
		more := len(parts) - maxCandidates
		parts = append(parts[:maxCandidates], fmt.Sprintf("and %d more", more))
	}
	return strings.Join(parts, ", ")
}

// announceResolved tells the operator which ID a name became, on stderr, so the
// disclosure target stays checkable whichever lookup produced it.
func announceResolved(client *Client, field, ref, id string) {
	if client != nil && client.warn != nil {
		_, _ = fmt.Fprintf(client.warn, "resolved names: %s %q is %s\n", field, ref, id)
	}
}

// ResolveRef maps one org, project or environment name or ID a verb took as a
// positional argument or its own flag to an ID. A Resolved that never went
// through resolveTargetNames returns the reference unchanged.
func (r Resolved) ResolveRef(ctx context.Context, d Dimension, ref string) (string, error) {
	if r.names == nil {
		return ref, nil
	}
	id, err := r.names.lookup(ctx, d, ref)
	if err == nil && r.Values[d] == ref {
		// Later Get calls see the ID, not the name the pin or flag carried.
		r.Values[d] = id
		delete(r.names.deferred, d)
	}
	return id, err
}

// ResolveEnvs maps environment names or IDs to IDs, in order. A Resolved that
// never went through resolveTargetNames returns the references unchanged.
func (r Resolved) ResolveEnvs(ctx context.Context, refs []string) ([]string, error) {
	if r.names == nil {
		return refs, nil
	}
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref == "" { // an unset flag stays unset
			out = append(out, "")
			continue
		}
		id, err := r.names.lookup(ctx, DimEnv, ref)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// resolveKeyRefs maps key names or IDs to key IDs through one list call under
// keysBase (the project's `/keys` route), made only when a name is present.
func resolveKeyRefs(ctx context.Context, client *Client, keysBase string, refs []string) ([]string, error) {
	out := make([]string, len(refs))
	var items []namedID
	loaded := false
	for i, ref := range refs {
		if strings.HasPrefix(ref, keyIDPrefix) {
			out[i] = ref
			continue
		}
		if !loaded {
			var list apigen.KeyList
			if err := client.Do(ctx, http.MethodGet, keysBase, nil, &list); err != nil {
				return nil, fmt.Errorf("resolving a key name (pass the key ID to skip the lookup): %w", err)
			}
			for _, k := range list.Items {
				items = append(items, namedID{string(k.Id), string(k.Name)})
			}
			loaded = true
		}
		id, err := pickNamed("key", ref, items)
		if err != nil {
			return nil, err
		}
		out[i] = id
		announceResolved(client, "key", ref, id)
	}
	return out, nil
}

// resolveKeyList is resolveKeyRefs for a comma-separated flag, returned in the
// same shape. An empty flag is returned untouched.
func resolveKeyList(ctx context.Context, client *Client, keysBase, csv string) (string, error) {
	if csv == "" {
		return csv, nil
	}
	ids, err := resolveKeyRefs(ctx, client, keysBase, splitList(csv))
	if err != nil {
		return "", err
	}
	return strings.Join(ids, ","), nil
}

// authenticatedNamedTarget is authenticatedResolvedTarget plus name resolution,
// for the verbs that validate a scope from raw dimensions BEFORE authenticating
// (usage errors must not depend on a session). Such a verb recomputes whatever
// it derived from the raw dimensions from the returned Resolved. When skip is
// set (an explicit instance scope ignores tenant dimensions) nothing is looked up.
func authenticatedNamedTarget(ctx context.Context, st *State, ios IO, flags commonFlags, resolved Resolved, skip bool) (*Client, AuthArtifact, Resolved, error) {
	client, artifact, resolved, err := authenticatedResolvedTarget(st, ios, flags, resolved)
	if err != nil || skip {
		return client, artifact, resolved, err
	}
	named, err := resolveTargetNames(ctx, client, resolved, TenantScopeEnvironment)
	if err != nil {
		return nil, nil, Resolved{}, err
	}
	return client, artifact, named, nil
}

// requireIDs refuses a name in the machine-credential verbs (compose, file-sync,
// run with a workload credential). A workload credential may not list the
// hierarchy, and the local stamp, state directory and developer-credential
// custody are all keyed by the immutable IDs, so a name must never reach them.
func requireIDs(r Resolved, verb string) error {
	for _, d := range []Dimension{DimOrg, DimProject, DimEnv} {
		if v := r.raw(d); v != "" && !strings.HasPrefix(v, idPrefixes[d]) {
			return failf(ExitUsage, "hikyo %s needs the %s ID (%s...), not the name %q: a workload credential cannot list names, and its local state and custody are keyed by the immutable ID. Find it with `hikyo %s list`",
				verb, d, idPrefixes[d], v, map[Dimension]string{DimOrg: "org", DimProject: "project", DimEnv: "env"}[d])
		}
	}
	return nil
}

// nameDepth is how deep authenticatedTarget resolves names for an operation: the
// dimensions the verb addresses, not every one a pin file happens to carry. The
// object a hierarchy verb names (and the one a create verb makes) is resolved
// lazily through addressed, so a stale pin below the verb's depth never blocks it.
func nameDepth(op AuthOperation) TenantScopeKind {
	if d, err := scopedTargetDepth(op); err == nil {
		return d
	}
	switch s := string(op); {
	case strings.HasPrefix(s, "org "):
		return TenantScopeInstance
	case strings.HasPrefix(s, "scim "), strings.HasPrefix(s, "pki "):
		// These read the environment dimension directly and treat "unset" as a
		// wider scope, so a stale value must refuse here rather than defer.
		return TenantScopeEnvironment
	case strings.HasPrefix(s, "project capacity"):
		return TenantScopeProject
	case strings.HasPrefix(s, "project "):
		return TenantScopeOrg
	case strings.HasPrefix(s, "env "):
		return TenantScopeProject
	}
	return TenantScopeProject
}

// resolveEnvFlag maps a single environment flag value (empty stays empty).
func (r Resolved) resolveEnvFlag(ctx context.Context, ref *string) error {
	ids, err := r.ResolveEnvs(ctx, []string{*ref})
	if err != nil {
		return err
	}
	*ref = ids[0]
	return nil
}

// resolvePresence maps the environment names of an explicit key-presence rule to
// IDs. The symbolic modes `all` and `none` carry no list and pass through.
func (r Resolved) resolvePresence(ctx context.Context, p *apigen.KeyPresence) error {
	if p == nil || p.EnvironmentIds == nil {
		return nil
	}
	refs := make([]string, len(*p.EnvironmentIds))
	for i, id := range *p.EnvironmentIds {
		refs[i] = string(id)
	}
	ids, err := r.ResolveEnvs(ctx, refs)
	if err != nil {
		return err
	}
	out := make([]apigen.ID, len(ids))
	for i, id := range ids {
		out[i] = apigen.ID(id)
	}
	p.EnvironmentIds = &out
	return nil
}

// badProtectedIDs returns the first --confirm-protected value that is not an
// environment ID, or "".
func badProtectedIDs(raw string) string {
	for _, v := range splitList(raw) {
		if !strings.HasPrefix(v, idPrefixes[DimEnv]) {
			return v
		}
	}
	return ""
}

// resolveNamesViaHumanSession turns the names a workload verb received into IDs
// using the stored human session for the instance. Without one a name is
// refused: a workload credential cannot list the hierarchy.
func resolveNamesViaHumanSession(ctx context.Context, st *State, ios IO, entry TrustEntry, r Resolved, conflicts []*conflictError) (Resolved, error) {
	if requireIDs(r, "run") == nil && len(conflicts) == 0 {
		return r, nil
	}
	sessions, err := st.Sessions()
	if err != nil {
		return Resolved{}, err
	}
	session, ok := sessions[entry.Name]
	if !ok || session.Origin != entry.Origin {
		return Resolved{}, failf(ExitAuth, "the target names an org, project or environment by name, and resolving a name needs your human session: run `hikyo login %s`, or pin the IDs instead",
			shellWord(entry.Origin))
	}
	client, err := NewClient(entry, session.Token)
	if err != nil {
		return Resolved{}, err
	}
	client.warn = ios.Stderr
	named, err := resolveTargetNames(ctx, client, r, TenantScopeEnvironment)
	if err != nil {
		return Resolved{}, err
	}
	for _, ce := range conflicts {
		if err := sameAfterResolution(ctx, named, ce); err != nil {
			return Resolved{}, err
		}
	}
	return named, nil
}

// conflictError is a disagreement between a resolved dimension and a config
// file where at least one side is a name, so it may still be the same object.
type conflictError struct {
	error
	dim    Dimension
	cfgVal string
}

func (c *conflictError) Unwrap() error { return c.error }

// sameAfterResolution settles a name-involving conflict: the config's value is
// resolved too and compared as IDs. Genuinely different targets stay refused.
// A Resolved that cannot resolve names keeps the conflict.
func sameAfterResolution(ctx context.Context, r Resolved, err error) error {
	var ce *conflictError
	if !errors.As(err, &ce) {
		return err
	}
	if r.names == nil {
		return ce
	}
	id, lookupErr := r.names.lookup(ctx, ce.dim, ce.cfgVal)
	if lookupErr != nil || id != r.raw(ce.dim) {
		return ce
	}
	return nil
}

// tenantIDs returns the org, project and environment of a fully addressed
// command, or the first refusal (unset, or a name that did not resolve).
func (r Resolved) tenantIDs() (org, project, env string, err error) {
	if org, err = r.Require(DimOrg); err != nil {
		return
	}
	if project, err = r.Require(DimProject); err != nil {
		return
	}
	env, err = r.Require(DimEnv)
	return
}
