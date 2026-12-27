package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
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
