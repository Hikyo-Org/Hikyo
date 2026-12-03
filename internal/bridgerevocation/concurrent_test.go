package bridgerevocation_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// raceChecks runs one online check per list and returns their errors in the order they
// finished. No run is answered before every run has read the stored list and reached Fetch, so
// all of them compare against the same stale floor and then race to store theirs. A run that
// ends before that fails the test, once every run has finished.
func raceChecks(t *testing.T, snapshot releasetrust.Snapshot, directory string, lists ...[2][]byte) []error {
	t.Helper()
	arrived, release, results := make(chan struct{}, len(lists)), make(chan struct{}), make(chan error, len(lists))
	for _, list := range lists {
		fetcher := fetchFunc(func() ([]byte, []byte, error) {
			arrived <- struct{}{}
			<-release
			return list[0], list[1], nil
		})
		go func() {
			_, err := (bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: directory, Now: func() time.Time { return testNow }}).Check(t.Context(), snapshot)
			results <- err
		}()
	}
	errs := []error{}
	for reached := 0; reached+len(errs) < len(lists); {
		select {
		case <-arrived:
			reached++
		case err := <-results:
			errs = append(errs, err)
		}
	}
	early := len(errs)
	close(release)
	for len(errs) < len(lists) {
		errs = append(errs, <-results)
	}
	if early > 0 {
		t.Fatalf("%d of %d runs ended before reaching Fetch: %v", early, len(lists), errs)
	}
	return errs
}

// Concurrent runs must never lower the stored sequence floor: the last writer used to
// win whatever its sequence.
func TestConcurrentChecksNeverLowerTheStoredSequence(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	const runners = 8
	for round := range 10 {
		directory := t.TempDir()
		lists := [][2][]byte{}
		for sequence := int64(1); sequence <= runners; sequence++ {
			list, signature := signedList(t, f, sequence)
			lists = append(lists, [2][]byte{list, signature})
		}
		if err := errors.Join(raceChecks(t, snapshot, directory, lists...)...); err != nil {
			t.Error(err)
		}
		stored := bridgerevocation.Checker{Mode: bridgerevocation.Off, Directory: directory, Now: func() time.Time { return testNow }}
		result, err := stored.Check(t.Context(), snapshot)
		if err != nil || result.Sequence != runners {
			t.Fatalf("round %d: the stored floor must be the highest sequence %d, got %d: %v", round, runners, result.Sequence, err)
		}
	}
}
