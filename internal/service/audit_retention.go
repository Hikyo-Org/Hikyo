package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

const (
	auditPruneBatchRows  = 1000
	auditPruneBatchUnits = 100
	// auditPruneFailureTime bounds what one organization's failing batches may
	// cost a sweep: a few transaction deadlines.
	auditPruneFailureTime = 45 * time.Second
)

var errAuditPolicyChanged = errors.New("audit retention configuration changed during sweep")

// sweepAudit completes all eligible batches before the shared pruner health
// can advance. No rows are removed unless their receipt commits atomically.
func (s *Retention) sweepAudit(ctx context.Context, now time.Time) error {
	policy := s.AuditPolicy
	if policy == (store.AuditRetentionPolicy{}) {
		policy = store.AuditRetentionPolicy{AccessDays: 90, SecurityDays: 365}
	}
	if err := policy.Validate(); err != nil {
		return err
	}
	// Persist configuration separately, before deletion. This records initial
	// bounded-policy adoption as well as subsequent operator changes.
	if err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		p, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
		if err != nil {
			return err
		}
		before, err := r.Retention().AuditPolicy(ctx, p)
		if err != nil {
			return err
		}
		if before == policy {
			return nil
		}
		if err := r.Retention().SetAuditPolicy(ctx, p, policy); err != nil {
			return err
		}
		ev, err := newAuditEvent(ctx, audit.EventAuditRetentionChanged, "", audit.Object{Type: "audit_retention", ID: "instance"}, audit.OutcomeSuccess, "", audit.Payload{
			"previous_access_days": before.AccessDays, "previous_security_days": before.SecurityDays,
			"access_days": policy.AccessDays, "security_days": policy.SecurityDays,
		})
		if err != nil {
			return err
		}
		ev.Actor.Class = audit.ActorSystem
		return r.Audit().InsertInstance(ctx, p, ev)
	}); err != nil {
		return err
	}
	access := now.Add(-time.Duration(max(policy.AccessDays, s.PruneFloor.AccessDays)) * 24 * time.Hour)
	security := now.Add(-time.Duration(max(policy.SecurityDays, s.PruneFloor.SecurityDays)) * 24 * time.Hour)
	// A failing unit is passed over, so it does not hold back the units behind
	// it. The time one organization may spend on failing batches is bounded, so
	// it does not use up the time of the others. Its first error is reported.
	failing := map[string]time.Duration{}
	reported := map[string]bool{}
	var failures []error
	for _, trail := range []string{"tenant", "instance"} {
		var after store.AuditUnitCursor
		for {
			// The closure can be replayed, so the cursor moves only after commit.
			var units []store.AuditUnit
			var next store.AuditUnitCursor
			if err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
				p, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
				if err != nil {
					return err
				}
				units, next, err = r.Retention().ExpiredAuditUnits(ctx, p, trail, access, security, after)
				return err
			}); err != nil {
				return errors.Join(append(failures, err)...)
			}
			if len(units) == 0 {
				break
			}
			after = next
			var orgs []string
			byOrg := map[string][]store.AuditUnit{}
			for _, unit := range units {
				if _, ok := byOrg[unit.Org]; !ok {
					orgs = append(orgs, unit.Org)
				}
				byOrg[unit.Org] = append(byOrg[unit.Org], unit)
			}
			for _, org := range orgs {
				pending := byOrg[org]
				for len(pending) > 0 && failing[org] < auditPruneFailureTime {
					started := time.Now()
					done, err := s.pruneAuditUnits(ctx, policy, access, security, pending)
					failed := err != nil
					for err != nil && done > 0 && ctx.Err() == nil {
						// The batch rolled back. Commit the units ahead of the
						// failing one, which then leads the next batch.
						done, err = s.pruneAuditUnits(ctx, policy, access, security, pending[:done])
					}
					if failed {
						failing[org] += time.Since(started)
					}
					if errors.Is(err, errAuditPolicyChanged) {
						return errors.Join(append(failures, err)...)
					}
					if err != nil {
						if !reported[org] {
							reported[org] = true
							failures = append(failures, fmt.Errorf("audit retention for %q: %w", cmp.Or(org, store.AuditReceiptInstanceTrail), err))
						}
						if ctx.Err() != nil {
							return errors.Join(append(failures, ctx.Err())...)
						}
						done = 1
					}
					pending = pending[done:]
				}
				// Failures a retry got past still use up the time.
				if len(pending) > 0 && !reported[org] {
					reported[org] = true
					failures = append(failures, fmt.Errorf("audit retention for %q: failure time used up", cmp.Or(org, store.AuditReceiptInstanceTrail)))
				}
			}
		}
	}
	return errors.Join(failures...)
}

// pruneAuditUnits removes whole units from the front of one trail's list and
// writes their receipts in the same transaction. It stops once the batch holds
// auditPruneBatchRows rows or auditPruneBatchUnits units, and reports how many
// units it dealt with. A unit is never split, so one batch may exceed the row
// bound by the size of its last unit. On error nothing is committed and the
// count is the number of units ahead of the one that failed, or zero when the
// failure cannot be put down to one unit.
func (s *Retention) pruneAuditUnits(ctx context.Context, policy store.AuditRetentionPolicy, access, security time.Time, units []store.AuditUnit) (int, error) {
	trailID := cmp.Or(units[0].Org, store.AuditReceiptInstanceTrail)
	ahead := 0
	done, err := tx.WriteResult(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) (int, error) {
		ahead = 0
		p, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
		if err != nil {
			return 0, err
		}
		current, err := r.Retention().AuditPolicy(ctx, p)
		if err != nil {
			return 0, err
		}
		if current != policy {
			return 0, errAuditPolicyChanged
		}
		type receipt struct {
			trail, category string
			count           int
			from, through   time.Time
		}
		receipts := map[string]*receipt{}
		done, total := 0, 0
		for done < len(units) && done < auditPruneBatchUnits && total < auditPruneBatchRows {
			rows, err := r.Retention().PruneAuditUnit(ctx, p, units[done], access, security)
			if err != nil {
				return 0, err
			}
			ahead++
			done++
			total += len(rows)
			for _, row := range rows {
				category, _, _ := strings.Cut(row.Type, ".")
				rec := receipts[category]
				if rec == nil {
					rec = &receipt{trail: row.Trail, category: category, from: row.RecordedAt, through: row.RecordedAt}
					receipts[category] = rec
				}
				rec.count++
				if row.RecordedAt.Before(rec.from) {
					rec.from = row.RecordedAt
				}
				if row.RecordedAt.After(rec.through) {
					rec.through = row.RecordedAt
				}
			}
		}
		// A receipt or commit failure names no unit.
		ahead = 0
		for _, key := range slices.Sorted(maps.Keys(receipts)) {
			rec := receipts[key]
			ev, err := newAuditEvent(ctx, audit.EventAuditRetentionPruned, "", audit.Object{Type: "audit_retention", ID: trailID}, audit.OutcomeSuccess, "", audit.Payload{
				"trail": rec.trail, "category": rec.category, "deleted": rec.count,
				"from_time": audit.FormatTime(rec.from), "through_time": audit.FormatTime(rec.through),
				"access_days": policy.AccessDays, "security_days": policy.SecurityDays,
			})
			if err != nil {
				return 0, err
			}
			ev.Actor.Class = audit.ActorSystem
			if err := r.Audit().InsertInstance(ctx, p, ev); err != nil {
				return 0, err
			}
		}
		return done, nil
	})
	if err != nil {
		return ahead, err
	}
	return done, nil
}
