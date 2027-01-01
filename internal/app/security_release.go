package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/buildcompat"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/securitydeployment"
	"github.com/Hikyo-Org/hikyo/internal/securitymaintenance"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

type preparedSecurityRelease struct {
	Installer *selfupdate.Installer
	Pinned    releasetrust.PinnedTrust
	Source    automaticReleaseSource
	Target    selfupdate.PreparedNightly
	Bundle    upgradebundle.Bundle
	Release   releasetrust.VerifiedRelease
}

func securityRouteImpact(plan upgradecompat.Plan) (securitymaintenance.Impact, error) {
	if !plan.Valid() {
		return securitymaintenance.Impact{}, errors.New("cannot measure an unauthenticated upgrade route")
	}
	impact := securitymaintenance.Impact{Restart: true}
	for _, step := range plan.Steps() {
		source, err := step.SourceMigrations.Digest()
		if err != nil {
			return impact, err
		}
		target, err := step.TargetMigrations.Digest()
		if err != nil {
			return impact, err
		}
		impact.Schema = impact.Schema || source != target || step.SourceSchemaSHA256 != step.TargetSchemaSHA256
		impact.Maintenance = impact.Maintenance || step.Mode == upgradecompat.Maintenance
	}
	return impact, nil
}

const securityRequestTimeout = 60 * time.Second

// securityStageCache returns a private cache for one staged target and removes
// any left by other targets. Staging runs beside a serving source, so it must not
// share that source's cache: its rollback high-water mark and bundle pruning would
// stop the source restarting. One cache per target also lets a withdrawal select an
// older target than one staged earlier. The source's own cache stays, because a
// source that arrived through staging still reads its release from there.
//
// A new cache starts with no remembered trust floor. That does not reset rollback
// protection: stage verifies against the floor in the database, the manifest must
// match the catalog's exact selection, and the coordinator's own persistent cache
// has already authenticated the release against its retained floor.
func securityStageCache(directory string, target, source releaseidentity.Digest) (string, error) {
	const prefix = "security-stage-"
	entries, err := os.ReadDir(directory)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, prefix) && entry.IsDir() && name != prefix+string(target) && name != prefix+string(source) {
			if err := os.RemoveAll(filepath.Join(directory, name)); err != nil {
				return "", err
			}
		}
	}
	cache := filepath.Join(directory, prefix+string(target))
	if err := os.Mkdir(cache, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	return cache, nil
}

func newSecurityImageInstaller(cache string, pinned releasetrust.PinnedTrust, trust releasetrust.ReleaseTrustSettings) (*selfupdate.Installer, error) {
	return selfupdate.NewInstaller(selfupdate.Config{StateDir: cache, TrustRootBase64: base64.StdEncoding.EncodeToString(pinned.Root), RecoveryKeyBase64: base64.StdEncoding.EncodeToString(pinned.RecoveryPublicKey), TransientBundles: true, ReleaseTrust: trust})
}

// processReleaseTrust is the operator posture of a process that carries it in
// its own environment (publishers and interactive commands).
func processReleaseTrust() releasetrust.ReleaseTrustSettings {
	return releasetrust.ReleaseTrustSettingsFrom(os.Getenv)
}

// hostReleaseTrust reads the posture from the managed server's environment file:
// sudo and the native coordinator do not inherit it. Only a preflighted host has
// read that file; an unread one must never pass for compat.
func hostReleaseTrust(host interface{ Environment() map[string]string }) (releasetrust.ReleaseTrustSettings, error) {
	environment := host.Environment()
	if len(environment) == 0 {
		return releasetrust.ReleaseTrustSettings{}, errors.New("release trust: the managed server environment has not been read")
	}
	// Compose expands "$" in its environment file and this reader keeps it
	// literal, so such a setting could mean two things.
	for _, key := range releasetrust.ReleaseTrustKeys {
		if strings.Contains(environment[key], "$") {
			return releasetrust.ReleaseTrustSettings{}, fmt.Errorf("release trust: %s must be a literal value without \"$\"", key)
		}
	}
	return releasetrust.ReleaseTrustSettingsFrom(func(key string) string { return environment[key] }), nil
}

// coordinatorEnvironmentFile is what the shipped unit loads. A variable only so
// that tests can point it elsewhere.
var coordinatorEnvironmentFile = "/etc/hikyo/security-maintenance.env"

// coordinatorReleaseTrust is the posture the maintenance coordinator applies. Its
// Compose and native installations are read from their own environment file, and
// a posture in the coordinator's environment is refused there: the server would
// not see it. ECS and a host-run Kubernetes coordinator
// have no such file: an unstated posture there was never read, and is refused
// rather than taken for compat. The in-cluster pod environment is the chart's own.
func coordinatorReleaseTrust(c SecurityMaintenanceConfiguration, getenv func(string) string) (releasetrust.ReleaseTrustSettings, error) {
	var none releasetrust.ReleaseTrustSettings
	if !c.inCluster() {
		// The unit loads this file for every kind if it exists, so only root may
		// have written it: it reaches the coordinator's docker and aws children too.
		if _, err := os.Lstat(coordinatorEnvironmentFile); !errors.Is(err, os.ErrNotExist) {
			if err := securitydeployment.RequirePrivateFile(coordinatorEnvironmentFile); err != nil {
				return none, fmt.Errorf("release trust: %w", err)
			}
		}
	}
	switch {
	case c.Kind == "native":
		native, err := hostupgrade.LoadConfig(c.NativeConfig)
		if err != nil {
			return none, fmt.Errorf("release trust: %w", err)
		}
		return deploymentReleaseTrust(native.EnvironmentFile, getenv)
	case c.Kind == "compose" && c.Deployment != nil && c.Deployment.Compose != nil:
		return deploymentReleaseTrust(c.Deployment.Compose.EnvironmentFile, getenv)
	}
	trust := releasetrust.ReleaseTrustSettingsFrom(getenv)
	if !c.inCluster() && trust.Mode == "" && !trust.Pinned() {
		return none, fmt.Errorf("release trust: this coordinator's environment states no posture; set HIKYO_RELEASE_TRUST (compat or strict) or pin a PQ root in %s", coordinatorEnvironmentFile)
	}
	return trust, nil
}

func deploymentReleaseTrust(path string, getenv func(string) string) (releasetrust.ReleaseTrustSettings, error) {
	if releasetrust.ReleaseTrustSettingsFrom(getenv) != (releasetrust.ReleaseTrustSettings{}) {
		return releasetrust.ReleaseTrustSettings{}, fmt.Errorf("release trust: the coordinator's environment sets one of %s; remove it there (for example from %s) and set them in %s", strings.Join(releasetrust.ReleaseTrustKeys, ", "), coordinatorEnvironmentFile, path)
	}
	return fileReleaseTrust(path)
}

func fileReleaseTrust(path string) (releasetrust.ReleaseTrustSettings, error) {
	var none releasetrust.ReleaseTrustSettings
	raw, err := readBounded(path, 1<<20)
	if err != nil {
		return none, fmt.Errorf("release trust: %w", err)
	}
	values, err := hostupgrade.ParseEnvironmentFile(raw)
	if err != nil {
		return none, fmt.Errorf("release trust: %s: %w", path, err)
	}
	return hostReleaseTrust(environmentValues(values))
}

type environmentValues map[string]string

func (v environmentValues) Environment() map[string]string { return v }

// reportReleaseTrust says, on every maintenance run, when updates are accepted on
// classical signatures only or will be refused. An ECS or host-run Kubernetes
// coordinator compares itself with the server here too, so that a mismatch shows
// before there is an update to prepare.
func reportReleaseTrust(ctx context.Context, c SecurityMaintenanceConfiguration, driver *securityDeploymentDriver) {
	trust, err := maintenanceReleaseTrust(ctx, c, driver)
	switch {
	case err != nil:
		slog.Warn("security maintenance cannot use its release trust; updates are refused until this is fixed", "err", err)
	case !trust.Strict():
		slog.Warn(releasetrust.CompatWarning)
	}
}

// maintenanceReleaseTrust is the coordinator's posture. A deployment driver also
// holds the server's settings to compare it with.
func maintenanceReleaseTrust(ctx context.Context, c SecurityMaintenanceConfiguration, driver *securityDeploymentDriver) (releasetrust.ReleaseTrustSettings, error) {
	if driver != nil {
		return driver.releaseTrust(ctx)
	}
	return coordinatorReleaseTrust(c, os.Getenv)
}

// prepareSecurityRelease treats a feed's identity as an untrusted locator.
// Existing independently pinned release authority authenticates every byte.
func prepareSecurityRelease(ctx context.Context, identity releaseidentity.Identity, directory string, trust releasetrust.ReleaseTrustSettings, retain ...string) (preparedSecurityRelease, error) {
	if identity.Validate() != nil {
		return preparedSecurityRelease{}, errors.New("security maintenance requires an exact release identity")
	}
	return prepareSecurityReleaseVersion(ctx, identity.Version, &identity, directory, trust, retain...)
}

// prepareSecurityReleaseVersion derives the exact identity from the signed
// release itself when expected is nil, as publishers do when authoring a target.
func prepareSecurityReleaseVersion(ctx context.Context, version string, expected *releaseidentity.Identity, directory string, trust releasetrust.ReleaseTrustSettings, retain ...string) (preparedSecurityRelease, error) {
	var result preparedSecurityRelease
	pinned, err := buildcompat.ProductionTrust()
	if err != nil {
		return result, err
	}
	installer, err := newSecurityImageInstaller(directory, pinned, trust)
	if err != nil {
		return result, err
	}
	for _, bundle := range retain {
		installer.RetainBundle(bundle)
	}
	client, err := updatecheck.NewHTTPClient(60 * time.Second)
	if err != nil {
		return result, err
	}
	source := updatecheck.NewGitHubSource(client)
	release, err := source.ReleaseByVersion(ctx, version)
	if err != nil {
		return result, err
	}
	channel := updatecheck.ChannelStable
	if expected != nil && expected.Profile == releaseidentity.NightlyV1 || expected == nil && release.Prerelease {
		channel = updatecheck.ChannelNightly
	}
	status := updatecheck.Status{Available: true, Channel: channel, LatestVersion: release.Version, Prerelease: release.Prerelease, Immutable: release.Immutable, Assets: release.Assets, URL: release.URL}
	var target selfupdate.PreparedNightly
	if expected == nil {
		target, err = installer.PrepareRelease(ctx, status)
	} else {
		target, err = installer.PrepareReleaseSource(ctx, status, *expected)
	}
	if err != nil {
		return result, err
	}
	if expected != nil && target.Identity != *expected {
		return result, errors.New("independent release verification differs from security target")
	}
	bundle, err := upgradebundle.Load(ctx, target.BundleDirectory, pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		return result, err
	}
	verified, err := bundle.Release(target.Identity)
	if err != nil {
		return result, err
	}
	return preparedSecurityRelease{Installer: installer, Pinned: pinned, Source: source, Target: target, Bundle: bundle, Release: verified}, nil
}
