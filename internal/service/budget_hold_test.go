package service

import (
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/admission"
)

// Value export, revision diff and publish each take their slot: with the org's
// slots already held, all of them are refused.
func TestSealedOperationsTakeTheirSlot(t *testing.T) {
	forMeteredEngines(t, func(t *testing.T, f deliveryPollFixture, _ *txMeter) {
		change, err := f.values.Set(t.Context(), f.admin, f.scope, "SETTING_0001", "held", nil)
		if err != nil {
			t.Fatal(err)
		}
		budget := NewBudget()
		for cat, bound := range map[*budgetCategory]int{&budgetValuesExport: BudgetExportOrgConcurrency, &budgetPublish: BudgetPublishOrgConcurrency} {
			for range bound {
				if _, err := budget.acquire(*cat, budgetKeys{Org: f.scope.Org}); err != nil {
					t.Fatal(err)
				}
			}
		}
		revisions := *f.revisions
		revisions.Budget = budget
		_, _, exportErr := revisions.ExportWithParameters(t.Context(), f.admin, f.scope, 0, false, nil)
		_, diffErr := revisions.Diff(t.Context(), f.admin, f.scope, 1, 2, "")
		_, publishErr := revisions.PublishPlanned(t.Context(), f.admin, f.scope, PublishRequest{VersionIDs: []string{change.VersionID}})
		for name, err := range map[string]error{"export": exportErr, "diff": diffErr, "publish": publishErr} {
			if !errors.Is(err, admission.ErrOverloaded) {
				t.Errorf("%s with every org slot held = %v, want ErrOverloaded", name, err)
			}
		}
	})
}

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
