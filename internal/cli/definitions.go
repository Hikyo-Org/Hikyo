package cli

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/disclose"
	"github.com/Hikyo-Org/hikyo/internal/dotenv"
	"github.com/Hikyo-Org/hikyo/internal/importer"
	"github.com/Hikyo-Org/hikyo/internal/scanning"
	"github.com/Hikyo-Org/hikyo/internal/schema"
)

// runDefinitions is the reviewable definitions Git flow. Check deliberately
// owns a 0/1/2 contract distinct from the CLI-wide exit taxonomy: 1 means
// drift, and every actual check error maps to 2.
func runDefinitions(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("definitions", args, "export", "check", "plan", "apply", "scaffold")
	if err != nil {
		return err
	}
	// `scaffold` is a PURE LOCAL TRANSFORM (source-of-truth ADR § Onboarding
	// under a closed schema): it reads only the file it is given, contacts no
	// server, and holds no authority — so it never constructs a client or touches
	// a session, and is handled here before any target resolution.
	if sub == "scaffold" {
		return runDefinitionsScaffold(ios, rest)
	}
	if sub == "check" {
		if err := runDefinitionsVerb(ctx, ios, sub, rest); err != nil {
			var outcome *silentExit
			if errors.As(err, &outcome) {
				return outcome
			}
			return &Error{Code: ExitUsage, Err: err}
		}
		return nil
	}
	return runDefinitionsVerb(ctx, ios, sub, rest)
}

func runDefinitionsVerb(ctx context.Context, ios IO, sub string, args []string) (returnErr error) {
	var format, file, outputFile, planID, commit, ref, actor, acknowledge string
	var portable, allowDelete bool
	var confirmWidening stringList
	st, flags, err := parseCommon("definitions "+sub, ios, args, func(fs *flag.FlagSet) {
		if sub == "check" || sub == "plan" || sub == "apply" {
			fs.StringVar(&format, "o", "table", "output format: table or json")
		}
		if sub == "check" || sub == "plan" || sub == "apply" {
			fs.StringVar(&file, "file", "", "canonical definitions bundle")
		}
		if sub == "export" {
			fs.BoolVar(&portable, "portable", false, "strip server-owned ids and the base revision")
			fs.StringVar(&outputFile, "output-file", "", "create this file with the canonical bundle bytes")
		}
		// Surface-2 override tokens: `plan` scans the bundle before it persists,
		// `apply` re-scans on ruleset-snapshot skew (#74 SS3).
		if sub == "plan" || sub == "apply" {
			ackFlag(fs, &acknowledge)
		}
		if sub == "apply" {
			fs.StringVar(&planID, "plan", "", "immutable definitions plan id")
			fs.BoolVar(&allowDelete, "allow-delete", false, "accept the concrete deletions shown by the plan")
			fs.StringVar(&commit, "commit", "", "source commit label")
			fs.StringVar(&ref, "ref", "", "source ref label")
			fs.StringVar(&actor, "actor", "", "source automation actor label")
			fs.Var(&confirmWidening, "confirm-widening",
				"repeatable: a principal id the plan's folder moves or environment changes give access through their access rules; name exactly the refusal's set")
		}
	})
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("definitions " + sub); err != nil {
		return err
	}
	switch {
	case (sub == "check" || sub == "plan") && file == "":
		return failf(ExitUsage, "usage: hikyo definitions %s --file PATH [-o table|json]", sub)
	case sub == "apply" && planID == "":
		return failf(ExitUsage, "usage: hikyo definitions apply --plan ID [--file PATH] [--allow-delete]")
	}

	var f Format
	if sub != "export" {
		f, err = ParseFormat(format)
		if err != nil {
			return err
		}
	}

	var canonical []byte
	if file != "" {
		canonical, _, err = readDefinitionsBundle(file)
		if err != nil {
			return err
		}
	}
	var sink *disclose.PreparedSink
	if sub == "export" && outputFile != "" {
		sink, err = disclose.Prepare(disclose.Options{OutputFile: outputFile}, nil)
		if err != nil {
			return failf(ExitRefused, "writing the definitions bundle: %v", err)
		}
		defer sink.AbortOnReturn(&returnErr)
	}

	client, artifact, resolved, err := authenticatedTarget(ctx, st, ios, flags)
	if err != nil {
		return err
	}
	project, err := projectBase(resolved)
	if err != nil {
		return err
	}
	base := project + "/definitions"

	switch sub {
	case "export":
		params := url.Values{}
		if portable {
			params.Set("portable", "true")
		}
		path := base + "/export"
		if query := params.Encode(); query != "" {
			path += "?" + query
		}
		var raw []byte
		if err := client.Do(ctx, http.MethodGet, path, nil, &raw); err != nil {
			return err
		}
		if outputFile == "" {
			_, err = ios.Stdout.Write(raw)
			return err
		}
		if _, err := sink.WriteOnce("definitions bundle", strings.TrimSuffix(string(raw), "\n")); err != nil {
			return failf(ExitRefused, "writing the definitions bundle: %v", err)
		}
		if pathInsideGitWorktree(outputFile) {
			fmt.Fprintf(ios.Stderr, "warning: %s is inside a Git worktree; review the exported definitions before committing it\n", outputFile)
		}
		return nil

	case "check":
		var result apigen.DefinitionsCheckResult
		if err := client.Do(ctx, http.MethodPost, base+"/check", jsontext.Value(canonical), &result); err != nil {
			return err
		}
		if err := Render(ios.Stdout, f, definitionsCheckTable(result)); err != nil {
			return err
		}
		// Non-blocking secret-scanning warnings (#74 SS3): check is a dry-run, so
		// findings ride the success response to stderr and never change the drift
		// exit contract. They warn that a `plan` would be refused.
		checkFindings(ios, result.Findings)
		if result.State != apigen.Equal {
			return &silentExit{Code: 1}
		}
		return nil

	case "plan":
		path := base + "/plans"
		if acks := splitList(acknowledge); len(acks) > 0 {
			path += "?acknowledge=" + url.QueryEscape(strings.Join(acks, ","))
		}
		var result apigen.DefinitionsPlanResponse
		if err := client.Do(ctx, http.MethodPost, path, jsontext.Value(canonical), &result); err != nil {
			return err
		}
		return Render(ios.Stdout, f, definitionsPlanTable(result))

	case "apply":
		body := apigen.ApplyDefinitionsPlanRequest{AllowDelete: allowDelete}
		body.Commit, body.Ref, body.Actor = optional(commit), optional(ref), optional(actor)
		body.Acknowledgements = acksPtr(acknowledge)
		if len(confirmWidening) > 0 {
			confirm := apigen.ConfirmWidening(confirmWidening)
			body.ConfirmWidening = &confirm
		}
		if file != "" {
			_, digest, err := readDefinitionsBundle(file)
			if err != nil {
				return err
			}
			body.Digest = &digest
		}
		var result apigen.ApplyDefinitionsPlanResult
		attempt := func() error {
			return client.Do(ctx, http.MethodPost, base+"/plans/"+url.PathEscape(planID)+"/apply", body, &result)
		}
		if err := withWideningCeremony(ctx, client, st, ios, artifact, project, disclosure{authorized: true,
			browser: "give the machine `read` on it first in the browser's Machine access page, which asks for a passkey, then apply again"}, attempt); err != nil {
			return err
		}
		return renderDefinitionsApply(ios, f, result)
	}
	return failf(ExitInternal, "hikyo definitions: unhandled subverb %q", sub)
}

// runDefinitionsScaffold turns a plaintext `.env` into an ADDITIVE definitions
// bundle on stdout or in --output-file, offline. Every key is emitted as
// `secret` with a string-typed declaration and the unreviewed marker in its
// description, which `definitions plan` refuses until a person removes it
// (source-of-truth ADR § Onboarding under a closed schema). The secret scanner
// only recognises credential formats, so it names those keys and never suggests
// `config`. The output is additive (no base_revision), so the user reviews it,
// commits it, and applies it, after which `values import` runs strict against
// an already-declared schema.
func runDefinitionsScaffold(ios IO, args []string) error {
	fs := flag.NewFlagSet("definitions scaffold", flag.ContinueOnError)
	fs.SetOutput(ios.Stderr)
	from := fs.String("from", "", "the .env file to scaffold a definitions bundle from")
	// A shell redirect is not portable: Windows PowerShell 5.1 writes UTF-16.
	outputFile := fs.String("output-file", "", "create this file with the bundle instead of printing it")
	if err := fs.Parse(args); err != nil {
		return &Error{Code: ExitUsage, Err: err}
	}
	if fs.NArg() > 0 {
		return failf(ExitUsage, "hikyo definitions scaffold takes no positional arguments, got: %s", strings.Join(fs.Args(), " "))
	}
	if *from == "" {
		return failf(ExitUsage, "usage: hikyo definitions scaffold --from <.env> [--output-file PATH]")
	}
	raw, err := os.ReadFile(*from)
	if err != nil {
		return failf(ExitUsage, "reading %s: %v", *from, err)
	}
	entries, err := dotenv.Parse(raw)
	if err != nil {
		return failf(ExitRefused, "%v", err)
	}

	rules, err := scanning.Load()
	if err != nil {
		return failf(ExitRefused, "the embedded secret-scanning ruleset failed to load: %v", err)
	}
	var credentials, settings []string
	bundle := definitions.Bundle{FormatVersion: definitions.FormatVersion, Keys: make([]definitions.Key, 0, len(entries))}
	for _, e := range entries {
		rule := &schema.Rule{Type: schema.TypeString}
		// The server stores the normalized value, so a blank one is empty too.
		if schema.Normalize(e.Value) == "" {
			rule.AllowEmpty = true
		}
		noteDotenvEntry(ios, e)
		findings, err := rules.Scan(context.Background(), []byte(schema.Normalize(e.Value)))
		if err != nil {
			return failf(ExitRefused, "scanning %s: %v", e.Key, err)
		}
		if len(findings) > 0 {
			credentials = append(credentials, fmt.Sprintf("%s (%s)", e.Key, findings[0].RuleID))
		} else if hint := importer.ClassificationHint(e.Key); hint != "" && !carriesCredential(e.Value) {
			settings = append(settings, fmt.Sprintf("%s (%s)", e.Key, hint))
		}
		bundle.Keys = append(bundle.Keys, definitions.Key{
			Name:           e.Key,
			Classification: string(schema.Secret),
			Description:    definitions.UnreviewedMarker,
			Declaration:    schema.Declaration{Rule: rule},
			RequiredIn:     definitions.Presence{Mode: string(schema.PresenceNone)},
			ForbiddenIn:    definitions.Presence{Mode: string(schema.PresenceNone)},
		})
	}
	canonical, err := definitions.Canonicalize(bundle)
	if err != nil {
		return failf(ExitInternal, "%v", err)
	}
	out, err := definitions.Encode(canonical)
	if err != nil {
		return failf(ExitInternal, "%v", err)
	}
	if *outputFile == "" {
		if _, err := ios.Stdout.Write(out); err != nil {
			return err
		}
	} else {
		// Not the disclosure sink: the bundle holds no values, and the sink's
		// directory rules would refuse a group-writable checkout that a
		// redirect accepted. Never overwritten, as `import` writes artifacts.
		if err := writeFreshFile(*outputFile, out, 0o600); err != nil {
			return err
		}
	}
	fmt.Fprintf(ios.Stderr,
		"scaffold: %d keys emitted as secret. For each, set the classification and remove %q from its description; plan refuses the bundle until then\n",
		len(entries), definitions.UnreviewedMarker)
	if len(credentials) > 0 {
		_, _ = fmt.Fprintf(ios.Stderr, "scaffold: these values look like credentials, keep them secret: %s\n", strings.Join(credentials, ", "))
	}
	// A hint never applies: the key stays secret until a person changes it.
	if len(settings) > 0 {
		_, _ = fmt.Fprintf(ios.Stderr, "scaffold: these names look like settings, consider config after checking the value: %s\n", strings.Join(settings, ", "))
	}
	return nil
}

// carriesCredential reports a URL with user info or a query, which the scanner's
// token rules do not match and a name such as DATABASE_URL would call a setting.
func carriesCredential(value string) bool {
	u, err := url.Parse(schema.Normalize(value))
	// A password holding "%" or "#" makes the URL unparseable: no hint then.
	return err != nil || u.User != nil || u.RawQuery != ""
}

func readDefinitionsBundle(path string) ([]byte, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", failf(ExitUsage, "reading definitions bundle %s: %v", path, err)
	}
	bundle, err := definitions.Parse(raw)
	if err != nil {
		return nil, "", failf(ExitRefused, "%v", err)
	}
	canonical, err := definitions.Encode(bundle)
	if err != nil {
		return nil, "", err
	}
	digest, err := definitions.Digest(bundle)
	if err != nil {
		return nil, "", err
	}
	return canonical, digest, nil
}

func definitionsCheckTable(result apigen.DefinitionsCheckResult) Table {
	rows := [][]string{{"state", string(result.State)}, {"base_revision", revisionPointer(result.BaseRevision)}, {"current_revision", strconv.FormatInt(result.CurrentRevision, 10)}}
	rows = append(rows, definitionsDiffRows(result.Differences)...)
	return Table{Columns: []string{"FIELD", "VALUE"}, Rows: rows, JSON: result}
}

func definitionsPlanTable(result apigen.DefinitionsPlanResponse) Table {
	p := result.Plan
	rows := [][]string{
		{"plan_id", p.Id}, {"digest", p.Digest}, {"base_revision", revisionPointer(p.BaseRevision)},
		{"current_revision", strconv.FormatInt(p.CurrentRevision, 10)}, {"additive", strconv.FormatBool(p.Additive)},
		{"expires_at", p.ExpiresAt.Format(time.RFC3339)},
		{"protected_environments", strings.Join(p.ProtectedEnvironments, ",")},
		{"deletions_present", strconv.FormatBool(p.DeletionsPresent)},
	}
	rows = append(rows, planDiffRows(p.Diff)...)
	for _, name := range p.RevealRequired {
		rows = append(rows, []string{"reveal_required", name})
	}
	return Table{Columns: []string{"FIELD", "VALUE"}, Rows: rows, JSON: result}
}

// renderDefinitionsApply states the tighten advisory on stderr, so stdout
// stays the result alone.
func renderDefinitionsApply(ios IO, f Format, result apigen.ApplyDefinitionsPlanResult) error {
	if result.Tightened != nil && len(*result.Tightened) > 0 {
		_, _ = fmt.Fprintf(ios.Stderr, "Reclassified %s as secret. %s\n", strings.Join(*result.Tightened, ", "), tightenAdvisory)
	}
	return Render(ios.Stdout, f, definitionsApplyTable(result))
}

func definitionsApplyTable(result apigen.ApplyDefinitionsPlanResult) Table {
	return Table{
		Columns: []string{"FIELD", "VALUE"},
		Rows:    [][]string{{"plan_id", result.PlanId}, {"revision", strconv.FormatInt(result.Revision, 10)}, {"published", strings.Join(result.Published, ",")}},
		JSON:    result,
	}
}

func definitionsDiffRows(diff apigen.DefinitionsDiff) [][]string {
	rows := kindDiffRows("environment", diff.Environments)
	rows = append(rows, kindDiffRows("key_group", diff.KeyGroups)...)
	rows = append(rows, kindDiffRows("key", diff.Keys)...)
	for _, name := range diff.RevealRequired {
		rows = append(rows, []string{"reveal_required", name})
	}
	return rows
}

func planDiffRows(diff apigen.DefinitionsPlanDiff) [][]string {
	rows := kindDiffRows("environment", diff.Environments)
	rows = append(rows, kindDiffRows("key_group", diff.KeyGroups)...)
	rows = append(rows, kindDiffRows("key", diff.Keys)...)
	for _, deletion := range diff.KeyDeletions {
		rows = append(rows, []string{"delete_key_impact", deletion.Name + " (live in " + strings.Join(deletion.LiveIn, ",") + ")"})
	}
	for _, deletion := range diff.EnvDeletions {
		impact := fmt.Sprintf("%s (%d live occurrences", deletion.Name, deletion.Occurrences)
		if deletion.PersonalValues != nil && *deletion.PersonalValues > 0 {
			impact += fmt.Sprintf(", %d personal values at plan time", *deletion.PersonalValues)
		}
		rows = append(rows, []string{"delete_environment_impact", impact + ")"})
	}
	return rows
}

func kindDiffRows(kind string, diff apigen.DefinitionsKindDiff) [][]string {
	var rows [][]string
	for _, name := range diff.Creates {
		rows = append(rows, []string{kind + " create", name})
	}
	for _, name := range diff.Updates {
		rows = append(rows, []string{kind + " update", name})
	}
	for _, rename := range diff.Renames {
		rows = append(rows, []string{kind + " rename", rename.From + " -> " + rename.To})
	}
	for _, name := range diff.Deletes {
		rows = append(rows, []string{kind + " delete", name})
	}
	return rows
}

func revisionPointer(revision *int64) string {
	if revision == nil {
		return ""
	}
	return strconv.FormatInt(*revision, 10)
}

func pathInsideGitWorktree(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	dir := filepath.Dir(abs)
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}
