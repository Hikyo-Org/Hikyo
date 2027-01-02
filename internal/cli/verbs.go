package cli

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/clienttrust"
	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/disclose"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
)

// BinaryUpdater applies one selected release to the current executable.
type BinaryUpdater interface {
	Apply(context.Context, updatecheck.Status) error
	// CheckReplaceable refuses before any state is written when this process
	// could not replace the running executable.
	CheckReplaceable() error
}

// The v1 verb table this slice ships. The full taxonomy is closed by the
// api-cli-surface ADR; what is here is the machinery plus the verbs the first
// slice needs, and each remaining family lands with its own ticket against
// this same dispatcher.
//
// The CLI is a frozen surface from the first stable release: no verb or flag
// is removed or repurposed, `-o json` shapes are additive-only, exit-code
// meanings are stable. Golden snapshots in CI are what make that a check
// rather than a promise.

// IO is the run's streams and environment, injected so every verb is
// testable without touching the process.
type IO struct {
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	Env     Env
	Workdir string
	// ReadPassword reads a secret from the controlling terminal with echo
	// off. Injected for tests; nil means the real terminal.
	ReadPassword func(prompt string) (string, error)
	// TerminalSession is the command-scoped controlling terminal. Platform
	// code constructs it once; Run closes it on every return path.
	TerminalSession *disclose.TerminalSession
	// TerminalError preserves a failed platform construction until a command
	// actually needs the terminal; non-interactive commands remain usable.
	TerminalError error
	// StderrIsTerminal reports whether Stderr is a TTY. `run
	// --use-human-session` requires it (api-cli-surface ADR: "stderr-is-a-TTY
	// (an additional refusal, never the control)"). Nil means false.
	StderrIsTerminal func() bool
	// HostOS overrides runtime.GOOS where the host's graphical session is
	// judged (a chosen browser approval); tests inject it. Empty means the real one.
	HostOS string
	// OpenURL launches a browser without printing the opaque handoff state.
	// Nil uses the platform browser opener.
	OpenURL func(string) error
	// PrepareClipboard prepares a native protected clipboard destination before
	// disclosure. Nil uses the platform implementation; injected by tests.
	PrepareClipboard func() (func(context.Context, string) error, error)
	// Exec replaces the current process image with argv0 (unix syscall.Exec) or
	// spawns-waits-and-exits-with-the-child-code (windows). `hikyo run --` is the
	// only caller. Nil uses the real platform Exec (execRun, build-tagged). Tests
	// inject it to capture the child's argv/env without a real exec.
	Exec func(argv0 string, argv, env []string) error
	// Now is the clock the compose verbs read for snapshot expiry. Nil means
	// time.Now — there is deliberately no HIKYO_NOW env knob, because a clock a
	// hostile config file could set is the rollback surface the snapshot high-
	// water mark exists to bound.
	Now func() time.Time
	// Version is the linker-stamped Hikyo version used for update comparison.
	Version string
	// DefaultUpdateChannel is linker-stamped with the artifact's release track.
	// An empty value is fail-closed as off, matching a source build.
	DefaultUpdateChannel updatecheck.Channel
	// UpdateSource is injected by update tests. Nil uses Hikyo's pinned public
	// GitHub Releases source.
	UpdateSource updatecheck.Source
	// BinaryUpdater replaces the current executable after interactive consent.
	// Nil preserves notification-only behavior when no updater is configured.
	BinaryUpdater BinaryUpdater
}

// now returns the injected clock or the real one.
func (ios IO) now() time.Time {
	if ios.Now != nil {
		return ios.Now()
	}
	return time.Now()
}

// exec runs the injected Exec seam or the real platform exec.
func (ios IO) exec(argv0 string, argv, env []string) error {
	if ios.Exec != nil {
		return ios.Exec(argv0, argv, env)
	}
	return execRun(argv0, argv, env)
}

func (ios IO) terminalSession() (*disclose.TerminalSession, error) {
	if ios.TerminalSession != nil {
		return ios.TerminalSession, nil
	}
	return nil, cmp.Or(ios.TerminalError, errors.New("no controlling terminal"))
}

func (ios IO) prepareDisclosure(options disclose.Options) (*disclose.PreparedSink, error) {
	var session *disclose.TerminalSession
	if options.OutputFile == "" && !options.DangerouslyPrint {
		var err error
		session, err = ios.terminalSession()
		if err != nil {
			return nil, errors.Join(disclose.ErrNoDestination, err)
		}
	}
	return disclose.Prepare(options, session)
}

// Run dispatches one invocation and returns its exit code.
func Run(ctx context.Context, io IO, args []string) int {
	defer io.TerminalSession.Close()
	args, verbosity := ParseVerbosity(args)
	ctx = diagnostics.With(ctx, diagnostics.Level(ctx)+verbosity, io.Stderr)
	if len(args) == 0 {
		Usage(io.Stderr)
		return ExitUsage
	}
	if args[0] == "help" {
		args = append(slices.Clone(args[1:]), "--help")
	}
	verb, rest := args[0], args[1:]
	handler, ok := verbHandlers[verb]
	if !ok {
		if IsHelpFlag(verb) {
			Usage(io.Stdout)
			return ExitOK
		}
		fmt.Fprintf(io.Stderr, "hikyo: unknown command %q\n\n", verb)
		Usage(io.Stderr)
		return ExitUsage
	}
	if HelpRequested(rest) {
		// Every verb answers --help the same way, before any flag parsing,
		// network, or terminal: the matching slice of the frozen help.
		if Help(io.Stdout, CommandPath(args)) {
			return ExitOK
		}
	}
	diagnostics.Printf(ctx, 1, "starting %s", verb)
	defer diagnostics.Time(ctx, verb)()
	return Report(io.Stderr, handler(ctx, io, rest))
}

// verbHandlers is the single source of truth for the served verb set: Run
// dispatches on it and Verbs (exit.go) is derived from its keys, so a verb
// cannot exist here without main's dispatch gate admitting it.
var verbHandlers = map[string]func(context.Context, IO, []string) error{
	"audit":               runAudit,
	"login":               runLogin,
	"logout":              runLogout,
	"whoami":              runWhoami,
	"account":             runAccount,
	"context":             runContext,
	"config":              runConfig,
	"org":                 runOrg,
	"project":             runProject,
	"env":                 runEnv,
	"folder":              runFolder,
	"key":                 runKey,
	"values":              runValues,
	"revision":            runRevision,
	"pin":                 runPin,
	"approval":            runApproval,
	"rotate-token-key":    runRotateTokenKey,
	"rotate-scanning-key": runRotateScanningKey,
	"rotate-dek":          runRotateDEK,
	"rotate-master-key":   runRotateMasterKey,
	"rotate-root-key":     runRotateRootKey,
	"reencrypt":           runReencrypt,
	"instance-config":     runInstanceConfig,
	"doctor":              runDoctor,
	"access":              runAccess,
	"project-settings":    runProjectSettings,
	"sa":                  runServiceAccount,
	"scim":                runSCIM,
	"remote":              runRemote,
	"remote-credential":   runRemoteCredential,
	"remote-pairing":      runRemotePairing,
	"remote-invite":       runRemoteInvite,
	"import":              runImport,
	"definitions":         runDefinitions,
	"adapter":             runAdapter,
	"dynamic-provider":    runDynamicProvider,
	"lease":               runLease,
	"rotation":            runCredentialRotation,
	"incident":            runIncident,
	"ssh-ca":              runSSHCA,
	"ssh-profile":         runSSHProfile,
	"ssh-cert":            runSSHCert,
	"transit":             runTransit,
	"pki":                 runPKI,
	"cert":                runCert,
	"run":                 runRun,
	"dev":                 runDeveloper,
	"personal":            runPersonal,
	"compose":             runCompose,
	"file-target":         runFileTarget,
	"file-sync":           runFileSync,
	"update":              runUpdate,
	"scan":                runScan,
}

// Usage is the frozen help text. Its exact bytes are a committed golden
// snapshot: help output is part of the CLI's stable surface, and a diff to it
// is reviewed like a spec change.
func Usage(w io.Writer) {
	fmt.Fprint(w, usageText)
	fmt.Fprintln(w)
	fmt.Fprint(w, verbosityHelp)
}

// usageText is the frozen help text Usage prints and Help slices per command
// path (help.go). Its layout is the contract the slicer parses: a section is
// an unindented line ending in a colon (an optional note may follow the
// colon), an entry is a line indented two spaces and starting with "hikyo",
// its continuation lines are indented deeper, and anything else indented two
// spaces is prose attached to the enclosing section.
const usageText = `hikyo - environment and secret management

authentication:
  hikyo login <instance-url> [--device] [--provider KIND:SLUG] [--name REF] [--tls-mode pq-ca|spki|system-ca] [--ca-file PEM] [--tls-profile strict|compat]
      [--trust-file PATH]
  hikyo login <instance-url> --local --as USER|EMAIL [--name REF] [--socket PATH] [--tls-mode pq-ca|spki|system-ca] [--ca-file PEM]
      [--tls-profile strict|compat] [--trust-file PATH]
                                                 terminal-native local login
      Asks for an authenticator code when enrolled; passkeys need browser or --device.
  hikyo logout [--instance REF]                    revoke the stored session
  hikyo whoami [--instance REF] [-o table|json]    describe the stored session

accounts:
  hikyo account establish-credential --instance <url|ref> [--as USER|EMAIL] [--socket PATH] [--trust-file PATH]
  hikyo account password set|change
      aliases: set the first password or replace an existing one
  hikyo account factor enrol-totp [--output-file PATH | --dangerously-print]
  hikyo account factor confirm-totp
  hikyo account factor step-up
  hikyo account passkey enrol|list|remove          browser-only; refused on the terminal
  hikyo account recovery-codes regenerate [--output-file PATH | --dangerously-print]
  hikyo account recovery begin --instance <url|ref> --as USER|EMAIL [--socket PATH] [--trust-file PATH]
      [--output-file PATH | --dangerously-print]
  hikyo account reset-credential <principal> [--output-file PATH | --dangerously-print]

contexts:
  hikyo context create <name> --instance <url|ref> [--org O] [--project P] [--env E]
      [--socket PATH] [--tls-mode pq-ca|spki|system-ca] [--ca-file PEM] [--tls-profile strict|compat] [--trust-file PATH]
                                                 authenticated local transport or provisioned trust
  hikyo context list [-o table|json]
  hikyo context show <name> [-o table|json]
  hikyo context delete <name>
  hikyo context delete --instance <ref>            forget a trust-store entry
  hikyo context export-trust <name>                print the trust bundle for --trust-file
  hikyo config get <key> [--instance REF]
  hikyo config set <key> <value> [--instance REF]
      the one key is reauth.method: auto (default) asks for an authenticator code first and
      opens the browser when a passkey is required or no code is possible; browser opens the
      browser for every reauthentication window that has a browser handoff. A purpose with no
      handoff is refused, and account-security proofs (for example access registration set|delete)
      still ask for a code.

  New HTTPS interactive trust requires --tls-mode pq-ca (with --ca-file), spki or system-ca.
  Existing stored or provisioned trust does not require the flag.
  A new HTTPS origin is strict (TLS 1.3, X25519MLKEM768) unless --tls-profile compat selects the downgrade.
  Another entry for an established origin keeps its profile; a provisioned bundle keeps what it states.
  Strict refuses an SPKI pin on a classical key; pin an ML-DSA-65 leaf or use pq-ca.
  Any command that reauthenticates accepts --approve-in-browser to use the browser approval for the
  reauthentication windows of that one invocation.

managed configuration:
  hikyo instance-config status [-o table|json]
  hikyo instance-config adopt [--yes]
                                                 preview or adopt effective settings
  hikyo instance-config apply --revision N --expected-generation N
      [--idempotency-key KEY] [--confirm-restored-credentials]
  hikyo instance-config cancel [--job ID]        cancel an apply still being prepared
  hikyo instance-config test-email --revision N --expected-generation N --to ADDRESS

diagnostics:
  hikyo audit query (--instance-scope | --org O [--project P [--env E]]) [-o table|json]
      [--limit N] [--after-seq N --to-seq N] [--newest-first]
      Filters: --from/--to RFC3339, --actor ID, --actor-name GLOB,
      --operation GLOB, --outcome VALUE (repeatable), --object-type GLOB,
      --object-id GLOB, --correlation-id ID, --key ID|NAME. Login failures are instance events.
  hikyo audit export (--instance-scope | --org O [--project P [--env E]])
      emits JSONL to stdout; instance collection requires a human session
      Filters: --from/--to RFC3339, --actor ID, --actor-name GLOB,
      --operation GLOB, --outcome VALUE (repeatable), --object-type GLOB,
      --object-id GLOB, --correlation-id ID, --key ID|NAME. Login failures are instance events.
  hikyo doctor [--instance REF] [-o table|json] [--evidence]
                                                 report health or JSON collection evidence
  hikyo update channel stable|nightly|off           choose local release track
  hikyo update check                                check the selected release track now
      Releases rest on classical signatures only unless HIKYO_RELEASE_TRUST=strict
      or a PQ root is pinned. Confirm a PQ root fingerprint or the SHA-256 of a
      release-manifest.json in person, by voice, on print or over a
      PQ-authenticated channel; online channels alone do not authenticate it.

hierarchy:
  hikyo org list [--origin manual|registration] [-o table|json]
  hikyo org show <org> [-o table|json]
  hikyo org create --name <name>
  hikyo org rename <org> --name <new-name>
  hikyo org delete <org>
  hikyo org retention get|set --org <org> [--max-age 2160h --last-revisions 10 | --unlimited] [-o table|json]
  hikyo project list|show|create|rename|delete      --org selects the organisation
      [-o table|json]
  hikyo project create --name <name>
  hikyo project rename <project> --name <new-name>
  hikyo project delete <project> --confirm <project-name>   irreversible
  hikyo project retention get|set --org <org> --project <project> [--max-age 720h --last-revisions 10 | --inherit]
      [-o table|json]
  hikyo project capacity get|set --org <org> --project <project> [--max-keys <n> | --inherit] [-o table|json]
  hikyo env list|show|create|rename|reorder|delete   --org/--project select the project
      [-o table|json]
  hikyo env param list --env <env> [-o table|json]
  hikyo env param add --env <env> --name <NAME> --pattern <RE2> [-o table|json]
  hikyo env param delete --env <env> --name <NAME> [-o table|json]
  hikyo env create --name <name> [--clone-from <env>]   clone copies that env's values
  hikyo env rename <env> --name <new-name>
  hikyo env delete <env> [--confirm <env-name>]   its name, unless it is known to be empty
      env create, rename and delete take [--confirm-widening <principal>]...:
      the principals the change gives access through their access rules
  hikyo env reorder <env,env,...>                     the whole ordered set, once each
  hikyo folder list|show|create|rename|delete       --org/--project select the project
      [-o table|json]
  hikyo folder create --path <path>
  hikyo folder rename <folder> --path <new-path>
  hikyo key list|show|create|rename|declare|reclassify|update|set-group|delete [-o table|json]
  hikyo key create --name <NAME> --classification secret|config --declaration <json>
      [--required-in all|none|<ids>] [--forbidden-in all|none|<ids>] [--group G]
      [--personal-required-in none|<ids>]
      [--folder P] [--description D] [--deprecated] [--deprecation-note N]
  hikyo key update <key> [--folder P] [--description D] [--deprecated] [--deprecation-note N]
      [--confirm-widening <principal>]...
  hikyo key declare <key> --declaration <json> [--required-in all|none|<ids>]
      [--forbidden-in all|none|<ids>] [--personal-required-in none|<ids>]
  hikyo key reclassify <key> --classification secret|config    the ceremony, never update
  hikyo key group list|show|create|rename|delete [-o table|json]
  hikyo key group create --name <name>
  hikyo key group rename <group> --name <new-name>

  key create, rename, declare and update, and key group create and rename,
  take --acknowledge <token,token>: the secret-scanning override tokens a
  prior refusal printed, once you have reviewed them.

values:                                            --env selects the environment
  hikyo values list [--reveal] [--output-file PATH | --dangerously-print] [-o table|json]
  hikyo values get <KEY> [--reveal] [--output-file PATH | --dangerously-print | --clipboard]
                                                 also shows your pending draft, if any
  hikyo values set <KEY> (--stdin | --value-file PATH)   stages; publish commits
  hikyo values set <KEY> --clear                    stages a clear to absent
  hikyo values set <KEY> ... --acknowledge <token,token>   keep-as-config tokens from a prior scanning warning
  hikyo values declare <KEY> --envs <env,env> (--stdin | --value-file PATH)   writes live, not staged
  hikyo values diff --left <env> --right <env> [--reveal] [--output-file PATH | --dangerously-print]
  hikyo values copy --from <env> --to <env,env> --keys <KEY,KEY> [--confirm-protected]   writes live
  hikyo values import --file <values-file> [--manifest <run-manifest.json>]
      [--overwrite KEY,KEY]                       strict: undeclared keys are refused
      [-o table|json]
  hikyo values import --from-dotenv <.env>          publish a plaintext .env live (strict path)
      [--overwrite KEY,KEY]
      [-o table|json]
  hikyo values pending [--all]                      keys holding a draft and the ids to publish (--all and -o json: every key)
  hikyo values discard --versions <id,id>           drop your own drafts before they publish
  hikyo values publish --versions <id,id>           selective; closes over key groups
      [--preview-token T] [--confirm-protected <env,env>]
                                                 restore preview token; protected envs reviewed by automation
  hikyo values export [--format table|json|dotenv] [--revision N] [--reveal]
      [--param NAME=value ...]                    public parameters, never secrets
      [--output-file PATH | --dangerously-print]

import:                                            authors artifacts, then stops
  hikyo import --from <k8s|sops|vault|infisical> --project <p> --environment <e>
      --file <path> [--env <slug>] [--out-dir <dir>]
      [--context <name>] [--instance <ref>] [--org <org>] [--auth human]
  hikyo import --from k8s --live --namespace <ns> [--name <secret>] [--kube-context <ctx>]
      --project <p> --environment <e> [--out-dir <dir>]
  hikyo import --from vault --live --mount <mount> [--path <prefix>] [--kv-version <1|2>]
      --project <p> --environment <e> [--out-dir <dir>]
  hikyo import --mapping <mapping.json> [--file <path>] [--out-dir <dir>]
      file-mode mappings require --file; live mappings reuse recorded selectors

  phase 1 emits a definitions bundle, a per-environment values file, mapping.json
  and run-manifest.json. Review the bundle, apply it, then run
  hikyo values import --manifest run-manifest.json, which refuses any key whose
  state moved since you reviewed it. --env names the SOURCE slice inside an
  export; --environment names the target. Nothing is renamed invisibly and
  nothing already set is overwritten without naming it.

definitions:                                       reviewable Git-managed catalogue flow
  hikyo definitions scaffold --from <.env> [--output-file PATH]
                                                    offline: an additive bundle, every key secret + TODO
  hikyo definitions export [--portable] [--output-file PATH] [--project P]
  hikyo definitions check --file PATH [-o table|json]
      exits 0 when equal, 1 when different, 2 on error
  hikyo definitions plan --file PATH [-o table|json]
  hikyo definitions apply --plan ID [--file PATH] [--allow-delete] [--confirm-widening <principal>]...
      [--commit C] [--ref R] [--actor A] [-o table|json]

secret scanning:                                   local only: nothing is sent to any server
  hikyo scan [PATH...] [-o table|json|sarif]        files and directories (default: .)
  hikyo scan --staged|--unstaged|--history          the index, the working tree, every commit
  hikyo scan --range A..B                           the commits of an explicit range
      [--config FILE] [--suppressions FILE] [--exclude-path GLOB]... [--exclude-rule ID]...
      [--timeout 10m]
      exits 0 clean, 1 findings, 2 usage or config, 4 refused or failed (a git mode outside a repository), 6 git missing or older than 2.45

  the ruleset is the server's value-entry ruleset. Output never carries the
  matched text; a finding is path:line, rule and fingerprint. Suppress one
  reviewed finding by fingerprint in .hikyo-scan.toml, or inline with
  "hikyo-scan:ignore <rule-id>" on that line. A budget exceeded refuses (4).

revisions:                                         --env selects the environment
  hikyo revision list [--limit N] [--before N]      lineage only, never values; one page per call
      [-o table|json]
  hikyo revision show [<N>|latest]                  carries the change token
      [-o table|json]
  hikyo revision rollback <N> [--key KEY]           stage a restore as ordinary drafts
      [-o table|json]
  hikyo pin create --workload ID --revision N       create, re-pin, or renew
      [--expires-at RFC3339] [--override-schema]    default expiry 180 days; override pins past a schema failure
      [-o table|json]
  hikyo pin list                                    show pins and expired status
      [-o table|json]
  hikyo pin release <workload-principal>            release a durable pin
      [-o table|json]
  hikyo approval policy list                        list change-approval policies
      [-o table|json]
  hikyo approval policy create --min-approvals N    bind an approval policy to a project or env
      [--covers ENV] [--ttl SECONDS] [--allow-self-approval] [--disabled]
      [--approver principal:<id>|group:<groupId>:<bindingId>]... [--bypasser <id>]...
      [-o table|json]
  hikyo approval policy update <policy>             replace an approval policy's fields and members
      (same flags as create)
      [-o table|json]
  hikyo approval policy delete <policy>             delete an approval policy
      [-o table|json]
  hikyo approval request list                       the environment's change-approval requests
      [-o table|json]
  hikyo approval request approve <request>          approve a change-approval request
      [-o table|json]
  hikyo approval request reject <request>           reject a change-approval request
      [-o table|json]
  hikyo approval request merge <request>            merge an approved request via the publish path
      [-o table|json]
  hikyo approval request bypass <request> --reason R emergency-bypass a request's quorum [-o table|json]
  hikyo rotate-token-key --yes                      new token key; one full fetch, no restart wave
      [-o table|json]
  hikyo rotate-scanning-key --yes                   new scanning key; every dismissal is dropped
      [-o table|json]
  hikyo rotate-dek --instance-scope --yes           new instance DEK version (old stays readable)
      [-o table|json]
  hikyo rotate-dek --org O --project P --yes         new project DEK version; follow with reencrypt
      [-o table|json]
  hikyo rotate-master-key --yes                     new master; re-wrap every tier-3 key
      [-o table|json]
  hikyo rotate-root-key --prepare|--verify|--finalize --yes  crash-safe root rotation, one phase per run
      [-o table|json]
  hikyo reencrypt --org O --project P                complete a project rotate-dek; --instance-scope for instance
      [-o table|json]
    --instance <ref> selects the server; --instance-scope selects its DEK, never --env.

adapters:
  hikyo adapter create --provider forgejo|github-actions|vault-kv --origin <https-origin> --env E --kind repository|organization|environment
      --owner <owner> [--repo <repo>] [--destination-environment <name>]
      (vault-kv: --origin https://vault:8200[/<namespace>] --mount <kv-v2-mount> --path <prefix>)
      [--visibility all|private|selected] [--selected-repository-ids <id,...>]
      --prefix <prefix> --keys <id,...> [--names <NAME,...>]
      [--include <glob,...>] [--exclude <glob,...>] [--classification secret|config]
      [--stdin | --value-file PATH] [--create-environment]
  hikyo adapter create --provider gitlab --origin <https-origin> --env E --kind project|group
      --owner <namespace-or-group-path> [--repo <project>] [--scope <environment-scope>]
      (project targets require --repo; group targets refuse it)
      [--protected] [--hidden] [--expand-variables]
      [--spki-pin <base64-sha256>] [--ca-bundle-file PATH] [--allow-personal-token]
      [--prefix <prefix>] --keys <id,...> [--names <NAME,...>] [--stdin | --value-file PATH]
  hikyo adapter create --provider aws-secrets-manager --origin https://secretsmanager.<region>.amazonaws.com
      --env E --kind json-object|per-key --owner <account-id> [--secret <name-or-path/>] [--kms-key <key>]
      [--aws-auth ambient|assume-role|web-identity] [--aws-role-arn <arn>] [--aws-external-id <id>]
      [--aws-session-seconds 900-3600] [--aws-region <region>]
      [--aws-sts-origin <https-origin>] [--prefix <prefix>] --keys <id,...> [--names <NAME,...>] [--stdin | --value-file PATH]
  hikyo adapter create --provider cloudflare --env E --kind workers-script --account <id> --script <name>
  hikyo adapter create --provider cloudflare --env E --kind pages-project --account <id> --pages-project <name>
      --destination-environment preview|production
      (both forms: every write is secret_text; one scoped API token)
      [--prefix <prefix>] --keys <id,...> [--names <NAME,...>]
      [--include <glob,...>] [--exclude <glob,...>] [--classification secret|config]
      [--stdin | --value-file PATH]
  hikyo adapter list [-o table|json]
  hikyo adapter show <adapter> [-o table|json]
  hikyo adapter update <adapter> --origin <https-origin> [--stdin | --value-file PATH]
      [--aws-auth ambient|assume-role|web-identity] [--aws-role-arn <arn>]
      [--aws-external-id <id>] [--aws-session-seconds 900-3600]
      [--aws-region <region>] [--aws-sts-origin <https-origin>]
  hikyo adapter update <adapter> --move <move-id> | --cancel-move
                                                   resume or cancel an attention-required origin move
  hikyo adapter update <adapter> --target <target> --env E --kind <kind>
      --owner <owner> [--repo <repo>] [--destination-environment <name>]
      [--visibility all|private|selected] [--selected-repository-ids <id,...>]
      [--secret <name-or-path/>] [--kms-key <key>]
      [--scope <environment-scope>] [--protected=true|false] [--hidden=true|false] [--expand-variables=true|false]
      --prefix <prefix> --keys <id,...> [--names <NAME,...>]
      [--include <glob,...>] [--exclude <glob,...>] [--classification secret|config]
  hikyo adapter delete <adapter> [--keep-remote]
  hikyo adapter credential set --adapter <adapter> [--stdin | --value-file PATH] [--move <move-id>]
      [--aws-auth ambient|assume-role|web-identity] [--aws-role-arn <arn>]
      [--aws-external-id <id>] [--aws-session-seconds 900-3600]
      [--aws-region <region>] [--aws-sts-origin <https-origin>]
  hikyo adapter credential revoke --adapter <adapter> [--abandon-cleanup]
  hikyo adapter target add --adapter <adapter> --env E --kind <kind> --owner <owner>
      [--repo <repo>] [--destination-environment <name>]
      [--visibility all|private|selected] [--selected-repository-ids <id,...>]
      [--secret <name-or-path/>] [--kms-key <key>]
      [--scope <environment-scope>] [--protected=true|false] [--hidden=true|false] [--expand-variables=true|false]
      [--prefix <prefix>] --keys <id,...> [--names <NAME,...>]
      [--include <glob,...>] [--exclude <glob,...>] [--classification secret|config]
      [--create-environment]
      [--mount <mount>] [--path <prefix>] [-o table|json]
  hikyo adapter target list --adapter <adapter> [-o table|json]
  hikyo adapter target show <target> [--format detail|workflow] [-o table|json]
  hikyo adapter target pause <target>                stop pushes; ledger and remote names kept
      [-o table|json]
  hikyo adapter target resume <target>               queue one catch-up converge
      [-o table|json]
  hikyo adapter target remove <target> [--keep-remote] [-o table|json]
  hikyo adapter adopt --target <target> [--artifact <id>] <NAME>...
  hikyo adapter plan|sync|test --target <target> [-o table|json]     sync is the idempotent resync
  hikyo adapter webhook keygen --dir DIR             make the keys of an encrypted-webhook receiver
  hikyo adapter webhook sender-keygen --dir DIR [--with-ed25519]
                                                 make the signing keys of this instance
  hikyo adapter webhook psk-keygen --dir DIR         make the pre-shared key of a protocol 3 target
  hikyo adapter webhook pubkey --pem FILE            print the public key and key ids of a signing key
  hikyo adapter webhook fingerprint --protocol 2|3 --origin <https-origin> --recipient <recipient_key>
      --ack-key <ack_key> --ack-key-mldsa65 <ack_key_mldsa65> [--generation N]
                                                 print the fingerprint the instance admin confirms
  hikyo file-target list [-o table|json]
  hikyo file-target create --env E --name <name> --sa <service-account> [--keys <id,...>]
      [--names <name,...>] [--include <glob,...>] [--exclude <glob,...>] [--classification secret|config]
                                                 bind a workload account to a pull-class file target
  hikyo file-target show <target> [-o table|json]
  hikyo file-target update <target> --expected-generation N [--keys ...] [--names ...]
      [--include ...] [--exclude ...] [--classification ...]
  hikyo file-target delete <target>                refused while the account has a live credential

  key selection (--names, --include, --exclude, --classification) resolves to
  explicit key ids when the target is saved; keys created later are not added.
  --create-environment is consent to create a missing GitHub environment and
  needs Administration:write on the credential.

  adapter credentials are read with terminal echo disabled, from stdin, or
  from --value-file. There is no credential-value argv flag.

  aws-secrets-manager is one-way and never reads a value back: json-object
  writes one secret holding a JSON object, per-key one secret per key.
  Static authentication requires the complete one-line JSON access descriptor
  (mode, access_key_id, secret_access_key, optional session_token and region)
  via the no-echo prompt, --stdin, or --value-file, without --aws-* flags.
  --aws-auth assembles only ambient, assume-role or web-identity descriptors.
  These modes use this server's AWS identity and need the production operator's
  HIKYO_ADAPTER_AWS_WORKLOAD_IDENTITY=allow. web-identity also needs the
  server to run with AWS_WEB_IDENTITY_TOKEN_FILE set. --aws-* flags also
  apply to adapter update --origin and adapter credential set.

dynamic secrets:
  hikyo dynamic-provider create --provider postgres --origin <postgres://user@host:port/db>
      --grant-role <role> [--tls-mode verify-full] [--stdin | --value-file PATH]
  hikyo dynamic-provider list [-o table|json]
  hikyo dynamic-provider show <provider> [-o table|json]
  hikyo dynamic-provider credential set --provider <provider> [--stdin | --value-file PATH]
  hikyo dynamic-provider credential revoke --provider <provider> [--abandon-cleanup]
  hikyo dynamic-provider delete <provider> [--revoke-all]
  hikyo lease mint --provider <provider> --env E --ttl <duration>
      [--output-file PATH | --dangerously-print]
  hikyo lease list --env E [-o table|json]
  hikyo lease show <lease> --env E [-o table|json]
  hikyo lease renew <lease> --env E [--ttl <duration>]
  hikyo lease revoke <lease> --env E
  hikyo lease settle <lease> --env E

  the minted credential is shown exactly once, through the print triad (a
  controlling terminal, --output-file, or --dangerously-print); the admin
  provider credential is read like an adapter credential, never on argv.

scheduled credential rotation:
  hikyo rotation create --provider <provider> --key <password-key> --username-key <key>
      --interval <duration> --revocation-delay <duration> --env E
  hikyo rotation list --env E [--include-disabled] [-o table|json]
  hikyo rotation show <rotation> --env E [-o table|json]
  hikyo rotation pause <rotation> --env E [--expected-generation N]
  hikyo rotation resume <rotation> --env E [--expected-generation N]
  hikyo rotation release-hold <rotation> --env E [--expected-generation N]
  hikyo rotation delete <rotation> --env E [--expected-generation N] [--abandon]
  hikyo rotation run-now <rotation> --env E --confirm-destructive
      [--expected-generation N] [--skip-overlap]
  hikyo rotation runs <rotation> --env E [--limit N] [--after RUN] [-o table|json]

  a signed-in person holding edit, publish and reveal on both keys records the
  schedule and is kept as its authority. create, resume and run-now run the
  publish ceremony over both keys (an unattended publish can never run one
  itself); a protected environment or one under an approval policy is refused.
  run-now requests a run outside the schedule: the executor starts it with the
  same checks and authority as a scheduled run and prints its id; runs lists a
  rotation's runs, newest first, with phase and failure code only (no
  password or provider detail). run-now always needs --confirm-destructive, and
  --skip-overlap revokes the superseded credential right after the publish,
  so a consumer still on it loses access; the revoke records how many adapter
  (sync) targets had not converged to the new revision (NOT CONVERGED
  TARGETS), not counting machines that read the keys directly. delete
  refuses while a run is in flight; --abandon, for a signed-in person only,
  closes the unsettled runs instead and revokes nothing. Durations take h,
  m, s or d, e.g. 90d. Interval 1h to 90d and revocation delay 5m to 7d, the
  delay shorter than the interval. pause and delete do not revoke the
  credential already delivered; it stays valid
  until the CREDENTIAL EXPIRES time they print. delete keeps the rotation as
  history (list --include-disabled); no credential is stored. A restore holds
  every rotation it brings back: a held rotation starts no run and cannot be
  resumed or run now until release-hold (a person's act with resume's access
  and publish ceremony), and show, list and runs say so, with the time the
  delivered credential lapses. A held rotation also refuses delete and
  delete --abandon: release it first. release-hold changes nothing else; it
  never drops a superseded role, but it does let the executor drop lingering
  unpublished candidate roles; check hikyo rotation runs first.

incident containment:
  hikyo incident open --scope account --account <principal> [-o table|json]
  hikyo incident open --scope org --org O [-o table|json]
  hikyo incident open --scope project --org O --project P [-o table|json]
  hikyo incident open --scope adapter --org O --project P --adapter A [-o table|json]
  hikyo incident list (--org O | --instance-wide) [-o table|json]
  hikyo incident show <incident> [-o table|json]
  hikyo incident items <incident> [--open] [--limit N] [--after ITEM] [-o table|json]
  hikyo incident resume <incident> [--yes] [-o table|json]
  hikyo incident release <incident> <principal> [--yes] [-o table|json]
  hikyo incident attest <incident> <item> [-o table|json]
  hikyo incident close <incident> [--with-residuals] [-o table|json]

  open enumerates what the scope leaves behind, as items, and ends nothing.
  Except for an adapter incident, it holds new grants, access rules,
  credentials and some settings there until the incident closes, unless an
  incident responder makes them. The account an incident was opened on is held
  even if it is a responder. Opening a scope that already has an open incident
  adds only the missing objects. resume does the work: it lists the open items
  and stops unless you confirm them with --yes, then asks for your TOTP code
  (or password if you have no factor), runs each item through its owner
  function once and cannot be undone. It is refused, spending nothing, if the
  open items changed since the listing, or if the server lists the scope again
  and finds a credential, invitation or lease to revoke that the incident does
  not list yet. items shows a refused item (its owner said no) apart from one
  that is not yet run, and a rotation's own state as the server read it just
  now. attest records your statement that an open item was dealt with outside
  this system; it is not a confirmation. release lifts one contained account
  the incident holds: without --yes it only says what it would do, then it asks
  for your TOTP code (or password); an account with a password needs a
  credential established while this incident holds it, and every linked
  identity needs an attested item (an account with neither is not released). It
  restores no session, grant or delegation. close first lists the scope again.
  If it finds a credential, invitation or lease that the incident does not list
  yet, a replacement whose maker is no longer a trusted responder, or a source
  too long to list that the incident does not name yet, it adds that and the
  incident stays open: check what was added and close again. In an organisation
  incident it leaves out linked identities. close needs --with-residuals while
  items are open, and is refused (with or without it) while the incident still
  holds a contained account: release it first, or, when another open incident
  also recorded that account as contained, close hands it to that incident and
  succeeds. Requires credential-reset at the incident's organisation, or at the
  instance for one that spans several organisations or none, and a session that
  passed multi-factor sign-in: a weaker session sees the same answer as for an
  incident that does not exist, so step up first (account factor step-up) and
  retry. Human session only.

ssh certificates:
  hikyo ssh-ca create <name> --env E [--algorithm rsa-3072|ed25519|ecdsa-p256]
      [--stdin | --key-file PATH]
  hikyo ssh-ca list|show <ca> --env E [-o table|json]
  hikyo ssh-ca delete <ca> --env E
  hikyo ssh-ca rotate <ca> --env E [--overlap DURATION] [--algorithm A]
      [--stdin | --key-file PATH]
  hikyo ssh-ca retire-key <ca> --key <key> --env E
  hikyo ssh-ca trusted-keys <ca> --env E
  hikyo ssh-ca krl <ca> --env E --output-file PATH
  hikyo ssh-profile create <name> --env E --ca <ca> --principal P...
      --key-algorithm A... --default-ttl D --max-ttl D [--requester ID...]
      [--source-address CIDR...] [--extension X... | --no-extensions]
      [--force-command CMD] [--disabled]
  hikyo ssh-profile update <profile> --env E [any create flag]
  hikyo ssh-profile list|show <profile> --env E [-o table|json]
  hikyo ssh-profile delete <profile> --env E [--revoke-issued]
  hikyo ssh-cert issue --profile <profile> --env E [--principal P...] [--ttl D]
      [--public-key-file PATH | --key-algorithm A --output-file PATH |
       --key-algorithm A --dangerously-print] [--cert-file PATH]
      [--source-address CIDR...] [--extension X... | --no-extensions]
  hikyo ssh-cert list|show <cert> --env E [-o table|json]
  hikyo ssh-cert revoke <cert> --env E

  a CA private key is read from stdin or a file, never argv, and never
  returned; a generated user key is shown exactly once through the print
  triad. Hosts trust "ssh-ca trusted-keys" (TrustedUserCAKeys) and refuse
  "ssh-ca krl" (RevokedKeys); refresh both on a timer.

transit (managed keys; key material never leaves custody):
  hikyo transit key create <name> --env E --algorithm xchacha20-poly1305|ed25519|mldsa65|hmac-sha256
      [--custody software] [--allow op,op] [--rotation-period 720h]
      [--caller principal=op,op]...
  hikyo transit key list --env E [-o table|json]
  hikyo transit key show <name> --env E [-o table|json]
  hikyo transit key configure <name> --env E [--min-encrypt-version N]
      [--min-decrypt-version N] [--rotation-period D|0] [--caller p=op,op]... [--clear-callers]
  hikyo transit key rotate|trim <name> --env E
  hikyo transit key disable|enable|retire|compromise|cancel-deletion <name> --env E
  hikyo transit key schedule-deletion <name> --env E [--delay 168h]
  hikyo transit encrypt <key> --env E (--stdin | --input-file PATH)
      [--aad-file PATH] [--key-version N]
  hikyo transit sign|hmac <key> --env E (--stdin | --input-file PATH) [--key-version N]
  hikyo transit decrypt <key> --env E (--stdin | --input-file PATH) [--aad-file PATH]
      [--output-file PATH | --dangerously-print]
  hikyo transit rewrap <key> --env E (--stdin | --input-file PATH) [--aad-file PATH]
  hikyo transit datakey <key> --env E [--bits 256] [--aad-file PATH]
      [--plaintext [--output-file PATH | --dangerously-print]]
  hikyo transit verify <key> --env E --signature S (--stdin | --input-file PATH)
  hikyo transit hmac-verify <key> --env E --mac M (--stdin | --input-file PATH)

  inputs come from stdin or a file, never argv. Decrypted plaintext and a
  plaintext data key are shown exactly once, through the print triad.

private PKI:
  hikyo pki issuer list [-o table|json]
  hikyo pki issuer show <issuer> [-o table|json]
  hikyo pki issuer create-root <issuer> --common-name CN [--organization O]
      [--key-algorithm ALG] [--ttl <duration>] [--crl-url URL]
  hikyo pki issuer create-intermediate <issuer> --common-name CN [--parent <issuer>]
      [--organization O] [--key-algorithm ALG] [--ttl <duration>] [--crl-url URL] [--csr-out PATH]
  hikyo pki issuer import <issuer> (--key-file PATH | --key-stdin) --cert-file PATH
      [--chain-file PATH] [--crl-url URL]
  hikyo pki issuer install <issuer> --cert-file PATH --chain-file PATH
  hikyo pki issuer rotate <issuer> [--key-algorithm ALG] [--ttl <duration>] [--csr-out PATH]
      [--key-file PATH | --key-stdin] [--cert-file PATH] [--chain-file PATH]
  hikyo pki issuer retire <issuer> --version N
  hikyo pki issuer revoke <issuer> --version N
  hikyo pki issuer release-hold <issuer>
  hikyo pki issuer crl <issuer> --version N [--publish]
  hikyo pki profile list [-o table|json]
  hikyo pki profile show <profile> [-o table|json]
  hikyo pki profile create <profile> --policy-file PATH
  hikyo pki profile update <profile> --policy-file PATH [--row-version N]
  hikyo pki profile delete <profile>
  hikyo pki profile bind <profile> --org O --project P [--env E]
  hikyo pki profile unbind <profile> <binding>
  hikyo cert profiles --env E [-o table|json]
  hikyo cert list --env E [-o table|json]
  hikyo cert show <certificate> --env E [--pem] [--cert-out PATH]
  hikyo cert issue --env E --profile <profile> (--csr-file PATH | --generate-key [--key-algorithm ALG])
      [--dns NAME]... [--ip ADDR]... [--uri URI]... [--common-name CN] [--ttl <duration>]
      [--issuer <issuer>] [--cert-out PATH] [--output-file PATH | --dangerously-print]
  hikyo cert renew <certificate> --env E [--cert-out PATH]
  hikyo cert revoke <certificate> --env E [--reason REASON]
  hikyo cert crl <certificate> --env E

  a CA private key never leaves the server and is read only from --key-file
  or --key-stdin, never argv. A generated certificate key is shown exactly
  once, through the print triad; a CSR issuance never sends a private key.
  human sessions use --csr-file, or the web UI for generated keys and its mint
  ceremony. CLI --generate-key requires an authorized machine credential.
  profile updates may only narrow the policy; widen by creating a profile.

delivery:                                          machine credential only
  hikyo run [--config-only] [--allow-override KEY,KEY] [--project-directory DIR]
      [--token-file PATH] -- <command> [args...]   fetch, merge, exec
  hikyo run --use-human-session -- <command>        the locked #18 exception: TTY,
      confirmation, and a live disclosure window required (secrets)

compose:                                           machine credential only
  hikyo compose render [--project-directory DIR] [--config-only] [--token-file PATH]
  hikyo compose sync [--project-directory DIR] [--token-file PATH]
  hikyo compose doctor [--project-directory DIR] [-o table|json] [--token-file PATH]

file sync:
  hikyo file-sync render --config FILE [--token-file PATH]
                                                 machine credential only; pull bound target, publish one generation
  hikyo file-sync doctor --config FILE [-o table|json]
                                                 local checks only, no network or credential

  the config file is client-local and names the destination directory; the
  server never learns it. render is one-shot or poll-until-current (refresh.mode),
  never a resident watcher: run it from a timer for continuous refresh.

  run and compose accept a machine credential (--token-file or HIKYO_TOKEN); only
  run may instead use the stored human session, under --use-human-session and its
  three gates. render and compose have no human path. run execs the command after '--' with
  the fetched values merged in (fetched wins; a differing collision is refused
  unless named in --allow-override). exit 127 is command-not-found, 126 is
  command-not-executable - the child's own convention, not hikyo's.

instance configuration:
  hikyo instance-config provider create --kind saml --name <name> --entity-id <entityID> \
      (--metadata-file <xml> | --metadata-url <url>) [--display-name NAME]
      [--assurance-context URI]... [--confirm-fingerprint FP]... [--confirm-endpoint URL]...
      [--allow-email-nameid] [--force-sign-requests]
      [-o table|json]
  hikyo instance-config provider list|show|update|disable|remove
      [-o table|json]                             list, show and remove only
  hikyo instance-config provider update <name> [--kind oidc|saml] [--display-name NAME]
      [--assurance-context URI]... | [--clear-assurance-policy]
      [--allow-email-nameid=BOOL] [--force-sign-requests=BOOL] [--enabled=BOOL]
      [--lifecycle-profile clerk|none] [--lifecycle-secret-file <path>] [--client-secret-file <path>]
      (OIDC takes --display-name, --enabled and the lifecycle flags; secrets come from a file or a prompt)
  hikyo instance-config provider disable <name> [--kind oidc|saml]
  hikyo instance-config provider refresh-metadata <name> [--metadata-file <xml>]
      [--confirm-fingerprint FP]... [--confirm-endpoint URL]...
  hikyo instance-config oauth2-provider create --slug <slug> --profile github --origin https://github.com
      [--enabled=true|false] [-o table|json]
    --display-name <name> --client-id <id> --client-secret-file <path>
  hikyo instance-config oauth2-provider list|show|update|delete [<slug>] [-o table|json]

  hikyo instance-config saml-sp-key list|rotate [-o table|json]
  hikyo instance-config saml-sp-key retire|compromise-retire <fingerprint> [-o table|json]

access:
  hikyo access grant list [--org O] [--project P] [--instance-scope] [-o table|json]
  hikyo access grant add --principal <id> --capability <atom>
  hikyo access grant remove --principal <id> --capability <atom>
  hikyo access grant template --principal <id> --template <name>
  hikyo access rule list [--org O] [--project P] [-o table|json]
  hikyo access rule add --principal <id> --capability <atom> [--in-project P... | --all-projects]
      [--only-env E | --except-env E | --only-env-name N | --except-env-name N]...
      [--only-folder F | --only-key K]...
      [--except-folder F | --except-key K]...   (items: [PROJECT:]ID or [PROJECT:]PATH)
      (a folder item's X: prefix is always a project qualifier: an ID, or the project spelled as in --in-project; write a colon path as PROJECT:a:b;
      an empty qualifier (:path) is refused; with --all-projects a folder item takes no qualifier and a colon is refused;
      --literal-folders sends every folder item exactly as written, in every project the rule covers)
  hikyo access rule remove <rule>
  hikyo access who-can --permission C [--key K] [--org O] [--project P] [--env E] [-o table|json]
  hikyo access member list [--org O] [--project P] [-o table|json]
  hikyo access member invite <name> [--display-name NAME] [--template T] [--org O | --instance-scope] [--output-file PATH | --dangerously-print]
  hikyo access member remove --principal <id> [--org O] [--project P | --instance-scope] [-o table|json]
  hikyo access invitation send <email> --template T [--org O] [-o table|json]
  hikyo access invitation list [--org O] [-o table|json]
  hikyo access invitation revoke <id> [--org O]
  hikyo access invitation accept [--yes] [-o table|json]   (token or link on standard input)
  hikyo access registration show [--org O | --instance-scope] [-o table|json]
  hikyo access registration set [--org O | --instance-scope] --file <policy.json>
  hikyo access registration delete [--org O | --instance-scope]
  hikyo access policy list [-o table|json]
  hikyo access policy create --capability C --approver principal:<id> [--covers ENV] [--max-duration 8h]
      [--min-approvals N] [--ttl SECONDS] [--allow-self-approval] [--disabled] [--bypasser <id>]
  hikyo access policy update <policy> …same flags as create… [--clear-bypassers]
      (omitted fields keep their current values)
  hikyo access policy delete <policy>
  hikyo access request list --env E [-o table|json]
  hikyo access request create --env E --capability C --duration 1h --reason R
  hikyo access request approve|reject|cancel|revoke <request> --env E
  hikyo access request emergency --env E --capability C --reason R [--duration D]
  hikyo project-settings get --env E [-o table|json]
  hikyo project-settings set --env E [--protected true|false] [--reauth-window-seconds N|inherit]
  hikyo project-settings machine-reveal get|set --enabled true|false [-o table|json]

developer credentials:
  hikyo dev session --env E [--ttl 8h] [--personal] [-o table|json]
  hikyo dev session list [-o table|json]
  hikyo dev session revoke --id <credential-id> | --all
  hikyo instance-config developer-credential-policy get [-o table|json]
  hikyo instance-config developer-credential-policy set --max-lifetime 8h

  Mint requires a controlling terminal, current and future key consent,
  and fresh scope-bound reauthentication. Private custody is outside the
  repository. Only online hikyo run discovers this exact environment's
  credential. Ordinary logout leaves it active until fixed expiry;
  dev session revoke --all ends your delegations on this instance.
  --personal also delivers your own personal values; without it, hikyo
  run refuses keys you hold one for rather than serving the shared value.
  Mint needs a passkey or authenticator app on your account: signing in
  only through an identity provider manages personal values but cannot
  mint, so add one under Settings > Security to run locally with them.

personal values:
  hikyo personal list --env E [-o table|json]      your values (presence only) and notices
  hikyo personal set <KEY> --env E (--stdin | --value-file PATH)
                                                 set your own value for a declared key
  hikyo personal set <KEY> --env E --clear          delete your value or dismiss its notice
  hikyo personal get <KEY> --env E --reveal [--output-file PATH | --dangerously-print]
  hikyo personal members <KEY> --env E [-o table|json]
                                                 which members have a value (manage-members)
  hikyo personal set <KEY> --env E --clear --member NAME
                                                 delete another person's value
  hikyo personal counts --env E [-o table|json]
                                                 members with a value and notices per key, with
                                                 members/eligible for required keys (manage-members)
  hikyo personal offboarding-report <NAME> [-o table|json]
                                                 shared keys they received and service
                                                 accounts they created (manage-members, audit-read)

  A personal value is delivered only to its owner's developer credential.
  Administrators see which members have one, never the value.

machine identities:
  hikyo sa list [-o table|json]
  hikyo sa create --name <name> --kind workload|automation
  hikyo sa delete --id <id>
  hikyo sa set-networks --id <id> (--network <cidr> ... | --any) [--confirm]
      replaces the networks the account's credentials authenticate from.
      Widening the list takes reveal over what the account reaches and
      reauthentication, like a mint; narrowing does not.
  hikyo sa credential list --sa <id> [-o table|json]
  hikyo sa credential mint --sa <id> [--lifetime 720h | --indefinite]
      [--output-file PATH | --dangerously-print]
  hikyo sa credential rotate --sa <id> --id <credential-id> [--lifetime 720h]
      [--output-file PATH | --dangerously-print]
  hikyo sa credential revoke --sa <id> --id <credential-id>
  hikyo instance-config credential-policy get [-o table|json]
  hikyo instance-config credential-policy set [--max-lifetime 2160h]
      [--allow-indefinite true|false] [--max-live-credentials N] [--confirm]

  a minted credential is shown ONCE. It reaches a workload through
  --token-file <path> or HIKYO_TOKEN, never a --token flag: a secret in argv
  is visible in ps, in /proc, and in shell history.
  When both eligible artifact kinds are available, pass --auth=human or
  --auth=machine; Hikyo refuses to guess.

oidc federation:
  hikyo instance-config federation-issuer list [-o table|json]
  hikyo instance-config federation-issuer add --issuer <url>
      --type kubernetes|github-actions --refuse-audience <aud>
      [--jwks discovery|static --jwks-file PATH] [--ca-bundle-file PATH]
  hikyo instance-config federation-issuer update --id <id>
      --jwks discovery|static --refuse-audience <aud> [--jwks-file PATH]
      [--ca-bundle-file PATH | --clear-ca-bundle]
  hikyo instance-config federation-issuer remove --id <id>
  hikyo sa binding create --sa <id> --issuer <url> --subject <sub>
      --audience <aud> --claim name=value [--claim ...]
      [--lifetime 720h | --indefinite] [--replaces <credential-id>]
      [-o table|json]

  a binding names ONE service account in its project by byte-exact
  (issuer, subject). No wildcards, no namespace patterns, no prefixes: a
  pattern rule would hand a principal to everyone who can create a service
  account in that namespace.
  Bindings are immutable, so a change is --replaces, never an edit. A pinned
  claim is name=value for a string, name=#42 for an integer, name=?true for a
  boolean: 4242 and "4242" are different claim values and never match.
  A claim name starting with / is a JSON pointer into nested claims, e.g.
  --claim /kubernetes.io/serviceaccount/uid=9f2c-… .

  every binding MUST pin the immutable identifiers its platform exposes:
    github-actions  repository_id, repository_owner_id, event_name,
                    ref_protected, runner_environment, job_workflow_ref
    kubernetes      /kubernetes.io/serviceaccount/uid
    forgejo         none: a Forgejo issuer can be registered, but creating a
                    binding on it is refused, since Forgejo exposes no immutable
                    repository id.
  pinning a name where an id exists lets a renamed-and-reused path inherit the
  binding, so there is no override.
  these required pins are JSON strings, which is how GitHub and Kubernetes emit
  them (repository_id is "74"): pin name=value, never name=#74 or name=?true,
  or creation is refused. A real GitHub token shows the values to copy.

  Bindings are listed and revoked through "sa credential".
scim provisioning (org scope; the identity provider's own wire is not a CLI surface):
  hikyo scim binding create --org O --provider <provider> --kind oidc|saml   needs an instance administrator
      [--subject-source ATTR]                      default externalId; userName is refused
      [--nameid-format URI] [--nameid-qualifier Q] [--nameid-qualifier-present]
      [--nameid-sp-qualifier Q] [--nameid-sp-qualifier-present]   SAML only
      [-o table|json]
  hikyo scim binding list|show|delete [<binding>] [-o table|json]
  hikyo scim mapping add <binding> --group <idp-group-id> --template <name> (--project P [--env E] | --org-scope)
      [-o table|json]
  hikyo scim mapping update <binding> --group <idp-group-id> --template <name> (--project P [--env E] | --org-scope)
      [-o table|json]
  hikyo scim mapping remove <binding> --group <idp-group-id> (--project P [--env E] | --org-scope)
      [-o table|json]
  hikyo scim mapping list <binding> [-o table|json]
  hikyo scim credential mint <binding> [--output-file PATH | --dangerously-print] [--indefinite]
      [-o table|json]
  hikyo scim credential list|show|revoke <binding> [<credential-id>] [-o table|json]
  hikyo scim user list <binding> [-o table|json]
  hikyo scim group list <binding> [-o table|json]
multi-instance:
  hikyo remote add <name> <url>                    interactive: confirm the key, paste the credential
  hikyo remote list [-o table|json]
  hikyo remote show <name> [-o table|json]
  hikyo remote remove <name>                       interactive: type the name back to confirm
  hikyo remote-credential create --label <peer> [--lifetime 720h | --indefinite]
      [--output-file PATH | --dangerously-print]
      [-o table|json]
  hikyo remote-credential list|show|revoke [--id <connection-id>] [-o table|json]
  hikyo remote-pairing prepare [--output-file PATH | --dangerously-print] [-o table|json]
  hikyo remote-pairing accept <name> [--request-file PATH] [--invite-file PATH] [-o table|json]
  hikyo remote-invite create --label <peer>
      [--lifetime 10m] [--credential-lifetime 720h] [--output-file PATH | --dangerously-print]
      [-o table|json]
  hikyo remote-invite list [-o table|json]
  hikyo remote-invite revoke --id <invitation-id> [-o table|json]

  a remote's URL and pinned key are IMMUTABLE: re-pointing is remove + add,
  which re-runs the fingerprint confirmation. 'remote remove' destroys the
  local credential and is NOT revocation - revoke it on the serving instance.
  the display name is the one mutable field, through the API and the UI.

target resolution, per dimension, first hit wins:
  --instance/--org/--project/--env, then HIKYO_*, then ./.hikyo.json, then --context

exit codes:
  0 success   1 internal   2 usage   3 authentication   4 refused
  5 not found (also unauthorized - indistinguishable by design)   6 unavailable
  7 rate limited (Retry-After seconds on stderr)
`

// ---------------------------------------------------------------------------
// login
// ---------------------------------------------------------------------------

func runLogin(ctx context.Context, ios IO, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(ios.Stderr)
	local := fs.Bool("local", false, "terminal password login, with an authenticator code when enrolled (both prompted, never argv); an account with only passkeys needs the browser or --device")
	device := fs.Bool("device", false, "RFC 8628 device-code flow")
	provider := fs.String("provider", "", "preselect a browser provider: kind:slug, or an unambiguous slug")
	as := fs.String("as", "", "username or email to log in as")
	name := fs.String("name", "", "local reference to record this instance under (default: its host)")
	socket := fs.String("socket", "", "same-user local CLI socket for a loopback HTTP instance")
	trustFile := fs.String("trust-file", "", "provisioned trust bundle (the CI path)")
	tlsMode := fs.String("tls-mode", "", tlsModeFlagUsage)
	caFile := fs.String("ca-file", "", caFileFlagUsage)
	tlsProfile := fs.String("tls-profile", "", tlsProfileFlagUsage)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}

	if err := validateTLSModeFlag(fs, *tlsMode); err != nil {
		return err
	}
	if len(positional) != 1 {
		return failf(ExitUsage, "usage: hikyo login <instance-url> [--device] [--provider kind:slug] | --local --as <username-or-email>")
	}
	if *local && (*device || *provider != "") {
		return failf(ExitUsage, "--local cannot be combined with --device or --provider")
	}
	if !*local && *as != "" {
		return failf(ExitUsage, "--as is only available with --local; choose the identity in the browser")
	}
	if !*local {
		if _, err := ios.terminalSession(); err != nil {
			return failf(ExitRefused, "interactive login requires a controlling terminal")
		}
	}
	st, err := NewState(ios.Env)
	if err != nil {
		return err
	}
	target := positional[0]

	entry, err := establishWithTLSMode(ios, st, target, *name, *trustFile, *socket, *tlsMode, *tlsProfile, *caFile)
	if err != nil {
		return err
	}

	client, err := NewClient(entry, "")
	if err != nil {
		return err
	}
	client.warn = ios.Stderr
	meta, err := client.Meta(ctx)
	if err != nil {
		return err
	}
	if !*local {
		return runInteractiveLogin(ctx, ios, st, client, meta, *device, *provider)
	}
	if err := CheckRevision(meta, "localLogin"); err != nil {
		return err
	}
	if !slices.Contains(meta.ProtocolCapabilities, "local-password") {
		return failf(ExitRefused,
			"%s does not serve the local-password flow (it advertises: %s)",
			entry.Origin, strings.Join(meta.ProtocolCapabilities, ", "))
	}

	username := *as
	if username == "" {
		return failf(ExitUsage, "--as <username-or-email> is required for --local")
	}
	// No secret ever transits argv, in either direction: the password is
	// prompted from the controlling terminal with echo off, so it is absent
	// from `ps`, /proc/*/cmdline and shell history.
	password, err := ios.readPassword(fmt.Sprintf("Password for %s at %s: ", username, entry.Origin))
	if err != nil {
		return err
	}

	var result apigen.LoginResult
	request := apigen.LocalLoginRequest{Username: username, Password: password}
	err = client.Do(ctx, http.MethodPost, api.PathPrefix+"/auth/local/login", request, &result)
	// The server asks for an authenticator code only after the password
	// verified. It is prompted like the password: no echo, never argv.
	var refused *Error
	if errors.As(err, &refused) && refused.APICode == string(apigen.ErrorCodeCliLoginFactorRequired) {
		code, promptErr := ios.readPassword("Authenticator code: ")
		if promptErr != nil {
			return promptErr
		}
		// Many authenticator apps show the code in two groups.
		code = strings.Join(strings.Fields(code), "")
		if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
			return failf(ExitRefused, "sign-in stopped: an authenticator code has 6 digits")
		}
		request.TotpCode = &code
		err = client.Do(ctx, http.MethodPost, api.PathPrefix+"/auth/local/login", request, &result)
		// The password verified a moment ago, so a plain 401 is most likely the
		// code. Failed sign-ins in between can also hold the account.
		var rejected *Error
		if errors.As(err, &rejected) && rejected.Code == ExitAuth {
			return failf(ExitAuth, "sign-in refused: check the authenticator code and try again; after several failed sign-ins, wait a few minutes first")
		}
	}
	if err != nil {
		return err
	}

	token, err := cliSessionToken(result.SessionToken)
	if err != nil {
		return err
	}
	if err := st.PutSession(SessionArtifact{
		Instance:  entry.Name,
		Origin:    entry.Origin,
		Token:     token,
		SessionID: result.Session.Id,
		Principal: result.Principal.Id,
		ExpiresAt: result.Session.AbsoluteExpiresAt.Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		return err
	}

	// The artifact itself never reaches stdout: it is stored, and what the
	// human gets is a receipt.
	fmt.Fprintf(ios.Stderr, "logged in to %s as %s (session %s, idle expiry %s)\n",
		entry.Origin, username, result.Session.Id,
		result.Session.IdleExpiresAt.Format("2006-01-02 15:04 MST"))
	return nil
}

// readTrustBundle parses a provisioned bundle into the entry it describes.
func readTrustBundle(path string) (TrustEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return TrustEntry{}, failf(ExitRefused, "reading the trust bundle: %v", err)
	}
	var bundle TrustBundle
	if err := decodeTrustJSON(raw, &bundle); err != nil {
		return TrustEntry{}, failf(ExitRefused, "trust bundle %s is not valid JSON: %v", path, err)
	}
	origin, err := CanonicalOrigin(bundle.Origin)
	if err != nil {
		return TrustEntry{}, err
	}
	return TrustEntry{Name: bundle.Name, Origin: origin, SPKIPin: bundle.SPKIPin, CAPEM: bundle.CAPEM, TLSMode: bundle.TLSMode, CLISocket: bundle.CLISocket, TLSProfile: bundle.TLSProfile}, nil
}

// envBundlePath is HIKYO_TRUST_BUNDLE. A relative path resolves against the
// working directory, where a repository could supply its own bundle.
func envBundlePath(ios IO) (string, error) {
	path := ios.Env.Getenv("HIKYO_TRUST_BUNDLE")
	if path != "" && !filepath.IsAbs(path) {
		return "", failf(ExitRefused, "HIKYO_TRUST_BUNDLE must be an absolute path to a file outside the repository, got %q", path)
	}
	return path, nil
}

// refuseBesideStoredCredential keeps a bundle that only the environment named
// from choosing the server for a stored human session (kept by entry name) or
// developer credential (kept by origin): both outlive a deleted trust entry.
func refuseBesideStoredCredential(st *State, entry TrustEntry, path, remedy string) error {
	sessions, err := st.Sessions()
	if err != nil {
		return err
	}
	_, stored := sessions[entry.Name]
	developer, err := st.DeveloperCredentials()
	if err != nil {
		return err
	}
	for _, c := range developer {
		stored = stored || sameOrigin(c.Origin, entry.Origin)
	}
	if !stored {
		return nil
	}
	return failf(ExitRefused, "a stored session or developer credential exists for %q, so HIKYO_TRUST_BUNDLE is not applied by itself; nothing was sent. "+
		"Record the entry deliberately: %s", entry.Name, remedy)
}

// establishFromBundle is provisioned establishment: it records the bundle's
// entry, after checking it against what the caller asked for.
func establishFromBundle(store *TrustStore, entry TrustEntry, bundlePath, target, name, socket, tlsMode, tlsProfile, caPEM string, custody func() error) (TrustEntry, error) {
	if socket != "" && socket != entry.CLISocket {
		return TrustEntry{}, failf(ExitRefused, "the explicit local CLI socket does not match the provisioned trust bundle")
	}
	entry.Name = cmp.Or(name, entry.Name)
	if err := cmp.Or(requireSameTLSMode(tlsMode, entry), requireSameCA(caPEM, entry)); err != nil {
		return TrustEntry{}, err
	}
	if entry.TLSProfile == "" {
		entry.TLSProfile = TLSProfile(tlsProfile)
	}
	if err := requireSameTLSProfile(tlsProfile, entry); err != nil {
		return TrustEntry{}, err
	}
	if entry.Name == "" {
		return TrustEntry{}, failf(ExitRefused, "trust bundle %s names no instance reference", bundlePath)
	}
	if err := validateCredentialTransport(entry); err != nil {
		return TrustEntry{}, failf(ExitRefused, "cannot establish %s: %v", entry.Origin, err)
	}
	// If the caller named an explicit URL, the bundle must agree with it.
	// Silently using the bundle's origin instead would let a provisioned
	// file redirect a command whose target the operator typed by hand:
	// the credential would still be correctly bound to that origin, but
	// to the wrong one.
	if !strings.Contains(target, "://") && target != entry.Name {
		return TrustEntry{}, failf(ExitRefused, "instance reference %q does not match provisioned reference %q", target, entry.Name)
	}
	if err := requireSameOrigin(target, entry.Origin); err != nil {
		return TrustEntry{}, err
	}
	var err error
	if entry.TLSProfile, err = newEntryProfile(store, entry); err != nil {
		return TrustEntry{}, err
	}
	if err := store.put(entry, custody); err != nil {
		return TrustEntry{}, err
	}
	return entry, nil
}

// checkBundlePairing refuses an entry HIKYO_TRUST_BUNDLE does not describe: the
// credential goes only where its paired bundle says.
func checkBundlePairing(ios IO, entry TrustEntry) error {
	path, err := envBundlePath(ios)
	if err != nil || path == "" {
		return err
	}
	bundle, err := readTrustBundle(path)
	if err != nil {
		return err
	}
	if !bundleDescribes(bundle, entry) {
		return bundleDisagrees(path, entry.Name)
	}
	return nil
}

func bundleDisagrees(path, name string) error {
	return failf(ExitRefused, "HIKYO_TRUST_BUNDLE %s disagrees with the established entry %q (origin, TLS mode, pin, CA, socket or TLS profile); nothing was sent. "+
		"Aim the command at the server the bundle names, or set the bundle that came with this credential. "+
		"Only if this server's identity really changed, or the name belongs to another server, run `hikyo context delete --instance %s` to provision it again", path, name, shellWord(name))
}

// bundleDescribes reports whether entry is the server and policy the bundle
// names. An omitted profile takes the entry's, as on `context create`.
func bundleDescribes(bundle, entry TrustEntry) bool {
	bundle.TLSProfile = cmp.Or(bundle.TLSProfile, entry.TLSProfile)
	return sameOrigin(bundle.Origin, entry.Origin) && samePolicy(bundle, entry)
}

// provisionFromEnv records HIKYO_TRUST_BUNDLE before a command that presents a
// machine credential looks ref up: the CI path's provisioned establishment
// (api-cli-surface ADR), arriving through the same protected channel as the
// credential. The bundle answers only for the reference or origin it names, and
// an established entry that differs from it is refused, never replaced.
func provisionFromEnv(ios IO, st *State, ref string) error {
	path, err := envBundlePath(ios)
	if err != nil || path == "" || ref == "" {
		return err
	}
	bundle, err := readTrustBundle(path)
	if err != nil {
		return err
	}
	store := st.Trust()
	byOrigin := strings.Contains(ref, "://") && sameOrigin(ref, bundle.Origin)
	if ref != bundle.Name && !byOrigin {
		// The credential is paired with the bundle (api-cli-surface ADR), so a
		// command aimed at an entry it does not describe sends nothing.
		entry, err := store.Lookup(ref)
		if errors.Is(err, ErrUntrusted) {
			return nil
		}
		if err != nil {
			return err
		}
		if !bundleDescribes(bundle, entry) {
			return bundleDisagrees(path, entry.Name)
		}
		return nil
	}
	entries, err := store.Load()
	if err != nil {
		return err
	}
	known := false
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[name]
		// ref too: Lookup prefers an exact name, even one spelled like a URL.
		if name != bundle.Name && name != ref && !sameOrigin(entry.Origin, bundle.Origin) {
			continue
		}
		if !bundleDescribes(bundle, entry) {
			return bundleDisagrees(path, name)
		}
		known = known || name == ref || byOrigin
	}
	if known {
		return nil
	}
	// The reference was matched above, so a differently spelled URL is not compared again.
	// Not `--trust-file` on this command: machine commands have no such flag.
	custody := func() error {
		return refuseBesideStoredCredential(st, bundle, path,
			fmt.Sprintf("run `hikyo context create <name> --instance %s --trust-file %s`", shellWord(bundle.Name), shellWord(path)))
	}
	_, err = establishFromBundle(store, bundle, path, bundle.Name, "", "", "", "", "", custody)
	return err
}

// establish records an instance in the trust store by one of the two
// permitted acts, and only those two.
func establish(ios IO, st *State, target, name, trustFile, socket string) (TrustEntry, error) {
	return establishWithTLSMode(ios, st, target, name, trustFile, socket, "", "", "")
}

func establishWithTLSMode(ios IO, st *State, target, name, trustFile, socket, tlsMode, tlsProfile, caFile string) (TrustEntry, error) {
	if tlsProfile != "" {
		if _, err := tlspolicy.ParseProfile(tlsProfile); err != nil {
			return TrustEntry{}, failf(ExitRefused, "%v", err)
		}
	}
	if tlsMode != "" && !knownTLSMode(tlsMode) {
		return TrustEntry{}, failf(ExitRefused, "unknown TLS verification mode %q", tlsMode)
	}
	var caPEM string
	if caFile != "" {
		if tlsMode != TLSModePQCA {
			return TrustEntry{}, failf(ExitRefused, "--ca-file requires --tls-mode pq-ca")
		}
		raw, err := os.ReadFile(caFile)
		if err != nil {
			return TrustEntry{}, failf(ExitRefused, "reading the CA file: %v", err)
		}
		// An empty file must not read as an omitted flag, which confirms nothing.
		if _, err := tlspolicy.ParsePQAnchors(raw); err != nil {
			return TrustEntry{}, failf(ExitRefused, "CA file %s: %v", caFile, err)
		}
		caPEM = string(raw)
	}
	store := st.Trust()

	// Provisioned establishment: trust arrives through the same protected
	// channel as the credential. No terminal is involved and none is needed:
	// an attacker who cannot read that channel cannot redirect the credential,
	// and one who can already holds it.
	bundlePath := trustFile
	if bundlePath == "" {
		var err error
		if bundlePath, err = envBundlePath(ios); err != nil {
			return TrustEntry{}, err
		}
	}
	if bundlePath != "" {
		bundle, err := readTrustBundle(bundlePath)
		if err != nil {
			return TrustEntry{}, err
		}
		var custody func() error
		if trustFile == "" {
			recorded := bundle
			recorded.Name = cmp.Or(name, bundle.Name)
			custody = func() error {
				return refuseBesideStoredCredential(st, recorded, bundlePath,
					fmt.Sprintf("repeat this command with `--trust-file %s`", shellWord(bundlePath)))
			}
		}
		return establishFromBundle(store, bundle, bundlePath, target, name, socket, tlsMode, tlsProfile, caPEM, custody)
	}

	// A bare reference (not a URL) must already be established. This is the
	// rule with teeth: a repository file can name a reference, and if it is
	// not in the local store the CLI refuses and names the missing
	// provisioning step. It does not prompt-to-trust mid-command.
	if !strings.Contains(target, "://") {
		entry, err := store.Lookup(target)
		if err == nil && socket != "" && socket != entry.CLISocket {
			return TrustEntry{}, failf(ExitRefused, "the explicit local CLI socket does not match established instance %q", target)
		}
		if err == nil {
			err = cmp.Or(requireSameTLSMode(tlsMode, entry), requireSameTLSProfile(tlsProfile, entry), requireSameCA(caPEM, entry))
		}
		return entry, err
	}

	origin, err := CanonicalOrigin(target)
	if err != nil {
		return TrustEntry{}, err
	}
	if entry, err := store.Lookup(originReference(origin, name)); err == nil {
		// An already-established reference must still match the origin the
		// caller named. Returning it unchecked would present the credential
		// to whatever origin that reference happens to record now, which is
		// not the one on the command line.
		if oerr := requireSameOrigin(target, entry.Origin); oerr != nil {
			return TrustEntry{}, oerr
		}
		if socket != "" && socket != entry.CLISocket {
			return TrustEntry{}, failf(ExitRefused, "the explicit local CLI socket does not match the established instance")
		}
		if err := cmp.Or(requireSameTLSMode(tlsMode, entry), requireSameTLSProfile(tlsProfile, entry), requireSameCA(caPEM, entry)); err != nil {
			return TrustEntry{}, err
		}
		return entry, nil
	}

	if strings.HasPrefix(origin, "https://") && tlsMode == "" {
		return TrustEntry{}, failf(ExitRefused, "new HTTPS trust requires an explicit verification choice: --tls-mode pq-ca --ca-file <anchor.pem>, --tls-mode spki or --tls-mode system-ca; use login or context create to establish it")
	}

	// Interactive establishment. It REQUIRES a terminal and refuses non-TTY
	// invocation outright: there is no silent trust-on-first-use, because the
	// whole point is that a human looked at the fingerprint.
	if originReference(origin, name) == manualValue {
		return TrustEntry{}, errPlaceholderName() // before the fingerprint prompt
	}
	entry := TrustEntry{Name: originReference(origin, name), Origin: origin, TLSMode: TLSMode(tlsMode), CAPEM: caPEM, CLISocket: socket, TLSProfile: TLSProfile(tlsProfile)}
	if entry.TLSProfile, err = newEntryProfile(store, entry); err != nil {
		return TrustEntry{}, err
	}
	if err := validateTLSMode(entry); err != nil {
		return TrustEntry{}, failf(ExitRefused, "cannot establish %s: %v", origin, err)
	}
	session, err := ios.terminalSession()
	if err != nil {
		return TrustEntry{}, failf(ExitRefused, "establishing an instance requires an interactive terminal so a human can confirm its trust mode and identity; "+
			"without one, use --trust-file with a bundle from `hikyo context export-trust`: %v", err)
	}
	var pin string
	var anchors string
	if entry.TLSMode == TLSModePQCA {
		if err := clienttrust.ProbePQ(context.Background(), origin, 10*time.Second, entry.CAPEM, entry.TLSProfile); err != nil {
			return TrustEntry{}, err
		}
		if anchors, err = clienttrust.AnchorFingerprints(entry.CAPEM); err != nil {
			return TrustEntry{}, failf(ExitRefused, "%v", err)
		}
	} else if strings.HasPrefix(origin, "https://") {
		pin, err = inspectTLSIdentity(context.Background(), origin, 10*time.Second, entry.TLSMode, entry.TLSProfile)
		if err != nil {
			return TrustEntry{}, err
		}
	}
	if entry.TLSMode != TLSModeSystemCA {
		entry.SPKIPin = pin
	}
	if err := validateTrustEntry(entry.Name, entry); err != nil {
		return TrustEntry{}, failf(ExitRefused, "cannot establish %s: %v", origin, err)
	}
	if err := validateCredentialTransport(entry); err != nil {
		return TrustEntry{}, failf(ExitRefused, "cannot establish %s: %v", origin, err)
	}
	prompt := clienttrust.FirstContactPrompt(origin, entry.TLSMode, cmp.Or(anchors, pin), socket)
	ok, err := session.Confirm(prompt)
	if err != nil {
		return TrustEntry{}, failf(ExitRefused,
			"establishing an instance requires an interactive terminal so a human can confirm the certificate identity. "+
				"For an automated context, provision a trust bundle with --trust-file or HIKYO_TRUST_BUNDLE")
	}
	if !ok {
		return TrustEntry{}, failf(ExitRefused, "establishment declined")
	}
	if err := store.Put(entry); err != nil {
		return TrustEntry{}, err
	}
	return entry, nil
}

func validateTLSModeFlag(fs *flag.FlagSet, mode string) error {
	var explicit, emptyCA bool
	fs.Visit(func(f *flag.Flag) {
		explicit = explicit || f.Name == "tls-mode"
		emptyCA = emptyCA || f.Name == "ca-file" && f.Value.String() == ""
	})
	if emptyCA {
		return failf(ExitRefused, "--ca-file needs the path of a PEM file")
	}
	if explicit && !knownTLSMode(mode) {
		return failf(ExitRefused, "TLS mode must be spki, system-ca or pq-ca, got %q", mode)
	}
	return nil
}

// An explicit flag can confirm established trust, never rewrite its mode.
func requireSameTLSMode(requested string, entry TrustEntry) error {
	if requested != "" && TLSMode(requested) != effectiveTLSMode(entry) {
		return failf(ExitRefused, "TLS mode %q does not match established or provisioned mode %q; remove the entry deliberately and establish it again", requested, effectiveTLSMode(entry))
	}
	return nil
}

const (
	tlsModeFlagUsage = "HTTPS establishment verification: pq-ca, spki or system-ca (required for new HTTPS trust)"
	caFileFlagUsage  = "PEM bundle of ML-DSA-65 trust anchors for --tls-mode pq-ca"
)

func knownTLSMode(mode string) bool {
	return mode == TLSModeSPKI || mode == TLSModeSystemCA || mode == TLSModePQCA
}

// An explicit --ca-file can confirm established anchors, never replace them.
func requireSameCA(requested string, entry TrustEntry) error {
	if requested != "" && !clienttrust.SameAnchors(requested, entry.CAPEM) {
		return failf(ExitRefused, "--ca-file does not match the anchors established or provisioned for %q; remove the entry deliberately and establish it again", entry.Name)
	}
	return nil
}

const tlsProfileFlagUsage = "TLS key-exchange policy of a new HTTPS entry: strict (default) or compat (explicit downgrade for a peer or proxy without X25519MLKEM768)"

// requireSameTLSProfile mirrors requireSameTLSMode: the flag can select a new
// entry's profile or confirm an established one, never rewrite it.
func requireSameTLSProfile(requested string, entry TrustEntry) error {
	if requested != "" && requested != effectiveTLSProfile(entry) {
		return failf(ExitRefused, "TLS profile %q does not match established or provisioned profile %q; remove the entry deliberately and establish it again", requested, effectiveTLSProfile(entry))
	}
	return nil
}

// requireSameOrigin refuses when the caller named an explicit URL and the
// resolved entry points somewhere else. A bare reference (no scheme) names no
// origin, so there is nothing to compare and nothing to refuse.
func requireSameOrigin(target, resolved string) error {
	if !strings.Contains(target, "://") {
		return nil
	}
	wanted, err := CanonicalOrigin(target)
	if err != nil {
		return err
	}
	if wanted != resolved {
		return failf(ExitRefused,
			"you named %s, but that instance is established as %s. Refusing rather than presenting a credential "+
				"to an origin you did not ask for; remove the entry deliberately if the move is legitimate",
			wanted, resolved)
	}
	return nil
}

func originReference(origin, name string) string {
	if name != "" {
		return name
	}
	return strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
}

// ---------------------------------------------------------------------------
// logout / whoami
// ---------------------------------------------------------------------------

func runLogout(ctx context.Context, ios IO, args []string) error {
	st, flags, err := parseCommon("logout", ios, args, nil)
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("logout"); err != nil {
		return err
	}
	client, artifact, err := authenticatedClient(st, ios, flags)
	if err != nil {
		return err
	}
	session, err := requireHumanSession("hikyo logout", artifact)
	if err != nil {
		return err
	}
	if err := client.Do(ctx, http.MethodPost, api.PathPrefix+"/auth/logout", nil, nil); err != nil {
		// A session the server has already forgotten is still worth clearing
		// locally: leaving a dead artifact on disk is how "logged out" becomes
		// a lie the next command tells.
		var ce *Error
		if errors.As(err, &ce) && ce.Code == ExitAuth {
			_ = st.DeleteSession(session.Instance)
		}
		return err
	}
	if err := st.DeleteSession(session.Instance); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(ios.Stderr, "logged out of %s\nDeveloper credentials survive ordinary logout until fixed expiry. Use hikyo dev session revoke --all%s to end delegations.\n", session.Origin, client.instanceFlag())
	return nil
}

func runWhoami(ctx context.Context, ios IO, args []string) error {
	var format string
	st, flags, err := parseCommon("whoami", ios, args, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
	})
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("whoami"); err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	client, _, err := authenticatedClient(st, ios, flags)
	if err != nil {
		return err
	}
	var who apigen.WhoAmI
	if err := client.Do(ctx, http.MethodGet, api.PathPrefix+"/auth/whoami", nil, &who); err != nil {
		return err
	}
	return Render(ios.Stdout, f, Table{
		Columns: []string{"PRINCIPAL", "KIND", "ARTIFACT", "METHOD", "FACTORS", "IDLE EXPIRY"}, KeepBackslashes: []string{"PRINCIPAL"},
		Rows: [][]string{{
			idWithName(who.Principal.Id, who.Principal.DisplayName), string(who.Principal.Kind), who.Session.Artifact,
			who.Session.Assurance.Method, strings.Join(who.Session.Assurance.Factors, ","),
			who.Session.IdleExpiresAt.Format("2006-01-02 15:04 MST"),
		}},
		JSON: who,
	})
}

// ---------------------------------------------------------------------------
// account
// ---------------------------------------------------------------------------

// runAccount consumes a credential-establishment authority.
//
// Spelling note: the account verb family is fixed by the api-cli-surface ADR
// (`session`, `factor`, `recovery-codes`); `establish-credential` is the
// spelling this slice adds to it, because the bootstrap path needs a terminal
// way to consume the authority `admin create` mints and the browser path that
// would otherwise carry it is #54's. It joins the EXISTING family under the
// existing grammar - no new verb family, no new output class - and #54
// confirms or renames it before the freeze.
func runAccount(ctx context.Context, ios IO, args []string) error {
	if len(args) == 0 {
		return failf(ExitUsage, "usage: hikyo account establish-credential|password|factor|passkey|recovery-codes|recovery|reset-credential ...")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "establish-credential":
		return runEstablishCredential(ctx, ios, rest)
	case "password":
		return runAccountPassword(ctx, ios, rest)
	case "factor":
		return runFactor(ctx, ios, rest)
	case "passkey":
		return runPasskey(rest)
	case "recovery-codes":
		return runRecoveryCodes(ctx, ios, rest)
	case "recovery":
		return runRecovery(ctx, ios, rest)
	case "reset-credential":
		return runResetCredential(ctx, ios, rest)
	default:
		return failf(ExitUsage, "unknown account verb %q: use establish-credential, password, factor, passkey, recovery-codes, recovery or reset-credential", sub)
	}
}

// runResetCredential is the network administrator-issued reset: a credential-reset
// holder mints a credential-establishment authority for a target, returned once
// and transmitted out of band. An instance-capability target has no network path
// and is refused uniformly (like a nonexistent target, B2) - break-glass only,
// via `hikyo admin reset-credential` on the host.
func runResetCredential(ctx context.Context, ios IO, args []string) (returnErr error) {
	var outputFile string
	var dangerous bool
	st, flags, err := parseCommon("account reset-credential", ios, args, func(fs *flag.FlagSet) {
		fs.StringVar(&outputFile, "output-file", "", "write the authority to a file this command creates (0600)")
		fs.BoolVar(&dangerous, "dangerously-print", false, "print the authority to stdout")
	})
	if err != nil {
		return err
	}
	if len(flags.positionals) != 1 {
		return failf(ExitUsage, "usage: hikyo account reset-credential <principal> [--output-file PATH | --dangerously-print]")
	}
	principal := flags.positionals[0]
	deliver := disclose.Options{OutputFile: outputFile, DangerouslyPrint: dangerous, Stdout: ios.Stdout}
	sink, err := ios.prepareDisclosure(deliver)
	if err != nil {
		return failf(ExitRefused, "the reset authority has nowhere to go: %v", err)
	}
	defer sink.AbortOnReturn(&returnErr)
	client, _, err := authenticatedClient(st, ios, flags)
	if err != nil {
		return err
	}
	var result apigen.CredentialResetResult
	if err := client.Do(ctx, http.MethodPost,
		api.PathPrefix+"/accounts/"+url.PathEscape(principal)+"/credential-reset", nil, &result); err != nil {
		return err
	}
	if _, err := sink.WriteOnce(
		fmt.Sprintf("credential-establishment authority for %s (single-use)", principal),
		result.Authority); err != nil {
		return failf(ExitRefused, "disclosing the reset authority: %v", err)
	}
	fmt.Fprintf(ios.Stderr,
		"credential reset for %s (username %s); its sessions are revoked. Hand the authority above to the account holder out of band.\n", principal, result.Username)
	return nil
}

// runPasskey refuses by name. A passkey ceremony needs an authenticator
// transport (CTAP/WebAuthn) that a terminal does not have, so the CLI serves
// the refusal rather than pretending: the verbs exist so the surface is
// discoverable and the message points at the only place they work — the
// browser. It reaches no server and touches no state, exactly like the
// `login --device` refusal.
func runPasskey(args []string) error {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "enrol", "list", "remove":
		return failf(ExitRefused,
			"`account passkey %s` is not served on the terminal: a passkey ceremony needs an authenticator transport a terminal does not have. "+
				"Manage passkeys from the browser session surface; use `account factor` for TOTP, which the terminal can carry", sub)
	default:
		return failf(ExitUsage, "unknown passkey verb %q: use enrol, list or remove (all browser-only)", sub)
	}
}

func runEstablishCredential(ctx context.Context, ios IO, args []string) error {
	var (
		as        string
		trustFile string
		socket    string
	)
	st, flags, err := parseCommon("account establish-credential", ios, args, func(fs *flag.FlagSet) {
		fs.StringVar(&as, "as", "", "the username or email the authority was minted for (display only)")
		fs.StringVar(&trustFile, "trust-file", "", "provisioned trust bundle")
		fs.StringVar(&socket, "socket", "", "same-user local CLI socket for a loopback HTTP instance")
	})
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("account establish-credential"); err != nil {
		return err
	}
	target := flags.Instance
	if target == "" {
		target = ios.Env.Getenv("HIKYO_INSTANCE")
	}
	if target == "" {
		return failf(ExitUsage, "--instance <url|ref> is required")
	}
	entry, err := establish(ios, st, target, "", trustFile, socket)
	if err != nil {
		return err
	}
	client, err := NewClient(entry, "")
	if err != nil {
		return err
	}
	client.warn = ios.Stderr
	meta, err := client.Meta(ctx)
	if err != nil {
		return err
	}
	if err := CheckRevision(meta, "establishCredential"); err != nil {
		return err
	}

	// Both secrets are prompted from the controlling terminal: the authority
	// is display-once material and the password is a credential, and neither
	// may transit argv, an environment variable, or a pipe a repository script
	// could feed.
	authority, err := ios.readPassword(fmt.Sprintf("Credential-establishment authority for %s: ", entry.Origin))
	if err != nil {
		return err
	}
	password, err := ios.readPassword("New password (minimum 12 characters): ")
	if err != nil {
		return err
	}
	confirm, err := ios.readPassword("Repeat the password: ")
	if err != nil {
		return err
	}
	if password != confirm {
		return failf(ExitRefused, "the two passwords do not match")
	}

	if err := client.Do(ctx, http.MethodPost, api.PathPrefix+"/auth/credential/establish",
		apigen.EstablishCredentialRequest{Authority: authority, Password: password}, nil); err != nil {
		return err
	}
	// No session, no assurance, no window - by design. Say so, because a user
	// who expects to be logged in now would otherwise read the silence as a
	// failure.
	_, _ = fmt.Fprint(ios.Stderr, establishedNextStep(entry.Origin, as))
	return nil
}

// establishedNextStep is the ready-to-paste login hint. The identifier is
// user-typed (a username or an email), so it is shell-quoted; the placeholder
// shown when none was given is not.
func establishedNextStep(origin, as string) string {
	who := "<username>"
	if as != "" {
		who = shellQuote(as)
	}
	return fmt.Sprintf(
		"credential established at %s. It creates no session: log in with\n    hikyo login %s --local --as %s\n",
		origin, origin, who)
}

// ---------------------------------------------------------------------------
// account factor / recovery-codes / recovery (#54)
// ---------------------------------------------------------------------------
//
// The account-security mutations (confirm, step-up, regenerate) reissue or
// rotate the acting session, so each returns a NEW token the CLI must persist
// in place of the old one — the previous token is dead the instant the server
// answers. Display-once material (the otpauth seed, the recovery codes, the
// recovery authority) goes through the print triad, never ordinary stdout.

func runFactor(ctx context.Context, ios IO, args []string) error {
	if len(args) == 0 {
		return failf(ExitUsage, "usage: hikyo account factor enrol-totp|confirm-totp|step-up")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "enrol-totp":
		return runFactorEnrolTOTP(ctx, ios, rest)
	case "confirm-totp":
		return runFactorConfirmTOTP(ctx, ios, rest)
	case "step-up":
		return runFactorStepUp(ctx, ios, rest)
	default:
		return failf(ExitUsage, "unknown factor verb %q: use enrol-totp, confirm-totp or step-up", sub)
	}
}

// runFactorEnrolTOTP stages a pending enrolment and discloses the otpauth URI
// once through the print triad. It does not reissue the session — confirm-totp
// does — so it persists no token.
func runFactorEnrolTOTP(ctx context.Context, ios IO, args []string) (returnErr error) {
	var outputFile string
	var dangerous bool
	st, flags, err := parseCommon("account factor enrol-totp", ios, args, func(fs *flag.FlagSet) {
		fs.StringVar(&outputFile, "output-file", "", "write the otpauth URI to a file this command creates (0600)")
		fs.BoolVar(&dangerous, "dangerously-print", false, "print the otpauth URI to stdout (publishes the seed to whatever captures it)")
	})
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("account factor enrol-totp"); err != nil {
		return err
	}
	deliver := disclose.Options{OutputFile: outputFile, DangerouslyPrint: dangerous, Stdout: ios.Stdout}
	sink, err := ios.prepareDisclosure(deliver)
	if err != nil {
		return failf(ExitRefused, "the otpauth URI has nowhere to go: %v", err)
	}
	defer sink.AbortOnReturn(&returnErr)
	client, _, err := authenticatedClient(st, ios, flags)
	if err != nil {
		return err
	}
	status, err := requireLocalAccountProof(ctx, client, "account factor enrol-totp")
	if err != nil {
		return err
	}
	if !status.HasPassword {
		return failf(ExitRefused, "`account factor enrol-totp` requires a password proof on the terminal; use Settings > Security: %s", accountSecurityURL(client))
	}
	password, err := st.readProof(ios, "Password (to authorize enrolment): ")
	if err != nil {
		return err
	}
	var start apigen.TotpEnrolStartResult
	if err := client.Do(ctx, http.MethodPost, api.PathPrefix+"/auth/totp/enrol/start",
		apigen.TotpEnrolStartRequest{Password: password}, &start); err != nil {
		return err
	}
	if _, err := sink.WriteOnce("otpauth provisioning URI", start.OtpauthUri); err != nil {
		return failf(ExitRefused, "disclosing the otpauth URI: %v", err)
	}
	_, _ = fmt.Fprintf(ios.Stderr, "TOTP enrolment staged. Scan the URI, then confirm with\n    hikyo account factor confirm-totp%s\n", client.instanceFlag())
	return nil
}

// runFactorConfirmTOTP completes enrolment and persists the reissued session.
func runFactorConfirmTOTP(ctx context.Context, ios IO, args []string) error {
	st, flags, err := parseCommon("account factor confirm-totp", ios, args, nil)
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("account factor confirm-totp"); err != nil {
		return err
	}
	client, artifact, err := authenticatedClient(st, ios, flags)
	if err != nil {
		return err
	}
	session, err := requireHumanSession("hikyo account factor confirm-totp", artifact)
	if err != nil {
		return err
	}
	code, err := st.readProof(ios, "Enter the code from your authenticator to confirm: ")
	if err != nil {
		return err
	}
	var result apigen.LoginResult
	if err := client.Do(ctx, http.MethodPost, api.PathPrefix+"/auth/totp/enrol/confirm",
		apigen.TotpCodeRequest{Code: code}, &result); err != nil {
		return err
	}
	if err := persistRotatedSession(st, session, result); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(ios.Stderr, "TOTP enrolled. Step up to present it with\n    hikyo account factor step-up%s\n", client.instanceFlag())
	return nil
}

// runFactorStepUp elevates the acting session and persists the rotated token.
func runFactorStepUp(ctx context.Context, ios IO, args []string) error {
	st, flags, err := parseCommon("account factor step-up", ios, args, nil)
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("account factor step-up"); err != nil {
		return err
	}
	client, artifact, err := authenticatedClient(st, ios, flags)
	if err != nil {
		return err
	}
	session, err := requireHumanSession("hikyo account factor step-up", artifact)
	if err != nil {
		return err
	}
	code, err := st.readProof(ios, "Enter the code from your authenticator: ")
	if err != nil {
		return err
	}
	var result apigen.LoginResult
	if err := client.Do(ctx, http.MethodPost, api.PathPrefix+"/auth/totp/step-up",
		apigen.TotpCodeRequest{Code: code}, &result); err != nil {
		return err
	}
	if err := persistRotatedSession(st, session, result); err != nil {
		return err
	}
	fmt.Fprintf(ios.Stderr, "session elevated: factors now %s\n",
		strings.Join(result.Session.Assurance.Factors, ", "))
	return nil
}

func runRecoveryCodes(ctx context.Context, ios IO, args []string) (returnErr error) {
	if len(args) == 0 || args[0] != "regenerate" {
		return failf(ExitUsage, "usage: hikyo account recovery-codes regenerate")
	}
	var outputFile string
	var dangerous bool
	st, flags, err := parseCommon("account recovery-codes regenerate", ios, args[1:], func(fs *flag.FlagSet) {
		fs.StringVar(&outputFile, "output-file", "", "write the codes to a file this command creates (0600)")
		fs.BoolVar(&dangerous, "dangerously-print", false, "print the codes to stdout")
	})
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("account recovery-codes regenerate"); err != nil {
		return err
	}
	deliver := disclose.Options{OutputFile: outputFile, DangerouslyPrint: dangerous, Stdout: ios.Stdout}
	sink, err := ios.prepareDisclosure(deliver)
	if err != nil {
		return failf(ExitRefused, "the recovery codes have nowhere to go: %v", err)
	}
	defer sink.AbortOnReturn(&returnErr)
	client, artifact, err := authenticatedClient(st, ios, flags)
	if err != nil {
		return err
	}
	session, err := requireHumanSession("hikyo account recovery-codes regenerate", artifact)
	if err != nil {
		return err
	}
	proof, err := st.readProof(ios, "Account-security proof (your TOTP code, or password if no factor): ")
	if err != nil {
		return err
	}
	var result apigen.RecoveryCodesResult
	if err := client.Do(ctx, http.MethodPost, api.PathPrefix+"/auth/recovery-codes/regenerate",
		apigen.RecoveryProofRequest{Proof: proof}, &result); err != nil {
		return err
	}
	// The old bearer is already revoked. Preserve its replacement before
	// fallible display-once output can strand the authenticated caller.
	if err := persistRotatedSession(st, session, result.Login); err != nil {
		return err
	}
	if _, err := sink.WriteOnce("recovery codes (single-use)", strings.Join(result.RecoveryCodes, "\n")); err != nil {
		return failf(ExitRefused, "disclosing the recovery codes: %v", err)
	}
	fmt.Fprintf(ios.Stderr, "recovery codes regenerated; the previous batch is now void\n")
	return nil
}

// runRecovery is the pre-auth break-in-glass path: consume a code for a
// credential-establishment authority, then establish a new password with it.
func runRecovery(ctx context.Context, ios IO, args []string) (returnErr error) {
	if len(args) == 0 || args[0] != "begin" {
		return failf(ExitUsage, "usage: hikyo account recovery begin --instance <url|ref> --as <username-or-email>")
	}
	var (
		as         string
		trustFile  string
		socket     string
		outputFile string
		dangerous  bool
	)
	st, flags, err := parseCommon("account recovery begin", ios, args[1:], func(fs *flag.FlagSet) {
		fs.StringVar(&as, "as", "", "the username or email of the account to recover")
		fs.StringVar(&trustFile, "trust-file", "", "provisioned trust bundle")
		fs.StringVar(&socket, "socket", "", "same-user local CLI socket for a loopback HTTP instance")
		fs.StringVar(&outputFile, "output-file", "", "write the authority to a file this command creates (0600)")
		fs.BoolVar(&dangerous, "dangerously-print", false, "print the authority to stdout")
	})
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("account recovery begin"); err != nil {
		return err
	}
	if as == "" {
		return failf(ExitUsage, "--as <username-or-email> is required")
	}
	target := flags.Instance
	if target == "" {
		target = ios.Env.Getenv("HIKYO_INSTANCE")
	}
	if target == "" {
		return failf(ExitUsage, "--instance <url|ref> is required")
	}
	deliver := disclose.Options{OutputFile: outputFile, DangerouslyPrint: dangerous, Stdout: ios.Stdout}
	sink, err := ios.prepareDisclosure(deliver)
	if err != nil {
		return failf(ExitRefused, "the authority has nowhere to go: %v", err)
	}
	defer sink.AbortOnReturn(&returnErr)
	entry, err := establish(ios, st, target, "", trustFile, socket)
	if err != nil {
		return err
	}
	client, err := NewClient(entry, "")
	if err != nil {
		return err
	}
	client.warn = ios.Stderr
	code, err := ios.readPassword(fmt.Sprintf("Recovery code for %s at %s: ", as, entry.Origin))
	if err != nil {
		return err
	}
	var result apigen.RecoveryBeginResult
	if err := client.Do(ctx, http.MethodPost, api.PathPrefix+"/auth/recovery/begin",
		apigen.RecoveryBeginRequest{Username: as, Code: code}, &result); err != nil {
		return err
	}
	if _, err := sink.WriteOnce("credential-establishment authority", result.Authority); err != nil {
		return failf(ExitRefused, "disclosing the authority: %v", err)
	}
	_, _ = fmt.Fprint(ios.Stderr, recoveryNextStep(entry.Origin, as))
	return nil
}

// recoveryNextStep is the ready-to-paste follow-up command. The identifier is
// user-typed (a username or an email), so it is shell-quoted.
func recoveryNextStep(origin, as string) string {
	return fmt.Sprintf(
		"recovery authority issued. It creates no session: establish a new password with\n    hikyo account establish-credential --instance %s --as %s\n",
		origin, shellQuote(as))
}

// persistRotatedSession replaces the stored artifact's token after an
// account-security mutation or step-up rotates it. The old token is already
// dead server-side, so a failure to persist here strands the caller — hence it
// is surfaced, not swallowed.
func persistRotatedSession(st *State, artifact SessionArtifact, r apigen.LoginResult) error {
	token, err := cliSessionToken(r.SessionToken)
	if err != nil {
		return err
	}
	artifact.Token = token
	artifact.SessionID = r.Session.Id
	artifact.ExpiresAt = r.Session.AbsoluteExpiresAt.Format("2006-01-02T15:04:05Z")
	return st.ReplaceAccountSession(artifact)
}

// cliSessionToken derefs the token the server returns to a CLI caller. A CLI
// artifact always carries its token in the body — it has no cookie channel — so
// a nil or empty token is a contract break worth surfacing, not a silent empty
// store that would strand the next request unauthenticated.
func cliSessionToken(t *string) (string, error) {
	if t == nil || *t == "" {
		return "", fmt.Errorf("server returned no session token for a CLI session")
	}
	return *t, nil
}

// ---------------------------------------------------------------------------
// context
// ---------------------------------------------------------------------------

func runContext(_ context.Context, ios IO, args []string) error {
	if len(args) == 0 {
		return failf(ExitUsage, "usage: hikyo context create|list|show|delete|export-trust")
	}
	st, err := NewState(ios.Env)
	if err != nil {
		return err
	}
	sub, rest := args[0], args[1:]

	switch sub {
	case "create":
		fs := flag.NewFlagSet("context create", flag.ContinueOnError)
		fs.SetOutput(ios.Stderr)
		instance := fs.String("instance", "", "instance URL (establishes trust) or an established reference")
		org := fs.String("org", "", "organisation")
		project := fs.String("project", "", "project")
		environment := fs.String("env", "", "environment")
		trustFile := fs.String("trust-file", "", "provisioned trust bundle")
		tlsMode := fs.String("tls-mode", "", tlsModeFlagUsage)
		caFile := fs.String("ca-file", "", caFileFlagUsage)
		socket := fs.String("socket", "", "same-user local CLI socket for a loopback HTTP instance")
		tlsProfile := fs.String("tls-profile", "", tlsProfileFlagUsage)
		positional, err := parseInterspersed(fs, rest)
		if err != nil {
			return err
		}
		if err := validateTLSModeFlag(fs, *tlsMode); err != nil {
			return err
		}
		if len(positional) != 1 || *instance == "" {
			return failf(ExitUsage, "usage: hikyo context create <name> --instance <url|ref>")
		}
		name := positional[0]
		entry, err := establishWithTLSMode(ios, st, *instance, "", *trustFile, *socket, *tlsMode, *tlsProfile, *caFile)
		if err != nil {
			return err
		}
		return st.PutContext(Context{
			Name: name, Instance: entry.Name, Org: *org, Project: *project, Env: *environment,
		})

	case "list":
		fs := flag.NewFlagSet("context list", flag.ContinueOnError)
		fs.SetOutput(ios.Stderr)
		format := fs.String("o", "table", "output format")
		positional, err := parseInterspersed(fs, rest)
		if err != nil {
			return err
		}
		if len(positional) != 0 {
			return failf(ExitUsage, "usage: hikyo context list [-o table|json]")
		}
		f, err := ParseFormat(*format)
		if err != nil {
			return err
		}
		all, err := st.Contexts()
		if err != nil {
			return err
		}
		names := slices.Sorted(maps.Keys(all))
		rows := make([][]string, 0, len(names))
		list := make([]Context, 0, len(names))
		for _, n := range names {
			c := all[n]
			rows = append(rows, []string{c.Name, c.Instance, c.Org, c.Project, c.Env})
			list = append(list, c)
		}
		return Render(ios.Stdout, f, Table{
			Columns: []string{"NAME", "INSTANCE", "ORG", "PROJECT", "ENV"},
			Rows:    rows,
			JSON:    map[string]any{"items": list, "count": len(list)},
		})

	case "show":
		fs := flag.NewFlagSet("context show", flag.ContinueOnError)
		fs.SetOutput(ios.Stderr)
		format := fs.String("o", "table", "output format")
		positional, err := parseInterspersed(fs, rest)
		if err != nil {
			return err
		}
		f, err := ParseFormat(*format)
		if err != nil {
			return err
		}
		if len(positional) != 1 {
			return failf(ExitUsage, "usage: hikyo context show <name>")
		}
		name := positional[0]
		all, err := st.Contexts()
		if err != nil {
			return err
		}
		c, ok := all[name]
		if !ok {
			return failf(ExitNotFound, "no context named %q", name)
		}
		return Render(ios.Stdout, f, Table{
			Columns: []string{"NAME", "INSTANCE", "ORG", "PROJECT", "ENV"},
			Rows:    [][]string{{c.Name, c.Instance, c.Org, c.Project, c.Env}},
			JSON:    c,
		})

	case "export-trust":
		fs := flag.NewFlagSet("context export-trust", flag.ContinueOnError)
		fs.SetOutput(ios.Stderr)
		positional, err := parseInterspersed(fs, rest)
		if err != nil {
			return err
		}
		if len(positional) != 1 {
			return failf(ExitUsage, "usage: hikyo context export-trust <name>")
		}
		return exportTrust(ios, st, positional[0])

	case "delete":
		fs := flag.NewFlagSet("context delete", flag.ContinueOnError)
		fs.SetOutput(ios.Stderr)
		instance := fs.String("instance", "", "forget a trust-store entry instead of a context")
		positional, err := parseInterspersed(fs, rest)
		if err != nil {
			return err
		}
		if *instance != "" && len(positional) == 0 {
			// Settings first: a damaged settings.json then refuses before any
			// state changes, instead of leaving the entry gone and the file stale.
			if err := st.ForgetInstanceSettings(*instance); err != nil {
				return err
			}
			return st.Trust().Delete(*instance)
		}
		if len(positional) != 1 || *instance != "" {
			return failf(ExitUsage, "usage: hikyo context delete <name> | --instance <ref>")
		}
		return st.DeleteContext(positional[0])

	default:
		return failf(ExitUsage, "unknown context verb %q: use create, list, show, delete or export-trust", sub)
	}
}

// exportTrust prints the trust bundle of a context's instance, or of a trust
// entry by its own name. A bundle is a binding, not a credential: origin, pin or
// anchors, mode, profile and socket path are all a client needs and no secret.
func exportTrust(ios IO, st *State, name string) error {
	contexts, err := st.Contexts()
	if err != nil {
		return err
	}
	reference := name
	if c, ok := contexts[name]; ok {
		reference = c.Instance
	}
	entry, err := st.Trust().Lookup(reference)
	if err != nil {
		return err
	}
	bundle := TrustBundle{Name: entry.Name, Origin: entry.Origin, SPKIPin: entry.SPKIPin, CAPEM: entry.CAPEM, TLSMode: entry.TLSMode, CLISocket: entry.CLISocket, TLSProfile: entry.TLSProfile}
	// An omitted profile means compat in a store entry, but strict when a new
	// entry is established from a bundle, so it is written out.
	if strings.HasPrefix(entry.Origin, "https://") {
		bundle.TLSProfile = TLSProfile(effectiveTLSProfile(entry))
	}
	raw, err := json.Marshal(bundle, jsonwire.Stable, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(ios.Stdout, "%s\n", raw)
	return err
}

// ---------------------------------------------------------------------------
// org
// ---------------------------------------------------------------------------

// runOrg handles organization commands. List accepts an optional origin
// filter and includes each organization's origin in table output; invalid
// origin values return a usage error before target resolution.
func runOrg(ctx context.Context, ios IO, args []string) error {
	if len(args) > 0 && args[0] == "retention" {
		return runOrgRetention(ctx, ios, args[1:])
	}
	sub, rest, err := subverb("org", args, "list", "show", "create", "rename", "delete")
	if err != nil {
		return err
	}

	var (
		format      string
		orgName     string
		acknowledge string
		origin      string
	)
	st, flags, err := parseCommon("org "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		if sub == "list" {
			fs.StringVar(&origin, "origin", "", "only orgs of this origin: manual or registration (self-served)")
		}
		if sub == "create" || sub == "rename" {
			fs.StringVar(&orgName, "name", "", "organisation name")
			ackFlag(fs, &acknowledge)
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	// Syntax before resolution, exactly as the project/env/folder families do it
	// (internal/cli/hierarchy.go): an unknown subverb, a missing name or a stray
	// positional is usage (2) whether or not a session exists.
	switch sub {
	case "show", "rename", "delete":
		// Arity and flag agreement only. Whether a target is AVAILABLE is a
		// resolution question, not a syntax one — `--org`, HIKYO_ORG, a pin file
		// and a context may each supply it — so it is asked after resolution, by
		// addressed(), exactly as the other three families ask it.
		if err := flags.checkTarget("org "+sub, DimOrg, flags.Org); err != nil {
			return err
		}
	default:
		if err := flags.checkNoPositionals("org " + sub); err != nil {
			return err
		}
	}
	switch {
	case sub == "create" && orgName == "":
		return failf(ExitUsage, "usage: hikyo org create --name <name>")
	case sub == "rename" && orgName == "":
		return failf(ExitUsage, "usage: hikyo org rename <org> --name <new-name>")
	case origin != "" && origin != "manual" && origin != "registration":
		return failf(ExitUsage, "usage: hikyo org list [--origin manual|registration]")
	}
	client, _, resolved, err := authenticatedTarget(ctx, st, ios, flags)
	if err != nil {
		return err
	}

	switch sub {
	case "list":
		var list apigen.OrgList
		path := api.PathPrefix + "/orgs"
		if origin != "" {
			path += "?origin=" + origin
		}
		if err := client.Do(ctx, http.MethodGet, path, nil, &list); err != nil {
			return err
		}
		rows := make([][]string, 0, len(list.Items))
		for _, o := range list.Items {
			rows = append(rows, []string{o.Id, o.Name, boolString(o.Active), string(o.Origin), o.CreatedAt.Format("2006-01-02")})
		}
		return Render(ios.Stdout, f, Table{
			Columns: []string{"ID", "NAME", "ACTIVE", "ORIGIN", "CREATED"},
			Rows:    rows,
			JSON:    list,
		})

	case "show":
		id, err := addressed(ctx, resolved, DimOrg, flags.positional(), "org show")
		if err != nil {
			return err
		}
		var org apigen.Org
		if err := client.Do(ctx, http.MethodGet, api.PathPrefix+"/orgs/"+url.PathEscape(id), nil, &org); err != nil {
			return err
		}
		return Render(ios.Stdout, f, Table{
			Columns: []string{"ID", "NAME", "ACTIVE", "CREATED"},
			Rows:    [][]string{{org.Id, org.Name, boolString(org.Active), org.CreatedAt.Format("2006-01-02")}},
			JSON:    org,
		})

	case "create":
		var org apigen.Org
		if err := client.Do(ctx, http.MethodPost, api.PathPrefix+"/orgs",
			apigen.CreateOrgRequest{Name: orgName, Acknowledgements: acksPtr(acknowledge)}, &org); err != nil {
			return err
		}
		return Render(ios.Stdout, f, Table{
			Columns: []string{"ID", "NAME", "ACTIVE", "CREATED"},
			Rows:    [][]string{{org.Id, org.Name, boolString(org.Active), org.CreatedAt.Format("2006-01-02")}},
			JSON:    org,
		})

	case "rename":
		id, err := addressed(ctx, resolved, DimOrg, flags.positional(), "org rename")
		if err != nil {
			return err
		}
		var org apigen.Org
		if err := client.Do(ctx, http.MethodPatch, api.PathPrefix+"/orgs/"+url.PathEscape(id),
			apigen.RenameRequest{Name: orgName, Acknowledgements: acksPtr(acknowledge)}, &org); err != nil {
			return err
		}
		return Render(ios.Stdout, f, Table{
			Columns: []string{"ID", "NAME", "ACTIVE", "CREATED"},
			Rows:    [][]string{{org.Id, org.Name, boolString(org.Active), org.CreatedAt.Format("2006-01-02")}},
			JSON:    org,
		})

	case "delete":
		id, err := addressed(ctx, resolved, DimOrg, flags.positional(), "org delete")
		if err != nil {
			return err
		}
		// Read the name before the delete (best effort, never for JSON): afterwards there is nothing to ask.
		label := lazyLabeler(f, func() map[string]string {
			var org apigen.Org
			if err := client.Do(ctx, http.MethodGet, api.PathPrefix+"/orgs/"+url.PathEscape(id), nil, &org); err != nil {
				return nil
			}
			return map[string]string{id: org.Name}
		})(id)
		if err := client.Do(ctx, http.MethodDelete, api.PathPrefix+"/orgs/"+url.PathEscape(id), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(ios.Stderr, "deleted organisation %s\n", label)
		return nil

	}
	// Unreachable: subverb() above admits only the cases enumerated here.
	return failf(ExitInternal, "hikyo org: unhandled subverb %q", sub)
}

// ---------------------------------------------------------------------------
// shared plumbing
// ---------------------------------------------------------------------------

type commonFlags struct {
	Flags
	// provided distinguishes an empty explicit selector from an omitted flag.
	provided  map[string]bool
	operation AuthOperation
	kinds     AuthKinds
	Auth      string
	// ApproveInBrowser is --approve-in-browser: every reauthentication this
	// invocation needs is carried out in the browser (see State.forceBrowser).
	ApproveInBrowser bool
	// TokenFile is the machine-credential channel (#61). There is
	// deliberately no `--token` flag beside it: a secret in argv is visible
	// in `ps`, in /proc/<pid>/cmdline and in shell history, and the property
	// that shell history stays free of secret material holds only if the flag
	// does not exist to be misused.
	TokenFile string
	// positionals is EVERY positional argument, not just the first. Keeping only
	// the first is how `folder delete fld_real typo` silently acts on fld_real:
	// the extra word is a mistake the caller wants to hear about, and a delete
	// is the wrong place to guess.
	positionals []string
}

// positional is the first positional argument, or "" when there is none.
func (c commonFlags) positional() string { return first(c.positionals) }

// checkTarget and checkNoPositionals are the syntax half of addressing a verb.
// Both run BEFORE any target resolution or session lookup, so an exit code does
// not depend on whether the caller happens to be logged in.
//
// Every hierarchy subverb calls exactly one of them, from a switch the subverb
// gate already made exhaustive: a verb either takes one object or takes none,
// and an argument the CLI would silently drop is a mistake the caller wants to
// hear about — especially on a delete.
//
// checkTarget refuses a stray extra positional and a positional that
// contradicts the matching selector flag. The contradiction is checked against
// the FLAG only — a context or pin file naming a different object is the
// resolution model working as designed (an explicit argument overrides it), and
// erroring there would break the whole point of per-dimension precedence.
func (c commonFlags) checkTarget(verb string, dim Dimension, flagValue string) error {
	if len(c.positionals) > 1 {
		return failf(ExitUsage, "usage: hikyo %s takes one %s, got %d: %s",
			verb, dim, len(c.positionals), strings.Join(c.positionals, " "))
	}
	if p := c.positional(); p != "" && flagValue != "" && p != flagValue {
		return failf(ExitUsage,
			"hikyo %s names %s %q but --%s says %q — refusing rather than picking one",
			verb, dim, p, dim, flagValue)
	}
	return nil
}

// checkNoPositionals is checkTarget's counterpart for the verbs that address no
// object — `list` and `create`, which take their subject from selector flags.
// Without it `folder list stray` and `project create stray --name x` parse
// happily and drop the word.
func (c commonFlags) checkNoPositionals(verb string) error {
	if len(c.positionals) > 0 {
		return failf(ExitUsage, "usage: hikyo %s takes no positional arguments, got: %s",
			verb, strings.Join(c.positionals, " "))
	}
	return nil
}

// parseCommon parses the per-dimension flags every server-mediated verb takes.
func parseCommon(name string, ios IO, args []string, extra func(*flag.FlagSet)) (*State, commonFlags, error) {
	c, err := commonFlagsForOperation(name)
	if err != nil {
		return nil, commonFlags{}, err
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(ios.Stderr)
	fs.StringVar(&c.Context, "context", "", "named context to select for this invocation")
	fs.StringVar(&c.Instance, "instance", "", "instance reference")
	fs.StringVar(&c.Org, "org", "", "organisation")
	fs.StringVar(&c.Project, "project", "", "project")
	fs.StringVar(&c.Env, "env", "", "environment")
	fs.StringVar(&c.TokenFile, "token-file", "", "read a machine credential from this file (never --token: argv is public)")
	fs.StringVar(&c.Auth, "auth", "", "select human or machine authentication when both are available")
	fs.BoolVar(&c.ApproveInBrowser, "approve-in-browser", false, "carry out any reauthentication in the browser instead of with an authenticator code")
	if extra != nil {
		extra(fs)
	}
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return nil, commonFlags{}, err
	}
	c.positionals = positional
	c.provided = make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { c.provided[f.Name] = true })
	if c.Auth != "" && c.Auth != "human" && c.Auth != "machine" {
		return nil, commonFlags{}, failf(ExitUsage, "--auth must be human or machine, got %q", c.Auth)
	}
	st, err := NewState(ios.Env)
	if err != nil {
		return nil, commonFlags{}, err
	}
	st.forceBrowser = c.ApproveInBrowser
	return st, c, nil
}

func commonFlagsForOperation(name string) (commonFlags, error) {
	operation := AuthOperation(name)
	kinds, err := authKindsFor(operation)
	if err != nil {
		return commonFlags{}, err
	}
	return commonFlags{operation: operation, kinds: kinds}, nil
}

// authenticatedClient resolves the instance and its stored artifact.
//
// The artifact is presented only to the origin it was established against —
// the record carries that origin, and a mismatch is a hard refusal rather
// than a best-effort send.
func authenticatedClient(st *State, ios IO, flags commonFlags) (*Client, AuthArtifact, error) {
	client, artifact, _, err := authenticatedResolvedTargetFor(st, ios, flags)
	return client, artifact, err
}

// authenticatedResolvedTargetFor resolves and authenticates without turning
// names into IDs: the instance-level verbs never address an org, project or
// environment and must not fail on a pin file they do not use.
func authenticatedResolvedTargetFor(st *State, ios IO, flags commonFlags) (*Client, AuthArtifact, Resolved, error) {
	resolved, err := Resolve(st, ios.Env, flags.Flags, ios.Workdir)
	if err != nil {
		return nil, nil, Resolved{}, err
	}
	return authenticatedResolvedTarget(st, ios, flags, resolved)
}

// authenticatedTarget is authenticatedClient plus the resolved target, for the
// verbs that address a scope rather than the instance. The resolution is the
// same one either way — the hierarchy verbs must not invent a second
// precedence chain.
func authenticatedTarget(ctx context.Context, st *State, ios IO, flags commonFlags) (*Client, AuthArtifact, Resolved, error) {
	resolved, err := Resolve(st, ios.Env, flags.Flags, ios.Workdir)
	if err != nil {
		return nil, nil, Resolved{}, err
	}
	client, artifact, resolved, err := authenticatedResolvedTarget(st, ios, flags, resolved)
	if err != nil {
		return nil, nil, Resolved{}, err
	}
	// Arm lazy name resolution: a dimension becomes an ID when a verb first reads it (#1776).
	return client, artifact, resolveTargetNames(ctx, client, resolved), nil
}

// authenticatedResolvedTarget authenticates against a target whose dimensions
// the caller already resolved and validated. It lets safety-sensitive verbs
// reject malformed scope before trust or session state can change the answer.
// It does not arm name resolution, so it is only called by its wrappers:
// authenticatedTarget and authenticatedNamedTarget (names resolve on read) and
// authenticatedResolvedTargetFor (instance verbs, which address no tenant).
func authenticatedResolvedTarget(st *State, ios IO, flags commonFlags, resolved Resolved) (*Client, AuthArtifact, Resolved, error) {
	instance, err := instanceName(st, resolved)
	if err != nil {
		return nil, nil, Resolved{}, err
	}
	machinePresent := flags.TokenFile != "" || ios.Env.Getenv("HIKYO_TOKEN") != ""
	if machinePresent && flags.Auth != "human" && flags.kinds.Allows(AuthKindMachineCredential) {
		if err := provisionFromEnv(ios, st, instance); err != nil {
			return nil, nil, Resolved{}, err
		}
	}
	entry, err := st.Trust().Lookup(instance)
	if err != nil {
		return nil, nil, Resolved{}, err
	}
	// A URL reference selects an entry; sessions and settings are keyed by its name.
	instance = entry.Name
	sessions, err := st.Sessions()
	if err != nil {
		return nil, nil, Resolved{}, err
	}
	humanSession, humanPresent := sessions[instance]
	selected, err := selectAuthKind(flags.operation, flags.kinds, flags.Auth, humanPresent, machinePresent)
	if err != nil {
		return nil, nil, Resolved{}, err
	}

	if selected == AuthKindMachineCredential {
		token, err := machineToken(ios, flags.TokenFile)
		if err != nil {
			return nil, nil, Resolved{}, err
		}
		artifact := MachineCredential{Origin: entry.Origin, CredentialRef: credentialRef(flags.TokenFile)}
		client, err := NewClient(entry, token)
		if err != nil {
			return nil, nil, Resolved{}, err
		}
		client.machine, client.warn = true, ios.Stderr
		if echo := resolved.Echo(); echo != "" {
			fmt.Fprintf(ios.Stderr, "target: %s [origin %s, artifact machine-credential]\n", echo, entry.Origin)
		}
		return client, artifact, resolved, nil
	}
	if humanSession.Origin != entry.Origin {
		return nil, nil, Resolved{}, failf(ExitRefused,
			"the stored session for %q was established against %s, but the trust store now records %s; log in again",
			instance, humanSession.Origin, entry.Origin)
	}
	human := HumanSession{SessionArtifact: humanSession}
	client, err := NewClient(entry, humanSession.Token)
	if err != nil {
		return nil, nil, Resolved{}, err
	}
	client.warn = ios.Stderr
	// The disclosure echo: the target as given, to stderr, before
	// acting — including which precedence level supplied each dimension.
	if echo := resolved.Echo(); echo != "" {
		fmt.Fprintf(ios.Stderr, "target: %s [origin %s, artifact human-session %s]\n",
			echo, entry.Origin, humanSession.Principal)
	}
	return client, human, resolved, nil
}

// instanceName is the resolved instance reference.
func instanceName(st *State, resolved Resolved) (string, error) {
	instance, err := resolved.Require(DimInstance)
	if err == nil {
		return instance, nil
	}
	// Exactly one established instance is not an ambiguity, so falling
	// back to it is not a silent assumption: it is the only reading. Two
	// or more IS an ambiguity, and ambiguity is a hard error naming what
	// was missing, never a default.
	//
	// The fallback is the TRUST STORE rather than the session file, so
	// that after a logout the answer is "you are not logged in" (exit 3)
	// rather than "no instance" (exit 2). The distinction matters to a
	// script deciding whether to re-authenticate.
	entries, serr := st.Trust().Load()
	if serr != nil {
		return "", serr
	}
	if len(entries) != 1 {
		return "", err
	}
	for k := range entries {
		instance = k
	}
	return instance, nil
}

func (ios IO) readPassword(prompt string) (string, error) {
	if ios.ReadPassword != nil {
		return ios.ReadPassword(prompt)
	}
	session, err := ios.terminalSession()
	if err != nil {
		return "", failf(ExitRefused,
			"this command has to ask for a secret (a password, a code or a value) on an interactive terminal, and this process has none. "+
				"Run it from a terminal, or use --stdin or a file flag where the command offers one. A secret is never taken on argv, "+
				"where `ps`, /proc/*/cmdline and shell history show it: %v", err)
	}
	password, err := session.ReadPassword(prompt)
	if err != nil {
		return "", failf(ExitRefused, "reading the password: %v", err)
	}
	return password, nil
}

func first(vs []string) string {
	if len(vs) == 0 {
		return ""
	}
	return vs[0]
}

func boolString(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
