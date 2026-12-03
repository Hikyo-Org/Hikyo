package upgradegate

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"golang.org/x/sys/unix"
)

// captureLog collects what the test logs.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &log
}

// layeredGate is a fresh installation whose direct route to the target is admitted at once, but is
// found by no search: more paths than a search examines come before it.
func layeredGate(t *testing.T, engine releaseidentity.Engine) (Request, func(Request, func(durableBoundary)) (Result, error)) {
	t.Helper()
	cfg := gateConfig(t, engine)
	empty := releaseidentity.MigrationManifest{Engine: engine, Entries: []releaseidentity.Migration{}}
	inspected, err := upgrade.Inspect(t.Context(), cfg, empty)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/"+string(engine), engine)
	if err != nil {
		t.Fatal(err)
	}
	schema := GateCurrentSchemaForTest(t, engine)
	genesis := upgradecompat.SourceEdge{Source: releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}, Migrations: empty, SchemaSHA256: inspected.CatalogDigest, Mode: upgradecompat.Maintenance}
	f := trustfixture.New(t)
	releases := []trustfixture.SignedRelease{}
	add := func(sources []upgradecompat.SourceEdge) upgradecompat.SourceEdge {
		sequence := len(releases) + 1
		version, commit := fmt.Sprintf("1.%d.0", sequence), strings.Repeat("a", 40)
		release := f.AddStable(t, version, int64(sequence), commit, trustfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: uint64(sequence), Commit: commit,
			Engines: []upgradecompat.EngineDeclaration{{Migrations: manifest.Clone(), SchemaSHA256: schema, Sources: sources}}}))
		releases = append(releases, release)
		return upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: release.Identity}, Migrations: manifest.Clone(), SchemaSHA256: schema, Mode: upgradecompat.Maintenance}
	}
	layer := []upgradecompat.SourceEdge{genesis}
	for range 15 {
		layer = []upgradecompat.SourceEdge{add(layer), add(layer)}
	}
	add(append(layer, genesis))
	target := releases[len(releases)-1]
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	request := Request{Store: cfg, BundleDirectory: writeBridgeBundle(t, f, releases, nil), Pinned: f.Pinned, Migrations: store.MigrationsFS, MigrationDirectory: "migrations/" + string(engine), Mode: Boot, AllowMigrations: true,
		RootKey: bytes.Repeat([]byte{37}, crypto.KeySize), StateDirectory: directory, InitialOperatorPublicKey: f.PrimaryPublic}
	return request, func(request Request, boundary func(durableBoundary)) (Result, error) {
		request.afterBoundary = boundary
		return run(t.Context(), request, target.Material.Compatibility, upgrade.Production, func(node upgradecompat.VerifiedNode) error {
			if !node.Valid() || node.Identity() != target.Identity {
				return errors.New("different test build")
			}
			return nil
		})
	}
}

// The gate saves the route it admits and resumes along it, where the search cannot find it. Without
// the file, or with one that cannot be used, the search and its bound are what is left.
func TestGateResumesAlongTheRouteItSaved(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			request, invoke := layeredGate(t, engine)
			interrupted := errors.New("interrupted")
			func() {
				defer func() {
					if recovered := recover(); recovered != interrupted {
						panic(recovered)
					}
				}()
				_, err := invoke(request, func(durableBoundary) { panic(interrupted) })
				t.Fatalf("not interrupted: %v", err)
			}()
			prepared, err := upgrade.InspectControl(t.Context(), request.Store)
			if err != nil || prepared.Pending.Phase != upgrade.Prepared {
				t.Fatalf("admission: %+v %v", prepared.Pending, err)
			}
			path := filepath.Join(request.StateDirectory, "upgrade-route.json")
			saved := ReadSavedRoute(t.Context(), path)
			if saved == nil || saved.Route != prepared.Pending.RouteDigest || len(saved.Steps) != 1 {
				t.Fatalf("saved route: %+v", saved)
			}
			good, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			maintenance := request
			maintenance.Mode, maintenance.CheckConfiguration = MaintenanceConfiguration, assertManagedPreview(t)
			// Each refusal searches up to the bound, which takes seconds, so every mode has its own case.
			refused := func(name string, r Request) {
				t.Helper()
				if _, err := invoke(r, nil); err == nil || !strings.Contains(err.Error(), "exceeds its path bound") {
					t.Errorf("%s: %v", name, err)
				}
				if after, err := upgrade.InspectControl(t.Context(), request.Store); err != nil || !after.Equal(prepared) {
					t.Errorf("%s changed the installation: %v", name, err)
				}
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			log := captureLog(t)
			refused("no file", request)
			if strings.Contains(log.String(), "saved upgrade route") {
				t.Errorf("a missing file is no warning: %s", log)
			}
			if err := os.WriteFile(path, good[:len(good)-1], 0o600); err != nil {
				t.Fatal(err)
			}
			refused("broken file, maintenance configuration", maintenance)
			if !strings.Contains(log.String(), "cannot use the saved upgrade route") {
				t.Errorf("a broken file is worth a warning: %s", log)
			}
			if err := os.WriteFile(path, good, 0o600); err != nil {
				t.Fatal(err)
			}
			// Past the route: this unfinished source has no saved configuration to transport.
			if _, err := invoke(maintenance, nil); err == nil || strings.Contains(err.Error(), "route") {
				t.Errorf("maintenance configuration: %v", err)
			}
			result, err := invoke(request, nil)
			if err != nil || !result.Admission.Valid() || result.State.Pending.RouteDigest != prepared.Pending.RouteDigest {
				t.Fatalf("resume along the saved route: %v", err)
			}
		})
	}
}

// The writers have stopped when the gate saves the route, so a failure there is only a warning.
func TestGateGoesOnWhenTheRouteCannotBeSaved(t *testing.T) {
	request, claim, verify := signedFreshGate(t, releaseidentity.SQLite)
	request.StateDirectory = t.TempDir()
	if err := os.Chmod(request.StateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	request.InitialOperatorPublicKey, request.Mode, request.AllowMigrations = trustfixture.New(t).PrimaryPublic, Boot, true
	// A rename cannot replace a directory that is not empty.
	if err := os.MkdirAll(filepath.Join(request.StateDirectory, "upgrade-route.json", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	log := captureLog(t)
	if result, err := run(t.Context(), request, claim, upgrade.Production, verify); err != nil || !result.Admission.Valid() {
		t.Fatalf("admission: %v", err)
	}
	if !strings.Contains(log.String(), "cannot save the upgrade route") {
		t.Errorf("no warning: %s", log)
	}
}

func TestReadSavedRouteIgnoresFilesItCannotTrustToBeItsOwn(t *testing.T) {
	request, claim, verify := signedFreshGate(t, releaseidentity.SQLite)
	request.StateDirectory = t.TempDir()
	if err := os.Chmod(request.StateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	request.InitialOperatorPublicKey, request.Mode, request.AllowMigrations = trustfixture.New(t).PrimaryPublic, Boot, true
	if _, err := run(t.Context(), request, claim, upgrade.Production, verify); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(filepath.Join(request.StateDirectory, "upgrade-route.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(request.StateDirectory, "upgrade-route.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", info.Mode(), err)
	}
	put := func(path string, raw []byte, mode os.FileMode) error {
		if err := os.WriteFile(path, raw, mode); err != nil {
			return err
		}
		return os.Chmod(path, mode)
	}
	for name, tc := range map[string]struct {
		write func(path string) error
		read  bool
	}{
		"good":       {func(path string) error { return put(path, good, 0o600) }, true},
		"group read": {func(path string) error { return put(path, good, 0o640) }, false},
		"too large": {func(path string) error {
			return put(path, append(bytes.Clone(good), bytes.Repeat([]byte(" "), upgradecompat.MaxSavedRouteBytes)...), 0o600)
		}, false},
		"directory":  {func(path string) error { return os.Mkdir(path, 0o600) }, false},
		"named pipe": {func(path string) error { return unix.Mkfifo(path, 0o600) }, false},
		"symbolic link": {func(path string) error {
			return errors.Join(put(path+".real", good, 0o600), os.Symlink(path+".real", path))
		}, false},
		"hard link": {func(path string) error {
			return errors.Join(put(path+".real", good, 0o600), os.Link(path+".real", path))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			log := captureLog(t)
			path := filepath.Join(t.TempDir(), "upgrade-route.json")
			if err := tc.write(path); err != nil {
				t.Fatal(err)
			}
			if saved := ReadSavedRoute(t.Context(), path); (saved != nil) != tc.read || strings.Contains(log.String(), "cannot use") == tc.read {
				t.Errorf("read=%v log=%s", saved != nil, log)
			}
		})
	}
}
