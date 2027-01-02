package upgradecompat

import (
	"slices"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Masterminds/semver/v3"
)

// FirstSpanSequence starts the release line that stable releases and nightlies share. Every binary
// on it plans span edges. An earlier one does not, and its sequence says nothing about the other
// profile, so a span edge can leave an earlier release but never lead to one.
const FirstSpanSequence = 1751

// spanEdges returns the edges that leave the installed release without being declared one by one. A
// target admits them with what it signed: its exact migrations, and as its oldest declared source
// the oldest database that it upgrades directly. Raising that source later sends older
// installations over an intermediate release. The installed release must be authenticated by the
// current snapshot; its profile and its signing policy may differ from the target's.
func spanEdges(source InstalledSource, nodes []VerifiedNode) []Step {
	index := slices.IndexFunc(nodes, func(node VerifiedNode) bool {
		return source.Identity == releaseidentity.Source{Release: node.Identity()}
	})
	if index < 0 {
		return nil
	}
	engine, installed := source.Migrations.Engine, nodes[index]
	manifest, err := installed.Manifest(engine)
	schema, _ := installed.SchemaDigest(engine)
	if err != nil || !sameManifest(manifest, source.Migrations) || schema != source.SchemaSHA256 {
		return nil
	}
	var edges []Step
	for _, node := range nodes {
		if !spans(installed.Identity(), node.Identity()) {
			continue
		}
		for _, declaration := range node.state.declaration.Engines {
			if declaration.Migrations.Engine != engine || !extends(declaration.Migrations, manifest) || !admitsSince(declaration.Sources, manifest) {
				continue
			}
			edges = append(edges, Step{Source: source.Identity, Target: node.Identity(), Mode: Maintenance, SourceMigrations: manifest.Clone(), TargetMigrations: declaration.Migrations.Clone(), SourceSchemaSHA256: schema, TargetSchemaSHA256: declaration.SchemaSHA256, SourcePolicySHA256: installed.state.release.PolicyDigest(), TargetPolicySHA256: node.state.release.PolicyDigest(), Artifacts: node.state.release.Artifacts()})
		}
	}
	return edges
}

// spans reports whether the two identities allow a span edge. Between stable releases only a
// declared edge counts. A nightly can hold what the stable release with its own number lacks.
func spans(from, to releaseidentity.Identity) bool {
	if to.Sequence < FirstSpanSequence || to.Sequence <= from.Sequence {
		return false
	}
	if to.Profile == releaseidentity.NightlyV1 {
		return true
	}
	target, targetErr := semver.StrictNewVersion(to.Version)
	installed, installedErr := semver.StrictNewVersion(from.Version)
	return from.Profile == releaseidentity.NightlyV1 && targetErr == nil && installedErr == nil && releaseidentity.IsUpdate(target, installed)
}

// admitsSince reports whether the installed migrations include those of the oldest declared source.
// The fresh genesis has none and is no such source.
func admitsSince(sources []SourceEdge, installed releaseidentity.MigrationManifest) bool {
	var oldest *SourceEdge
	for i := range sources {
		if count := len(sources[i].Migrations.Entries); count > 0 && (oldest == nil || count < len(oldest.Migrations.Entries)) {
			oldest = &sources[i]
		}
	}
	return oldest != nil && extends(installed, oldest.Migrations)
}

// extends reports whether whole starts with exactly the migrations of start.
func extends(whole, start releaseidentity.MigrationManifest) bool {
	return whole.Engine == start.Engine && len(start.Entries) <= len(whole.Entries) && slices.Equal(whole.Entries[:len(start.Entries)], start.Entries)
}
