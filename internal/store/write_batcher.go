package store

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
)

// WriteBatcher runs one write at a time and hands everything that queued up
// meanwhile to the next one. A flood of small writes then holds one database
// connection rather than the pool, and each caller still waits for its own
// item to be durable.
//
// Items are untyped because DB values reach the ops log, and the audit content
// the items carry must not be part of DB's type.
type WriteBatcher struct {
	mu      sync.Mutex
	writing bool
	waiting []batchItem
}

type batchItem struct {
	value any
	done  chan error
}

// NetworkRefusals batches this datastore's network-refusal records.
func (d *DB) NetworkRefusals() *WriteBatcher { return &d.networkRefusals }

// Do returns once a batch holding value was written, with that batch's result,
// or when ctx ends. Every caller must pass an equivalent write, which must
// bound its own time.
func (b *WriteBatcher) Do(ctx context.Context, value any, write func([]any) error) error {
	item := batchItem{value: value, done: make(chan error, 1)}
	b.mu.Lock()
	b.waiting = append(b.waiting, item)
	if !b.writing {
		b.writing = true
		go b.drain(write)
	}
	b.mu.Unlock()
	select {
	case err := <-item.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *WriteBatcher) drain(write func([]any) error) {
	for {
		b.mu.Lock()
		batch := b.waiting
		b.waiting = nil
		if len(batch) == 0 {
			b.writing = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		values := make([]any, len(batch))
		for i, item := range batch {
			values[i] = item.value
		}
		err := recovered(values, write)
		for _, item := range batch {
			item.done <- err
		}
	}
}

// recovered turns a panicking write into its batch's error: this goroutine has
// no request handler above it, so the panic would end the process.
func recovered(values []any, write func([]any) error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("store: batched write panicked: %v\n%s", p, debug.Stack())
		}
	}()
	return write(values)
}
