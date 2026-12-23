package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

type automaticReleaseSource interface {
	Releases(context.Context) ([]updatecheck.Release, error)
	ReleaseByVersion(context.Context, string) (updatecheck.Release, error)
}

func nightlyStatus(release updatecheck.Release) (updatecheck.Status, error) {
	if !release.Prerelease || !release.Immutable || !slices.ContainsFunc(release.Assets, func(asset updatecheck.Asset) bool { return asset.Name == "release-manifest.sigstore.json" }) {
		return updatecheck.Status{}, errors.New("automatic upgrade requires an immutable signed nightly")
	}
	return updatecheck.Status{Available: true, Channel: updatecheck.ChannelNightly, LatestVersion: release.Version, Prerelease: true, Immutable: true, Assets: release.Assets, URL: release.URL}, nil
}

func selectAutomaticRelease(ctx context.Context, source automaticReleaseSource, version string) (updatecheck.Status, error) {
	if version != "" {
		release, err := source.ReleaseByVersion(ctx, version)
		if err != nil {
			return updatecheck.Status{}, err
		}
		return nightlyStatus(release)
	}
	releases, err := source.Releases(ctx)
	if err != nil {
		return updatecheck.Status{}, err
	}
	releases = slices.DeleteFunc(releases, func(release updatecheck.Release) bool { _, err := nightlyStatus(release); return err != nil })
	status, err := updatecheck.Select("0.0.0", updatecheck.ChannelNightly, releases)
	if err != nil {
		return status, err
	}
	if !status.Available {
		return status, errors.New("no signed nightly release is available")
	}
	return status, nil
}

type automaticRoute struct {
	Bundle      upgradebundle.Bundle
	Directory   string
	Plan        upgradecompat.Plan
	Instance    string
	Executables map[releaseidentity.Identity]selfupdate.PreparedNightly
}

var errManualRootTransition = errors.New("this installation records another release root than this release; upgrade it with the manual root transition procedure")

type automaticReleasePreparer interface {
	PrepareNightlySource(context.Context, updatecheck.Status, releaseidentity.Identity) (selfupdate.PreparedNightly, error)
	AssembleNightlyRoute(context.Context, selfupdate.PreparedNightly, []selfupdate.PreparedNightly) (string, error)
}

// prepareAutomaticRoute follows only authenticated identity references. It
// stops as soon as the actual source has a complete authenticated route, so a
// recent installation does not download unrelated predecessor history.
func prepareAutomaticRoute(ctx context.Context, cfg *config.Config, installer automaticReleasePreparer, source automaticReleaseSource, target selfupdate.PreparedNightly, pinned releasetrust.PinnedTrust, database upgrade.Config, previous *automaticJournal) (automaticRoute, error) {
	return discoverAutomaticRoute(ctx, cfg, installer, source, target, pinned, automaticStore{database}, database.Engine, previous)
}

func discoverAutomaticRoute(ctx context.Context, cfg *config.Config, installer automaticReleasePreparer, source automaticReleaseSource, target selfupdate.PreparedNightly, pinned releasetrust.PinnedTrust, database automaticInspection, engine releaseidentity.Engine, previous *automaticJournal) (automaticRoute, error) {
	return discoverReleaseRoute(ctx, cfg, installer, source, target, pinned, database, engine, previous, false)
}

func discoverReleaseRoute(ctx context.Context, cfg *config.Config, installer automaticReleasePreparer, source automaticReleaseSource, target selfupdate.PreparedNightly, pinned releasetrust.PinnedTrust, database automaticInspection, engine releaseidentity.Engine, previous *automaticJournal, allowStable bool) (automaticRoute, error) {
	result := automaticRoute{Directory: target.BundleDirectory, Executables: map[releaseidentity.Identity]selfupdate.PreparedNightly{target.Identity: target}}
	floor := releaseidentity.SnapshotFloor{}
	control, err := database.Control(ctx)
	if err == nil {
		// A root transition is a deliberate manual upgrade, so refuse before anything stops.
		if control.ReleaseRootDigest != releaseidentity.Hash(pinned.Root) {
			return result, errManualRootTransition
		}
		floor = control.Floor
	} else if !errors.Is(err, upgrade.ErrAbsent) {
		return result, err
	}
	unfinished := previous != nil && previous.Phase != "complete"
	if unfinished && previous.Target != target.Identity {
		return result, errors.New("unfinished upgrade pins a different exact target")
	}
	// A "preparing" journal is written before any gate admitted its route: like
	// RunAutomaticUpgrade, discovery treats it as a new admission, which checks expiry.
	resume := unfinished && previous.Phase != "preparing"
	preferred := control.Applied
	if resume {
		preferred = previous.Source.Identity
	}
	var lastPlanError error
	revocations := onceRevocation(bridgeRevocation(cfg))
	depths := map[releaseidentity.Identity]int{target.Identity: 0}
	expandedDepth := 0
	// Discovery authenticates candidate nightlies by signed evidence only and
	// plans over that view. Only the found route's releases are fetched in full;
	// the complete bundle then plans again before anything may execute.
	evidenceSource, hasEvidence := routeEvidenceSource(installer)
	evidence := map[releaseidentity.Identity]releasetrust.NightlyMaterial{}
	visited := map[releaseidentity.Identity]bool{target.Identity: true}
	// The view grows by each new candidate; the complete bundle and the view
	// are rebuilt only when assembly changes the bundle directory.
	var view upgradebundle.Bundle
	loaded := ""
	bundled := func(identity releaseidentity.Identity) bool {
		_, err := result.Bundle.Release(identity)
		return err == nil
	}
	for {
		if result.Directory != loaded {
			result.Bundle, err = loadGuardedBundleWith(ctx, revocations, result.Directory, pinned, floor)
			if err != nil {
				// A later step's failure keeps the earlier route refusal: a revoked bridge must still read as revoked.
				return result, errors.Join(lastPlanError, err)
			}
			floor = result.Bundle.Snapshot().Floor()
			if view, err = result.Bundle.WithNightlyEvidence(evidence); err != nil {
				return result, errors.Join(lastPlanError, err)
			}
			loaded = result.Directory
		}
		var found upgradecompat.Plan
		var foundInstance string
		var candidatePlan upgradecompat.Plan
		var candidateInstance string
		if resume {
			// Physical schema may already belong to an intermediate hop. Retain
			// the original source and route; apply reconciliation measures its
			// exact durable position before any process can migrate or serve.
			plan, planErr := view.PlanAdmitted(previous.Source, target.Identity, previous.Route, previous.saved)
			if planErr == nil {
				found, foundInstance = plan, previous.Instance
			} else {
				// Keep the cause: a revoked bridge must read as revoked to the operator.
				lastPlanError = fmt.Errorf("unfinished upgrade no longer has its exact authenticated original route: %w", planErr)
			}
		} else {
			for _, candidate := range view.Sources(engine) {
				actual, inspectErr := database.Installed(ctx, candidate.Migrations)
				digest, digestErr := candidate.Migrations.Digest()
				if inspectErr != nil || digestErr != nil || actual.Source != candidate.Identity || actual.MigrationDigest != digest || actual.SchemaDigest != candidate.SchemaSHA256 || actual.InstanceID == "" {
					continue
				}
				plan, planErr := view.Plan(candidate, target.Identity)
				if planErr == nil {
					if len(plan.Steps()) == 0 {
						found, foundInstance = plan, actual.InstanceID
					} else {
						candidatePlan, candidateInstance = plan, actual.InstanceID
					}
					break
				}
				lastPlanError = fmt.Errorf("installed source has no authenticated route: %w", planErr)
			}
		}
		var references []releaseidentity.Identity
		if !found.Valid() {
			references, err = view.ReferencedReleases(engine)
			if err != nil {
				return result, errors.Join(lastPlanError, err)
			}
			for _, identity := range references {
				// Bundled releases need no fetch but still count toward the release bound.
				if bundled(identity) {
					visited[identity] = true
				}
			}
			references = slices.DeleteFunc(references, func(identity releaseidentity.Identity) bool {
				// Declaration and bridge verification require strictly increasing
				// sequence edges. Nodes beyond the final target or before an exact
				// installed release cannot participate in its route. This only prunes
				// discovery; signatures, actual inspection and Plan grant authority.
				return visited[identity] || identity.Sequence > target.Identity.Sequence || (preferred.IsRelease() && identity.Sequence < preferred.Release.Sequence)
			})
			for _, identity := range references {
				if depth, exists := depths[identity]; !exists || expandedDepth+1 < depth {
					depths[identity] = expandedDepth + 1
				}
			}
			slices.SortFunc(references, func(a, b releaseidentity.Identity) int {
				// No route exists until the installed release is a node, and it
				// declares only older sources, so fetching it first adds no references.
				if preferred.IsRelease() && (a == preferred.Release) != (b == preferred.Release) {
					if a == preferred.Release {
						return -1
					}
					return 1
				}
				if c := cmp.Compare(depths[a], depths[b]); c != 0 {
					return c
				}
				// Ascending, like the planner's tie-break, so the first route found
				// at a depth is usually the one it picks.
				if c := cmp.Compare(a.Sequence, b.Sequence); c != 0 {
					return c
				}
				return strings.Compare(string(a.ManifestSHA256), string(b.ManifestSHA256))
			})
			if candidatePlan.Valid() && routeSettled(candidatePlan, references, depths) {
				found, foundInstance = candidatePlan, candidateInstance
			}
		}
		if found.Valid() {
			if len(evidence) == 0 {
				result.Plan, result.Instance = found, foundInstance
				if len(found.Steps()) == 0 {
					return result, nil
				}
				return completeAutomaticRouteExecutables(ctx, installer, source, result, allowStable)
			}
			// Fetch only the route's releases in full and plan again from the
			// complete bundle: evidence never grants a route by itself.
			needed := []releaseidentity.Identity{}
			// A bridge may name a source release that is no node of this graph;
			// only a node supplies the installed source's inspection candidate.
			if source := found.Source(); source.IsRelease() {
				if _, isEvidence := evidence[source.Release]; isEvidence || bundled(source.Release) {
					needed = append(needed, source.Release)
				}
			}
			for _, step := range found.Steps() {
				needed = append(needed, step.Target)
			}
			for _, identity := range needed {
				visited[identity] = true
				if _, present := result.Executables[identity]; present {
					continue
				}
				prepared, err := prepareAutomaticRouteExecutable(ctx, installer, source, identity, allowStable)
				if err != nil {
					return result, errors.Join(lastPlanError, err)
				}
				result.Executables[identity] = prepared
			}
			clear(evidence)
			loaded = "" // the next pass plans from the complete bundle alone
			if result.Directory, err = assembleAutomaticRoute(ctx, installer, target, result.Executables); err != nil {
				return result, errors.Join(lastPlanError, err)
			}
			continue
		}
		if len(references) == 0 {
			if lastPlanError != nil {
				return result, lastPlanError
			}
			return result, errors.New("installed database does not match an authenticated release or legacy bridge")
		}
		if len(visited) >= upgradecompat.MaxReleases {
			return result, errors.Join(lastPlanError, errors.New("automatic upgrade graph exceeds release bound"))
		}
		identity := references[0]
		visited[identity] = true
		expandedDepth = depths[identity]
		if hasEvidence && identity.Profile == releaseidentity.NightlyV1 {
			material, err := fetchRouteEvidence(ctx, evidenceSource, source, identity)
			if err != nil {
				return result, errors.Join(lastPlanError, err)
			}
			if view, err = view.WithNightlyEvidence(map[releaseidentity.Identity]releasetrust.NightlyMaterial{identity: material}); err != nil {
				return result, errors.Join(lastPlanError, err)
			}
			evidence[identity] = material
			continue
		}
		prepared, err := prepareAutomaticRouteExecutable(ctx, installer, source, identity, allowStable)
		if err != nil {
			return result, errors.Join(lastPlanError, err)
		}
		result.Executables[identity] = prepared
		if result.Directory, err = assembleAutomaticRoute(ctx, installer, target, result.Executables); err != nil {
			return result, errors.Join(lastPlanError, err)
		}
	}
}

// routeSettled reports whether no unexpanded reference can change the
// planner's choice. Unfetched releases are never checked for consistency, as
// deeper and unreferenced ones never were; the chosen route is fully verified.
// A reference at depth d yields routes of at least d+1 steps,
// so a shallower one could still be shorter. At depth steps-1 it can only tie as
// the first hop, and the planner prefers the lowest first-hop sequence.
func routeSettled(plan upgradecompat.Plan, references []releaseidentity.Identity, depths map[releaseidentity.Identity]int) bool {
	steps := plan.Steps()
	return !slices.ContainsFunc(references, func(identity releaseidentity.Identity) bool {
		depth := depths[identity]
		return depth < len(steps)-1 || (depth == len(steps)-1 && identity.Sequence <= steps[0].Target.Sequence)
	})
}

func assembleAutomaticRoute(ctx context.Context, installer automaticReleasePreparer, target selfupdate.PreparedNightly, executables map[releaseidentity.Identity]selfupdate.PreparedNightly) (string, error) {
	evidence := make([]selfupdate.PreparedNightly, 0, len(executables)-1)
	for identity, prepared := range executables {
		if identity != target.Identity {
			evidence = append(evidence, prepared)
		}
	}
	slices.SortFunc(evidence, func(a, b selfupdate.PreparedNightly) int {
		return strings.Compare(string(a.Identity.ManifestSHA256), string(b.Identity.ManifestSHA256))
	})
	return installer.AssembleNightlyRoute(ctx, target, evidence)
}

type nightlyEvidenceSource interface {
	NightlyEvidence(context.Context, updatecheck.Status) (releasetrust.NightlyMaterial, error)
}

// routeEvidenceSource finds an installer that can fetch signed evidence alone.
// Others, such as the cached security installer, keep full preparation.
func routeEvidenceSource(installer automaticReleasePreparer) (nightlyEvidenceSource, bool) {
	if wrapped, ok := installer.(unattendedRouteInstaller); ok {
		evidence, ok := wrapped.unattendedInstaller.(nightlyEvidenceSource)
		return evidence, ok
	}
	evidence, ok := installer.(nightlyEvidenceSource)
	return evidence, ok
}

func fetchRouteEvidence(ctx context.Context, evidence nightlyEvidenceSource, source automaticReleaseSource, identity releaseidentity.Identity) (releasetrust.NightlyMaterial, error) {
	diagnostics.Printf(ctx, 1, "  Route candidate %s; fetching its signed evidence.", identity.Version)
	release, err := source.ReleaseByVersion(ctx, identity.Version)
	if err != nil {
		return releasetrust.NightlyMaterial{}, err
	}
	status, err := nightlyStatus(release)
	if err != nil {
		return releasetrust.NightlyMaterial{}, err
	}
	return evidence.NightlyEvidence(ctx, status)
}

// Complete bundles can survive a restart independently of their executable
// cache. Authenticate every selected payload before the route can be applied.
func completeAutomaticRouteExecutables(ctx context.Context, installer automaticReleasePreparer, source automaticReleaseSource, route automaticRoute, allowStable bool) (automaticRoute, error) {
	for _, step := range route.Plan.Steps() {
		if _, present := route.Executables[step.Target]; present {
			continue
		}
		prepared, err := prepareAutomaticRouteExecutable(ctx, installer, source, step.Target, allowStable)
		if err != nil {
			return route, err
		}
		route.Executables[step.Target] = prepared
	}
	return route, nil
}

func prepareAutomaticRouteExecutable(ctx context.Context, installer automaticReleasePreparer, source automaticReleaseSource, identity releaseidentity.Identity, allowStable bool) (selfupdate.PreparedNightly, error) {
	if identity.Profile != releaseidentity.NightlyV1 && !allowStable {
		return selfupdate.PreparedNightly{}, errors.New("automatic nightly upgrade cannot cross into a stable release")
	}
	diagnostics.Printf(ctx, 1, "  Route from the installed release needs %s; fetching its evidence.\n", identity.Version)
	release, err := source.ReleaseByVersion(ctx, identity.Version)
	if err != nil {
		return selfupdate.PreparedNightly{}, err
	}
	status, err := nightlyStatus(release)
	if allowStable && !release.Prerelease && release.Immutable {
		status, err = updatecheck.Status{Available: true, Channel: updatecheck.ChannelStable, LatestVersion: release.Version, Immutable: true, Assets: release.Assets, URL: release.URL}, nil
	}
	if err != nil {
		return selfupdate.PreparedNightly{}, err
	}
	prepared, err := installer.PrepareNightlySource(ctx, status, identity)
	if err != nil {
		return selfupdate.PreparedNightly{}, err
	}
	if prepared.Identity != identity {
		return selfupdate.PreparedNightly{}, errors.New("prepared source differs from authenticated reference")
	}
	return prepared, nil
}
