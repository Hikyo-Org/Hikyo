package upgradegate_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// An older build could admit a route through an expiry-free v1 bridge. Even when the control row says
// so, for exactly the evidence given, the startup check refuses it. Admission refuses it too, so the
// test writes the row.
func TestStartupCheckRefusesAnAdmittedRouteThroughAV1Bridge(t *testing.T) {
	t.Parallel()
	cfg := upgradegate.GateStoreForProcessTest(t, releaseidentity.SQLite)
	empty := releaseidentity.MigrationManifest{Engine: cfg.Engine, Entries: []releaseidentity.Migration{}}
	inspected, err := upgrade.Inspect(t.Context(), cfg, empty)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/sqlite", cfg.Engine)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := upgrade.PinnedLegacyManifest(cfg.Engine)
	if err != nil {
		t.Fatal(err)
	}
	legacySchema := releaseidentity.Hash([]byte("legacy schema"))
	declare := func(profile releaseidentity.Profile, version string, sequence uint64, commit string, migrations releaseidentity.MigrationManifest, schema releaseidentity.Digest, sources []upgradecompat.SourceEdge) []byte {
		return trustfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: profile, Version: version, Sequence: sequence, Commit: commit,
			Engines: []upgradecompat.EngineDeclaration{{Migrations: migrations, SchemaSHA256: schema, Sources: sources}}})
	}
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Genesis: releaseidentity.LegacyGenesisV1}, Migrations: legacy, SchemaSHA256: legacySchema}
	f, nightly, _ := trustfixture.Nightly(t, declare(releaseidentity.NightlyV1, "1.1.0-nightly.1", 2, strings.Repeat("a", 40), legacy.Clone(), legacySchema, []upgradecompat.SourceEdge{}), false)
	a := f.AddStable(t, "1.0.1", 1, strings.Repeat("a", 40), declare(releaseidentity.StableV1, "1.0.1", 1, strings.Repeat("a", 40), manifest, upgradegate.GateCurrentSchemaForTest(t, cfg.Engine),
		[]upgradecompat.SourceEdge{{Source: releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}, Migrations: empty, SchemaSHA256: inspected.CatalogDigest, Mode: upgradecompat.Maintenance}}))
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	request := upgradegate.Request{StateDirectory: directory, Store: cfg, BundleDirectory: upgradegate.WriteBridgeBundleForTest(t, f, []trustfixture.SignedRelease{a}, nil), Pinned: f.Pinned, Migrations: store.MigrationsFS, MigrationDirectory: "migrations/sqlite",
		Mode: upgradegate.Boot, AllowMigrations: true, RootKey: bytes.Repeat([]byte{37}, crypto.KeySize), Target: a.Identity, InitialOperatorPublicKey: f.PrimaryPublic}
	booted, err := upgradegate.RunSignedGateProcessFixture(t, request, a.Material.Compatibility)
	if err != nil {
		t.Fatal(err)
	}

	// The bundle now also has the nightly release and the v1 bridge to it.
	flat := t.TempDir()
	put := func(name string, raw []byte) {
		if err := os.WriteFile(filepath.Join(flat, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, reader := range nightly.Artifacts {
		raw, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		put(name, raw)
	}
	put("release-manifest.json", nightly.Manifest)
	put("release-manifest.sigstore.json", nightly.Bundle)
	releases := t.TempDir()
	release, err := upgradebundle.CopyNightlyPlatformRelease(t.Context(), flat, releases, f.Snapshot(t), "")
	if err != nil {
		t.Fatal(err)
	}
	target := release.Identity()
	statement := releasetrust.BridgeStatement{Schema: releasetrust.LegacyNightlyBridgeSchemaV2, NotAfter: time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second).Format(time.RFC3339), SourceGenesis: releaseidentity.LegacyGenesisV1, Target: target, TargetPolicySHA256: releaseidentity.Hash(nightly.Policy),
		SourceMigrations: legacy, TargetMigrations: legacy, SourceSchemaSHA256: legacySchema, TargetSchemaSHA256: legacySchema, Mode: "maintenance"}
	v2 := f.AddBridge(t, statement)
	statement.Schema, statement.NotAfter = "hikyo.dev/legacy-nightly-bridge/v1", ""
	v1 := f.AddBridge(t, statement)
	f.Catalog.Sequence++
	request.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, f, []trustfixture.SignedRelease{a}, []releasetrust.BridgeMaterial{v2, v1})
	if err := os.CopyFS(filepath.Join(request.BundleDirectory, "releases"), os.DirFS(releases)); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(request.BundleDirectory, "index.json")
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	var index upgradebundle.Index
	if err := json.Unmarshal(raw, &index); err != nil {
		t.Fatal(err)
	}
	index.Releases = append(index.Releases, upgradebundle.ReleaseEntry{Profile: releaseidentity.NightlyV1, ManifestSHA256: target.ManifestSHA256})
	if err := os.WriteFile(indexPath, trustfixture.JSON(t, index), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle, err := upgradebundle.Load(t.Context(), request.BundleDirectory, f.Pinned, booted.State.Floor)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil }).Plan(source, target)
	if err != nil {
		t.Fatal(err)
	}
	steps := plan.Steps()
	steps[0].BridgeSHA256 = releaseidentity.Hash(v1.Statement)
	v1Route := releaseidentity.Hash(trustfixture.JSON(t, struct {
		Schema string                        `json:"schema"`
		Source upgradecompat.InstalledSource `json:"source"`
		Target releaseidentity.Identity      `json:"target"`
		Steps  []upgradecompat.Step          `json:"steps"`
	}{"hikyo.dev/upgrade-route/v1", source, target, steps}))

	// The evidence an older build would have taken for that route.
	operator, err := backupreceipt.PinOperator(booted.State.InstanceID, f.PrimaryPublic)
	if err != nil {
		t.Fatal(err)
	}
	nonce := func() backupreceipt.Nonce {
		value, err := backupreceipt.NewNonce()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	migrationDigest, err := legacy.Digest()
	if err != nil {
		t.Fatal(err)
	}
	issued, incarnation := time.Now().UTC().Truncate(time.Second), nonce()
	receipt := trustfixture.JSON(t, backupreceipt.Receipt{Format: backupreceipt.ReceiptFormat, CiphertextSHA256: legacySchema, CiphertextBytes: 1, ManifestSHA256: legacySchema, Snapshot: backupreceipt.Snapshot{
		Authority: backupreceipt.LegacyProposalAuthority, BackupID: nonce(), InstanceID: booted.State.InstanceID, Engine: cfg.Engine, SourceIdentity: source.Identity, SourceSchemaSHA256: legacySchema, MigrationSHA256: migrationDigest,
		RecoveryIncarnation: incarnation, RouteGeneration: 1, CreatedAt: issued, RecipientFingerprints: []string{"age-x25519-sha256:" + strings.Repeat("4", 64)}}})
	attestation := backupreceipt.Attestation{Authority: backupreceipt.LegacyProposalAuthority, Format: backupreceipt.AttestationFormat, ReceiptSHA256: releaseidentity.Hash(receipt), RouteSHA256: v1Route, BridgeSHA256: []releaseidentity.Digest{releaseidentity.Hash(v1.Statement)},
		TargetIdentity: target, InstanceID: booted.State.InstanceID, RecoveryIncarnation: incarnation, RouteGeneration: 1, OperatorKeyID: operator.KeyID(), IssuedAt: issued, ExpiresAt: issued.Add(time.Hour), Nonce: nonce()}
	request.Evidence = backupreceipt.EvidenceMaterial{Receipt: receipt, Attestation: trustfixture.JSON(t, attestation)}
	request.Evidence.Signature = trustfixture.Sign(t, f.PrimarySigner, request.Evidence.Attestation)
	request.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) { return nil, nil }
	check := func() error {
		return upgradegate.PreflightSignedGateProcessFixture(t, request, a.Material.Compatibility, filepath.Join(t.TempDir(), "absent.age"))
	}
	admitted := func(route releaseidentity.Digest) {
		upgradegate.RewritePending(t, cfg, func(pending *upgrade.Operation) {
			use := &upgrade.AttestationUse{Authority: string(attestation.Authority), EvidenceDigest: request.Evidence.Digest(), OperatorKeyID: attestation.OperatorKeyID, InstanceID: attestation.InstanceID, RouteGeneration: 1, RouteDigest: route, IssuedAt: issued, ExpiresAt: attestation.ExpiresAt}
			if use.Nonce.UnmarshalText([]byte(attestation.Nonce)) != nil || use.RecoveryIncarnation.UnmarshalText([]byte(incarnation)) != nil {
				t.Fatal("invalid evidence nonce")
			}
			pending.RouteDigest, pending.Acceptance.Attestation = route, use
		})
	}
	admitted(v1Route)
	if err := check(); !errors.Is(err, upgradebundle.ErrLegacyBridgeCannotResume) {
		t.Errorf("admitted through the v1 bridge: %v", err)
	}
	// Control: the same evidence and row, with the v2 bridge of the pair, gets past the route.
	attestation.RouteSHA256, attestation.BridgeSHA256 = plan.Digest(), plan.BridgeDigests()
	request.Evidence.Attestation = trustfixture.JSON(t, attestation)
	request.Evidence.Signature = trustfixture.Sign(t, f.PrimarySigner, request.Evidence.Attestation)
	admitted(plan.Digest())
	if err := check(); err == nil || err.Error() != "upgrade backup could not be opened" {
		t.Errorf("admitted through the v2 bridge: %v", err)
	}
}
