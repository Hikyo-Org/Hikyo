//go:build darwin || linux

package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/securitymaintenance"
)

// repairRun records one call of a repair policy.
type repairRun struct {
	handed  bool
	err     error
	logLine string
}

func runRepair(t *testing.T, repair func([]string, func() ([]string, error)) error) repairRun {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	var run repairRun
	files := []string{"/srv/service/bridge-revocations-store.json", "/srv/service/.bridge-revocations.lock"}
	run.err = repair(files, func() ([]string, error) { run.handed = true; return files, nil })
	run.logLine = logs.String()
	return run
}

// The native security service, unattended, hands root's files over without asking and logs it.
func TestTheNativeSecurityServiceRepairsRootsFilesUnattended(t *testing.T) {
	host := &nativeDriverHost{configuration: hostupgrade.Config{StateDirectory: t.TempDir(), InstallationDirectory: t.TempDir(), User: "hikyo", Group: "hikyo"}}
	for name, repair := range map[string]func([]string, func() ([]string, error)) error{
		"staging half": nativeSecurityRevocationGuard(host).Upgrade.RevocationPeer.Repair,
		"hikyo upgrade with --maintenance-source": serviceFileRepair(true, nil, "hikyo:hikyo"),
	} {
		if repair == nil {
			t.Fatalf("%s: no repair", name)
		}
		run := runRepair(t, repair)
		if run.err != nil || !run.handed || !strings.Contains(run.logLine, "/srv/service/bridge-revocations-store.json /srv/service/.bridge-revocations.lock") || !strings.Contains(run.logLine, "owner=hikyo:hikyo") {
			t.Errorf("%s: %+v", name, run)
		}
	}
}

// With a terminal the operator is asked about every file: yes repairs, no changes nothing.
func TestAManualUpgradeAsksBeforeRepairingRootsFiles(t *testing.T) {
	for answer, wantHanded := range map[bool]bool{true: true, false: false} {
		var prompt string
		run := runRepair(t, serviceFileRepair(false, func(question string) (bool, error) { prompt = question; return answer, nil }, "hikyo:hikyo"))
		if run.err != nil || run.handed != wantHanded || (run.logLine != "") != wantHanded {
			t.Errorf("answer %v: %+v", answer, run)
		}
		if !strings.Contains(prompt, "/srv/service/bridge-revocations-store.json /srv/service/.bridge-revocations.lock") || !strings.Contains(prompt, "hikyo:hikyo with mode 0600") {
			t.Errorf("answer %v: the question %q", answer, prompt)
		}
	}
	failed := errors.New("terminal closed")
	if run := runRepair(t, serviceFileRepair(false, func(string) (bool, error) { return false, failed }, "hikyo:hikyo")); !errors.Is(run.err, failed) || run.handed {
		t.Errorf("a failed question: %+v", run)
	}
}

// Without a terminal nothing is repaired: the check refuses and prints the steps.
func TestAnUpgradeWithoutATerminalNeverRepairs(t *testing.T) {
	if repair := serviceFileRepair(false, nil, "hikyo:hikyo"); repair != nil {
		t.Fatalf("a repair without a terminal: %+v", runRepair(t, repair))
	}
}

// Native security maintenance hands `hikyo upgrade` its source guard (--maintenance-source) and
// no terminal. From the parsed flag through applyConfiguration, the configuration
// RunAutomaticUpgrade applies with, into the real revocation lookup: root's files left in the
// service folder are handed to the service user with mode 0600 and logged, and the check then
// runs on them, so a list below the service's is refused as a rollback. As root the files
// change owner; otherwise the service user is this test's own and the mode and log show it.
func TestMaintenanceSourceRepairsRootsFilesWithoutATerminal(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	served := serveRevocations(t)
	policy := map[string]string{"HIKYO_UPGRADE_REVOCATION_CHECK": "online"}
	host, _, service := nativeHalves(t, policy)
	policy["HIKYO_UPGRADE_STATE_DIR"] = service
	if os.Geteuid() == 0 {
		host.uid, host.gid = 4242, 4244
	}
	served.set(t, f, 3)
	earlier := t.TempDir()
	if _, err := (&bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: served, Directory: earlier}).Check(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, name := range []string{"bridge-revocations-store.json", "bridge-revocations-floor.json", ".bridge-revocations.lock"} {
		files = append(files, filepath.Join(service, name))
		if err := os.Rename(filepath.Join(earlier, name), files[len(files)-1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(files[2], 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(service, host.RuntimeUID(), host.RuntimeGID()); err != nil {
		t.Fatal(err)
	}
	identity := releaseidentity.Identity{Profile: releaseidentity.NightlyV1, Version: "1.1.0-nightly.1", Sequence: 2, Commit: strings.Repeat("a", 40), CompatibilitySHA256: releaseidentity.Hash([]byte("compatibility")), ManifestSHA256: releaseidentity.Hash([]byte("manifest"))}
	flag, err := json.Marshal(nativeSecuritySourceGuard{
		Source:       securitymaintenance.Observation{Platform: "linux", Engine: releaseidentity.SQLite, Identity: identity, Instance: "maintenance", Generation: 1, Incarnation: string(releaseidentity.Hash([]byte("incarnation"))), Phase: "healthy", Ready: true},
		HostSHA256:   releaseidentity.Hash([]byte("host")),
		BinarySHA256: releaseidentity.Hash([]byte("binary")),
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceGuard, err := parseAutomaticSecuritySource(string(flag), true, &identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := applyConfiguration(host, sourceGuard, nil)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	served.set(t, f, 2)
	if _, err := bridgeRevocation(cfg)(t.Context(), snapshot); err == nil || !strings.Contains(err.Error(), "rollback") {
		t.Errorf("list 2 against the service's repaired list 3: %v", err)
	}
	for _, path := range files {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(stat.Uid) != host.RuntimeUID() || int(stat.Gid) != host.RuntimeGID() || info.Mode() != 0o600 {
			t.Errorf("%s was not handed to the service user with mode 0600: %v", path, info.Mode())
		}
	}
	if line := logs.String(); !strings.Contains(line, "handed root's revocation files") || !strings.Contains(line, strings.Join(files, " ")) || !strings.Contains(line, "unattended=true") {
		t.Errorf("log: %q", line)
	}
}
