package service

import (
	"context"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// ErrCleanupPending refuses clearing a credential Hikyo still needs to finish
// cleanup (incident-containment ADR O6, replace-before-clear).
var ErrCleanupPending = fmt.Errorf("%w: pending cleanup still needs this credential", domain.ErrConflict)

// cleanupPending is ErrCleanupPending naming what is pending and the remedy. The
// detail carries counts only.
type cleanupPending struct{ detail string }

func (e cleanupPending) Error() string      { return ErrCleanupPending.Error() + ": " + e.detail }
func (e cleanupPending) SafeDetail() string { return e.detail }
func (e cleanupPending) Unwrap() error      { return ErrCleanupPending }

// recordCleanupAbandoned adds the lost cleanup ability to every open incident
// that already lists the object, as an open item only an operator's attestation
// or a close with residuals settles (ADR O6). Without such an incident the
// revocation's audit event is the record.
// An object abandoned again gets its item back as unknown under a new id, so an
// attestation, given or still being written, names the earlier loss only. An
// item still open keeps its place in the list; an attested one, which a listing
// of open items passed over, moves to the end, where that listing normally still
// meets it; a node clock running behind, or a later id committing first, can put
// it before the items already read.
func recordCleanupAbandoned(ctx context.Context, az *authz.TxAuthorizer, by domain.PrincipalID, kind, objectID string, scope domain.Scope, now time.Time) error {
	incidents, err := az.OpenIncidentsHolding(ctx, scope.Org, kind, objectID)
	if err != nil {
		return err
	}
	for _, incidentID := range incidents {
		itemID, err := newID("itm")
		if err != nil {
			return err
		}
		added, err := az.AddIncidentItem(ctx, authz.NewIncidentItem{
			ID: itemID, IncidentID: incidentID, OwnerFunction: domain.OwnerCleanupAbandoned, ObjectKind: kind, ObjectID: objectID,
			Scope: renderScope(scope), Outcome: domain.ItemUnknown, Reason: domain.ReasonUpstreamNotObservable, At: now,
		})
		if err != nil {
			return err
		}
		if !added {
			itemID, err = az.ReopenCleanupAbandonedItem(ctx, incidentID, kind, objectID, itemID, now)
			if err != nil {
				return err
			}
			if itemID == "" {
				continue
			}
		}
		// A new ledger entry records who caused it, in the same transaction.
		payload := itemPayload(authz.IncidentItem{ID: itemID, OwnerFunction: domain.OwnerCleanupAbandoned, ObjectKind: kind, ObjectID: objectID})
		payload["result"], payload["reason"] = "unknown", reasonPayload(domain.ReasonUpstreamNotObservable)
		e, err := incidentEvent(ctx, audit.EventIncidentItemOutcome, by, incidentID, audit.OutcomeUnknown, payload)
		if err != nil {
			return err
		}
		if err := az.RecordAuthEvent(ctx, e); err != nil {
			return err
		}
	}
	return nil
}
