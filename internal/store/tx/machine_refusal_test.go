package tx

import (
	"context"
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

type countedRefusals struct{ rows int }

func (*countedRefusals) AdmitMachineRequest(string) error { return nil }
func (c *countedRefusals) ChargeMachineRefusal(string)    { c.rows++ }

// Each row that refusing access wrote costs the machine caller one unit. Rows of
// a caller that passed authorization do not.
func TestRecordedAccessRefusalsChargeTheMachine(t *testing.T) {
	for _, tc := range []struct {
		name    string
		typ     audit.EventType
		outcome audit.Outcome
		want    int
	}{
		{"denied grant", audit.EventGrantDenied, audit.OutcomeDenied, 1},
		{"artifact class", audit.EventAuthArtifactClassRefused, audit.OutcomeFailure, 1},
		{"denied reveal gate", audit.EventKeyRevealGateAttempt, audit.OutcomeDenied, 1},
		{"passed reveal gate", audit.EventKeyRevealGateAttempt, audit.OutcomeSuccess, 0},
		{"allowed networks", audit.EventNetworkRefused, audit.OutcomeFailure, 0},
		{"transit key policy", audit.EventTransitOperation, audit.OutcomeDenied, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusals := &countedRefusals{}
			ctx := operation.WithMachineRefusals(t.Context(), refusals)
			if err := operation.AdmitMachine(ctx, "prn_1"); err != nil {
				t.Fatal(err)
			}
			az := authz.NewTxAuthorizer(nil, authz.NewTxToken())
			az.CaptureAudit(audit.TrailInstance, domain.Scope{}, audit.Event{Type: tc.typ, Outcome: tc.outcome})
			flush := func(context.Context, []authz.Denial) error { return nil }
			if err := settleDenialResult(ctx, store.EngineSQLite, az, domain.ErrNotFound, flush); !errors.Is(err, domain.ErrNotFound) {
				t.Fatal(err)
			}
			if refusals.rows != tc.want {
				t.Fatalf("charged %d, want %d", refusals.rows, tc.want)
			}
		})
	}
}
