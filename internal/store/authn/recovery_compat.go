package authn

import (
	"context"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// Historical constructors are confined to tx/recovery.go. They may be selected
// only from the verified source manifest under guarded RecoveryDB authority.
// Compatibility uses pre-47 privacy, pre-50 profile, and pre-66 access
// projections, omits PKI retention queries only before schema64, and reads no
// member access rules before schema70 (no rule table exists there) and erases no
// email invitations before schema87, and loads grants and rules without the
// containment condition (and checks the personal-owner fallback without it)
// before schema89, which cannot hold a contained principal, and reads rules
// without rules.project_mode (every rule project-bound) before schema99, and
// drops every rule holding an environment item before schema104, where such an
// item names one environment id rather than a name (fails closed). Before schema109 a service account
// has no allowed-networks list and no refusal windows to seal.
// These constructors add no login path and preserve restore reconciliation.
func NewHistoricalRecoverySQLite(db sqlitegen.DBTX, version uint64) *Resolver {
	r := NewSQLite(db)
	r.historicalRecoveryBeforePrivacy = version < 47
	r.historicalRecoveryBeforeSelfConfig = version < 50
	r.historicalRecoveryBeforeAccess = version < 66
	r.historicalRecoveryBeforePKI = version < 64
	r.historicalRecoveryBeforeRules = version < 70
	r.historicalRecoveryBeforeEmailInvitations = version < 87
	r.historicalRecoveryBeforeContainment = version < 89
	r.historicalRecoveryBeforeAllProjects = version < 99
	r.historicalRecoveryBeforeEnvNames = version < 104
	r.historicalRecoveryBeforeNetworks = version < 109
	return r
}

// NewHistoricalRecoveryPG binds a resolver to a verified source schema version
// for guarded recovery, with the same compatibility as NewHistoricalRecoverySQLite:
// versions before 47 (privacy), 50 (profile), 64 (PKI retention), 66 (temporary
// access), 70 (member access rules), 87 (email invitation erasure), 89
// (containment-free grant, rule and personal-owner projections) and 99
// (rules without project_mode) and 104 (environment items by id, whose rules
// are dropped) each use the corresponding historical behavior.
func NewHistoricalRecoveryPG(db pggen.DBTX, version uint64) *Resolver {
	r := NewPG(db)
	r.historicalRecoveryBeforePrivacy = version < 47
	r.historicalRecoveryBeforeSelfConfig = version < 50
	r.historicalRecoveryBeforeAccess = version < 66
	r.historicalRecoveryBeforePKI = version < 64
	r.historicalRecoveryBeforeRules = version < 70
	r.historicalRecoveryBeforeEmailInvitations = version < 87
	r.historicalRecoveryBeforeContainment = version < 89
	r.historicalRecoveryBeforeAllProjects = version < 99
	r.historicalRecoveryBeforeEnvNames = version < 104
	r.historicalRecoveryBeforeNetworks = version < 109
	return r
}
func (r *Resolver) recoveryGrantsBeforePrivacy(ctx context.Context, p domain.PrincipalID) ([]domain.Grant, error) {
	if r.sq != nil {
		rows, err := r.sq.RecoveryListGrantsBeforePrivacy(ctx, string(p))
		return grantsFromRows(rows, err, func(row sqlitegen.RecoveryListGrantsBeforePrivacyRow) (string, string, string, string) {
			return row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String
		})
	}
	rows, err := r.pg.RecoveryListGrantsBeforePrivacy(ctx, string(p))
	return grantsFromRows(rows, err, func(row pggen.RecoveryListGrantsBeforePrivacyRow) (string, string, string, string) {
		return row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String
	})
}

func (r *Resolver) recoveryGrantsBeforeSelfConfig(ctx context.Context, p domain.PrincipalID) ([]domain.Grant, error) {
	if r.sq != nil {
		rows, err := r.sq.RecoveryListGrantsBeforeSelfConfig(ctx, string(p))
		return grantsFromRows(rows, err, func(row sqlitegen.RecoveryListGrantsBeforeSelfConfigRow) (string, string, string, string) {
			return row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String
		})
	}
	rows, err := r.pg.RecoveryListGrantsBeforeSelfConfig(ctx, string(p))
	return grantsFromRows(rows, err, func(row pggen.RecoveryListGrantsBeforeSelfConfigRow) (string, string, string, string) {
		return row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String
	})
}

// recoveryGrantsBeforeAccess is the chokepoint projection for verified source
// schemas 50 through 65, which have no access_grants table (#152).
func (r *Resolver) recoveryGrantsBeforeAccess(ctx context.Context, p domain.PrincipalID) ([]domain.Grant, error) {
	if r.sq != nil {
		rows, err := r.sq.RecoveryListGrantsBeforeAccess(ctx, string(p))
		for _, row := range rows {
			r.selfConfigOrgID = domain.OrgID(row.SelfConfigOrgID)
		}
		return grantsFromRows(rows, err, func(row sqlitegen.RecoveryListGrantsBeforeAccessRow) (string, string, string, string) {
			return row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String
		})
	}
	rows, err := r.pg.RecoveryListGrantsBeforeAccess(ctx, string(p))
	for _, row := range rows {
		r.selfConfigOrgID = domain.OrgID(row.SelfConfigOrgID)
	}
	return grantsFromRows(rows, err, func(row pggen.RecoveryListGrantsBeforeAccessRow) (string, string, string, string) {
		return row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String
	})
}

// recoveryGrantsBeforeContainment is the chokepoint projection for verified
// source schemas 66 through 88, which have no containment column.
func (r *Resolver) recoveryGrantsBeforeContainment(ctx context.Context, p domain.PrincipalID) ([]domain.Grant, error) {
	if r.sq != nil {
		rows, err := r.sq.RecoveryListGrantsBeforeContainment(ctx, sqlitegen.RecoveryListGrantsBeforeContainmentParams{
			PrincipalID: string(p), Now: encodeTime(r.evaluationTime()),
		})
		for _, row := range rows {
			r.selfConfigOrgID = domain.OrgID(row.SelfConfigOrgID)
		}
		return grantsFromRows(rows, err, func(row sqlitegen.RecoveryListGrantsBeforeContainmentRow) (string, string, string, string) {
			return row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String
		})
	}
	rows, err := r.pg.RecoveryListGrantsBeforeContainment(ctx, pggen.RecoveryListGrantsBeforeContainmentParams{
		PrincipalID: string(p), Now: pgTimestamp(r.evaluationTime()),
	})
	for _, row := range rows {
		r.selfConfigOrgID = domain.OrgID(row.SelfConfigOrgID)
	}
	return grantsFromRows(rows, err, func(row pggen.RecoveryListGrantsBeforeContainmentRow) (string, string, string, string) {
		return row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String
	})
}

// serviceAccountBeforeNetworks is ServiceAccountAt for verified source schemas
// before 109, which have no allowed_networks column.
func (r *Resolver) serviceAccountBeforeNetworks(ctx context.Context, scope domain.Scope, id string) (ServiceAccount, error) {
	if r.sq != nil {
		row, err := r.sq.RecoveryGetServiceAccountBeforeNetworks(ctx, sqlitegen.RecoveryGetServiceAccountBeforeNetworksParams{
			OrgID: string(scope.Org), ProjectID: string(scope.Project), ID: id,
		})
		if err != nil {
			return ServiceAccount{}, notFoundOr(err)
		}
		return serviceAccountFromSQLite(sqlitegen.ServiceAccount{
			ID: row.ID, PrincipalID: row.PrincipalID, OrgID: row.OrgID, ProjectID: row.ProjectID,
			Name: row.Name, Kind: row.Kind, CreatedAt: row.CreatedAt, CreatedBy: row.CreatedBy,
		})
	}
	row, err := r.pg.RecoveryGetServiceAccountBeforeNetworks(ctx, pggen.RecoveryGetServiceAccountBeforeNetworksParams{
		OrgID: string(scope.Org), ProjectID: string(scope.Project), ID: id,
	})
	if err != nil {
		return ServiceAccount{}, notFoundOr(err)
	}
	return serviceAccountFromPG(pggen.ServiceAccount{
		ID: row.ID, PrincipalID: row.PrincipalID, OrgID: row.OrgID, ProjectID: row.ProjectID,
		Name: row.Name, Kind: row.Kind, CreatedAt: row.CreatedAt, CreatedBy: row.CreatedBy,
	})
}

// grantsFromRows maps one engine's historical grant projection through
// grantFrom; columns names the row's capability, org, project and env.
func grantsFromRows[R any](rows []R, err error, columns func(R) (string, string, string, string)) ([]domain.Grant, error) {
	if err != nil {
		return nil, err
	}
	out := make([]domain.Grant, 0, len(rows))
	for _, row := range rows {
		g, err := grantFrom(columns(row))
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}
