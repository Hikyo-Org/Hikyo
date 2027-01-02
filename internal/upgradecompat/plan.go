package upgradecompat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash"
	"slices"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

// InstalledSource is inspected by F2 under the database gate. It is not an
// executable verified release. SchemaSHA256 binds the inspected domain catalog.
type InstalledSource struct {
	Identity     releaseidentity.Source            `json:"identity"`
	Migrations   releaseidentity.MigrationManifest `json:"migrations"`
	SchemaSHA256 releaseidentity.Digest            `json:"schema_sha256"`
}

type Step struct {
	Source             releaseidentity.Source            `json:"source"`
	Target             releaseidentity.Identity          `json:"target"`
	Mode               Mode                              `json:"mode"`
	SourceMigrations   releaseidentity.MigrationManifest `json:"source_migrations"`
	TargetMigrations   releaseidentity.MigrationManifest `json:"target_migrations"`
	SourceSchemaSHA256 releaseidentity.Digest            `json:"source_schema_sha256"`
	TargetSchemaSHA256 releaseidentity.Digest            `json:"target_schema_sha256"`
	SourcePolicySHA256 releaseidentity.Digest            `json:"source_policy_sha256,omitempty"`
	TargetPolicySHA256 releaseidentity.Digest            `json:"target_policy_sha256"`
	BridgeSHA256       releaseidentity.Digest            `json:"bridge_sha256,omitempty"`
	Artifacts          []releasetrust.Artifact           `json:"artifacts"`
	// SourceRootSHA256 is the release root this step leaves, set only on a root transition.
	// The route digest binds it through BridgeSHA256, so its encoding stays unchanged.
	SourceRootSHA256 releaseidentity.Digest `json:"-"`
}

type planState struct {
	source   InstalledSource
	target   releaseidentity.Identity
	steps    []Step
	digest   releaseidentity.Digest
	snapshot releaseidentity.Digest
}

// Plan's private state is built only from current verified nodes and bridges.
// It pins inventory digests, not an assertion that mutable local paths exist.
type Plan struct{ state *planState }

func (p Plan) Valid() bool { return p.state != nil }
func (p Plan) Digest() releaseidentity.Digest {
	if p.state == nil {
		return ""
	}
	return p.state.digest
}
func (p Plan) SnapshotDigest() releaseidentity.Digest {
	if p.state == nil {
		return ""
	}
	return p.state.snapshot
}
func (p Plan) Source() releaseidentity.Source {
	if p.state == nil {
		return releaseidentity.Source{}
	}
	return p.state.source.Identity
}
func (p Plan) Target() releaseidentity.Identity {
	if p.state == nil {
		return releaseidentity.Identity{}
	}
	return p.state.target
}
func (p Plan) SourceSchemaDigest() releaseidentity.Digest {
	if p.state == nil {
		return ""
	}
	return p.state.source.SchemaSHA256
}
func (p Plan) SourceManifest(engine releaseidentity.Engine) (releaseidentity.MigrationManifest, error) {
	if p.state == nil || p.state.source.Migrations.Engine != engine {
		return releaseidentity.MigrationManifest{}, errors.New("unverified plan or wrong source engine")
	}
	return p.state.source.Migrations.Clone(), nil
}
func (p Plan) Steps() []Step {
	if p.state == nil {
		return nil
	}
	steps := slices.Clone(p.state.steps)
	for i := range steps {
		steps[i].SourceMigrations = steps[i].SourceMigrations.Clone()
		steps[i].TargetMigrations = steps[i].TargetMigrations.Clone()
		steps[i].Artifacts = slices.Clone(steps[i].Artifacts)
	}
	return steps
}
func (p Plan) BridgeDigests() []releaseidentity.Digest {
	if p.state == nil {
		return nil
	}
	digests := []releaseidentity.Digest{}
	for _, step := range p.state.steps {
		if step.BridgeSHA256 != "" {
			digests = append(digests, step.BridgeSHA256)
		}
	}
	return digests
}

// SourceRoot is the release root the route's first step leaves, and empty for a route
// that stays under one root. No later step can cross roots.
func (p Plan) SourceRoot() releaseidentity.Digest {
	if p.state == nil || len(p.state.steps) == 0 {
		return ""
	}
	return p.state.steps[0].SourceRootSHA256
}

// RequiresOperatorAttestation exposes the exceptional-edge second-proof
// obligation. Ordinary maintenance still requires F4 backup evidence in F5.
func (p Plan) RequiresOperatorAttestation() bool { return len(p.BridgeDigests()) > 0 }

// PlanRoute chooses the fewest edges, breaking equal-length ties by ascending
// release sequence. Current-snapshot identity is mandatory for cached nodes.
func PlanRoute(snapshot releasetrust.Snapshot, source InstalledSource, target releaseidentity.Identity, nodes []VerifiedNode, bridges []releasetrust.VerifiedBridge) (Plan, error) {
	return PlanRouteAt(snapshot, source, target, nodes, bridges, time.Now(), nil)
}

// PlanRouteAt is PlanRoute with an explicit clock and the bridge statements a
// verified revocation list withdrew. An expired or revoked bridge still counts
// toward the complete-inventory check but is never used as an edge, so the route
// falls back to the ordinary graph or is refused as unauthenticated.
func PlanRouteAt(snapshot releasetrust.Snapshot, source InstalledSource, target releaseidentity.Identity, nodes []VerifiedNode, bridges []releasetrust.VerifiedBridge, now time.Time, revoked []releaseidentity.Digest) (Plan, error) {
	return PlanRouteFromRoot(snapshot, snapshot.RootDigest(), source, target, nodes, bridges, now, revoked)
}

// ErrRootTransition is returned when the installation records another release root than the
// snapshot's and no usable root transition starts at its exact installed release.
var ErrRootTransition = errors.New("the installation records another release root, and no recovery-signed root transition authorizes this exact upgrade")

// PlanRouteFromRoot is PlanRouteAt for an installation that records installedRoot. When that
// is not the snapshot's root, the only edge that may leave the installed release is a root
// transition (a v3 bridge) from exactly that root; otherwise a root transition is no edge.
func PlanRouteFromRoot(snapshot releasetrust.Snapshot, installedRoot releaseidentity.Digest, source InstalledSource, target releaseidentity.Identity, nodes []VerifiedNode, bridges []releasetrust.VerifiedBridge, now time.Time, revoked []releaseidentity.Digest) (Plan, error) {
	if !snapshot.Valid() || installedRoot.Validate() != nil {
		return Plan{}, errors.New("unverified snapshot or invalid installed release root")
	}
	crossing := installedRoot != snapshot.RootDigest()
	if crossing && source.Identity == (releaseidentity.Source{Release: target}) {
		return Plan{}, ErrRootTransition // a restart never changes the root
	}
	plan, err := planRoute(snapshot, source, target, nodes, bridges, routeOptions{now: now, revoked: revoked, installedRoot: installedRoot, crossing: crossing})
	if errors.Is(err, errNoRoute) && crossing {
		return Plan{}, fmt.Errorf("%w: %w", ErrRootTransition, err)
	}
	return plan, err
}

var errNoRoute = errors.New("no authenticated upgrade route")

// ErrDuplicateBridgePair is returned when two live bridges name one pair.
var ErrDuplicateBridgePair = errors.New("duplicate recovery bridge pair")

// ErrJournaledRoute is returned when no authenticated path has the journaled digest.
var ErrJournaledRoute = errors.New("journaled route is not a valid route in the authenticated graph")

// maxJournaledPaths bounds the paths PlanRouteMatching examines.
const maxJournaledPaths = 20000

// PlanRouteMatching validates a route that an earlier admission journaled by its
// digest. It does not repeat the admission's search and compare: it accepts the
// route only if some simple path from source to target, over edges that exist in
// the authenticated graph, has that digest. Those are the ordinary edges and every
// verified bridge, several on one pair included. A verified bridge, live, lapsed or
// revoked, controls its pair: the ordinary edge there is not an edge, as in fresh
// planning. Expiry never removes a bridge edge: not_after limits new admissions. The clock only lets an expired bridge whose
// target is absent, which is no edge at all, be ignored. Bridges in revoked are not edges.
// saved, when set, is the path to try first. A wrong one changes nothing: the same search follows.
func PlanRouteMatching(snapshot releasetrust.Snapshot, source InstalledSource, target releaseidentity.Identity, nodes []VerifiedNode, bridges []releasetrust.VerifiedBridge, now time.Time, revoked []releaseidentity.Digest, want releaseidentity.Digest, saved *SavedRoute) (Plan, error) {
	if want.Validate() != nil {
		return Plan{}, ErrJournaledRoute
	}
	return planRoute(snapshot, source, target, nodes, bridges, routeOptions{now: now, revoked: revoked, parallel: true, want: want, saved: saved})
}

type routeOptions struct {
	now      time.Time
	revoked  []releaseidentity.Digest
	parallel bool // keep every edge, even two on one pair; used only to match a journaled digest
	want     releaseidentity.Digest
	saved    *SavedRoute // path to try first for want; nil when none was saved
	// installedRoot is the release root the installation records; crossing means it is not the
	// snapshot's. Both are unset when matching: the journaled digest decides there.
	installedRoot releaseidentity.Digest
	crossing      bool
}

func planRoute(snapshot releasetrust.Snapshot, source InstalledSource, target releaseidentity.Identity, nodes []VerifiedNode, bridges []releasetrust.VerifiedBridge, options routeOptions) (Plan, error) {
	now, revoked := options.now, options.revoked
	if !snapshot.Valid() || source.Identity.Validate() != nil || source.Migrations.Validate() != nil || target.Validate() != nil {
		return Plan{}, errors.New("unverified snapshot or invalid source/target")
	}
	if source.SchemaSHA256.Validate() != nil {
		return Plan{}, errors.New("source requires an exact inspected schema digest")
	}
	if len(nodes) > MaxReleases || len(bridges) > MaxEdges {
		return Plan{}, errors.New("upgrade graph exceeds bounds")
	}
	if len(bridges) != len(snapshot.BridgeDigests()) {
		return Plan{}, errors.New("complete current recovery bridge inventory required")
	}
	engine := source.Migrations.Engine
	byIdentity := map[releaseidentity.Identity]VerifiedNode{}
	bySequence := map[uint64]releaseidentity.Identity{}
	edgeCount := len(bridges)
	for _, node := range nodes {
		if !node.Valid() || node.state.release.SnapshotDigest() != snapshot.Digest() {
			return Plan{}, errors.New("node proof is missing or belongs to a stale trust snapshot")
		}
		id := node.Identity()
		if _, duplicate := byIdentity[id]; duplicate {
			return Plan{}, errors.New("duplicate release node")
		}
		if _, duplicate := bySequence[id.Sequence]; duplicate {
			return Plan{}, errors.New("inconsistent release sequence")
		}
		byIdentity[id] = node
		bySequence[id.Sequence] = id
		for _, declaration := range node.state.declaration.Engines {
			edgeCount += len(declaration.Sources)
		}
		if edgeCount > MaxEdges {
			return Plan{}, errors.New("upgrade graph exceeds edge bound")
		}
	}
	if source.Identity.IsRelease() {
		if _, exists := byIdentity[source.Identity.Release]; !exists && len(nodes) == MaxReleases {
			return Plan{}, errors.New("installed source exceeds graph release bound")
		}
	}
	targetNode, exists := byIdentity[target]
	if !exists {
		return Plan{}, errors.New("target is not independently authenticated")
	}
	targetManifest, err := targetNode.Manifest(engine)
	if err != nil {
		return Plan{}, err
	}
	if source.Identity.IsRelease() && source.Identity.Release == target {
		targetSchema, _ := targetNode.SchemaDigest(engine)
		if !sameManifest(source.Migrations, targetManifest) || source.SchemaSHA256 != targetSchema {
			return Plan{}, errors.New("same-release restart migration identity differs")
		}
	}
	adjacency := map[string][]Step{}
	for _, node := range nodes {
		for _, declaration := range node.state.declaration.Engines {
			if declaration.Migrations.Engine != engine {
				continue
			}
			for _, edge := range declaration.Sources {
				if edge.Source.Genesis == releaseidentity.LegacyGenesisV1 && node.Identity().Profile == releaseidentity.NightlyV1 {
					continue // populated unsigned installations require a recovery-signed legacy bridge
				}
				var sourcePolicy releaseidentity.Digest
				if edge.Source.IsRelease() {
					from, authenticated := byIdentity[edge.Source.Release]
					if !authenticated {
						continue
					} // no ordinary edge from revoked/unavailable source
					manifest, err := from.Manifest(engine)
					schema, _ := from.SchemaDigest(engine)
					if err != nil || !sameManifest(manifest, edge.Migrations) || schema != edge.SchemaSHA256 {
						return Plan{}, errors.New("declared source migrations differ from authenticated source")
					}
					sourcePolicy = from.state.release.PolicyDigest()
					if sourcePolicy != node.state.release.PolicyDigest() {
						continue // crossing a trust policy takes a span edge or a recovery bridge
					}
				} else if edge.Source != source.Identity || edge.SchemaSHA256 != source.SchemaSHA256 {
					continue
				}
				if edge.Source == source.Identity && (!sameManifest(source.Migrations, edge.Migrations) || source.SchemaSHA256 != edge.SchemaSHA256) {
					return Plan{}, errors.New("installed source migrations differ from declared source")
				}
				step := Step{Source: edge.Source, Target: node.Identity(), Mode: edge.Mode, SourceMigrations: edge.Migrations.Clone(), TargetMigrations: declaration.Migrations.Clone(), SourceSchemaSHA256: edge.SchemaSHA256, TargetSchemaSHA256: declaration.SchemaSHA256, SourcePolicySHA256: sourcePolicy, TargetPolicySHA256: node.state.release.PolicyDigest(), Artifacts: node.state.release.Artifacts()}
				adjacency[nodeKey(edge.Source)] = append(adjacency[nodeKey(edge.Source)], step)
			}
		}
	}
	for _, step := range spanEdges(source, nodes) {
		key := nodeKey(source.Identity)
		if !slices.ContainsFunc(adjacency[key], func(declared Step) bool { return declared.Target == step.Target }) {
			adjacency[key] = append(adjacency[key], step)
		}
	}
	// A verified bridge controls its exact pair whether it is live, lapsed or revoked: the
	// ordinary edge is removed first, so losing a bridge to expiry or revocation can never
	// route around the maintenance mode and attestation it demands. Only live bridges are
	// added back below. Several bridges on one pair stay allowed when matching a journal.
	// A root transition controls no pair: it means nothing to an installation under this root,
	// and under another root the source's ordinary edges are all removed below.
	for _, bridge := range bridges {
		if !bridge.Valid() || bridge.SourceRoot() != "" || bridge.Statement().SourceMigrations.Engine != engine {
			continue
		}
		statement := bridge.Statement()
		key := nodeKey(statement.SourceIdentity())
		adjacency[key] = slices.DeleteFunc(adjacency[key], func(existing Step) bool { return existing.Target == statement.Target })
	}
	if options.crossing {
		// Every edge moves forward, so nothing leads back here: only a root transition added below
		// can be this route's first step.
		delete(adjacency, nodeKey(source.Identity))
	}
	seenBridges := map[releaseidentity.Digest]bool{}
	seenBridgePairs := map[string]bool{}
	retiredSkipped := false
	for _, bridge := range bridges {
		if !bridge.Valid() || bridge.SnapshotDigest() != snapshot.Digest() || seenBridges[bridge.Digest()] {
			return Plan{}, errors.New("missing, stale or duplicate bridge proof")
		}
		seenBridges[bridge.Digest()] = true
		// A lapsed or revoked bridge is out of the route graph before the pair check, so
		// its re-signed replacement (same pair, new digest) and every other plan survive.
		// It still counted toward the complete inventory above.
		statement := bridge.Statement()
		// Another engine's bridge is no edge here, so a duplicate pair there is not this plan's problem.
		if statement.SourceMigrations.Engine != engine {
			continue
		}
		// Matching a journaled route (parallel) ignores the clock: expiry limits only new
		// admissions. A legacy v1 statement (no not_after, always expired) stays an edge here
		// because an older build did route it and a security rollback must still match it;
		// resume refuses such a route in upgradebundle (PlanAdmitted).
		if !options.parallel && bridge.RetiredSigner() {
			// Verified and counted, but under a root that still pins recovery-1 it never routes.
			// Only a bridge for this engine can be the reason the route is missing.
			retiredSkipped = true
			continue
		}
		if (!options.parallel && bridge.Expired(now)) || slices.Contains(revoked, bridge.Digest()) {
			continue
		}
		fromSource := statement.SourceIdentity()
		if fromSource != source.Identity {
			if _, present := byIdentity[statement.Source]; !present {
				continue
			}
		}
		if statement.Target.Sequence > target.Sequence {
			continue
		}
		// A root transition is only ever a route's first step, from the root the installation
		// records. An installation under another root has no other first step.
		if bridge.SourceRoot() != "" {
			if fromSource != source.Identity || (!options.parallel && bridge.SourceRoot() != options.installedRoot) {
				continue
			}
		} else if options.crossing && fromSource == source.Identity {
			continue
		}
		// Every edge moves forward, so a bridge from a release behind the installed one is on no
		// route from here, in any mode: resume and rollback match from the journaled original
		// source, so judging it there would refuse a route a fresh plan admitted.
		if source.Identity.IsRelease() && fromSource.IsRelease() && fromSource.Release.Sequence < source.Identity.Release.Sequence {
			continue
		}
		// A genesis bridge for another legacy schema is no edge from here, as an ordinary genesis
		// edge is not, so its target binding is not this installation's concern.
		if fromSource == source.Identity && !fromSource.IsRelease() && (!sameManifest(source.Migrations, statement.SourceMigrations) || source.SchemaSHA256 != statement.SourceSchemaSHA256) {
			continue
		}
		// Only a pair this route could use is a duplicate for it, so the pair is registered after
		// every skip above: one the route cannot use must not fail, or send to the list, an
		// unrelated plan. The skips below are reached only when matching, where pairs never fail.
		pair := nodeKey(fromSource) + ">" + nodeKey(releaseidentity.Source{Release: statement.Target}) + ":" + string(statement.SourceMigrations.Engine)
		if seenBridgePairs[pair] && !options.parallel {
			return Plan{}, ErrDuplicateBridgePair
		}
		seenBridgePairs[pair] = true
		to, authenticated := byIdentity[statement.Target]
		if !authenticated {
			// Matching reaches here with an expired bridge, which admission skipped. Without its
			// target it can be no step of any route, so it must not block the journaled one.
			if bridge.Expired(now) {
				continue
			}
			return Plan{}, errors.New("bridge target lacks independent release authentication")
		}
		manifest, err := to.Manifest(engine)
		targetSchema, _ := to.SchemaDigest(engine)
		if err != nil || !sameManifest(manifest, statement.TargetMigrations) || to.state.release.PolicyDigest() != statement.TargetPolicySHA256 || targetSchema != statement.TargetSchemaSHA256 {
			return Plan{}, errors.New("bridge target policy or migration binding mismatch")
		}
		if fromSource == source.Identity {
			if !sameManifest(source.Migrations, statement.SourceMigrations) || source.SchemaSHA256 != statement.SourceSchemaSHA256 {
				return Plan{}, errors.New("bridge differs from inspected source migrations")
			}
			if from, authenticated := byIdentity[statement.Source]; authenticated {
				knownSchema, _ := from.SchemaDigest(engine)
				knownManifest, err := from.Manifest(engine)
				if from.state.release.PolicyDigest() != statement.SourcePolicySHA256 || knownSchema != statement.SourceSchemaSHA256 || err != nil || !sameManifest(knownManifest, statement.SourceMigrations) {
					return Plan{}, errors.New("bridge differs from authenticated source policy/schema/migrations")
				}
			}
		} else {
			from, authenticated := byIdentity[statement.Source]
			if !authenticated {
				continue
			}
			manifest, err := from.Manifest(engine)
			sourceSchema, _ := from.SchemaDigest(engine)
			if err != nil || !sameManifest(manifest, statement.SourceMigrations) || from.state.release.PolicyDigest() != statement.SourcePolicySHA256 || sourceSchema != statement.SourceSchemaSHA256 {
				return Plan{}, errors.New("bridge source policy or migrations mismatch")
			}
		}
		step := Step{Source: fromSource, Target: statement.Target, Mode: Maintenance, SourceMigrations: statement.SourceMigrations.Clone(), TargetMigrations: statement.TargetMigrations.Clone(), SourceSchemaSHA256: statement.SourceSchemaSHA256, TargetSchemaSHA256: statement.TargetSchemaSHA256, SourcePolicySHA256: statement.SourcePolicySHA256, TargetPolicySHA256: statement.TargetPolicySHA256, BridgeSHA256: bridge.Digest(), Artifacts: to.state.release.Artifacts(), SourceRootSHA256: bridge.SourceRoot()}
		key := nodeKey(fromSource)
		adjacency[key] = append(adjacency[key], step)
	}
	if source.Identity.IsRelease() && source.Identity.Release == target {
		plan, err := makePlan(snapshot, source, target, []Step{})
		if err == nil && options.want != "" && plan.Digest() != options.want {
			return Plan{}, ErrJournaledRoute
		}
		return plan, err
	}
	if options.want != "" {
		if plan, ok := options.saved.follow(snapshot, source, target, adjacency, options.want); ok {
			return plan, nil
		}
		return matchJournaled(snapshot, source, target, adjacency, options.want)
	}
	for key := range adjacency {
		slices.SortFunc(adjacency[key], func(a, b Step) int {
			if a.Target.Sequence < b.Target.Sequence {
				return -1
			}
			if a.Target.Sequence > b.Target.Sequence {
				return 1
			}
			return 0
		})
	}
	type pathState struct {
		source releaseidentity.Source
		steps  []Step
	}
	queue := []pathState{{source: source.Identity, steps: []Step{}}}
	visited := map[string]bool{nodeKey(source.Identity): true}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, step := range adjacency[nodeKey(current.source)] {
			if len(current.steps) >= MaxHops {
				return Plan{}, errors.New("upgrade route exceeds hop bound")
			}
			steps := append(slices.Clone(current.steps), step)
			if step.Target == target {
				return makePlan(snapshot, source, target, steps)
			}
			next := releaseidentity.Source{Release: step.Target}
			key := nodeKey(next)
			if !visited[key] {
				visited[key] = true
				queue = append(queue, pathState{source: next, steps: steps})
			}
		}
	}
	if retiredSkipped {
		return Plan{}, fmt.Errorf("%w: %w", errNoRoute, releasetrust.ErrRetiredBridgeSigner)
	}
	return Plan{}, errNoRoute
}

func makePlan(snapshot releasetrust.Snapshot, source InstalledSource, target releaseidentity.Identity, steps []Step) (Plan, error) {
	source.Migrations = source.Migrations.Clone()
	raw, err := routeJSON(source, target, steps)
	if err != nil {
		return Plan{}, err
	}
	return Plan{state: &planState{source: source, target: target, steps: steps, digest: releaseidentity.Hash(raw), snapshot: snapshot.Digest()}}, nil
}

// routeJSON is the encoding a route digest hashes. It binds exact route authority, not
// unrelated later metadata changes. Pre-apply still revalidates against the current snapshot.
func routeJSON(source InstalledSource, target releaseidentity.Identity, steps []Step) ([]byte, error) {
	source.Migrations = source.Migrations.Clone()
	return json.Marshal(struct {
		Schema string                   `json:"schema"`
		Source InstalledSource          `json:"source"`
		Target releaseidentity.Identity `json:"target"`
		Steps  []Step                   `json:"steps"`
	}{"hikyo.dev/upgrade-route/v1", source, target, steps}, jsonwire.Stable)
}

// matchJournaled walks every simple path (at most MaxHops long, at most
// maxJournaledPaths examined) and returns the one whose route digest is want.
func matchJournaled(snapshot releasetrust.Snapshot, source InstalledSource, target releaseidentity.Identity, adjacency map[string][]Step, want releaseidentity.Digest) (Plan, error) {
	plan, _, err := searchJournaled(snapshot, source, target, adjacency, want)
	return plan, err
}

// journaledWork counts what a journaled search did, so tests can bound it.
type journaledWork struct {
	expanded  int // edges followed to a release that is not the target
	encodings int // steps encoded
}

// searchJournaled is matchJournaled with its work counted. Each candidate's digest is hashed
// from the route's fixed prefix and each step's encoding, made once per edge, and every hash
// state is shared by the paths below it, so no path is re-marshaled. Only releases that can
// still reach the target are entered: the paths examined, and their order, stay the same.
// A match is rebuilt by makePlan and must reproduce want, so the shortcut can only miss.
func searchJournaled(snapshot releasetrust.Snapshot, source InstalledSource, target releaseidentity.Identity, adjacency map[string][]Step, want releaseidentity.Digest) (Plan, journaledWork, error) {
	var work journaledWork
	prefix, err := routePrefix(source, target)
	if err != nil {
		return Plan{}, work, err
	}
	reaches := reachesTarget(adjacency, target)
	encoded := map[string][][]byte{}
	encode := func(key string, index int) ([]byte, error) {
		if encoded[key] == nil {
			encoded[key] = make([][]byte, len(adjacency[key]))
		}
		if encoded[key][index] == nil {
			raw, err := json.Marshal(adjacency[key][index], jsonwire.Stable)
			if err != nil {
				return nil, err
			}
			work.encodings++
			encoded[key][index] = raw
		}
		return encoded[key][index], nil
	}
	// extend returns a copy of state with the step written after it.
	extend := func(state hash.Cloner, first bool, step []byte, closing bool) (hash.Cloner, error) {
		next, err := state.Clone()
		if err != nil {
			return nil, err
		}
		if !first {
			next.Write([]byte{','})
		}
		next.Write(step)
		if closing {
			next.Write([]byte("]}"))
		}
		return next, nil
	}
	start, ok := sha256.New().(hash.Cloner)
	if !ok {
		return Plan{}, work, errors.New("route digest hash cannot be cloned")
	}
	start.Write(prefix)
	examined := 0
	visited := map[string]bool{nodeKey(source.Identity): true}
	var found Plan
	var walk func(at releaseidentity.Source, steps []Step, state hash.Cloner) error
	walk = func(at releaseidentity.Source, steps []Step, state hash.Cloner) error {
		if len(steps) >= MaxHops {
			return nil
		}
		key := nodeKey(at)
		for index, step := range adjacency[key] {
			next := releaseidentity.Source{Release: step.Target}
			if step.Target != target && (visited[nodeKey(next)] || !reaches[nodeKey(next)]) {
				continue
			}
			raw, err := encode(key, index)
			if err != nil {
				return err
			}
			if step.Target == target {
				if examined++; examined > maxJournaledPaths {
					return errors.New("journaled route search exceeds its path bound")
				}
				final, err := extend(state, len(steps) == 0, raw, true)
				if err != nil {
					return err
				}
				if releaseidentity.Digest(hex.EncodeToString(final.Sum(nil))) != want {
					continue
				}
				plan, err := makePlan(snapshot, source, target, append(slices.Clone(steps), step))
				if err != nil {
					return err
				}
				if plan.Digest() != want {
					return errors.New("journaled route digest differs from its plan")
				}
				found = plan
				return nil
			}
			work.expanded++
			below, err := extend(state, len(steps) == 0, raw, false)
			if err != nil {
				return err
			}
			visited[nodeKey(next)] = true
			err = walk(next, append(slices.Clone(steps), step), below)
			visited[nodeKey(next)] = false
			if err != nil || found.Valid() {
				return err
			}
		}
		return nil
	}
	if err := walk(source.Identity, []Step{}, start); err != nil {
		return Plan{}, work, err
	}
	if !found.Valid() {
		return Plan{}, work, ErrJournaledRoute
	}
	return found, work, nil
}

// routePrefix is the route encoding makePlan hashes, up to and including the steps' "[".
func routePrefix(source InstalledSource, target releaseidentity.Identity) ([]byte, error) {
	empty, err := routeJSON(source, target, []Step{})
	if err != nil {
		return nil, err
	}
	prefix, ok := bytes.CutSuffix(empty, []byte("]}"))
	if !ok || !bytes.HasSuffix(prefix, []byte(`"steps":[`)) {
		return nil, errors.New("route encoding does not end with its steps")
	}
	return prefix, nil
}

// reachesTarget is the set of releases with a path to target over adjacency.
func reachesTarget(adjacency map[string][]Step, target releaseidentity.Identity) map[string]bool {
	into := map[string][]string{}
	for key, steps := range adjacency {
		for _, step := range steps {
			to := nodeKey(releaseidentity.Source{Release: step.Target})
			into[to] = append(into[to], key)
		}
	}
	reaches := map[string]bool{nodeKey(releaseidentity.Source{Release: target}): true}
	queue := []string{nodeKey(releaseidentity.Source{Release: target})}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		for _, from := range into[at] {
			if !reaches[from] {
				reaches[from] = true
				queue = append(queue, from)
			}
		}
	}
	return reaches
}
