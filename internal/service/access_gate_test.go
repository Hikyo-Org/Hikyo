package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// Emergency access goes ahead of every waiting filing and proceeds even when the
// running one never ends; canceled callers leave; environments are independent
// and idle ones keep no memory.
func TestAccessFilingGates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gates accessFilingGates
		ctx, env := t.Context(), domain.EnvID("env_gate")
		running, err := gates.queue(ctx, env)
		if err != nil {
			t.Fatal(err)
		}
		order := make(chan string, 3)
		file := func(who string, queue func() (func(), error)) {
			go func() {
				done, err := queue()
				if err != nil {
					order <- who + " refused"
					return
				}
				order <- who
				done()
			}()
			synctest.Wait()
		}
		file("ordinary", func() (func(), error) { return gates.queue(ctx, env) })
		file("ordinary", func() (func(), error) { return gates.queue(ctx, env) })
		file("emergency", func() (func(), error) { return gates.queueEmergency(ctx, env) })
		running()
		if first := <-order; first != "emergency" {
			t.Fatalf("first after the running filing = %s, want emergency", first)
		}
		for range 2 {
			if next := <-order; next != "ordinary" {
				t.Fatalf("queued filing = %s, want ordinary", next)
			}
		}

		// An ordinary filing that already waits behind one emergency still
		// lets a second one pass.
		firstEmergency, err := gates.queueEmergency(ctx, env)
		if err != nil {
			t.Fatal(err)
		}
		file("ordinary", func() (func(), error) { return gates.queue(ctx, env) })
		file("emergency", func() (func(), error) { return gates.queueEmergency(ctx, env) })
		firstEmergency()
		if first, second := <-order, <-order; first != "emergency" || second != "ordinary" {
			t.Fatalf("after the first emergency = %s, %s, want emergency, ordinary", first, second)
		}

		stuck, err := gates.queue(ctx, env)
		if err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(ctx)
		file("canceled", func() (func(), error) { return gates.queue(canceled, env) })
		cancel()
		if got := <-order; got != "canceled refused" {
			t.Fatalf("canceled filing = %s", got)
		}
		if _, err := gates.queue(ctx, env); !errors.Is(err, admission.ErrOverloaded) {
			t.Errorf("filing behind a stuck one: %v, want the overload refusal", err)
		}
		done, err := gates.queueEmergency(ctx, env)
		if err != nil {
			t.Fatalf("emergency behind a stuck filing: %v", err)
		}
		done()
		other, err := gates.queue(ctx, "env_other")
		if err != nil {
			t.Fatalf("another environment behind a stuck one: %v", err)
		}
		other()
		stuck()
		synctest.Wait()
		if len(gates.gates) != 0 {
			t.Errorf("%d idle gates kept", len(gates.gates))
		}
	})
}
