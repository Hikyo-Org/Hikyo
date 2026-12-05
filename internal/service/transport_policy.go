package service

import (
	"context"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// RecordTLSDowngradeAtBoot audits an environment value that selects compat on
// an install whose persisted default is strict (#1127, DEC-05). Managed
// selections are audited by SelfConfig.Apply, with the deciding principal.
func RecordTLSDowngradeAtBoot(ctx context.Context, db *store.DB) error {
	owner, _, err := db.RecoveryIdentity()
	if err != nil {
		return err
	}
	return tx.Write(ctx, db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		proof, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
		if err != nil {
			return err
		}
		ev, err := newAuditEvent(ctx, audit.EventTransportTLSDowngraded, "", audit.Object{Type: "instance", ID: owner}, audit.OutcomeSuccess, "", audit.Payload{"owner_instance_id": owner, "source": "environment", "cause": "profile_selected"})
		if err != nil {
			return err
		}
		ev.Actor.Class = audit.ActorSystem
		return r.Audit().InsertInstance(ctx, proof, ev)
	})
}
