//go:build unix

package bridgerevocation

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

// fifoWait bounds how long OpenForReader waits for the run to open a FIFO.
const fifoWait = 30 * time.Second

// OpenForReader opens the FIFO at path to write as soon as the run opens it to read. Unlike a
// blocking open it fails the test, instead of hanging it, when the run ends without that read
// or does not read it within fifoWait (a run that reads its files in another order).
func OpenForReader[T any](t *testing.T, path string, done <-chan T) *os.File {
	t.Helper()
	deadline := time.Now().Add(fifoWait)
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
			t.Fatalf("the run did not open %s to read within %s", path, fifoWait)
		}
	}
}
