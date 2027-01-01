package upgradecompat_test

import (
	"encoding/json/v2"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// The next stable release must be reachable from every published one in a single
// hop: v1.1.0 declares no edge from v1.0.0 (#1422). Each edge must repeat what that
// release published. A wrong one does not fall away, it fails the whole route. That the
// migrations are a prefix of the current ones is checked by the declaration generator.
func TestStableSourcesNameEveryPublishedRelease(t *testing.T) {
	raw, err := os.ReadFile("../../release/compatibility/sources.json")
	if err != nil {
		t.Fatal(err)
	}
	var sources struct {
		Schema  string                                                `json:"schema"`
		Engines map[releaseidentity.Engine][]upgradecompat.SourceEdge `json:"engines"`
	}
	if err := json.Unmarshal(raw, &sources, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"1.0.0", "1.1.0"} {
		published, err := os.ReadFile("../releasetrust/testdata/stable-v" + version + "/release-manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		var manifest releasetrust.Manifest
		if err := json.Unmarshal(published, &manifest); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(manifest.Artifacts, func(a releasetrust.Artifact) bool { return a.Name == releasetrust.CompatibilityArtifact })
		if i < 0 {
			t.Fatalf("v%s manifest binds no compatibility declaration", version)
		}
		want := releaseidentity.Identity{Profile: releaseidentity.StableV1, Version: version, Sequence: uint64(manifest.ReleaseSequence), Commit: manifest.SourceCommit, CompatibilitySHA256: releaseidentity.Digest(manifest.Artifacts[i].SHA256), ManifestSHA256: releaseidentity.Hash(published)}
		declared, err := os.ReadFile("../releasetrust/testdata/stable-v" + version + "/" + releasetrust.CompatibilityArtifact)
		if err != nil {
			t.Fatal(err)
		}
		if releaseidentity.Hash(declared) != want.CompatibilitySHA256 {
			t.Fatalf("v%s declaration differs from its published manifest", version)
		}
		declaration, err := upgradecompat.Parse(declared)
		if err != nil {
			t.Fatal(err)
		}
		if len(declaration.Engines) != 2 {
			t.Fatalf("v%s declares %d engines, want 2", version, len(declaration.Engines))
		}
		for _, release := range declaration.Engines {
			engine := release.Migrations.Engine
			edges := slices.DeleteFunc(slices.Clone(sources.Engines[engine]), func(edge upgradecompat.SourceEdge) bool { return edge.Source.Release != want })
			if len(edges) != 1 {
				t.Errorf("%s: %d edges from the published v%s, want 1", engine, len(edges), version)
				continue
			}
			if !reflect.DeepEqual(edges[0].Migrations, release.Migrations) || edges[0].SchemaSHA256 != release.SchemaSHA256 {
				t.Errorf("%s: the edge from v%s differs from what that release published", engine, version)
			}
		}
	}
}

// The oldest legacy source is the floor of span edges: the oldest database that a release
// upgrades directly. The first published nightly, run 27, is the oldest published release and
// has 49 migrations.
func TestStableSourcesKeepTheFloorAtTheOldestPublishedRelease(t *testing.T) {
	raw, err := os.ReadFile("../../release/compatibility/sources.json")
	if err != nil {
		t.Fatal(err)
	}
	var sources struct {
		Engines map[releaseidentity.Engine][]upgradecompat.SourceEdge `json:"engines"`
	}
	if err := json.Unmarshal(raw, &sources); err != nil {
		t.Fatal(err)
	}
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		if !slices.ContainsFunc(sources.Engines[engine], func(edge upgradecompat.SourceEdge) bool {
			count := len(edge.Migrations.Entries)
			return edge.Source.Genesis == releaseidentity.LegacyGenesisV1 && count > 0 && count <= 49
		}) {
			t.Errorf("%s: no legacy source with at most 49 migrations. This entry is the oldest database that every release upgrades directly; to raise it, replace it with an entry at the new floor and raise the limit in this test, never delete it, or older installations lose their route.", engine)
		}
	}
}
