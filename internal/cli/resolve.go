package cli

import (
	"fmt"
	"regexp"
	"runtime"
	"strings"
)

// Context resolution (api-cli-surface ADR § Context model).
//
// A disclosure verb aimed at the wrong environment is a wrong-env plaintext
// export, so WHICH instance/org/project/env a command targets is a safety
// property — and which server receives a credential is a bigger one. Hence:
// explicit-first, per-dimension, first hit wins, and NO persistent active
// context. An earlier draft's `context use` was the sticky global this model
// exists to prohibit wearing a different name; one forgotten `use` before a
// disclosure verb is the export this design prevents.

// Dimension is one resolvable target dimension.
type Dimension string

const (
	DimInstance Dimension = "instance"
	DimOrg      Dimension = "org"
	DimProject  Dimension = "project"
	DimEnv      Dimension = "env"
)

// Source names where a dimension's value came from, so the disclosure echo
// can say which precedence level supplied each one.
type Source string

const (
	SourceFlag    Source = "flag"
	SourceEnv     Source = "environment"
	SourcePinFile Source = "pin file"
	SourceContext Source = "context"
	// SourceConfig is the hikyo-compose.yaml project file, which the compose
	// verbs fold into resolution AFTER the standard chain: it fills a dimension
	// the chain left unresolved and a disagreement with a resolved one is a hard
	// error naming both. The file-sync verb folds its own config the same way,
	// under the Source named by that file.
	SourceConfig Source = "hikyo-compose.yaml"
)

// Resolved is the assembled target with provenance.
type Resolved struct {
	Values  map[Dimension]string
	Sources map[Dimension]Source
	// PinFilePath is the pin file that contributed, if any — named in the
	// echo so an operator can see what directed them.
	PinFilePath string
	// ContextName is the named context that contributed, if any.
	ContextName string
	// names is the per-command name cache armed by resolveTargetNames.
	names *targetNames
}

// TenantScopeKind is the closed set of contiguous tenant hierarchy depths.
type TenantScopeKind uint8

const (
	TenantScopeInstance TenantScopeKind = iota
	TenantScopeOrg
	TenantScopeProject
	TenantScopeEnvironment
)

// TenantScope is a validated contiguous tenant hierarchy. Its fields stay
// private so callers can obtain one only through NewTenantScope, which makes
// sparse shapes such as org+env impossible to route accidentally.
type TenantScope struct {
	kind        TenantScopeKind
	org         string
	project     string
	environment string
}

// NewTenantScope closes independently resolved dimensions into exactly one
// hierarchy variant. Resolution may combine flag, environment, pin-file and
// context values; the resulting tuple must still contain every parent.
func NewTenantScope(resolved Resolved) (TenantScope, error) {
	org, err := resolved.Optional(DimOrg)
	if err != nil {
		return TenantScope{}, err
	}
	project, err := resolved.Optional(DimProject)
	if err != nil {
		return TenantScope{}, err
	}
	environment, err := resolved.Optional(DimEnv)
	if err != nil {
		return TenantScope{}, err
	}

	if project != "" && org == "" {
		return TenantScope{}, failf(ExitUsage,
			"project %q resolved without an org; refusing sparse tenant scope", project)
	}
	if environment != "" && project == "" {
		return TenantScope{}, failf(ExitUsage,
			"environment %q resolved without a project; refusing sparse tenant scope", environment)
	}

	scope := TenantScope{org: org, project: project, environment: environment}
	switch {
	case environment != "":
		scope.kind = TenantScopeEnvironment
	case project != "":
		scope.kind = TenantScopeProject
	case org != "":
		scope.kind = TenantScopeOrg
	default:
		scope.kind = TenantScopeInstance
	}
	return scope, nil
}

// Kind returns the validated hierarchy depth.
func (s TenantScope) Kind() TenantScopeKind { return s.kind }

// Get returns the value at one tenant dimension. A successful constructor
// guarantees every parent of a returned value is present.
func (s TenantScope) Get(d Dimension) string {
	switch d {
	case DimOrg:
		return s.org
	case DimProject:
		return s.project
	case DimEnv:
		return s.environment
	default:
		return ""
	}
}

// Get returns a non-tenant dimension's value (the instance). The org, project
// and environment dimensions refuse it: until a verb reads one through Require or
// Optional it may still be an unresolved name, and Get cannot carry a failed
// lookup. Reading it raw would send the name or, where empty means a wider scope,
// quietly widen the command. Use Require (the dimension is needed) or Optional
// (unset is legitimate); both resolve the name and return the refusal.
func (r Resolved) Get(d Dimension) string {
	if _, tenant := idPrefixes[d]; tenant {
		panic("cli: Resolved.Get on " + string(d) + " bypasses deferred name refusals; use Require or Optional")
	}
	return r.Values[d]
}

// raw is the unchecked value, for the resolver itself: it decides whether a
// value is a name, so it must see exactly what was given or resolved. Verbs never
// use it.
func (r Resolved) raw(d Dimension) string { return r.Values[d] }

// Optional returns a dimension's value, "" only when it is truly unset, or the
// refusal when its name did not resolve. A name is resolved here, on first read.
func (r Resolved) Optional(d Dimension) (string, error) {
	if _, tenant := idPrefixes[d]; tenant && r.names != nil {
		return r.names.dim(d)
	}
	return r.Values[d], nil
}

// Require returns a dimension's value or a hard error naming what was missing
// and where the CLI looked. Ambiguity is never a default: no dimension is
// ever silently assumed.
func (r Resolved) Require(d Dimension) (string, error) {
	v, err := r.Optional(d)
	if err != nil {
		return "", err
	}
	if v != "" {
		return v, nil
	}
	return "", failf(ExitUsage,
		"no %s resolved. Looked at, in order: --%s, HIKYO_%s, the %s pin file, and the named context (--context / HIKYO_CONTEXT)",
		d, d, strings.ToUpper(string(d)), PinFileName)
}

// Echo renders the target as given (names stay names; each lookup is announced
// separately as it happens) for the disclosure echo. It goes to
// stderr, before acting, so the active target is visible exactly when it
// matters without polluting parseable stdout.
func (r Resolved) Echo() string {
	// Fixed order, outermost dimension first: the echo is read by a human
	// about to run a disclosure verb, and a target that renders in a
	// different order each time is one nobody checks.
	var parts []string
	for _, d := range []Dimension{DimInstance, DimOrg, DimProject, DimEnv} {
		if v := r.Values[d]; v != "" {
			parts = append(parts, fmt.Sprintf("%s=%s (%s)", d, cleanName(v), r.Sources[d]))
		}
	}
	return strings.Join(parts, " ")
}

// Flags carries the per-dimension flag values.
type Flags struct {
	Context  string
	Instance string
	Org      string
	Project  string
	Env      string
}

// Targeting renders the targeting flags the caller passed (with a leading
// space, or "" when none) so a printed next-step command resolves the same
// target when pasted. Values from the environment, a pin file or a context
// already travel with the shell, so only flags are echoed.
func (f Flags) Targeting() string {
	var b strings.Builder
	for _, p := range []struct{ name, value string }{
		{"context", f.Context}, {"instance", f.Instance}, {"org", f.Org}, {"project", f.Project}, {"env", f.Env},
	} {
		if p.value == "" {
			continue
		}
		b.WriteString(" --" + p.name + " " + shellWord(p.value))
	}
	return b.String()
}

// printedCommand is a backticked hikyo command inside a message.
var printedCommand = regexp.MustCompile("`hikyo [^`]*")

// retarget appends the caller's targeting to every command a message prints.
// `hikyo restore` runs on the server host and takes none of those flags.
func retarget(message, targeting string) string {
	return printedCommand.ReplaceAllStringFunc(message, func(command string) string {
		if strings.HasPrefix(command, "`hikyo restore ") {
			return command
		}
		return command + targeting
	})
}

// shellWord quotes a value for a pasted command only when it needs it.
func shellWord(v string) string { return wordFor(runtime.GOOS, v) }

func wordFor(goos, v string) string {
	plain := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-.:/@="
	// A leading `=` expands to a command path in zsh, so it is quoted too.
	quote := strings.HasPrefix(v, "=")
	if goos == "windows" {
		// A path separator is literal here, and a leading `@` splats in PowerShell.
		plain += `\`
		quote = strings.HasPrefix(v, "@")
	}
	if quote || strings.Trim(v, plain) != "" {
		return quoteFor(goos, v)
	}
	return v
}

// Resolve runs the per-dimension chain: flags, then environment, then the
// project-dir pin file, then the named context. First hit wins PER DIMENSION,
// which is what makes `--env staging` against a pinned project legitimate:
// the override re-resolves within the same chain rather than replacing it.
func Resolve(st *State, env Env, flags Flags, workdir string) (Resolved, error) {
	out := Resolved{
		Values:  map[Dimension]string{},
		Sources: map[Dimension]Source{},
	}

	set := func(d Dimension, v string, src Source) {
		if v == "" || out.Values[d] != "" {
			return
		}
		out.Values[d] = v
		out.Sources[d] = src
	}

	// 1. Flags.
	set(DimInstance, flags.Instance, SourceFlag)
	set(DimOrg, flags.Org, SourceFlag)
	set(DimProject, flags.Project, SourceFlag)
	set(DimEnv, flags.Env, SourceFlag)

	// 2. Environment.
	set(DimInstance, env.Getenv("HIKYO_INSTANCE"), SourceEnv)
	set(DimOrg, env.Getenv("HIKYO_ORG"), SourceEnv)
	set(DimProject, env.Getenv("HIKYO_PROJECT"), SourceEnv)
	set(DimEnv, env.Getenv("HIKYO_ENV"), SourceEnv)

	// 3. Project-dir pin file.
	pin, pinPath, err := FindPinFile(workdir)
	if err != nil {
		return Resolved{}, err
	}
	if pinPath != "" {
		out.PinFilePath = pinPath
		set(DimInstance, pin.Instance, SourcePinFile)
		set(DimOrg, pin.Org, SourcePinFile)
		set(DimProject, pin.Project, SourcePinFile)
		set(DimEnv, pin.Env, SourcePinFile)
	}

	// 4. Named context — selected per invocation only. There is no stored
	// "current" context to forget.
	name := flags.Context
	if name == "" {
		name = env.Getenv("HIKYO_CONTEXT")
	}
	if name != "" {
		all, err := st.Contexts()
		if err != nil {
			return Resolved{}, err
		}
		c, ok := all[name]
		if !ok {
			return Resolved{}, failf(ExitNotFound, "no context named %q", name)
		}
		out.ContextName = name
		set(DimInstance, c.Instance, SourceContext)
		set(DimOrg, c.Org, SourceContext)
		set(DimProject, c.Project, SourceContext)
		set(DimEnv, c.Env, SourceContext)
	}

	return out, nil
}
