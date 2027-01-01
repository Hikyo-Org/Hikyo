package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/securitydeployment"
	"github.com/Hikyo-Org/hikyo/internal/securitymaintenance"
)

// Only the coordinators that keep their own settings compare them with the server's.
func TestSecurityCoordinatorReadsTheServerTrustWhereItKeepsItsOwn(t *testing.T) {
	for name, test := range map[string]struct {
		config securitydeployment.Config
		want   bool
	}{
		"ecs":                   {securitydeployment.Config{Kind: securitydeployment.ECS}, true},
		"host-run kubernetes":   {securitydeployment.Config{Kind: securitydeployment.Kubernetes, Kubernetes: &securitydeployment.KubernetesConfig{Kubeconfig: "/etc/hikyo/kubeconfig"}}, true},
		"in-cluster kubernetes": {securitydeployment.Config{Kind: securitydeployment.Kubernetes, Kubernetes: &securitydeployment.KubernetesConfig{}}, false},
		"compose":               {securitydeployment.Config{Kind: securitydeployment.Compose}, false},
	} {
		driver := bindSecurityDeploymentDriver(test.config, &securitydeployment.Executor{}, t.TempDir(), nil)
		if got := driver.serverTrust != nil; got != test.want {
			t.Errorf("%s: compares with the server = %v", name, got)
		}
	}
}

// A server made stricter while the release was downloaded and staged is not
// replaced under the settings read before.
func TestSecurityApplyRereadsTheServerTrustBeforeItMutates(t *testing.T) {
	target := securitymaintenance.Target{Identity: nativeSecurityIdentity(releaseidentity.StableV1), Image: "ghcr.io/example/hikyo@sha256:" + strings.Repeat("a", 64), EligibilityUntil: time.Now().Add(time.Hour)}
	source := securitydeployment.Observation{Engine: releaseidentity.Postgres, Identity: target.Identity, Instance: "installation", Incarnation: strings.Repeat("b", 64), Generation: 4, Image: target.Image, RuntimeImageSHA256: strings.Repeat("a", 64), Phase: "healthy", Ready: true, StagedTarget: target.Identity, RouteSHA256: releaseidentity.Hash([]byte("route"))}
	executor := &finalSecurityPreparation{staged: source}
	driver := &securityDeploymentDriver{executor: executor, routes: map[releaseidentity.Identity]releaseidentity.Digest{target.Identity: source.RouteSHA256}, sources: map[releaseidentity.Identity]securitymaintenance.Observation{target.Identity: maintenanceObservation(source)},
		trust: func() (releasetrust.ReleaseTrustSettings, error) {
			return releasetrust.ReleaseTrustSettings{}, nil
		},
		serverTrust: func(context.Context) (releasetrust.ReleaseTrustSettings, error) {
			return releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustStrict}, nil
		},
	}
	err := driver.applyAuthorizedDeployment(t.Context(), target, securitydeployment.Target{Identity: target.Identity, Image: target.Image})
	if !errors.Is(err, securitymaintenance.ErrNotStarted) || !strings.Contains(err.Error(), "weaker than the server") || executor.applies != 0 {
		t.Fatalf("apply = %v, applies = %d", err, executor.applies)
	}
}

// A weaker coordinator stops before anything is staged or stopped, and the
// published status names both sides and the change to make.
func TestSecurityPreparationRefusesACoordinatorWeakerThanTheServer(t *testing.T) {
	executor := &delayedSecurityDeployment{}
	driver := &securityDeploymentDriver{
		executor: executor, repository: "ghcr.io/hikyo-org/hikyo",
		trust: func() (releasetrust.ReleaseTrustSettings, error) {
			return releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustCompat}, nil
		},
		serverTrust: func(context.Context) (releasetrust.ReleaseTrustSettings, error) {
			return releasetrust.ReleaseTrustSettings{PQRootFile: "/pq/root.json", PQRootSHA256: strings.Repeat("a", 64)}, nil
		},
	}
	image := driver.repository + "@sha256:" + strings.Repeat("b", 64)
	target := securitymaintenance.Target{Identity: runningState(releaseidentity.StableV1).Running.Identity, Image: image}
	_, err := driver.Prepare(t.Context(), target)
	if err == nil {
		t.Fatal("a weaker coordinator prepared a release")
	}
	public := securitymaintenance.Status{Detail: err.Error()}.Public()
	for _, part := range []string{"weaker than the server", "server: strict, PQ root aaaaaaaaaaaa, 0 approved digest(s)", "coordinator: compat", "set HIKYO_RELEASE_TRUST to strict for the coordinator and pin"} {
		if !strings.Contains(public.Detail, part) {
			t.Fatalf("published detail lacks %q: %s", part, public.Detail)
		}
	}
	// Every run says so, before there is anything to prepare.
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	reportReleaseTrust(t.Context(), SecurityMaintenanceConfiguration{Kind: "ecs"}, driver)
	if !strings.Contains(logged.String(), "weaker than the server") {
		t.Fatalf("a run did not report the mismatch: %s", logged.String())
	}
	// The coordinator does not move its own binary under a weaker posture either.
	follower := newCoordinatorFollower(SecurityMaintenanceConfiguration{Kind: "ecs"}, driver)
	if _, err := follower.prepare(t.Context(), target.Identity, t.TempDir()); err == nil || !strings.Contains(err.Error(), "weaker than the server") {
		t.Fatalf("follower = %v", err)
	}
	// Apply checks again before it touches the workload.
	driver.prepared = map[releaseidentity.Identity]securitydeployment.Target{target.Identity: {Identity: target.Identity, Image: image}}
	if err := driver.Apply(t.Context(), target); !errors.Is(err, securitymaintenance.ErrNotStarted) || !strings.Contains(err.Error(), "weaker than the server") {
		t.Fatalf("apply = %v", err)
	}
}
