package app

import (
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
	for {
		result.Bundle, err = loadGuardedBundleWith(ctx, revocations, result.Directory, pinned, floor)
		if err != nil {
			// A later step's failure keeps the earlier route refusal: a revoked bridge must still read as revoked.
			return result, errors.Join(lastPlanError, err)
		}
		floor = result.Bundle.Snapshot().Floor()
		var candidatePlan upgradecompat.Plan
		var candidateInstance string
		if resume {
			// Physical schema may already belong to an intermediate hop. Retain
			// the original source and route; apply reconciliation measures its
			// exact durable position before any process can migrate or serve.
			plan, planErr := result.Bundle.PlanAdmitted(previous.Source, target.Identity, previous.Route, previous.saved)
			if planErr == nil {
				result.Plan, result.Instance = plan, previous.Instance
				return completeAutomaticRouteExecutables(ctx, installer, source, result, allowStable)
			}
			// Keep the cause: a revoked bridge must read as revoked to the operator.
			lastPlanError = fmt.Errorf("unfinished upgrade no longer has its exact authenticated original route: %w", planErr)
		} else {
			for _, candidate := range result.Bundle.Sources(engine) {
				actual, inspectErr := database.Installed(ctx, candidate.Migrations)
				digest, digestErr := candidate.Migrations.Digest()
				if inspectErr != nil || digestErr != nil || actual.Source != candidate.Identity || actual.MigrationDigest != digest || actual.SchemaDigest != candidate.SchemaSHA256 || actual.InstanceID == "" {
					continue
				}
				plan, planErr := result.Bundle.Plan(candidate, target.Identity)
				if planErr == nil {
					if len(plan.Steps()) == 0 {
						result.Plan, result.Instance = plan, actual.InstanceID
						return result, nil
					}
					candidatePlan, candidateInstance = plan, actual.InstanceID
					break
				}
				lastPlanError = fmt.Errorf("installed source has no authenticated route: %w", planErr)
			}
		}
		references, err := result.Bundle.ReferencedReleases(engine)
		if err != nil {
			return result, errors.Join(lastPlanError, err)
		}
		references = slices.DeleteFunc(references, func(identity releaseidentity.Identity) bool {
			_, present := result.Executables[identity]
			// Declaration and bridge verification require strictly increasing
			// sequence edges. Nodes beyond the final target or before an exact
			// installed release cannot participate in its route. This only prunes
			// discovery; signatures, actual inspection and Plan grant authority.
			return present || identity.Sequence > target.Identity.Sequence || (preferred.IsRelease() && identity.Sequence < preferred.Release.Sequence)
		})
		for _, identity := range references {
			if depth, exists := depths[identity]; !exists || expandedDepth+1 < depth {
				depths[identity] = expandedDepth + 1
			}
		}
		slices.SortFunc(references, func(a, b releaseidentity.Identity) int {
			if depths[a] < depths[b] {
				return -1
			}
			if depths[a] > depths[b] {
				return 1
			}
			if preferred.IsRelease() {
				if a == preferred.Release && b != preferred.Release {
					return -1
				}
				if b == preferred.Release && a != preferred.Release {
					return 1
				}
			}
			if a.Sequence > b.Sequence {
				return -1
			}
			if a.Sequence < b.Sequence {
				return 1
			}
			return strings.Compare(string(a.ManifestSHA256), string(b.ManifestSHA256))
		})
		// Unknown nodes at a shallower depth could supply a shorter route or
		// change its deterministic tie break. Resolve that frontier first;
		// older nodes beyond the found route cannot improve it.
		if candidatePlan.Valid() && (len(references) == 0 || depths[references[0]] >= len(candidatePlan.Steps())) {
			result.Plan, result.Instance = candidatePlan, candidateInstance
			return completeAutomaticRouteExecutables(ctx, installer, source, result, allowStable)
		}
		if len(references) == 0 {
			if lastPlanError != nil {
				return result, lastPlanError
			}
			return result, errors.New("installed database does not match an authenticated release or legacy bridge")
		}
		if len(result.Executables) >= upgradecompat.MaxReleases {
			return result, errors.Join(lastPlanError, errors.New("automatic upgrade graph exceeds release bound"))
		}
		identity := references[0]
		prepared, err := prepareAutomaticRouteExecutable(ctx, installer, source, identity, allowStable)
		if err != nil {
			return result, errors.Join(lastPlanError, err)
		}
		result.Executables[identity] = prepared
		expandedDepth = depths[identity]
		evidence := make([]selfupdate.PreparedNightly, 0, len(result.Executables)-1)
		for identity, prepared := range result.Executables {
			if identity != target.Identity {
				evidence = append(evidence, prepared)
			}
		}
		slices.SortFunc(evidence, func(a, b selfupdate.PreparedNightly) int {
			return strings.Compare(string(a.Identity.ManifestSHA256), string(b.Identity.ManifestSHA256))
		})
		result.Directory, err = installer.AssembleNightlyRoute(ctx, target, evidence)
		if err != nil {
			return result, errors.Join(lastPlanError, err)
		}
	}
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
