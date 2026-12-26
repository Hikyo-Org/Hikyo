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
// into the immutable ID the API takes. Resolution is lazy: authentication arms a
// per-command cache, and a dimension is looked up the first time a verb reads it
// through Require or Optional. A verb therefore only ever resolves, and only ever
// fails on, the dimensions it actually uses: a stale pin it never reads makes no
// request and blocks nothing. `--env production` means the same thing in the
// docs, the pin file and the CLI.
//
// A value of the real ID shape (prefix plus UUID) is an ID and passes through with
// no server call. Anything else is a name: one list call per dimension (cached
// for the rest of the command), an exact match, and a refusal that names the
// field and lists the candidates when the name is unknown or ambiguous. Ambiguity
// is never a default, for the same reason Resolve never assumes a dimension.
// A value that only starts with an ID prefix (`env_staging`) is a name too.

var idPrefixes = map[Dimension]string{DimOrg: "org_", DimProject: "prj_", DimEnv: "env_"}

const keyIDPrefix = "key_"

// serverIDShape reports whether v is an ID the server issued: its prefix plus a
// UUID. Anything else, even a value that only starts with the prefix, may be a
// name. The package tests, whose fixtures predate the UUID shape, replace it in
// TestMain; the name-resolution tests restore it.
var serverIDShape = isImmutableID

// targetNames is the per-command name cache shared by every copy of a Resolved.
type targetNames struct {
	// ctx is the command's context: lazy lookups run under it.
	ctx    context.Context
	client *Client
	// values is the Resolved's own value map, so a resolved ID replaces the name
	// for every later reader and config folding sees the same dimensions.
	values  map[Dimension]string
	done    map[Dimension]bool
	failed  map[Dimension]error
	lists   map[Dimension][]namedID
	aliases map[Dimension]map[string]string
}

type namedID struct{ id, name string }

// resolveTargetNames arms r for lazy name resolution. It makes no request.
func resolveTargetNames(ctx context.Context, client *Client, r Resolved) Resolved {
	out := Resolved{Values: map[Dimension]string{}, Sources: r.Sources, PinFilePath: r.PinFilePath, ContextName: r.ContextName}
	for d, v := range r.Values {
		out.Values[d] = v
	}
	out.names = &targetNames{ctx: ctx, client: client, values: out.Values, done: map[Dimension]bool{}, failed: map[Dimension]error{},
		lists: map[Dimension][]namedID{}, aliases: map[Dimension]map[string]string{}}
	return out
}

// dim returns the dimension's ID, resolving its name (and its parents') on first
// use. "" means the dimension is unset; a failed lookup returns its refusal every
// time, so a name that did not resolve is never readable as if it had.
func (c *targetNames) dim(d Dimension) (string, error) {
	v := c.values[d]
	if v == "" || c.done[d] {
		return v, nil
	}
	if err := c.failed[d]; err != nil {
		return "", err
	}
	id, err := c.lookup(c.ctx, d, v)
	if err != nil {
		c.failed[d] = err
		return "", err
	}
	c.values[d] = id
	c.done[d] = true
	return id, nil
}

// listPath is the list endpoint for a dimension under the parents resolved so far.
func (c *targetNames) listPath(d Dimension) (string, error) {
	switch d {
	case DimOrg:
		// The caller's own organisations: listOrgs is instance-operator work
		// behind MFA and would dump every org to a typo.
		return api.PathPrefix + "/me/orgs", nil
	case DimProject:
		org, err := c.dim(DimOrg)
		if err != nil {
			return "", err
		}
		if org == "" {
			return "", failf(ExitUsage, "a project name needs an organisation: pass --org")
		}
		return api.PathPrefix + "/orgs/" + url.PathEscape(org) + "/projects", nil
	default:
		org, err := c.dim(DimOrg)
		if err != nil {
			return "", err
		}
		project, err := c.dim(DimProject)
		if err != nil {
			return "", err
		}
		if org == "" || project == "" {
			return "", failf(ExitUsage, "an environment name needs an organisation and a project: pass --org and --project")
		}
		return api.PathPrefix + "/orgs/" + url.PathEscape(org) + "/projects/" + url.PathEscape(project) + "/environments", nil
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
		article := "a"
		if d == DimOrg || d == DimEnv {
			article = "an" // an org, an env
		}
		return nil, lookupError{fmt.Errorf("resolving %s %s name (pass the %s ID to skip the lookup): %w", article, d, d, err)}
	}
	return items, nil
}

// lookupError marks a failure of the server request a name lookup makes, as
// opposed to a refusal the CLI raises locally (for example no stored session).
type lookupError struct{ error }

func (e lookupError) Unwrap() error { return e.error }

// lookup maps one reference to an ID. A value of the real ID shape (prefix plus
// UUID) passes through untouched. Anything else is a name, even one that starts
// with an ID prefix (`env_staging`): it is matched exactly, and a refusal, a
// failed list or no match is returned as it is, never replaced by a guess that
// the server would reject with a bare 400.
func (c *targetNames) lookup(ctx context.Context, d Dimension, ref string) (string, error) {
	if serverIDShape(idPrefixes[d], ref) {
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
	if r.Values[d] == ref {
		return r.names.dim(d) // the pin or flag itself: resolve it once, for every reader
	}
	return r.names.lookup(ctx, d, ref)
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

// keyCatalogue is one project's key list, fetched at most once, so every key
// selector of a command resolves against the same snapshot: a rename between two
// lookups cannot bind one repeated name to two keys.
type keyCatalogue struct {
	ctx    context.Context
	client *Client
	base   string // the project's `/keys` route
	items  []namedID
	loaded bool
	err    error
}

func newKeyCatalogue(ctx context.Context, client *Client, keysBase string) *keyCatalogue {
	return &keyCatalogue{ctx: ctx, client: client, base: keysBase}
}

func (k *keyCatalogue) load() ([]namedID, error) {
	if !k.loaded {
		k.loaded = true
		var list apigen.KeyList
		if err := k.client.Do(k.ctx, http.MethodGet, k.base, nil, &list); err != nil {
			k.err = fmt.Errorf("resolving a key name (pass the key ID to skip the lookup): %w", err)
			return nil, k.err
		}
		for _, key := range list.Items {
			k.items = append(k.items, namedID{string(key.Id), string(key.Name)})
		}
	}
	return k.items, k.err
}

// resolve maps a key name or ID to a key ID. Like the other dimensions, only the
// real ID shape skips the catalogue; a value that merely starts with `key_` is a
// name, matched exactly.
func (k *keyCatalogue) resolve(ref string) (string, error) {
	if serverIDShape(keyIDPrefix, ref) {
		return ref, nil
	}
	items, err := k.load()
	if err != nil {
		return "", err
	}
	id, err := pickNamed("key", ref, items)
	if err != nil {
		return "", err
	}
	announceResolved(k.client, "key", ref, id)
	return id, nil
}

// resolveKeyRefs maps key names or IDs to key IDs against one catalogue fetch
// under keysBase, made only when a name is present.
func resolveKeyRefs(ctx context.Context, client *Client, keysBase string, refs []string) ([]string, error) {
	catalogue := newKeyCatalogue(ctx, client, keysBase)
	out := make([]string, len(refs))
	for i, ref := range refs {
		id, err := catalogue.resolve(ref)
		if err != nil {
			return nil, err
		}
		out[i] = id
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
	return client, artifact, resolveTargetNames(ctx, client, resolved), nil
}

// listTargeting is what `hikyo <dim> list` needs: the dimensions above dim.
func listTargeting(r Resolved, dim Dimension) string {
	flags := Flags{Instance: r.raw(DimInstance)}
	if dim != DimOrg {
		flags.Org = r.raw(DimOrg)
	}
	if dim == DimEnv {
		flags.Project = r.raw(DimProject)
	}
	return flags.Targeting()
}

// requireIDs refuses a name in the machine-credential verbs (compose, file-sync,
// run with a workload credential). A workload credential may not list the
// hierarchy, and the local stamp, state directory and developer-credential
// custody are all keyed by the immutable IDs, so a name must never reach them.
func requireIDs(r Resolved, verb string) error {
	for _, d := range []Dimension{DimOrg, DimProject, DimEnv} {
		if v := r.raw(d); v != "" && !serverIDShape(idPrefixes[d], v) {
			return failf(ExitUsage, "hikyo %s needs the %s ID (%s...), not the name %q: a workload credential cannot list names, and its local state and custody are keyed by the immutable ID. Find it with `hikyo %s list%s`",
				verb, d, idPrefixes[d], v, map[Dimension]string{DimOrg: "org", DimProject: "project", DimEnv: "env"}[d],
				listTargeting(r, d))
		}
	}
	return nil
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
		if !serverIDShape(idPrefixes[DimEnv], v) {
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
	named := resolveTargetNames(ctx, client, r)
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
	if lookupErr != nil {
		return lookupErr // unknown, ambiguous or refused: keep its candidates and status
	}
	have, haveErr := r.Optional(ce.dim)
	if haveErr != nil {
		return haveErr
	}
	if id != have {
		return ce // both resolved, to different objects: a real conflict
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

// developerNameRefusal adds the developer-session note to a refusal of the human
// session that resolves pinned names on the developer run path (#1938). That
// refusal says only that the sign-in is gone; the developer credential was never
// sent, so it is not claimed to be rejected and the client's own sign-in hint
// stays first. A directory pinned by ID reaches the credential and gets the
// renewal hint when the server rejects it; a name-pinned one cannot tell, so it
// is told where to mint a new session if the delegation ended too. Only the
// server's authentication refusal of the lookup request gets the note: a missing
// local session, a 403/404 (which keeps its step-up hint) and every other failure
// pass through unchanged. The pins are
// untrusted text, so each is rendered through displaySafe before it is shown.
func developerNameRefusal(entry TrustEntry, r Resolved, err error) error {
	var failure *Error
	var served lookupError
	if err == nil || !errors.As(err, &served) || !errors.As(err, &failure) || failure.Code != ExitAuth {
		return err
	}
	var scope string
	for _, d := range []struct {
		dim  Dimension
		flag string
	}{{DimOrg, "--org"}, {DimProject, "--project"}, {DimEnv, "--env"}} {
		if v := r.raw(d.dim); v != "" {
			// displaySafe's double-quoted form still expands $() and backticks, so
			// the sanitized text is always shell-quoted as well.
			scope += " " + d.flag + " " + shellWord(displaySafe(v))
		}
	}
	client := &Client{Entry: entry}
	hinted := *failure
	hinted.Err = fmt.Errorf("%w\nhint: once signed in, if your developer session ended too, mint a new one with `hikyo dev session%s%s`", err, client.instanceFlag(), scope)
	return &hinted
}
