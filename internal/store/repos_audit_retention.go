package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// AuditRetentionPolicy is a bounded instance policy. Zero is only the
// unconfigured state; it is never accepted by a persisted policy write.
type AuditRetentionPolicy struct{ AccessDays, SecurityDays int }

func (p AuditRetentionPolicy) Validate() error {
	if p.AccessDays < 1 || p.SecurityDays < p.AccessDays || p.SecurityDays > 3650 {
		return fmt.Errorf("audit retention requires 1 <= access days <= security days <= 3650")
	}
	return nil
}

// AuditPrunedRow contains only the facts needed for the pruning receipt.
type AuditPrunedRow struct {
	Trail, Type string
	RecordedAt  time.Time
}

// AuditAccessTypes is the JSON list of event types in the access retention class.
func AuditAccessTypes() ([]byte, error) {
	types := []string{}
	for _, typ := range audit.Types() {
		spec, _ := audit.Spec(typ)
		if spec.Retention == audit.RetentionAccess {
			types = append(types, string(typ))
		}
	}
	return json.Marshal(types, jsonwire.Stable)
}

func (r sqliteRetention) AuditPolicy(ctx context.Context, p authz.Proof) (AuditRetentionPolicy, error) {
	if _, err := authz.Verify(p, authz.StoreRetentionAuditPolicy, r.tok); err != nil {
		return AuditRetentionPolicy{}, err
	}
	row, err := r.q.GetAuditRetentionPolicy(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return AuditRetentionPolicy{}, nil
	}
	return AuditRetentionPolicy{int(row.AccessDays), int(row.SecurityDays)}, err
}
func (r pgRetention) AuditPolicy(ctx context.Context, p authz.Proof) (AuditRetentionPolicy, error) {
	if _, err := authz.Verify(p, authz.StoreRetentionAuditPolicy, r.tok); err != nil {
		return AuditRetentionPolicy{}, err
	}
	row, err := r.q.GetAuditRetentionPolicy(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuditRetentionPolicy{}, nil
	}
	return AuditRetentionPolicy{int(row.AccessDays), int(row.SecurityDays)}, err
}
func (r sqliteRetention) SetAuditPolicy(ctx context.Context, p authz.Proof, policy AuditRetentionPolicy) error {
	if _, err := authz.Verify(p, authz.StoreRetentionSetAuditPolicy, r.tok); err != nil {
		return err
	}
	if err := policy.Validate(); err != nil {
		return err
	}
	return r.q.SetAuditRetentionPolicy(ctx, sqlitegen.SetAuditRetentionPolicyParams{AccessDays: int64(policy.AccessDays), SecurityDays: int64(policy.SecurityDays)})
}
func (r pgRetention) SetAuditPolicy(ctx context.Context, p authz.Proof, policy AuditRetentionPolicy) error {
	if _, err := authz.Verify(p, authz.StoreRetentionSetAuditPolicy, r.tok); err != nil {
		return err
	}
	if err := policy.Validate(); err != nil {
		return err
	}
	return r.q.SetAuditRetentionPolicy(ctx, pggen.SetAuditRetentionPolicyParams{AccessDays: int32(policy.AccessDays), SecurityDays: int32(policy.SecurityDays)})
}

// AuditUnit is one retention unit: the rows sharing a correlation id, or a
// single uncorrelated row. Org is empty on the instance trail.
type AuditUnit struct{ Org, ID string }

// AuditUnitCursor is the last row ExpiredAuditUnits has walked past.
type AuditUnitCursor struct {
	At time.Time
	ID string
}

// AuditReceiptInstanceTrail is the object id of a pruning receipt for the
// instance trail. A tenant trail receipt carries its organization id.
const AuditReceiptInstanceTrail = "instance_trail"

// ExpiredAuditUnits returns the units behind the next page of expired rows on
// one trail, oldest first. A listed unit may still hold unexpired rows;
// PruneAuditUnit decides that. No units means the walk is complete.
func (r sqliteRetention) ExpiredAuditUnits(ctx context.Context, p authz.Proof, trail string, accessCutoff, securityCutoff time.Time, after AuditUnitCursor) ([]AuditUnit, AuditUnitCursor, error) {
	if _, err := authz.Verify(p, authz.StoreRetentionExpiredAudit, r.tok); err != nil {
		return nil, after, err
	}
	types, err := AuditAccessTypes()
	if err != nil {
		return nil, after, err
	}
	var rows []auditExpiredRow
	switch trail {
	case "tenant":
		found, err := r.q.ListExpiredTenantAuditUnits(ctx, sqlitegen.ListExpiredTenantAuditUnitsParams{AccessTypes: string(types), AccessCutoffTime: audit.FormatTime(accessCutoff), SecurityCutoffTime: audit.FormatTime(securityCutoff), AfterTime: audit.FormatTime(after.At), AfterID: after.ID})
		if err != nil {
			return nil, after, err
		}
		for _, row := range found {
			at, err := parseTime("audit retention", "recorded_at", row.RecordedAt)
			if err != nil {
				return nil, after, err
			}
			rows = append(rows, auditExpiredRow{AuditUnit{row.OrgID, row.Unit}, AuditUnitCursor{at, row.ID}})
		}
	case "instance":
		found, err := r.q.ListExpiredInstanceAuditUnits(ctx, sqlitegen.ListExpiredInstanceAuditUnitsParams{AccessTypes: string(types), AccessCutoffTime: audit.FormatTime(accessCutoff), SecurityCutoffTime: audit.FormatTime(securityCutoff), AfterTime: audit.FormatTime(after.At), AfterID: after.ID})
		if err != nil {
			return nil, after, err
		}
		for _, row := range found {
			at, err := parseTime("audit retention", "recorded_at", row.RecordedAt)
			if err != nil {
				return nil, after, err
			}
			rows = append(rows, auditExpiredRow{AuditUnit{ID: row.Unit}, AuditUnitCursor{at, row.ID}})
		}
	default:
		return nil, after, fmt.Errorf("store: unknown audit trail %q", trail)
	}
	units, next := distinctAuditUnits(rows, after)
	return units, next, nil
}
func (r pgRetention) ExpiredAuditUnits(ctx context.Context, p authz.Proof, trail string, accessCutoff, securityCutoff time.Time, after AuditUnitCursor) ([]AuditUnit, AuditUnitCursor, error) {
	if _, err := authz.Verify(p, authz.StoreRetentionExpiredAudit, r.tok); err != nil {
		return nil, after, err
	}
	types, err := AuditAccessTypes()
	if err != nil {
		return nil, after, err
	}
	access, security := pgtype.Timestamptz{Time: accessCutoff, Valid: true}, pgtype.Timestamptz{Time: securityCutoff, Valid: true}
	from := pgtype.Timestamptz{Time: after.At, Valid: true}
	var rows []auditExpiredRow
	switch trail {
	case "tenant":
		found, err := r.q.ListExpiredTenantAuditUnits(ctx, pggen.ListExpiredTenantAuditUnitsParams{AccessTypes: string(types), AccessCutoffTime: access, SecurityCutoffTime: security, AfterTime: from, AfterID: after.ID})
		if err != nil {
			return nil, after, err
		}
		for _, row := range found {
			rows = append(rows, auditExpiredRow{AuditUnit{row.OrgID, row.Unit}, AuditUnitCursor{row.RecordedAt.Time, row.ID}})
		}
	case "instance":
		found, err := r.q.ListExpiredInstanceAuditUnits(ctx, pggen.ListExpiredInstanceAuditUnitsParams{AccessTypes: string(types), AccessCutoffTime: access, SecurityCutoffTime: security, AfterTime: from, AfterID: after.ID})
		if err != nil {
			return nil, after, err
		}
		for _, row := range found {
			rows = append(rows, auditExpiredRow{AuditUnit{ID: row.Unit}, AuditUnitCursor{row.RecordedAt.Time, row.ID}})
		}
	default:
		return nil, after, fmt.Errorf("store: unknown audit trail %q", trail)
	}
	units, next := distinctAuditUnits(rows, after)
	return units, next, nil
}

type auditExpiredRow struct {
	unit AuditUnit
	at   AuditUnitCursor
}

func distinctAuditUnits(rows []auditExpiredRow, after AuditUnitCursor) ([]AuditUnit, AuditUnitCursor) {
	units := []AuditUnit{}
	seen := map[AuditUnit]bool{}
	for _, row := range rows {
		after = row.at
		if !seen[row.unit] {
			seen[row.unit] = true
			units = append(units, row.unit)
		}
	}
	return units, after
}

// PruneAuditUnit removes a whole unit, or nothing while any member is
// unexpired, including in mixed-class units. An envelope can never be split
// from its keys. The caller MUST insert the receipt in this same transaction.
func (r sqliteRetention) PruneAuditUnit(ctx context.Context, p authz.Proof, unit AuditUnit, accessCutoff, securityCutoff time.Time) ([]AuditPrunedRow, error) {
	if _, err := authz.Verify(p, authz.StoreRetentionPruneAuditUnit, r.tok); err != nil {
		return nil, err
	}
	types, err := AuditAccessTypes()
	if err != nil {
		return nil, err
	}
	var out []AuditPrunedRow
	add := func(trail, typ, recorded string) error {
		at, err := parseTime("audit retention", "recorded_at", recorded)
		out = append(out, AuditPrunedRow{trail, typ, at})
		return err
	}
	if unit.Org == "" {
		rows, err := r.q.PruneInstanceAuditRetention(ctx, sqlitegen.PruneInstanceAuditRetentionParams{Unit: unit.ID, AccessTypes: string(types), AccessCutoffTime: audit.FormatTime(accessCutoff), SecurityCutoffTime: audit.FormatTime(securityCutoff)})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if err := add("instance", row.Type, row.RecordedAt); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	rows, err := r.q.PruneTenantAuditRetention(ctx, sqlitegen.PruneTenantAuditRetentionParams{OrgID: unit.Org, Unit: unit.ID, AccessTypes: string(types), AccessCutoffTime: audit.FormatTime(accessCutoff), SecurityCutoffTime: audit.FormatTime(securityCutoff)})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if err := add("tenant", row.Type, row.RecordedAt); err != nil {
			return nil, err
		}
	}
	return out, nil
}
func (r pgRetention) PruneAuditUnit(ctx context.Context, p authz.Proof, unit AuditUnit, accessCutoff, securityCutoff time.Time) ([]AuditPrunedRow, error) {
	if _, err := authz.Verify(p, authz.StoreRetentionPruneAuditUnit, r.tok); err != nil {
		return nil, err
	}
	types, err := AuditAccessTypes()
	if err != nil {
		return nil, err
	}
	access, security := pgtype.Timestamptz{Time: accessCutoff, Valid: true}, pgtype.Timestamptz{Time: securityCutoff, Valid: true}
	var out []AuditPrunedRow
	if unit.Org == "" {
		rows, err := r.q.PruneInstanceAuditRetention(ctx, pggen.PruneInstanceAuditRetentionParams{Unit: unit.ID, AccessTypes: string(types), AccessCutoffTime: access, SecurityCutoffTime: security})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			out = append(out, AuditPrunedRow{"instance", row.Type, row.RecordedAt.Time})
		}
		return out, nil
	}
	rows, err := r.q.PruneTenantAuditRetention(ctx, pggen.PruneTenantAuditRetentionParams{OrgID: unit.Org, Unit: unit.ID, AccessTypes: string(types), AccessCutoffTime: access, SecurityCutoffTime: security})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out = append(out, AuditPrunedRow{"tenant", row.Type, row.RecordedAt.Time})
	}
	return out, nil
}

// ErrAuditRetentionChanged prevents an export from reporting success after
// policy expiry removed rows from the exported trail between pages.
var ErrAuditRetentionChanged = errors.New("audit retention pruned during export; retry the export")

func (a sqliteAudit) guardRetentionSnapshot(ctx context.Context, trail string, since time.Time) error {
	pruned, err := a.q.AuditPrunedSince(ctx, sqlitegen.AuditPrunedSinceParams{SinceTime: audit.FormatTime(since), Trail: trail})
	if err != nil {
		return err
	}
	if pruned {
		return ErrAuditRetentionChanged
	}
	return nil
}
func (a pgAudit) guardRetentionSnapshot(ctx context.Context, trail string, since time.Time) error {
	pruned, err := a.q.AuditPrunedSince(ctx, pggen.AuditPrunedSinceParams{SinceTime: pgtype.Timestamptz{Time: since, Valid: true}, Trail: trail})
	if err != nil {
		return err
	}
	if pruned {
		return ErrAuditRetentionChanged
	}
	return nil
}
