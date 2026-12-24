package service

import (
	"context"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// This file holds the bounded keyset page reads the MCP adapter maps its five
// tools onto (#629). Each mirrors its unbounded sibling exactly -- same
// authorization operation, same transaction, same in-transaction identity
// resolution -- and differs only by pushing the cursor and limit into the store
// query, so no whole collection is materialized to slice a limit afterwards.
// The transport owns the opaque cursor; a method here takes only the decoded
// keyset position and the page size.

// ListPage is the bounded keyset read behind hikyo_list_environments. The
// stable order matches List exactly: display order then UNIQUE environment
// name. afterDisplayOrder is -1 and afterName is "" for the first page.
func (s *Environments) ListPage(ctx context.Context, actor Actor, scope domain.Scope, afterDisplayOrder int64, afterName string, limit int) ([]Environment, error) {
	var rows []store.Environment
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		_, p, err := authorize(ctx, az, actor, authz.OpEnvList, scope, time.Now().UTC())
		if err != nil {
			return err
		}
		rows, err = r.Environments().ListPage(ctx, p, afterDisplayOrder, afterName, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([]Environment, 0, len(rows))
	for _, row := range rows {
		out = append(out, environmentOf(row))
	}
	return out, nil
}

// ListPage is the bounded keyset read behind hikyo_list_definitions. The stable
// order is the UNIQUE key name; afterName is "" for the first page. Presence is
// read for the page's keys, never by listing the project's presence rows. The
// schema revision rides along exactly as the unbounded List returns it.
func (s *Keys) ListPage(ctx context.Context, actor Actor, scope domain.Scope, afterName string, limit int) ([]Key, int64, error) {
	var out []Key
	var revision int64
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		_, p, err := authorize(ctx, az, actor, authz.OpKeyList, scope, time.Now().UTC())
		if err != nil {
			return err
		}
		rows, err := r.Catalogue().ListPage(ctx, p, afterName, limit)
		if err != nil {
			return err
		}
		revision, err = r.Catalogue().SchemaRevision(ctx, p)
		if err != nil {
			return err
		}
		presence, err := r.Catalogue().PresenceForKeys(ctx, p, catalogueKeyIDs(rows))
		if err != nil {
			return err
		}
		presenceByKey := indexPresenceByKey(presence)
		out = make([]Key, 0, len(rows))
		for _, row := range rows {
			key, err := keyOf(row, presenceByKey[row.ID])
			if err != nil {
				return err
			}
			out = append(out, key)
		}
		return nil
	})
	return out, revision, err
}

func catalogueKeyIDs(keys []store.CatalogueKey) []string {
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.ID)
	}
	return ids
}

// ListPage is the bounded keyset read behind hikyo_inspect_configuration. It
// pages the catalogue by the UNIQUE key name and reads the cells of the page's
// keys together; reveal is always false, so `config` plaintext appears and
// a `secret` cell carries only its classification and set/absent presence.
func (s *Values) ListPage(ctx context.Context, actor Actor, scope domain.Scope, afterName string, limit int) ([]ValueCell, error) {
	sealer, err := sealerFor(ctx, s.DB, s.Keyring, actor, authz.OpValueList, scope)
	if err != nil {
		return nil, err
	}
	var out []ValueCell
	err = tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		_, p, err := authorize(ctx, az, actor, authz.OpValueList, scope, time.Now().UTC())
		if err != nil {
			return err
		}
		keys, err := r.Catalogue().ListPage(ctx, p, afterName, limit)
		if err != nil {
			return err
		}
		entries, err := r.Values().ListForKeys(ctx, p, catalogueKeyIDs(keys))
		if err != nil {
			return err
		}
		out = make([]ValueCell, 0, len(keys))
		for _, key := range keys {
			cell := ValueCell{KeyID: key.ID, Name: key.Name, Classification: key.Classification}
			// No entry is `absent`: not an error, not a fallback.
			if entry, ok := entries[key.ID]; ok {
				cell.Set = true
				cell.UpdatedAt = entry.UpdatedAt
				cell.UpdatedBy = entry.UpdatedBy
				// `config` plaintext rides `read`; `secret` plaintext is never
				// opened on this reveal-false path.
				if key.Classification == string(schema.Config) {
					plain, err := openCell(sealer, entry)
					if err != nil {
						return err
					}
					cell.Value = plain
					cell.Revealed = true
				}
			}
			out = append(out, cell)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PendingDraftsPage is the bounded keyset read behind hikyo_list_pending_changes.
// The owner is the caller resolved inside the transaction, and the stable order
// is the UNIQUE draft key_id; afterKeyID is "" for the first page. `config`
// draft plaintext may appear; a `secret` or unset draft never carries material.
func (s *Revisions) PendingDraftsPage(ctx context.Context, actor Actor, scope domain.Scope, afterKeyID string, limit int) ([]PendingDraft, error) {
	sealer, err := sealerFor(ctx, s.DB, s.Keyring, actor, authz.OpValuePendingList, scope)
	if err != nil {
		return nil, err
	}
	var out []PendingDraft
	err = tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		out = nil
		caller, p, err := authorize(ctx, az, actor, authz.OpValuePendingList, scope, s.now())
		if err != nil {
			return err
		}
		changes, err := r.Pending().ListForOwnerInEnvironmentPage(ctx, p, string(caller.Principal), afterKeyID, limit)
		if err != nil {
			return err
		}
		declarations, err := environmentParameters(ctx, r.Environments(), p)
		if err != nil {
			return err
		}
		keyIDs := make([]string, 0, len(changes))
		for _, change := range changes {
			keyIDs = append(keyIDs, change.KeyID)
		}
		keys, err := r.Catalogue().ListByID(ctx, p, keyIDs)
		if err != nil {
			return err
		}
		presence, err := r.Catalogue().PresenceForKeys(ctx, p, keyIDs)
		if err != nil {
			return err
		}
		presenceByKey := indexPresenceByKey(presence)
		out = make([]PendingDraft, 0, len(changes))
		for _, change := range changes {
			key, ok := keys[change.KeyID]
			if !ok {
				return fmt.Errorf("service: pending change %s references key %s: %w", change.ID, change.KeyID, domain.ErrNotFound)
			}
			draft, err := pendingDraftView(change, key, presenceByKey[change.KeyID], sealer, declarations)
			if err != nil {
				return err
			}

			out = append(out, draft)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// HistoryPage is the bounded keyset read behind hikyo_list_revisions. It is
// History under its MCP-facing name: the same page shape, the same stable
// order (the UNIQUE revision, descending) and the same first-page sentinel.
func (s *Revisions) HistoryPage(ctx context.Context, actor Actor, scope domain.Scope, beforeRevision int64, limit int) ([]RevisionView, error) {
	return s.History(ctx, actor, scope, beforeRevision, limit)
}
