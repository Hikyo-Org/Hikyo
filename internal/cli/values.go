package cli

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/disclose"
	"github.com/Hikyo-Org/hikyo/internal/dotenv"
	"github.com/Hikyo-Org/hikyo/internal/schema"
)

// The value verbs (#50): `hikyo values get|set|diff|copy`.
//
// `get`, `set` and `diff` are the api-cli-surface ADR's closed v1 spellings
// for this noun; `--clear` is the flat-model ADR's own declared additive join
// for clearing to `absent`. `copy` joins the family as a declared additive
// spelling under the same grammar, pre-freeze, exactly as #48's `rename` and
// #49's `create` did: copy-to and bulk-apply are locked OPERATIONS with no
// spelling of their own, and a surface where the API can copy and the CLI
// cannot would make every scripted fill a hand-rolled get/set pair — which is
// precisely the plaintext-through-argv path the output grammar forbids.
//
// NO SECRET EVER REACHES ARGV, in either direction:
//
//   - inbound, `values set` takes its value from a no-echo terminal prompt,
//     from stdin (`--stdin`), or from a file the caller names
//     (`--value-file`). There is no `--value` flag and there will not be one:
//     a value on the command line transits `ps`, `/proc/*/cmdline` and shell
//     history before it ever reaches the server.
//   - outbound, plaintext goes through the print triad — controlling terminal
//     after confirmation, `--output-file` (O_EXCL, 0600), or an explicit
//     `--dangerously-print` — never to stdout by accident. `config` values are
//     not secret and print normally; the triad guards `secret` disclosure.

var valueColumns = []string{"KEY", "CLASS", "PRESENCE", "VALUE"}

// runValues is the `values` family.
func runValues(ctx context.Context, ios IO, args []string) (returnErr error) {
	sub, rest, err := subverb("values", args,
		"list", "get", "set", "declare", "diff", "copy", "import", "publish", "discard", "export", "pending")
	if err != nil {
		return err
	}
	// `values import` is its own verb in every way that matters — a strict,
	// human-only, per-environment batch write with a precondition — so it takes
	// its own flag set rather than sharing this one's. It rides the `values`
	// family because the api-cli-surface ADR spells it `values import` and the
	// noun-verb taxonomy is closed.
	if sub == "import" {
		return runValuesImport(ctx, ios, rest)
	}

	var format, exportFormat, valueFile, left, right, source, destinations, keyNames, environments string
	var versions, previewToken, confirmedProtectedEnvironments, acknowledge string
	var revision int64
	var clear, reveal, stdin, dangerous, confirmProtected, clipboard, allSignals bool
	var outputFile string
	parameters := map[string]string{}
	st, flags, err := parseCommon("values "+sub, ios, rest, func(fs *flag.FlagSet) {
		// `export` is an export PATH, so its payload encoding is `--format`
		// (api-cli-surface ADR: `--format` names the payload on export paths, `-o`
		// names the envelope on browse paths). Every other verb here is a browse
		// path and takes `-o`.
		if sub == "export" {
			fs.Func("param", "public fetch parameter NAME=value (repeatable; never supply secrets)", parameterFlag(parameters))
			fs.StringVar(&exportFormat, "format", "table", "payload format: table, json, or dotenv")
		} else {
			fs.StringVar(&format, "o", "table", "output format: table or json")
		}
		if sub == "list" || sub == "get" || sub == "diff" || sub == "export" {
			fs.BoolVar(&reveal, "reveal", false,
				"disclose `secret` plaintext; audited per key, and refused without the reveal capability")
		}
		if sub == "get" {
			fs.BoolVar(&clipboard, "clipboard", false, "copy a revealed value to the native clipboard with history-exclusion markers (macOS or Windows)")
		}
		if sub == "pending" {
			fs.BoolVar(&allSignals, "all", false,
				"list every key's signals (changed-in-revision included), not only drafts; `-o json` always carries them all")
		}
		if sub == "discard" {
			fs.StringVar(&versions, "versions", "",
				"your own pending-change version ids to discard, comma-separated")
		}
		if sub == "publish" {
			fs.StringVar(&versions, "versions", "",
				"the pending-change version ids to publish, comma-separated")
			fs.StringVar(&previewToken, "preview-token", "",
				"the exact-input token returned by a restore preview")
			fs.StringVar(&confirmedProtectedEnvironments, "confirm-protected", "",
				"exact protected environment IDs reviewed by machine automation, comma-separated (IDs only: names are refused, because this confirms exactly what was reviewed)")
		}
		if sub == "export" {
			fs.Int64Var(&revision, "revision", 0,
				"the revision to export; omitted means the latest")
		}
		if sub == "list" || sub == "get" || sub == "diff" || sub == "export" {
			// The print triad for the reveal paths. `get` delivers one revealed
			// secret; `list` and `diff` deliver the WHOLE rendered output (it may
			// contain revealed secrets), so the same three flags guard all three.
			fs.StringVar(&outputFile, "output-file", "",
				"write the revealed output to a file this command creates (0600)")
			fs.BoolVar(&dangerous, "dangerously-print", false, "print the revealed output to stdout")
		}
		if sub == "declare" {
			fs.StringVar(&environments, "envs", "",
				"the environments to give this key a first value in, comma-separated")
		}
		if sub == "set" || sub == "declare" {
			fs.BoolVar(&stdin, "stdin", false, "read the value from stdin")
			fs.StringVar(&valueFile, "value-file", "", "read the value from a file the caller names")
		}
		if sub == "set" {
			fs.BoolVar(&clear, "clear", false, "clear the value to `absent`")
			fs.StringVar(&acknowledge, "acknowledge", "",
				"secret-scanning keep-as-config token(s) from a prior warning, comma-separated")
		}
		if sub == "diff" {
			fs.StringVar(&left, "left", "", "the left environment")
			fs.StringVar(&right, "right", "", "the right environment")
		}
		if sub == "copy" {
			fs.StringVar(&source, "from", "", "the source environment")
			fs.StringVar(&destinations, "to", "", "destination environments, comma-separated")
			fs.StringVar(&keyNames, "keys", "", "key names to copy, comma-separated")
			fs.BoolVar(&confirmProtected, "confirm-protected", false,
				"confirm a protected destination explicitly")
		}
	})
	if err != nil {
		return err
	}
	// `export` carries the extra `dotenv` payload format; everything else is the
	// two-value envelope. dotenv is resolved in the export case below.
	dotenvExport := sub == "export" && exportFormat == "dotenv"
	var f Format
	if sub == "export" {
		if !dotenvExport {
			f, err = ParseFormat(exportFormat)
		}
	} else {
		f, err = ParseFormat(format)
	}
	if err != nil {
		return err
	}
	// Syntax first, before target resolution or session lookup, so a malformed
	// invocation answers the same exit code whether or not the caller is
	// logged in.
	switch sub {
	case "get", "set", "declare":
		if err := flags.checkTarget("values "+sub, "key", ""); err != nil {
			return err
		}
		if flags.positional() == "" {
			return failf(ExitUsage, "usage: hikyo values %s <KEY>", sub)
		}
	default:
		if err := flags.checkNoPositionals("values " + sub); err != nil {
			return err
		}
	}
	switch {
	case sub == "diff" && (left == "" || right == ""):
		return failf(ExitUsage, "usage: hikyo values diff --left <env> --right <env> [--reveal]")
	case sub == "diff" && left == right:
		return failf(ExitUsage, "hikyo values diff compares two DIFFERENT environments")
	case sub == "copy" && (source == "" || destinations == "" || keyNames == ""):
		return failf(ExitUsage,
			"usage: hikyo values copy --from <env> --to <env,env> --keys <KEY,KEY> [--confirm-protected]")
	case sub == "set" && clear && (stdin || valueFile != ""):
		return failf(ExitUsage, "hikyo values set --clear takes no value")
	case sub == "declare" && environments == "":
		return failf(ExitUsage,
			"usage: hikyo values declare <KEY> --envs <env,env,env> (--stdin | --value-file PATH)")
	case sub == "publish" && badProtectedIDs(confirmedProtectedEnvironments) != "":
		return failf(ExitUsage, "--confirm-protected takes environment IDs (env_...), not the name %q: it confirms exactly the set that was reviewed, so names are never resolved here",
			badProtectedIDs(confirmedProtectedEnvironments))
	case sub == "discard" && versions == "":
		return failf(ExitUsage, "usage: hikyo values discard --versions <id,id> [--env <env>]")
	case sub == "publish" && versions == "":
		return failf(ExitUsage, "usage: hikyo values publish --versions <id,id> [--env <env>]")
	}

	var clipboardWrite func(context.Context, string) error
	if clipboard {
		if !reveal || outputFile != "" || dangerous || format != "table" {
			return failf(ExitUsage, "--clipboard requires --reveal and cannot be combined with --output-file, --dangerously-print, or -o json")
		}
		prepare := ios.PrepareClipboard
		if prepare == nil {
			prepare = prepareSecureClipboard
		}
		clipboardWrite, err = prepare()
		if err != nil || clipboardWrite == nil {
			return failf(ExitRefused, "native protected clipboard is unavailable")
		}
	}

	// The value is read BEFORE the request is built and before the session is
	// touched, so a caller who mistypes the source of their value is told so
	// without a round trip carrying it.
	var value string
	if sub == "declare" || (sub == "set" && !clear) {
		value, err = readValue(ios, stdin, valueFile, flags.positional())
		if err != nil {
			return err
		}
	}

	// A revealing list or diff discloses its ENTIRE rendered output (it may carry
	// revealed secrets), so the print-triad destination is reserved BEFORE the request goes
	// out: a caller with nowhere to put the plaintext is refused before the
	// server ever reveals it. (`get` prepares per cell after the response,
	// because a config cell prints without the triad; list and diff cannot cheaply
	// separate the two, so they guard the whole output up front.)
	deliver := disclose.Options{
		OutputFile: outputFile, DangerouslyPrint: dangerous,
		Stdout: ios.Stdout,
	}
	var sink *disclose.PreparedSink
	if reveal && (sub == "list" || sub == "diff" || sub == "export") {
		sink, err = ios.prepareDisclosure(deliver)
		if err != nil {
			return failf(ExitRefused, "the values have nowhere to go: %v", err)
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
	// The verb-specific environment flags take names as well as IDs (#1776).
	single, err := resolved.ResolveEnvs(ctx, []string{left, right, source})
	if err != nil {
		return err
	}
	left, right, source = single[0], single[1], single[2]
	destinationIDs, err := resolved.ResolveEnvs(ctx, splitList(destinations))
	if err != nil {
		return err
	}
	declareIDs, err := resolved.ResolveEnvs(ctx, splitList(environments))
	if err != nil {
		return err
	}
	// ceremony wraps a disclosure in the reauthentication ceremony over the
	// environments it discloses in (reveal_window.go): the call is made, and on
	// the server's refusal a window is opened by inline TOTP and the call made
	// once more. Non-revealing reads never go through it.
	// The enumerated unit a browser handoff binds, resolved only when one is
	// needed: the secret keys the act opens in the environment (all of them,
	// or the named subset).
	unit := func(names []string) func(context.Context, string) ([]string, error) {
		return func(ctx context.Context, env string) ([]string, error) {
			return keyIDsOf(ctx, client, project, env, names)
		}
	}
	ceremony := func(envs []string, d disclosure, attempt func() error) error {
		return withRevealCeremony(ctx, client, st, ios, artifact, project, envs, d, attempt)
	}

	switch sub {
	case "list":
		base, err := environmentValuesBase(ctx, project, resolved, flags, "values list")
		if err != nil {
			return err
		}
		env, err := resolved.Require(DimEnv)
		if err != nil {
			return err
		}
		var list apigen.ValueList
		if reveal {
			err = ceremony([]string{env}, disclosure{purpose: "reveal", keys: unit(nil)}, func() error {
				return client.Do(ctx, http.MethodPost, base+"/reveal", nil, &list)
			})
		} else {
			err = client.Do(ctx, http.MethodGet, base, nil, &list)
		}
		if err != nil {
			return err
		}
		warnListedDeprecations(ios.Stderr, list.Items)
		if reveal {
			return emitRendered(f, valueTable(list), "revealed values", sink)
		}
		return Render(ios.Stdout, f, valueTable(list))

	case "get":
		base, err := environmentValuesBase(ctx, project, resolved, flags, "values get")
		if err != nil {
			return err
		}
		env, err := resolved.Require(DimEnv)
		if err != nil {
			return err
		}
		target := base + "/" + url.PathEscape(flags.positional())
		var cell apigen.ValueCell
		if reveal {
			err = ceremony([]string{env}, disclosure{purpose: "reveal", keys: unit([]string{flags.positional()})}, func() error {
				return client.Do(ctx, http.MethodPost, target+"/reveal", nil, &cell)
			})
		} else {
			err = client.Do(ctx, http.MethodGet, target, nil, &cell)
		}
		if err != nil {
			return err
		}
		cell.Deprecated = nil // only `list`, `export` and `run` speak of deprecation
		draft := findDraft(ctx, ios, client, strings.TrimSuffix(base, "/values"), cell.KeyId)
		if clipboard {
			if err := copyCellToClipboard(ctx, ios, cell, clipboardWrite); err != nil {
				return err
			}
			if draft != nil {
				// Metadata only: the copied plaintext never reaches stdout or stderr.
				_, _ = fmt.Fprintf(ios.Stderr, "a draft is pending (%s): the copied value is the published one\n", draftMeta(*draft))
			}
			return nil
		}
		return renderCell(ios, f, cell, draft, outputFile, dangerous)

	case "set":
		base, err := environmentValuesBase(ctx, project, resolved, flags, "values set")
		if err != nil {
			return err
		}
		target := base + "/" + url.PathEscape(flags.positional())
		// Both directions STAGE (#51). What comes back is the immutable version
		// id a later `values publish` names, not a cell: nothing delivers yet,
		// and rendering a cell here would say otherwise.
		var staged apigen.PendingChange
		if clear {
			if err := client.Do(ctx, http.MethodDelete, target, nil, &staged); err != nil {
				return err
			}
		} else if err := client.Do(ctx, http.MethodPut, target,
			apigen.SetValueRequest{Value: value, Acknowledgements: acksPtr(acknowledge)}, &staged); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(ios.Stderr, "staged %s (%s); publish it with: hikyo values publish --versions %s%s\n",
			staged.Name, staged.Operation, staged.VersionId, flags.Targeting())
		if v := staged.Advisory; v != nil && !v.Valid {
			problem := ""
			if v.Problem != nil {
				problem = *v.Problem
			}
			_, _ = fmt.Fprintf(ios.Stderr, "warning: this draft is invalid and publish will refuse it: %s\nchange it, or drop it with: hikyo values discard --versions %s%s\n",
				problem, staged.VersionId, flags.Targeting())
		}
		warnFindings(ios, staged.Findings)
		return Render(ios.Stdout, f, pendingTable(staged))

	case "declare":
		// Declare-into-environments: ONE supplied plaintext into several
		// environments, authorized per destination and all-or-nothing. The
		// environments are named explicitly rather than taken from the target
		// resolution, because this verb addresses several of them at once.
		// A protected destination needs the publish ceremony bound to this key,
		// exactly as an ordinary publish does, so the human completes it here.
		var list apigen.ValueList
		// The key-read route takes an id, not the name this verb is given, so
		// the unit is resolved by name from the non-revealing value list.
		declared := disclosure{purpose: "publish", protectedOnly: true, keys: func(ctx context.Context, env string) ([]string, error) {
			ids, err := declaredKeyIDs(ctx, client, project, env, flags.positional())
			if err != nil {
				return nil, err
			}
			if len(ids) == 0 {
				return nil, failf(ExitNotFound, "key %q is not declared in %s", flags.positional(), env)
			}
			return ids, nil
		}}
		if err := ceremony(declareIDs, declared, func() error {
			return client.Do(ctx, http.MethodPost, project+"/values/declare", apigen.DeclareValuesRequest{
				Key: flags.positional(), EnvironmentIds: declareIDs, Value: value,
			}, &list)
		}); err != nil {
			return err
		}
		warnFindings(ios, list.Findings)
		label := environmentLabeler(ctx, client, project, f)
		// Declare writes live, unlike `values set`: say so, and name where.
		_, _ = fmt.Fprintf(ios.Stderr, "published %s to %s; live now (declare does not stage)\n",
			flags.positional(), labelAll(declareIDs, label))
		for i := range list.Items {
			list.Items[i].Deprecated = nil // only `list`, `export` and `run` speak of deprecation
		}
		return Render(ios.Stdout, f, declareTable(list, declareIDs, label, schema.Normalize(value)))

	case "diff":
		var out apigen.ValueDiff
		if reveal {
			err = ceremony([]string{left, right}, disclosure{purpose: "reveal", keys: unit(nil)}, func() error {
				return client.Do(ctx, http.MethodPost, project+"/values/diff/reveal",
					apigen.RevealDiffRequest{Left: left, Right: right}, &out)
			})
		} else {
			err = client.Do(ctx, http.MethodGet,
				project+"/values/diff?left="+url.QueryEscape(left)+"&right="+url.QueryEscape(right), nil, &out)
		}
		if err != nil {
			return err
		}
		for i := range out.Items {
			out.Items[i].Left.Deprecated, out.Items[i].Right.Deprecated = nil, nil
		}
		if reveal {
			return emitRendered(f, diffTable(out), "revealed value diff", sink)
		}
		return Render(ios.Stdout, f, diffTable(out))

	case "copy":
		body := apigen.CopyValuesRequest{
			SourceEnvironmentId:       source,
			Keys:                      splitList(keyNames),
			DestinationEnvironmentIds: destinationIDs,
		}
		if confirmProtected {
			body.ConfirmProtected = &confirmProtected
		}
		var result apigen.CopyValuesResult
		// A copy that carries secret material opens it under the source
		// environment's reveal guard (values service: the reveal conjunct
		// consumes the session's window over the SOURCE); a config-only copy
		// is refused by nothing here and therefore never prompts.
		if err := ceremony([]string{source}, disclosure{purpose: "copy", keys: unit(splitList(keyNames))}, func() error {
			err := client.Do(ctx, http.MethodPost, project+"/values/copy", body, &result)
			// Told per attempt, so a retry after a reauthentication loses nothing.
			var partial *partialCopyError
			if errors.As(err, &partial) {
				warnPartialCopy(ios, partial.committed, environmentLabeler(ctx, client, project, f))
			}
			return err
		}); err != nil {
			return err
		}
		warnFindings(ios, result.Findings)
		label := environmentLabeler(ctx, client, project, f)
		rows := make([][]string, 0, len(result.Copied))
		for _, c := range result.Copied {
			rows = append(rows, []string{c.Key, label(c.DestinationEnvironmentId), "live"})
		}
		_, _ = fmt.Fprintf(ios.Stderr, "copied %d values from %s; live now (copy publishes, it does not stage)\n",
			len(result.Copied), label(source))
		return Render(ios.Stdout, f, Table{
			Columns: []string{"KEY", "DESTINATION", "STATE"}, KeepBackslashes: []string{"DESTINATION"}, Rows: rows, JSON: result,
		})
	case "publish":
		// SELECTIVE by construction: the verb takes version ids, not key
		// names. A publish carries exactly the drafts it names plus whatever
		// key-group closure requires, and the result says which was which.
		environment, err := addressed(ctx, resolved, DimEnv, flags.Env, "values publish")
		if err != nil {
			return err
		}
		base := project + "/environments/" + url.PathEscape(environment)
		var result apigen.PublishResult
		versionIDs := splitList(versions)
		body := apigen.PublishRequest{VersionIds: &versionIDs}
		if previewToken != "" {
			body.PreviewToken = &previewToken
		}
		if confirmedProtectedEnvironments != "" {
			body.ConfirmedProtectedEnvironments = publishProtectedIDs(confirmedProtectedEnvironments)
		}
		// Secret-change approvals (#151): publishing a policy-covered environment
		// with no approval answers 202 with a staged request, not a publish
		// result. Branch on the status so the operator learns their change is
		// awaiting review instead of seeing an empty publish.
		status, payload, err := client.DoStatus(ctx, http.MethodPost, base+"/publish", body)
		if err != nil {
			return err
		}
		if status == http.StatusAccepted {
			var staged apigen.ApprovalRequestSummary
			if err := json.Unmarshal(payload, &staged); err != nil {
				return failf(ExitInternal, "the server's response did not match the contract: %v", err)
			}
			return Render(ios.Stdout, f, Table{
				Columns: []string{"REQUEST", "ENVIRONMENT", "STATE", "EXPIRES"}, KeepBackslashes: []string{"ENVIRONMENT"},
				Rows: [][]string{{staged.Id, environmentLabeler(ctx, client, project, f)(staged.EnvironmentId), string(staged.State),
					staged.ExpiresAt.UTC().Format(time.RFC3339)}},
				JSON: staged,
			})
		}
		if err := json.Unmarshal(payload, &result); err != nil {
			return failf(ExitInternal, "the server's response did not match the contract: %v", err)
		}
		return Render(ios.Stdout, f, publishTable(result, environmentLabeler(ctx, client, project, f)))

	case "discard":
		base, err := environmentBase(ctx, project, resolved, flags, "values discard")
		if err != nil {
			return err
		}
		var result apigen.DiscardDraftsResult
		if err := client.Do(ctx, http.MethodPost, base+"/pending/discard",
			apigen.DiscardDraftsRequest{VersionIds: splitList(versions)}, &result); err != nil {
			return err
		}
		rows := make([][]string, 0, len(result.VersionIds))
		for _, id := range result.VersionIds {
			rows = append(rows, []string{id, "discarded"})
		}
		return Render(ios.Stdout, f, Table{Columns: []string{"VERSION", "STATE"}, Rows: rows, JSON: result})

	case "pending":
		// The caller's own working state for one environment, plus the
		// write-presence marker for everybody else's. It is what supplies the
		// version ids `values publish` names.
		base, err := environmentBase(ctx, project, resolved, flags, "values pending")
		if err != nil {
			return err
		}
		path := base + "/signals"
		if !allSignals && f != FormatJSON {
			path += "?sparse=true" // The draft-only table drops the quiet cells anyway.
		}
		var signals apigen.EnvironmentSignals
		if err := client.Do(ctx, http.MethodGet, path, nil, &signals); err != nil {
			return err
		}
		return Render(ios.Stdout, f, signalsTable(signals, allSignals))

	case "export":
		// The one bulk-disclosure verb, and what "fetch resolved" actually is:
		// it reads a COMMITTED SNAPSHOT, never live values.
		base, err := environmentBase(ctx, project, resolved, flags, "values export")
		if err != nil {
			return err
		}
		body := apigen.ExportValuesRequest{}
		if len(parameters) > 0 {
			p := apigen.FetchParameters(parameters)
			body.Parameters = &p
		}
		if reveal {
			body.Reveal = &reveal
		}
		if revision > 0 {
			body.Revision = &revision
		}
		var out apigen.ExportedValues
		exportEnv, err := resolved.Require(DimEnv)
		if err != nil {
			return err
		}
		// An export's unit is the secret keys of the REVISION it covers, not
		// of the current list: a key added, deleted or reclassified since then
		// would otherwise make the consent set differ from the exported set
		// (api-cli-surface ADR line 144, "the full key set the export covers").
		exportUnit := func(ctx context.Context, _ string) ([]string, error) {
			return exportSecretKeyIDs(ctx, client, base, revision)
		}
		if artifact.Kind() == AuthKindMachineCredential {
			out, err = machineExport(ctx, client, ios.Stderr, base, reveal, revision, parameters)
			if err != nil {
				return err
			}
		} else {
			if err := ceremony([]string{exportEnv}, disclosure{purpose: "reveal", keys: exportUnit}, func() error {
				return client.Do(ctx, http.MethodPost, base+"/values/export", body, &out)
			}); err != nil {
				return err
			}
		}
		warnExportedDeprecations(ios.Stderr, out.Items)
		if dotenvExport {
			return exportDotenv(ios, out, reveal, sink)
		}
		if reveal {
			return emitRendered(f, exportTable(out), "exported values", sink)
		}
		return Render(ios.Stdout, f, exportTable(out))
	}
	// Unreachable: subverb() above admits only the cases enumerated here.
	return failf(ExitInternal, "hikyo values: unhandled subverb %q", sub)
}

// exportDotenv renders an export as `NAME=value` lines through
// internal/compose's raw encoder, so the escaping is byte-identical to what the
// Compose renderer would deliver. Secrets appear only under `--reveal` (the
// server returns their plaintext then, and the output goes through the print
// triad because it may carry secret material); without `--reveal` every secret
// is omitted and their count is reported on stderr. Values are written through
// internal/dotenv's quoting encoder, so what `values import --from-dotenv`
// reads back is byte-exact (surrounding whitespace, quotes, `#`, newlines).
func exportDotenv(ios IO, out apigen.ExportedValues, reveal bool, sink *disclose.PreparedSink) error {
	var rows []dotenv.Entry
	omitted := 0
	for _, item := range out.Items {
		if item.Value == nil {
			// An unrevealed secret is omitted and counted; an unset key simply has
			// no line.
			if item.Classification == apigen.KeyClassificationSecret {
				omitted++
			}
			continue
		}
		rows = append(rows, dotenv.Entry{Key: item.Name, Value: *item.Value})
	}
	content, refusals, err := dotenv.Encode(rows)
	if err != nil {
		return failf(ExitInternal, "encoding the dotenv export: %v", err)
	}
	if len(refusals) > 0 {
		names := make([]string, 0, len(refusals))
		for _, r := range refusals {
			names = append(names, fmt.Sprintf("%s (%s)", r.Key, r.Reason))
		}
		return failf(ExitRefused,
			"hikyo values export --format dotenv: %s cannot be represented as a dotenv line; export as json instead",
			strings.Join(names, ", "))
	}
	body := strings.TrimRight(string(content), "\n")
	if reveal {
		if _, err := sink.WriteOnce("exported values (dotenv)", body); err != nil {
			return failf(ExitRefused, "disclosing the values: %v", err)
		}
	} else if _, err := ios.Stdout.Write(content); err != nil {
		return err
	}
	if omitted > 0 {
		fmt.Fprintf(ios.Stderr, "omitted %d secret(s); re-run with --reveal to include them\n", omitted)
	}
	return nil
}

func publishProtectedIDs(raw string) *[]apigen.ID {
	names := splitList(raw)
	confirmed := make([]apigen.ID, 0, len(names))
	for _, envID := range names {
		confirmed = append(confirmed, apigen.ID(envID))
	}
	return &confirmed
}

// environmentBase addresses one environment. The environment is required
// explicitly (or through `--env` / a context) for the same reason
// environmentValuesBase requires it: guessing it is how a publish lands in the
// wrong environment.
func environmentBase(ctx context.Context, project string, resolved Resolved, flags commonFlags, verb string) (string, error) {
	env, err := addressed(ctx, resolved, DimEnv, "", verb)
	if err != nil {
		return "", err
	}
	return project + "/environments/" + url.PathEscape(env), nil
}

func pendingTable(c apigen.PendingChange) Table {
	return Table{
		Columns: []string{"KEY", "CLASS", "OPERATION", "VERSION", "STAGED FROM"},
		Rows: [][]string{{
			c.Name, string(c.Classification), string(c.Operation), c.VersionId,
			strconv.FormatInt(c.StagedFromRevision, 10),
		}},
		JSON: c,
	}
}

func publishTable(r apigen.PublishResult, environmentLabel func(string) string) Table {
	rows := make([][]string, 0, len(r.Environments))
	for _, env := range r.Environments {
		rows = append(rows, []string{
			environmentLabel(env.EnvironmentId),
			strconv.FormatInt(env.Revision, 10),
			strconv.Itoa(len(env.ChangedKeys)),
			env.ChangeToken,
		})
	}
	return Table{
		Columns: []string{"ENVIRONMENT", "REVISION", "CHANGED", "CHANGE TOKEN"}, KeepBackslashes: []string{"ENVIRONMENT"},
		Rows: rows, JSON: r,
	}
}

// signalsTable lists drafts only unless all is set: a cell nobody has drafted
// is not pending. The table is the human view; `-o json` keeps the API's full
// signal set, because pollers read the changed-in-revision markers from it.
func signalsTable(s apigen.EnvironmentSignals, all bool) Table {
	full := s
	if !all {
		s.Cells = slices.DeleteFunc(slices.Clone(s.Cells), func(c apigen.CellSignal) bool {
			return c.PendingVersionId == nil && !c.PendingByOthers
		})
	}
	rows := make([][]string, 0, len(s.Cells))
	for _, cell := range s.Cells {
		pending := ""
		if cell.PendingVersionId != nil {
			pending = *cell.PendingVersionId
		}
		others := ""
		if cell.PendingByOthers {
			others = "yes"
		}
		changed := ""
		if cell.ChangedInRevision != nil {
			changed = strconv.FormatInt(*cell.ChangedInRevision, 10)
		}
		rows = append(rows, []string{cell.Name, string(cell.Classification), pending, others, changed})
	}
	return Table{
		Columns: []string{"KEY", "CLASS", "PENDING VERSION", "OTHERS PENDING", "CHANGED IN"},
		Rows:    rows, JSON: full,
	}
}

func exportTable(e apigen.ExportedValues) Table {
	rows := make([][]string, 0, len(e.Items))
	for _, item := range e.Items {
		// A value is printed only where the server says it was REVEALED. An
		// unrevealed `secret` prints nothing rather than an empty string a
		// reader could not tell from an empty value.
		value := ""
		if item.Value != nil {
			value = *item.Value
		}
		rows = append(rows, []string{item.Name, string(item.Classification), value})
	}
	return Table{Columns: []string{"KEY", "CLASS", "VALUE"}, Rows: rows, JSON: e, Verbatim: []string{"VALUE"}}
}

// environmentValuesBase addresses the environment a value lives in. The
// environment is required explicitly (or through `--env` / a context):
// guessing it is how a value lands in the wrong environment, which for this
// noun is the whole class of incident the tool exists to prevent.
func environmentValuesBase(ctx context.Context, project string, resolved Resolved, flags commonFlags, verb string) (string, error) {
	env, err := addressed(ctx, resolved, DimEnv, "", verb)
	if err != nil {
		return "", err
	}
	return project + "/environments/" + url.PathEscape(env) + "/values", nil
}

// readValue takes the plaintext from stdin, from a named file, or from a
// no-echo terminal prompt — never from argv.
//
// A malformed invocation (both sources, or no source available) is ExitUsage.
// A source that IS chosen but fails to READ — stdin, the named file, or the
// terminal — is an I/O/environment failure, not a usage error: it is reported
// as a bare error, which Report maps to the same bucket the trust store and
// state files use when their reads fail.
func readValue(ios IO, stdin bool, valueFile, keyName string) (string, error) {
	switch {
	case stdin && valueFile != "":
		return "", failf(ExitUsage, "--stdin and --value-file are exclusive: give one")
	case stdin:
		raw, err := io.ReadAll(ios.Stdin)
		if err != nil {
			return "", fmt.Errorf("reading the value from stdin: %w", err)
		}
		// One trailing newline is the shell's, not the operator's: `echo x |`
		// would otherwise store "x\n". Any other whitespace is the server's to
		// normalize, and it does.
		return strings.TrimSuffix(string(raw), "\n"), nil
	case valueFile != "":
		raw, err := os.ReadFile(valueFile)
		if err != nil {
			return "", fmt.Errorf("reading the value from %s: %w", valueFile, err)
		}
		return strings.TrimSuffix(string(raw), "\n"), nil
	default:
		value, err := ios.readPassword(fmt.Sprintf("value for %s: ", keyName))
		if err != nil {
			return "", fmt.Errorf("reading the value: %w", err)
		}
		return value, nil
	}
}

func splitList(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// presenceWord renders the two-state presence model, and only ever those two
// words. There is no third one to render.
func presenceWord(set bool) string {
	if set {
		return "set"
	}
	return "absent"
}

// cellValue is what a table cell shows. A `secret` that was not revealed
// shows nothing at all rather than a placeholder that could be mistaken for
// the value.
func cellValue(c apigen.ValueCell) string {
	if c.Value == nil {
		return ""
	}
	return *c.Value
}

func valueTable(list apigen.ValueList) Table {
	rows := make([][]string, 0, len(list.Items))
	for _, c := range list.Items {
		rows = append(rows, []string{
			c.Name, string(c.Classification), presenceWord(c.Set), cellValue(c),
		})
	}
	return Table{Columns: valueColumns, Rows: rows, JSON: list, Verbatim: []string{"VALUE"}}
}

func diffTable(d apigen.ValueDiff) Table {
	rows := make([][]string, 0, len(d.Items))
	for _, row := range d.Items {
		var verdict string
		switch {
		case row.Equal == nil:
			// Both sides `set`, at least one unreadable: whether two secrets
			// match is itself material, so it is not answered either way.
			verdict = "gated"
		case *row.Equal:
			verdict = "same"
		default:
			verdict = "different"
		}
		rows = append(rows, []string{
			row.Name, string(row.Classification), verdict,
			presenceWord(row.Left.Set) + " " + cellValue(row.Left),
			presenceWord(row.Right.Set) + " " + cellValue(row.Right),
		})
	}
	return Table{
		Columns: []string{"KEY", "CLASS", "VERDICT", "LEFT", "RIGHT"},
		Rows:    rows, JSON: d, Verbatim: []string{"LEFT", "RIGHT"},
	}
}

// emitRendered delivers output that may contain revealed `secret` plaintext
// through the print triad: it renders to a buffer and hands the whole thing to
// PreparedSink.WriteOnce, so a revealing list or diff never reaches stdout
// except under the triad's own rules. The destination was reserved before the
// request, so this writes to exactly the destination that admitted the act.
func emitRendered(f Format, t Table, label string, sink *disclose.PreparedSink) error {
	var buf bytes.Buffer
	if err := Render(&buf, f, t); err != nil {
		return err
	}
	if _, err := sink.WriteOnce(label, strings.TrimRight(buf.String(), "\n")); err != nil {
		return failf(ExitRefused, "disclosing the values: %v", err)
	}
	return nil
}

// renderCell prints one cell. A revealed `secret` goes through the print
// triad; everything else is ordinary output.
func renderCell(ios IO, f Format, cell apigen.ValueCell, draft *apigen.PendingDraft, outputFile string, dangerous bool) (returnErr error) {
	secret := cell.Classification == apigen.KeyClassificationSecret
	if !secret || !cell.Revealed {
		return Render(ios.Stdout, f, cellTable(cell, draft))
	}
	deliver := disclose.Options{
		OutputFile: outputFile, DangerouslyPrint: dangerous,
		Stdout: ios.Stdout,
	}
	sink, err := ios.prepareDisclosure(deliver)
	if err != nil {
		return failf(ExitRefused, "the value has nowhere to go: %v", err)
	}
	defer sink.AbortOnReturn(&returnErr)
	if _, err := sink.WriteOnce("value of "+cell.Name, cellValue(cell)); err != nil {
		return failf(ExitRefused, "disclosing the value: %v", err)
	}
	if draft != nil {
		// The triad prints the bare value; the draft rides stderr so a pipe stays clean.
		_, _ = fmt.Fprintf(ios.Stderr, "a draft is pending (%s): the value above is the published one\n", draftMeta(*draft))
	}
	return nil
}

// keyIDsOf resolves the enumerated unit of a disclosure in one environment:
// the ids of its secret keys (all of them, or the named subset). It reads the non-revealing list, which discloses nothing; the ids
// are what the browser ceremony binds and what the disclosure then consumes.
func keyIDsOf(ctx context.Context, client *Client, projectBase, env string, names []string) ([]string, error) {
	var list apigen.ValueList
	if err := client.Do(ctx, http.MethodGet, projectBase+"/environments/"+url.PathEscape(env)+"/values", nil, &list); err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, n := range names {
		wanted[n] = true
	}
	var out []string
	for _, cell := range list.Items {
		if cell.Classification != apigen.KeyClassificationSecret {
			continue
		}
		if len(wanted) > 0 && !wanted[cell.Name] {
			continue
		}
		out = append(out, string(cell.KeyId))
	}
	return out, nil
}

// exportSecretKeyIDs resolves an export's unit from the revision it covers:
// revision metadata carries the immutable snapshot key IDs and classifications.
// Preparing consent must not render configs or count as an actual export;
// required parameters are validated only by the export itself.
func exportSecretKeyIDs(ctx context.Context, client *Client, envBase string, revision int64) ([]string, error) {
	which := "latest"
	if revision > 0 {
		which = strconv.FormatInt(revision, 10)
	}
	var covered apigen.RevisionDetail
	if err := client.Do(ctx, http.MethodGet, envBase+"/revisions/"+which, nil, &covered); err != nil {
		return nil, err
	}
	return sensitiveKeyIDs(covered.Keys), nil
}

// sensitiveKeyIDs is a snapshot's secret keys plus occurrences a declassification
// left sticky-secret. It is the server's disclosure unit at the latest revision;
// a historical revision can also count a key tightened since, which fails closed.
func sensitiveKeyIDs(keys []apigen.SnapshotKey) []string {
	var out []string
	for _, item := range keys {
		if item.Sensitive {
			out = append(out, string(item.KeyId))
		}
	}
	return out
}

// copyCellToClipboard accepts only plaintext explicitly disclosed by the server.
// Neither a platform failure nor a malformed response may fall back to printing.
func copyCellToClipboard(ctx context.Context, ios IO, cell apigen.ValueCell, write func(context.Context, string) error) error {
	if !cell.Set || !cell.Revealed || cell.Value == nil {
		return failf(ExitRefused, "the value was not revealed; nothing copied")
	}
	if err := write(ctx, *cell.Value); err != nil {
		// Platform subprocess errors are untrusted and could include plaintext.
		if errors.Is(err, errClipboardValueMayRemain) {
			return failf(ExitRefused, "native protected clipboard cleanup failed; the value may remain available to paste; nothing printed")
		}
		return failf(ExitRefused, "native protected clipboard write failed; nothing printed")
	}
	_, err := fmt.Fprintln(ios.Stderr, "Copied to the native clipboard with history-exclusion markers. Clipboard managers must honor these markers; the value remains available to paste until replaced.")
	return err
}

// findDraft is the caller's own pending draft for one key, nil when there is
// none. The draft rides the same disclosure rules as the pending list: its
// plaintext is present only for a config set, never for a secret. Naming a
// draft is a courtesy to `values get`, so a failed lookup warns and never
// fails the read (a key-narrowed read rule may not admit the list).
func findDraft(ctx context.Context, ios IO, client *Client, envBase, keyID string) *apigen.PendingDraft {
	var drafts apigen.PendingDraftList
	if err := client.Do(ctx, http.MethodGet, envBase+"/pending", nil, &drafts); err != nil {
		_, _ = fmt.Fprintf(ios.Stderr, "could not check for a pending draft: %v\n", err)
		return nil
	}
	for _, d := range drafts.Items {
		if d.KeyId == keyID {
			// Defense in depth on the server's rule: only a config draft's
			// value is ever shown, whatever the response says.
			if d.Classification != apigen.KeyClassificationConfig {
				d.Revealed, d.Value = false, nil
			}
			return &d
		}
	}
	return nil
}

// draftWord says what a draft would do, and that it is not published yet.
func draftWord(d apigen.PendingDraft) string {
	word := string(d.Operation)
	if d.Revealed && d.Value != nil {
		word += " " + *d.Value
	}
	return word + " [staged " + d.VersionId + ", not live]"
}

// draftMeta is draftWord without the value, for stderr beside a disclosure.
func draftMeta(d apigen.PendingDraft) string {
	return string(d.Operation) + " [staged " + d.VersionId + ", not live]"
}

// cellWithDraft is the `values get` JSON item: the cell, plus the caller's
// pending draft when one exists. Additive: without a draft it is the cell.
type cellWithDraft struct {
	apigen.ValueCell
	PendingDraft *apigen.PendingDraft `json:"pending_draft,omitzero"`
}

func cellTable(cell apigen.ValueCell, draft *apigen.PendingDraft) Table {
	t := valueTable(apigen.ValueList{Items: []apigen.ValueCell{cell}, Count: 1})
	t.JSON = struct {
		Items []cellWithDraft `json:"items"`
		Count int             `json:"count"`
	}{[]cellWithDraft{{cell, draft}}, 1}
	if draft != nil {
		t.Columns = append(slices.Clone(t.Columns), "DRAFT")
		t.Verbatim = append(t.Verbatim, "DRAFT") // carries a config draft's stored value
		t.Rows[0] = append(t.Rows[0], draftWord(*draft))
	}
	return t
}

func labelAll(ids []string, label func(string) string) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = label(id)
	}
	return strings.Join(out, ", ")
}

// declareTable names the environment each declared cell landed in. The API
// answers one cell per destination, in request order. The supplied value is
// shown only for a config key the scanner did not flag: a secret never prints,
// as in every other verb, and a flagged value is withheld like one (an empty
// cell, the CLI's one marker for an unshown value).
func declareTable(list apigen.ValueList, envs []string, label func(string) string, supplied string) Table {
	if len(list.Items) != len(envs) {
		return valueTable(list)
	}
	rows := make([][]string, 0, len(envs))
	flagged := map[string]bool{}
	if list.Findings != nil {
		for _, f := range *list.Findings {
			flagged[f.Locator] = true // surface-1 locator is the key id
		}
	}
	for i, c := range list.Items {
		shown := ""
		if c.Classification == apigen.KeyClassificationConfig && !flagged[c.KeyId] {
			shown = supplied
		}
		rows = append(rows, []string{label(envs[i]), c.Name, string(c.Classification), presenceWord(c.Set), shown, "live"})
	}
	return Table{Columns: []string{"ENVIRONMENT", "KEY", "CLASS", "PRESENCE", "VALUE", "STATE"}, KeepBackslashes: []string{"ENVIRONMENT"}, Rows: rows, JSON: list, Verbatim: []string{"VALUE"}}
}
