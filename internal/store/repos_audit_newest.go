package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// Newest-first interactive pages. PageTenant and PageInstance reach these after
// the same proof, bounds and retention checks as the oldest-first pages.

func auditEvents[R any](rows []R, convert func(R) (AuditEvent, error)) ([]AuditEvent, error) {
	out := make([]AuditEvent, 0, len(rows))
	for _, r := range rows {
		ev, err := convert(r)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

func (a sqliteAudit) pageTenantNewest(ctx context.Context, chain domain.Scope, level domain.Level, f AuditFilter, from, to time.Time) ([]AuditEvent, error) {
	fromArg, toArg := audit.FormatTime(from), audit.FormatTime(to)
	var rows []sqlitegen.AuditTenantEvent
	var err error
	switch level {
	case domain.LevelOrg:
		rows, err = a.q.PageTenantAuditOrgNewest(ctx, sqlitegen.PageTenantAuditOrgNewestParams{
			ChainOrgID: string(chain.Org),
			BeforeSeq:  f.AfterSeq, FromTime: fromArg, ToTime: toArg, PageLimit: int64(f.Limit),
		})
	case domain.LevelProject:
		rows, err = a.q.PageTenantAuditProjectNewest(ctx, sqlitegen.PageTenantAuditProjectNewestParams{
			ChainOrgID: string(chain.Org), ChainProjectID: sql.NullString{String: string(chain.Project), Valid: true},
			BeforeSeq: f.AfterSeq, FromTime: fromArg, ToTime: toArg, PageLimit: int64(f.Limit),
		})
	case domain.LevelEnv:
		rows, err = a.q.PageTenantAuditEnvNewest(ctx, sqlitegen.PageTenantAuditEnvNewestParams{
			ChainOrgID: string(chain.Org), ChainProjectID: sql.NullString{String: string(chain.Project), Valid: true},
			ChainEnvID: sql.NullString{String: string(chain.Env), Valid: true},
			BeforeSeq:  f.AfterSeq, FromTime: fromArg, ToTime: toArg, PageLimit: int64(f.Limit),
		})
	default:
		return nil, errors.New("store: tenant audit page with an empty chain")
	}
	if err != nil {
		return nil, err
	}
	return auditEvents(rows, auditEventFromSQLiteTenant)
}

func (a sqliteAudit) pageInstanceNewest(ctx context.Context, f AuditFilter, from, to time.Time) ([]AuditEvent, error) {
	fromArg, toArg := audit.FormatTime(from), audit.FormatTime(to)
	rows, err := a.q.PageInstanceAuditNewest(ctx, sqlitegen.PageInstanceAuditNewestParams{
		BeforeSeq: f.AfterSeq, FromTime: fromArg, ToTime: toArg, PageLimit: int64(f.Limit),
	})
	if err != nil {
		return nil, err
	}
	return auditEvents(rows, auditEventFromSQLiteInstance)
}

func (a pgAudit) pageTenantNewest(ctx context.Context, chain domain.Scope, level domain.Level, f AuditFilter, from, to time.Time) ([]AuditEvent, error) {
	fromArg, toArg := pgtype.Timestamptz{Time: from, Valid: true}, pgtype.Timestamptz{Time: to, Valid: true}
	pageLimit := int32(f.Limit) //nolint:gosec // bounds() clamps Limit to AuditMaxPageSize
	var rows []pggen.AuditTenantEvent
	var err error
	switch level {
	case domain.LevelOrg:
		rows, err = a.q.PageTenantAuditOrgNewest(ctx, pggen.PageTenantAuditOrgNewestParams{
			ChainOrgID: string(chain.Org),
			BeforeSeq:  f.AfterSeq, FromTime: fromArg, ToTime: toArg, PageLimit: pageLimit,
		})
	case domain.LevelProject:
		rows, err = a.q.PageTenantAuditProjectNewest(ctx, pggen.PageTenantAuditProjectNewestParams{
			ChainOrgID: string(chain.Org), ChainProjectID: pgtype.Text{String: string(chain.Project), Valid: true},
			BeforeSeq: f.AfterSeq, FromTime: fromArg, ToTime: toArg, PageLimit: pageLimit,
		})
	case domain.LevelEnv:
		rows, err = a.q.PageTenantAuditEnvNewest(ctx, pggen.PageTenantAuditEnvNewestParams{
			ChainOrgID: string(chain.Org), ChainProjectID: pgtype.Text{String: string(chain.Project), Valid: true},
			ChainEnvID: pgtype.Text{String: string(chain.Env), Valid: true},
			BeforeSeq:  f.AfterSeq, FromTime: fromArg, ToTime: toArg, PageLimit: pageLimit,
		})
	default:
		return nil, errors.New("store: tenant audit page with an empty chain")
	}
	if err != nil {
		return nil, err
	}
	return auditEvents(rows, auditEventFromPGTenant)
}

func (a pgAudit) pageInstanceNewest(ctx context.Context, f AuditFilter, from, to time.Time) ([]AuditEvent, error) {
	fromArg, toArg := pgtype.Timestamptz{Time: from, Valid: true}, pgtype.Timestamptz{Time: to, Valid: true}
	pageLimit := int32(f.Limit) //nolint:gosec // bounds() clamps Limit to AuditMaxPageSize
	rows, err := a.q.PageInstanceAuditNewest(ctx, pggen.PageInstanceAuditNewestParams{
		BeforeSeq: f.AfterSeq, FromTime: fromArg, ToTime: toArg, PageLimit: pageLimit,
	})
	if err != nil {
		return nil, err
	}
	return auditEvents(rows, auditEventFromPGInstance)
}
