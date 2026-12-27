package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/compose"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
)

// The Compose delivery verbs (compose-integration ADR; #63): `hikyo run --`
// (path 1, exec wrapper) and `hikyo compose render|sync|doctor` (path 2,
// rendered env_file). Both are MACHINE-ONLY — the stored human session is never
// used — and both are thin wiring over internal/compose, which owns all the
// pure logic and filesystem primitives. Every use of a compose primitive sits
// behind a small helper here so the snapshot/generation format rework can be
// reconciled in one place per primitive.
//
// HIKYO_COMPOSE_DOCKER overrides the resolved `docker` executable for
// `compose sync|doctor`. It is a documented environment override (client
// variables in the user docs), kept out of the help text because it is not a
// flag; it is also the seam tests use.

const (
	composeConfigName = "hikyo-compose.yaml"
	// runGenerationKey names run's single snapshot "generation" in the
	// GenerationStamps map. It is outside the target-name grammar
	// (^[a-z][a-z0-9-]*$) so it can never collide with a real target named
	// "run".
	runGenerationKey = "__run__"

	// credentialFingerprintDomain domain-separates the LOCAL credential
	// fingerprint that binds BOTH the cursor and the offline snapshot to the
	// presented token (compose ADR § Cursor rules; R1-3). It is a purely local
	// identity: swapping tokens changes the fingerprint and invalidates the cursor
	// before it is presented and refuses the old snapshot by name at load. The
	// bytes are frozen — changing them would pointlessly invalidate live cursors.
	credentialFingerprintDomain = "hikyo-cursor-cred-v1\x00"

	machineRevealOptIn = "secret plaintext requires the project's machine-reveal opt-in and then a `reveal` grant on this principal: " +
		"`hikyo project-settings machine-reveal set --enabled true` (project-settings and reveal, second factor), " +
		"then `hikyo access grant add --principal <mch_...> --capability reveal --env <env>`; or run with --config-only"
)

// credentialFingerprint is the local, offline-derivable identity of the
// presented credential: hex(sha256(domain ‖ token))[:32] (compose ADR § Cursor
// rules — "the stored cursor is bound to credential identity"). ONE helper for
// every save-site and compare-site so they cannot drift — it binds BOTH the
// cursor AND the offline snapshot's credential (R1-3), so a rotated token
// refuses the old snapshot by name even fully offline. The server-asserted
// credential_id (a different value) remains authenticated metadata in the AAD.
func credentialFingerprint(token string) string {
	sum := sha256.Sum256([]byte(credentialFingerprintDomain + token))
	return hex.EncodeToString(sum[:])[:32]
}

// composeStack owns the values that identify one machine-authenticated Compose
// stack. Keeping them together prevents snapshot, cursor, offline-flush, and
// render operations from accidentally using different projections or paths.
type composeStack struct {
	cfg             *compose.Config
	cfgDir          string
	client          *Client
	entry           TrustEntry
	org             string
	project         string
	env             string
	token           string
	configOnly      bool
	slug            string
	stateDir        string
	runtimeDir      string
	explicitRuntime bool
	runtimeErr      error
}

type composeStackOptions struct {
	projectDir    string
	configOnly    bool
	requireConfig bool
}

// openComposeStack resolves stack identity and paths but deliberately performs
// no filesystem writes, snapshot access, offline flush, or network fetch.
func openComposeStack(ctx context.Context, st *State, ios IO, flags commonFlags, opts composeStackOptions) (*composeStack, error) {
	start := startDir(ios, opts.projectDir)
	cfg, cfgDir, err := findComposeConfig(start)
	if err != nil {
		return nil, err
	}
	if cfg == nil && opts.requireConfig {
		if flags.operation == "compose doctor" || flags.operation == "compose sync" {
			return nil, failf(ExitUsage, "hikyo compose doctor requires a %s (searched up from %s)", composeConfigName, start)
		}
		return nil, failf(ExitUsage, "hikyo compose render requires a %s (searched up from %s); the .hikyo.json pin file is not enough — the config carries the render targets",
			composeConfigName, start)
	}

	client, entry, resolved, token, err := resolveMachineTarget(ctx, st, ios, flags, cfg, cfgDir, topLevelOperation(flags.operation))
	if err != nil {
		return nil, err
	}
	org, project, env, err := resolved.tenantIDs()
	if err != nil {
		return nil, err
	}
	s := &composeStack{
		cfg: cfg, cfgDir: cfgDir, client: client, entry: entry,
		org: org, project: project, env: env,
		token: token, configOnly: opts.configOnly,
	}
	if cfg == nil {
		return s, nil
	}
	s.slug, err = composeSlug(cfg, s.org, s.project, s.env)
	if err != nil {
		return nil, err
	}
	s.stateDir = composeStateDir(st, s.slug)
	s.runtimeDir, s.explicitRuntime, s.runtimeErr = composeRuntimeDir(ios, cfg, s.slug)
	return s, nil
}

// ---------------------------------------------------------------------------
// hikyo compose render|sync|doctor
// ---------------------------------------------------------------------------

func runCompose(ctx context.Context, ios IO, args []string) error {
	if len(args) == 0 {
		return failf(ExitUsage, "usage: hikyo compose render|sync|doctor")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "render":
		_, err := runComposeRender(ctx, ios, rest)
		return err
	case "sync":
		return runComposeSync(ctx, ios, rest)
	case "doctor":
		return runComposeDoctor(ctx, ios, rest)
	default:
		return failf(ExitUsage, "unknown compose verb %q: use render, sync or doctor", sub)
	}
}

// ---------------------------------------------------------------------------
// machine-only target resolution
// ---------------------------------------------------------------------------

// resolveMachineTarget resolves the target, folds any hikyo-compose.yaml
// dimensions in (a disagreement with an already-resolved dimension is a hard
// error), and REQUIRES a machine credential. It never falls back to the stored
// human session — that path is a refusal in this build.
func resolveMachineTarget(ctx context.Context, st *State, ios IO, flags commonFlags, cfg *compose.Config, cfgPath, verb string) (*Client, TrustEntry, Resolved, string, error) {
	var mc *machineConfig
	if cfg != nil {
		mc = &machineConfig{Name: composeConfigName, Instance: cfg.Instance, Org: cfg.Org, Project: cfg.Project, Environment: cfg.Environment}
	}
	return resolveMachineConfigTarget(ctx, st, ios, flags, mc, cfgPath, verb)
}

// machineConfig is the part of a client-local config file (hikyo-compose.yaml,
// hikyo-file-sync.yaml) that addresses the instance and tenant chain. Name is
// the file's conventional name, used in refusals.
type machineConfig struct {
	Name, Instance, Org, Project, Environment string
}

// resolveMachineConfigTarget is resolveMachineTarget for any client-local
// config: the same folding, the same machine-only refusal, the same trust rule.
func resolveMachineConfigTarget(ctx context.Context, st *State, ios IO, flags commonFlags, cfg *machineConfig, cfgPath, verb string) (*Client, TrustEntry, Resolved, string, error) {
	resolved, err := Resolve(st, ios.Env, flags.Flags, ios.Workdir)
	if err != nil {
		return nil, TrustEntry{}, Resolved{}, "", err
	}
	var conflicts []*conflictError
	if cfg != nil {
		for _, d := range []struct {
			dim Dimension
			val string
		}{{DimOrg, cfg.Org}, {DimProject, cfg.Project}, {DimEnv, cfg.Environment}} {
			if err := foldConfigDim(&resolved, d.dim, d.val, cfgPath, Source(cfg.Name)); err != nil {
				// A name on either side may still name the same object: decide
				// once names can be resolved (#1776).
				var ce *conflictError
				if errors.As(err, &ce) {
					conflicts = append(conflicts, ce)
					continue
				}
				return nil, TrustEntry{}, Resolved{}, "", err
			}
		}
	}
	if _, err := NewTenantScope(resolved); err != nil {
		return nil, TrustEntry{}, Resolved{}, "", err
	}
	if !flags.kinds.Allows(AuthKindMachineCredential) {
		return nil, TrustEntry{}, Resolved{}, "", failf(ExitRefused, "hikyo %s does not accept machine credentials", flags.operation)
	}
	if flags.Auth == "human" {
		hint := "this operation requires a machine credential"
		if flags.operation == "run" {
			hint = "pass --use-human-session for run's gated human-session exception"
		}
		return nil, TrustEntry{}, Resolved{}, "", failf(ExitRefused, "hikyo %s cannot use --auth=human: %s", flags.operation, hint)
	}

	machinePresent := flags.TokenFile != "" || ios.Env.Getenv("HIKYO_TOKEN") != ""
	if machinePresent {
		reference := resolved.Get(DimInstance)
		if reference == "" && cfg != nil && strings.TrimSpace(cfg.Instance) != "" {
			// The config names which server, never how to trust it: that
			// still comes from the bundle.
			if reference, err = CanonicalOrigin(cfg.Instance); err != nil {
				return nil, TrustEntry{}, Resolved{}, "", err
			}
		}
		// The same sole-entry reading machineEntry falls back to, so the
		// bundle is checked against the entry that will be used.
		if reference == "" {
			entries, err := st.Trust().Load()
			if err != nil {
				return nil, TrustEntry{}, Resolved{}, "", err
			}
			for name := range entries {
				if len(entries) == 1 {
					reference = name
				}
			}
		}
		if err := provisionFromEnv(ios, st, reference); err != nil {
			return nil, TrustEntry{}, Resolved{}, "", err
		}
	}
	entry, err := machineEntry(st, resolved, cfg)
	if err != nil {
		return nil, TrustEntry{}, Resolved{}, "", err
	}
	// machineEntry picks a config origin by origin, not by name, so the entry
	// the token actually goes to is what the bundle has to describe.
	if machinePresent {
		if err := checkBundlePairing(ios, entry); err != nil {
			return nil, TrustEntry{}, Resolved{}, "", err
		}
	}
	for _, d := range []Dimension{DimOrg, DimProject, DimEnv} {
		if _, err := resolved.Require(d); err != nil {
			return nil, TrustEntry{}, Resolved{}, "", err
		}
	}

	token, err := machineToken(ios, flags.TokenFile)
	if err != nil {
		return nil, TrustEntry{}, Resolved{}, "", err
	}
	if crypto.ParseArtifact(token, crypto.ArtifactDeveloperCredential) == nil {
		return nil, TrustEntry{}, Resolved{}, "", failf(ExitRefused, "developer credentials must be selected from private origin-bound custody; HIKYO_TOKEN and --token-file accept machine credentials")
	}
	developerPath := token == "" && flags.operation == "run" && flags.Auth == ""
	if len(conflicts) > 0 && !developerPath {
		return nil, TrustEntry{}, Resolved{}, "", conflicts[0]
	}
	if token != "" {
		if err := requireIDs(resolved, verb); err != nil {
			return nil, TrustEntry{}, Resolved{}, "", err
		}
	}
	if developerPath {
		if err := st.developerStateOutsideRepository(); err != nil {
			return nil, TrustEntry{}, Resolved{}, "", err
		}
		// Custody is keyed by IDs; a pinned name resolves through the stored
		// human session first (#1776). Nothing about the alias is persisted.
		pins := resolved
		if resolved, err = resolveNamesViaHumanSession(ctx, st, ios, entry, resolved, conflicts); err != nil {
			return nil, TrustEntry{}, Resolved{}, "", developerNameRefusal(entry, pins, err)
		}
		org, project, env, err := resolved.tenantIDs()
		if err != nil {
			return nil, TrustEntry{}, Resolved{}, "", developerNameRefusal(entry, pins, err)
		}
		credential, err := st.developerCredentialFor(entry.Origin, org, project, env, ios.now())
		if errors.Is(err, errDeveloperCredentialExpired) {
			target := Flags{Instance: entry.Name, Org: string(org), Project: string(project), Env: string(env)}.Targeting()
			return nil, TrustEntry{}, Resolved{}, "", &Error{Code: ExitAuth, Err: fmt.Errorf("%w%s", err, target)}
		}
		if err != nil {
			return nil, TrustEntry{}, Resolved{}, "", err
		}
		token = credential.Token
		if token != "" {
			fmt.Fprintf(ios.Stderr, "developer credential %s expires at %s\n", credential.ID, credential.ExpiresAt.Format(time.RFC3339))
		}
	}
	developer := crypto.ParseArtifact(token, crypto.ArtifactDeveloperCredential) == nil
	if developer && flags.operation != "run" {
		return nil, TrustEntry{}, Resolved{}, "", failf(ExitRefused, "developer credentials only support online hikyo run")
	}
	if token == "" {
		// `run` has the single locked human-session exception; `render`/`sync` have
		// no human path at all (api-cli-surface ADR line 96).
		hint := "render and sync have no human path"
		if verb == "run" {
			// The resolved target, not only the flags: dev session does not read
			// hikyo-compose.yaml.
			// displaySafe: these can come from a repository's config file.
			target := Flags{Instance: entry.Name, Org: displaySafe(resolved.raw(DimOrg)),
				Project: displaySafe(resolved.raw(DimProject)), Env: displaySafe(resolved.raw(DimEnv))}.Targeting()
			hint = "mint one with `hikyo dev session" + target + "` first, or pass --use-human-session to run under the stored human session (a TTY, an enumerated confirmation, and a live disclosure window are required)"
		}
		return nil, TrustEntry{}, Resolved{}, "", failf(ExitAuth,
			"hikyo %s accepts only a machine credential (--token-file or HIKYO_TOKEN); %s", verb, hint)
	}
	client, err := NewClient(entry, token)
	if err != nil {
		return nil, TrustEntry{}, Resolved{}, "", err
	}
	client.machine, client.warn = !developer, ios.Stderr
	if echo := resolved.Echo(); echo != "" {
		kind := "machine-credential"
		if developer {
			kind = "developer-credential"
		}
		fmt.Fprintf(ios.Stderr, "target: %s [origin %s, artifact %s]\n", echo, entry.Origin, kind)
	}
	return client, entry, resolved, token, nil
}

// foldConfigDim fills an unresolved dimension from the config, or refuses when
// the config disagrees with an already-resolved one, naming both sources.
func foldConfigDim(r *Resolved, dim Dimension, cfgVal, cfgPath string, source Source) error {
	cfgVal = strings.TrimSpace(cfgVal)
	if cfgVal == "" {
		return nil
	}
	if cur := r.Values[dim]; cur != "" {
		if cur != cfgVal {
			err := failf(ExitUsage, "%s is %q (from %s) but %q (from %s): refusing rather than picking one",
				dim, cur, r.Sources[dim], cfgVal, cfgPath)
			if prefix := idPrefixes[dim]; !serverIDShape(prefix, cur) || !serverIDShape(prefix, cfgVal) {
				return &conflictError{error: err, dim: dim, cfgVal: cfgVal}
			}
			return err
		}
		return nil
	}
	r.Values[dim] = cfgVal
	r.Sources[dim] = source
	return nil
}

// machineEntry resolves the trust entry the credential is presented to. The
// machine path NEVER establishes trust interactively: an origin the config
// names must already be provisioned in the local store.
func machineEntry(st *State, resolved Resolved, cfg *machineConfig) (TrustEntry, error) {
	var cfgOrigin string
	if cfg != nil && strings.TrimSpace(cfg.Instance) != "" {
		o, err := CanonicalOrigin(cfg.Instance)
		if err != nil {
			return TrustEntry{}, err
		}
		cfgOrigin = o
	}

	instance := resolved.Get(DimInstance)
	if instance == "" {
		if cfgOrigin != "" {
			entry, err := lookupByOrigin(st, cfgOrigin, cfg.Name)
			if err != nil {
				return TrustEntry{}, err
			}
			resolved.Values[DimInstance] = entry.Name
			resolved.Sources[DimInstance] = Source(cfg.Name)
			return entry, nil
		}
		// Exactly one established instance is the only reading; two or more is an
		// ambiguity, never a default.
		entries, serr := st.Trust().Load()
		if serr != nil {
			return TrustEntry{}, serr
		}
		if len(entries) != 1 {
			_, err := resolved.Require(DimInstance)
			return TrustEntry{}, err
		}
		for k := range entries {
			instance = k
		}
		resolved.Values[DimInstance] = instance
		resolved.Sources[DimInstance] = SourceContext
	}

	entry, err := st.Trust().Lookup(instance)
	if err != nil {
		return TrustEntry{}, err
	}
	if cfgOrigin != "" && !sameOrigin(entry.Origin, cfgOrigin) {
		return TrustEntry{}, failf(ExitUsage,
			"instance %q resolves to origin %s but %s names %s — refusing rather than picking one",
			instance, entry.Origin, cfg.Name, cfgOrigin)
	}
	return entry, nil
}

func lookupByOrigin(st *State, origin, cfgName string) (TrustEntry, error) {
	entries, err := st.Trust().Load()
	if err != nil {
		return TrustEntry{}, err
	}
	// Map order is random, so more than one entry for an origin would make the
	// verification policy (mode, pin, TLS profile) a coin flip. Entries that
	// differ in policy are ambiguous and refused; identical-policy duplicates are
	// harmless.
	var found []TrustEntry
	for _, e := range entries {
		if sameOrigin(e.Origin, origin) {
			found = append(found, e)
		}
	}
	// Same-policy spellings of one origin must still resolve the same way every
	// time: prefer the exact spelling asked for, then the lowest name.
	slices.SortFunc(found, func(a, b TrustEntry) int {
		if exactA, exactB := a.Origin == origin, b.Origin == origin; exactA != exactB {
			if exactA {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	for _, e := range found[min(1, len(found)):] {
		if !samePolicy(found[0], e) {
			names := make([]string, 0, len(found))
			for _, f := range found {
				names = append(names, f.Name)
			}
			slices.Sort(names)
			return TrustEntry{}, failf(ExitRefused,
				"%s names instance %s, which matches trust entries %s with different verification policies; name one of them with --instance rather than picking by origin",
				cfgName, origin, strings.Join(names, ", "))
		}
	}
	if len(found) > 0 {
		return found[0], nil
	}
	return TrustEntry{}, failf(ExitRefused,
		"%s names instance %s, which is not in the local trust store; provision it with `hikyo context create --instance %s` or --trust-file (the machine path never establishes trust interactively)",
		cfgName, origin, origin)
}

// ---------------------------------------------------------------------------
// delivery transport
// ---------------------------------------------------------------------------

func deliveryPath(org, project, env string) string {
	return api.PathPrefix + "/orgs/" + url.PathEscape(org) +
		"/projects/" + url.PathEscape(project) +
		"/environments/" + url.PathEscape(env) + "/delivery"
}

// renderAcknowledged is the sorted, deduped union of every target's
// acknowledge_loader_control — the loader-control acknowledgement in force for a
// render, sent on the fetch so the server's audit record carries it (#64).
func renderAcknowledged(cfg *compose.Config) []string {
	if cfg == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, name := range cfg.TargetNames() {
		for _, k := range cfg.Targets[name].AcknowledgeLoaderControl {
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func (s *composeStack) fetchDelivery(ctx context.Context, acknowledged []string, cursor string) (apigen.DeliveryResponse, error) {
	q := url.Values{}
	if s.configOnly {
		// The wire term is `projection=config-only` (#64's server param); the CLI
		// flag stays `--config-only`. `full` is the default and is left implicit.
		q.Set("projection", "config-only")
	}
	if s.cfg == nil {
		// `hikyo run` without a config saves no snapshot to keep a receipt in.
		q.Set("omit_snapshot_receipts", "true")
	}
	// acknowledged_keys is sent AS PRESENTED so the server records which
	// loader-control acknowledgement was in force for this delivery (#64 audit
	// field). The server records and otherwise ignores it — client-side refusal
	// stays authoritative. style: form, explode: false ⇒ a single CSV member.
	if len(acknowledged) > 0 {
		q.Set("acknowledged_keys", strings.Join(acknowledged, ","))
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	path := deliveryPath(s.org, s.project, s.env)
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var resp apigen.DeliveryResponse
	if err := s.client.Do(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return apigen.DeliveryResponse{}, err
	}
	return resp, nil
}

// flushOffline reconciles buffered offline records before a fetch (ops-spec § 6
// ordering rule).
func (s *composeStack) flushOffline(ctx context.Context, ios IO) error {
	if s.stateDir == "" {
		return nil
	}
	return flushOfflineRecords(ctx, ios.Stderr, s.client, s.org, s.project, s.env, s.stateDir)
}

const (
	// offlineUploadMax is the API's maxItems for one offline-records call.
	offlineUploadMax = 60
	// offlineClockWait is how far ahead of the server a record's time may be and
	// still be worth retrying: the server accepts it once its clock catches up.
	offlineClockWait = 5 * time.Minute
	// offlineDateSlack covers the time between the server's check and its Date
	// header, which also drops fractions of a second.
	offlineDateSlack = 5 * time.Second
	// receiptRefused starts the server's detail for a record whose receipt it
	// will never accept. Released servers add advice after it.
	receiptRefused = "offline snapshot receipt is missing, invalid, or does not authorize this record"
	// receiptOtherAccount starts the detail for a record only another service
	// account's token can upload.
	receiptOtherAccount = "offline snapshot receipt belongs to a different service account"
)

// flushOfflineRecords is the shared flush-before-fetch for every client that
// keeps offline disclosure records under a state directory (Compose, #164
// file sync). Each upload is settled on its own, so progress survives a later
// failure. An upload whose receipt the server refuses is set aside locally and
// the fetch proceeds. Throttling is waited out, up to maxThrottledWait per
// upload, so a backlog larger than one upload can drain. Records of another
// service account stay pending and refuse the fetch, but never hold back this
// account's own records. Every other failure refuses the fetch at once and
// leaves the remaining records pending.
func flushOfflineRecords(ctx context.Context, stderr io.Writer, client *Client, org, project, env, stateDir string) error {
	records, files, err := compose.Pending(stateDir)
	if err != nil {
		return failf(ExitInternal, "reading pending offline records: %v", err)
	}
	path := deliveryPath(org, project, env) + "/offline-records"
	if len(records) > offlineUploadMax {
		_, _ = fmt.Fprintf(stderr, "hikyo: uploading %d offline audit records before the fetch; the server accepts %d per minute\n", len(records), offlineUploadMax)
	}
	// One upload holds one credential's records, so the server's answer about a
	// service account covers all of it.
	slices.SortStableFunc(records, func(a, b compose.OfflineRecord) int { return strings.Compare(a.CredentialID, b.CredentialID) })
	var otherAccount error
	for len(records) > 0 {
		n := 1
		for n < min(len(records), offlineUploadMax) && records[n].CredentialID == records[0].CredentialID {
			n++
		}
		batch := records[:n]
		records = records[n:]
		body := apigen.ReconcileOfflineRecordsRequest{Records: toAPIRecords(batch)}
		var done apigen.ReconcileOfflineRecordsResponse
		err := client.retryThrottled(ctx, stderr, func() error {
			return client.Do(ctx, http.MethodPost, path, body, &done)
		})
		if err == nil && done.Accepted+done.Duplicates != len(batch) {
			return failf(ExitInternal, "the server did not confirm %d offline audit records; they stay pending", len(batch))
		}
		if err != nil {
			var ce *Error
			if errors.As(err, &ce) && ce.Status == http.StatusBadRequest && strings.HasPrefix(ce.Detail, receiptOtherAccount) {
				otherAccount = err
				records = slices.DeleteFunc(records, func(r compose.OfflineRecord) bool { return r.CredentialID == batch[0].CredentialID })
				continue
			}
			if !refusedForGood(err, batch) {
				return err // refuses the fetch: ExitUnavailable or the server's mapped code
			}
			kept, keepErr := compose.SetAside(stateDir, batch)
			if keepErr != nil {
				return failf(ExitInternal, "setting refused offline records aside: %v", keepErr)
			}
			_, _ = fmt.Fprintf(stderr, "WARNING: the server refused %d offline audit record(s): %v\n"+
				"They are kept in %s and will not be uploaded. The server may have no audit entry for these offline uses.\n",
				len(batch), err, kept)
		}
		if err := compose.MarkFlushed(stateDir, files, batch); err != nil {
			return failf(ExitInternal, "marking offline records flushed: %v", err)
		}
	}
	return otherAccount
}

// refusedForGood reports whether the server refused a receipt in this upload.
// Nothing else qualifies: lost access, another service account, a wrong id in
// the config, a cut-off upload, throttling and faults can all be repaired while
// the records stay pending. Without the server's time nothing is settled.
func refusedForGood(err error, batch []compose.OfflineRecord) bool {
	var ce *Error
	if !errors.As(err, &ce) || ce.Status != http.StatusBadRequest ||
		!strings.HasPrefix(ce.Detail, receiptRefused) || ce.ServerTime.IsZero() {
		return false
	}
	return !slices.ContainsFunc(batch, func(r compose.OfflineRecord) bool {
		at, err := time.Parse(time.RFC3339, r.OccurredAt)
		ahead := at.Sub(ce.ServerTime)
		return err == nil && ahead > -offlineDateSlack && ahead <= offlineClockWait
	})
}

func toAPIRecords(recs []compose.OfflineRecord) []apigen.OfflineDeliveryRecord {
	out := make([]apigen.OfflineDeliveryRecord, 0, len(recs))
	for _, r := range recs {
		occ, _ := time.Parse(time.RFC3339, r.OccurredAt)
		served, _ := time.Parse(time.RFC3339, r.ServedFrom)
		out = append(out, apigen.OfflineDeliveryRecord{
			RecordId: r.RecordID, KeyId: r.KeyID, KeyName: r.KeyName,
			Classification: apigen.KeyClassification(r.Classification),
			OccurredAt:     occ, ServedFrom: served,
			CredentialId: r.CredentialID, Generation: r.Generation,
			SnapshotReceipt: r.SnapshotReceipt,
		})
	}
	return out
}

// ---------------------------------------------------------------------------
// snapshot / cursor helpers (thin wrappers over internal/compose)
// ---------------------------------------------------------------------------

func saveSnapshot(keys *crypto.LocalKeys, binding crypto.SnapshotBinding, payload compose.SnapshotPayload) error {
	return compose.SaveSnapshot(keys, binding, payload)
}

// loadOfflineSnapshot opens the persisted snapshot under the validated binding
// the box constructed before the fetch: origin/org/project/env, config_only,
// mode target set, and the LOCAL fingerprint of the presented token. A rotated
// token refuses the old snapshot by name before decrypt work.
func loadOfflineSnapshot(ios IO, cfg *compose.Config, binding crypto.SnapshotBinding) (compose.SnapshotPayload, crypto.SnapshotBinding, error) {
	var zeroP compose.SnapshotPayload
	var zeroB crypto.SnapshotBinding
	if err := binding.ValidateScope(); err != nil {
		return zeroP, zeroB, err
	}
	stateDir, err := binding.StorageDir()
	if err != nil {
		return zeroP, zeroB, err
	}
	keys, err := loadLocalKeys(stateDir)
	if err != nil {
		return zeroP, zeroB, err
	}
	payload, storedBinding, err := compose.LoadSnapshot(keys, binding, ios.now(), cfg.SnapshotMaxAge())
	if err != nil {
		if errors.Is(err, compose.ErrSnapshotContext) {
			return zeroP, zeroB, failf(ExitRefused, "offline snapshot belongs to a different context and will not be served: %v", err)
		}
		if errors.Is(err, os.ErrNotExist) {
			return zeroP, zeroB, failf(ExitRefused, "offline serve is enabled but no snapshot has been saved for this stack yet")
		}
		if errors.Is(err, compose.ErrSnapshotExpired) || errors.Is(err, compose.ErrSnapshotRollback) || errors.Is(err, crypto.ErrDecrypt) {
			aad, aadErr := storedBinding.AAD()
			if aadErr != nil {
				return zeroP, zeroB, failf(ExitRefused, "offline serve refused: snapshot binding is unusable (%v)", err)
			}
			return zeroP, zeroB, failf(ExitRefused,
				"offline serve refused: snapshot issued %s, expires %s — past the maximum stale age (%s) or otherwise unusable (%v)",
				aad.IssuedAt, aad.ExpiresAt, cfg.SnapshotMaxAge(), err)
		}
		return zeroP, zeroB, failf(ExitRefused, "offline serve: %v", err)
	}
	return payload, storedBinding, nil
}

// newSnapshotBinding validates and owns the offline-known scope before any
// snapshot filesystem work. The same value is completed from a live delivery
// or matched against the stored delivery fields on an offline path.

func (s *composeStack) newSnapshotBinding(targetNames []string) (crypto.SnapshotBinding, error) {
	if s.stateDir == "" {
		return crypto.SnapshotBinding{}, nil
	}
	return crypto.NewSnapshotBinding(crypto.SnapshotBindingScope{
		StorageDir:     s.stateDir,
		InstanceOrigin: s.entry.Origin,
		OrgID:          s.org, ProjectID: s.project, EnvironmentID: s.env,
		CredentialFingerprint: credentialFingerprint(s.token), ConfigOnly: s.configOnly,
		TargetNames: targetNames,
	})
}

// localCursorBinding is the locally knowable part of the binding, shared by
// cursorBinding and saveCursor so the saved and the presented bindings cannot
// drift apart.
func (s *composeStack) localCursorBinding() compose.CursorBinding {
	return compose.CursorBinding{
		CredentialID:     credentialFingerprint(s.token),
		Environment:      s.env,
		ConfigOnly:       s.configOnly,
		TargetKeyIDs:     targetKeyIDs(s.cfg),
		TargetLoaderAcks: targetLoaderAcks(s.cfg),
		LoaderAcksBound:  true,
	}
}

// cursorBinding builds the eligibility binding. The credential identity is the
// LOCAL fingerprint of the PRESENTED token (finding 8) — not a stored value, so
// swapping tokens invalidates the cursor before it is presented. The env,
// config_only, and per-target key-id membership are local truth; the pinned
// revision and projection are server-asserted (unknowable pre-fetch, and the
// server re-binds anyway), so they come from the stored cursor when present.
func (s *composeStack) cursorBinding(stored *compose.CursorState) compose.CursorBinding {
	b := s.localCursorBinding()
	if stored != nil {
		b.PinnedRevision = stored.Binding.PinnedRevision
		b.Projection = stored.Binding.Projection
	}
	return b
}

// saveCursor persists the cursor with its full binding after a committed render.
func (s *composeStack) saveCursor(resp apigen.DeliveryResponse, stamps map[string]string) error {
	pinned := int64(0)
	if resp.PinnedRevision != nil {
		pinned = *resp.PinnedRevision
	}
	binding := s.localCursorBinding()
	binding.PinnedRevision = pinned
	binding.Projection = deliveryProjection(resp.Keys)
	return compose.SaveCursor(s.stateDir, compose.CursorState{
		Cursor: resp.Cursor, Binding: binding, GenerationStamps: stamps,
	})
}

// eligibleCursor returns the stored cursor iff the full local eligibility test
// holds against the currently presented token, env, mode, and target set.
func (s *composeStack) eligibleCursor(currentStamps map[string]string) string {
	state, err := compose.LoadCursor(s.stateDir)
	if err != nil || state == nil {
		return ""
	}
	want := s.cursorBinding(state)
	c, ok := compose.EligibleCursor(state, want, currentStamps, s.runtimeDir)
	if !ok {
		return ""
	}
	return c
}

// appendOfflineRecords writes one durable, fsynced disclosure record per served
// row BEFORE the plaintext is released (compose ADR § "Audit during offline
// serve"). KeyID travels inside the sealed payload's rows now.
func appendOfflineRecords(ios IO, stateDir string, rows []compose.SnapshotRow, binding crypto.SnapshotBinding, generation string) error {
	if len(rows) == 0 {
		return nil
	}
	aad, err := binding.AAD()
	if err != nil {
		return err
	}
	recs := make([]compose.OfflineRecord, 0, len(rows))
	for _, r := range rows {
		id, err := compose.NewRecordID()
		if err != nil {
			return err
		}
		recs = append(recs, compose.OfflineRecord{
			RecordID: id, KeyID: r.KeyID, KeyName: r.Name, Classification: r.Classification,
			OccurredAt: ios.now().UTC().Format(time.RFC3339Nano), CredentialID: aad.CredentialID,
			Generation: generation, ServedFrom: aad.IssuedAt,
			SnapshotReceipt: r.Receipt,
		})
	}
	return compose.Append(stateDir, recs)
}

// ---------------------------------------------------------------------------
// path / config discovery
// ---------------------------------------------------------------------------

func startDir(ios IO, projectDir string) string {
	if strings.TrimSpace(projectDir) != "" {
		return projectDir
	}
	return ios.Workdir
}

// findComposeConfig walks up from startDir looking for hikyo-compose.yaml.
func findComposeConfig(startDir string) (*compose.Config, string, error) {
	dir := startDir
	for {
		candidate := filepath.Join(dir, composeConfigName)
		raw, err := os.ReadFile(candidate)
		switch {
		case err == nil:
			cfg, perr := compose.ParseConfig(raw)
			if perr != nil {
				return nil, "", failf(ExitRefused, "%s: %v", candidate, perr)
			}
			return cfg, dir, nil
		case !errors.Is(err, os.ErrNotExist):
			return nil, "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir || strings.TrimSpace(parent) == "" {
			return nil, "", nil
		}
		dir = parent
	}
}

// composeIDGrammar is the repo's canonical resource-id grammar
// (api/openapi.yaml:8754 `^[a-z]{2,8}_[0-9a-fA-F-]{36}$`). There is no Go
// constant for it, so it is anchored here for the slug derivation.
var composeIDGrammar = regexp.MustCompile(`^[a-z]{2,8}_[0-9a-fA-F-]{36}$`)

// composeSlug derives the project slug. An explicit config slug (already
// grammar-checked as a path segment in ParseConfig) wins. Otherwise it is
// "<org>-<project>-<env>", but ONLY after validating each id against the repo id
// grammar so an unvalidated string cannot become a path segment (finding 2), and
// asserting containment so the derived state dir cannot escape.
func composeSlug(cfg *compose.Config, org, project, env string) (string, error) {
	if cfg != nil && strings.TrimSpace(cfg.Slug) != "" {
		return cfg.Slug, nil
	}
	for _, id := range []string{org, project, env} {
		if !composeIDGrammar.MatchString(id) {
			return "", failf(ExitUsage,
				"hikyo compose: cannot derive a project slug from %q — it is not a valid id (want %s); set an explicit `slug` in %s",
				id, composeIDGrammar.String(), composeConfigName)
		}
	}
	slug := org + "-" + project + "-" + env
	// Containment: the slug is a single path segment under the state dir, so a
	// join must not climb out of it (defence in depth over the grammar).
	if rel, err := filepath.Rel(".", slug); err != nil || rel != slug || strings.ContainsRune(slug, filepath.Separator) || strings.Contains(slug, "..") {
		return "", failf(ExitUsage, "hikyo compose: derived slug %q is not a safe path segment", slug)
	}
	return slug, nil
}

func composeStateDir(st *State, slug string) string {
	return filepath.Join(st.Dir(), "compose", slug)
}

// composeRuntimeDir resolves the tmpfs runtime directory (ops-spec § 6):
// config runtime_dir, else /run/hikyo/<slug> as root, else
// $XDG_RUNTIME_DIR/hikyo/<slug>. No runtime dir and not root is a usage error
// naming runtime_dir rather than a silent guess. The bool reports whether the
// path came from an EXPLICIT config runtime_dir (the operator's call on tmpfs)
// versus a derived DEFAULT (which the renderer requires to be tmpfs).
func composeRuntimeDir(ios IO, cfg *compose.Config, slug string) (string, bool, error) {
	if cfg != nil && strings.TrimSpace(cfg.RuntimeDir) != "" {
		return cfg.RuntimeDir, true, nil
	}
	if os.Geteuid() == 0 {
		return filepath.Join("/run/hikyo", slug), false, nil
	}
	if xdg := ios.Env.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		return filepath.Join(xdg, "hikyo", slug), false, nil
	}
	return "", false, failf(ExitUsage,
		"no runtime directory: not root and XDG_RUNTIME_DIR is unset. Set `runtime_dir` in %s, or run under a session with XDG_RUNTIME_DIR", composeConfigName)
}

func loadLocalKeys(stateDir string) (*crypto.LocalKeys, error) {
	keys, err := crypto.LoadOrCreateLocalKey(stateDir)
	if err != nil {
		return nil, failf(ExitRefused, "compose: local key: %v", err)
	}
	return keys, nil
}

// ---------------------------------------------------------------------------
// small pure helpers
// ---------------------------------------------------------------------------

// isUnavailable decides whether a failed fetch may fall back to offline serve.
// A throttled fetch qualifies exactly as it did before throttling had its own
// exit code (#806): the server cannot serve this box right now, which is the
// case the opt-in stale serve exists for.
func isUnavailable(err error) bool {
	var ce *Error
	return errors.As(err, &ce) && (ce.Code == ExitUnavailable || ce.Code == ExitRateLimited)
}

func allTargetKeyIDs(cfg *compose.Config) []string {
	set := map[string]struct{}{}
	for _, t := range cfg.Targets {
		for _, id := range t.Keys {
			set[id] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// targetKeyIDs is the per-target key-id membership map the cursor binds to
// (compose ADR § Cursor rules — membership is by immutable key id, per target).
func targetKeyIDs(cfg *compose.Config) map[string][]string {
	out := make(map[string][]string, len(cfg.Targets))
	for name, t := range cfg.Targets {
		out[name] = append([]string(nil), t.Keys...)
	}
	return out
}

func targetLoaderAcks(cfg *compose.Config) map[string][]string {
	out := make(map[string][]string, len(cfg.Targets))
	for name, t := range cfg.Targets {
		out[name] = append([]string(nil), t.AcknowledgeLoaderControl...)
	}
	return out
}

// bindSnapshotDelivery completes the already-validated local snapshot scope
// with one live response. PinnedRevision is the resolved pin when the server
// served a pin, else 0 (unpinned "current") — it is NOT schema revision.
func bindSnapshotDelivery(binding crypto.SnapshotBinding, resp apigen.DeliveryResponse) (crypto.SnapshotBinding, error) {
	pinned := int64(0)
	if resp.PinnedRevision != nil {
		pinned = *resp.PinnedRevision
	}
	return binding.WithDelivery(crypto.SnapshotBindingDelivery{
		CredentialID:   resp.CredentialId,
		PinnedRevision: pinned,
		ChangeToken:    resp.ChangeToken,
		Projection:     deliveryProjection(resp.Keys),
		// RFC3339Nano (not RFC3339): the server issues at sub-second precision, and
		// second-truncation would make two fetches within the same wall-clock
		// second collide on the snapshot high-water mark (equal issuance, different
		// ChangeToken → refused as a rollback) even though the second is legitimate
		// forward progress — bricking a publish-then-sync inside one second. Nano
		// precision keeps distinct issuances distinct; a true rollback still has a
		// strictly-older instant and is still refused. RFC3339Nano is valid RFC3339
		// (fractional seconds are permitted), so the stale-line spelling holds.
		IssuedAt:  resp.IssuedAt.UTC().Format(time.RFC3339Nano),
		ExpiresAt: resp.SnapshotExpiresAt.UTC().Format(time.RFC3339Nano),
	})
}

// deliveryProjection is the authorized projection recorded in the snapshot AAD,
// derived from what was delivered: `read` always, plus `reveal` when any
// delivered secret carried a value (the values-export rule mirrored). One
// function so the derivation cannot drift between save sites.
func deliveryProjection(keys []apigen.DeliveredKey) []string {
	proj := []string{"read"}
	for _, k := range keys {
		if k.Classification == apigen.KeyClassificationSecret && k.Value != nil {
			proj = append(proj, "reveal")
			break
		}
	}
	return proj
}
