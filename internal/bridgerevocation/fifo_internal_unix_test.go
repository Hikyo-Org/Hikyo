//go:build unix

package bridgerevocation

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// recordingT stands in for the test the helper fails, so this test can watch it fail.
type recordingT struct{ failure string }

func (*recordingT) Helper() {}
func (r *recordingT) Fatal(args ...any) {
	r.failure = fmt.Sprint(args...)
	runtime.Goexit()
}
func (r *recordingT) Fatalf(format string, args ...any) {
	r.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// A run that reads its FIFOs in another order is blocked on the other FIFO when the helper
// gives up. The helper must release it and join the run before it fails the test, so no
// reader is left blocked behind it.
func TestTheFIFOHelperReleasesAndJoinsTheRunWhenItGivesUp(t *testing.T) {
	directory := t.TempDir()
	expected, other := filepath.Join(directory, "store"), filepath.Join(directory, "floor")
	for _, path := range []string{expected, other} {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		// The order is forced: the floor first, so the helper waiting on the store gives up.
		_, err := os.ReadFile(other)
		if err == nil {
			_, err = os.ReadFile(expected)
		}
		done <- err
	}()
	recorder := &recordingT{}
	helper := make(chan struct{})
	go func() {
		defer close(helper)
		openForReader(recorder, expected, done, 50*time.Millisecond)
	}()
	<-helper
	if recorder.failure == "" {
		t.Fatal("the helper must fail when the run reads another FIFO first")
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		// Release the run so this test itself leaves nothing blocked.
		releaseFIFOs(directory, finished, 5*time.Second)
		t.Fatalf("the run was still blocked after the helper failed (%s)", recorder.failure)
	}
}
