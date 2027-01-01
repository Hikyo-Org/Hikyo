package service

import (
	"context"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// ProjectKeys finds and deletes the keys of projects that do not exist, under
// local host authority.
type ProjectKeys struct{ DB *store.DB }

// Counts changes nothing.
func (s *ProjectKeys) Counts(ctx context.Context) (store.ProjectKeyCounts, error) {
	var out store.ProjectKeyCounts
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		p, err := az.BreakGlassAuthority(ctx)
		if err != nil {
			return err
		}
		out, err = r.Keys().CountProjectKeys(ctx, p)
		return err
	})
	return out, err
}

// BreakGlassDeleteUnused deletes the unused keys in batches. Each batch is one
// transaction with its own audit event, so after an error the result holds what
// was deleted before it, and running it again continues.
func (s *ProjectKeys) BreakGlassDeleteUnused(ctx context.Context) (store.ProjectKeyCleanUp, error) {
	var total store.ProjectKeyCleanUp
	for !total.Done {
		var batch store.ProjectKeyCleanUp
		err := tx.WriteSerialized(ctx, s.DB, "hikyo:project-key-clean-up", func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			p, err := az.BreakGlassAuthority(ctx)
			if err != nil {
				return err
			}
			if batch, err = r.Keys().DeleteUnusedProjectKeys(ctx, p); err != nil {
				return err
			}
			e, err := newAuditEvent(ctx, audit.EventUnusedProjectKeysDeleted, "",
				audit.Object{Type: "instance", ID: "project-keys"}, audit.OutcomeSuccess, "",
				audit.Payload{"projects": batch.Projects, "keys_in_use": batch.InUse, "keys_deleted": batch.Deleted})
			if err != nil {
				return err
			}
			e.Actor.Class = audit.ActorBreakGlass
			e.Origin = audit.OriginCLI
			return r.Audit().InsertInstance(ctx, p, e)
		})
		if err != nil {
			return total, err
		}
		batch.Deleted += total.Deleted
		total = batch
		// SQLite has one write lock, and who waits for it only tries again now and
		// then: without a pause the next batch would take it first every time.
		if !total.Done && s.DB.Engine() == store.EngineSQLite {
			select {
			case <-ctx.Done():
				return total, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return total, nil
}
