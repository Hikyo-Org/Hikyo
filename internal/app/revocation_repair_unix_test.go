//go:build darwin || linux

package app

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
)

// repairRun records one call of a repair policy.
type repairRun struct {
	prompt  string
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
