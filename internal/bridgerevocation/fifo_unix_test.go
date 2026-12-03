//go:build unix

package bridgerevocation

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

// OpenForReader opens the FIFO at path to write as soon as the run opens it to read. Unlike a
// blocking open it fails the test, instead of hanging it, when the run ends without that read.
func OpenForReader[T any](t *testing.T, path string, done <-chan T) *os.File {
	t.Helper()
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
	}
}
