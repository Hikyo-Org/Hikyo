// Package recoverybridge derives the exact, unsigned recovery-bridge statements
// that authorize one stable release to upgrade into a later one. The fields come
// only from authenticated release evidence, never from caller-typed values, so
// the signer's job reduces to comparing and signing bytes.
package recoverybridge

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// Schema is the statement schema Derive writes: v2, with a signed expiry.
const Schema = releasetrust.BridgeSchemaV2

// MaxWindow is the longest a new bridge may stay usable after it is derived.
// A later upgrade needs a re-sign ceremony, which is the point of the bound.
const MaxWindow = releasetrust.MaxBridgeWindow

// Evidence is one authenticated stable release and its exact compatibility
// declaration bytes, which Derive binds to the release identity before it reads them.
type Evidence struct {
	Release       releasetrust.VerifiedRelease
	Compatibility []byte
}

// Statement is one unsigned per-engine statement and the digest the catalog must
// list for it. The stable policy must not: that would change its own digest.
type Statement struct {
	Engine releaseidentity.Engine
	Bytes  []byte
	Digest releaseidentity.Digest
}

// Derive returns one statement per engine that both declarations name, ordered
// by engine, each expiring at notAfter. It refuses a pair whose engines differ, a declaration that does not
// describe its authenticated release, a target that is not newer, and a source
// migration inventory that is not a strict prefix of the target's (a bridge may
// only extend the schema, never rewrite history).
func Derive(source, target Evidence, now, notAfter time.Time) ([]Statement, error) {
	return derive(source, target, "", "", now, notAfter)
}

// DeriveRootTransition is Derive for installations that record sourceRoot, another release
// root than targetRoot, the one the evidence verified under: its v3 statements also move them
// to targetRoot. A root can change without a schema change, so equal migrations are allowed.
func DeriveRootTransition(source, target Evidence, sourceRoot, targetRoot releaseidentity.Digest, now, notAfter time.Time) ([]Statement, error) {
	if sourceRoot.Validate() != nil || targetRoot.Validate() != nil || sourceRoot == targetRoot {
		return nil, errors.New("a root transition needs two different release roots")
	}
	return derive(source, target, sourceRoot, targetRoot, now, notAfter)
}

func derive(source, target Evidence, sourceRoot, targetRoot releaseidentity.Digest, now, notAfter time.Time) ([]Statement, error) {
	schema := Schema
	if sourceRoot != "" {
		schema = releasetrust.BridgeSchemaV3
	}
	if !notAfter.After(now) || notAfter.Sub(now) > MaxWindow || notAfter.Nanosecond() != 0 {
		return nil, fmt.Errorf("not_after must be a whole second after now and at most %s later", MaxWindow)
	}
	if !source.Release.Valid() || !target.Release.Valid() || source.Release.SnapshotDigest() != target.Release.SnapshotDigest() {
		return nil, errors.New("bridge evidence must be two verified releases from one trust snapshot")
	}
	from, to := source.Release.Identity(), target.Release.Identity()
	if from.Profile != releaseidentity.StableV1 || to.Profile != releaseidentity.StableV1 || to.Sequence <= from.Sequence {
		return nil, errors.New("bridge target must be a newer stable release than its source")
	}
	var declarations [2]upgradecompat.Declaration
	for i, e := range []Evidence{source, target} {
		// Bind checks the bytes against the release's compatibility digest and identity.
		if _, err := upgradecompat.Bind(e.Release, e.Compatibility); err != nil {
			return nil, fmt.Errorf("compatibility declaration does not describe its authenticated release: %w", err)
		}
		declaration, err := upgradecompat.Parse(e.Compatibility)
		if err != nil {
			return nil, err
		}
		declarations[i] = declaration
	}
	sourceDeclaration, targetDeclaration := declarations[0], declarations[1]
	if len(sourceDeclaration.Engines) != len(targetDeclaration.Engines) {
		return nil, errors.New("source and target declare different engines")
	}
	var out []Statement
	for _, t := range targetDeclaration.Engines {
		engine := t.Migrations.Engine
		i := slices.IndexFunc(sourceDeclaration.Engines, func(e upgradecompat.EngineDeclaration) bool { return e.Migrations.Engine == engine })
		if i < 0 {
			return nil, fmt.Errorf("source does not declare engine %s", engine)
		}
		s := sourceDeclaration.Engines[i]
		same := len(s.Migrations.Entries) == len(t.Migrations.Entries)
		if len(s.Migrations.Entries) > len(t.Migrations.Entries) || (same && sourceRoot == "") || !slices.Equal(s.Migrations.Entries, t.Migrations.Entries[:len(s.Migrations.Entries)]) {
			return nil, fmt.Errorf("%s: source migrations are not a strict prefix of the target's", engine)
		}
		statement := releasetrust.BridgeStatement{
			Schema: schema, SourceRootSHA256: sourceRoot, TargetRootSHA256: targetRoot, Source: from, Target: to,
			SourcePolicySHA256: source.Release.PolicyDigest(), TargetPolicySHA256: target.Release.PolicyDigest(),
			SourceMigrations: s.Migrations.Clone(), TargetMigrations: t.Migrations.Clone(),
			SourceSchemaSHA256: s.SchemaSHA256, TargetSchemaSHA256: t.SchemaSHA256, Mode: "maintenance",
			NotAfter: notAfter.UTC().Format(time.RFC3339),
		}
		raw, err := json.Marshal(statement, jsonwire.Stable, jsontext.WithIndent("  "))
		if err != nil {
			return nil, err
		}
		raw = append(raw, '\n')
		out = append(out, Statement{Engine: engine, Bytes: raw, Digest: releaseidentity.Hash(raw)})
	}
	slices.SortFunc(out, func(a, b Statement) int { return strings.Compare(string(a.Engine), string(b.Engine)) })
	return out, nil
}
