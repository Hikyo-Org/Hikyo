package releasetrust_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/gofrs/flock"
)

// Concurrent installers, each replacing the executable after recording it, must
// end with the mark naming the executable that is installed.
func TestLockInstallKeepsMarkAndExecutableInAgreement(t *testing.T) {
	policy := load(t, releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustStrict})
	for round := range 20 {
		dir := t.TempDir()
		state, executable := filepath.Join(dir, "release-trust.json"), filepath.Join(dir, "hikyo")
		var wait sync.WaitGroup
		for sequence := range uint64(8) {
			wait.Go(func() {
				unlock, err := policy.LockInstall(state)
				for ; err != nil; unlock, err = policy.LockInstall(state) {
					time.Sleep(time.Millisecond)
				}
				defer func() { _ = unlock() }()
				mark := releasetrust.ReleaseMark{Sequence: sequence + 1, Manifest: releaseidentity.Hash([]byte{byte(sequence)})}
				if policy.RecordInstall(mark, state) != nil {
					return // a newer release is already installed
				}
				if err := os.WriteFile(executable, []byte(strconv.FormatUint(mark.Sequence, 10)), 0o600); err != nil {
					t.Error(err)
				}
			})
		}
		wait.Wait()
		installed, err := os.ReadFile(executable)
		if err != nil {
			t.Fatal(err)
		}
		mark, err := os.ReadFile(filepath.Join(dir, "release-trust-installed.json"))
		if err != nil || !strings.HasPrefix(string(mark), `{"sequence":`+string(installed)+`,`) {
			t.Fatalf("round %d: executable %s, mark %s, %v", round, installed, mark, err)
		}
	}
}

func TestLockInstallExcludesASecondInstaller(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state", "release-trust.json")
	strict := load(t, releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustStrict})
	unlock, err := strict.LockInstall(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strict.LockInstall(state); err == nil {
		t.Fatal("two installers held the lock")
	}
	// compat records nothing, so it has nothing to serialize.
	if _, err := (releasetrust.ReleasePolicy{}).LockInstall(state); err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	again, err := strict.LockInstall(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := again(); err != nil {
		t.Fatal(err)
	}
}

func TestPQFloorUpdateWaitsForTheFloorLock(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	state := filepath.Join(t.TempDir(), "release-trust.json")
	a := admission(t, fx, state)
	policy := load(t, pinFiles(t, fx, a.Release))
	lock := flock.New(releasetrust.PQFloorPath(state) + ".lock")
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	admitted := make(chan error, 1)
	go func() { admitted <- policy.Admit(a) }()
	select {
	case err := <-admitted:
		_ = lock.Unlock()
		t.Fatalf("floor updated under another writer's lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := <-admitted; err != nil {
		t.Fatal(err)
	}
}

func TestRecordInstallAppliesTheFloorSequenceRule(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	state := filepath.Join(t.TempDir(), "release-trust.json")
	a := admission(t, fx, state)
	policy := load(t, pinFiles(t, fx, a.Release))
	if err := policy.Admit(a); err != nil {
		t.Fatal(err)
	}
	twin := releasetrust.ReleaseMark{Sequence: a.Mark.Sequence, Manifest: releaseidentity.Hash([]byte("twin"))}
	class(t, policy.RecordInstall(twin, state), releasetrust.ErrPQRollback)
	// The verified release is recorded, and again on a rerun.
	for range 2 {
		if err := policy.RecordInstall(a.Mark, state); err != nil {
			t.Fatal(err)
		}
	}
	// Without the verified-release record, as after an older Hikyo wrote the
	// floor, only the installed release is accepted at the floor sequence.
	dir := filepath.Dir(state)
	if err := os.Remove(filepath.Join(dir, "release-trust-pq-release.json")); err != nil {
		t.Fatal(err)
	}
	if err := policy.RecordInstall(a.Mark, state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "release-trust-installed.json")); err != nil {
		t.Fatal(err)
	}
	class(t, policy.RecordInstall(twin, state), releasetrust.ErrPQRollback)
}
