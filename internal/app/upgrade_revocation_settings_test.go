//go:build darwin || linux

package app

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/configrollout"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// revocationContact is what one revocation check would use: no address means no network.
type revocationContact struct{ address, proxy string }

func contactOf(t *testing.T, cfg *config.Config) revocationContact {
	t.Helper()
	var got revocationContact
	previous := newRevocationFetcher
	newRevocationFetcher = func(address string, proxy func(*http.Request) (*url.URL, error)) (bridgerevocation.Fetcher, error) {
		got.address = address
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://github.com/recovery-revocations.json", nil)
		if err != nil {
			return nil, err
		}
		resolved, err := proxy(request)
		if resolved != nil {
			got.proxy = resolved.String()
		}
		return unreachableFetcher{}, err
	}
	defer func() { newRevocationFetcher = previous }()
	if _, err := bridgeRevocation(cfg)(t.Context(), trustfixture.New(t).Snapshot(t)); err != nil {
		t.Fatal(err)
	}
	return got
}

// An enrolled upgrade keeps the revocation settings the operator set, each on its own, and
// nothing else: with none set the check stays online at the default address.
func TestEnrolledUpgradeKeepsOnlyTheRevocationSettingsTheOperatorSet(t *testing.T) {
	proxy := &config.ProxySettings{HTTPS: "http://configured-proxy.invalid:3128"}
	for name, tc := range map[string]struct {
		set  config.UpgradeConfiguration
		want revocationContact
	}{
		"nothing set": {config.UpgradeConfiguration{}, revocationContact{address: bridgerevocation.DefaultURL}},
		"online":      {config.UpgradeConfiguration{RevocationCheck: "online"}, revocationContact{address: bridgerevocation.DefaultURL}},
		"off":         {config.UpgradeConfiguration{RevocationCheck: "off"}, revocationContact{}},
		"mirror":      {config.UpgradeConfiguration{RevocationURL: "https://mirror.invalid/r"}, revocationContact{address: "https://mirror.invalid/r"}},
		"proxy":       {config.UpgradeConfiguration{RevocationProxy: proxy}, revocationContact{address: bridgerevocation.DefaultURL, proxy: proxy.HTTPS}},
	} {
		t.Run(name, func(t *testing.T) {
			next := selectedUpgradeConfiguration(&config.Config{Upgrade: tc.set}, configrollout.UpgradeCustodySource{StateDirectory: t.TempDir()})
			// A nil proxy means the process environment; an empty one would switch that off.
			if (next.Upgrade.RevocationProxy == nil) != (tc.set.RevocationProxy == nil) {
				t.Fatalf("revocation proxy = %+v, want %+v", next.Upgrade.RevocationProxy, tc.set.RevocationProxy)
			}
			if next.Upgrade.RevocationProxy == nil {
				next.Upgrade.RevocationProxy = &config.ProxySettings{} // keep this machine's environment out of the rest
			}
			if got := contactOf(t, next); got != tc.want {
				t.Fatalf("the check contacts %+v, want %+v", got, tc.want)
			}
		})
	}
	// A typo is not a default: the route that needs the check is refused.
	bad := selectedUpgradeConfiguration(&config.Config{Upgrade: config.UpgradeConfiguration{RevocationCheck: "of"}}, configrollout.UpgradeCustodySource{StateDirectory: t.TempDir()})
	if _, err := bridgeRevocation(bad)(t.Context(), trustfixture.New(t).Snapshot(t)); err == nil {
		t.Fatal("an invalid check setting was accepted")
	}
}

// `off` really switches the check off for an enrolled upgrade, and only that: the stored
// revocation still refuses the bridge, and so does its expiry.
func TestEnrolledUpgradeWithTheCheckOffStillRefusesAStoredRevocation(t *testing.T) {
	previous := newRevocationFetcher
	newRevocationFetcher = func(string, func(*http.Request) (*url.URL, error)) (bridgerevocation.Fetcher, error) {
		t.Error("off must not build a fetcher")
		return unreachableFetcher{}, nil
	}
	t.Cleanup(func() { newRevocationFetcher = previous })
	f := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	source := upgradecompat.InstalledSource{Identity: f.source.Source, Migrations: migrations, SchemaSHA256: f.source.SchemaDigest}
	plan := func(notAfter time.Time, revoked bool) error {
		directory, pinned, target, _, _ := bridgedBundle(t, source, notAfter)
		state := t.TempDir()
		if revoked {
			raw, err := os.ReadFile(filepath.Join(directory, "revocations", "bridge-revocations-store.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, "bridge-revocations-store.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		next := selectedUpgradeConfiguration(offConfig("/replaced-by-the-selection"), configrollout.UpgradeCustodySource{StateDirectory: state})
		bundle, err := loadGuardedBundle(t.Context(), next, directory, pinned, releaseidentity.SnapshotFloor{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = bundle.Plan(source, target)
		return err
	}
	if err := plan(time.Now().Add(24*time.Hour), false); err != nil {
		t.Fatalf("a live bridge under off: %v", err)
	}
	if err := plan(time.Now().Add(24*time.Hour), true); err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
		t.Fatalf("a stored revocation under off: %v", err)
	}
	if err := plan(time.Now().Add(-24*time.Hour), false); err == nil || !strings.Contains(err.Error(), "no authenticated upgrade route") {
		t.Fatalf("an expired bridge under off: %v", err)
	}
}
