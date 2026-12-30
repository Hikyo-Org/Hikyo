//go:build darwin || linux

package app

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/config"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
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
	untouched := func(name string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got %v, want %q", name, err, want)
		}
		if _, err := upgrade.InspectControl(t.Context(), backupGateConfig(target)); !errors.Is(err, upgrade.ErrAbsent) {
			t.Fatalf("%s: the target was written: %v", name, err)
		}
		entries, err := os.ReadDir(host.Upgrade.StateDirectory)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".lock") {
				t.Fatalf("%s: the state directory was written: %s", name, entry.Name())
			}
		}
	}
	untouched("no custody", restore(host), "it is not the state directory of this installation")
	foreign := host
	foreign.Upgrade.StateDirectory = filepath.Join(keys, "foreign")
	if err := os.Mkdir(foreign.Upgrade.StateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := upgradegate.InstallLegacyOperator(t.Context(), foreign.Upgrade.StateDirectory, "ins_00000000000000000000000000000000", vault.PublicKey(), 0); err != nil {
		t.Fatal(err)
	}
	untouched("custody of another installation", restore(foreign), "different installation; nothing was restored")
	other := host
	other.Upgrade.OperatorPublicKeyFile = keep("other.pub", trustfixture.New(t).PrimaryPublic)
	untouched("another operator key", restore(other, "--custody", bundle), upgradegate.ErrOperatorKeyDiffers.Error())
	broken := keep("broken.json", append(bytes.Clone(raw), '{'))
	untouched("a damaged bundle", restore(host, "--custody", broken), "not a custody bundle")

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

	rotate := func(cfg config.Config, current []byte) *trustfixture.Fixture {
		t.Helper()
		next := trustfixture.New(t)
		statement := breakGlassRotation(t, cfg, current, next.PrimaryPublic)
		args := []string{"rotate", "--local-break-glass", "--root-key-file", keep("root-key", []byte(hex.EncodeToString(fixture.Root))),
			"--statement", keep("rotation.json", statement), "--signature", keep("rotation.sigstore.json", trustfixture.Sign(t, next.PrimarySigner, statement)), "--new-public-key", keep("next.pub", next.PrimaryPublic)}
		if err := RunUpgradeOperator(t.Context(), &cfg, args, io.Discard); err != nil {
			t.Fatalf("rotate to an own operator key: %v", err)
		}
		return next
	}

	// An unattended installation has its operator key only in the vault, and no
	// command signs with it. With the root key the operator puts an own key in its
	// place, and goes on as a manual installation.
	manual := host
	target = upgradeDrillDatabase(t, store.Engine(cfg.Store.Engine))
	manual.Store.Path, manual.Store.DSN = target.Path, target.DSN
	manual.Upgrade.OperatorPublicKeyFile = filepath.Join(fixture.Directory, "operator.pub")
	manual.Upgrade.EvidenceDirectory, manual.Upgrade.CiphertextPath = "", ""
	manual.Upgrade.StateDirectory = filepath.Join(keys, "manual")
	if err := os.Mkdir(manual.Upgrade.StateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := restore(manual, "--custody", bundle); err != nil {
		t.Fatalf("restore as a manual installation: %v", err)
	}
	own := rotate(manual, vault.PublicKey())
	restoreEvidenceSignedBy(t, &manual, vault.Recipient(), vault.BackupUnlock(), fixture.Root, own.PrimaryPublic, func(raw []byte) []byte {
		return trustfixture.Sign(t, own.PrimarySigner, raw)
	})
	refusedUntilStarted(manual)

	// The backup from before that rotation is older than the custody. The restore
	// writes the data and stops, and the same rotation is the way on.
	target = upgradeDrillDatabase(t, store.Engine(cfg.Store.Engine))
	manual.Store.Path, manual.Store.DSN = target.Path, target.DSN
	manual.Upgrade.EvidenceDirectory, manual.Upgrade.CiphertextPath = "", ""
	if err := restore(manual); err == nil || !strings.Contains(err.Error(), "predates durable operator epoch floor") {
		t.Fatalf("restore of a backup from before the rotation: %v", err)
	}
	rotate(manual, own.PrimaryPublic)
}
