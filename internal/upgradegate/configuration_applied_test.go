package upgradegate_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/app"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

const publishAhead = "INSERT INTO snapshots(id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at) VALUES('ahead','preview_org','preview_project','preview_env',2,27,'operator','2026-09-20T00:00:00Z')"

// A published revision nobody applied used to stop an upgrade only after its
// schema migration, when a restore was the only way back. Each way into a new
// upgrade must refuse it first and write nothing, so the old release still
// starts. What a restore leaves behind must pass all of them (#1791).
func TestUnappliedConfigurationStopsAnUpgradeBeforeItWrites(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			x := newBridgedFixture(t, engine, time.Now().Add(24*time.Hour))
			boot := func() (upgradegate.Result, error) {
				installed := x.request
				installed.Target = x.a.Identity
				return upgradegate.RunSignedGateProcessFixture(t, installed, x.a.Material.Compatibility)
			}
			booted, err := boot()
			if err != nil {
				t.Fatal(err)
			}
			upgradegate.SeedStaleConfigurationForTest(t, x.cfg, booted, x.request.RootKey)

			_, recipient, err := backup.GenerateIdentity()
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Store: config.Datastore{Engine: config.Engine(engine), Path: x.cfg.Path, DSN: x.cfg.DSN}, BackupRecipients: []string{recipient}}
			cfg.Upgrade.RevocationCheck, cfg.Upgrade.StateDirectory = "off", t.TempDir()
			exports := t.TempDir()
			gate := func(mode upgradegate.Mode) error {
				request := x.request
				request.Mode, request.Target, request.Evidence = mode, x.b.Identity, x.evidence(t)
				request.CheckConfiguration = func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error { return nil }
				_, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility)
				return err
			}
			ways := []struct {
				name string
				run  func() error
			}{
				{"manual export", func() error {
					trust := app.TrustContext{BundleDirectory: x.request.BundleDirectory, Pinned: x.f.Pinned, Target: x.b.Identity, OperatorPin: x.operator, InstalledRoot: x.before.ReleaseRootDigest}
					return app.RunUpgradeBackup(t.Context(), cfg, []string{"upgrade-export", "--out", exports, "--json"}, new(bytes.Buffer), trust)
				}},
				{"check before the service stops", func() error { return upgradegate.CheckSourceApplied(t.Context(), x.cfg) }},
				{"first start", func() error { return gate(upgradegate.Boot) }},
				{"migrate", func() error { return gate(upgradegate.Migrate) }},
			}
			for _, unapplied := range []struct{ want, make, undo string }{
				{"has a published revision awaiting Apply", publishAhead, "DELETE FROM snapshots WHERE id='ahead'"},
				{"start the source release, Apply", "UPDATE self_config_binding SET suspended=TRUE,incarnation=(SELECT incarnation FROM upgrade_control)", "UPDATE self_config_binding SET suspended=FALSE,incarnation='stale'"},
			} {
				upgradegate.ExecForTest(t, x.cfg, unapplied.make)
				for _, way := range ways {
					before := contents(t, x.request.StateDirectory)
					if err := way.run(); err == nil || !strings.Contains(err.Error(), unapplied.want) {
						t.Fatalf("%s: %v, want %q", way.name, err, unapplied.want)
					}
					if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(booted.State) {
						t.Fatalf("%s: the refusal changed the source: %v", way.name, err)
					}
					if after := contents(t, x.request.StateDirectory); !maps.Equal(before, after) || len(contents(t, exports)) != 0 {
						t.Fatalf("%s: the refusal wrote files", way.name)
					}
					if again, err := boot(); err != nil || !again.Admission.Valid() {
						t.Fatalf("%s: the old release did not start again: %v", way.name, err)
					}
				}
				upgradegate.ExecForTest(t, x.cfg, unapplied.undo)
			}

			// The seeded row names another incarnation, as a restore leaves it.
			upgradegate.ExecForTest(t, x.cfg, "UPDATE self_config_binding SET suspended=TRUE")
			for _, way := range ways[:3] {
				if err := way.run(); err != nil {
					t.Fatalf("%s refused a restored configuration: %v", way.name, err)
				}
			}
		})
	}
}

// contents maps every file below directory to a digest of what it holds.
func contents(t *testing.T, directory string) map[string]releaseidentity.Digest {
	t.Helper()
	out := map[string]releaseidentity.Digest{}
	if err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		out[path] = releaseidentity.Hash(raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// Neither a restored store nor an upgrade that already began is asked: only the
// new release can finish either, and the old one can no longer Apply anything.
func TestRestoredStoreAndStartedUpgradeAreNotAskedForAnApply(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			install := func(t *testing.T) bridgedFixture {
				x := newBridgedFixture(t, engine, time.Now().Add(24*time.Hour))
				installed := x.request
				installed.Target = x.a.Identity
				booted, err := upgradegate.RunSignedGateProcessFixture(t, installed, x.a.Material.Compatibility)
				if err != nil {
					t.Fatal(err)
				}
				upgradegate.SeedStaleConfigurationForTest(t, x.cfg, booted, x.request.RootKey)
				return x
			}
			t.Run("restored", func(t *testing.T) {
				x := install(t)
				upgradegate.ExecForTest(t, x.cfg, "UPDATE self_config_binding SET suspended=TRUE")
				upgradegate.ExecForTest(t, x.cfg, publishAhead)
				restored, err := upgradegate.ReconcileRestoredStoreForTest(t, x.cfg)
				if err != nil || restored.Pending.Phase != upgrade.RestoreRequired {
					t.Fatalf("restore: %v", err)
				}
				_, recipient, err := backup.GenerateIdentity()
				if err != nil {
					t.Fatal(err)
				}
				cfg := &config.Config{Store: config.Datastore{Engine: config.Engine(engine), Path: x.cfg.Path, DSN: x.cfg.DSN}, BackupRecipients: []string{recipient}}
				cfg.Upgrade.RevocationCheck, cfg.Upgrade.StateDirectory = "off", t.TempDir()
				trust := app.TrustContext{BundleDirectory: x.request.BundleDirectory, Pinned: x.f.Pinned, Target: x.b.Identity, OperatorPin: x.operator, InstalledRoot: x.before.ReleaseRootDigest}
				if err := app.RunUpgradeBackup(t.Context(), cfg, []string{"upgrade-export", "--out", t.TempDir(), "--json"}, new(bytes.Buffer), trust); err != nil {
					t.Fatalf("the export that proves a restored store was refused: %v", err)
				}
				// The evidence is from before the restore, so the gate must get as far as refusing that.
				request := x.request
				request.Target, request.Evidence = x.b.Identity, x.evidence(t)
				if _, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility); err == nil || strings.Contains(err.Error(), "Apply") {
					t.Fatalf("a restored store was asked for an Apply: %v", err)
				}
				// Its proof asks before the backup: this release would refuse it on every try,
				// after the schema write. It reads the saved configuration and changes nothing.
				read := false
				seen := func(_ context.Context, projection *upgrade.CandidateConfiguration, _ map[string]string) error {
					read = projection != nil
					return nil
				}
				if err := upgradegate.CheckRestoredConfiguration(t.Context(), x.cfg, x.request.RootKey, seen); err == nil || !strings.Contains(err.Error(), "restore a backup from before that change") || !read {
					t.Fatalf("proof of a backup that waits for an Apply: %v, saved configuration read: %t", err, read)
				}
				if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(restored) {
					t.Fatalf("the check changed the restored store: %v", err)
				}
				upgradegate.ExecForTest(t, x.cfg, "DELETE FROM snapshots WHERE id='ahead'")
				if err := upgradegate.CheckRestoredConfiguration(t.Context(), x.cfg, x.request.RootKey, seen); err != nil {
					t.Fatalf("proof of an applied configuration: %v", err)
				}
				hybrid := errors.New("saved policy refused")
				if err := upgradegate.CheckRestoredConfiguration(t.Context(), x.cfg, x.request.RootKey, func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error { return hybrid }); !errors.Is(err, hybrid) {
					t.Fatalf("the check of the saved policy was ignored: %v", err)
				}
				// The shared check never read a restored store, and still says only that.
				if _, err := upgradegate.CheckSourceConfiguration(t.Context(), x.cfg, bytes.Clone(x.request.RootKey), nil); err == nil || !strings.Contains(err.Error(), "unavailable in the current upgrade phase") {
					t.Fatalf("shared check of a restored store: %v", err)
				}
			})
			t.Run("started", func(t *testing.T) {
				x := install(t)
				request := x.request
				request.Mode, request.Target, request.Evidence = upgradegate.Migrate, x.b.Identity, x.evidence(t)
				if err := upgradegate.InterruptSignedGateFixtureAfterPrepare(t, request, x.b.Material.Compatibility); !errors.Is(err, upgradegate.ErrFixtureInterrupted) {
					t.Fatal(err)
				}
				upgradegate.ExecForTest(t, x.cfg, publishAhead)
				if result, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility); err != nil || !result.SchemaOnly {
					t.Fatalf("a started upgrade was refused: %v", err)
				}
			})
		})
	}
}
