package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// A refused input must leave no enrollment behind: it pins the exact image, so
// the operator could otherwise not correct it with a newer one.
func TestRefusedUnattendedFirstStartLeavesNoEnrollment(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	values := map[string]string{"HIKYO_DB": "sqlite:" + filepath.Join(t.TempDir(), "hikyo.db"), "HIKYO_EXTERNAL_ORIGIN": "https://hikyo.example.com"}
	cfg, _, err := config.Load("server", nil, func(key string) string { return values[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TLSCertFile, cfg.TLSKeyFile = filepath.Join(directory, "missing.crt"), filepath.Join(directory, "missing.key")
	for range 2 {
		err = runPreparedUnattended(t.Context(), cfg, UnattendedUpgradeOptions{}, directory, nil, releasetrust.PinnedTrust{}, nil, nil, selfupdate.PreparedNightly{})
		if err == nil || !strings.Contains(err.Error(), "HIKYO_TLS_CERT_FILE") {
			t.Fatalf("refusal lost its reason: %v", err)
		}
		if entries, readErr := os.ReadDir(directory); readErr != nil || len(entries) != 0 {
			t.Fatalf("refused first start wrote %v %v", entries, readErr)
		}
	}
}

// A newer image against a stuck first enrollment names the reset only for the
// datastore that enrollment started on.
func TestNewerImageNamesTheResetOnlyForItsOwnEnrollment(t *testing.T) {
	t.Parallel()
	cfg := devConfig(t)
	if err := RunMigrate(t.Context(), cfg, testLogger()); err != nil {
		t.Fatal(err)
	}
	var stuck upgrade.State
	database := upgrade.Config{Engine: "sqlite", Path: cfg.Store.Path}
	if err := upgrade.WithLock(t.Context(), database, func(session *upgrade.Session) error {
		state, err := session.Read(t.Context())
		if err != nil {
			return err
		}
		stuck, err = session.Advance(t.Context(), state, upgrade.RestoreRequired)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	newer := stuck.Pending.Target
	newer.Version = "99.0.0"
	other := stuck.Pending.Target
	other.ManifestSHA256 = releaseidentity.Hash([]byte("another enrollment"))
	for name, enrolled := range map[string]releaseidentity.Identity{"own": stuck.Pending.Target, "another": other} {
		directory := t.TempDir()
		public := []byte("operator")
		if err := os.WriteFile(filepath.Join(directory, "operator.pub"), public, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeUnattendedEnrollment(filepath.Join(directory, "enrollment.json"), unattendedEnrollment{Format: "hikyo.unattended-enrollment/v1", Target: enrolled, Operator: releaseidentity.Hash(public)}); err != nil {
			t.Fatal(err)
		}
		err := runPreparedUnattended(t.Context(), cfg, UnattendedUpgradeOptions{}, directory, nil, releasetrust.PinnedTrust{}, nil, nil, selfupdate.PreparedNightly{Identity: newer})
		if err == nil || errors.Is(err, upgradegate.ErrNeverStarted) != (name == "own") {
			t.Fatalf("%s enrollment: %v", name, err)
		}
	}
}
