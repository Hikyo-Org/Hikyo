package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

const (
	DefaultRetentionAge       = 90 * 24 * time.Hour
	DefaultRetentionRevisions = int64(10)
	RetentionBatchSize        = 100
	PruneStaleAfter           = 24 * time.Hour
)

// RetentionPolicy keeps a payload when either bound still admits it. Unlimited
// is valid only for an organization policy.
type RetentionPolicy struct {
	Unlimited     bool
	MaxAge        time.Duration
	LastRevisions int64
}

// ProjectRetention is the effective project policy and whether it is inherited
// from the organization rather than stored on the project.
type ProjectRetention struct {
	Inherited bool
	Policy    RetentionPolicy
}

// PruneHealth is the persisted payload-pruner health state.
type PruneHealth struct {
	Diagnostics DiagnosticHealth
	LastSuccess time.Time
	Recorded    bool
	Stale       bool
	// PeakProjectBytes is the largest per-project stored payload across the
	// whole instance — value cells plus published snapshot entries (#185).
	// StorageWarn is true once it reaches ProjectStorageWarnBytes, the doctor /
	// metric / UI-banner warn for the per-project storage high-water.
	PeakProjectBytes int64
	StorageWarn      bool
	// Backup is the disaster-recovery half of the same operator read (#145):
	// latest export, RPO verdict, latest failure, latest restore drill.
	Backup BackupHealth
	// Adapters are the instance-wide deployment-adapter health counts (#157):
	// the label-free gauges and the doctor finding read the same numbers.
	Adapters store.AdapterHealthCounts
	// PKI is the private-PKI half (#154): certificates in the uncertain
	// `unknown` state and issuers held after a restore. PKIKnown is false when
	// the counts could not be read, which must never read as healthy.
	PKI      store.PKIGauges
	PKIKnown bool
	// Rotation is the scheduled-rotation half (#148): the instance-wide counts of
	// rotations and runs that need an operator. RotationKnown is false when the counts
	// could not be read, which must never read as healthy.
	Rotation      store.RotationGauges
	RotationKnown bool
}

// peakProjectStorage sums each project's stored ciphertext bytes across both
// payload tables and returns the largest — the operator storage high-water
// (#185). Instance-scoped: the two reads span every tenant, merged by owning
// project so a project's value and snapshot bytes count as one total.
func peakProjectStorage(ctx context.Context, values store.ValueReader, snapshots store.SnapshotReader, p authz.Proof) (int64, error) {
	valueRows, err := values.InstancePayloadByProject(ctx, p)
	if err != nil {
		return 0, err
	}
	snapshotRows, err := snapshots.InstancePayloadByProject(ctx, p)
	if err != nil {
		return 0, err
	}
	byProject := make(map[string]int64, len(valueRows)+len(snapshotRows))
	for _, row := range valueRows {
		byProject[row.OrgID+"/"+row.ProjectID] += row.Bytes
	}
	for _, row := range snapshotRows {
		byProject[row.OrgID+"/"+row.ProjectID] += row.Bytes
	}
	var peak int64
	for _, total := range byProject {
		if total > peak {
			peak = total
		}
	}
	return peak, nil
}

// Retention owns tenant policy settings and the scheduler's payload sweep.
type Retention struct {
	AuditPolicy store.AuditRetentionPolicy
	// PruneFloor is the database's minimum ages when the server runs as a
	// restricted role. The sweep does not list what it may not delete.
	PruneFloor  store.AuditRetentionPolicy
	DB          *store.DB
	Diagnostics *Diagnostics
	Now         func() time.Time
	// AfterMarkCollected is a deterministic race-test seam. It runs inside the
	// collection transaction after the snapshot row is marked and locked, but
	// before value rows are deleted and the transaction commits.
	AfterMarkCollected func(context.Context, string) error
	// Backup is the resolved DR schedule the health verdicts reason against
	// (#145). The zero value means no export policy: the health read then
	// reports "not scheduled" rather than an RPO breach.
	Backup BackupPolicy
	// PKI, when set, supplies the private-PKI health counts (#154).
	PKI *store.PKIRuntime
	// Rotation, when set, supplies the scheduled-rotation health counts (#148) to the
	// audited health read only; /metrics scrapes them through its own collector.
	Rotation RotationGauger
}

// RotationGauger reads the aggregate scheduled-rotation counts; *store.RotationRuntime
// is the one implementation, an interface only so the bound on the read can be pinned.
type RotationGauger interface {
	Gauges(ctx context.Context, now time.Time) (store.RotationGauges, error)
}

func (s *Retention) now() time.Time {
	return nowOr(s.Now)
}

func storePolicy(policy RetentionPolicy) store.RetentionPolicy {
	return store.RetentionPolicy{
		Unlimited: policy.Unlimited, MaxAge: policy.MaxAge,
		LastRevisions: policy.LastRevisions,
	}
}

func servicePolicy(policy store.RetentionPolicy) RetentionPolicy {
	return RetentionPolicy{
		Unlimited: policy.Unlimited, MaxAge: policy.MaxAge,
		LastRevisions: policy.LastRevisions,
	}
}

func validateOrgRetention(policy RetentionPolicy) error {
	if policy.Unlimited {
		return nil
	}
	if policy.MaxAge <= 0 || policy.LastRevisions <= 0 {
		return fmt.Errorf("%w: org retention age and revision count must both be positive", domain.ErrInvalid)
	}
	if policy.MaxAge%time.Second != 0 {
		return fmt.Errorf("%w: org retention age must be whole seconds", domain.ErrInvalid)
	}
	return nil
}

func validateProjectRetention(org, project RetentionPolicy) error {
	if project.Unlimited {
		return invalidDetail("project retention cannot be unlimited; the org retention cap is %s", formatRetentionPolicy(org))
	}
	if project.MaxAge <= 0 || project.LastRevisions <= 0 {
		return fmt.Errorf("%w: project retention age and revision count must both be positive", domain.ErrInvalid)
	}
	if project.MaxAge%time.Second != 0 {
		return fmt.Errorf("%w: project retention age must be whole seconds", domain.ErrInvalid)
	}
	if org.Unlimited {
		return nil
	}
	if project.MaxAge > org.MaxAge || project.LastRevisions > org.LastRevisions {
		return invalidDetail("project retention exceeds the org retention cap %s", formatRetentionPolicy(org))
	}
	return nil
}

func formatRetentionPolicy(policy RetentionPolicy) string {
	if policy.Unlimited {
		return "unlimited"
	}
	return fmt.Sprintf("keep-if-either(max_age=%s,last_revisions=%d)", policy.MaxAge, policy.LastRevisions)
}

// GetOrg reads the organization default. The schema default makes a freshly
// created organization keep-if-either(90 days, 10 revisions).
func (s *Retention) GetOrg(ctx context.Context, actor Actor, orgID domain.OrgID) (RetentionPolicy, error) {
	var out RetentionPolicy
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		_, p, err := authorize(ctx, az, actor, authz.OpOrgRetentionRead, domain.Scope{Org: orgID}, s.now())
		if err != nil {
			return err
		}
		org, err := r.Orgs().Get(ctx, p)
		if err != nil {
			return err
		}
		out = servicePolicy(org.Retention)
		return nil
	})
	return out, err
}

// SetOrg changes the organization cap and records the security event in the
// same transaction. Unlimited is an explicit mode; its dormant bounded values
// retain the previous values so switching back never invents a new policy.
func (s *Retention) SetOrg(ctx context.Context, actor Actor, orgID domain.OrgID, want RetentionPolicy) (RetentionPolicy, error) {
	if err := validateOrgRetention(want); err != nil {
		return RetentionPolicy{}, err
	}
	var out RetentionPolicy
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpOrgRetentionUpdate, domain.Scope{Org: orgID}, s.now())
		if err != nil {
			return err
		}
		if err := r.Orgs().Lock(ctx, p); err != nil {
			return err
		}
		org, err := r.Orgs().Get(ctx, p)
		if err != nil {
			return err
		}
		before := servicePolicy(org.Retention)
		if want.Unlimited {
			want.MaxAge, want.LastRevisions = before.MaxAge, before.LastRevisions
		} else {
			projects, err := r.Projects().List(ctx, p)
			if err != nil {
				return err
			}
			for _, project := range projects {
				if project.RetentionOverride == nil {
					continue
				}
				if err := validateProjectRetention(want, servicePolicy(*project.RetentionOverride)); err != nil {
					return invalidDetail("org retention cap %s is below project %s override %s",
						formatRetentionPolicy(want), project.ID,
						formatRetentionPolicy(servicePolicy(*project.RetentionOverride)))
				}
			}
		}
		out = want
		if before == want {
			return nil
		}
		if err := r.Orgs().SetRetention(ctx, p, storePolicy(want)); err != nil {
			return err
		}
		ev, err := domainEvent(ctx, audit.EventOrgRetentionChanged, caller.Principal,
			audit.Object{Type: "organization", ID: string(orgID)}, audit.Payload{
				"previous_policy": formatRetentionPolicy(before),
				"policy":          formatRetentionPolicy(want),
			})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, p, ev)
	})
	return out, err
}

// GetProject returns the project override when present, otherwise the live org
// default. Inheritance is evaluated at read time, so an org change immediately
// applies to every unmodified project.
func (s *Retention) GetProject(ctx context.Context, actor Actor, scope domain.Scope) (ProjectRetention, error) {
	var out ProjectRetention
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		_, p, err := authorize(ctx, az, actor, authz.OpProjectRetentionRead, scope, s.now())
		if err != nil {
			return err
		}
		org, err := r.Orgs().Get(ctx, p)
		if err != nil {
			return err
		}
		project, err := r.Projects().Get(ctx, p)
		if err != nil {
			return err
		}
		out = ProjectRetention{Inherited: project.RetentionOverride == nil, Policy: servicePolicy(org.Retention)}
		if project.RetentionOverride != nil {
			out.Policy = servicePolicy(*project.RetentionOverride)
		}
		return nil
	})
	return out, err
}

// SetProject writes a bounded override, or nil to resume inheritance. Every
// override is capped by both organization dimensions before any write occurs.
func (s *Retention) SetProject(ctx context.Context, actor Actor, scope domain.Scope, want *RetentionPolicy) (ProjectRetention, error) {
	var out ProjectRetention
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpProjectRetentionUpdate, scope, s.now())
		if err != nil {
			return err
		}
		if err := r.Orgs().Lock(ctx, p); err != nil {
			return err
		}
		org, err := r.Orgs().Get(ctx, p)
		if err != nil {
			return err
		}
		orgPolicy := servicePolicy(org.Retention)
		if want != nil {
			if err := validateProjectRetention(orgPolicy, *want); err != nil {
				return err
			}
		}
		project, err := r.Projects().Get(ctx, p)
		if err != nil {
			return err
		}
		before := ProjectRetention{Inherited: project.RetentionOverride == nil, Policy: orgPolicy}
		if project.RetentionOverride != nil {
			before.Policy = servicePolicy(*project.RetentionOverride)
		}
		out = ProjectRetention{Inherited: want == nil, Policy: orgPolicy}
		var stored *store.RetentionPolicy
		if want != nil {
			out.Policy = *want
			converted := storePolicy(*want)
			stored = &converted
		}
		if before == out {
			return nil
		}
		if err := r.Projects().SetRetention(ctx, p, stored); err != nil {
			return err
		}
		ev, err := domainEvent(ctx, audit.EventProjectRetentionChanged, caller.Principal,
			audit.Object{Type: "project", ID: string(scope.Project)}, audit.Payload{
				"previous_policy":    formatRetentionPolicy(before.Policy),
				"policy":             formatRetentionPolicy(out.Policy),
				"previous_inherited": before.Inherited,
				"inherited":          out.Inherited,
			})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, p, ev)
	})
	return out, err
}

// Sweep collects eligible payloads in bounded chunks. The caller supplies the
// 10-minute run deadline. Each chunk owns one transaction, bounding its lock
// window before the next chunk begins.
type retentionSweepChunk struct {
	candidates  int
	collected   int64
	prunedPlans bool
}

func (s *Retention) Sweep(ctx context.Context) (int64, error) {
	startedAt := store.CanonTime(s.now())
	// A failed audit step is reported but does not stop payload cleanup, and it
	// may use at most half of the job's remaining time.
	auditCtx := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		auditCtx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	auditErr := s.sweepAudit(auditCtx, startedAt)
	var total, totalCandidates int64
	plansPruned := false
	for {
		if err := ctx.Err(); err != nil {
			return total, s.recordFailedPruneRun(ctx, startedAt, store.CanonTime(s.now()), totalCandidates, total, errors.Join(err, auditErr))
		}
		now := store.CanonTime(s.now())
		// Failure telemetry is deliberately attempt-scoped, not a returned
		// result: WriteResult publishes only committed data. Reset it before
		// every retry so a terminal failure reports only rows that attempt saw.
		attemptCandidates := 0
		chunk, err := tx.WriteResult(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) (retentionSweepChunk, error) {
			attemptCandidates = 0
			var chunk retentionSweepChunk
			p, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
			if err != nil {
				return retentionSweepChunk{}, err
			}
			// Expired definitions plans share the hourly GC lifecycle. Run once per
			// sweep, including startup catch-up, before payload batching begins.
			// tx.Write can replay this closure on a serialization retry, so the
			// once-per-sweep flag is published only after the chunk commits (below):
			// setting it inside the closure would strand the prune if the pruning
			// chunk rolled back and retried.
			if !plansPruned {
				if _, err := r.Definitions().PruneExpiredPlans(ctx, p, now); err != nil {
					return retentionSweepChunk{}, err
				}
				chunk.prunedPlans = true
			}
			rows, err := r.Retention().Eligible(ctx, p, now, RetentionBatchSize)
			if err != nil {
				return retentionSweepChunk{}, err
			}
			chunk.candidates = len(rows)
			attemptCandidates = chunk.candidates
			for _, row := range rows {
				policy := formatRetentionPolicy(servicePolicy(row.Policy))
				inOrg := rowsec.InOrg(ctx, row.OrgID)
				marked, err := r.Retention().MarkCollected(inOrg, p, row.ID, policy, now)
				if err != nil {
					return retentionSweepChunk{}, err
				}
				if !marked {
					continue
				}
				if s.AfterMarkCollected != nil {
					if err := s.AfterMarkCollected(ctx, row.ID); err != nil {
						return retentionSweepChunk{}, err
					}
				}
				if _, err := r.Retention().DeleteCollectedEntries(inOrg, p, row.ID); err != nil {
					return retentionSweepChunk{}, err
				}
				auditProof, err := az.ScopedSystemAuthority(ctx, authz.SiteScheduler, domain.Scope{
					Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ProjectID), Env: domain.EnvID(row.EnvironmentID),
				})
				if err != nil {
					return retentionSweepChunk{}, err
				}
				ev, err := newAuditEvent(ctx, audit.EventRetentionPayloadGC, "",
					audit.Object{Type: "snapshot", ID: row.ID}, audit.OutcomeSuccess, "", audit.Payload{
						"org": row.OrgID, "project": row.ProjectID, "environment": row.EnvironmentID,
						"revision": row.Revision, "snapshot_id": row.ID, "policy": policy,
						"collected_at": now.Format(time.RFC3339Nano),
					})
				if err != nil {
					return retentionSweepChunk{}, err
				}
				ev.Actor.Class = audit.ActorSystem
				ev.OccurredAt = now
				if err := r.Audit().InsertTenant(ctx, auditProof, ev); err != nil {
					return retentionSweepChunk{}, err
				}
				chunk.collected++
			}
			// Pruner health advances only when both halves of the sweep did.
			if chunk.candidates < RetentionBatchSize && auditErr == nil {
				finishedAt := store.CanonTime(s.now())
				if err := r.Retention().SetLastPruneSuccess(ctx, p, finishedAt); err != nil {
					return retentionSweepChunk{}, err
				}
				ev, err := pruneRunEvent(ctx, audit.OutcomeSuccess, startedAt, finishedAt,
					totalCandidates+int64(chunk.candidates), total+chunk.collected, "")
				if err != nil {
					return retentionSweepChunk{}, err
				}
				if err := r.Audit().InsertInstance(ctx, p, ev); err != nil {
					return retentionSweepChunk{}, err
				}
			}
			return chunk, nil
		})
		if err != nil {
			return total, s.recordFailedPruneRun(ctx, startedAt, store.CanonTime(s.now()),
				totalCandidates+int64(attemptCandidates), total, errors.Join(err, auditErr))
		}
		if chunk.prunedPlans {
			plansPruned = true
		}
		total += chunk.collected
		totalCandidates += int64(chunk.candidates)
		if chunk.candidates < RetentionBatchSize {
			if auditErr != nil {
				return total, s.recordFailedPruneRun(ctx, startedAt, store.CanonTime(s.now()), totalCandidates, total, auditErr)
			}
			return total, nil
		}
	}
}

func pruneRunEvent(ctx context.Context, outcome audit.Outcome, startedAt, finishedAt time.Time, candidates, collected int64, errorClass string) (audit.Event, error) {
	payload := audit.Payload{
		"started_at": startedAt.Format(time.RFC3339Nano), "finished_at": finishedAt.Format(time.RFC3339Nano),
		"candidates": candidates,
		"collected":  audit.Payload{"revision_payloads": collected},
	}
	if errorClass != "" {
		payload["error_class"] = errorClass
	}
	ev, err := newAuditEvent(ctx, audit.EventRetentionPruneRun, "",
		audit.Object{Type: "retention_sweep", ID: "payload_gc"}, outcome, "", payload)
	if err != nil {
		return audit.Event{}, err
	}
	ev.Actor.Class = audit.ActorSystem
	ev.OccurredAt = finishedAt
	return ev, nil
}

func pruneErrorClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "internal"
	}
}

func (s *Retention) recordFailedPruneRun(ctx context.Context, startedAt, finishedAt time.Time, candidates, collected int64, runErr error) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := tx.Write(recordCtx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		proof, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
		if err != nil {
			return err
		}
		ev, err := pruneRunEvent(ctx, audit.OutcomeFailure, startedAt, finishedAt,
			candidates, collected, pruneErrorClass(runErr))
		if err != nil {
			return err
		}
		return r.Audit().InsertInstance(ctx, proof, ev)
	})
	return errors.Join(runErr, err)
}

// LastPruneSuccess returns the persisted health timestamp. false means this
// datastore has never completed a payload prune. It is the scheduler's
// per-job success probe.
func (s *Retention) LastPruneSuccess(ctx context.Context) (time.Time, bool, error) {
	var at time.Time
	var ok bool
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		p, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
		if err != nil {
			return err
		}
		at, ok, err = r.Retention().LastPruneSuccess(ctx, p)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return time.Time{}, false, nil
	}
	return at, ok, err
}

// health assembles the operator health snapshot from the persisted prune
// timestamp and the per-project storage high-water.
func (s *Retention) health(at time.Time, recorded bool, peakStorage int64, backup store.BackupState, adapters store.AdapterHealthCounts) PruneHealth {
	now := s.now()
	return PruneHealth{
		LastSuccess:      at,
		Recorded:         recorded,
		Stale:            !recorded || now.Sub(at) > PruneStaleAfter,
		PeakProjectBytes: peakStorage,
		StorageWarn:      peakStorage >= ProjectStorageWarnBytes,
		Backup:           backupHealth(now, s.Backup, backup),
		Adapters:         adapters,
	}
}

// OperationalHealth reads scheduler health for local operational surfaces
// (doctor, /metrics). One transaction under scheduler authority reads both the
// last-prune timestamp and the per-project storage high-water (#185).
func (s *Retention) OperationalHealth(ctx context.Context) (PruneHealth, error) {
	var metadata store.OpsMetadata
	var censusAt time.Time
	var instance, incarnation string
	var stepUp authz.InstanceStepUp
	var at time.Time
	var recorded bool
	var peak int64
	var backup store.BackupState
	var adapters store.AdapterHealthCounts
	err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		p, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
		if err != nil {
			return err
		}
		at, recorded, err = r.Retention().LastPruneSuccess(ctx, p)
		if errors.Is(err, store.ErrNotFound) {
			at, recorded, err = time.Time{}, false, nil
		}
		if err != nil {
			return err
		}
		if peak, err = peakProjectStorage(ctx, r.Values(), r.Snapshots(), p); err != nil {
			return err
		}
		if backup, err = r.BackupState().Get(ctx, p); err != nil {
			return err
		}
		adapters, err = r.Adapters().HealthCounts(ctx, p)
		if err != nil {
			return err
		}
		censusAt = s.now()
		metadata, err = r.Retention().Diagnostics(ctx, p, censusAt)
		if err != nil {
			return err
		}
		if stepUp, err = az.InstanceStepUp(ctx); err != nil {
			return err
		}
		instance, incarnation, err = s.DB.RecoveryIdentity()
		return err
	})
	if err != nil {
		return PruneHealth{}, err
	}
	out := s.health(at, recorded, peak, backup, adapters)
	out.Diagnostics = s.diagnosticHealth(metadata, censusAt, stepUp, instance, incarnation)
	s.pkiHealth(ctx, &out)
	// Rotation counts are not read here: /metrics scrapes them through its own
	// collector, so reading them again would run the same queries twice per scrape.
	return out, nil
}

// pkiHealth reads the aggregate private-PKI counts. They carry no tenant
// identity, only instance-wide totals, and a failed read leaves PKIKnown
// false rather than reporting zeros.
func (s *Retention) pkiHealth(ctx context.Context, out *PruneHealth) {
	if s.PKI == nil {
		return
	}
	if gauges, err := s.PKI.Gauges(ctx, s.now()); err == nil {
		out.PKI, out.PKIKnown = gauges, true
	}
}

// rotationHealthTimeout bounds the doctor-path rotation count read.
const rotationHealthTimeout = 2 * time.Second

// rotationHealth reads the aggregate scheduled-rotation counts, with pkiHealth's
// semantics: instance-wide totals only, and a failed read leaves RotationKnown false.
// The read is bounded so a slow scan degrades doctor to "unknown" instead of hanging it.
func (s *Retention) rotationHealth(ctx context.Context, out *PruneHealth) {
	if s.Rotation == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, rotationHealthTimeout)
	defer cancel()
	if gauges, err := s.Rotation.Gauges(ctx, s.now()); err == nil {
		out.Rotation, out.RotationKnown = gauges, true
	}
}

// GetHealth authorizes and audits the instance API read in one transaction.
func (s *Retention) GetHealth(ctx context.Context, actor Actor) (PruneHealth, error) {
	var out PruneHealth
	var metadata store.OpsMetadata
	var instance, incarnation string
	var stepUp authz.InstanceStepUp
	now := s.now()
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, proof, err := authorize(ctx, az, actor, authz.OpRetentionHealthRead, domain.Scope{}, now)
		if err != nil {
			return err
		}
		at, recorded, err := r.Retention().LastPruneSuccess(ctx, proof)
		if errors.Is(err, store.ErrNotFound) {
			err = nil
		}
		if err != nil {
			return err
		}
		peak, err := peakProjectStorage(ctx, r.Values(), r.Snapshots(), proof)
		if err != nil {
			return err
		}
		backup, err := r.BackupState().Get(ctx, proof)
		if err != nil {
			return err
		}
		adapters, err := r.Adapters().HealthCounts(ctx, proof)
		if err != nil {
			return err
		}
		out = s.health(at, recorded, peak, backup, adapters)
		metadata, err = r.Retention().Diagnostics(ctx, proof, now)
		if err != nil {
			return err
		}
		if stepUp, err = az.InstanceStepUp(ctx); err != nil {
			return err
		}
		instance, incarnation, err = s.DB.RecoveryIdentity()
		if err != nil {
			return err
		}
		ev, err := domainEvent(ctx, audit.EventRetentionHealthRead, caller.Principal,
			audit.Object{Type: "retention_health", ID: "payload_gc"}, audit.Payload{
				"recorded": out.Recorded, "stale": out.Stale,
				"stale_after_seconds": int64(PruneStaleAfter / time.Second),
				"peak_project_bytes":  out.PeakProjectBytes, "storage_warn": out.StorageWarn,
			})
		if err != nil {
			return err
		}
		return r.Audit().InsertInstance(ctx, proof, ev)
	})
	if err != nil {
		return PruneHealth{}, err
	}
	// Storage measurement can perform network I/O. Do it only after the
	// authorization and audit transaction has committed, without holding locks.
	out.Diagnostics = s.diagnosticHealth(metadata, now, stepUp, instance, incarnation)
	s.pkiHealth(ctx, &out)
	s.rotationHealth(ctx, &out)
	return out, nil
}
