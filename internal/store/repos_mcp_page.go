package store

import (
	"context"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// This file holds the bounded keyset page reads the MCP adapter needs (#629).
// Each method verifies the SAME store authorization its unbounded sibling does,
// so the existing operation proof authorizes it, and fetches strictly past the
// caller's cursor with a LIMIT rather than materializing a whole collection.

func (r sqliteEnvs) ListPage(ctx context.Context, p authz.Proof, afterDisplayOrder int64, afterName string, limit int) ([]Environment, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsListPage, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListEnvironmentsPage(ctx, sqlitegen.ListEnvironmentsPageParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
		AfterDisplayOrder: afterDisplayOrder, AfterName: afterName, PageLimit: int64(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Environment, 0, limit)
	appendRow := func(id, orgID, projectID, name, note, createdAt string, displayOrder int64) error {
		created, err := parseTime("environment", id, createdAt)
		if err != nil {
			return err
		}
		out = append(out, Environment{ID: id, OrgID: orgID, ProjectID: projectID, Name: name, Note: note, DisplayOrder: displayOrder, CreatedAt: created})
		return nil
	}
	for _, row := range rows {
		if err := appendRow(row.ID, row.OrgID, row.ProjectID, row.Name, row.Note, row.CreatedAt, row.DisplayOrder); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r pgEnvs) ListPage(ctx context.Context, p authz.Proof, afterDisplayOrder int64, afterName string, limit int) ([]Environment, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsListPage, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListEnvironmentsPage(ctx, pggen.ListEnvironmentsPageParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
		AfterDisplayOrder: afterDisplayOrder, AfterName: afterName, PageLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Environment, 0, limit)
	appendRow := func(id, orgID, projectID, name, note string, createdAt time.Time, createdAtValid bool, displayOrder int64) error {
		if !createdAtValid {
			return fmt.Errorf("store: environment %s: null created_at", id)
		}
		out = append(out, Environment{ID: id, OrgID: orgID, ProjectID: projectID, Name: name, Note: note, DisplayOrder: displayOrder, CreatedAt: createdAt.UTC()})
		return nil
	}
	for _, row := range rows {
		if err := appendRow(row.ID, row.OrgID, row.ProjectID, row.Name, row.Note, row.CreatedAt.Time, row.CreatedAt.Valid, row.DisplayOrder); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r sqliteCatalogue) ListPage(ctx context.Context, p authz.Proof, afterName string, limit int) ([]CatalogueKey, error) {
	chain, err := authz.Verify(p, authz.StoreCatalogueListPage, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListKeysPage(ctx, sqlitegen.ListKeysPageParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
		AfterName: afterName, PageLimit: int64(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]CatalogueKey, 0, len(rows))
	for _, row := range rows {
		key, err := keyFromSQLite(row)
		if err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, nil
}

func (r pgCatalogue) ListPage(ctx context.Context, p authz.Proof, afterName string, limit int) ([]CatalogueKey, error) {
	chain, err := authz.Verify(p, authz.StoreCatalogueListPage, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListKeysPage(ctx, pggen.ListKeysPageParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
		AfterName: afterName, PageLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]CatalogueKey, 0, len(rows))
	for _, row := range rows {
		key, err := keyFromPG(row)
		if err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, nil
}

func (r sqliteCatalogue) ListByID(ctx context.Context, p authz.Proof, ids []string) (map[string]CatalogueKey, error) {
	chain, err := authz.Verify(p, authz.StoreCatalogueListByID, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := inBatches(ids, func(batch []string) ([]sqlitegen.Key, error) {
		return r.q.ListKeysByID(ctx, sqlitegen.ListKeysByIDParams{
			ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), KeyIds: batch,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]CatalogueKey, len(rows))
	for _, row := range rows {
		if out[row.ID], err = keyFromSQLite(row); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r pgCatalogue) ListByID(ctx context.Context, p authz.Proof, ids []string) (map[string]CatalogueKey, error) {
	chain, err := authz.Verify(p, authz.StoreCatalogueListByID, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := inBatches(ids, func(batch []string) ([]pggen.Key, error) {
		return r.q.ListKeysByID(ctx, pggen.ListKeysByIDParams{
			ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), KeyIds: batch,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]CatalogueKey, len(rows))
	for _, row := range rows {
		if out[row.ID], err = keyFromPG(row); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r sqliteCatalogue) PresenceForKeys(ctx context.Context, p authz.Proof, keyIDs []string) ([]KeyPresence, error) {
	chain, err := authz.Verify(p, authz.StoreCataloguePresenceForKeys, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := inBatches(keyIDs, func(batch []string) ([]sqlitegen.KeyPresenceEnvironment, error) {
		return r.q.ListKeyPresenceForKeys(ctx, sqlitegen.ListKeyPresenceForKeysParams{
			ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), KeyIds: batch,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make([]KeyPresence, 0, len(rows))
	for _, row := range rows {
		out = append(out, KeyPresence{KeyID: row.KeyID, EnvironmentID: row.EnvironmentID, Rule: row.Rule})
	}
	return out, nil
}

func (r pgCatalogue) PresenceForKeys(ctx context.Context, p authz.Proof, keyIDs []string) ([]KeyPresence, error) {
	chain, err := authz.Verify(p, authz.StoreCataloguePresenceForKeys, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := inBatches(keyIDs, func(batch []string) ([]pggen.KeyPresenceEnvironment, error) {
		return r.q.ListKeyPresenceForKeys(ctx, pggen.ListKeyPresenceForKeysParams{
			ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), KeyIds: batch,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make([]KeyPresence, 0, len(rows))
	for _, row := range rows {
		out = append(out, KeyPresence{KeyID: row.KeyID, EnvironmentID: row.EnvironmentID, Rule: row.Rule})
	}
	return out, nil
}

func (r sqlitePending) ListForOwnerInEnvironmentPage(ctx context.Context, p authz.Proof, ownerID, afterKeyID string, limit int) ([]PendingChange, error) {
	chain, err := authz.Verify(p, authz.StorePendingListForOwnerInEnvironmentPage, r.tok)
	if err != nil {
		return nil, err
	}
	env, err := envOf(chain, authz.StorePendingListForOwnerInEnvironmentPage)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListPendingChangesForOwnerInEnvironmentPage(ctx, sqlitegen.ListPendingChangesForOwnerInEnvironmentPageParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), ChainEnvID: env,
		OwnerID: ownerID, AfterKeyID: afterKeyID, PageLimit: int64(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]PendingChange, 0, len(rows))
	for _, row := range rows {
		change, err := pendingFromSQLite(row)
		if err != nil {
			return nil, err
		}
		out = append(out, change)
	}
	return out, nil
}

func (r pgPending) ListForOwnerInEnvironmentPage(ctx context.Context, p authz.Proof, ownerID, afterKeyID string, limit int) ([]PendingChange, error) {
	chain, err := authz.Verify(p, authz.StorePendingListForOwnerInEnvironmentPage, r.tok)
	if err != nil {
		return nil, err
	}
	env, err := envOf(chain, authz.StorePendingListForOwnerInEnvironmentPage)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListPendingChangesForOwnerInEnvironmentPage(ctx, pggen.ListPendingChangesForOwnerInEnvironmentPageParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), ChainEnvID: env,
		OwnerID: ownerID, AfterKeyID: afterKeyID, PageLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]PendingChange, 0, len(rows))
	for _, row := range rows {
		change, err := pendingFromPostgres(row)
		if err != nil {
			return nil, err
		}
		out = append(out, change)
	}
	return out, nil
}

func (r sqliteSnapshots) ListPage(ctx context.Context, p authz.Proof, beforeRevision int64, limit int) ([]Snapshot, error) {
	chain, err := authz.Verify(p, authz.StoreSnapshotsListPage, r.tok)
	if err != nil {
		return nil, err
	}
	env, err := envOf(chain, authz.StoreSnapshotsListPage)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListSnapshotsPage(ctx, sqlitegen.ListSnapshotsPageParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), ChainEnvID: env,
		BeforeRevision: beforeRevision, PageLimit: int64(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Snapshot, 0, len(rows))
	for _, row := range rows {
		// The page is the header projection: no parameter contract, which is
		// payload with its own point read. Widen to the model row for the
		// shared conversion; the contract field stays empty and unread.
		snap, err := revisionSnapshotFromSQLite(sqlitegen.Snapshot{
			ID: row.ID, OrgID: row.OrgID, ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
			Revision: row.Revision, SchemaRevision: row.SchemaRevision, PublishedBy: row.PublishedBy,
			PublishedAt: row.PublishedAt, PayloadPresent: row.PayloadPresent,
			CollectedAt: row.CollectedAt, CollectedPolicy: row.CollectedPolicy,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, snap)
	}
	return out, nil
}

func (r pgSnapshots) ListPage(ctx context.Context, p authz.Proof, beforeRevision int64, limit int) ([]Snapshot, error) {
	chain, err := authz.Verify(p, authz.StoreSnapshotsListPage, r.tok)
	if err != nil {
		return nil, err
	}
	env, err := envOf(chain, authz.StoreSnapshotsListPage)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListSnapshotsPage(ctx, pggen.ListSnapshotsPageParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), ChainEnvID: env,
		BeforeRevision: beforeRevision, PageLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Snapshot, 0, len(rows))
	for _, row := range rows {
		snap, err := revisionSnapshotFromPG(pggen.Snapshot{
			ID: row.ID, OrgID: row.OrgID, ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
			Revision: row.Revision, SchemaRevision: row.SchemaRevision, PublishedBy: row.PublishedBy,
			PublishedAt: row.PublishedAt, PayloadPresent: row.PayloadPresent,
			CollectedAt: row.CollectedAt, CollectedPolicy: row.CollectedPolicy,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, snap)
	}
	return out, nil
}
