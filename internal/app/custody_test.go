//go:build darwin || linux

package app

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecustody"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// lostHostChild replaces the host of an admitted production installation by an
// empty one: a new database, a new state directory, and only what the guide says
// to keep. It runs in a binary linked to the signed release claim.
func lostHostChild(t *testing.T, cfg config.Config, fixture unattendedChildFixture) {
	t.Helper()
	before, err := upgrade.InspectControl(t.Context(), backupGateConfig(storeConfig(&cfg)))
	if err != nil {
		t.Fatal(err)
	}
	vault, err := upgradecustody.OpenLocal(filepath.Join(fixture.Directory, "custody"), fixture.Root, before.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	archive := runRestoreExport(t, &cfg, "export", vault.Recipient())
	bundle := filepath.Join(t.TempDir(), "custody.json")
	export := func(cfg config.Config, path string) (string, error) {
		var out strings.Builder
		err := RunBackup(t.Context(), &cfg, testLogger(), []string{"custody-export", "--out", path}, &out, nil, nil)
		return out.String(), err
	}
	// The first start after a restore or a rotation raises the generation again, so
	// a bundle from before it would be refused with every later archive.
	refusedUntilStarted := func(cfg config.Config) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "custody.json")
		if _, err := export(cfg, path); err == nil || !strings.Contains(err.Error(), "not in a healthy admitted state") {
			t.Fatalf("custody export before the first start: %v", err)
		}
		if _, err := databaseGate(t.Context(), &cfg, fixture.Root, upgradegate.Boot); err != nil {
			t.Fatalf("start with fresh evidence: %v", err)
		}
		if _, err := export(cfg, path); err != nil {
			t.Fatalf("custody export after the first start: %v", err)
		}
	}
	said, err := export(cfg, bundle)
	if err != nil || !strings.Contains(said, "It holds no secret") || !strings.Contains(said, "the operator pin") || !strings.Contains(said, fixture.Directory) {
		t.Fatalf("custody export: %q %v", said, err)
	}
	raw, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := export(cfg, bundle); err == nil {
		t.Fatal("custody export replaced an existing file")
	}
	if again, err := os.ReadFile(bundle); err != nil || !bytes.Equal(again, raw) {
		t.Fatalf("a refused export changed the bundle: %v", err)
	}

	// The backup identity and the operator's public key come from their own custody.
	keys := t.TempDir()
	keep := func(name string, raw []byte) string {
		path := filepath.Join(keys, name)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	identity := keep("identity", []byte(vault.BackupUnlock().Identity))
	host := cfg
	host.Upgrade.Unattended = false // the guide: go on as a manual installation
	target := upgradeDrillDatabase(t, store.Engine(cfg.Store.Engine))
	host.Store.Path, host.Store.DSN = target.Path, target.DSN
	host.Upgrade.OperatorPublicKeyFile = keep("operator.pub", vault.PublicKey())
	host.Upgrade.StateDirectory = filepath.Join(keys, "state")
	if err := os.Mkdir(host.Upgrade.StateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	restore := func(cfg config.Config, more ...string) error {
		return RunRestore(t.Context(), &cfg, testLogger(), append([]string{"run", "--from", archive, "--identity-file", identity}, more...), io.Discard, nil, nil)
	}
	if fixture.Operator == "lost-unattended-host" {
		rotate := func(cfg config.Config) *trustfixture.Fixture {
			t.Helper()
			next := trustfixture.New(t)
			public, unsigned := keep("next.pub", next.PrimaryPublic), filepath.Join(t.TempDir(), "rotation.json")
			var said strings.Builder
			operator := func(args ...string) error {
				return RunUpgradeOperator(t.Context(), &cfg, append(args, "--new-public-key", public), &said)
			}
			if err := operator("statement", "--local-break-glass", "--out", unsigned); err != nil || !strings.Contains(said.String(), "with the new operator key") || !strings.Contains(said.String(), " --local-break-glass --root-key-file PATH\n") {
				t.Fatalf("write the rotation statement: %q %v", said.String(), err)
			}
			statement, err := os.ReadFile(unsigned)
			if err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(unsigned); err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("mode of the statement: %v %v", info, err)
			}
			if err := operator("statement", "--local-break-glass", "--out", unsigned); !errors.Is(err, os.ErrExist) {
				t.Fatalf("the statement replaced an existing file: %v", err)
			}
			if err := operator("rotate", "--local-break-glass", "--root-key-file", keep("root-key", []byte(hex.EncodeToString(fixture.Root))),
				"--statement", unsigned, "--signature", keep("rotation.sigstore.json", trustfixture.Sign(t, next.PrimarySigner, statement))); err != nil {
				t.Fatalf("rotate to an own operator key: %v", err)
			}
			return next
		}

		// An unattended installation has its operator key only in the vault, and no
		// command signs with it. With the root key the operator puts an own key in its
		// place, and goes on as a manual installation.
		host.Upgrade.OperatorPublicKeyFile = filepath.Join(fixture.Directory, "operator.pub")
		if err := restore(host, "--custody", bundle); err != nil {
			t.Fatalf("restore as a manual installation: %v", err)
		}
		own := rotate(host)
		// The prior key signs an ordinary rotation, and the printed command takes any path.
		var said strings.Builder
		spaced := filepath.Join(t.TempDir(), "my rotation.json")
		if err := RunUpgradeOperator(t.Context(), &host, []string{"statement", "--new-public-key", keep("my next.pub", trustfixture.New(t).PrimaryPublic), "--out", spaced}, &said); err != nil ||
			!strings.Contains(said.String(), "with the prior operator key") || strings.Contains(said.String(), "--local-break-glass") ||
			!strings.Contains(said.String(), "written to "+spaced+".") || !strings.Contains(said.String(), "--statement '"+spaced+"' --signature FILE --new-public-key '"+filepath.Join(keys, "my next.pub")+"'\n") {
			t.Fatalf("a statement for the prior key: %q %v", said.String(), err)
		}
		restoreEvidenceSignedBy(t, &host, vault.Recipient(), vault.BackupUnlock(), fixture.Root, own.PrimaryPublic, func(raw []byte) []byte {
			return trustfixture.Sign(t, own.PrimarySigner, raw)
		})
		refusedUntilStarted(host)

		// The backup from before that rotation is older than the custody. A drill of it
		// says nothing about this installation, which is fine.
		var report service.DrillReport
		_, err := runDrillSteps(t.Context(), &host, upgradeDrillDatabase(t, store.Engine(cfg.Store.Engine)), archive,
			vault.BackupUnlock(), fixture.Root, "", domain.Scope{}, &report)
		if err == nil || errors.Is(err, upgradegate.ErrBeforeOperatorRotation) || !strings.Contains(err.Error(), "the installation itself is not affected") || report.FailedStep != "admission" {
			t.Fatalf("drill of a backup from before the rotation: %q %v", report.FailedStep, err)
		}

		// The restore writes the data and says that the same rotation is the way on.
		target = upgradeDrillDatabase(t, store.Engine(cfg.Store.Engine))
		host.Store.Path, host.Store.DSN = target.Path, target.DSN
		host.Upgrade.EvidenceDirectory, host.Upgrade.CiphertextPath = "", ""
		if err := restore(host); !errors.Is(err, upgradegate.ErrBeforeOperatorRotation) || !strings.Contains(err.Error(), "the data is restored, do not restore it again") || !strings.Contains(err.Error(), "--local-break-glass") {
			t.Fatalf("restore of a backup from before the rotation: %v", err)
		}
		if err := RunUpgradeOperator(t.Context(), &host, []string{"statement", "--new-public-key", keep("other.pub", trustfixture.New(t).PrimaryPublic), "--out", filepath.Join(keys, "prior-key.json")}, io.Discard); err == nil || !strings.Contains(err.Error(), "break-glass") {
			t.Fatalf("a statement for the prior key after such a restore: %v", err)
		}
		rotate(host)
		return
	}
	// held is what a state directory holds, without the lock files.
	held := func(directory string) map[string]string {
		t.Helper()
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".lock") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(directory, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			files[entry.Name()] = string(raw)
		}
		return files
	}
	refused := func(name string, cfg config.Config, want string, more ...string) {
		t.Helper()
		before := held(cfg.Upgrade.StateDirectory)
		err := restore(cfg, more...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got %v, want %q", name, err, want)
		}
		if _, err := upgrade.InspectControl(t.Context(), backupGateConfig(target)); !errors.Is(err, upgrade.ErrAbsent) {
			t.Fatalf("%s: the target was written: %v", name, err)
		}
		if after := held(cfg.Upgrade.StateDirectory); !maps.Equal(before, after) {
			t.Fatalf("%s: the state directory was written: %v, before %v", name, slices.Collect(maps.Keys(after)), slices.Collect(maps.Keys(before)))
		}
	}
	refused("no custody", host, "it is not the state directory of this installation")
	foreign := host
	foreign.Upgrade.StateDirectory = filepath.Join(keys, "foreign")
	if err := os.Mkdir(foreign.Upgrade.StateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := upgradegate.InstallLegacyOperator(t.Context(), foreign.Upgrade.StateDirectory, "ins_00000000000000000000000000000000", vault.PublicKey(), 0); err != nil {
		t.Fatal(err)
	}
	refused("custody of another installation", foreign, "different installation; nothing was restored")
	other := host
	other.Upgrade.OperatorPublicKeyFile = keep("other.pub", trustfixture.New(t).PrimaryPublic)
	refused("another operator key", other, upgradegate.ErrOperatorKeyDiffers.Error(), "--custody", bundle)
	broken := keep("broken.json", append(bytes.Clone(raw), '{'))
	refused("a damaged bundle", host, "not a custody bundle", "--custody", broken)

	if err := restore(host, "--custody", bundle); err != nil {
		t.Fatalf("restore on the new host: %v", err)
	}
	restored, err := upgrade.InspectControl(t.Context(), backupGateConfig(target))
	if err != nil || restored.InstanceID != before.InstanceID || restored.RestoreEpoch <= before.RestoreEpoch {
		t.Fatalf("restored installation: %+v %v", restored, err)
	}
	// From here a new host is an installation after any other restore: it starts
	// with fresh evidence from the operator key, and only with that.
	if _, err := databaseGate(t.Context(), &host, fixture.Root, upgradegate.Boot); err == nil {
		t.Fatal("the new host started without fresh evidence")
	}
	restoreEvidenceSignedBy(t, &host, vault.Recipient(), vault.BackupUnlock(), fixture.Root, vault.PublicKey(), func(raw []byte) []byte {
		signed, err := vault.SignAttestation(raw, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return signed
	})
	refusedUntilStarted(host)
}
