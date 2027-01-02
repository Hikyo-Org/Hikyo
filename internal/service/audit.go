package service

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Audits is the audit trail's read surface (#45, audit-model ADR § Storage
// and export). Reading the trail is itself audited, unconditionally: a query
// commits its own event in the same transaction as the page read (durable
// before the response); an export takes the INTENT/OUTCOME pair with every
// page read in its own transaction under a fresh proof.
type Audits struct {
	DB *store.DB
	// Budget applies the ops-spec § 179 / § 20 expensive-path budget to exports:
	// 5/min per principal, 2 concurrent per org, 6 per instance. Nil disables it.
	Budget *Budget
}

func auditQueryOp(scope domain.Scope) (authz.Operation, error) {
	level, err := scope.Level()
	if err != nil {
		return "", err
	}
	switch level {
	case domain.LevelOrg:
		return authz.OpAuditQueryOrg, nil
	case domain.LevelProject:
		return authz.OpAuditQueryProject, nil
	case domain.LevelEnv:
		return authz.OpAuditQueryEnv, nil
	default:
		return "", fmt.Errorf("service: tenant audit query needs a tenant scope; use InstanceQuery for the instance trail")
	}
}

func auditExportOp(scope domain.Scope) (authz.Operation, error) {
	level, err := scope.Level()
	if err != nil {
		return "", err
	}
	switch level {
	case domain.LevelOrg:
		return authz.OpAuditExportOrg, nil
	case domain.LevelProject:
		return authz.OpAuditExportProject, nil
	case domain.LevelEnv:
		return authz.OpAuditExportEnv, nil
	default:
		return "", fmt.Errorf("service: tenant audit export needs a tenant scope; use InstanceExport for the instance trail")
	}
}

// AuditFilter and AuditEvent are the store's own types, re-exported so the
// transport layer names them through this package instead of importing the
// datastore directly (the internal/server -> internal/store boundary; the same
// alias seam the adapter surface uses). The store owns the shape; the handler
// builds the filter and renders the event without reaching past the service.
type AuditFilter = store.AuditFilter

// AuditEvent is one stored trail row, re-exported for the transport.
type AuditEvent = store.AuditEvent

// AuditPage is one interactive query response. Events are the rows that
// matched the filter's equality fields; NextSeq is the resume cursor for the
// next request; Exhausted is true when the trail has no more rows within the
// pinned window. The service fills the page (fillPage) — a selective filter no
// longer returns a near-empty page just because the underlying store read was
// sparse; it keeps reading until Events reaches the page limit or the trail
// ends. Events can still be short with Exhausted=false only when a per-request
// scan budget is spent (fillPage), in which case the caller resumes at NextSeq.
type AuditPage struct {
	ActorNames map[string]string
	Events     []store.AuditEvent
	NextSeq    int64
	UpperSeq   int64 // the session ceiling pinned for this paging run; echo it to resume
	Exhausted  bool
}

// queryEvent builds the audit.query event: normalized filters plus the count of
// rows RETURNED (matched) — one event per query, never one per row.
func queryEvent(ctx context.Context, principal domain.PrincipalID, f store.AuditFilter, rows int) (audit.Event, error) {
	payload := f.Normalized()
	payload["row_count"] = rows
	return newAuditEvent(ctx, audit.EventAuditQuery, principal, audit.Object{}, audit.OutcomeSuccess, "", payload)
}

// filterPageMatching applies the filter's equality fields to a scanned page under a
// pinned session ceiling, reporting the scan cursor and exhaustion.
//
// Two things run OUTSIDE the SQL: the equality match (see AuditFilter.Matches)
// and the ceiling. The ceiling is the crux of stable paging — a query commits
// its own audit.query event, so a cursor left to chase the trail's tail would
// never end (and at limit 1 could not advance at all). The ceiling is the max
// seq pinned when paging began; a row above it means a writer (this reader's
// own event, or a concurrent one) appended after the snapshot, and the page
// stops there. The cursor advances over SCANNED rows within the ceiling, not
// matched ones, so a sparse filter never skips or re-reads.
func filterPageMatching(scanned []store.AuditEvent, f store.AuditFilter, ceiling int64, matcher store.AuditMatcher) AuditPage {
	matched := make([]store.AuditEvent, 0, len(scanned))
	page := AuditPage{NextSeq: f.AfterSeq, UpperSeq: ceiling}
	reachedCeiling := false
	for _, e := range scanned {
		if e.Seq > ceiling {
			reachedCeiling = true
			break
		}
		page.NextSeq = e.Seq
		if matcher.Matches(e) {
			matched = append(matched, e)
		}
	}
	page.Events = matched
	limit := min(f.Limit, store.AuditMaxPageSize)
	// End of the run: the scan hit a row past the ceiling, the store returned a
	// short page, or an ascending cursor has reached the pinned top. A newest
	// first run starts at that top, so only the first two end it.
	page.Exhausted = reachedCeiling || len(scanned) < limit || !f.Newest && page.NextSeq >= ceiling
	return page
}

// fillPage reads store pages under the pinned ceiling until it has a full
// limit-sized page of MATCHING rows, the trail is exhausted, or a bounded scan
// budget is spent. It exists because the equality match runs in Go (analyzer 2:
// an optional predicate has no provable SQL shape on a tenant-owned table), so a
// single store read of `limit` rows can return far fewer matches than the caller
// asked for — the sparse-page bug. Looping here, not in the store, keeps the
// match in Go while still handing back a dense page. read wraps the scope-bound
// PageTenant/PageInstance call; each iteration advances its own AfterSeq cursor.
//
// keep is an optional second predicate applied after the store's Matches — it
// carries the ActorName filter, which needs the authorizer to resolve each
// row's principal name and so cannot live in the pure store.Matches. nil means
// no extra filter. Rows keep advancing the scanned cursor whether keep drops
// them or not, exactly as Matches-rejected rows do.
func fillPage(ctx context.Context, f store.AuditFilter, ceiling int64, read func(context.Context, store.AuditFilter) ([]store.AuditEvent, error), keep func(store.AuditEvent) (bool, error)) (AuditPage, error) {
	limit := min(f.Limit, store.AuditMaxPageSize)
	// An unselective filter matches every scanned row, so one read of `limit`
	// fills the page; a selective one reads full store pages so a sparse trail
	// still fills in few round trips.
	chunk := limit
	if f.Selective() {
		chunk = store.AuditMaxPageSize
	}
	out := AuditPage{NextSeq: f.AfterSeq, UpperSeq: ceiling}
	// Newest first pages downward from an exclusive cursor, so the first page
	// starts just above the pinned ceiling and no cursor can start higher.
	if f.Newest && (out.NextSeq == 0 || out.NextSeq > ceiling) {
		out.NextSeq = min(ceiling, math.MaxInt64-1) + 1
	}
	matched := make([]store.AuditEvent, 0, limit)
	cf := f
	cf.Limit = chunk
	// ponytail: cap the per-request scan so a filter that matches almost nothing
	// can't walk the whole trail in one request; a spent budget returns a short
	// page with Exhausted=false and the caller pages on from NextSeq. 16 full
	// store pages (up to 16 000 scanned rows) before yielding; raise if a real
	// trail needs a deeper single-request reach.
	const maxChunks = 16
	matcher := f.Compile()
	for i := 0; i < maxChunks; i++ {
		cf.AfterSeq = out.NextSeq
		scanned, err := read(ctx, cf)
		if err != nil {
			return AuditPage{}, err
		}
		// filterPageMatching scans one chunk under the ceiling: cf.Limit == chunk, so its
		// short-page EOF test compares against the size actually requested.
		cp := filterPageMatching(scanned, cf, ceiling, matcher)
		for idx, e := range cp.Events {
			if keep != nil {
				ok, err := keep(e)
				if err != nil {
					return AuditPage{}, err
				}
				if !ok {
					continue
				}
			}
			matched = append(matched, e)
			if len(matched) >= limit {
				out.Events = matched
				// Resume at the last RETURNED row so surplus matches in this chunk
				// are re-scanned next request, never skipped. More rows remain
				// unless this was the chunk's last match and the chunk was itself
				// exhausted (ceiling reached or trail ended).
				out.NextSeq = e.Seq
				out.Exhausted = idx == len(cp.Events)-1 && cp.Exhausted
				return out, nil
			}
		}
		out.NextSeq = cp.NextSeq
		if cp.Exhausted {
			out.Events = matched
			out.Exhausted = true
			return out, nil
		}
	}
	// Scan budget spent without filling the page: hand back what matched and let
	// the caller resume from the cursor. Rare — a filter matching < ~1/160 of the
	// trail — and self-healing across requests.
	out.Events = matched
	out.Exhausted = false
	return out, nil
}

// developerActor reports whether the row was written by a developer
// credential. Its devp_ principal is synthetic and has no name; the person who
// delegated it is the row's authority.
func developerActor(e store.AuditEvent) bool {
	return strings.HasPrefix(e.Actor.ID, "devp_")
}

// actorSubject is the principal whose name labels the row's actor: the actor,
// or the delegating person for a developer credential. That id is already on
// the row the caller is authorized to read, so naming it admits no new row.
func actorSubject(e store.AuditEvent) domain.PrincipalID {
	if developerActor(e) {
		return domain.PrincipalID(e.AuthorityID)
	}
	return domain.PrincipalID(e.Actor.ID)
}

// actorLabel renders the subject's name as the row's actor name.
func actorLabel(e store.AuditEvent, name string) string {
	if name == "" || !developerActor(e) {
		return name
	}
	return name + " (developer credential " + e.Actor.ID + ")"
}

// matchesActor applies the ActorName filter to the person's name and to the
// rendered label, so a developer credential's rows are found under either.
func matchesActor(f store.AuditFilter, e store.AuditEvent, name string) bool {
	return f.MatchesActorName(name) || developerActor(e) && name != "" && f.MatchesActorName(actorLabel(e, name))
}

// actorNameKeep builds the ActorName post-filter for fillPage, or nil when the
// filter is unset. It resolves each scanned row's principal name through the
// read transaction's authorizer — only names already disclosed on rows the
// caller is authorized to read — and globs it against f.ActorName. This is the
// "search principal by name" filter: it narrows an already-authorized view and
// performs no directory lookup, so it exposes nothing the caller cannot already
// read off the page (principal_names.go).
func actorNameKeep(ctx context.Context, az *authz.TxAuthorizer, f store.AuditFilter) func(store.AuditEvent) (bool, error) {
	if f.ActorName == "" {
		return nil
	}
	names := newPrincipalNames()
	return func(e store.AuditEvent) (bool, error) {
		name, err := names.get(ctx, az, actorSubject(e))
		if err != nil {
			return false, err
		}
		return matchesActor(f, e, name), nil
	}
}

// Query returns one bounded page of the tenant trail addressed by scope. The
// page is materialized, the query event inserted, and both commit in one
// transaction — the event is durable before any byte of the response exists
// outside it.
//
// Interactive pages are ordered by the allocation seq. A transaction that
// commits out of allocation order can land below a cursor that already passed
// it, so that event can be absent from the remainder of one paging session; it
// is durable and a fresh query recovers it. Export is the gap-free surface: it
// pages in commit order behind the writer barrier.
func (s *Audits) Query(ctx context.Context, principal domain.PrincipalID, scope domain.Scope, f store.AuditFilter) (AuditPage, error) {
	return s.QueryActor(ctx, LocalPrincipal(principal), scope, f)
}

// QueryActor resolves a network caller inside the same transaction that reads
// and records the audit page, preserving session assurance and revocation.
func (s *Audits) QueryActor(ctx context.Context, actor Actor, scope domain.Scope, f store.AuditFilter) (AuditPage, error) {
	// Commit order is export-only. Ignore internal cursor fields if a caller
	// constructs AuditFilter directly instead of using an API decoder.
	f.Order = store.AuditPageBySeq
	f.AfterCommitSeq = 0
	op, err := auditQueryOp(scope)
	if err != nil {
		return AuditPage{}, err
	}
	var page AuditPage
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, err := actor.resolve(ctx, az, time.Now().UTC())
		if err != nil {
			return err
		}
		p, err := az.Authorize(ctx, caller, op, scope)
		if err != nil {
			return err
		}
		ceiling := f.ToSeq
		if ceiling == 0 {
			ceiling, err = r.Audit().MaxTenantSeq(ctx, p)
			if err != nil {
				return err
			}
		}
		page, err = fillPage(ctx, f, ceiling, func(ctx context.Context, cf store.AuditFilter) ([]store.AuditEvent, error) {
			return r.Audit().PageTenant(ctx, p, cf)
		}, actorNameKeep(ctx, az, f))
		if err != nil {
			return err
		}
		if err := nameAuditActors(ctx, az, &page); err != nil {
			return err
		}
		// Record the pinned ceiling in the query's own audit event.
		f.ToSeq = ceiling
		ev, err := queryEvent(ctx, caller.Principal, f, len(page.Events))
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, p, ev)
	})
	if err != nil {
		return AuditPage{}, err
	}
	return page, nil
}

// InstanceQuery is Query for the instance trail, under an instance-scope
// audit-read grant — grant-evaluated, never route-implied.
func (s *Audits) InstanceQuery(ctx context.Context, principal domain.PrincipalID, f store.AuditFilter) (AuditPage, error) {
	return s.InstanceQueryActor(ctx, LocalPrincipal(principal), f)
}

// InstanceQueryActor is InstanceQuery with transaction-local bearer resolution.
func (s *Audits) InstanceQueryActor(ctx context.Context, actor Actor, f store.AuditFilter) (AuditPage, error) {
	// Commit order is export-only; interactive queries always expose seq order.
	f.Order = store.AuditPageBySeq
	f.AfterCommitSeq = 0
	var page AuditPage
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, err := actor.resolve(ctx, az, time.Now().UTC())
		if err != nil {
			return err
		}
		p, err := az.Authorize(ctx, caller, authz.OpAuditInstanceQuery, domain.Scope{})
		if err != nil {
			return err
		}
		ceiling := f.ToSeq
		if ceiling == 0 {
			ceiling, err = r.Audit().MaxInstanceSeq(ctx, p)
			if err != nil {
				return err
			}
		}
		page, err = fillPage(ctx, f, ceiling, func(ctx context.Context, cf store.AuditFilter) ([]store.AuditEvent, error) {
			return r.Audit().PageInstance(ctx, p, cf)
		}, actorNameKeep(ctx, az, f))
		if err != nil {
			return err
		}
		if err := nameAuditActors(ctx, az, &page); err != nil {
			return err
		}
		f.ToSeq = ceiling
		ev, err := queryEvent(ctx, caller.Principal, f, len(page.Events))
		if err != nil {
			return err
		}
		return r.Audit().InsertInstance(ctx, p, ev)
	})
	if err != nil {
		return AuditPage{}, err
	}
	return page, nil
}

// exportLine is the JSONL export shape: one schema-versioned event per line,
// exactly what the table holds — payloads included, plaintext excluded by
// construction because it was never written.
type exportLine struct {
	Seq              int64          `json:"seq"`
	ID               string         `json:"id"`
	Type             string         `json:"type"`
	SchemaVersion    int            `json:"schema_version"`
	OccurredAt       string         `json:"occurred_at"`
	OccurredAsserted bool           `json:"occurred_asserted"`
	RecordedAt       string         `json:"recorded_at"`
	ActorID          string         `json:"actor_id,omitempty"`
	ActorClass       string         `json:"actor_class"`
	ActorCredential  string         `json:"actor_credential_id,omitempty"`
	AuthorityID      string         `json:"authority_id,omitempty"`
	ScopeClass       string         `json:"scope_class"`
	OrgID            string         `json:"org_id,omitempty"`
	ProjectID        string         `json:"project_id,omitempty"`
	EnvID            string         `json:"env_id,omitempty"`
	ObjectType       string         `json:"object_type,omitempty"`
	ObjectID         string         `json:"object_id,omitempty"`
	Outcome          string         `json:"outcome"`
	CorrelationID    string         `json:"correlation_id,omitempty"`
	SourceIP         string         `json:"source_ip,omitempty"`
	UserAgent        string         `json:"user_agent,omitempty"`
	Origin           string         `json:"origin"`
	Payload          jsontext.Value `json:"payload"`
}

func writeLine(w io.Writer, e store.AuditEvent) error {
	line := exportLine{
		Seq: e.Seq, ID: e.ID, Type: string(e.Type), SchemaVersion: e.SchemaVersion,
		OccurredAt:       audit.FormatTime(e.OccurredAt),
		OccurredAsserted: e.OccurredAsserted,
		RecordedAt:       audit.FormatTime(e.RecordedAt),
		ActorID:          e.Actor.ID, ActorClass: string(e.Actor.Class),
		ActorCredential: e.Actor.CredentialID, AuthorityID: e.AuthorityID,
		ScopeClass: e.ScopeClass,
		OrgID:      e.OrgID, ProjectID: e.ProjectID, EnvID: e.EnvID,
		ObjectType: e.Object.Type, ObjectID: e.Object.ID,
		Outcome: string(e.Outcome), CorrelationID: e.CorrelationID,
		SourceIP: e.SourceIP, UserAgent: e.UserAgent, Origin: string(e.Origin),
		Payload: jsontext.Value(e.RawPayload),
	}
	b, err := json.Marshal(line, jsonwire.Stable)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

// ErrExportUnpaired marks an export that stopped without its terminal
// OUTCOME event: mid-export revocation. The started event without a
// completed event is the ADR's visible reconciliation case, and the denial
// event the revoked page-authorization flushed records the cause. A
// completed event cannot be written here without fabricating authority the
// principal no longer holds — proofs are grant-evaluated per page, and the
// audit-model ADR's single enumerated proof-free writer is the denial
// writer alone (amendment part 4). Stated as a deviation in the handoff.
var ErrExportUnpaired = fmt.Errorf("service: audit export stopped by authorization loss; started event has no completed pair")

// ExportOutcome is how one export run ended. The first three are the outcome
// of its terminal export_completed event; ExportRevoked has no terminal event
// (see ErrExportUnpaired).
type ExportOutcome string

const (
	ExportSucceeded    ExportOutcome = "success"
	ExportFailed       ExportOutcome = "failure"
	ExportDisconnected ExportOutcome = "disconnected"
	ExportRevoked      ExportOutcome = "revoked"
)

// ExportReceipt is the run's own account of an export whose INTENT is
// durable: the started event, the rows written to the sink, and how the run
// ended. OutcomeRecorded tells whether the paired export_completed event is
// durable. The receipt counts rows; it does not attest that the trail has no
// sequence gaps. A zero StartedEventID means the export stopped before its
// INTENT committed, so nothing was streamed.
type ExportReceipt struct {
	StartedEventID  string
	SnapshotTime    time.Time
	RowsStreamed    int
	Outcome         ExportOutcome
	Cause           string
	OutcomeRecorded bool
}

// ExportMetadataWriter optionally binds a streaming sink to its durable INTENT
// and effective inclusive recorded_at upper bound, before the first event byte.
// Calling this method does not authorize any further trail disclosure.
type ExportMetadataWriter interface {
	BeginAuditExport(startedEventID string, snapshotTime time.Time)
}

// Export streams the addressed slice of the tenant trail as JSONL:
// export_started durable BEFORE the first byte; each page read in its own
// transaction under a fresh proof (revoking audit-read stops the stream at
// the next page boundary); only committed page data is emitted; a terminal
// export_completed on success, page failure and sink disconnect. pageSize
// bounds each page read (the ops spec owns defaults).
func (s *Audits) Export(ctx context.Context, principal domain.PrincipalID, scope domain.Scope, f store.AuditFilter, pageSize int, w io.Writer) error {
	_, err := s.ExportActor(ctx, LocalPrincipal(principal), scope, f, pageSize, w)
	return err
}

// ExportActor re-resolves the bearer and its assurance at every page boundary.
func (s *Audits) ExportActor(ctx context.Context, actor Actor, scope domain.Scope, f store.AuditFilter, pageSize int, w io.Writer) (ExportReceipt, error) {
	op, err := auditExportOp(scope)
	if err != nil {
		return ExportReceipt{}, err
	}
	if pageSize <= 0 {
		return ExportReceipt{}, fmt.Errorf("service: export page size must be positive")
	}
	principal, err := s.authorizeAuditActor(ctx, actor, op, scope)
	if err != nil {
		return ExportReceipt{}, err
	}
	// § 179 / § 20 expensive-path budget: 5/min per principal, 2 concurrent per
	// org, 6 per instance. Taken only once the caller is authorized, and held for
	// the whole stream: a running export occupies its slot until it ends.
	release, err := s.Budget.acquire(budgetValuesExport, budgetKeys{Org: scope.Org})
	if err != nil {
		return ExportReceipt{}, err
	}
	defer release()
	if _, err := s.Budget.acquire(budgetExportRate, budgetKeys{Principal: principal}); err != nil {
		return ExportReceipt{}, err
	}
	insertTenant := func(ctx context.Context, r store.Repos, p authz.Proof, ev audit.Event) error {
		return r.Audit().InsertTenant(ctx, p, ev)
	}
	page := func(ctx context.Context, r store.ReadRepos, p authz.Proof, pf store.AuditFilter) ([]store.AuditEvent, error) {
		return r.Audit().PageTenant(ctx, p, pf)
	}
	return s.export(ctx, actor, principal, op, scope, f, pageSize, w, insertTenant, page)
}

// InstanceExport is Export for the instance trail.
func (s *Audits) InstanceExport(ctx context.Context, principal domain.PrincipalID, f store.AuditFilter, pageSize int, w io.Writer) error {
	return s.InstanceExportActor(ctx, LocalPrincipal(principal), f, pageSize, w)
}

// InstanceExportActor is InstanceExport with transaction-local bearer resolution.
func (s *Audits) InstanceExportActor(ctx context.Context, actor Actor, f store.AuditFilter, pageSize int, w io.Writer) error {
	_, err := s.InstanceExportActorReceipt(ctx, actor, f, pageSize, w)
	return err
}

// InstanceExportActorReceipt is the instance route's completion-protocol seam.
// It uses exactly the same receipt, paging and authorization owner as tenant exports.
func (s *Audits) InstanceExportActorReceipt(ctx context.Context, actor Actor, f store.AuditFilter, pageSize int, w io.Writer) (ExportReceipt, error) {
	if pageSize <= 0 {
		return ExportReceipt{}, fmt.Errorf("service: export page size must be positive")
	}
	// Instance export has no org: it is bounded by 5/min per principal and the
	// 6-per-instance concurrency only (budgetExportInstanceConcurrency), never the 2-per-org
	// bound, which would otherwise collapse every instance export into one "" org
	// bucket.
	principal, err := s.authorizeAuditActor(ctx, actor, authz.OpAuditInstanceExport, domain.Scope{})
	if err != nil {
		return ExportReceipt{}, err
	}
	release, err := s.Budget.acquire(budgetExportInstanceConcurrency, budgetKeys{})
	if err != nil {
		return ExportReceipt{}, err
	}
	defer release()
	if _, err := s.Budget.acquire(budgetExportRate, budgetKeys{Principal: principal}); err != nil {
		return ExportReceipt{}, err
	}
	insertInstance := func(ctx context.Context, r store.Repos, p authz.Proof, ev audit.Event) error {
		return r.Audit().InsertInstance(ctx, p, ev)
	}
	page := func(ctx context.Context, r store.ReadRepos, p authz.Proof, pf store.AuditFilter) ([]store.AuditEvent, error) {
		return r.Audit().PageInstance(ctx, p, pf)
	}
	return s.export(ctx, actor, principal, authz.OpAuditInstanceExport, domain.Scope{}, f, pageSize, w, insertInstance, page)
}

func (s *Audits) authorizeAuditActor(ctx context.Context, actor Actor, op authz.Operation, scope domain.Scope) (domain.PrincipalID, error) {
	var principal domain.PrincipalID
	err := tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		caller, err := actor.resolve(ctx, az, time.Now().UTC())
		if err != nil {
			return err
		}
		if _, err := az.Authorize(ctx, caller, op, scope); err != nil {
			return err
		}
		principal = caller.Principal
		return nil
	})
	return principal, err
}

func (s *Audits) export(
	ctx context.Context,
	actor Actor,
	principal domain.PrincipalID,
	op authz.Operation,
	scope domain.Scope,
	f store.AuditFilter,
	pageSize int,
	w io.Writer,
	insert func(context.Context, store.Repos, authz.Proof, audit.Event) error,
	page func(context.Context, store.ReadRepos, authz.Proof, store.AuditFilter) ([]store.AuditEvent, error),
) (ExportReceipt, error) {
	// The page cap is the same store.AuditMaxPageSize the store enforces; clamp
	// here so the loop's end-of-data test (len(rows) < pageSize) uses the bound
	// the reader actually applied, never the caller's larger request. Without
	// this, a pageSize above the cap reads a clamped short first page, mistakes
	// it for EOF, and silently truncates the export.
	pageSize = min(pageSize, store.AuditMaxPageSize)
	snapshotTime, err := s.DB.AuditExportSnapshotTime(ctx)
	if err != nil {
		return ExportReceipt{}, err
	}
	f.RetentionSnapshot = snapshotTime
	if f.To.IsZero() || f.To.After(snapshotTime) {
		f.To = snapshotTime
	}
	started, err := newAuditEvent(ctx, audit.EventAuditExportStarted, principal, audit.Object{}, audit.OutcomeIntent, "", f.Normalized())
	if err != nil {
		return ExportReceipt{}, err
	}

	// INTENT: export_started, durable before the first byte. Postgres assigns
	// database-owned commit_seq immediately before commit; every page advances
	// that cursor instead of allocation-ordered seq. sqlite's single writer
	// makes commit_seq equivalent to seq.
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, err := actor.resolve(ctx, az, time.Now().UTC())
		if err != nil {
			return err
		}
		p, err := az.Authorize(ctx, caller, op, scope)
		if err != nil {
			return err
		}
		return insert(ctx, r, p, started)
	})
	if err != nil {
		return ExportReceipt{}, err
	}

	// The terminal OUTCOME must be able to commit even when the request
	// context is already dead — a client disconnect cancels ctx, and the
	// `disconnected` outcome exists precisely for that case. WithoutCancel
	// keeps the request's values (wire metadata) but drops its cancellation;
	// the transaction layer applies its own bounded deadline.
	terminalCtx := context.WithoutCancel(ctx)
	completed := func(outcome audit.Outcome, cause string, rows int) error {
		payload := audit.Payload{"rows_streamed": rows}
		if cause != "" {
			payload["cause"] = cause
		}
		ev, err := newAuditEvent(terminalCtx, audit.EventAuditExportCompleted, principal, audit.Object{}, outcome, started.ID, payload)
		if err != nil {
			return err
		}
		return tx.Write(terminalCtx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			caller, err := actor.resolve(ctx, az, time.Now().UTC())
			if err != nil {
				return err
			}
			p, err := az.Authorize(ctx, caller, op, scope)
			if err != nil {
				return err
			}
			return insert(ctx, r, p, ev)
		})
	}

	// Compile only after authorization and validation of the durable INTENT.
	matcher := f.Compile()
	streamed := 0
	commitCursor := store.AuditCommitSeq(0)
	writersSettled := false
	// The ActorName filter resolves principal names, which needs the authorizer;
	// the cache is warmed inside each page's read transaction (below) and read
	// back when the page is filtered after commit. Same disclosure rule as the
	// interactive query — only names on rows this proof already admitted.
	names := newPrincipalNames()
	receipt := ExportReceipt{StartedEventID: started.ID, SnapshotTime: f.To.UTC()}
	if metadata, ok := w.(ExportMetadataWriter); ok {
		metadata.BeginAuditExport(receipt.StartedEventID, receipt.SnapshotTime)
	}
	// finish writes the terminal OUTCOME and fills the receipt from it. If the
	// terminal event cannot commit, the receipt says so, and a clean stream
	// reports failure: the receipt never claims more than the trail holds.
	finish := func(outcome audit.Outcome, cause string) error {
		receipt.RowsStreamed, receipt.Outcome, receipt.Cause = streamed, ExportOutcome(outcome), cause
		if err := completed(outcome, cause, streamed); err != nil {
			if outcome == audit.OutcomeSuccess {
				receipt.Outcome, receipt.Cause = ExportFailed, "outcome-write-failed"
			}
			return err
		}
		receipt.OutcomeRecorded = true
		return nil
	}
	for {
		// Each page: its own transaction, its own freshly minted proof —
		// #15's re-authorize-before-every-sensitive-step and #23's
		// proof-dies-with-its-transaction, applied literally.
		var rows []store.AuditEvent
		pf := f
		pf.Limit = pageSize
		pf.Order = store.AuditPageByCommit
		pf.AfterCommitSeq = commitCursor
		err := tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
			caller, err := actor.resolve(ctx, az, time.Now().UTC())
			if err != nil {
				return err
			}
			p, err := az.Authorize(ctx, caller, op, scope)
			if err != nil {
				return err
			}
			rows, err = page(ctx, r, p, pf)
			if err != nil {
				return err
			}
			// Warm the name cache for this page's rows while the authorizer is in
			// scope; the name filter is applied after the transaction commits.
			if f.ActorName != "" {
				for _, e := range rows {
					if _, err := names.get(ctx, az, actorSubject(e)); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			if isDenial(err) {
				// Authentication or authorization lost at a page boundary:
				// stop without minting another proof. A grant refusal records
				// its denial; the started event remains unpaired in either
				// case (see ErrExportUnpaired).
				receipt.RowsStreamed, receipt.Outcome = streamed, ExportRevoked
				return receipt, fmt.Errorf("%w: %w", ErrExportUnpaired, err)
			}
			// Internal page failure: terminal OUTCOME with cause, under the
			// still-held authorization.
			if cerr := finish(audit.OutcomeFailure, "page-read-failed"); cerr != nil {
				return receipt, fmt.Errorf("service: export failed and its terminal event failed too: %w", fmt.Errorf("%w; %w", cerr, err))
			}
			return receipt, err
		}
		// Only committed page data is ever emitted: rows left the read
		// transaction after its commit, so no byte crosses the response
		// boundary ahead of its transaction.
		for _, e := range rows {
			// Advance the cursor over EVERY scanned row, before the filter, so a
			// filtered-out row is not re-read on the next page. The end-of-data
			// test below stays on len(rows) — the SCANNED count — so a page that
			// filters down to fewer than pageSize matches is never mistaken for
			// the end of the trail.
			commitCursor = e.CommitSeq
			if !matcher.Matches(e) {
				continue
			}
			// The ActorName filter (glob on the resolved principal name) runs off
			// the cache warmed inside the read transaction above — the store's
			// Matches cannot resolve names. Empty ActorName keeps every row.
			if !matchesActor(f, e, names.cached(actorSubject(e))) {
				continue
			}
			if werr := writeLine(w, e); werr != nil {
				if cerr := finish(audit.OutcomeDisconnected, "sink-error"); cerr != nil {
					return receipt, fmt.Errorf("service: export sink failed and its terminal event failed too: %w", fmt.Errorf("%w; %w", cerr, werr))
				}
				return receipt, fmt.Errorf("service: export sink: %w", werr)
			}
			streamed++
		}
		if len(rows) < pageSize {
			if !writersSettled {
				if err := s.DB.AwaitAuditExportWriters(ctx); err != nil {
					if cerr := finish(audit.OutcomeFailure, "writer-barrier-failed"); cerr != nil {
						return receipt, fmt.Errorf("service: export writer barrier failed and its terminal event failed too: %w", fmt.Errorf("%w; %w", cerr, err))
					}
					return receipt, err
				}
				writersSettled = true
				continue
			}
			err := finish(audit.OutcomeSuccess, "")
			return receipt, err
		}
	}
}

func isDenial(err error) bool {
	return err != nil && (errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrUnauthorized) || errors.Is(err, domain.ErrUnauthenticated))
}
