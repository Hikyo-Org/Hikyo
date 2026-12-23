package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pgbatch"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// The flat value model's binding layer (#50). Same discipline as repos.go:
// every method verifies the proof at the boundary against its own registered
// store operation and binds every chain parameter exclusively from the
// verified proof's resolved chain.
//
// `environment_id` is not a chain column of this table (see the migration),
// but every environment-addressed method below binds it from the proof's
// resolved chain anyway, through envOf. A caller argument never reaches it:
// the caller-facing signatures have no environment parameter at all.

// envOf reads the environment the proof resolved, and refuses a proof that has
// none. Without the refusal an environment-addressed statement minted under a
// project-depth proof would silently bind the empty string and match nothing —
// fail-closed, but silently, which is the wrong kind of closed. A proof of the
// wrong depth here is a registry or service bug, so it is loud.
func envOf(chain domain.Scope, op authz.StoreOp) (string, error) {
	if chain.Env == "" {
		return "", fmt.Errorf("store: %s addresses an environment, but its proof resolved none", op)
	}
	return string(chain.Env), nil
}

type sqliteValues struct {
	q   *sqlitegen.Queries
	tok *authz.TxToken
}

func (r sqliteValues) Get(ctx context.Context, p authz.Proof, keyID string) (ValueEntry, error) {
	chain, err := authz.Verify(p, authz.StoreValuesGet, r.tok)
	if err != nil {
		return ValueEntry{}, err
	}
	env, err := envOf(chain, authz.StoreValuesGet)
	if err != nil {
		return ValueEntry{}, err
	}
	row, err := r.q.GetValueEntry(ctx, sqlitegen.GetValueEntryParams{
		OrgID:         string(chain.Org),
		ProjectID:     string(chain.Project),
		EnvironmentID: env,
		KeyID:         keyID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		// ErrNotFound IS `absent`: the two-state presence model has no third
		// answer, and nothing underneath to fall back to.
		return ValueEntry{}, ErrNotFound
	}
	if err != nil {
		return ValueEntry{}, err
	}
	return valueFromSQLite(row)
}

func (r sqliteValues) List(ctx context.Context, p authz.Proof) ([]ValueEntry, error) {
	chain, err := authz.Verify(p, authz.StoreValuesList, r.tok)
	if err != nil {
		return nil, err
	}
	env, err := envOf(chain, authz.StoreValuesList)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListValueEntries(ctx, sqlitegen.ListValueEntriesParams{
		OrgID:         string(chain.Org),
		ProjectID:     string(chain.Project),
		EnvironmentID: env,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ValueEntry, 0, len(rows))
	for _, row := range rows {
		entry, err := valueFromSQLite(row)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, nil
}

func (r sqliteValues) ListForKeys(ctx context.Context, p authz.Proof, keyIDs []string) (map[string]ValueEntry, error) {
	chain, err := authz.Verify(p, authz.StoreValuesListForKeys, r.tok)
	if err != nil {
		return nil, err
	}
	env, err := envOf(chain, authz.StoreValuesListForKeys)
	if err != nil {
		return nil, err
	}
	rows, err := inBatches(keyIDs, func(batch []string) ([]sqlitegen.ValueEntry, error) {
		return r.q.ListValueEntriesForKeys(ctx, sqlitegen.ListValueEntriesForKeysParams{
			ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), ChainEnvID: env, KeyIds: batch,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]ValueEntry, len(rows))
	for _, row := range rows {
		if out[row.KeyID], err = valueFromSQLite(row); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r sqliteValues) SampleSecretEntry(ctx context.Context, p authz.Proof) (ValueEntry, error) {
	if _, err := authz.Verify(p, authz.StoreValuesSampleSecretEntry, r.tok); err != nil {
		return ValueEntry{}, err
	}
	row, err := r.q.SampleSecretValueEntry(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ValueEntry{}, ErrNotFound
	}
	if err != nil {
		return ValueEntry{}, err
	}
	return valueFromSQLite(row)
}

func (r sqliteValues) ListForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptValueRow, error) {
	chain, err := authz.Verify(p, authz.StoreValuesListForReencrypt, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListValueEntriesForReencrypt(ctx, sqlitegen.ListValueEntriesForReencryptParams{
		OrgID: string(chain.Org), ProjectID: string(chain.Project), ID: cursor, Limit: int64(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptValueRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, ReencryptValueRow{
			ID: row.ID, EnvironmentID: row.EnvironmentID, KeyID: row.KeyID, Ciphertext: row.Ciphertext,
		})
	}
	return out, nil
}

func (r sqliteValues) Reencrypt(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	chain, err := authz.Verify(p, authz.StoreValuesReencrypt, r.tok)
	if err != nil {
		return false, err
	}
	n, err := r.q.ReencryptValueEntry(ctx, sqlitegen.ReencryptValueEntryParams{
		Ciphertext: newCiphertext, OrgID: string(chain.Org), ProjectID: string(chain.Project),
		ID: id, Ciphertext_2: oldCiphertext,
	})
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func (r sqliteValues) EnvironmentsWithValue(ctx context.Context, p authz.Proof, keyIDs []string) (map[string][]string, error) {
	chain, err := authz.Verify(p, authz.StoreValuesEnvironmentsWithValue, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := inBatches(keyIDs, func(batch []string) ([]sqlitegen.ListValueEnvironmentsForKeysRow, error) {
		return r.q.ListValueEnvironmentsForKeys(ctx, sqlitegen.ListValueEnvironmentsForKeysParams{
			ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), KeyIds: batch,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(keyIDs))
	for _, row := range rows {
		out[row.KeyID] = append(out[row.KeyID], row.EnvironmentID)
	}
	return out, nil
}

func (r sqliteValues) CountEnvironmentValues(ctx context.Context, p authz.Proof, environmentID string) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreValuesCountEnvironment, r.tok)
	if err != nil {
		return 0, err
	}
	return r.q.CountEnvironmentValues(ctx, sqlitegen.CountEnvironmentValuesParams{
		OrgID:         string(chain.Org),
		ProjectID:     string(chain.Project),
		EnvironmentID: environmentID,
	})
}

func (r sqliteValues) ClearKey(ctx context.Context, p authz.Proof, keyID string) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreValuesClearKey, r.tok)
	if err != nil {
		return 0, err
	}
	n, err := r.q.DeleteValueEntriesForKey(ctx, sqlitegen.DeleteValueEntriesForKeyParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
		KeyID:     keyID,
	})
	return n, constraint(err)
}

func (r sqliteValues) PayloadBytesForProject(ctx context.Context, p authz.Proof) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreValuesPayloadBytesForProject, r.tok)
	if err != nil {
		return 0, err
	}
	return r.q.ProjectValueBytes(ctx, sqlitegen.ProjectValueBytesParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	})
}

func (r sqliteValues) InstancePayloadByProject(ctx context.Context, p authz.Proof) ([]ProjectPayloadBytes, error) {
	// No chain: the proof is instance-scope and addresses no tenant, which is
	// why the statement carries no conjunct and is annotated instance-scoped.
	if _, err := authz.Verify(p, authz.StoreValuesInstancePayloadByProject, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.SumValuePayloadByProject(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProjectPayloadBytes, 0, len(rows))
	for _, row := range rows {
		out = append(out, ProjectPayloadBytes{OrgID: row.OrgID, ProjectID: row.ProjectID, Bytes: row.Bytes})
	}
	return out, nil
}

func (r sqliteValues) Put(ctx context.Context, p authz.Proof, entries ...NewValueEntry) error {
	chain, err := authz.Verify(p, authz.StoreValuesPut, r.tok)
	if err != nil {
		return err
	}
	env, err := envOf(chain, authz.StoreValuesPut)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		// Delete-then-insert, never an upsert: the superseded row's id is bound
		// into its ciphertext's AAD, and reusing it for new material is the one
		// thing the encryption-model ADR forbids outright.
		if err := r.q.DeleteValueEntry(ctx, sqlitegen.DeleteValueEntryParams{
			OrgID:         string(chain.Org),
			ProjectID:     string(chain.Project),
			EnvironmentID: env,
			KeyID:         entry.KeyID,
		}); err != nil {
			return constraint(err)
		}
		if err := r.q.InsertValueEntry(ctx, sqlitegen.InsertValueEntryParams{
			ID:            entry.ID,
			OrgID:         string(chain.Org),
			ProjectID:     string(chain.Project),
			EnvironmentID: env,
			KeyID:         entry.KeyID,
			Ciphertext:    entry.Ciphertext,
			UpdatedAt:     CanonTime(entry.UpdatedAt).Format(timeFormat),
			UpdatedBy:     entry.UpdatedBy,
		}); err != nil {
			return constraint(err)
		}
	}
	return nil
}

func (r sqliteValues) Clear(ctx context.Context, p authz.Proof, keyIDs ...string) error {
	chain, err := authz.Verify(p, authz.StoreValuesClear, r.tok)
	if err != nil {
		return err
	}
	env, err := envOf(chain, authz.StoreValuesClear)
	if err != nil {
		return err
	}
	// Clearing an already-absent cell is a no-op success, not a missing row:
	// `absent` is the state, and the caller asked for that state.
	for _, keyID := range keyIDs {
		if err := r.q.DeleteValueEntry(ctx, sqlitegen.DeleteValueEntryParams{
			OrgID:         string(chain.Org),
			ProjectID:     string(chain.Project),
			EnvironmentID: env,
			KeyID:         keyID,
		}); err != nil {
			return constraint(err)
		}
	}
	return nil
}

func (r sqliteValues) ClearEnvironment(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreValuesClearEnvironment, r.tok)
	if err != nil {
		return err
	}
	env, err := envOf(chain, authz.StoreValuesClearEnvironment)
	if err != nil {
		return err
	}
	_, err = r.q.DeleteValueEntriesForEnvironment(ctx, sqlitegen.DeleteValueEntriesForEnvironmentParams{
		OrgID:         string(chain.Org),
		ProjectID:     string(chain.Project),
		EnvironmentID: env,
	})
	return constraint(err)
}

func valueFromSQLite(row sqlitegen.ValueEntry) (ValueEntry, error) {
	updated, err := parseTime("value entry", row.ID, row.UpdatedAt)
	if err != nil {
		return ValueEntry{}, err
	}
	return ValueEntry{
		ID:            row.ID,
		OrgID:         row.OrgID,
		ProjectID:     row.ProjectID,
		EnvironmentID: row.EnvironmentID,
		KeyID:         row.KeyID,
		Ciphertext:    row.Ciphertext,
		UpdatedAt:     updated,
		UpdatedBy:     row.UpdatedBy,
	}, nil
}

// --- postgres ---

type pgValues struct {
	q   *pggen.Queries
	tok *authz.TxToken
}

func (r pgValues) Get(ctx context.Context, p authz.Proof, keyID string) (ValueEntry, error) {
	chain, err := authz.Verify(p, authz.StoreValuesGet, r.tok)
	if err != nil {
		return ValueEntry{}, err
	}
	env, err := envOf(chain, authz.StoreValuesGet)
	if err != nil {
		return ValueEntry{}, err
	}
	row, err := r.q.GetValueEntry(ctx, pggen.GetValueEntryParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ChainEnvID:     env,
		KeyID:          keyID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ValueEntry{}, ErrNotFound
	}
	if err != nil {
		return ValueEntry{}, err
	}
	return valueFromPG(row), nil
}

func (r pgValues) List(ctx context.Context, p authz.Proof) ([]ValueEntry, error) {
	chain, err := authz.Verify(p, authz.StoreValuesList, r.tok)
	if err != nil {
		return nil, err
	}
	env, err := envOf(chain, authz.StoreValuesList)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListValueEntries(ctx, pggen.ListValueEntriesParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ChainEnvID:     env,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ValueEntry, 0, len(rows))
	for _, row := range rows {
		out = append(out, valueFromPG(row))
	}
	return out, nil
}

func (r pgValues) ListForKeys(ctx context.Context, p authz.Proof, keyIDs []string) (map[string]ValueEntry, error) {
	chain, err := authz.Verify(p, authz.StoreValuesListForKeys, r.tok)
	if err != nil {
		return nil, err
	}
	env, err := envOf(chain, authz.StoreValuesListForKeys)
	if err != nil {
		return nil, err
	}
	rows, err := inBatches(keyIDs, func(batch []string) ([]pggen.ValueEntry, error) {
		return r.q.ListValueEntriesForKeys(ctx, pggen.ListValueEntriesForKeysParams{
			ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), ChainEnvID: env, KeyIds: batch,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]ValueEntry, len(rows))
	for _, row := range rows {
		out[row.KeyID] = valueFromPG(row)
	}
	return out, nil
}

func (r pgValues) ListForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptValueRow, error) {
	chain, err := authz.Verify(p, authz.StoreValuesListForReencrypt, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListValueEntriesForReencrypt(ctx, pggen.ListValueEntriesForReencryptParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
		Cursor: cursor, PageLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptValueRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, ReencryptValueRow{
			ID: row.ID, EnvironmentID: row.EnvironmentID, KeyID: row.KeyID, Ciphertext: row.Ciphertext,
		})
	}
	return out, nil
}

func (r pgValues) Reencrypt(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	chain, err := authz.Verify(p, authz.StoreValuesReencrypt, r.tok)
	if err != nil {
		return false, err
	}
	n, err := r.q.ReencryptValueEntry(ctx, pggen.ReencryptValueEntryParams{
		NewCiphertext: newCiphertext, ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
		ID: id, OldCiphertext: oldCiphertext,
	})
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func (r pgValues) EnvironmentsWithValue(ctx context.Context, p authz.Proof, keyIDs []string) (map[string][]string, error) {
	chain, err := authz.Verify(p, authz.StoreValuesEnvironmentsWithValue, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := inBatches(keyIDs, func(batch []string) ([]pggen.ListValueEnvironmentsForKeysRow, error) {
		return r.q.ListValueEnvironmentsForKeys(ctx, pggen.ListValueEnvironmentsForKeysParams{
			ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), KeyIds: batch,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(keyIDs))
	for _, row := range rows {
		out[row.KeyID] = append(out[row.KeyID], row.EnvironmentID)
	}
	return out, nil
}

func (r pgValues) CountEnvironmentValues(ctx context.Context, p authz.Proof, environmentID string) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreValuesCountEnvironment, r.tok)
	if err != nil {
		return 0, err
	}
	return r.q.CountEnvironmentValues(ctx, pggen.CountEnvironmentValuesParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		EnvironmentID:  environmentID,
	})
}

func (r pgValues) ClearKey(ctx context.Context, p authz.Proof, keyID string) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreValuesClearKey, r.tok)
	if err != nil {
		return 0, err
	}
	n, err := r.q.DeleteValueEntriesForKey(ctx, pggen.DeleteValueEntriesForKeyParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		KeyID:          keyID,
	})
	return n, constraint(err)
}

func (r pgValues) PayloadBytesForProject(ctx context.Context, p authz.Proof) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreValuesPayloadBytesForProject, r.tok)
	if err != nil {
		return 0, err
	}
	return r.q.ProjectValueBytes(ctx, pggen.ProjectValueBytesParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	})
}

func (r pgValues) InstancePayloadByProject(ctx context.Context, p authz.Proof) ([]ProjectPayloadBytes, error) {
	if _, err := authz.Verify(p, authz.StoreValuesInstancePayloadByProject, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.SumValuePayloadByProject(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProjectPayloadBytes, 0, len(rows))
	for _, row := range rows {
		out = append(out, ProjectPayloadBytes{OrgID: row.OrgID, ProjectID: row.ProjectID, Bytes: row.Bytes})
	}
	return out, nil
}

func (r pgValues) SampleSecretEntry(ctx context.Context, p authz.Proof) (ValueEntry, error) {
	if _, err := authz.Verify(p, authz.StoreValuesSampleSecretEntry, r.tok); err != nil {
		return ValueEntry{}, err
	}
	row, err := r.q.SampleSecretValueEntry(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return ValueEntry{}, ErrNotFound
	}
	if err != nil {
		return ValueEntry{}, err
	}
	return valueFromPG(row), nil
}

func (r pgValues) Put(ctx context.Context, p authz.Proof, entries ...NewValueEntry) error {
	chain, err := authz.Verify(p, authz.StoreValuesPut, r.tok)
	if err != nil {
		return err
	}
	env, err := envOf(chain, authz.StoreValuesPut)
	if err != nil {
		return err
	}
	deletes := make([]pggen.DeleteValueEntryParams, 0, len(entries))
	inserts := make([]pggen.InsertValueEntryParams, 0, len(entries))
	for _, entry := range entries {
		deletes = append(deletes, pggen.DeleteValueEntryParams{
			ChainOrgID:     string(chain.Org),
			ChainProjectID: string(chain.Project),
			ChainEnvID:     env,
			KeyID:          entry.KeyID,
		})
		inserts = append(inserts, pggen.InsertValueEntryParams{
			ID:             entry.ID,
			ChainOrgID:     string(chain.Org),
			ChainProjectID: string(chain.Project),
			ChainEnvID:     env,
			KeyID:          entry.KeyID,
			Ciphertext:     entry.Ciphertext,
			UpdatedAt:      pgtype.Timestamptz{Time: CanonTime(entry.UpdatedAt), Valid: true},
			UpdatedBy:      entry.UpdatedBy,
		})
	}
	if err := pgbatch.Exec(ctx, r.q.DeleteValueEntry, deletes); err != nil {
		return constraint(err)
	}
	return constraint(pgbatch.Exec(ctx, r.q.InsertValueEntry, inserts))
}

func (r pgValues) Clear(ctx context.Context, p authz.Proof, keyIDs ...string) error {
	chain, err := authz.Verify(p, authz.StoreValuesClear, r.tok)
	if err != nil {
		return err
	}
	env, err := envOf(chain, authz.StoreValuesClear)
	if err != nil {
		return err
	}
	deletes := make([]pggen.DeleteValueEntryParams, 0, len(keyIDs))
	for _, keyID := range keyIDs {
		deletes = append(deletes, pggen.DeleteValueEntryParams{
			ChainOrgID:     string(chain.Org),
			ChainProjectID: string(chain.Project),
			ChainEnvID:     env,
			KeyID:          keyID,
		})
	}
	return constraint(pgbatch.Exec(ctx, r.q.DeleteValueEntry, deletes))
}

func (r pgValues) ClearEnvironment(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreValuesClearEnvironment, r.tok)
	if err != nil {
		return err
	}
	env, err := envOf(chain, authz.StoreValuesClearEnvironment)
	if err != nil {
		return err
	}
	_, err = r.q.DeleteValueEntriesForEnvironment(ctx, pggen.DeleteValueEntriesForEnvironmentParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ChainEnvID:     env,
	})
	return constraint(err)
}

func valueFromPG(row pggen.ValueEntry) ValueEntry {
	return ValueEntry{
		ID:            row.ID,
		OrgID:         row.OrgID,
		ProjectID:     row.ProjectID,
		EnvironmentID: row.EnvironmentID,
		KeyID:         row.KeyID,
		Ciphertext:    row.Ciphertext,
		UpdatedAt:     row.UpdatedAt.Time.UTC(),
		UpdatedBy:     row.UpdatedBy,
	}
}
