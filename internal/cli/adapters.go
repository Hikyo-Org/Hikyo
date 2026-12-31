package cli

import (
	"context"
	"encoding/json/v2"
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

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/adapter/awssm"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

type adapterCredentialSource struct {
	stdin bool
	file  string
}

func renderAdapterTargetMutation(out io.Writer, format Format, payload []byte, environmentLabel func(string) string) error {
	var discriminator struct {
		Kind *apigen.AdapterMoveKind `json:"kind"`
	}
	if err := json.Unmarshal(payload, &discriminator); err != nil {
		return failf(ExitInternal, "the server's response did not match the contract: %v", err)
	}
	if discriminator.Kind != nil {
		var move apigen.AdapterMove
		if err := json.Unmarshal(payload, &move); err != nil {
			return failf(ExitInternal, "the server's move response did not match the contract: %v", err)
		}
		return Render(out, format, adapterMoveTable(move))
	}
	var target apigen.AdapterTarget
	if err := json.Unmarshal(payload, &target); err != nil {
		return failf(ExitInternal, "the server's target response did not match the contract: %v", err)
	}
	return Render(out, format, targetTable(apigen.AdapterTargetList{Items: []apigen.AdapterTarget{target}}, environmentLabel))
}

func (s adapterCredentialSource) read(ios IO) ([]byte, error) {
	return s.readPrompt(ios, "Deployment provider credential: ")
}

func (s adapterCredentialSource) readPrompt(ios IO, prompt string) ([]byte, error) {
	if s.stdin && s.file != "" {
		return nil, failf(ExitUsage, "--stdin and --value-file are mutually exclusive")
	}
	var raw []byte
	var err error
	switch {
	case s.stdin:
		raw, err = io.ReadAll(io.LimitReader(ios.Stdin, 4097))
	case s.file != "":
		raw, err = os.ReadFile(s.file)
	default:
		var value string
		value, err = ios.readPassword(prompt)
		raw = []byte(value)
	}
	if err != nil {
		return nil, failf(ExitRefused, "reading adapter credential: %v", err)
	}
	if len(raw) > 4096 {
		return nil, failf(ExitRefused, "adapter credential exceeds 4096 bytes")
	}
	raw = []byte(strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r"))
	if len(raw) == 0 || strings.ContainsAny(string(raw), "\r\n") {
		return nil, failf(ExitRefused, "adapter credential must be one non-empty line")
	}
	return raw, nil
}

// adapterAWSAuth assembles nonsecret workload descriptors from flags. Static
// credentials use the complete raw JSON descriptor through protected input.
type adapterAWSAuth struct {
	mode, roleARN, externalID, region, stsOrigin string
	sessionSeconds                               int
}

func (a *adapterAWSAuth) flags(fs *flag.FlagSet) {
	fs.StringVar(&a.mode, "aws-auth", "", "AWS workload authentication: ambient, assume-role, or web-identity; static uses a protected JSON descriptor without --aws-* flags")
	fs.StringVar(&a.roleARN, "aws-role-arn", "", "IAM role ARN for assume-role or web-identity")
	fs.StringVar(&a.externalID, "aws-external-id", "", "external id for assume-role")
	fs.IntVar(&a.sessionSeconds, "aws-session-seconds", 0, "assumed-role session duration, 900-3600 seconds")
	fs.StringVar(&a.region, "aws-region", "", "AWS region; required for a VPC endpoint or emulator origin")
	fs.StringVar(&a.stsOrigin, "aws-sts-origin", "", "STS endpoint for a VPC endpoint or emulator origin")
}

func (a adapterAWSAuth) set() bool {
	return a.mode != "" || a.roleARN != "" || a.externalID != "" || a.sessionSeconds != 0 || a.region != "" || a.stsOrigin != ""
}

const awsStaticInputHelp = "AWS static credentials require a complete JSON access descriptor via --stdin, --value-file, or the no-echo prompt, without --aws-* flags"

func (a adapterAWSAuth) validateSource(source adapterCredentialSource) error {
	if a.mode == string(awssm.AuthStatic) {
		return failf(ExitUsage, "%s", awsStaticInputHelp)
	}
	if a.set() {
		if a.mode == "" {
			return failf(ExitUsage, "--aws-* flags require --aws-auth")
		}
		if source.stdin || source.file != "" {
			return failf(ExitUsage, "protected JSON credential input cannot be combined with --aws-* flags")
		}
	}
	return nil
}

// credential returns the adapter credential: the assembled AWS descriptor
// when --aws-auth is given, otherwise the raw credential from the source.
func (a adapterAWSAuth) credential(ios IO, source adapterCredentialSource) ([]byte, error) {
	if err := a.validateSource(source); err != nil {
		return nil, err
	}
	if !a.set() {
		return source.read(ios)
	}
	descriptor := awssm.Descriptor{
		Mode: awssm.AuthMode(a.mode), Region: a.region, RoleARN: a.roleARN, ExternalID: a.externalID,
		SessionSeconds: a.sessionSeconds, STSOrigin: a.stsOrigin,
	}
	raw, err := json.Marshal(descriptor, jsonwire.Stable)
	if err != nil {
		return nil, failf(ExitInternal, "encode AWS access descriptor: %v", err)
	}
	if _, err := awssm.ParseDescriptor(string(raw)); err != nil {
		zeroBytes(raw)
		return nil, failf(ExitUsage, "%v", err)
	}
	return raw, nil
}

func adapterBase(org, project string) string {
	return api.PathPrefix + "/orgs/" + url.PathEscape(org) + "/projects/" + url.PathEscape(project)
}

// adapterKeySelection is the CLI's half of the configuration-time key
// selection (#157). Names and patterns resolve server-side at save into the
// explicit key-id subset; nothing here is stored, so a key created later that
// would have matched is not added.
type adapterKeySelection struct {
	names, include, exclude, classification string
}

func (s adapterKeySelection) empty() bool {
	return s.names == "" && s.include == "" && s.exclude == "" && s.classification == ""
}

func (s adapterKeySelection) body() *apigen.AdapterKeySelection {
	if s.empty() {
		return nil
	}
	out := &apigen.AdapterKeySelection{}
	if names := splitAdapterKeys(s.names); len(names) != 0 {
		out.Names = &names
	}
	if include := splitAdapterKeys(s.include); len(include) != 0 {
		out.Include = &include
	}
	if exclude := splitAdapterKeys(s.exclude); len(exclude) != 0 {
		out.Exclude = &exclude
	}
	if s.classification != "" {
		classification := apigen.AdapterKeySelectionClassification(s.classification)
		out.Classification = &classification
	}
	return out
}

func (s *adapterKeySelection) flags(fs *flag.FlagSet) {
	fs.StringVar(&s.names, "names", "", "comma-separated exact key names, resolved to ids at save")
	fs.StringVar(&s.include, "include", "", "comma-separated key-name glob patterns, resolved to ids at save; later keys are not added")
	fs.StringVar(&s.exclude, "exclude", "", "comma-separated key-name glob patterns removed from the pattern selection")
	fs.StringVar(&s.classification, "classification", "", "keep only secret or config keys from the pattern selection")
}

// gitLabTargetFlags are the GitLab-only target options (#159).
type gitLabTargetFlags struct {
	scope                     string
	protected, hidden, expand bool
}

func (g *gitLabTargetFlags) flags(fs *flag.FlagSet) {
	fs.StringVar(&g.scope, "scope", "", "GitLab environment scope (default *; immutable once the target exists)")
	fs.BoolVar(&g.protected, "protected", false, "GitLab: deliver variables as protected (protected branches and tags only)")
	fs.BoolVar(&g.hidden, "hidden", false, "GitLab >= 17.4: create secret-classified variables masked and hidden")
	fs.BoolVar(&g.expand, "expand-variables", false, "GitLab: allow $VAR expansion in values (default: raw, byte-exact)")
}

func (g gitLabTargetFlags) set() bool { return g.scope != "" || g.protected || g.hidden || g.expand }

// gitLabMode reports whether target flags address a GitLab adapter: the
// provider says so, a GitLab destination kind is named, or a GitLab-only
// option is set. GitLab projects and groups are stored as the repository and
// organization destination kinds.
func gitLabMode(provider, kind string, g gitLabTargetFlags) bool {
	return provider == "gitlab" || kind == "project" || kind == "group" || g.set()
}

// adapterProvider reads the adapter's provider so target validation matches the
// routing shape that provider accepts.
func adapterProvider(ctx context.Context, client *Client, base, adapterID string) (string, error) {
	var out apigen.Adapter
	if err := client.Do(ctx, http.MethodGet, base+"/adapters/"+url.PathEscape(adapterID), nil, &out); err != nil {
		return "", err
	}
	return string(out.Provider), nil
}

// adapterTargetInput validates target routing for the adapter's provider. A
// encrypted-webhook target routes to a receiver namespace only: --kind
// organization with --owner, and no repository, environment, or visibility.
func adapterTargetInput(provider, env, kind, owner, repo, destinationEnvironment, visibility, selectedRepositories, prefix, keys string, selection adapterKeySelection, aws adapterAWSDestination, gitlab *gitLabTargetFlags) (apigen.AdapterTargetInput, error) {
	ids := splitAdapterKeys(keys)
	if env == "" || kind == "" || owner == "" || (len(ids) == 0 && selection.empty()) {
		return apigen.AdapterTargetInput{}, failf(ExitUsage, "target requires --env, --kind, --owner, and keys via --keys, --names, --include, or --classification")
	}
	if gitlab != nil {
		if aws.secret != "" || aws.kmsKey != "" {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "GitLab targets refuse AWS routing flags")
		}
		return gitLabTargetInput(env, kind, owner, repo, destinationEnvironment, visibility, selectedRepositories, prefix, ids, selection, *gitlab)
	}
	repositoryIDs, err := splitAdapterRepositoryIDs(selectedRepositories)
	if err != nil {
		return apigen.AdapterTargetInput{}, err
	}
	encrypted := provider == string(adapter.EncryptedWebhookProvider)
	if encrypted && kind != "organization" {
		return apigen.AdapterTargetInput{}, failf(ExitUsage, "encrypted-webhook target takes --kind organization and --owner <receiver namespace> only")
	}
	switch kind {
	case "repository":
		if repo == "" || destinationEnvironment != "" || visibility != "" || len(repositoryIDs) != 0 {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "repository target requires --repo and refuses environment/visibility routing")
		}
	case "organization":
		if encrypted {
			if repo != "" || destinationEnvironment != "" || visibility != "" || len(repositoryIDs) != 0 {
				return apigen.AdapterTargetInput{}, failf(ExitUsage, "encrypted-webhook target takes --kind organization and --owner <receiver namespace> only")
			}
			break
		}
		if repo != "" || destinationEnvironment != "" || (visibility != "all" && visibility != "private" && visibility != "selected") {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "organization target requires --visibility all|private|selected and refuses --repo/--destination-environment")
		}
		if (visibility == "selected") != (len(repositoryIDs) != 0) {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "--selected-repository-ids is required exactly for selected visibility")
		}
	case "environment":
		if repo == "" || destinationEnvironment == "" || visibility != "" || len(repositoryIDs) != 0 {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "environment target requires --repo and --destination-environment and refuses visibility routing")
		}
	case "json-object", "per-key":
		if repo != "" || destinationEnvironment != "" || visibility != "" || len(repositoryIDs) != 0 {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "AWS Secrets Manager targets take --secret and --kms-key, not repository or visibility routing")
		}
		if kind == "json-object" && aws.secret == "" {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "json-object target requires --secret <secret-name>")
		}
		repo, destinationEnvironment = aws.secret, aws.kmsKey
	case "workers-script":
		if repo == "" || destinationEnvironment != "" || visibility != "" || len(repositoryIDs) != 0 {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "workers-script target requires --account and --script and refuses environment/visibility routing")
		}
	case "pages-project":
		if repo == "" || (destinationEnvironment != "preview" && destinationEnvironment != "production") || visibility != "" || len(repositoryIDs) != 0 {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "pages-project target requires --account, --pages-project and --destination-environment preview|production")
		}
	default:
		return apigen.AdapterTargetInput{}, failf(ExitUsage, "--kind must be repository, organization, environment, workers-script, pages-project, json-object, or per-key")
	}
	if kind != "json-object" && kind != "per-key" && (aws.secret != "" || aws.kmsKey != "") {
		return apigen.AdapterTargetInput{}, failf(ExitUsage, "--secret and --kms-key apply only to json-object and per-key targets")
	}
	out := apigen.AdapterTargetInput{EnvironmentId: apigen.ID(env), DestinationKind: apigen.AdapterDestinationKind(kind), DestinationOwner: owner, DestinationName: repo, DestinationEnvironment: destinationEnvironment, Visibility: apigen.AdapterTargetInputVisibility(visibility), SelectedRepositoryIds: repositoryIDs, NamePrefix: prefix, KeyIds: []apigen.ID{}, KeySelection: selection.body()}
	for _, id := range ids {
		out.KeyIds = append(out.KeyIds, apigen.ID(id))
	}
	return out, nil
}

func gitLabTargetInput(env, kind, owner, repo, destinationEnvironment, visibility, selectedRepositories, prefix string, ids []string, selection adapterKeySelection, g gitLabTargetFlags) (apigen.AdapterTargetInput, error) {
	if destinationEnvironment != "" || visibility != "" || selectedRepositories != "" {
		return apigen.AdapterTargetInput{}, failf(ExitUsage, "GitLab targets refuse GitHub routing flags; use --scope for the environment scope")
	}
	var destinationKind apigen.AdapterDestinationKind
	switch kind {
	case "project", "repository":
		if repo == "" {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "GitLab project target requires --owner NAMESPACE and --repo PROJECT")
		}
		destinationKind = apigen.AdapterDestinationKind("repository")
	case "group", "organization":
		if repo != "" {
			return apigen.AdapterTargetInput{}, failf(ExitUsage, "GitLab group target takes only --owner GROUP/PATH")
		}
		destinationKind = apigen.AdapterDestinationKind("organization")
	default:
		return apigen.AdapterTargetInput{}, failf(ExitUsage, "GitLab --kind must be project or group")
	}
	scope := g.scope
	out := apigen.AdapterTargetInput{
		EnvironmentId: apigen.ID(env), DestinationKind: destinationKind, DestinationOwner: owner, DestinationName: repo,
		Visibility: apigen.AdapterTargetInputVisibility(""), SelectedRepositoryIds: []int64{}, NamePrefix: prefix,
		KeyIds: []apigen.ID{}, KeySelection: selection.body(),
		DestinationScope: &scope, VariableProtected: &g.protected, VariableHidden: &g.hidden, VariableExpand: &g.expand,
	}
	for _, id := range ids {
		out.KeyIds = append(out.KeyIds, apigen.ID(id))
	}
	return out, nil
}

// adapterAWSDestination carries the AWS-only routing flags: the json-object
// secret name or per-key path prefix, and the optional customer KMS key.
type adapterAWSDestination struct {
	secret, kmsKey string
}

func (a *adapterAWSDestination) flags(fs *flag.FlagSet) {
	fs.StringVar(&a.secret, "secret", "", "AWS json-object secret name, or per-key path prefix ending in /")
	fs.StringVar(&a.kmsKey, "kms-key", "", "customer KMS key id, ARN, or alias for secrets Hikyo creates")
}

// kvAddressing maps --mount/--path onto the repository destination a
// Vault/OpenBao KV target rides: owner is the mount, name is the path prefix.
// Mixing spellings would make one of them lie, so it is refused.
func kvAddressing(kind, owner, repo *string, mount, kvPath, destinationEnvironment, visibility, selectedRepositories string) error {
	if mount == "" && kvPath == "" {
		return nil
	}
	if *owner != "" || *repo != "" || destinationEnvironment != "" || visibility != "" || selectedRepositories != "" || (*kind != "" && *kind != "repository") {
		return failf(ExitUsage, "--mount/--path address a Vault/OpenBao KV target and refuse --owner, --repo, and GitHub routing flags")
	}
	if mount == "" || kvPath == "" {
		return failf(ExitUsage, "a Vault/OpenBao KV target requires both --mount and --path")
	}
	*kind, *owner, *repo = "repository", mount, kvPath
	return nil
}

func splitAdapterRepositoryIDs(raw string) ([]int64, error) {
	if strings.TrimSpace(raw) == "" {
		return []int64{}, nil
	}
	seen := map[int64]bool{}
	var out []int64
	for _, part := range strings.Split(raw, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id <= 0 || seen[id] {
			return nil, failf(ExitUsage, "--selected-repository-ids must be unique positive numeric GitHub repository ids")
		}
		seen[id] = true
		out = append(out, id)
	}
	slices.Sort(out)
	return out, nil
}

func splitAdapterKeys(raw string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		id := strings.TrimSpace(part)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func moveEnvironmentIDs(move apigen.AdapterMove) []string {
	environments := make([]string, 0, len(move.Targets))
	for _, target := range move.Targets {
		environments = append(environments, string(target.EnvironmentId))
	}
	return environments
}

func runAdapterCeremony(ctx context.Context, ios IO, client *Client, st *State, artifact AuthArtifact, base, adapterID, operation string, additional ...string) error {
	session, err := requireHumanSession("adapter reauthentication", artifact)
	if err != nil {
		return err
	}
	// Command tests and embedded callers may deliberately omit the browser
	// adapter. The shipped binary always supplies it; omission keeps this
	// transport seam injectable without launching a real browser in tests.
	if ios.OpenURL == nil {
		return nil
	}
	environments := append([]string(nil), additional...)
	if adapterID != "" {
		var current apigen.Adapter
		if err := client.Do(ctx, http.MethodGet, base+"/adapters/"+url.PathEscape(adapterID), nil, &current); err != nil {
			return err
		}
		for _, target := range current.Targets {
			environments = append(environments, string(target.EnvironmentId))
		}
	}
	slices.Sort(environments)
	environments = slices.Compact(environments)
	if len(environments) == 0 {
		return failf(ExitRefused, "adapter reauthentication requires at least one target environment")
	}
	open, err := browserOnlyOpener(ios, client.Entry.Name, operation)
	if err != nil {
		return err
	}
	return runCLIAdapterReauth(ctx, client, st, session, operation, environments, open)
}

func runAdapter(ctx context.Context, ios IO, args []string) error {
	// Refuse the removed identifier flag before parsing can echo its value or
	// authentication/ceremony can perform HTTP. Accept neither spelling, even
	// an empty value or a combination with a different auth mode.
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if name == "--aws-access-key-id" || name == "-aws-access-key-id" {
			return failf(ExitUsage, "%s", awsStaticInputHelp)
		}
	}
	sub, rest, err := subverb("adapter", args, "create", "list", "show", "update", "delete", "credential", "target", "adopt", "plan", "sync", "test", "webhook")
	if err != nil {
		return err
	}
	switch sub {
	case "credential":
		return runAdapterCredential(ctx, ios, rest)
	case "target":
		return runAdapterTarget(ctx, ios, rest)
	case "adopt":
		return runAdapterAdopt(ctx, ios, rest)
	case "plan", "sync", "test":
		return runAdapterAction(ctx, ios, sub, rest)
	case "webhook":
		return runAdapterWebhook(ios, rest)
	}
	var format, provider, origin, target, moveID, kind, owner, repo, destinationEnvironment, visibility, selectedRepositories, prefix, keys, mount, kvPath string
	var keepRemote, cancelMove, allowEnvironmentCreate, allowPersonalToken bool
	var source adapterCredentialSource
	var selection adapterKeySelection
	var awsDestination adapterAWSDestination
	var awsAuth adapterAWSAuth
	var spkiPin, caBundleFile string
	var gitlab gitLabTargetFlags
	var targetFlagSet *flag.FlagSet
	st, flags, err := parseCommon("adapter "+sub, ios, rest, func(fs *flag.FlagSet) {
		targetFlagSet = fs
		fs.StringVar(&format, "o", "table", "output format: table or json")
		if sub == "create" || sub == "update" {
			fs.StringVar(&origin, "origin", "", "Forgejo origin, GitHub API base URL (GHES: https://HOST/api/v3), an instance-admin encrypted-webhook origin, https://api.cloudflare.com, AWS Secrets Manager endpoint, GitLab base URL, or Vault/OpenBao address with optional /namespace")
		}
		if sub == "create" {
			fs.BoolVar(&allowEnvironmentCreate, "create-environment", false, "consent to create a missing GitHub environment; requires Administration:write")
			fs.StringVar(&provider, "provider", "forgejo", "forgejo, github-actions, encrypted-webhook, cloudflare, vault-kv, aws-secrets-manager, or gitlab")
			fs.StringVar(&spkiPin, "spki-pin", "", "GitLab: base64(sha256(SubjectPublicKeyInfo)) the server must present")
			fs.StringVar(&caBundleFile, "ca-bundle-file", "", "GitLab: PEM file of extra trust anchors for a self-hosted instance")
			fs.BoolVar(&allowPersonalToken, "allow-personal-token", false, "GitLab: accept a personal access token, which can act as its owner everywhere they have access (refused by default)")
		}
		if sub == "update" {
			fs.StringVar(&target, "target", "", "target id to mutate")
			fs.StringVar(&moveID, "move", "", "attention-required move id to resume")
			fs.BoolVar(&cancelMove, "cancel-move", false, "cancel the move and reconverge the old route")
		}
		if sub == "create" || sub == "update" {
			fs.StringVar(&kind, "kind", "", "repository, organization, environment, workers-script, pages-project, json-object, per-key, project, or group")
			fs.StringVar(&owner, "owner", "", "provider owner, GitLab namespace or group path, organization, or AWS account id (encrypted-webhook: receiver namespace)")
			fs.StringVar(&owner, "account", "", "Cloudflare account id (alias of --owner)")
			fs.StringVar(&repo, "repo", "", "provider repository or GitLab project path")
			fs.StringVar(&mount, "mount", "", "Vault/OpenBao KV v2 mount path (vault-kv; implies --kind repository)")
			fs.StringVar(&kvPath, "path", "", "Vault/OpenBao KV path prefix under the mount (vault-kv)")
			fs.StringVar(&repo, "script", "", "Cloudflare Workers script name (alias of --repo)")
			fs.StringVar(&repo, "pages-project", "", "Cloudflare Pages project name (alias of --repo)")
			fs.StringVar(&destinationEnvironment, "destination-environment", "", "GitHub Actions environment name, or Pages environment preview|production")
			fs.StringVar(&visibility, "visibility", "", "GitHub organization visibility: all, private, or selected")
			fs.StringVar(&selectedRepositories, "selected-repository-ids", "", "comma-separated GitHub numeric repository ids")
			fs.StringVar(&prefix, "prefix", "", "structural name prefix")
			fs.StringVar(&keys, "keys", "", "comma-separated key names or IDs")
			selection.flags(fs)
			gitlab.flags(fs)
			awsDestination.flags(fs)
		}
		if sub == "create" || sub == "update" {
			fs.BoolVar(&source.stdin, "stdin", false, "read credential from stdin")
			fs.StringVar(&source.file, "value-file", "", "read credential from file")
			awsAuth.flags(fs)
		}
		if sub == "delete" || sub == "update" {
			fs.BoolVar(&keepRemote, "keep-remote", false, "release custody without deleting remote names")
		}
	})
	if err != nil {
		return err
	}
	if err := awsAuth.validateSource(source); err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	switch sub {
	case "show", "update", "delete":
		if len(flags.positionals) != 1 {
			return failf(ExitUsage, "usage: hikyo adapter %s <adapter> ...", sub)
		}
	default:
		if err := flags.checkNoPositionals("adapter " + sub); err != nil {
			return err
		}
	}
	if sub == "create" && origin == "" && provider == "cloudflare" {
		origin = "https://api.cloudflare.com"
	}
	if sub == "create" && origin == "" {
		return failf(ExitUsage, "adapter create requires --origin")
	}
	if err := kvAddressing(&kind, &owner, &repo, mount, kvPath, destinationEnvironment, visibility, selectedRepositories); err != nil {
		return err
	}
	if sub == "create" && provider == "vault-kv" && (kind != "repository" || destinationEnvironment != "" || visibility != "") {
		return failf(ExitUsage, "vault-kv targets take --mount and --path")
	}
	if sub == "update" {
		targetFields := kind != "" || owner != "" || repo != "" || destinationEnvironment != "" || visibility != "" || selectedRepositories != "" || prefix != "" || keys != "" || !selection.empty() || flags.Env != "" || gitlab.set() || awsDestination.secret != "" || awsDestination.kmsKey != ""
		credentialFields := source.stdin || source.file != "" || awsAuth.set()
		if cancelMove {
			if moveID == "" || target != "" || origin != "" || targetFields || credentialFields || keepRemote {
				return failf(ExitUsage, "--cancel-move requires only --move <id>")
			}
		} else {
			if target != "" && (origin != "" || credentialFields) {
				return failf(ExitUsage, "adapter update refuses mixing --target with adapter-level origin or credential fields")
			}
			if target == "" && targetFields {
				return failf(ExitUsage, "target mutation fields require --target")
			}
			if target != "" && !targetFields {
				return failf(ExitUsage, "target update requires the full target fields including --keys")
			}
			if target == "" && origin == "" {
				return failf(ExitUsage, "adapter update requires --origin or --target")
			}
			if moveID != "" && keepRemote {
				return failf(ExitUsage, "--keep-remote applies only when starting a move, not when resuming --move")
			}
		}
	}
	client, artifact, resolved, err := authenticatedTarget(ctx, st, ios, flags)
	if err != nil {
		return err
	}
	org, err := resolved.Require(DimOrg)
	if err != nil {
		return err
	}
	project, err := resolved.Require(DimProject)
	if err != nil {
		return err
	}
	base := adapterBase(org, project)
	if keys, err = resolveKeyList(ctx, client, base+"/keys", keys); err != nil {
		return err
	}
	adapterID := flags.positional()
	var selectedMove apigen.AdapterMove
	if sub == "update" && moveID != "" {
		if err := client.Do(ctx, http.MethodGet, base+"/adapter-moves/"+url.PathEscape(moveID), nil, &selectedMove); err != nil {
			return err
		}
		if string(selectedMove.AdapterId) != adapterID {
			return failf(ExitRefused, "move %s belongs to adapter %s, not %s", moveID, selectedMove.AdapterId, adapterID)
		}
	}
	switch sub {
	case "list":
		var out apigen.AdapterList
		if err := client.Do(ctx, http.MethodGet, base+"/adapters", nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, adapterListTable(out))
	case "show":
		var out apigen.Adapter
		if err := client.Do(ctx, http.MethodGet, base+"/adapters/"+url.PathEscape(adapterID), nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, adapterDetailTable(out))
	case "create":
		canonicalProvider, err := adapter.ParseProvider(provider)
		if err != nil {
			return failf(ExitUsage, "--provider must be forgejo, github-actions, gitlab, encrypted-webhook, cloudflare, vault-kv, or aws-secrets-manager")
		}
		provider = string(canonicalProvider)
		awsKind := kind == "json-object" || kind == "per-key"
		if (provider == string(adapter.AWSSecretsManagerProvider)) != awsKind {
			return failf(ExitUsage, "aws-secrets-manager takes exactly the json-object and per-key kinds")
		}
		if awsAuth.set() && provider != string(adapter.AWSSecretsManagerProvider) {
			return failf(ExitUsage, "--aws-* flags apply only to aws-secrets-manager")
		}
		if cloudflareKind := kind == "workers-script" || kind == "pages-project"; cloudflareKind != (provider == "cloudflare") {
			return failf(ExitUsage, "--provider cloudflare takes exactly --kind workers-script or pages-project")
		}
		if provider != "gitlab" && (spkiPin != "" || caBundleFile != "" || allowPersonalToken || gitlab.set()) {
			return failf(ExitUsage, "--spki-pin, --ca-bundle-file, --allow-personal-token, --scope, --protected, --hidden, and --expand-variables require --provider gitlab")
		}
		envID, err := resolved.Require(DimEnv)
		if err != nil {
			return err
		}
		var gitlabInput *gitLabTargetFlags
		if provider == "gitlab" {
			gitlabInput = &gitlab
		}
		input, err := adapterTargetInput(provider, envID, kind, owner, repo, destinationEnvironment, visibility, selectedRepositories, prefix, keys, selection, awsDestination, gitlabInput)
		if err != nil {
			return err
		}
		var caBundle string
		if caBundleFile != "" {
			raw, err := os.ReadFile(caBundleFile)
			if err != nil {
				return failf(ExitUsage, "--ca-bundle-file: %v", err)
			}
			caBundle = string(raw)
		}
		if allowEnvironmentCreate && (provider != "github-actions" || kind != "environment") {
			return failf(ExitUsage, "--create-environment requires a GitHub environment target")
		}
		input.AllowEnvironmentCreate = &allowEnvironmentCreate
		if err := runAdapterCeremony(ctx, ios, client, st, artifact, base, "", "adapter.configure", envID); err != nil {
			return err
		}
		credential, err := awsAuth.credential(ios, source)
		if err != nil {
			return err
		}
		defer zeroBytes(credential)
		var out apigen.Adapter
		request := apigen.CreateAdapterRequest{Provider: apigen.AdapterProvider(provider), Origin: origin, Credential: string(credential), Target: input}
		if provider == "gitlab" {
			request.SpkiPin, request.CaBundle, request.AllowPersonalToken = &spkiPin, &caBundle, &allowPersonalToken
		}
		if err := client.Do(ctx, http.MethodPost, base+"/adapters", request, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, adapterListTable(apigen.AdapterList{Items: []apigen.Adapter{out}}))
	case "delete":
		var out apigen.AdapterTeardown
		path := base + "/adapters/" + url.PathEscape(adapterID)
		if keepRemote {
			path += "?keep_remote=true"
		}
		if err := client.Do(ctx, http.MethodDelete, path, nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, teardownTable(out))
	case "update":
		if cancelMove {
			if err := runAdapterCeremony(ctx, ios, client, st, artifact, base, "", "adapter.configure", moveEnvironmentIDs(selectedMove)...); err != nil {
				return err
			}
			var out apigen.AdapterMove
			if err := client.Do(ctx, http.MethodDelete, base+"/adapter-moves/"+url.PathEscape(moveID), nil, &out); err != nil {
				return err
			}
			return Render(ios.Stdout, f, adapterMoveTable(out))
		}
		if target == "" {
			// The server asks for every active target's environment to start
			// an origin move, and for the move's own to resume one.
			ceremonyAdapter, ceremonyEnvs := adapterID, []string(nil)
			if moveID != "" {
				ceremonyAdapter, ceremonyEnvs = "", moveEnvironmentIDs(selectedMove)
			}
			if err := runAdapterCeremony(ctx, ios, client, st, artifact, base, ceremonyAdapter, "adapter.configure", ceremonyEnvs...); err != nil {
				return err
			}
			if moveID != "" && string(selectedMove.Kind) != "origin" {
				return failf(ExitRefused, "move %s is not an origin move", moveID)
			}
			credential, err := awsAuth.credential(ios, source)
			if err != nil {
				return err
			}
			defer zeroBytes(credential)
			var out apigen.AdapterMove
			path := base + "/adapters/" + url.PathEscape(adapterID)
			var body any = apigen.UpdateAdapterOriginRequest{Origin: origin, Credential: string(credential), KeepRemote: &keepRemote}
			if moveID != "" {
				path = base + "/adapter-moves/" + url.PathEscape(moveID)
				body = resumeAdapterOriginBody(origin, credential)
			}
			if err := client.Do(ctx, http.MethodPatch, path, body, &out); err != nil {
				return err
			}
			return Render(ios.Stdout, f, adapterMoveTable(out))
		}
		envID, err := resolved.Require(DimEnv)
		if err != nil {
			return err
		}
		provider, err := adapterProvider(ctx, client, base, adapterID)
		if err != nil {
			return err
		}
		var gitlabInput *gitLabTargetFlags
		if gitLabMode(provider, kind, gitlab) {
			gitlabInput = &gitlab
		}
		input, err := adapterTargetInput(provider, envID, kind, owner, repo, destinationEnvironment, visibility, selectedRepositories, prefix, keys, selection, awsDestination, gitlabInput)
		if err != nil {
			return err
		}
		if moveID != "" && (string(selectedMove.Kind) != "target" || len(selectedMove.Targets) != 1 || string(selectedMove.Targets[0].TargetId) != target) {
			return failf(ExitRefused, "move %s is not the pending move for target %s", moveID, target)
		}
		var out apigen.AdapterMove
		path := base + "/adapter-moves/" + url.PathEscape(moveID)
		var body any = resumeAdapterTargetBody(target, input)
		if moveID != "" {
			// The moving target is not listed as active, so name its environment.
			if err := runAdapterCeremony(ctx, ios, client, st, artifact, base, adapterID, "adapter.configure", string(input.EnvironmentId)); err != nil {
				return err
			}
		} else {
			var current apigen.AdapterTargetDetail
			if err := client.Do(ctx, http.MethodGet, base+"/adapter-targets/"+url.PathEscape(target), nil, &current); err != nil {
				return err
			}
			if input.EnvironmentId != current.Target.EnvironmentId {
				return failf(ExitRefused, "target environment is immutable; remove and add the target")
			}
			gitLabTarget := current.Target.DestinationScope != nil && *current.Target.DestinationScope != ""
			if gitLabTarget && gitlabInput == nil {
				// A GitLab target is updated with GitLab semantics even when
				// named by its stored kind (repository or organization).
				if input, err = adapterTargetInput(provider, envID, kind, owner, repo, destinationEnvironment, visibility, selectedRepositories, prefix, keys, selection, awsDestination, &gitlab); err != nil {
					return err
				}
			}
			if gitLabTarget {
				specified := map[string]bool{}
				targetFlagSet.Visit(func(f *flag.Flag) { specified[f.Name] = true })
				if !specified["protected"] {
					input.VariableProtected = current.Target.VariableProtected
				}
				if !specified["hidden"] {
					input.VariableHidden = current.Target.VariableHidden
				}
				if !specified["expand-variables"] {
					input.VariableExpand = current.Target.VariableExpand
				}
				if !specified["scope"] {
					input.DestinationScope = current.Target.DestinationScope
				}
			}
			existing := make([]string, 0, len(current.Mapping))
			for _, mapping := range current.Mapping {
				existing = append(existing, string(mapping.KeyId))
			}
			widened := false
			for _, id := range input.KeyIds {
				if !slices.Contains(existing, string(id)) {
					widened = true
					break
				}
			}
			destinationChanged := input.DestinationKind != current.Target.DestinationKind || input.DestinationOwner != current.Target.DestinationOwner || input.DestinationName != current.Target.DestinationName || input.DestinationEnvironment != current.Target.DestinationEnvironment
			unprotected := current.Target.VariableProtected != nil && *current.Target.VariableProtected && (input.VariableProtected == nil || !*input.VariableProtected)
			unhidden := current.Target.VariableHidden != nil && *current.Target.VariableHidden && (input.VariableHidden == nil || !*input.VariableHidden)
			full := destinationChanged || unprotected || unhidden || input.NamePrefix != current.Target.NamePrefix || widened || adapter.RecipientSetNeedsCeremony(string(current.Target.Visibility), current.Target.SelectedRepositoryIds, string(input.Visibility), input.SelectedRepositoryIds)
			if full {
				if err := runAdapterCeremony(ctx, ios, client, st, artifact, base, adapterID, "adapter.configure"); err != nil {
					return err
				}
			}
			if !destinationChanged && keepRemote {
				return failf(ExitUsage, "--keep-remote applies only to a destination move")
			}
			path = base + "/adapter-targets/" + url.PathEscape(target)
			body = apigen.UpdateAdapterTargetRequest{EnvironmentId: input.EnvironmentId, DestinationKind: input.DestinationKind, DestinationOwner: input.DestinationOwner, DestinationName: input.DestinationName, DestinationEnvironment: input.DestinationEnvironment, Visibility: apigen.UpdateAdapterTargetRequestVisibility(input.Visibility), SelectedRepositoryIds: input.SelectedRepositoryIds, NamePrefix: input.NamePrefix, KeyIds: input.KeyIds, ExpectedGeneration: current.Target.Generation, KeepRemote: &keepRemote, DestinationScope: input.DestinationScope, VariableProtected: input.VariableProtected, VariableHidden: input.VariableHidden, VariableExpand: input.VariableExpand}
			var response []byte
			if err := client.Do(ctx, http.MethodPatch, path, body, &response); err != nil {
				return err
			}
			return renderAdapterTargetMutation(ios.Stdout, f, response, environmentLabeler(ctx, client, base, f))
		}
		if err := client.Do(ctx, http.MethodPatch, path, body, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, adapterMoveTable(out))
	}
	return failf(ExitInternal, "unhandled adapter verb")
}

func runAdapterCredential(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("adapter credential", args, "set", "revoke")
	if err != nil {
		return err
	}
	var adapterID, moveID string
	var source adapterCredentialSource
	var awsAuth adapterAWSAuth
	var abandonCleanup bool
	st, flags, err := parseCommon("adapter credential "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&adapterID, "adapter", "", "adapter id")
		if sub == "set" {
			fs.StringVar(&moveID, "move", "", "attention-required origin move id to resume")
			fs.BoolVar(&source.stdin, "stdin", false, "read credential from stdin")
			fs.StringVar(&source.file, "value-file", "", "read credential from file")
			awsAuth.flags(fs)
		}
		if sub == "revoke" {
			fs.BoolVar(&abandonCleanup, "abandon-cleanup", false, "clear the credential even while scrubs or route moves still need it")
		}
	})
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("adapter credential " + sub); err != nil {
		return err
	}
	if err := awsAuth.validateSource(source); err != nil {
		return err
	}
	if adapterID == "" {
		return failf(ExitUsage, "adapter credential %s requires --adapter", sub)
	}
	client, artifact, resolved, err := authenticatedTarget(ctx, st, ios, flags)
	if err != nil {
		return err
	}
	org, err := resolved.Require(DimOrg)
	if err != nil {
		return err
	}
	project, err := resolved.Require(DimProject)
	if err != nil {
		return err
	}
	path := adapterBase(org, project) + "/adapters/" + url.PathEscape(adapterID) + "/credential"
	if sub == "revoke" {
		if abandonCleanup {
			if err := requireCleanupAbandon(ctx, client); err != nil {
				return err
			}
			path += "?abandon_cleanup=true"
		}
		return client.Do(ctx, http.MethodDelete, path, nil, nil)
	}
	base := adapterBase(org, project)
	// Resuming a move is a configure of the move's environments; its targets are
	// moving, so the adapter does not list them.
	var move apigen.AdapterMove
	ceremonyAdapter, operation, ceremonyEnvs := adapterID, "adapter.credential-set", []string(nil)
	if moveID != "" {
		if err := client.Do(ctx, http.MethodGet, base+"/adapter-moves/"+url.PathEscape(moveID), nil, &move); err != nil {
			return err
		}
		if string(move.AdapterId) != adapterID || string(move.Kind) != "origin" || move.PendingOrigin == "" {
			return failf(ExitRefused, "move %s is not a pending origin move for adapter %s", moveID, adapterID)
		}
		ceremonyAdapter, operation, ceremonyEnvs = "", "adapter.configure", moveEnvironmentIDs(move)
	}
	if err := runAdapterCeremony(ctx, ios, client, st, artifact, base, ceremonyAdapter, operation, ceremonyEnvs...); err != nil {
		return err
	}
	credential, err := awsAuth.credential(ios, source)
	if err != nil {
		return err
	}
	defer zeroBytes(credential)
	if moveID != "" {
		var out apigen.AdapterMove
		if err := client.Do(ctx, http.MethodPatch, base+"/adapter-moves/"+url.PathEscape(moveID), resumeAdapterOriginBody(move.PendingOrigin, credential), &out); err != nil {
			return err
		}
		return Render(ios.Stdout, FormatTable, adapterMoveTable(out))
	}
	return client.Do(ctx, http.MethodPut, path, apigen.SetAdapterCredentialRequest{Credential: string(credential)}, nil)
}

// abandonCleanupRevision is the first API revision whose credential revocations
// read abandon_cleanup. An older server ignores the parameter and clears the
// credential without recording what was abandoned (#1039).
const abandonCleanupRevision = 26

func requireCleanupAbandon(ctx context.Context, client *Client) error {
	meta, err := client.Meta(ctx)
	if err != nil {
		return err
	}
	if meta.ApiRevision < abandonCleanupRevision {
		return failf(ExitRefused, "this instance is running %s (API revision %d) and does not record an abandoned cleanup, which needs revision %d. Upgrade the server.",
			meta.ServerVersion, meta.ApiRevision, abandonCleanupRevision)
	}
	return nil
}

func resumeAdapterOriginBody(origin string, credential []byte) apigen.ResumeAdapterMoveRequest {
	var body apigen.ResumeAdapterMoveRequest
	_ = body.FromResumeAdapterOriginMoveRequest(apigen.ResumeAdapterOriginMoveRequest{Origin: origin, Credential: string(credential)})
	return body
}

func resumeAdapterTargetBody(targetID string, input apigen.AdapterTargetInput) apigen.ResumeAdapterMoveRequest {
	var body apigen.ResumeAdapterMoveRequest
	_ = body.FromResumeAdapterTargetMoveRequest(apigen.ResumeAdapterTargetMoveRequest{
		TargetId: targetID, EnvironmentId: input.EnvironmentId, DestinationKind: input.DestinationKind,
		DestinationOwner: input.DestinationOwner, DestinationName: input.DestinationName, DestinationEnvironment: input.DestinationEnvironment,
		Visibility: apigen.ResumeAdapterTargetMoveRequestVisibility(input.Visibility), SelectedRepositoryIds: input.SelectedRepositoryIds,
		NamePrefix: input.NamePrefix, KeyIds: input.KeyIds,
	})
	return body
}

func runAdapterTarget(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("adapter target", args, "add", "list", "show", "remove", "pause", "resume")
	if err != nil {
		return err
	}
	var adapterID, format, kind, owner, repo, destinationEnvironment, visibility, selectedRepositories, prefix, keys, outFormat, mount, kvPath string
	var keep, allowEnvironmentCreate bool
	var selection adapterKeySelection
	var gitlab gitLabTargetFlags
	var awsDestination adapterAWSDestination
	st, flags, err := parseCommon("adapter target "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&adapterID, "adapter", "", "adapter id")
		fs.StringVar(&outFormat, "o", "table", "output format: table or json")
		if sub == "show" {
			fs.StringVar(&format, "format", "detail", "detail or workflow")
		}
		if sub == "add" {
			fs.BoolVar(&allowEnvironmentCreate, "create-environment", false, "consent to create a missing GitHub environment; requires Administration:write")
			fs.StringVar(&kind, "kind", "", "repository, organization, environment, workers-script, pages-project, json-object, per-key, project, or group")
			fs.StringVar(&owner, "owner", "", "provider owner, GitLab namespace or group path, organization, or AWS account id (encrypted-webhook: receiver namespace)")
			fs.StringVar(&owner, "account", "", "Cloudflare account id (alias of --owner)")
			fs.StringVar(&repo, "repo", "", "provider repository or GitLab project path")
			fs.StringVar(&mount, "mount", "", "Vault/OpenBao KV v2 mount path (vault-kv; implies --kind repository)")
			fs.StringVar(&kvPath, "path", "", "Vault/OpenBao KV path prefix under the mount (vault-kv)")
			fs.StringVar(&repo, "script", "", "Cloudflare Workers script name (alias of --repo)")
			fs.StringVar(&repo, "pages-project", "", "Cloudflare Pages project name (alias of --repo)")
			fs.StringVar(&destinationEnvironment, "destination-environment", "", "GitHub Actions environment name, or Pages environment preview|production")
			fs.StringVar(&visibility, "visibility", "", "GitHub organization visibility: all, private, or selected")
			fs.StringVar(&selectedRepositories, "selected-repository-ids", "", "comma-separated GitHub numeric repository ids")
			fs.StringVar(&prefix, "prefix", "", "structural prefix")
			fs.StringVar(&keys, "keys", "", "comma-separated key names or IDs")
			selection.flags(fs)
			gitlab.flags(fs)
			awsDestination.flags(fs)
		}
		if sub == "remove" {
			fs.BoolVar(&keep, "keep-remote", false, "release custody without deleting remote names")
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(outFormat)
	if err != nil {
		return err
	}
	if sub == "show" || sub == "remove" || sub == "pause" || sub == "resume" {
		if len(flags.positionals) != 1 {
			return failf(ExitUsage, "adapter target %s takes one positional target", sub)
		}
	} else if err := flags.checkNoPositionals("adapter target " + sub); err != nil {
		return err
	}
	if (sub == "add" || sub == "list") && adapterID == "" {
		return failf(ExitUsage, "adapter target %s requires --adapter", sub)
	}
	if err := kvAddressing(&kind, &owner, &repo, mount, kvPath, destinationEnvironment, visibility, selectedRepositories); err != nil {
		return err
	}
	prepared, err := prepareScopedTarget(ctx, st, ios, flags)
	if err != nil {
		return err
	}
	client, artifact, base := prepared.client, prepared.artifact, prepared.base
	if sub == "add" { // key IDs go to the project-level target body
		if keys, err = resolveKeyList(ctx, client, base+"/keys", keys); err != nil {
			return err
		}
	}
	switch sub {
	case "list":
		var out apigen.AdapterTargetList
		if err := client.Do(ctx, http.MethodGet, base+"/adapters/"+url.PathEscape(adapterID)+"/targets", nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, targetTable(out, environmentLabeler(ctx, client, base, f)))
	case "add":
		envID := prepared.environment
		provider, err := adapterProvider(ctx, client, base, adapterID)
		if err != nil {
			return err
		}
		if err := runAdapterCeremony(ctx, ios, client, st, artifact, base, adapterID, "adapter.configure", envID); err != nil {
			return err
		}
		var gitlabInput *gitLabTargetFlags
		if gitLabMode(provider, kind, gitlab) {
			gitlabInput = &gitlab
		}
		input, err := adapterTargetInput(provider, envID, kind, owner, repo, destinationEnvironment, visibility, selectedRepositories, prefix, keys, selection, awsDestination, gitlabInput)
		if err != nil {
			return err
		}
		if allowEnvironmentCreate && kind != "environment" {
			return failf(ExitUsage, "--create-environment requires an environment target")
		}
		input.AllowEnvironmentCreate = &allowEnvironmentCreate
		var out apigen.AdapterTarget
		if err := client.Do(ctx, http.MethodPost, base+"/adapters/"+url.PathEscape(adapterID)+"/targets", input, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, targetTable(apigen.AdapterTargetList{Items: []apigen.AdapterTarget{out}}, environmentLabeler(ctx, client, base, f)))
	case "show":
		target := flags.positional()
		path := base + "/adapter-targets/" + url.PathEscape(target)
		if format == "workflow" {
			path += "?format=workflow"
			var raw string
			if err := client.Do(ctx, http.MethodGet, path, nil, &raw); err != nil {
				return err
			}
			_, err = fmt.Fprint(ios.Stdout, raw)
			return err
		}
		if format != "detail" {
			return failf(ExitUsage, "--format must be detail or workflow")
		}
		var out apigen.AdapterTargetDetail
		if err := client.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, targetTable(apigen.AdapterTargetList{Items: []apigen.AdapterTarget{out.Target}}, environmentLabeler(ctx, client, base, f)))
	case "remove":
		path := base + "/adapter-targets/" + url.PathEscape(flags.positional())
		if keep {
			path += "?keep_remote=true"
		}
		var out apigen.AdapterTeardown
		if err := client.Do(ctx, http.MethodDelete, path, nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, teardownTable(out))
	case "pause":
		// Pause narrows what Hikyo does at the destination: manage-adapters
		// alone, no ceremony, exactly like credential revoke.
		var out apigen.AdapterTarget
		if err := client.Do(ctx, http.MethodPost, base+"/adapter-targets/"+url.PathEscape(flags.positional())+"/pause", nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, targetTable(apigen.AdapterTargetList{Items: []apigen.AdapterTarget{out}}, environmentLabeler(ctx, client, base, f)))
	case "resume":
		// Resume pushes again, so it runs the manual-sync ceremony over the
		// adapter's environment set before the request.
		target := flags.positional()
		var detail apigen.AdapterTargetDetail
		if err := client.Do(ctx, http.MethodGet, base+"/adapter-targets/"+url.PathEscape(target), nil, &detail); err != nil {
			return err
		}
		if err := runAdapterCeremony(ctx, ios, client, st, artifact, base, string(detail.Target.AdapterId), "adapter.sync"); err != nil {
			return err
		}
		var out apigen.AdapterResume
		if err := client.Do(ctx, http.MethodPost, base+"/adapter-targets/"+url.PathEscape(target)+"/resume", nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, Table{Columns: []string{"JOB", "GENERATION", "CATCH-UP REVISION"}, Rows: [][]string{{string(out.JobId), fmt.Sprint(out.Generation), fmt.Sprint(out.Revision)}}, JSON: out})
	}
	return nil
}

func runAdapterAction(ctx context.Context, ios IO, sub string, args []string) error {
	var target, format string
	st, flags, err := parseCommon("adapter "+sub, ios, args, func(fs *flag.FlagSet) {
		fs.StringVar(&target, "target", "", "target id")
		fs.StringVar(&format, "o", "table", "output format")
	})
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("adapter " + sub); err != nil {
		return err
	}
	if target == "" {
		return failf(ExitUsage, "adapter %s requires --target", sub)
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	prepared, err := prepareScopedTarget(ctx, st, ios, flags)
	if err != nil {
		return err
	}
	client, artifact, base := prepared.client, prepared.artifact, prepared.base
	path := base + "/adapter-targets/" + url.PathEscape(target) + "/" + sub
	switch sub {
	case "plan":
		var out apigen.AdapterPlan
		if err := client.Do(ctx, http.MethodPost, path, nil, &out); err != nil {
			return err
		}
		rows := [][]string{}
		for _, c := range out.Changes {
			rows = append(rows, []string{string(c.Surface), c.EffectiveName, string(c.Disposition)})
		}
		for _, warning := range out.Warnings {
			_, _ = fmt.Fprintf(ios.Stderr, "warning: %s\n", cleanText(warning))
		}
		return Render(ios.Stdout, f, Table{Columns: []string{"SURFACE", "NAME", "DISPOSITION"}, Rows: rows, JSON: out})
	case "sync":
		var detail apigen.AdapterTargetDetail
		if err := client.Do(ctx, http.MethodGet, base+"/adapter-targets/"+url.PathEscape(target), nil, &detail); err != nil {
			return err
		}
		if err := runAdapterCeremony(ctx, ios, client, st, artifact, base, string(detail.Target.AdapterId), "adapter.sync"); err != nil {
			return err
		}
		var out apigen.AdapterJob
		if err := client.Do(ctx, http.MethodPost, path, nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, Table{Columns: []string{"JOB", "GENERATION"}, Rows: [][]string{{string(out.JobId), fmt.Sprint(out.Generation)}}, JSON: out})
	case "test":
		var out apigen.AdapterConnection
		if err := client.Do(ctx, http.MethodPost, path, nil, &out); err != nil {
			return err
		}
		expires := ""
		if out.CredentialExpiresAt != nil {
			expires = out.CredentialExpiresAt.Format(time.RFC3339)
		}
		return Render(ios.Stdout, f, Table{Columns: []string{"VERSION", "DESTINATION", "CREDENTIAL EXPIRES"}, Rows: [][]string{{out.Version, fmt.Sprint(out.DestinationId), expires}}, JSON: out})
	}
	return nil
}

func runAdapterAdopt(ctx context.Context, ios IO, args []string) error {
	var target, artifact string
	st, flags, err := parseCommon("adapter adopt", ios, args, func(fs *flag.FlagSet) {
		fs.StringVar(&target, "target", "", "target id")
		fs.StringVar(&artifact, "artifact", "", "explicit conflict artifact id")
	})
	if err != nil {
		return err
	}
	names := slices.Sorted(slices.Values(flags.positionals))
	if target == "" || len(names) == 0 {
		return failf(ExitUsage, "adapter adopt requires --target and one or more exact names")
	}
	for i := 1; i < len(names); i++ {
		if names[i] == names[i-1] {
			return failf(ExitUsage, "adapter adopt names must be unique")
		}
	}
	prepared, err := prepareScopedTarget(ctx, st, ios, flags)
	if err != nil {
		return err
	}
	client, artifactSession := prepared.client, prepared.artifact
	base := prepared.base + "/adapter-targets/" + url.PathEscape(target)
	var detail apigen.AdapterTargetDetail
	if err := client.Do(ctx, http.MethodGet, base, nil, &detail); err != nil {
		return err
	}
	eligible := []apigen.AdapterConflictArtifact{}
	for _, candidate := range detail.Conflicts {
		candidateNames := []string{}
		seen := map[string]bool{}
		for _, entry := range candidate.Entries {
			if !seen[entry.EffectiveName] {
				seen[entry.EffectiveName] = true
				candidateNames = append(candidateNames, entry.EffectiveName)
			}
		}
		slices.Sort(candidateNames)
		if slices.Equal(candidateNames, names) && (artifact == "" || string(candidate.Id) == artifact) {
			eligible = append(eligible, candidate)
		}
	}
	if len(eligible) != 1 {
		conflicts := "none (run `hikyo adapter plan --target " + shellWord(target) + flags.Targeting() + "` to see what a sync would do)"
		if len(detail.Conflicts) > 0 {
			conflicts = cleanName(strings.Join(adapterConflictNames(detail.Conflicts), ", "))
		}
		return failf(ExitRefused, "adoption requires exactly one artifact whose entries are exactly the names given; found %d. "+
			"Give every name of one artifact, and --artifact <id> when several match. This target's conflicts: %s", len(eligible), conflicts)
	}
	if err := runAdapterCeremony(ctx, ios, client, st, artifactSession, prepared.base, string(detail.Target.AdapterId), "adapter.adopt"); err != nil {
		return err
	}
	selected := eligible[0]
	body := apigen.AdapterAdoptionRequest{ArtifactId: selected.Id, TargetGeneration: selected.TargetGeneration, DestinationId: selected.DestinationId, RepositoryId: selected.RepositoryId, Entries: selected.Entries}
	var job apigen.AdapterJob
	if err := client.Do(ctx, http.MethodPost, base+"/adoptions", body, &job); err != nil {
		return err
	}
	return Render(ios.Stdout, FormatTable, Table{Columns: []string{"JOB", "GENERATION"}, Rows: [][]string{{string(job.JobId), fmt.Sprint(job.Generation)}}, JSON: job})
}

func adapterListTable(list apigen.AdapterList) Table {
	rows := [][]string{}
	for _, a := range list.Items {
		expires := ""
		if a.CredentialExpiresAt != nil {
			expires = a.CredentialExpiresAt.Format(time.RFC3339)
		}
		rows = append(rows, []string{string(a.Id), providerLabel(a.Provider), a.Origin, fmt.Sprint(a.CredentialPresent), expires, fmt.Sprint(len(a.Targets))})
	}
	return Table{Columns: []string{"ID", "PROVIDER", "ORIGIN", "CREDENTIAL", "CREDENTIAL EXPIRES", "TARGETS"}, Rows: rows, JSON: list}
}
func targetTable(list apigen.AdapterTargetList, environmentLabel func(string) string) Table {
	rows := [][]string{}
	for _, t := range list.Items {
		destination := t.DestinationOwner
		if t.DestinationName != "" {
			destination += "/" + t.DestinationName
		}
		revision := ""
		if t.ConvergedRevision != nil {
			revision = fmt.Sprint(*t.ConvergedRevision)
		}
		attempted := ""
		if t.LastAttemptedRevision != nil {
			attempted = fmt.Sprint(*t.LastAttemptedRevision)
		}
		retryAt := ""
		if t.RetryAt != nil {
			retryAt = t.RetryAt.UTC().Format(time.RFC3339)
		}
		attention := ""
		if t.DriftAttention {
			attention = "yes"
		}
		names := make([]string, 0, len(t.Keys))
		for _, key := range t.Keys {
			names = append(names, key.Name)
		}
		rows = append(rows, []string{string(t.Id), environmentLabel(string(t.EnvironmentId)), destination, t.NamePrefix, string(t.SyncStatus), revision, attempted, string(t.LastErrorClass), retryAt, attention, strings.Join(names, ","), strings.Join(t.FailureNames, ","), strings.Join(t.Warnings, ","), strings.Join(adapterConflictNames(t.Conflicts), ",")})
	}
	return Table{Columns: []string{"ID", "ENVIRONMENT", "DESTINATION", "PREFIX", "STATUS", "REVISION", "ATTEMPTED", "ERROR", "RETRY AT", "ATTENTION", "KEYS", "FAILURES", "WARNINGS", "CONFLICTS"}, KeepBackslashes: []string{"ENVIRONMENT", "WARNINGS"}, Rows: rows, JSON: list}
}

// providerLabel is the CLI output spelling of a wire provider id: v1 stores
// and answers `sealed-webhook`, which is named encrypted-webhook everywhere
// a person reads it.
func providerLabel(p apigen.AdapterProvider) string {
	return adapter.Provider(p).Label()
}

func adapterDetailTable(in apigen.Adapter) Table {
	rows := make([][]string, 0, len(in.Targets))
	for _, target := range in.Targets {
		expires := ""
		if in.CredentialExpiresAt != nil {
			expires = in.CredentialExpiresAt.Format(time.RFC3339)
		}
		destination := target.DestinationOwner
		if target.DestinationName != "" {
			destination += "/" + target.DestinationName
		}
		revision := ""
		if target.ConvergedRevision != nil {
			revision = fmt.Sprint(*target.ConvergedRevision)
		}
		attention := ""
		if target.DriftAttention {
			attention = "yes"
		}
		rows = append(rows, []string{string(in.Id), in.Origin, expires, string(target.Id), string(target.EnvironmentId), destination, string(target.SyncStatus), revision, string(target.LastErrorClass), attention, strings.Join(target.FailureNames, ","), strings.Join(target.Warnings, ","), strings.Join(adapterConflictNames(target.Conflicts), ",")})
	}
	if len(rows) == 0 {
		rows = append(rows, []string{string(in.Id), in.Origin, "", "", "", "", "", "", "", "", "", "", ""})
	}
	return Table{Columns: []string{"ADAPTER", "ORIGIN", "CREDENTIAL EXPIRES", "TARGET", "ENVIRONMENT", "DESTINATION", "STATUS", "REVISION", "ERROR", "ATTENTION", "FAILURES", "WARNINGS", "CONFLICTS"}, KeepBackslashes: []string{"WARNINGS"}, Rows: rows, JSON: in}
}

// adapterConflictNames renders each pending artifact as its id and entries,
// which is what `adapter adopt` needs to be told.
func adapterConflictNames(artifacts []apigen.AdapterConflictArtifact) []string {
	out := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		entries := make([]string, 0, len(artifact.Entries))
		for _, entry := range artifact.Entries {
			entries = append(entries, string(entry.Surface)+":"+entry.EffectiveName)
		}
		out = append(out, string(artifact.Id)+"("+strings.Join(entries, " ")+")")
	}
	return out
}
func teardownTable(out apigen.AdapterTeardown) Table {
	return Table{Columns: []string{"ORPHANED"}, Rows: [][]string{{strings.Join(out.Orphaned, ",")}}, JSON: out}
}
func adapterMoveTable(out apigen.AdapterMove) Table {
	rows := make([][]string, 0, len(out.Targets))
	for _, target := range out.Targets {
		destination := target.DestinationOwner
		if target.DestinationName != "" {
			destination += "/" + target.DestinationName
		}
		jobs := make([]string, 0, len(target.Jobs))
		for _, job := range target.Jobs {
			jobs = append(jobs, fmt.Sprintf("%s:%s:%s", job.Kind, job.Id, job.State))
		}
		rows = append(rows, []string{
			string(out.Id), string(out.State), string(out.Kind), out.PendingOrigin,
			string(target.TargetId), destination, strings.Join(jobs, ","), strings.Join(target.OrphanedNames, ","),
		})
	}
	return Table{
		Columns: []string{"MOVE", "STATE", "KIND", "PENDING ORIGIN", "TARGET", "DESTINATION", "JOBS", "ORPHANED"},
		Rows:    rows,
		JSON:    out,
	}
}
func zeroBytes(v []byte) {
	for i := range v {
		v[i] = 0
	}
}
