//go:build unix

package bridgerevocation

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// fifoWait bounds how long OpenForReader waits for the run to open a FIFO.
const fifoWait = 30 * time.Second

// fifoJoin bounds how long a failing OpenForReader waits for the released run to end.
const fifoJoin = 5 * time.Second

// fatalT is the part of testing.T the FIFO helper uses, so a test can watch it fail.
type fatalT interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

// OpenForReader opens the FIFO at path to write as soon as the run opens it to read. Unlike a
// blocking open it fails the test, instead of hanging it, when the run ends without that read
// or does not read it within fifoWait (a run that reads its files in another order).
func OpenForReader[T any](t *testing.T, path string, done <-chan T) *os.File {
	t.Helper()
	return openForReader(t, path, done, fifoWait)
}

func openForReader[T any](t fatalT, path string, done <-chan T, wait time.Duration) *os.File {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		pipe, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			return pipe
		}
		if !errors.Is(err, syscall.ENXIO) { // ENXIO: no reader yet
			t.Fatal(err)
		}
		select {
		case a := <-done:
			t.Fatalf("the run ended before it read %s: %+v", path, a)
		case <-time.After(time.Millisecond):
		}
		if time.Now().After(deadline) {
			// The run may be blocked on another FIFO: release them all and join it first, so the
			// failure leaves no reader behind.
			if !releaseFIFOs(filepath.Dir(path), done, fifoJoin) {
				t.Fatalf("the run did not open %s to read within %s, and was still running %s after its FIFOs were released", path, wait, fifoJoin)
			}
			t.Fatalf("the run did not open %s to read within %s", path, wait)
		}
	}
}

// releaseFIFOs opens and closes the write end of every FIFO in directory, again and again, so
// a run blocked opening one to read gets EOF and goes on, until done delivers or bound passes.
// It reports whether done delivered.
func releaseFIFOs[T any](directory string, done <-chan T, bound time.Duration) bool {
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(directory)
		for _, entry := range entries {
			if entry.Type()&os.ModeNamedPipe == 0 {
				continue
			}
			if pipe, err := os.OpenFile(filepath.Join(directory, entry.Name()), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = pipe.Close()
			}
		}
		select {
		case <-done:
			return true
		case <-time.After(time.Millisecond):
		}
	}
	return false
}
