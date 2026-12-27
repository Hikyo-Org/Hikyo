package app

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

// A host with another release trust must refuse before it publishes anything;
// a half-restored target cannot be restored into again (#1791).
func TestRestoreRefusesAnotherReleaseTrustBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			source := upgradeDrillDatabase(t, engine)
			_, material := gatefixture.PrepareWithMaterial(t, backupGateConfig(source), store.MigrationsFS, "migrations/"+string(engine), bytes.Repeat([]byte{61}, 32))
			identity, recipient, err := backup.GenerateIdentity()
			if err != nil {
				t.Fatal(err)
			}
			identityPath := filepath.Join(t.TempDir(), "identity")
			if err := os.WriteFile(identityPath, []byte(identity), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := backupTargetConfig(&config.Config{Dev: true, BackupRecipients: []string{recipient},
				Upgrade: config.UpgradeConfiguration{StateDirectory: filepath.Dir(filepath.Dir(material.Directory))}}, source)
			destination := t.TempDir()
			if err := RunBackup(t.Context(), cfg, quietLogger(), []string{"export", "--out", destination}, io.Discard, nil, nil); err != nil {
				t.Fatal(err)
			}
			archives, err := filepath.Glob(filepath.Join(destination, "*.age"))
			if err != nil || len(archives) != 1 {
				t.Fatalf("expected one archive: %v, %v", archives, err)
			}
			target := upgradeDrillDatabase(t, engine)
			// Another development state directory has its own release root.
			other := backupTargetConfig(cfg, target)
			other.Upgrade.StateDirectory, err = filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(other.Upgrade.StateDirectory, 0700); err != nil {
				t.Fatal(err)
			}
			args := []string{"run", "--from", archives[0], "--identity-file", identityPath}
			err = RunRestore(t.Context(), other, quietLogger(), args, io.Discard, nil, nil)
			if err == nil || !strings.Contains(err.Error(), "release trust differs") || !strings.Contains(err.Error(), "HIKYO_UPGRADE_STATE_DIR") {
				t.Fatalf("other release trust: %v", err)
			}
			if engine == store.EngineSQLite {
				// Not even the staged copy the check reads may stay behind.
				if left, err := filepath.Glob(target.Path + "*"); err != nil || len(left) != 0 {
					t.Fatalf("refused restore left %v %v", left, err)
				}
				if _, err := os.Stat(target.Path); !os.IsNotExist(err) {
					t.Fatalf("refused restore wrote the target: %v", err)
				}
			} else {
				inspected, err := upgrade.Inspect(t.Context(), backupGateConfig(target), releaseidentity.MigrationManifest{Engine: releaseidentity.Postgres, Entries: []releaseidentity.Migration{}})
				if err != nil || inspected.Genesis != releaseidentity.FreshGenesisV1 {
					t.Fatalf("refused restore wrote the target: %+v %v", inspected, err)
				}
			}
			// The same target takes the archive with the matching trust.
			if err := RunRestore(t.Context(), backupTargetConfig(cfg, target), quietLogger(), args, io.Discard, nil, nil); err != nil {
				t.Fatalf("matching release trust: %v", err)
			}
		})
	}
}
