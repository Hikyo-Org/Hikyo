// nightly prepares and verifies public evidence. It never holds signing keys.
package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "nightly:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("require preflight, verify, policy-status, sources, or legacy-bridges")
	}
	fs := flag.NewFlagSet("nightly", flag.ContinueOnError)
	trust := fs.String("trust", "release/trust", "independently pinned public trust directory")
	var directories multiFlag
	fs.Var(&directories, "directory", "complete signed nightly download; sources accepts it repeatedly, newest predecessor first")
	sources := fs.String("sources", "release/compatibility/sources.json", "reviewed genesis/source edges")
	out := fs.String("out", "", "new source edges file")
	notAfterFlag := fs.String("not-after", "", "legacy-bridges: canonical UTC RFC 3339 expiry the owner chooses for the bridge, in the future and at most 30 days out")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	snapshot, policy, err := loadTrust(*trust)
	if err != nil {
		return fmt.Errorf("signed nightly bootstrap required: %w", err)
	}
	directory := ""
	if len(directories) == 1 {
		directory = directories[0]
	} else if len(directories) > 1 && args[0] != "sources" {
		return errors.New("only sources accepts multiple --directory values")
	}
	switch args[0] {
	case "preflight":
		_, err = fmt.Fprintf(output, "Authenticated nightly policy %s\n", releaseidentity.Hash(policy))
		return err
	case "verify":
		release, err := upgradebundle.VerifyNightlyDirectory(ctx, directory, snapshot)
		if err != nil {
			return err
		}
		return jsonwire.Encode(output, release.Identity())
	case "policy-status":
		// A declared source edge never crosses nightly policies, so a predecessor
		// signed under a superseded one is no declared source. Its installations
		// plan the crossing from its signed evidence.
		release, err := upgradebundle.VerifyNightlyDirectory(ctx, directory, snapshot)
		if err != nil {
			return err
		}
		status := "superseded"
		if release.PolicyDigest() == releaseidentity.Hash(policy) {
			status = "current"
		}
		_, err = fmt.Fprintln(output, status)
		return err
	case "legacy-bridges":
		// The expiry is the owner's decision at signing; the tool only refuses one outside the window.
		notAfter, err := time.Parse(time.RFC3339, *notAfterFlag)
		now := time.Now()
		if err != nil || notAfter.UTC().Format(time.RFC3339) != *notAfterFlag || !notAfter.After(now) || notAfter.Sub(now) > releasetrust.MaxBridgeWindow {
			return errors.New("legacy-bridges requires --not-after as canonical UTC RFC 3339, in the future and at most 30 days out")
		}
		release, err := upgradebundle.VerifyNightlyDirectory(ctx, directory, snapshot)
		if err != nil {
			return err
		}
		raw, err := read(filepath.Join(directory, releasetrust.CompatibilityArtifact))
		if err != nil {
			return err
		}
		node, err := upgradecompat.Bind(release, raw)
		if err != nil {
			return err
		}
		if err := os.Mkdir(*out, 0700); err != nil {
			return err
		}
		count := 0
		for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
			for _, source := range node.GenesisSources(engine) {
				if source.Identity.Genesis != releaseidentity.LegacyGenesisV1 {
					continue
				}
				manifest, err := node.Manifest(engine)
				if err != nil {
					return err
				}
				schema, err := node.SchemaDigest(engine)
				if err != nil {
					return err
				}
				statement := releasetrust.BridgeStatement{Schema: releasetrust.LegacyNightlyBridgeSchemaV2, NotAfter: notAfter.Format(time.RFC3339), SourceGenesis: releaseidentity.LegacyGenesisV1, Target: node.Identity(), TargetPolicySHA256: release.PolicyDigest(), SourceMigrations: source.Migrations, TargetMigrations: manifest, SourceSchemaSHA256: source.SchemaSHA256, TargetSchemaSHA256: schema, Mode: "maintenance"}
				statementRaw, err := json.Marshal(statement, jsonwire.Stable, jsontext.WithIndent("  "))
				if err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(*out, string(releaseidentity.Hash(statementRaw))+".json"), statementRaw, 0600); err != nil {
					return err
				}
				count++
			}
		}
		if count == 0 {
			return errors.New("target has no reviewed legacy schema candidates")
		}
		_, err = fmt.Fprintf(output, "%d unsigned legacy bridge proposals at %s; recovery signatures and catalog authorization required\n", count, *out)
		return err
	case "sources":
		var document struct {
			Schema  string                                                `json:"schema"`
			Engines map[releaseidentity.Engine][]upgradecompat.SourceEdge `json:"engines"`
		}
		raw, err := read(*sources)
		if err != nil {
			return err
		}
		if err := definitions.DecodeStrict(raw, &document); err != nil {
			return err
		}
		if document.Schema != "hikyo.dev/upgrade-sources/v1" || len(document.Engines) != 2 {
			return errors.New("invalid reviewed source inventory")
		}
		dropStableReleaseEdges(document.Engines)
		// Every verified predecessor becomes an exact-schema source edge, so a
		// route can skip a revoked or missing nightly as long as an older
		// declared predecessor still exists (#700). Identities must be distinct
		// and the count bounded; nothing here authorizes a route by itself.
		if len(directories) > MaxPredecessors {
			return fmt.Errorf("at most %d predecessor directories", MaxPredecessors)
		}
		seen := map[releaseidentity.Identity]bool{}
		for _, dir := range directories {
			release, err := upgradebundle.VerifyNightlyDirectory(ctx, dir, snapshot)
			if err != nil {
				return fmt.Errorf("%s: %w", dir, err)
			}
			raw, err := read(filepath.Join(dir, releasetrust.CompatibilityArtifact))
			if err != nil {
				return err
			}
			node, err := upgradecompat.Bind(release, raw)
			if err != nil {
				return err
			}
			if seen[node.Identity()] {
				return fmt.Errorf("%s: duplicate predecessor %s", dir, node.Identity().Version)
			}
			seen[node.Identity()] = true
			for engine, edges := range document.Engines {
				manifest, err := node.Manifest(engine)
				if err != nil {
					return err
				}
				schema, err := node.SchemaDigest(engine)
				if err != nil {
					return err
				}
				document.Engines[engine] = append(edges, upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: node.Identity()}, Migrations: manifest, SchemaSHA256: schema, Mode: upgradecompat.Maintenance})
			}
		}
		file, err := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		return errors.Join(jsonwire.Encode(file, document), file.Close())
	default:
		return errors.New("unknown nightly operation")
	}
}

// read bounds public documents and refuses symlinks and special files. These
// inputs are reviewed repository files or owned immutable download staging.
func read(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > releasetrust.MaxDocumentBytes {
		return nil, errors.New("expected bounded regular public document")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("public document changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(file, releasetrust.MaxDocumentBytes+1))
	if len(raw) > releasetrust.MaxDocumentBytes {
		return nil, errors.New("public document exceeds bound")
	}
	return raw, err
}

func loadTrust(directory string) (releasetrust.Snapshot, []byte, error) {
	var snapshot releasetrust.Snapshot
	rootRaw, err := read(filepath.Join(directory, "root.json"))
	if err != nil {
		return snapshot, nil, err
	}
	var root releasetrust.Root
	if err := definitions.DecodeStrict(rootRaw, &root); err != nil {
		return snapshot, nil, err
	}
	member := func(name string) ([]byte, error) {
		if name == "" || name == "." || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
			return nil, errors.New("unsafe public key name")
		}
		return read(filepath.Join(directory, name))
	}
	recovery, err := member(root.Recovery.PublicKey)
	if err != nil {
		return snapshot, nil, err
	}
	material := releasetrust.SnapshotMaterial{PrimaryKeys: map[string][]byte{}}
	for name, destination := range map[string]*[]byte{"metadata.json": &material.Metadata, "metadata.sigstore.json": &material.MetadataSignature, "catalog.json": &material.Catalog, "catalog.sigstore.json": &material.CatalogSignature} {
		*destination, err = member(name)
		if err != nil {
			return snapshot, nil, err
		}
	}
	var metadata releasetrust.Metadata
	if err := definitions.DecodeStrict(material.Metadata, &metadata); err != nil {
		return snapshot, nil, err
	}
	if len(metadata.PrimaryKeys) > 256 {
		return snapshot, nil, errors.New("too many primary keys")
	}
	for _, key := range metadata.PrimaryKeys {
		material.PrimaryKeys[key.ID], err = member(key.PublicKey)
		if err != nil {
			return snapshot, nil, err
		}
	}
	for name, destination := range map[string]*[]byte{
		"stable-policy.json": &material.StablePolicy, "stable-policy.sigstore.json": &material.StablePolicySignature,
		"stable-trusted-root.json": &material.StableTrustedRoot,
	} {
		*destination, err = member(name)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return snapshot, nil, err
		}
	}
	policyRaw, err := read(filepath.Join(directory, "nightly", "policy.json"))
	if err != nil {
		return snapshot, nil, err
	}
	material.NightlyPolicy = policyRaw
	snapshot, err = releasetrust.VerifySnapshot(releasetrust.PinnedTrust{Root: rootRaw, RecoveryPublicKey: recovery}, material, releaseidentity.SnapshotFloor{})
	if err != nil {
		return snapshot, nil, err
	}
	var policy releasetrust.NightlyPolicy
	if err := definitions.DecodeStrict(policyRaw, &policy); err != nil {
		return snapshot, nil, err
	}
	if err := policy.Validate(); err != nil {
		return snapshot, nil, err
	}
	trustedRoot, err := read(filepath.Join(directory, "nightly", "trusted-root.json"))
	if err != nil {
		return snapshot, nil, err
	}
	var catalog releasetrust.Catalog
	if err := definitions.DecodeStrict(material.Catalog, &catalog); err != nil {
		return snapshot, nil, err
	}
	if !slices.Contains(catalog.NightlyPolicies, releaseidentity.Hash(policyRaw)) || releaseidentity.Hash(trustedRoot) != policy.TrustedRootSHA256 {
		return snapshot, nil, errors.New("nightly policy or Sigstore roots lack recovery authorization")
	}
	return snapshot, policyRaw, nil
}

// MaxPredecessors bounds how many signed predecessors one nightly declares as
// direct upgrade sources. Each costs a full verified release download in CI.
const MaxPredecessors = 8

// dropStableReleaseEdges removes the reviewed stable release-source edges: a
// nightly declaration names no stable source (the planner derives that crossing
// from the installed release), and sources.json carries them for stable releases only.
func dropStableReleaseEdges(engines map[releaseidentity.Engine][]upgradecompat.SourceEdge) {
	for engine, edges := range engines {
		engines[engine] = slices.DeleteFunc(edges, func(edge upgradecompat.SourceEdge) bool {
			return edge.Source.IsRelease() && edge.Source.Release.Profile != releaseidentity.NightlyV1
		})
	}
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
