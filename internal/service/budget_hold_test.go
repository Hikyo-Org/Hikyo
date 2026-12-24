package service

import (
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/admission"
)

// A retried transaction keeps the slot it has and takes no second one; a full
// budget refuses and leaves nothing held.
func TestBudgetHoldOnce(t *testing.T) {
	b, keys := NewBudget(), budgetKeys{Org: "org"}
	releases := make([]func(), BudgetExportOrgConcurrency)
	for i := range releases {
		for range 4 {
			if err := b.holdOnce(&releases[i], budgetValuesExport, keys); err != nil {
				t.Fatalf("holder %d: %v", i, err)
			}
		}
	}
	var refused func()
	if err := b.holdOnce(&refused, budgetValuesExport, keys); !errors.Is(err, admission.ErrOverloaded) || refused != nil {
		t.Fatalf("over the bound = %v, holds a slot: %t", err, refused != nil)
	}
	releases[0]()
	if err := b.holdOnce(&refused, budgetValuesExport, keys); err != nil {
		t.Fatalf("after a release: %v", err)
	}
}
