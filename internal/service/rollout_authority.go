package service

import (
	"context"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// RecordCompatRolloutAuthority audits that this boot runs with the Ed25519-only
// compatibility rollout authority (DEC-05 as amended: an audited downgrade).
func RecordCompatRolloutAuthority(ctx context.Context, db *store.DB, identity DeploymentIdentity) error {
	ctx = audit.WithContext(ctx, audit.Context{Origin: audit.OriginSystem})
	return tx.Write(ctx, db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		p, err := authz.SystemAuthority(authz.SiteBoot, az.Token())
		if err != nil {
			return err
		}
		event, err := newAuditEvent(ctx, audit.EventConfigRolloutAuthorityCompat, "",
			audit.Object{Type: "instance", ID: identity.OwnerInstanceID}, audit.OutcomeSuccess, "",
			audit.Payload{"owner_instance_id": identity.OwnerInstanceID, "enrollment_id": identity.EnrollmentID})
		if err != nil {
			return err
		}
		event.Actor.Class = audit.ActorSystem
		return r.Audit().InsertInstance(ctx, p, event)
	})
}
