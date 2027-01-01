package service

import (
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"golang.org/x/time/rate"
)

// The refusal allowance has its own bucket but the ops-spec section 5 machine
// numbers: 30/min sustained, burst 60, per principal.

// AdmitMachineRequest refuses a principal that has no refusal allowance left.
// A principal without a recorded refusal is not tracked.
func (b *Budget) AdmitMachineRequest(principal string) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.developmentDisabled {
		return nil
	}
	at := b.clock()
	bucket, tracked := b.machineRefusals[principal]
	if !tracked {
		if len(b.machineRefusals) >= budgetMaxTrackedSubjects && !b.evictPaidMachineRefusals(at) {
			return fmt.Errorf("%w: machine refusal tracking saturated", admission.ErrOverloaded)
		}
		return nil
	}
	if at.Before(bucket.lastSeen) {
		at = bucket.lastSeen // Clock rollback must not refill the bucket.
	}
	if missing := 1 - bucket.limiter.TokensAt(at); missing > 0 {
		wait := time.Duration(missing / float64(bucket.limiter.Limit()) * float64(time.Second))
		return &admission.RateLimitedError{Cause: fmt.Errorf("%w: machine refusal rate exhausted", admission.ErrOverloaded), Wait: wait}
	}
	return nil
}

// ChargeMachineRefusal records a refusal that is already durable. Requests that
// ran together can overspend; the bucket then goes into debt, so the sustained
// rate holds whatever the concurrency.
func (b *Budget) ChargeMachineRefusal(principal string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.developmentDisabled {
		return
	}
	at := b.clock()
	if b.machineRefusals == nil {
		b.machineRefusals = make(map[string]machineFetchBucket)
	}
	bucket, tracked := b.machineRefusals[principal]
	if !tracked {
		bucket.limiter = rate.NewLimiter(rate.Limit(BudgetMachineFetchPrincipalPerMin)/60, BudgetMachineFetchPrincipalBurst)
	} else if at.Before(bucket.lastSeen) {
		at = bucket.lastSeen
	}
	bucket.lastSeen = at
	b.machineRefusals[principal] = bucket
	bucket.limiter.ReserveN(at, 1)
}

// evictPaidMachineRefusals drops full buckets, which carry no information, and
// reports whether there is room. A bucket in debt is never dropped.
func (b *Budget) evictPaidMachineRefusals(at time.Time) bool {
	for principal, bucket := range b.machineRefusals {
		if bucket.limiter.TokensAt(at) >= BudgetMachineFetchPrincipalBurst {
			delete(b.machineRefusals, principal)
		}
	}
	return len(b.machineRefusals) < budgetMaxTrackedSubjects
}
