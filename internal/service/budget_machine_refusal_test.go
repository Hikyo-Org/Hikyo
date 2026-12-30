package service

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/admission"
)

// Refusals that ran together are all charged, so overspending is paid back
// before the principal is admitted again.
func TestMachineRefusalDebt(t *testing.T) {
	c := &clock{t: time.Unix(1700000000, 0)}
	b := newTestBudget(c)
	for range BudgetMachineFetchPrincipalBurst + 10 {
		b.ChargeMachineRefusal("noisy")
	}
	var limited *admission.RateLimitedError
	if err := b.AdmitMachineRequest("noisy"); !errors.As(err, &limited) || limited.Wait != 22*time.Second {
		t.Fatalf("admit in debt = %v, want a 22 s wait", err)
	}
	if err := b.AdmitMachineRequest("quiet"); err != nil {
		t.Fatalf("independent principal: %v", err)
	}
	c.add(21 * time.Second)
	if err := b.AdmitMachineRequest("noisy"); !errors.Is(err, admission.ErrOverloaded) {
		t.Fatalf("admit before the debt is paid = %v", err)
	}
	c.add(time.Second)
	if err := b.AdmitMachineRequest("noisy"); err != nil {
		t.Fatalf("admit after the debt is paid: %v", err)
	}
}

func TestMachineRefusalTrackingBound(t *testing.T) {
	c := &clock{t: time.Unix(1700000000, 0)}
	b := newTestBudget(c)
	for i := range budgetMaxTrackedSubjects {
		b.ChargeMachineRefusal(fmt.Sprintf("p%d", i))
	}
	if err := b.AdmitMachineRequest("untracked"); !errors.Is(err, admission.ErrOverloaded) {
		t.Fatalf("tracking bound: %v", err)
	}
	c.add(2 * time.Second)
	if err := b.AdmitMachineRequest("untracked"); err != nil || len(b.machineRefusals) != 0 {
		t.Fatalf("paid buckets were kept: %d tracked, %v", len(b.machineRefusals), err)
	}
}
