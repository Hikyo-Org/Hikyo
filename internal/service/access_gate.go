package service

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// Filings in one environment run one at a time. Unqueued, they abort each other
// under SERIALIZABLE until their retries run out, emergency access included.
//
// Two layers do it. The gate here orders one process's filings without holding a
// database connection: an ordinary filing takes turn and then slot, emergency
// access takes slot alone, so it goes ahead of every waiting ordinary one. The
// database lock named by accessFilingLock then orders the processes. One
// ordinary filing per process and environment waits on it at a time; emergency
// access gives up on it after accessEmergencyWait.

const (
	accessFilingWait    = 5 * time.Second
	accessEmergencyWait = 2 * time.Second
)

// accessFilingLock is taken before the transaction begins and no filing takes a
// second named lock, so it cannot take part in a deadlock.
func accessFilingLock(env domain.EnvID) string { return "hikyo:access-filing:" + string(env) }

type accessFilingGate struct {
	turn, slot chan struct{}
	users      int
	// urgent counts emergency filings waiting for slot.
	urgent atomic.Int32
}

// accessFilingGates holds one gate per environment with a filing in flight. A
// gate is dropped as soon as nobody uses it. The zero value is ready.
type accessFilingGates struct {
	mu    sync.Mutex
	gates map[domain.EnvID]*accessFilingGate
}

func (g *accessFilingGates) enter(env domain.EnvID) (*accessFilingGate, func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	gate := g.gates[env]
	if gate == nil {
		gate = &accessFilingGate{turn: make(chan struct{}, 1), slot: make(chan struct{}, 1)}
		if g.gates == nil {
			g.gates = map[domain.EnvID]*accessFilingGate{}
		}
		g.gates[env] = gate
	}
	gate.users++
	return gate, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if gate.users--; gate.users == 0 {
			delete(g.gates, env)
		}
	}
}

// queue waits for an ordinary filing's turn and returns its release. A wait that
// runs out is the ordinary overload refusal; a canceled caller leaves the queue.
func (g *accessFilingGates) queue(ctx context.Context, env domain.EnvID) (func(), error) {
	gate, leave := g.enter(env)
	timeout := time.NewTimer(accessFilingWait)
	defer timeout.Stop()
	var err error
	select {
	case gate.turn <- struct{}{}:
		for err == nil {
			select {
			case gate.slot <- struct{}{}:
				if gate.urgent.Load() == 0 {
					return func() { <-gate.slot; <-gate.turn; leave() }, nil
				}
				// This one was already waiting when the emergency arrived;
				// the receive hands the slot to it.
				<-gate.slot
			case <-timeout.C:
				err = admission.ErrOverloaded
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		<-gate.turn
	case <-timeout.C:
		err = admission.ErrOverloaded
	case <-ctx.Done():
		err = ctx.Err()
	}
	leave()
	return nil, err
}

// queueEmergency waits for the running filing, if any, and returns the release.
// Break-glass is never refused here: a wait that runs out proceeds.
func (g *accessFilingGates) queueEmergency(ctx context.Context, env domain.EnvID) (func(), error) {
	gate, leave := g.enter(env)
	timeout := time.NewTimer(accessEmergencyWait)
	defer timeout.Stop()
	gate.urgent.Add(1)
	defer gate.urgent.Add(-1)
	select {
	case gate.slot <- struct{}{}:
		return func() { <-gate.slot; leave() }, nil
	case <-timeout.C:
		return leave, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}
