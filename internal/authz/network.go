package authz

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// ErrNetworkRefused is an otherwise live machine credential presented from
// outside its service account's allowed networks. It is ErrUnauthenticated to
// every caller: saying more would tell a thief that the token is live and only
// the place is wrong. Callers that record their own authentication failures
// test for it, because this refusal already has its record.
var ErrNetworkRefused = fmt.Errorf("%w: caller address outside the allowed networks", domain.ErrUnauthenticated)

// requireAllowedNetwork is the allowed-networks predicate. It reads nothing:
// the list arrived with the service account row. A refusal is captured for the
// durable settlement, because the authenticating transaction rolls back.
func (a *TxAuthorizer) requireAllowedNetwork(ctx context.Context, sa ServiceAccount, cred MachineCredential) error {
	wire := audit.FromContext(ctx)
	if domain.NetworksAllow(sa.AllowedNetworks, wire.CallerAddr) {
		return nil
	}
	// Stored in the form a working address has, so the two compare.
	address := wire.SourceIP
	if parsed, err := netip.ParseAddr(address); err == nil {
		address = parsed.Unmap().WithZone("").String()
	}
	id, err := audit.NewEventID()
	if err != nil {
		a.captureErr = errors.Join(a.captureErr, err)
		return ErrNetworkRefused
	}
	a.denials = append(a.denials, Denial{
		Trail:   audit.TrailTenant,
		Scope:   domain.Scope{Org: sa.Org, Project: sa.Project},
		Network: &authn.NetworkRefusal{ServiceAccountID: sa.ID, CredentialID: cred.ID, Address: address},
		Event: audit.Event{
			ID:            id,
			Type:          audit.EventNetworkRefused,
			SchemaVersion: 1,
			OccurredAt:    time.Now().UTC(),
			// Nothing authenticated: the account and credential are facts about
			// the presented value, not the actor.
			Actor:         audit.Actor{Class: audit.ActorUnauthenticated},
			Object:        audit.Object{Type: "machine_credential", ID: cred.ID},
			Outcome:       audit.OutcomeFailure,
			CorrelationID: wire.CorrelationID,
			SourceIP:      wire.SourceIP,
			UserAgent:     wire.UserAgent,
			Origin:        wire.Origin,
			Payload: audit.Payload{
				"service_account_id": sa.ID,
				"credential_id":      cred.ID,
				"credential_kind":    string(cred.Kind),
				"address":            address,
			},
		},
	})
	return ErrNetworkRefused
}
