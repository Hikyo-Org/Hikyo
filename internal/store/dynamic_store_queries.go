package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
	"github.com/jackc/pgx/v5/pgtype"
)

type dynamicStoreQueries interface {
	dynamicCreateProvider(ctx context.Context, chain domain.Scope, m DynamicProviderCreate) (int64, error)
	dynamicGetProvider(ctx context.Context, chain domain.Scope, providerID string) (DynamicProviderRecord, error)
	dynamicProviderCredentialCiphertext(ctx context.Context, chain domain.Scope, providerID string) ([]byte, error)
	dynamicListProviders(ctx context.Context, chain domain.Scope) ([]DynamicProviderRecord, error)
	dynamicReplaceProviderCredential(ctx context.Context, chain domain.Scope, m DynamicProviderCredentialMutation) (int64, error)
	dynamicRevokeProviderCredential(ctx context.Context, chain domain.Scope, providerID string) (int64, error)
	dynamicDeleteProvider(ctx context.Context, chain domain.Scope, providerID string) (int64, error)
	dynamicCreateLease(ctx context.Context, chain domain.Scope, m DynamicLeaseCreate) (int64, error)
	dynamicGetLease(ctx context.Context, chain domain.Scope, leaseID string) (DynamicLease, error)
	dynamicListLiveLeasesForEnvironment(ctx context.Context, chain domain.Scope) ([]DynamicLease, error)
	dynamicListFinishedLeasesForEnvironment(ctx context.Context, chain domain.Scope, limit int) ([]DynamicLease, error)
	dynamicActiveLeaseIDsForProvider(ctx context.Context, chain domain.Scope, providerID string) ([]DynamicLease, error)
	dynamicListNonTerminalLeasesInProject(ctx context.Context, chain domain.Scope, afterID string, limit int) ([]DynamicLeaseRef, error)
	dynamicListNonTerminalLeasesInInstance(ctx context.Context, afterID string, limit int) ([]DynamicLeaseRef, error)
	dynamicLeaseExistsInInstance(ctx context.Context, leaseID string) (bool, error)
	dynamicFinishMint(ctx context.Context, chain domain.Scope, m DynamicLeaseFinishMint) (int64, error)
	dynamicReencryptProvider(ctx context.Context, chain domain.Scope, id string, newCiphertext, oldCiphertext []byte) (int64, error)
	dynamicListProvidersForReencrypt(ctx context.Context, chain domain.Scope, cursor string, limit int) ([]ReencryptFieldRow, error)
	dynamicEnqueueTransition(ctx context.Context, chain domain.Scope, m DynamicLeaseTransition) (int64, error)
	dynamicListLiveLeaseIDsForEnvironment(ctx context.Context, chain domain.Scope, limit int) ([]string, error)
	dynamicPurgeEnvironment(ctx context.Context, chain domain.Scope) error
	dynamicListActiveProviderIDsForProject(ctx context.Context, chain domain.Scope, limit int) ([]string, error)
	dynamicPurgeTombstonedProviders(ctx context.Context, chain domain.Scope) error
}
type sqliteDynamicStoreQueries struct{ queries *sqlitegen.Queries }
type pgDynamicStoreQueries struct{ queries *pggen.Queries }

func (q sqliteDynamicStoreQueries) dynamicCreateProvider(ctx context.Context, chain domain.Scope, m DynamicProviderCreate) (int64, error) {
	n, err := q.queries.DynamicCreateProvider(ctx, sqlitegen.DynamicCreateProviderParams{ID: m.ID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), Kind: m.Kind, Origin: m.Origin, TlsMode: m.TLSMode, GrantRole: m.GrantRole, Credential: m.CredentialCiphertext, At: runtimeSQLiteStamp(m.At), AuthorityPrincipalID: m.AuthorityPrincipalID})
	return n, constraint(err)
}

func (q pgDynamicStoreQueries) dynamicCreateProvider(ctx context.Context, chain domain.Scope, m DynamicProviderCreate) (int64, error) {
	n, err := q.queries.DynamicCreateProvider(ctx, pggen.DynamicCreateProviderParams{ID: m.ID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), Kind: m.Kind, Origin: m.Origin, TlsMode: m.TLSMode, GrantRole: m.GrantRole, Credential: m.CredentialCiphertext, At: pgRequiredTime(m.At), AuthorityPrincipalID: m.AuthorityPrincipalID})
	return n, constraint(err)
}

func (q sqliteDynamicStoreQueries) dynamicGetProvider(ctx context.Context, chain domain.Scope, providerID string) (DynamicProviderRecord, error) {
	c, err := q.queries.DynamicGetProvider(ctx, sqlitegen.DynamicGetProviderParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	if isNoRows(err) {
		return DynamicProviderRecord{}, ErrNotFound
	}
	if err != nil {
		return DynamicProviderRecord{}, err
	}
	return sqliteDynamicProvider(c)
}

func (q pgDynamicStoreQueries) dynamicGetProvider(ctx context.Context, chain domain.Scope, providerID string) (DynamicProviderRecord, error) {
	c, err := q.queries.DynamicGetProvider(ctx, pggen.DynamicGetProviderParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	if isNoRows(err) {
		return DynamicProviderRecord{}, ErrNotFound
	}
	if err != nil {
		return DynamicProviderRecord{}, err
	}
	return pgDynamicProvider(c)
}

func (q sqliteDynamicStoreQueries) dynamicProviderCredentialCiphertext(ctx context.Context, chain domain.Scope, providerID string) ([]byte, error) {
	value, err := q.queries.DynamicProviderCredentialCiphertext(ctx, sqlitegen.DynamicProviderCredentialCiphertextParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	return value, err
}

func (q pgDynamicStoreQueries) dynamicProviderCredentialCiphertext(ctx context.Context, chain domain.Scope, providerID string) ([]byte, error) {
	value, err := q.queries.DynamicProviderCredentialCiphertext(ctx, pggen.DynamicProviderCredentialCiphertextParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	return value, err
}

func (q sqliteDynamicStoreQueries) dynamicListProviders(ctx context.Context, chain domain.Scope) ([]DynamicProviderRecord, error) {
	rows, err := q.queries.DynamicListProviders(ctx, sqlitegen.DynamicListProvidersParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c sqlitegen.DynamicListProvidersRow) (DynamicProviderRecord, error) {
		return sqliteDynamicProvider(sqlitegen.DynamicGetProviderRow(c))
	})
}

func (q pgDynamicStoreQueries) dynamicListProviders(ctx context.Context, chain domain.Scope) ([]DynamicProviderRecord, error) {
	rows, err := q.queries.DynamicListProviders(ctx, pggen.DynamicListProvidersParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c pggen.DynamicListProvidersRow) (DynamicProviderRecord, error) {
		return pgDynamicProvider(pggen.DynamicGetProviderRow(c))
	})
}

func (q sqliteDynamicStoreQueries) dynamicReplaceProviderCredential(ctx context.Context, chain domain.Scope, m DynamicProviderCredentialMutation) (int64, error) {
	n, err := q.queries.DynamicReplaceProviderCredential(ctx, sqlitegen.DynamicReplaceProviderCredentialParams{Credential: m.CredentialCiphertext, At: runtimeSQLiteStamp(m.At), ProviderID: m.ProviderID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	return n, constraint(err)
}

func (q pgDynamicStoreQueries) dynamicReplaceProviderCredential(ctx context.Context, chain domain.Scope, m DynamicProviderCredentialMutation) (int64, error) {
	n, err := q.queries.DynamicReplaceProviderCredential(ctx, pggen.DynamicReplaceProviderCredentialParams{Credential: m.CredentialCiphertext, At: pgRequiredTime(m.At), ProviderID: m.ProviderID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	return n, constraint(err)
}

func (q sqliteDynamicStoreQueries) dynamicRevokeProviderCredential(ctx context.Context, chain domain.Scope, providerID string) (int64, error) {
	n, err := q.queries.DynamicRevokeProviderCredential(ctx, sqlitegen.DynamicRevokeProviderCredentialParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	return n, constraint(err)
}

func (q pgDynamicStoreQueries) dynamicRevokeProviderCredential(ctx context.Context, chain domain.Scope, providerID string) (int64, error) {
	n, err := q.queries.DynamicRevokeProviderCredential(ctx, pggen.DynamicRevokeProviderCredentialParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	return n, constraint(err)
}

func (q sqliteDynamicStoreQueries) dynamicDeleteProvider(ctx context.Context, chain domain.Scope, providerID string) (int64, error) {
	n, err := q.queries.DynamicDeleteProvider(ctx, sqlitegen.DynamicDeleteProviderParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	return n, constraint(err)
}

func (q pgDynamicStoreQueries) dynamicDeleteProvider(ctx context.Context, chain domain.Scope, providerID string) (int64, error) {
	n, err := q.queries.DynamicDeleteProvider(ctx, pggen.DynamicDeleteProviderParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	return n, constraint(err)
}

func (q sqliteDynamicStoreQueries) dynamicCreateLease(ctx context.Context, chain domain.Scope, m DynamicLeaseCreate) (int64, error) {
	grace := m.At.Add(mintRecoveryGrace)
	n, err := q.queries.DynamicCreateLease(ctx, sqlitegen.DynamicCreateLeaseParams{ID: m.ID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env), ProviderID: m.ProviderID, PrincipalID: m.PrincipalID, PrincipalClass: m.PrincipalClass, ProviderHandle: m.ProviderHandle, MaxTtlSeconds: m.MaxTTLSeconds, At: fixedStamp(m.At), Grace: fixedStamp(grace)})
	return n, constraint(err)
}

func (q pgDynamicStoreQueries) dynamicCreateLease(ctx context.Context, chain domain.Scope, m DynamicLeaseCreate) (int64, error) {
	grace := m.At.Add(mintRecoveryGrace)
	n, err := q.queries.DynamicCreateLease(ctx, pggen.DynamicCreateLeaseParams{ID: m.ID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env), ProviderID: m.ProviderID, PrincipalID: m.PrincipalID, PrincipalClass: m.PrincipalClass, ProviderHandle: m.ProviderHandle, MaxTtlSeconds: m.MaxTTLSeconds, At: pgRequiredTime(m.At), Grace: pgRequiredTime(grace)})
	return n, constraint(err)
}

func (q sqliteDynamicStoreQueries) dynamicGetLease(ctx context.Context, chain domain.Scope, leaseID string) (DynamicLease, error) {
	c, err := q.queries.DynamicGetLease(ctx, sqlitegen.DynamicGetLeaseParams{LeaseID: leaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
	if isNoRows(err) {
		return DynamicLease{}, ErrNotFound
	}
	if err != nil {
		return DynamicLease{}, err
	}
	return sqliteDynamicLease(c)
}

func (q pgDynamicStoreQueries) dynamicGetLease(ctx context.Context, chain domain.Scope, leaseID string) (DynamicLease, error) {
	c, err := q.queries.DynamicGetLease(ctx, pggen.DynamicGetLeaseParams{LeaseID: leaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
	if isNoRows(err) {
		return DynamicLease{}, ErrNotFound
	}
	if err != nil {
		return DynamicLease{}, err
	}
	return pgDynamicLease(c)
}

func (q sqliteDynamicStoreQueries) dynamicListLiveLeasesForEnvironment(ctx context.Context, chain domain.Scope) ([]DynamicLease, error) {
	rows, err := q.queries.DynamicListLiveLeasesForEnvironment(ctx, sqlitegen.DynamicListLiveLeasesForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c sqlitegen.DynamicListLiveLeasesForEnvironmentRow) (DynamicLease, error) {
		return sqliteDynamicLease(sqlitegen.DynamicGetLeaseRow(c))
	})
}

func (q sqliteDynamicStoreQueries) dynamicListFinishedLeasesForEnvironment(ctx context.Context, chain domain.Scope, limit int) ([]DynamicLease, error) {
	rows, err := q.queries.DynamicListFinishedLeasesForEnvironment(ctx, sqlitegen.DynamicListFinishedLeasesForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env), PageLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c sqlitegen.DynamicListFinishedLeasesForEnvironmentRow) (DynamicLease, error) {
		return sqliteDynamicLease(sqlitegen.DynamicGetLeaseRow(c))
	})
}

func (q pgDynamicStoreQueries) dynamicListLiveLeasesForEnvironment(ctx context.Context, chain domain.Scope) ([]DynamicLease, error) {
	rows, err := q.queries.DynamicListLiveLeasesForEnvironment(ctx, pggen.DynamicListLiveLeasesForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c pggen.DynamicListLiveLeasesForEnvironmentRow) (DynamicLease, error) {
		return pgDynamicLease(pggen.DynamicGetLeaseRow(c))
	})
}

func (q pgDynamicStoreQueries) dynamicListFinishedLeasesForEnvironment(ctx context.Context, chain domain.Scope, limit int) ([]DynamicLease, error) {
	rows, err := q.queries.DynamicListFinishedLeasesForEnvironment(ctx, pggen.DynamicListFinishedLeasesForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env), PageLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c pggen.DynamicListFinishedLeasesForEnvironmentRow) (DynamicLease, error) {
		return pgDynamicLease(pggen.DynamicGetLeaseRow(c))
	})
}

func (q sqliteDynamicStoreQueries) dynamicActiveLeaseIDsForProvider(ctx context.Context, chain domain.Scope, providerID string) ([]DynamicLease, error) {
	rows, err := q.queries.DynamicActiveLeaseIDsForProvider(ctx, sqlitegen.DynamicActiveLeaseIDsForProviderParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c sqlitegen.DynamicActiveLeaseIDsForProviderRow) (DynamicLease, error) {
		return sqliteDynamicLease(sqlitegen.DynamicGetLeaseRow(c))
	})
}

func (q pgDynamicStoreQueries) dynamicActiveLeaseIDsForProvider(ctx context.Context, chain domain.Scope, providerID string) ([]DynamicLease, error) {
	rows, err := q.queries.DynamicActiveLeaseIDsForProvider(ctx, pggen.DynamicActiveLeaseIDsForProviderParams{ProviderID: providerID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c pggen.DynamicActiveLeaseIDsForProviderRow) (DynamicLease, error) {
		return pgDynamicLease(pggen.DynamicGetLeaseRow(c))
	})
}

func (q sqliteDynamicStoreQueries) dynamicListNonTerminalLeasesInProject(ctx context.Context, chain domain.Scope, afterID string, limit int) ([]DynamicLeaseRef, error) {
	rows, err := q.queries.DynamicListNonTerminalLeasesInProject(ctx, sqlitegen.DynamicListNonTerminalLeasesInProjectParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), AfterID: afterID, RowLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c sqlitegen.DynamicListNonTerminalLeasesInProjectRow) (DynamicLeaseRef, error) {
		return DynamicLeaseRef(c), nil
	})
}

func (q pgDynamicStoreQueries) dynamicListNonTerminalLeasesInProject(ctx context.Context, chain domain.Scope, afterID string, limit int) ([]DynamicLeaseRef, error) {
	if limit < 1 || limit > domain.MaxIncidentPage {
		return nil, domain.ErrInvalid
	}
	rows, err := q.queries.DynamicListNonTerminalLeasesInProject(ctx, pggen.DynamicListNonTerminalLeasesInProjectParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), AfterID: afterID, RowLimit: int32(limit)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c pggen.DynamicListNonTerminalLeasesInProjectRow) (DynamicLeaseRef, error) {
		return DynamicLeaseRef(c), nil
	})
}

func (q sqliteDynamicStoreQueries) dynamicLeaseExistsInInstance(ctx context.Context, leaseID string) (bool, error) {
	n, err := q.queries.DynamicLeaseExistsInInstance(ctx, leaseID)
	return n > 0, err
}

func (q pgDynamicStoreQueries) dynamicLeaseExistsInInstance(ctx context.Context, leaseID string) (bool, error) {
	n, err := q.queries.DynamicLeaseExistsInInstance(ctx, leaseID)
	return n > 0, err
}

func (q sqliteDynamicStoreQueries) dynamicListNonTerminalLeasesInInstance(ctx context.Context, afterID string, limit int) ([]DynamicLeaseRef, error) {
	rows, err := q.queries.DynamicListNonTerminalLeasesInInstance(ctx, sqlitegen.DynamicListNonTerminalLeasesInInstanceParams{AfterID: afterID, RowLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c sqlitegen.DynamicListNonTerminalLeasesInInstanceRow) (DynamicLeaseRef, error) {
		return DynamicLeaseRef(c), nil
	})
}

func (q pgDynamicStoreQueries) dynamicListNonTerminalLeasesInInstance(ctx context.Context, afterID string, limit int) ([]DynamicLeaseRef, error) {
	if limit < 1 || limit > domain.MaxIncidentPage {
		return nil, domain.ErrInvalid
	}
	rows, err := q.queries.DynamicListNonTerminalLeasesInInstance(ctx, pggen.DynamicListNonTerminalLeasesInInstanceParams{AfterID: afterID, RowLimit: int32(limit)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c pggen.DynamicListNonTerminalLeasesInInstanceRow) (DynamicLeaseRef, error) {
		return DynamicLeaseRef(c), nil
	})
}

func (q sqliteDynamicStoreQueries) dynamicFinishMint(ctx context.Context, chain domain.Scope, m DynamicLeaseFinishMint) (int64, error) {
	n, err := q.queries.DynamicFinishMint(ctx, sqlitegen.DynamicFinishMintParams{State: m.State, IssuedAt: sql.NullString{String: fixedStamp(m.IssuedAt), Valid: m.State == "active"}, ExpiresAt: sql.NullString{String: fixedStamp(m.ExpiresAt), Valid: m.State == "active"}, At: fixedStamp(m.At), NextAttemptAt: fixedStamp(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
	return n, constraint(err)
}

func (q pgDynamicStoreQueries) dynamicFinishMint(ctx context.Context, chain domain.Scope, m DynamicLeaseFinishMint) (int64, error) {
	n, err := q.queries.DynamicFinishMint(ctx, pggen.DynamicFinishMintParams{State: m.State, IssuedAt: pgtype.Timestamptz{Time: CanonTime(m.IssuedAt), Valid: m.State == "active"}, ExpiresAt: pgtype.Timestamptz{Time: CanonTime(m.ExpiresAt), Valid: m.State == "active"}, At: pgRequiredTime(m.At), NextAttemptAt: pgRequiredTime(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
	return n, constraint(err)
}

func (q sqliteDynamicStoreQueries) dynamicReencryptProvider(ctx context.Context, chain domain.Scope, id string, newCiphertext, oldCiphertext []byte) (int64, error) {
	n, err := q.queries.DynamicReencryptProvider(ctx, sqlitegen.DynamicReencryptProviderParams{NewCiphertext: newCiphertext, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ID: id, OldCiphertext: oldCiphertext})
	return n, constraint(err)
}

func (q pgDynamicStoreQueries) dynamicReencryptProvider(ctx context.Context, chain domain.Scope, id string, newCiphertext, oldCiphertext []byte) (int64, error) {
	n, err := q.queries.DynamicReencryptProvider(ctx, pggen.DynamicReencryptProviderParams{NewCiphertext: newCiphertext, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ID: id, OldCiphertext: oldCiphertext})
	return n, constraint(err)
}

func (q sqliteDynamicStoreQueries) dynamicListProvidersForReencrypt(ctx context.Context, chain domain.Scope, cursor string, limit int) ([]ReencryptFieldRow, error) {
	rows, err := q.queries.DynamicListProvidersForReencrypt(ctx, sqlitegen.DynamicListProvidersForReencryptParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), Cursor: cursor, PageLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c sqlitegen.DynamicListProvidersForReencryptRow) (ReencryptFieldRow, error) {
		out := ReencryptFieldRow{ID: c.ID, Owner: c.ID, Ciphertext: c.AdminCredentialCiphertext}
		return out, nil
	})
}

func (q pgDynamicStoreQueries) dynamicListProvidersForReencrypt(ctx context.Context, chain domain.Scope, cursor string, limit int) ([]ReencryptFieldRow, error) {
	rows, err := q.queries.DynamicListProvidersForReencrypt(ctx, pggen.DynamicListProvidersForReencryptParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), Cursor: cursor, PageLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(c pggen.DynamicListProvidersForReencryptRow) (ReencryptFieldRow, error) {
		out := ReencryptFieldRow{ID: c.ID, Owner: c.ID, Ciphertext: c.AdminCredentialCiphertext}
		return out, nil
	})
}

func (q sqliteDynamicStoreQueries) dynamicEnqueueTransition(ctx context.Context, chain domain.Scope, m DynamicLeaseTransition) (int64, error) {
	var n int64
	var err error
	switch m.State {
	case "revoking":
		if m.MaxTTLSeconds > 0 {
			n, err = q.queries.DynamicEnqueueRevokingWithTTL(ctx, sqlitegen.DynamicEnqueueRevokingWithTTLParams{State: m.State, MaxTtlSeconds: m.MaxTTLSeconds, At: fixedStamp(m.At), NextAttemptAt: fixedStamp(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		} else {
			n, err = q.queries.DynamicEnqueueRevoking(ctx, sqlitegen.DynamicEnqueueRevokingParams{State: m.State, At: fixedStamp(m.At), NextAttemptAt: fixedStamp(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		}
	case "renewing":
		if m.MaxTTLSeconds > 0 {
			n, err = q.queries.DynamicEnqueueRenewingWithTTL(ctx, sqlitegen.DynamicEnqueueRenewingWithTTLParams{State: m.State, MaxTtlSeconds: m.MaxTTLSeconds, At: fixedStamp(m.At), NextAttemptAt: fixedStamp(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		} else {
			n, err = q.queries.DynamicEnqueueRenewing(ctx, sqlitegen.DynamicEnqueueRenewingParams{State: m.State, At: fixedStamp(m.At), NextAttemptAt: fixedStamp(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		}
	case "unknown":
		if m.MaxTTLSeconds > 0 {
			n, err = q.queries.DynamicEnqueueUnknownWithTTL(ctx, sqlitegen.DynamicEnqueueUnknownWithTTLParams{State: m.State, MaxTtlSeconds: m.MaxTTLSeconds, At: fixedStamp(m.At), NextAttemptAt: fixedStamp(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		} else {
			n, err = q.queries.DynamicEnqueueUnknown(ctx, sqlitegen.DynamicEnqueueUnknownParams{State: m.State, At: fixedStamp(m.At), NextAttemptAt: fixedStamp(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		}
	default:
		return 0, errors.New("store: unknown lease transition target state")
	}
	return n, constraint(err)
}

func (q pgDynamicStoreQueries) dynamicEnqueueTransition(ctx context.Context, chain domain.Scope, m DynamicLeaseTransition) (int64, error) {
	var n int64
	var err error
	switch m.State {
	case "revoking":
		if m.MaxTTLSeconds > 0 {
			n, err = q.queries.DynamicEnqueueRevokingWithTTL(ctx, pggen.DynamicEnqueueRevokingWithTTLParams{State: m.State, MaxTtlSeconds: m.MaxTTLSeconds, At: pgRequiredTime(m.At), NextAttemptAt: pgRequiredTime(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		} else {
			n, err = q.queries.DynamicEnqueueRevoking(ctx, pggen.DynamicEnqueueRevokingParams{State: m.State, At: pgRequiredTime(m.At), NextAttemptAt: pgRequiredTime(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		}
	case "renewing":
		if m.MaxTTLSeconds > 0 {
			n, err = q.queries.DynamicEnqueueRenewingWithTTL(ctx, pggen.DynamicEnqueueRenewingWithTTLParams{State: m.State, MaxTtlSeconds: m.MaxTTLSeconds, At: pgRequiredTime(m.At), NextAttemptAt: pgRequiredTime(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		} else {
			n, err = q.queries.DynamicEnqueueRenewing(ctx, pggen.DynamicEnqueueRenewingParams{State: m.State, At: pgRequiredTime(m.At), NextAttemptAt: pgRequiredTime(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		}
	case "unknown":
		if m.MaxTTLSeconds > 0 {
			n, err = q.queries.DynamicEnqueueUnknownWithTTL(ctx, pggen.DynamicEnqueueUnknownWithTTLParams{State: m.State, MaxTtlSeconds: m.MaxTTLSeconds, At: pgRequiredTime(m.At), NextAttemptAt: pgRequiredTime(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		} else {
			n, err = q.queries.DynamicEnqueueUnknown(ctx, pggen.DynamicEnqueueUnknownParams{State: m.State, At: pgRequiredTime(m.At), NextAttemptAt: pgRequiredTime(m.NextAttemptAt), LeaseID: m.LeaseID, ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)})
		}
	default:
		return 0, errors.New("store: unknown lease transition target state")
	}
	return n, constraint(err)
}

func sqliteDynamicProvider(c sqlitegen.DynamicGetProviderRow) (DynamicProviderRecord, error) {
	out := DynamicProviderRecord{ID: c.ID, Kind: c.Kind, Origin: c.Origin, TLSMode: c.TlsMode, GrantRole: c.GrantRole, CredentialPresent: c.CredentialPresent == 1, CredentialSetAt: c.CredentialSetAt.String, AuthorityPrincipalID: c.AuthorityPrincipalID, State: c.State, CreatedAt: c.CreatedAt}
	if err := normalizeStoredTimes(&out.CredentialSetAt, &out.CreatedAt); err != nil {
		return DynamicProviderRecord{}, err
	}
	return out, nil
}

func pgDynamicProvider(c pggen.DynamicGetProviderRow) (DynamicProviderRecord, error) {
	out := DynamicProviderRecord{ID: c.ID, Kind: c.Kind, Origin: c.Origin, TLSMode: c.TlsMode, GrantRole: c.GrantRole, CredentialPresent: c.CredentialPresent == 1, CredentialSetAt: pgStoredStamp(c.CredentialSetAt), AuthorityPrincipalID: c.AuthorityPrincipalID, State: c.State, CreatedAt: pgStoredStamp(c.CreatedAt)}
	if err := normalizeStoredTimes(&out.CredentialSetAt, &out.CreatedAt); err != nil {
		return DynamicProviderRecord{}, err
	}
	return out, nil
}

func sqliteDynamicLease(c sqlitegen.DynamicGetLeaseRow) (DynamicLease, error) {
	out := DynamicLease{ID: c.ID, ProviderID: c.ProviderID, EnvironmentID: c.EnvironmentID, PrincipalID: c.PrincipalID, PrincipalClass: c.PrincipalClass, ProviderHandle: c.ProviderHandle, State: c.State, IssuedAt: c.IssuedAt.String, ExpiresAt: c.ExpiresAt.String, MaxTTLSeconds: c.MaxTtlSeconds, LastTransitionAt: c.LastTransitionAt, CreatedAt: c.CreatedAt}
	if err := normalizeStoredTimes(&out.IssuedAt, &out.ExpiresAt, &out.LastTransitionAt, &out.CreatedAt); err != nil {
		return DynamicLease{}, err
	}
	return out, nil
}

func pgDynamicLease(c pggen.DynamicGetLeaseRow) (DynamicLease, error) {
	out := DynamicLease{ID: c.ID, ProviderID: c.ProviderID, EnvironmentID: c.EnvironmentID, PrincipalID: c.PrincipalID, PrincipalClass: c.PrincipalClass, ProviderHandle: c.ProviderHandle, State: c.State, IssuedAt: pgStoredStamp(c.IssuedAt), ExpiresAt: pgStoredStamp(c.ExpiresAt), MaxTTLSeconds: c.MaxTtlSeconds, LastTransitionAt: pgStoredStamp(c.LastTransitionAt), CreatedAt: pgStoredStamp(c.CreatedAt)}
	if err := normalizeStoredTimes(&out.IssuedAt, &out.ExpiresAt, &out.LastTransitionAt, &out.CreatedAt); err != nil {
		return DynamicLease{}, err
	}
	return out, nil
}

func (q sqliteDynamicStoreQueries) dynamicListLiveLeaseIDsForEnvironment(ctx context.Context, chain domain.Scope, limit int) ([]string, error) {
	return q.queries.DynamicListLiveLeaseIDsForEnvironment(ctx, sqlitegen.DynamicListLiveLeaseIDsForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env), RowLimit: int64(limit)})
}

func (q pgDynamicStoreQueries) dynamicListLiveLeaseIDsForEnvironment(ctx context.Context, chain domain.Scope, limit int) ([]string, error) {
	rowLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}
	return q.queries.DynamicListLiveLeaseIDsForEnvironment(ctx, pggen.DynamicListLiveLeaseIDsForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env), RowLimit: rowLimit})
}

func (q sqliteDynamicStoreQueries) dynamicPurgeEnvironment(ctx context.Context, chain domain.Scope) error {
	if err := q.queries.DynamicPurgeEffectsForEnvironment(ctx, sqlitegen.DynamicPurgeEffectsForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)}); err != nil {
		return constraint(err)
	}
	return constraint(q.queries.DynamicPurgeLeasesForEnvironment(ctx, sqlitegen.DynamicPurgeLeasesForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)}))
}

func (q pgDynamicStoreQueries) dynamicPurgeEnvironment(ctx context.Context, chain domain.Scope) error {
	if err := q.queries.DynamicPurgeEffectsForEnvironment(ctx, pggen.DynamicPurgeEffectsForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)}); err != nil {
		return constraint(err)
	}
	return constraint(q.queries.DynamicPurgeLeasesForEnvironment(ctx, pggen.DynamicPurgeLeasesForEnvironmentParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), ChainEnv: string(chain.Env)}))
}

func (q sqliteDynamicStoreQueries) dynamicListActiveProviderIDsForProject(ctx context.Context, chain domain.Scope, limit int) ([]string, error) {
	return q.queries.DynamicListActiveProviderIDsForProject(ctx, sqlitegen.DynamicListActiveProviderIDsForProjectParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), RowLimit: int64(limit)})
}

func (q pgDynamicStoreQueries) dynamicListActiveProviderIDsForProject(ctx context.Context, chain domain.Scope, limit int) ([]string, error) {
	rowLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}
	return q.queries.DynamicListActiveProviderIDsForProject(ctx, pggen.DynamicListActiveProviderIDsForProjectParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project), RowLimit: rowLimit})
}

func (q sqliteDynamicStoreQueries) dynamicPurgeTombstonedProviders(ctx context.Context, chain domain.Scope) error {
	return constraint(q.queries.DynamicPurgeTombstonedProvidersForProject(ctx, sqlitegen.DynamicPurgeTombstonedProvidersForProjectParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project)}))
}

func (q pgDynamicStoreQueries) dynamicPurgeTombstonedProviders(ctx context.Context, chain domain.Scope) error {
	return constraint(q.queries.DynamicPurgeTombstonedProvidersForProject(ctx, pggen.DynamicPurgeTombstonedProvidersForProjectParams{ChainOrg: string(chain.Org), ChainProject: string(chain.Project)}))
}
