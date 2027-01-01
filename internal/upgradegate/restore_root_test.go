package upgradegate_test

import (
	"encoding/base64"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

func restoreRootBinary(t *testing.T, pinned releasetrust.PinnedTrust, claim []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "restore.test")
	const pkg = "github.com/Hikyo-Org/hikyo/internal/buildcompat."
	flags := "-w -X " + pkg + "encodedTrustRoot=" + base64.StdEncoding.EncodeToString(pinned.Root) +
		" -X " + pkg + "encodedRecoveryPublicKey=" + base64.StdEncoding.EncodeToString(pinned.RecoveryPublicKey) +
		" -X " + pkg + "encodedDeclaration=" + base64.StdEncoding.EncodeToString(claim) +
		" -X " + pkg + "declarationSHA256=" + string(releaseidentity.Hash(claim))
	if out, err := exec.CommandContext(t.Context(), "go", "test", "-c", "-ldflags", flags, "-o", path, "../app").CombinedOutput(); err != nil {
		t.Fatalf("build signed operator: %v\n%s", err, out)
	}
	return path
}

// A release that changes the root never restores a backup of the release before
// it: restored state keeps its recorded root (release-root-transition ADR). It
// refuses before writing, and the writing release still restores.
func TestRestoreAcrossARootChange(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			x := newBridgedRouteFixture(t, engine, time.Now().Add(24*time.Hour), false, true)
			writer := restoreRootBinary(t, x.installedRoot.Pinned, x.installedReleases[0].Material.Compatibility)
			newer := restoreRootBinary(t, x.f.Pinned, x.b.Material.Compatibility)
			identity, recipient, err := backup.GenerateIdentity()
			if err != nil {
				t.Fatal(err)
			}
			work := t.TempDir()
			identityPath, operatorPath := filepath.Join(work, "identity"), filepath.Join(work, "operator.pub")
			if err := os.WriteFile(identityPath, []byte(identity), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(operatorPath, x.installedRoot.PrimaryPublic, 0600); err != nil {
				t.Fatal(err)
			}
			run := func(binary string, store config.Datastore, bundle string, args ...string) (string, error) {
				t.Helper()
				raw, err := json.Marshal(struct {
					Config config.Config
					Args   []string
				}{config.Config{Store: store, BackupRecipients: []string{recipient}, Upgrade: config.UpgradeConfiguration{StateDirectory: x.request.StateDirectory, BundleDirectory: bundle, OperatorPublicKeyFile: operatorPath}}, args})
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(t.TempDir(), "child.json")
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
				command := exec.CommandContext(t.Context(), binary, "-test.run=^TestRestoreRootChild$")
				command.Env = append(os.Environ(), "HIKYO_RESTORE_ROOT_CHILD="+path)
				out, err := command.CombinedOutput()
				return string(out), err
			}
			datastore := func() config.Datastore {
				c := upgradegate.GateStoreForProcessTest(t, releaseidentity.Engine(engine))
				return config.Datastore{Engine: config.Engine(c.Engine), Path: c.Path, DSN: c.DSN}
			}
			source := config.Datastore{Engine: config.Engine(engine), Path: x.cfg.Path, DSN: x.cfg.DSN}
			destination := t.TempDir()
			if out, err := run(writer, source, x.installedBundle, "export", "--out", destination); err != nil {
				t.Fatalf("export: %v\n%s", err, out)
			}
			archives, err := filepath.Glob(filepath.Join(destination, "*.age"))
			if err != nil || len(archives) != 1 {
				t.Fatalf("expected one archive: %v %v", archives, err)
			}
			restore := []string{"run", "--from", archives[0], "--identity-file", identityPath}

			refused := datastore()
			out, err := run(newer, refused, x.request.BundleDirectory, restore...)
			t.Logf("newer release, new root: err=%v\n%s", err, out)
			if err == nil || !strings.Contains(out, "release that wrote it") {
				t.Fatalf("a restore under another root must be refused: %v", err)
			}
			if engine == releaseidentity.SQLite {
				if _, err := os.Stat(refused.Path); !os.IsNotExist(err) {
					t.Fatalf("the refused restore wrote the target: %v", err)
				}
			} else {
				inspected, err := upgrade.Inspect(t.Context(), upgrade.Config{Engine: engine, DSN: refused.DSN}, releaseidentity.MigrationManifest{Engine: engine, Entries: []releaseidentity.Migration{}})
				if err != nil || inspected.Genesis != releaseidentity.FreshGenesisV1 {
					t.Fatalf("the refused restore wrote the target: %+v %v", inspected, err)
				}
			}
			if out, err := run(writer, datastore(), x.installedBundle, restore...); err != nil {
				t.Fatalf("the writing release must restore its backup: %v\n%s", err, out)
			}
		})
	}
}
