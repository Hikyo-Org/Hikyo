//go:build darwin || linux

package app

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// servedList is the revocation server: it answers with the list last set.
type servedList struct{ list, signature []byte }

func (s *servedList) Fetch(context.Context) ([]byte, []byte, error) { return s.list, s.signature, nil }

func (s *servedList) set(t *testing.T, f *testfixture.Fixture, sequence int64) {
	t.Helper()
	s.list = testfixture.JSON(t, releasetrust.RevocationList{Schema: releasetrust.RevocationSchema, Sequence: sequence, IssuedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), TrustRootSHA256: releaseidentity.Hash(f.Pinned.Root)})
	s.signature = testfixture.Sign(t, f.RecoverySigner, s.list)
}

func serveRevocations(t *testing.T) *servedList {
	t.Helper()
	served := &servedList{}
	previous := newRevocationFetcher
	newRevocationFetcher = func(string, func(*http.Request) (*url.URL, error)) (bridgerevocation.Fetcher, error) {
		return served, nil
	}
	t.Cleanup(func() { newRevocationFetcher = previous })
	return served
}

// nativeHalves is a native host whose root folder and service folder are temporary, with the
// given hikyo.env.
func nativeHalves(t *testing.T, policy map[string]string) (host *nativeDriverHost, root, service string) {
	t.Helper()
	root, service = t.TempDir(), t.TempDir()
	return &nativeDriverHost{policy: policy, configuration: hostupgrade.Config{StateDirectory: root, InstallationDirectory: service}}, root, service
}

// applyHalf is the configuration of the half that applies a native upgrade.
func applyHalf(t *testing.T, host *nativeDriverHost) *config.Config {
	t.Helper()
	cfg, err := loadAutomaticConfiguration(host)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func names(t *testing.T, directory string) []string {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, entry := range entries {
		all = append(all, entry.Name())
	}
	return all
}

// Both halves of a native upgrade keep root's revocation state in root's own folder, whatever
// hikyo.env names, and need no folder in hikyo.env.
func TestBothHalvesOfANativeUpgradeKeepRevocationStateInRootsFolder(t *testing.T) {
	snapshot := testfixture.New(t).Snapshot(t)
	for name, folder := range map[string]string{"no folder": "", "the service folder": "service"} {
		t.Run(name, func(t *testing.T) {
			policy := map[string]string{"HIKYO_UPGRADE_REVOCATION_CHECK": "off"}
			host, root, service := nativeHalves(t, policy)
			if folder != "" {
				policy["HIKYO_UPGRADE_STATE_DIR"] = service
			}
			for half, cfg := range map[string]*config.Config{"staging": nativeSecurityRevocationGuard(host), "apply": applyHalf(t, host)} {
				if _, err := bridgeRevocation(cfg)(t.Context(), snapshot); err != nil {
					t.Errorf("%s half: %v", half, err)
				}
			}
			if got := names(t, root); len(got) == 0 {
				t.Error("nothing recorded in root's folder")
			}
			if got := names(t, service); len(got) != 0 {
				t.Errorf("root wrote the service folder: %v", got)
			}
		})
	}
}

// The service user deletes its own floor and an older list is served: root's floor, in root's
// folder, still refuses it.
func TestRootKeepsItsFloorWhenTheServiceDeletesItsOwn(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	served := serveRevocations(t)
	policy := map[string]string{"HIKYO_UPGRADE_REVOCATION_CHECK": "online"}
	host, _, service := nativeHalves(t, policy)
	policy["HIKYO_UPGRADE_STATE_DIR"] = service
	served.set(t, f, 3)
	if _, err := bridgeRevocation(applyHalf(t, host))(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	for _, name := range names(t, service) {
		if err := os.Remove(filepath.Join(service, name)); err != nil {
			t.Fatal(err)
		}
	}
	served.set(t, f, 2)
	if _, err := bridgeRevocation(applyHalf(t, host))(t.Context(), snapshot); err == nil {
		t.Fatal("root accepted an older list after the service deleted its floor")
	}
}

// Root refuses before the stop when the service's own check would refuse after it: the
// service has seen list 3 and root is served list 2.
func TestRootRefusesWhenTheServiceHasSeenANewerList(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	served := serveRevocations(t)
	policy := map[string]string{"HIKYO_UPGRADE_REVOCATION_CHECK": "online"}
	host, _, service := nativeHalves(t, policy)
	policy["HIKYO_UPGRADE_STATE_DIR"] = t.TempDir()
	served.set(t, f, 3)
	if _, err := (&bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: served, Directory: service}).Check(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	served.set(t, f, 2)
	if _, err := bridgeRevocation(applyHalf(t, host))(t.Context(), snapshot); err == nil || !strings.Contains(err.Error(), "would refuse after the service stops") {
		t.Fatalf("root accepted a list the service would refuse: %v", err)
	}
}

// A link or pipe the service user plants in its folder makes root neither create a file nor wait.
func TestAPlantedLinkOrPipeInTheServiceFolderIsHarmless(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	for name, plant := range map[string]func(service, target string) error{
		"lock link": func(service, target string) error {
			return os.Symlink(target, filepath.Join(service, ".bridge-revocations.lock"))
		},
		"store pipe": func(service, _ string) error {
			return syscall.Mkfifo(filepath.Join(service, "bridge-revocations-store.json"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			served := serveRevocations(t)
			served.set(t, f, 1)
			policy := map[string]string{"HIKYO_UPGRADE_REVOCATION_CHECK": "online"}
			host, _, service := nativeHalves(t, policy)
			policy["HIKYO_UPGRADE_STATE_DIR"] = service
			target := filepath.Join(t.TempDir(), "made-by-root")
			if err := plant(service, target); err != nil {
				t.Fatal(err)
			}
			// Unblock a reader stuck on the pipe, so a failing run ends.
			t.Cleanup(func() {
				if pipe, err := os.OpenFile(filepath.Join(service, "bridge-revocations-store.json"), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = pipe.Close()
				}
			})
			cfg := applyHalf(t, host)
			done := make(chan error, 1)
			go func() {
				_, err := bridgeRevocation(cfg)(context.Background(), snapshot)
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Error("root accepted a service folder it cannot read safely")
				}
			case <-time.After(10 * time.Second):
				t.Error("root waits on the service's folder")
			}
			if _, err := os.Lstat(target); err == nil {
				t.Error("root created a file through the planted link")
			}
		})
	}
}
