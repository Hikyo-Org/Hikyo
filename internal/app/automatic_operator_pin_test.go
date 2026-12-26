package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecustody"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

func TestAutomaticCustodyRefusesAKeyTheInstallationDoesNotPin(t *testing.T) {
	t.Parallel()
	root := bytes.Repeat([]byte{46}, 32)
	source := upgradeDrillDatabase(t, store.EngineSQLite)
	_, _ = gatefixture.PrepareTemplate(t, backupGateConfig(source), store.MigrationsFS, "migrations/sqlite", root)
	installed := automaticStore{backupGateConfig(source)}
	state, err := installed.Control(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	legacy := automaticStore{upgrade.Config{Engine: installed.config.Engine, Path: upgradeDrillDatabase(t, store.EngineSQLite).Path}}

	for _, test := range []struct {
		name          string
		database      automaticStore
		vault, pinned bool
		ownKey        bool
		unbound       bool
		epochs        int64
		want          string
	}{
		{name: "vault key is pinned", database: installed, vault: true, pinned: true},
		{name: "operator holds the pinned key and no vault exists", database: installed, pinned: true, ownKey: true, want: "manual procedure"},
		{name: "operator holds the pinned key and an unused vault exists", database: installed, vault: true, pinned: true, ownKey: true, want: "manual procedure"},
		{name: "state directory is elsewhere", database: installed, vault: true, want: "check installation_directory"},
		{name: "database is older than the pin", database: installed, vault: true, pinned: true, epochs: 1, want: "predates"},
		{name: "source without a ledger creates its vault", database: legacy},
		{name: "source without a ledger pins the operator's own key", database: legacy, pinned: true, ownKey: true, want: "manual procedure"},
		{name: "source without a ledger pins the vault key", database: legacy, vault: true, pinned: true},
		{name: "source without a ledger was interrupted while pinning the vault key", database: legacy, vault: true, pinned: true, unbound: true},
		{name: "installed release has an unbound pin", database: installed, vault: true, pinned: true, unbound: true, want: "not bound"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Custody refuses symlinked paths, which the macOS temporary directory has.
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			c := hostupgrade.Config{CustodyDirectory: filepath.Join(base, "keys"), InstallationDirectory: filepath.Join(base, "installation")}
			if err := os.Mkdir(c.InstallationDirectory, 0o700); err != nil {
				t.Fatal(err)
			}
			public := trustfixture.New(t).PrimaryPublic
			if test.vault {
				vault, err := upgradecustody.CreateLocal(c.CustodyDirectory, root, state.InstanceID)
				if err != nil {
					t.Fatal(err)
				}
				if !test.ownKey {
					public = vault.PublicKey()
				}
				vault.Close()
			}
			if test.pinned {
				if _, err := upgradegate.InstallLegacyOperator(t.Context(), c.InstallationDirectory, state.InstanceID, public, state.RestoreEpoch+test.epochs); err != nil {
					t.Fatal(err)
				}
			}
			if test.unbound {
				path := filepath.Join(c.InstallationDirectory, "operator-custody.json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, bytes.Replace(raw, []byte(state.InstanceID), nil, 1), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			vault, err := openPinnedAutomaticCustody(t.Context(), test.database, c, os.Geteuid(), func() (*upgradecustody.Vault, error) {
				if _, err := os.Lstat(filepath.Join(c.CustodyDirectory, "operator.age")); os.IsNotExist(err) {
					return upgradecustody.CreateLocal(c.CustodyDirectory, root, state.InstanceID)
				}
				return upgradecustody.OpenLocal(c.CustodyDirectory, root, state.InstanceID)
			})
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				vault.Close()
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want a refusal naming %q", err, test.want)
			}
			if _, err := os.Lstat(filepath.Join(c.CustodyDirectory, "operator.age")); !test.vault && !os.IsNotExist(err) {
				t.Fatal("the refusal left a vault whose key the installation does not pin", err)
			}
		})
	}
}
