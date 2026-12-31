package releasetrust_test

import (
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// The first nightly carries the number of the stable release before it, as every nightly up to
// 2026 does. The second one carries the next patch version.
func TestSignedBridgeCannotReturnNightlyToItsOwnNumber(t *testing.T) {
	const oldStyle, newStyle = "1.1.0-nightly.20260911.1.gaaaaaaaa", "1.1.1-nightly.20270102.150.gaaaaaaaa"
	for _, tc := range []struct {
		nightly, version string
		allowed          bool
	}{
		{oldStyle, "1.0.9", false}, {oldStyle, "1.1.0", false}, {oldStyle, "1.1.0+rebuilt", false}, {oldStyle, "1.1.0-rc.1", false},
		{oldStyle, "1.1.1", true}, {oldStyle, "1.2.0", true},
		{newStyle, "1.1.0", false}, {newStyle, "1.1.1", false}, {newStyle, "1.1.1-rc.1", false},
		{newStyle, "1.1.2", true}, {newStyle, "1.2.0", true},
	} {
		t.Run(tc.nightly+"/"+tc.version, func(t *testing.T) {
			f := testfixture.New(t)
			digest := releaseidentity.Hash([]byte("fixture"))
			source := releaseidentity.Identity{
				Profile: releaseidentity.NightlyV1, Version: tc.nightly,
				Sequence: 10, Commit: strings.Repeat("a", 40), CompatibilitySHA256: digest, ManifestSHA256: digest,
			}
			target := source
			target.Profile, target.Version, target.Sequence = releaseidentity.StableV1, tc.version, 11
			migrations := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}}
			material := f.AddBridge(t, releasetrust.BridgeStatement{
				Schema: releasetrust.BridgeSchemaV2, NotAfter: "2099-01-01T00:00:00Z", Source: source, Target: target,
				SourcePolicySHA256: digest, TargetPolicySHA256: digest,
				SourceMigrations: migrations, TargetMigrations: migrations,
				SourceSchemaSHA256: digest, TargetSchemaSHA256: digest, Mode: "maintenance",
			})
			_, err := releasetrust.VerifyBridge(f.Snapshot(t), material)
			if (err == nil) != tc.allowed {
				t.Fatalf("VerifyBridge = %v; want allowed=%v", err, tc.allowed)
			}
			if !tc.allowed && !strings.Contains(err.Error(), "wait for a stable release above it or stay on nightly") {
				t.Fatalf("unexpected refusal: %v", err)
			}
		})
	}
}
