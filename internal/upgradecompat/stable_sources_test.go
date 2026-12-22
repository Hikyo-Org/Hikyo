package upgradecompat_test

import (
	"encoding/json/v2"
	"os"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// The next stable release must be reachable from every published one in a single
// hop: v1.1.0 declares no edge from v1.0.0 (#1422). The published manifests bind
// each edge's identity and declaration digest; check-compatibility-unchanged.sh
// compares the migrations and schema with the published declaration itself.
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
		for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
			current, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/"+string(engine), engine)
			if err != nil {
				t.Fatal(err)
			}
			edges := slices.DeleteFunc(slices.Clone(sources.Engines[engine]), func(edge upgradecompat.SourceEdge) bool { return edge.Source.Release != want })
			if len(edges) != 1 {
				t.Errorf("%s: %d edges from the published v%s, want 1", engine, len(edges), version)
				continue
			}
			entries := edges[0].Migrations.Entries
			if len(entries) == 0 || len(entries) > len(current.Entries) || !slices.Equal(entries, current.Entries[:len(entries)]) {
				t.Errorf("%s: v%s migrations are no prefix of the current ones", engine, version)
			}
		}
	}
}
