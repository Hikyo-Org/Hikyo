package store

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// Everything waiting while a batch is written shares the next one, never two
// writers at once, and each caller gets its own batch's result.
func TestWriteBatcherWritesOneBatchAtATime(t *testing.T) {
	var b WriteBatcher
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var writers, batches, written atomic.Int64
	failure := errors.New("trail unavailable")
	write := func(batch []any) error {
		if writers.Add(1) > 1 {
			t.Error("two writers at once")
		}
		defer writers.Add(-1)
		written.Add(int64(len(batch)))
		if batches.Add(1) == 1 {
			once.Do(func() { close(started) })
			<-release
			return failure
		}
		return nil
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := b.Do(t.Context(), 1, write); !errors.Is(err, failure) {
			t.Errorf("first batch: %v", err)
		}
	})
	<-started
	for range 50 {
		wg.Go(func() {
			if err := b.Do(t.Context(), 1, write); err != nil {
				t.Errorf("second batch: %v", err)
			}
		})
	}
	for {
		b.mu.Lock()
		waiting := len(b.waiting)
		b.mu.Unlock()
		if waiting == 50 {
			break
		}
	}
	close(release)
	wg.Wait()
	if batches.Load() != 2 || written.Load() != 51 {
		t.Fatalf("%d items in %d batches, want 51 in 2", written.Load(), batches.Load())
	}
}
