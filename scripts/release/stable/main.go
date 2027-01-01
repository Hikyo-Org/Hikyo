// stable prepares public release documents and verifies downloaded evidence.
// It never reads a private key or grants publication authority.
package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Masterminds/semver/v3"
)

const keylessID = "github-actions-stable"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "stable release:", err)
		os.Exit(1)
	}
}

func run(args []string, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("require policy, preflight, candidate, verify-draft, prepare, verify, or verify-desktop")
	}
	fs := flag.NewFlagSet("stable", flag.ContinueOnError)
	trust := fs.String("trust", "release/trust", "independently pinned public trust directory")
	directory := fs.String("directory", "", "complete signed release directory")
	version := fs.String("version", "", "expected release version without v")
	commit := fs.String("commit", "", "expected full source commit")
	out := fs.String("out", "", "new public document path")
	state := fs.String("state", "", "persisted rollback/equivocation floor")
	latest := fs.Bool("latest", false, "require signed latest release")
	published := fs.Bool("published", false, "verify publication evidence (does not publish)")
	trustOnly := fs.Bool("trust-only", false, "authenticate current trust without selecting a release")
	historical := fs.Bool("historical", false, "verify an authorized older release against current trust")
	only := fs.String("artifact", "", "verify: authenticate only this release archive and the documents that authorize it")
	signed := fs.Int64("sequence", 0, "candidate: rederive with the sequence an earlier job resolved")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *historical && *latest {
		return errors.New("latest and historical are mutually exclusive")
	}
	if *only != "" && (args[0] != "verify" || *trustOnly || *historical) {
		return errors.New("artifact selection applies only to verification of a current release")
	}
	if *signed != 0 && args[0] != "candidate" {
		return errors.New("sequence applies only to candidate")
	}
	loaded, err := loadTrust(*trust)
	if err != nil {
		return err
	}
	if args[0] == "policy" {
		return createPolicy(loaded, *trust, *out)
	}
	if !loaded.snapshot.StableKeylessEnabled() && !(args[0] == "verify" && *historical) {
		return errors.New("stable keyless policy has not been recovery-authorized; run the one-time setup")
	}
	switch args[0] {
	case "preflight":
		_, err := fmt.Fprintln(output, "Authenticated stable keyless release policy")
		return err
	case "candidate":
		candidate, err := nextCandidate(loaded, *version, *commit, *signed)
		if err != nil {
			return err
		}
		return writeCandidate(*out, candidate)
	case "verify-draft":
		if _, _, err := verifyDraft(loaded, *directory, *version, *commit, *published); err != nil {
			return err
		}
		_, err := fmt.Fprintln(output, "Authenticated signed draft; its trust metadata still needs the recovery signature")
		return err
	case "prepare":
		return prepare(loaded, *directory, *version, *commit, *out)
	case "verify-desktop":
		return verifyDesktop(loaded, *directory, *version, *commit, output)
	case "verify":
		if *trustOnly {
			return verifyTrustOnly(loaded, *state, output)
		}
		return verifyDirectory(loaded, *directory, *version, *commit, *state, *only, *latest, *published, *historical, output)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

type publicTrust struct {
	pinned   releasetrust.PinnedTrust
	material releasetrust.SnapshotMaterial
	snapshot releasetrust.Snapshot
	metadata releasetrust.Metadata
	catalog  releasetrust.Catalog
}

func readDocument(directory, name string) ([]byte, error) {
	if !releaseidentity.SafeName(name) {
		return nil, errors.New("unsafe public document name")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("public document %s is not a regular file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, releasetrust.MaxDocumentBytes+1))
	if len(raw) > releasetrust.MaxDocumentBytes {
		return nil, errors.New("public document exceeds byte bound")
	}
	return raw, err
}

func loadTrust(directory string) (publicTrust, error) {
	var t publicTrust
	var err error
	t.pinned.Root, err = readDocument(directory, "root.json")
	if err != nil {
		return t, err
	}
	var root releasetrust.Root
	if err := definitions.DecodeStrict(t.pinned.Root, &root); err != nil {
		return t, err
	}
	t.pinned.RecoveryPublicKey, err = readDocument(directory, root.Recovery.PublicKey)
	if err != nil {
		return t, err
	}
	for name, dst := range map[string]*[]byte{
		"metadata.json": &t.material.Metadata, "metadata.sigstore.json": &t.material.MetadataSignature,
		"catalog.json": &t.material.Catalog, "catalog.sigstore.json": &t.material.CatalogSignature,
	} {
		*dst, err = readDocument(directory, name)
		if err != nil {
			return t, err
		}
	}
	if err := definitions.DecodeStrict(t.material.Metadata, &t.metadata); err != nil {
		return t, err
	}
	if err := definitions.DecodeStrict(t.material.Catalog, &t.catalog); err != nil {
		return t, err
	}
	if len(t.metadata.PrimaryKeys) > 256 {
		return t, errors.New("public key inventory exceeds bound")
	}
	t.material.PrimaryKeys = map[string][]byte{}
	for _, key := range t.metadata.PrimaryKeys {
		raw, err := readDocument(directory, key.PublicKey)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && (key.Revoked || (key.Pending != nil && *key.Pending)) {
				continue
			}
			return t, err
		}
		t.material.PrimaryKeys[key.ID] = raw
	}
	for name, dst := range map[string]*[]byte{
		"stable-policy.json": &t.material.StablePolicy, "stable-policy.sigstore.json": &t.material.StablePolicySignature,
		"stable-trusted-root.json": &t.material.StableTrustedRoot,
	} {
		*dst, err = readDocument(directory, name)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return t, err
		}
	}
	t.material.NightlyPolicy, err = readDocument(filepath.Join(directory, "nightly"), "policy.json")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return t, err
	}
	t.snapshot, err = releasetrust.VerifySnapshot(t.pinned, t.material, releasetrust.SnapshotFloor{})
	return t, err
}

func createPolicy(t publicTrust, directory, out string) error {
	if len(t.material.StablePolicy) != 0 {
		return errors.New("stable policy already exists; policy rotation requires explicit review")
	}
	raw, err := readDocument(filepath.Join(directory, "nightly"), "policy.json")
	if err != nil {
		return err
	}
	var nightly releasetrust.NightlyPolicy
	if err := definitions.DecodeStrict(raw, &nightly); err != nil {
		return err
	}
	if err := nightly.Validate(); err != nil {
		return err
	}
	if !slices.Contains(t.catalog.NightlyPolicies, releaseidentity.Hash(raw)) {
		return errors.New("nightly policy lacks current recovery authorization")
	}
	trustedRoot, err := readDocument(filepath.Join(directory, "nightly"), "trusted-root.json")
	if err != nil {
		return err
	}
	if releaseidentity.Hash(trustedRoot) != nightly.TrustedRootSHA256 {
		return errors.New("Sigstore root hash mismatch")
	}
	nightly.Schema = "hikyo.dev/stable-policy/v1"
	nightly.WorkflowPath = ".github/workflows/release.yml"
	nightly.ProtectedRef = "refs/tags/v*"
	nightly.RevokedManifests = []releaseidentity.Digest{}
	minimum := int64(1)
	if t.metadata.HighestReleaseSequence != nil {
		minimum = *t.metadata.HighestReleaseSequence + 1
	}
	policy := releasetrust.StablePolicy{NightlyPolicy: nightly, MinimumReleaseSequence: minimum,
		PrimaryKeysSHA256: releasetrust.PrimaryKeysDigest(t.metadata.PrimaryKeys),
		NightlyPolicies:   slices.Clone(t.catalog.NightlyPolicies), Bridges: slices.Clone(t.catalog.Bridges)}
	if err := policy.Validate(); err != nil {
		return err
	}
	return writeNewJSON(out, policy)
}

// nextCandidate resolves the next stable release. Stable releases and nightlies
// share one sequence line: a nightly takes ten times its run number, and a stable
// release goes above the highest stable and every nightly in its history. A
// nonzero signed is the sequence an earlier step already resolved for commit:
// it may be below a nightly that was tagged since, which only warns.
func nextCandidate(t publicTrust, version, commit string, signed int64) (releasetrust.Candidate, error) {
	var result releasetrust.Candidate
	v, err := semver.StrictNewVersion(version)
	if err != nil || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(commit) {
		return result, errors.New("strict version and full source commit required")
	}
	highest := int64(0)
	if t.metadata.HighestReleaseSequence != nil {
		highest = *t.metadata.HighestReleaseSequence
		previous, err := semver.StrictNewVersion(*t.metadata.HighestRelease)
		if err != nil || !v.GreaterThan(previous) {
			return result, errors.New("new version must be greater than signed latest")
		}
	}
	runs, err := nightlyRuns(commit)
	if err != nil {
		return result, fmt.Errorf("nightly tag lookup: %w", err)
	}
	newest := slices.Max(runs)
	sequence := max(highest, 10*newest) + 1
	if signed != 0 {
		// A nightly tagged on the commit or an ancestor after that step raises the
		// computed value, so requiring equality would break a release halfway.
		run := (signed - 1) / 10
		if signed <= highest || signed != highest+1 && (signed != 10*run+1 || !slices.Contains(runs, run)) {
			return result, fmt.Errorf("release sequence %d is neither one above the highest stable %d nor one above ten times the run of a nightly in the history of the commit; fetch the nightly tags if they are stale", signed, highest)
		}
		sequence = signed
		if 10*newest > sequence {
			_, _ = fmt.Fprintf(warnings, "warning: nightly run %d (sequence %d) is now in the history of the release commit; its installations cannot go to release sequence %d\n", newest, 10*newest, sequence)
		}
	}
	if sequence < upgradecompat.FirstSpanSequence {
		return result, fmt.Errorf("release sequence %d is below %d, the first of the shared release line; fetch the nightly tags", sequence, upgradecompat.FirstSpanSequence)
	}
	if sequence%10 == 0 {
		return result, fmt.Errorf("release sequence %d belongs to nightly run %d; publish a nightly from this history first", sequence, sequence/10)
	}
	if sequence < 1 || sequence > 9007199254740991 || sequence == math.MaxInt64 {
		return result, errors.New("release sequence exhausted")
	}
	policy, enabled := t.snapshot.StablePolicy()
	if !enabled || sequence < policy.MinimumReleaseSequence {
		return result, errors.New("release sequence is outside delegated stable policy")
	}
	if err := releaseidentity.ValidateTarget(releaseidentity.StableV1, version, uint64(sequence), commit); err != nil {
		return result, err
	}
	for _, existing := range t.metadata.Releases {
		if existing.Version == version || existing.Sequence == sequence {
			return result, errors.New("release version or sequence already authorized")
		}
	}
	result = releasetrust.Candidate{Version: version, Sequence: sequence, Commit: commit, KeyID: keylessID, PublicKey: "stable-policy.json"}
	return result, nil
}

var nightlyTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+-nightly\.[0-9]{8}\.([1-9][0-9]{0,14})\.g([0-9a-f]{8})$`)

// nightlyRuns is a variable so that tests of other rules need no tagged history.
var nightlyRuns = taggedNightlyRuns

var warnings io.Writer = os.Stderr

// taggedNightlyRuns returns the run numbers of the nightly tags on commit and its
// ancestors, in the repository of the working directory. It never returns none.
func taggedNightlyRuns(commit string) ([]int64, error) {
	git := func(args ...string) (string, error) {
		// #nosec G204 -- Fixed command; the only variable is the commit, 40 hex digits checked by nextCandidate.
		out, err := exec.CommandContext(context.Background(), "git", args...).Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(exit.Stderr))
		}
		return string(out), err
	}
	shallow, err := git("rev-parse", "--is-shallow-repository")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(shallow) != "false" {
		return nil, errors.New("shallow clone hides nightly tags; fetch full history and tags")
	}
	// The last field is the commit: *objectname is empty for a lightweight tag.
	// for-each-ref, because * stops at a slash there and column settings do not apply.
	tags, err := git("for-each-ref", "--merged", commit, "--format=%(refname:strip=2) %(objectname) %(*objectname)", "refs/tags/v*-nightly.*")
	if err != nil {
		return nil, err
	}
	// A run counts only if every tag of it points at the commit that it names.
	matches := map[int64]bool{}
	highest := int64(0)
	for line := range strings.Lines(tags) {
		fields := strings.Fields(line)
		parts := nightlyTag.FindStringSubmatch(fields[0])
		if parts == nil {
			return nil, fmt.Errorf("malformed nightly tag %q", fields[0])
		}
		run, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return nil, err
		}
		named := strings.HasPrefix(fields[len(fields)-1], parts[2])
		if seen, ok := matches[run]; ok {
			named = named && seen
		}
		matches[run] = named
		highest = max(highest, run)
	}
	if highest == 0 {
		return nil, errors.New("no nightly tag in the history of the release commit; fetch full history and tags")
	}
	if !matches[highest] {
		return nil, fmt.Errorf("nightly tag of run %d does not point at the commit that it names", highest)
	}
	runs := []int64{}
	for run, named := range matches {
		if named {
			runs = append(runs, run)
		}
	}
	return runs, nil
}

// prepare writes the metadata and catalog that authorize a verified draft into the
// new directory out, for the maintainer to sign with the recovery key. Both come
// from the committed trust and the draft's manifest digest alone: a recovery
// signature may change any trust field, so nothing the workflow produced may
// reach it (stable-workflow-signing ADR).
func prepare(t publicTrust, directory, version, commit, out string) error {
	manifest, candidate, err := verifyDraft(t, directory, version, commit, false)
	if err != nil {
		return err
	}
	if t.metadata.Sequence >= 9007199254740991 || t.catalog.Sequence >= 9007199254740991 {
		return errors.New("trust sequence exhausted")
	}
	metadata := t.metadata
	metadata.Sequence++
	metadata.Event.Type, metadata.Event.SignedBy = "release", metadata.Recovery.ID
	metadata.SourceCommit, metadata.ReleaseTag = "", ""
	metadata.HighestRelease, metadata.HighestReleaseSequence = &candidate.Version, &candidate.Sequence
	metadata.PendingRelease = nil
	metadata.Releases = append(slices.Clone(metadata.Releases), releasetrust.Release{Version: candidate.Version, Sequence: candidate.Sequence, ManifestSHA256: string(manifest)})
	metadataRaw, err := marshal(metadata)
	if err != nil {
		return err
	}
	// The nightly policies and bridges stay exactly as the recovery key left them.
	catalog := t.catalog
	catalog.Sequence++
	catalog.StableMetadataSHA256 = releaseidentity.Hash(metadataRaw)
	catalog.StablePolicySHA256 = releaseidentity.Hash(t.material.StablePolicy)
	if out == "" {
		return errors.New("new output path is required")
	}
	if err := os.Mkdir(out, 0o700); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(out, "metadata.json"), metadataRaw); err != nil {
		return err
	}
	return writeNewJSON(filepath.Join(out, "catalog.json"), catalog)
}

func marshal(value any) ([]byte, error) {
	raw, err := json.Marshal(value, jsonwire.Stable, jsontext.WithIndent("  "))
	return append(raw, '\n'), err
}

func writeNewJSON(path string, value any) error {
	raw, err := marshal(value)
	if err != nil {
		return err
	}
	return writeNew(path, raw)
}

func writeCandidate(path string, candidate releasetrust.Candidate) error {
	// Match jq -cS canonical candidate bytes used by the shell release tools.
	ordered := struct {
		Commit    string `json:"commit"`
		KeyID     string `json:"key_id"`
		PublicKey string `json:"public_key"`
		Sequence  int64  `json:"sequence"`
		Version   string `json:"version"`
	}{candidate.Commit, candidate.KeyID, candidate.PublicKey, candidate.Sequence, candidate.Version}
	raw, err := json.Marshal(ordered, jsonwire.Stable)
	if err != nil {
		return err
	}
	return writeNew(path, append(raw, '\n'))
}

func writeNew(path string, raw []byte) error {
	if path == "" {
		return errors.New("new output path is required")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, bytes.NewReader(raw))
	return errors.Join(err, f.Sync(), f.Close())
}
