package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/auditrow"
	"github.com/Hikyo-Org/hikyo/internal/store/pgbatch"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// Audit trail repositories (#45, audit-model ADR § Storage and export). The
// application layer holds INSERT and SELECT only on both audit tables — the
// append-only invariant scans the query files; these are the only proof-
// carrying doors to them (the denial writer is the authorization package's
// own enumerated path and does not pass through here).
//
// Chain binding follows the store's universal rule: a tenant event's chain
// is the proof's resolved chain — the caller's Event.Scope is deliberately
// ignored and overwritten, so caller arguments structurally cannot reach a
// chain column. Page reads bind their chain predicates the same way.

// AuditFilter is the normalized filter structure for trail reads. Zero From
// means the epoch; zero To means unbounded (bound to MaxTime at the query).
// AfterSeq is the public allocation-order lower bound; Limit is the page size
// and must be positive (the caller's bound — ops spec owns defaults). Export
// mode adds an internal commit-order cursor without changing AfterSeq.
//
// The time range, AfterSeq lower bound and chain scope are enforced by the
// store's SQL (chain-confined, analyzer-2-provable). The equality fields below
// are applied by Matches AFTER the authorized page read — a projection on rows
// the proof already admitted, never a SQL predicate: analyzer 2 (tenant
// isolation, invariant 8) accepts only `col OP param` conjuncts, so an optional
// equality predicate has no provable SQL shape. An empty field is unset.
type AuditFilter struct {
	RetentionSnapshot time.Time // internal export guard; not a client filter
	From              time.Time
	To                time.Time
	AfterSeq          int64
	ToSeq             int64 // session ceiling: interactive pages never return seq above this
	Limit             int
	Actor             string   // actor_id (the acting principal), exact
	ActorName         string   // actor display name/username, glob; service-resolved (see below)
	Type              string   // event type (the operation), glob
	Outcomes          []string // outcomes; empty = any, else set membership
	ObjectType        string   // object type (a supported resource identifier), glob
	ObjectID          string   // object id (a supported resource identifier), glob
	CorrelationID     string   // links INTENT and OUTCOME of one act, exact
	// Key matches one configuration key, by id or by name, across the event
	// shapes that record it (see eventNamesKey). Exact.
	Key string
	// Newest reads interactive pages newest first. AfterSeq is then the
	// exclusive upper cursor: the page holds rows with seq < AfterSeq.
	Newest         bool
	Order          AuditPageOrder // service-controlled page mode; excluded from Normalized
	AfterCommitSeq AuditCommitSeq // service-controlled export cursor; excluded from Normalized
}

// matchGlob reports whether s satisfies a `*`-wildcard pattern. A pattern with
// no `*` is an exact, case-sensitive match — identical to the pre-wildcard
// behavior, so existing exact filters are unchanged. `*` matches any run
// (including empty); segments between stars must appear in order. There is no
// malformed-pattern error path (unlike path.Match), so no validation plumbing
// is needed at the transport boundary — every string is a valid pattern.
func matchGlob(pattern, s string) bool {
	return compileAuditGlob(pattern).matches(s)
}

type auditGlob struct {
	exact string
	parts []string
}

func compileAuditGlob(pattern string) auditGlob {
	if !strings.Contains(pattern, "*") {
		return auditGlob{exact: pattern}
	}
	return auditGlob{parts: strings.Split(pattern, "*")}
}

func (g auditGlob) matches(s string) bool {
	if g.parts == nil {
		return g.exact == s
	}
	if !strings.HasPrefix(s, g.parts[0]) {
		return false
	}
	s = s[len(g.parts[0]):]
	last := g.parts[len(g.parts)-1]
	for _, mid := range g.parts[1 : len(g.parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return strings.HasSuffix(s, last)
}

// AuditMatcher is an immutable snapshot of the row predicates in an AuditFilter.
// Cursor, normalization and actor-name resolution remain owned by the caller.
// It is safe to reuse across chunks even when the source filter is later edited.
type AuditMatcher struct {
	key                       string
	actor, correlationID      string
	typ, objectType, objectID auditGlob
	outcomes                  []string
}

// Compile snapshots the filter's row predicates and splits wildcard patterns once.
func (f AuditFilter) Compile() AuditMatcher {
	m := f.rowMatcher()
	m.outcomes = slices.Clone(f.Outcomes)
	return m
}

// rowMatcher borrows Outcomes for a single synchronous match. Only Compile
// returns a reusable matcher, after detaching that slice from the source.
func (f AuditFilter) rowMatcher() AuditMatcher {
	return AuditMatcher{
		actor: f.Actor, correlationID: f.CorrelationID,
		typ: compileAuditGlob(f.Type), objectType: compileAuditGlob(f.ObjectType),
		objectID: compileAuditGlob(f.ObjectID), outcomes: f.Outcomes, key: f.Key,
	}
}

func (g auditGlob) unset() bool { return g.parts == nil && g.exact == "" }

// Matches reports whether a scanned row satisfies the filter's row fields. It is
// pure and engine-independent by construction, so browser and CLI queries over
// the same filter select the same events regardless of storage engine. The time
// range, cursor and scope are already applied by the SQL that produced e. The
// text fields (Type, ObjectType, ObjectID) accept `*` wildcards via matchGlob;
// Actor and CorrelationID stay exact (opaque ids). ActorName is NOT checked
// here: it filters on the acting principal's display name, which only the
// service can resolve (it needs the authorizer), so the service applies it
// after Matches — see internal/service/audit.go.
func (f AuditFilter) Matches(e AuditEvent) bool {
	return f.rowMatcher().Matches(e)
}

// Matches applies the compiled row predicates without per-row allocations.
func (m AuditMatcher) Matches(e AuditEvent) bool {
	switch {
	case m.actor != "" && e.Actor.ID != m.actor:
		return false
	case !m.typ.unset() && !m.typ.matches(string(e.Type)):
		return false
	case len(m.outcomes) > 0 && !slices.Contains(m.outcomes, string(e.Outcome)):
		return false
	case !m.objectType.unset() && !m.objectType.matches(e.Object.Type):
		return false
	case !m.objectID.unset() && !m.objectID.matches(e.Object.ID):
		return false
	case m.correlationID != "" && e.CorrelationID != m.correlationID:
		return false
	case m.key != "" && !eventNamesKey(e, m.key):
		return false
	default:
		return true
	}
}

// eventNamesKey reports whether a row is about the key: its object is that key,
// or its payload records the key's id ("key_id", "username_key_id", a rule's
// "key:<id>" selector) or, on
// delivery events, its name ("key"). A payload "name" or "previous_name" counts
// only on a key object, because other events use those members for unrelated
// names. Not every row records a name, so the id is the fuller search.
func eventNamesKey(e AuditEvent, key string) bool {
	if e.Object.Type == "key" && e.Object.ID == key {
		return true
	}
	var payload map[string]any
	if json.Unmarshal([]byte(e.RawPayload), &payload) != nil {
		return false
	}
	if payload["key_id"] == key || payload["username_key_id"] == key || payload["key"] == key {
		return true
	}
	// A rule's selector lists its keys as "key:<id>".
	if e.Object.Type == "rule" {
		selected, _ := payload["keys"].([]any)
		return slices.Contains(selected, any("key:"+key))
	}
	return e.Object.Type == "key" && (payload["name"] == key || payload["previous_name"] == key)
}

// MatchesActorName reports whether a resolved actor display name satisfies the
// ActorName glob. The service calls this after resolving e.Actor.ID -> name;
// Matches cannot, because name resolution needs the authorizer. An empty
// ActorName matches anything (the filter is unset).
func (f AuditFilter) MatchesActorName(name string) bool {
	return f.ActorName == "" || matchGlob(f.ActorName, name)
}

// Selective reports whether any row field is set — i.e. whether the filter can
// reject a scanned row (by Matches or by the service's ActorName pass). The
// service uses this to size store reads: an unselective filter returns every
// scanned row, so one read of the page limit suffices; a selective one may
// reject most rows, so the service reads full store pages and loops until the
// caller's page is filled. Kept beside Matches so the field list stays in sync.
func (f AuditFilter) Selective() bool {
	return f.Actor != "" || f.ActorName != "" || f.Type != "" || len(f.Outcomes) > 0 ||
		f.ObjectType != "" || f.ObjectID != "" || f.CorrelationID != "" || f.Key != ""
}

// AuditPageOrder names the storage order for an audit page.
type AuditPageOrder uint8

const (
	AuditPageBySeq AuditPageOrder = iota
	AuditPageByCommit
)

// AuditCommitSeq is postgres's database-owned export position.
type AuditCommitSeq int64

// auditMaxTime bounds an open-ended To (year 9999 is inside both engines'
// ranges and lexicographically last in the fixed-width text form).
var auditMaxTime = time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)

// AuditMaxPageSize is the page-size ceiling (ops-spec § 10 response caps: list
// endpoints paged, page ≤ 1 000 items; audit pages § 2). A larger requested
// Limit is CLAMPED here, not refused — a page cap is a response-shape bound
// like SCIM's count clamp, applied at the single store chokepoint every audit
// page read routes through.
const AuditMaxPageSize = 1000

// bounds normalizes and validates the filter. It takes a pointer so the page
// clamp it applies is seen by the SQL binding that follows in every caller.
func (f *AuditFilter) bounds() (from, to time.Time, err error) {
	if f.Limit <= 0 {
		return time.Time{}, time.Time{}, errors.New("store: audit page limit must be positive")
	}
	if f.Limit > AuditMaxPageSize {
		f.Limit = AuditMaxPageSize
	}
	if f.Order != AuditPageBySeq && f.Order != AuditPageByCommit {
		return time.Time{}, time.Time{}, fmt.Errorf("store: unknown audit page order %d", f.Order)
	}
	from = f.From.UTC()
	to = f.To.UTC()
	if f.To.IsZero() {
		to = auditMaxTime
	}
	return from, to, nil
}

// Normalized renders the filter as the audit.query event's payload fields —
// the parsed, normalized filter structure, never a raw query string.
func (f AuditFilter) Normalized() audit.Payload {
	p := audit.Payload{"filter_limit": f.Limit}
	if !f.From.IsZero() {
		p["filter_from"] = audit.FormatTime(f.From)
	}
	if !f.To.IsZero() {
		p["filter_to"] = audit.FormatTime(f.To)
	}
	if f.AfterSeq > 0 {
		p["filter_after_seq"] = f.AfterSeq
	}
	if f.ToSeq > 0 {
		p["filter_to_seq"] = f.ToSeq
	}
	if f.Actor != "" {
		p["filter_actor"] = f.Actor
	}
	if f.ActorName != "" {
		p["filter_actor_name"] = f.ActorName
	}
	if f.Type != "" {
		p["filter_type"] = f.Type
	}
	// One outcome renders as the scalar filter_outcome (unchanged payload for the
	// common single-outcome query); several render as the filter_outcomes list.
	switch len(f.Outcomes) {
	case 0:
	case 1:
		p["filter_outcome"] = f.Outcomes[0]
	default:
		p["filter_outcomes"] = f.Outcomes
	}
	if f.ObjectType != "" {
		p["filter_object_type"] = f.ObjectType
	}
	if f.ObjectID != "" {
		p["filter_object_id"] = f.ObjectID
	}
	if f.CorrelationID != "" {
		p["filter_correlation_id"] = f.CorrelationID
	}
	if f.Key != "" {
		p["filter_key"] = f.Key
	}
	if f.Newest {
		p["filter_newest_first"] = true
	}
	return p
}

// AuditEvent is one stored trail row: the envelope plus its storage-assigned
// seq and recorded_at, and the chain columns as plain strings (read-side
// output — the analyzer's tenant-typed-parameter rule concerns inputs).
type AuditEvent struct {
	audit.Event
	Seq        int64
	CommitSeq  AuditCommitSeq // postgres export cursor; equals Seq on sqlite
	RecordedAt time.Time
	ScopeClass string
	OrgID      string
	ProjectID  string
	EnvID      string
	RawPayload string // schema-versioned JSON as stored; export emits it verbatim
}

// AuditReader is the read side of the trails.
type AuditReader interface {
	// PageTenant returns one bounded page of the tenant trail addressed by
	// the proof's resolved chain (org proofs read the whole org, deeper
	// proofs read their refinement), in the filter's validated order.
	PageTenant(ctx context.Context, p authz.Proof, f AuditFilter) ([]AuditEvent, error)
	// PageInstance returns one bounded page of the instance trail.
	PageInstance(ctx context.Context, p authz.Proof, f AuditFilter) ([]AuditEvent, error)
	// MaxTenantSeq returns the highest seq in the tenant trail addressed by the
	// proof's resolved chain, or 0 when it is empty. It is the interactive
	// query's session ceiling: pinned once and carried by the caller so paging
	// terminates and never chases the audit.query events its own reads append.
	MaxTenantSeq(ctx context.Context, p authz.Proof) (int64, error)
	// MaxInstanceSeq is MaxTenantSeq for the instance trail.
	MaxInstanceSeq(ctx context.Context, p authz.Proof) (int64, error)
}

// AuditRepo adds the two insert doors. Insertion validates against the
// closed registry and fails the surrounding operation on refusal
// (fail-closed — an operation without its durable audit record does not
// complete).
type AuditRepo interface {
	AuditReader
	// InsertTenant writes tenant-trail events in argument order. Their chain is
	// the proof's resolved chain; the engine assigns recorded_at at its durable
	// insert boundary. Collect a loop's events and pass them together:
	// PostgreSQL then writes them in batches, not one round trip per event.
	InsertTenant(ctx context.Context, p authz.Proof, events ...audit.Event) error
	// InsertInstance writes one instance-trail event.
	InsertInstance(ctx context.Context, p authz.Proof, e audit.Event) error
	// ClaimOfflineRecord atomically claims the principal-scoped client record id.
	// False means a prior reconciliation already inserted it.
	ClaimOfflineRecord(ctx context.Context, p authz.Proof, principalID, recordID string, at time.Time) (bool, error)
}

// --- sqlite ---

type sqliteAudit struct {
	inserts *sqlitegen.Queries
	kindOf  auditrow.KindLookup
	q       *sqlitegen.Queries
	tok     *authz.TxToken
}

func (r sqliteRepos) Audit() AuditRepo {
	q := sqlitegen.New(r.db)
	a := sqliteAudit{q: q, inserts: q, kindOf: q.GetPrincipalKind, tok: r.tok}
	if owner, ok := r.db.(interface {
		auditSQLiteInserts() (*sqlitegen.Queries, auditrow.KindLookup)
	}); ok {
		// Only audit inserts bypass ordinary statement invalidation. They cannot
		// mutate principals; reads and all other repositories keep the owner path.
		a.inserts, a.kindOf = owner.auditSQLiteInserts()
	}
	return a
}

func (a sqliteAudit) InsertTenant(ctx context.Context, p authz.Proof, events ...audit.Event) error {
	for _, e := range events {
		row, err := tenantAuditRow(ctx, p, a.tok, a.kindOf, e, time.Now())
		if err != nil {
			return err
		}
		if err := a.inserts.InsertTenantAuditEvent(ctx, auditrow.SQLiteTenant(row)); err != nil {
			return err
		}
	}
	return nil
}

// tenantAuditRow verifies one event against the proof and builds its row.
func tenantAuditRow(ctx context.Context, p authz.Proof, tok *authz.TxToken, kindOf auditrow.KindLookup, e audit.Event, recordedAt time.Time) (audit.Row, error) {
	chain, err := authz.VerifyEvent(p, authz.StoreAuditTenantInsert, tok, e.Type)
	if err != nil {
		return audit.Row{}, err
	}
	e.Actor, err = auditrow.ResolveActorClass(ctx, kindOf, e.Actor, authz.IsSystemProof(p))
	if err != nil {
		return audit.Row{}, err
	}
	return audit.BuildRow(e, audit.TrailTenant, chain, recordedAt)
}

func (a sqliteAudit) InsertInstance(ctx context.Context, p authz.Proof, e audit.Event) error {
	if _, err := authz.VerifyEvent(p, authz.StoreAuditInstanceInsert, a.tok, e.Type); err != nil {
		return err
	}
	var err error
	e.Actor, err = auditrow.ResolveActorClass(ctx, a.kindOf, e.Actor, authz.IsSystemProof(p))
	if err != nil {
		return err
	}
	row, err := audit.BuildRow(e, audit.TrailInstance, domain.Scope{}, time.Now())
	if err != nil {
		return err
	}
	err = a.inserts.InsertInstanceAuditEvent(ctx, auditrow.SQLiteInstance(row))
	if sqliteUniqueViolation(err) {
		return fmt.Errorf("%w: duplicate instance audit event", ErrConflict)
	}
	return err
}

func (a sqliteAudit) ClaimOfflineRecord(ctx context.Context, p authz.Proof, principalID, recordID string, at time.Time) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreAuditClaimOfflineRecord, a.tok); err != nil {
		return false, err
	}
	n, err := a.q.ClaimOfflineRecord(ctx, sqlitegen.ClaimOfflineRecordParams{
		PrincipalID: principalID, RecordID: recordID, CreatedAt: CanonTime(at).Format(timeFormat),
	})
	return n == 1, err
}

func (a sqliteAudit) PageTenant(ctx context.Context, p authz.Proof, f AuditFilter) ([]AuditEvent, error) {
	chain, err := authz.Verify(p, authz.StoreAuditTenantPage, a.tok)
	if err != nil {
		return nil, err
	}
	from, to, err := f.bounds()
	if err != nil {
		return nil, err
	}
	level, err := chain.Level()
	if err != nil {
		return nil, err
	}
	if !f.RetentionSnapshot.IsZero() {
		if err := a.guardRetentionSnapshot(ctx, string(chain.Org), f.RetentionSnapshot); err != nil {
			return nil, err
		}
	}
	if f.Newest && f.Order == AuditPageBySeq {
		return a.pageTenantNewest(ctx, chain, level, f, from, to)
	}
	if f.Order == AuditPageByCommit {
		return a.pageTenantExport(ctx, chain, level, f, from, to)
	}
	var rows []sqlitegen.AuditTenantEvent
	switch level {
	case domain.LevelOrg:
		rows, err = a.q.PageTenantAuditOrg(ctx, sqlitegen.PageTenantAuditOrgParams{
			OrgID: string(chain.Org), Seq: f.AfterSeq,
			RecordedAt: audit.FormatTime(from), RecordedAt_2: audit.FormatTime(to),
			Limit: int64(f.Limit),
		})
	case domain.LevelProject:
		rows, err = a.q.PageTenantAuditProject(ctx, sqlitegen.PageTenantAuditProjectParams{
			OrgID: string(chain.Org), ProjectID: sql.NullString{String: string(chain.Project), Valid: true},
			Seq:        f.AfterSeq,
			RecordedAt: audit.FormatTime(from), RecordedAt_2: audit.FormatTime(to),
			Limit: int64(f.Limit),
		})
	case domain.LevelEnv:
		rows, err = a.q.PageTenantAuditEnv(ctx, sqlitegen.PageTenantAuditEnvParams{
			OrgID: string(chain.Org), ProjectID: sql.NullString{String: string(chain.Project), Valid: true},
			EnvID: sql.NullString{String: string(chain.Env), Valid: true}, Seq: f.AfterSeq,
			RecordedAt: audit.FormatTime(from), RecordedAt_2: audit.FormatTime(to),
			Limit: int64(f.Limit),
		})
	default:
		return nil, errors.New("store: tenant audit page with an empty chain")
	}
	if err != nil {
		return nil, err
	}
	out := make([]AuditEvent, 0, len(rows))
	for _, r := range rows {
		ev, err := auditEventFromSQLiteTenant(r)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

func (a sqliteAudit) PageInstance(ctx context.Context, p authz.Proof, f AuditFilter) ([]AuditEvent, error) {
	if _, err := authz.Verify(p, authz.StoreAuditInstancePage, a.tok); err != nil {
		return nil, err
	}
	from, to, err := f.bounds()
	if err != nil {
		return nil, err
	}
	if !f.RetentionSnapshot.IsZero() {
		if err := a.guardRetentionSnapshot(ctx, AuditReceiptInstanceTrail, f.RetentionSnapshot); err != nil {
			return nil, err
		}
	}
	if f.Newest && f.Order == AuditPageBySeq {
		return a.pageInstanceNewest(ctx, f, from, to)
	}
	if f.Order == AuditPageByCommit {
		return a.pageInstanceExport(ctx, f, from, to)
	}
	rows, err := a.q.PageInstanceAudit(ctx, sqlitegen.PageInstanceAuditParams{
		Seq:        f.AfterSeq,
		RecordedAt: audit.FormatTime(from), RecordedAt_2: audit.FormatTime(to),
		Limit: int64(f.Limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]AuditEvent, 0, len(rows))
	for _, r := range rows {
		ev, err := auditEventFromSQLiteInstance(r)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

func (a sqliteAudit) pageTenantExport(ctx context.Context, chain domain.Scope, level domain.Level, f AuditFilter, from, to time.Time) ([]AuditEvent, error) {
	var err error
	var rows []sqlitegen.AuditTenantEvent
	switch level {
	case domain.LevelOrg:
		rows, err = a.q.PageTenantAuditExportOrg(ctx, sqlitegen.PageTenantAuditExportOrgParams{
			ChainOrgID: string(chain.Org), AfterSeq: f.AfterSeq, AfterCommitSeq: int64(f.AfterCommitSeq),
			FromTime: audit.FormatTime(from), ToTime: audit.FormatTime(to), PageLimit: int64(f.Limit),
		})
	case domain.LevelProject:
		rows, err = a.q.PageTenantAuditExportProject(ctx, sqlitegen.PageTenantAuditExportProjectParams{
			ChainOrgID: string(chain.Org), ChainProjectID: sql.NullString{String: string(chain.Project), Valid: true},
			AfterSeq: f.AfterSeq, AfterCommitSeq: int64(f.AfterCommitSeq),
			FromTime: audit.FormatTime(from), ToTime: audit.FormatTime(to), PageLimit: int64(f.Limit),
		})
	case domain.LevelEnv:
		rows, err = a.q.PageTenantAuditExportEnv(ctx, sqlitegen.PageTenantAuditExportEnvParams{
			ChainOrgID: string(chain.Org), ChainProjectID: sql.NullString{String: string(chain.Project), Valid: true},
			ChainEnvID: sql.NullString{String: string(chain.Env), Valid: true},
			AfterSeq:   f.AfterSeq, AfterCommitSeq: int64(f.AfterCommitSeq),
			FromTime: audit.FormatTime(from), ToTime: audit.FormatTime(to), PageLimit: int64(f.Limit),
		})
	default:
		return nil, errors.New("store: tenant audit export page with an empty chain")
	}
	if err != nil {
		return nil, err
	}
	out := make([]AuditEvent, 0, len(rows))
	for _, row := range rows {
		event, err := auditEventFromSQLiteTenant(row)
		if err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, nil
}

func (a sqliteAudit) MaxTenantSeq(ctx context.Context, p authz.Proof) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreAuditTenantMaxSeq, a.tok)
	if err != nil {
		return 0, err
	}
	level, err := chain.Level()
	if err != nil {
		return 0, err
	}
	switch level {
	case domain.LevelOrg:
		return a.q.MaxTenantAuditOrg(ctx, string(chain.Org))
	case domain.LevelProject:
		return a.q.MaxTenantAuditProject(ctx, sqlitegen.MaxTenantAuditProjectParams{
			OrgID: string(chain.Org), ProjectID: sql.NullString{String: string(chain.Project), Valid: true},
		})
	case domain.LevelEnv:
		return a.q.MaxTenantAuditEnv(ctx, sqlitegen.MaxTenantAuditEnvParams{
			OrgID: string(chain.Org), ProjectID: sql.NullString{String: string(chain.Project), Valid: true},
			EnvID: sql.NullString{String: string(chain.Env), Valid: true},
		})
	default:
		return 0, errors.New("store: tenant audit ceiling with an empty chain")
	}
}

func (a sqliteAudit) MaxInstanceSeq(ctx context.Context, p authz.Proof) (int64, error) {
	if _, err := authz.Verify(p, authz.StoreAuditInstanceMaxSeq, a.tok); err != nil {
		return 0, err
	}
	return a.q.MaxInstanceAudit(ctx)
}

func (a sqliteAudit) pageInstanceExport(ctx context.Context, f AuditFilter, from, to time.Time) ([]AuditEvent, error) {
	rows, err := a.q.PageInstanceAuditExport(ctx, sqlitegen.PageInstanceAuditExportParams{
		AfterSeq:       f.AfterSeq,
		AfterCommitSeq: int64(f.AfterCommitSeq),
		FromTime:       audit.FormatTime(from),
		ToTime:         audit.FormatTime(to),
		PageLimit:      int64(f.Limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]AuditEvent, 0, len(rows))
	for _, row := range rows {
		event, err := auditEventFromSQLiteInstance(row)
		if err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, nil
}

// --- postgres ---

type pgAudit struct {
	inserts *pggen.Queries
	kindOf  auditrow.KindLookup
	q       *pggen.Queries
	tok     *authz.TxToken
	// planForValues precedes every paged read: see PostgresTransaction.planForValues.
	planForValues func(context.Context) error
}

func (r pgRepos) Audit() AuditRepo {
	q := pggen.New(r.db)
	a := pgAudit{q: q, inserts: q, kindOf: q.GetPrincipalKind, tok: r.tok,
		planForValues: func(context.Context) error { return nil }}
	if owner, ok := r.db.(interface{ planForValues(context.Context) error }); ok {
		a.planForValues = owner.planForValues
	}
	if owner, ok := r.db.(interface {
		auditPGInserts() (*pggen.Queries, auditrow.KindLookup)
	}); ok {
		// Only audit inserts bypass ordinary statement invalidation. They cannot
		// mutate principals; reads and all other repositories keep the owner path.
		a.inserts, a.kindOf = owner.auditPGInserts()
	}
	return a
}

func (a pgAudit) InsertTenant(ctx context.Context, p authz.Proof, events ...audit.Event) error {
	rows := make([]pggen.InsertTenantAuditEventParams, 0, len(events))
	for _, e := range events {
		row, err := tenantAuditRow(ctx, p, a.tok, a.kindOf, e, time.Time{})
		if err != nil {
			return err
		}
		rows = append(rows, auditrow.PGTenant(row))
	}
	return pgbatch.Exec(ctx, a.inserts.InsertTenantAuditEvent, rows)
}

func (a pgAudit) InsertInstance(ctx context.Context, p authz.Proof, e audit.Event) error {
	if _, err := authz.VerifyEvent(p, authz.StoreAuditInstanceInsert, a.tok, e.Type); err != nil {
		return err
	}
	var err error
	e.Actor, err = auditrow.ResolveActorClass(ctx, a.kindOf, e.Actor, authz.IsSystemProof(p))
	if err != nil {
		return err
	}
	row, err := audit.BuildRow(e, audit.TrailInstance, domain.Scope{}, time.Time{})
	if err != nil {
		return err
	}
	err = a.inserts.InsertInstanceAuditEvent(ctx, auditrow.PGInstance(row))
	if pgUniqueViolation(err) {
		return fmt.Errorf("%w: duplicate instance audit event", ErrConflict)
	}
	return err
}

func (a pgAudit) ClaimOfflineRecord(ctx context.Context, p authz.Proof, principalID, recordID string, at time.Time) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreAuditClaimOfflineRecord, a.tok); err != nil {
		return false, err
	}
	n, err := a.q.ClaimOfflineRecord(ctx, pggen.ClaimOfflineRecordParams{
		PrincipalID: principalID, RecordID: recordID,
		CreatedAt: pgtype.Timestamptz{Time: CanonTime(at), Valid: true},
	})
	return n == 1, err
}

func (a pgAudit) PageTenant(ctx context.Context, p authz.Proof, f AuditFilter) ([]AuditEvent, error) {
	chain, err := authz.Verify(p, authz.StoreAuditTenantPage, a.tok)
	if err != nil {
		return nil, err
	}
	from, to, err := f.bounds()
	if err != nil {
		return nil, err
	}
	level, err := chain.Level()
	if err != nil {
		return nil, err
	}
	if !f.RetentionSnapshot.IsZero() {
		if err := a.guardRetentionSnapshot(ctx, string(chain.Org), f.RetentionSnapshot); err != nil {
			return nil, err
		}
	}
	if err := a.planForValues(ctx); err != nil {
		return nil, err
	}
	if f.Newest && f.Order == AuditPageBySeq {
		return a.pageTenantNewest(ctx, chain, level, f, from, to)
	}
	if f.Order == AuditPageByCommit {
		return a.pageTenantExport(ctx, chain, level, f, from, to)
	}
	fromTz := pgtype.Timestamptz{Time: from, Valid: true}
	toTz := pgtype.Timestamptz{Time: to, Valid: true}
	var rows []pggen.AuditTenantEvent
	switch level {
	case domain.LevelOrg:
		rows, err = a.q.PageTenantAuditOrg(ctx, pggen.PageTenantAuditOrgParams{
			ChainOrgID: string(chain.Org), AfterSeq: f.AfterSeq,
			FromTime: fromTz, ToTime: toTz, PageLimit: int32(f.Limit),
		})
	case domain.LevelProject:
		rows, err = a.q.PageTenantAuditProject(ctx, pggen.PageTenantAuditProjectParams{
			ChainOrgID: string(chain.Org), ChainProjectID: pgtype.Text{String: string(chain.Project), Valid: true},
			AfterSeq: f.AfterSeq,
			FromTime: fromTz, ToTime: toTz, PageLimit: int32(f.Limit),
		})
	case domain.LevelEnv:
		rows, err = a.q.PageTenantAuditEnv(ctx, pggen.PageTenantAuditEnvParams{
			ChainOrgID: string(chain.Org), ChainProjectID: pgtype.Text{String: string(chain.Project), Valid: true},
			ChainEnvID: pgtype.Text{String: string(chain.Env), Valid: true},
			AfterSeq:   f.AfterSeq,
			FromTime:   fromTz, ToTime: toTz, PageLimit: int32(f.Limit),
		})
	default:
		return nil, errors.New("store: tenant audit page with an empty chain")
	}
	if err != nil {
		return nil, err
	}
	out := make([]AuditEvent, 0, len(rows))
	for _, r := range rows {
		ev, err := auditEventFromPGTenant(r)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

func (a pgAudit) PageInstance(ctx context.Context, p authz.Proof, f AuditFilter) ([]AuditEvent, error) {
	if _, err := authz.Verify(p, authz.StoreAuditInstancePage, a.tok); err != nil {
		return nil, err
	}
	from, to, err := f.bounds()
	if err != nil {
		return nil, err
	}
	if !f.RetentionSnapshot.IsZero() {
		if err := a.guardRetentionSnapshot(ctx, AuditReceiptInstanceTrail, f.RetentionSnapshot); err != nil {
			return nil, err
		}
	}
	if err := a.planForValues(ctx); err != nil {
		return nil, err
	}
	if f.Newest && f.Order == AuditPageBySeq {
		return a.pageInstanceNewest(ctx, f, from, to)
	}
	if f.Order == AuditPageByCommit {
		return a.pageInstanceExport(ctx, f, from, to)
	}
	rows, err := a.q.PageInstanceAudit(ctx, pggen.PageInstanceAuditParams{
		AfterSeq:  f.AfterSeq,
		FromTime:  pgtype.Timestamptz{Time: from, Valid: true},
		ToTime:    pgtype.Timestamptz{Time: to, Valid: true},
		PageLimit: int32(f.Limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]AuditEvent, 0, len(rows))
	for _, r := range rows {
		ev, err := auditEventFromPGInstance(r)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

func (a pgAudit) pageTenantExport(ctx context.Context, chain domain.Scope, level domain.Level, f AuditFilter, from, to time.Time) ([]AuditEvent, error) {
	var err error
	fromTz := pgtype.Timestamptz{Time: from, Valid: true}
	toTz := pgtype.Timestamptz{Time: to, Valid: true}
	commitCursor := pgtype.Int8{Int64: int64(f.AfterCommitSeq), Valid: true}
	var rows []pggen.AuditTenantEvent
	switch level {
	case domain.LevelOrg:
		rows, err = a.q.PageTenantAuditExportOrg(ctx, pggen.PageTenantAuditExportOrgParams{
			ChainOrgID: string(chain.Org), AfterSeq: f.AfterSeq, AfterCommitSeq: commitCursor,
			FromTime: fromTz, ToTime: toTz, PageLimit: int32(f.Limit),
		})
	case domain.LevelProject:
		rows, err = a.q.PageTenantAuditExportProject(ctx, pggen.PageTenantAuditExportProjectParams{
			ChainOrgID: string(chain.Org), ChainProjectID: pgtype.Text{String: string(chain.Project), Valid: true},
			AfterSeq: f.AfterSeq, AfterCommitSeq: commitCursor,
			FromTime: fromTz, ToTime: toTz, PageLimit: int32(f.Limit),
		})
	case domain.LevelEnv:
		rows, err = a.q.PageTenantAuditExportEnv(ctx, pggen.PageTenantAuditExportEnvParams{
			ChainOrgID: string(chain.Org), ChainProjectID: pgtype.Text{String: string(chain.Project), Valid: true},
			ChainEnvID: pgtype.Text{String: string(chain.Env), Valid: true},
			AfterSeq:   f.AfterSeq, AfterCommitSeq: commitCursor,
			FromTime: fromTz, ToTime: toTz, PageLimit: int32(f.Limit),
		})
	default:
		return nil, errors.New("store: tenant audit export page with an empty chain")
	}
	if err != nil {
		return nil, err
	}
	out := make([]AuditEvent, 0, len(rows))
	for _, row := range rows {
		event, err := auditEventFromPGTenant(row)
		if err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, nil
}

func (a pgAudit) MaxTenantSeq(ctx context.Context, p authz.Proof) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreAuditTenantMaxSeq, a.tok)
	if err != nil {
		return 0, err
	}
	level, err := chain.Level()
	if err != nil {
		return 0, err
	}
	switch level {
	case domain.LevelOrg:
		return a.q.MaxTenantAuditOrg(ctx, string(chain.Org))
	case domain.LevelProject:
		return a.q.MaxTenantAuditProject(ctx, pggen.MaxTenantAuditProjectParams{
			ChainOrgID: string(chain.Org), ChainProjectID: pgtype.Text{String: string(chain.Project), Valid: true},
		})
	case domain.LevelEnv:
		return a.q.MaxTenantAuditEnv(ctx, pggen.MaxTenantAuditEnvParams{
			ChainOrgID: string(chain.Org), ChainProjectID: pgtype.Text{String: string(chain.Project), Valid: true},
			ChainEnvID: pgtype.Text{String: string(chain.Env), Valid: true},
		})
	default:
		return 0, errors.New("store: tenant audit ceiling with an empty chain")
	}
}

func (a pgAudit) MaxInstanceSeq(ctx context.Context, p authz.Proof) (int64, error) {
	if _, err := authz.Verify(p, authz.StoreAuditInstanceMaxSeq, a.tok); err != nil {
		return 0, err
	}
	return a.q.MaxInstanceAudit(ctx)
}

func (a pgAudit) pageInstanceExport(ctx context.Context, f AuditFilter, from, to time.Time) ([]AuditEvent, error) {
	rows, err := a.q.PageInstanceAuditExport(ctx, pggen.PageInstanceAuditExportParams{
		AfterSeq:       f.AfterSeq,
		AfterCommitSeq: pgtype.Int8{Int64: int64(f.AfterCommitSeq), Valid: true},
		FromTime:       pgtype.Timestamptz{Time: from, Valid: true},
		ToTime:         pgtype.Timestamptz{Time: to, Valid: true},
		PageLimit:      int32(f.Limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]AuditEvent, 0, len(rows))
	for _, row := range rows {
		event, err := auditEventFromPGInstance(row)
		if err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, nil
}

func auditEventFromSQLiteTenant(r sqlitegen.AuditTenantEvent) (AuditEvent, error) {
	occurred, err := audit.ParseTime(r.OccurredAt)
	if err != nil {
		return AuditEvent{}, err
	}
	recorded, err := audit.ParseTime(r.RecordedAt)
	if err != nil {
		return AuditEvent{}, err
	}
	if r.OccurredAsserted != 0 && r.OccurredAsserted != 1 {
		return AuditEvent{}, fmt.Errorf("store: audit event %s: occurred_asserted = %d, not a boolean", r.ID, r.OccurredAsserted)
	}
	return AuditEvent{
		Event: audit.Event{
			ID: r.ID, Type: audit.EventType(r.Type), SchemaVersion: int(r.SchemaVersion),
			OccurredAt: occurred, OccurredAsserted: r.OccurredAsserted == 1,
			Actor: audit.Actor{
				ID: r.ActorID.String, Class: audit.ActorClass(r.ActorClass),
				CredentialID: r.ActorCredentialID.String,
			},
			AuthorityID:   r.AuthorityID.String,
			Object:        audit.Object{Type: r.ObjectType.String, ID: r.ObjectID.String},
			Outcome:       audit.Outcome(r.Outcome),
			CorrelationID: r.CorrelationID.String,
			SourceIP:      r.SourceIp.String, UserAgent: r.UserAgent.String,
			Origin: audit.Origin(r.Origin),
		},
		Seq: r.Seq, CommitSeq: AuditCommitSeq(r.Seq), RecordedAt: recorded, ScopeClass: r.ScopeClass,
		OrgID: r.OrgID, ProjectID: r.ProjectID.String, EnvID: r.EnvID.String,
		RawPayload: r.Payload,
	}, nil
}

func auditEventFromSQLiteInstance(r sqlitegen.AuditInstanceEvent) (AuditEvent, error) {
	occurred, err := audit.ParseTime(r.OccurredAt)
	if err != nil {
		return AuditEvent{}, err
	}
	recorded, err := audit.ParseTime(r.RecordedAt)
	if err != nil {
		return AuditEvent{}, err
	}
	if r.OccurredAsserted != 0 && r.OccurredAsserted != 1 {
		return AuditEvent{}, fmt.Errorf("store: audit event %s: occurred_asserted = %d, not a boolean", r.ID, r.OccurredAsserted)
	}
	return AuditEvent{
		Event: audit.Event{
			ID: r.ID, Type: audit.EventType(r.Type), SchemaVersion: int(r.SchemaVersion),
			OccurredAt: occurred, OccurredAsserted: r.OccurredAsserted == 1,
			Actor: audit.Actor{
				ID: r.ActorID.String, Class: audit.ActorClass(r.ActorClass),
				CredentialID: r.ActorCredentialID.String,
			},
			AuthorityID:   r.AuthorityID.String,
			Object:        audit.Object{Type: r.ObjectType.String, ID: r.ObjectID.String},
			Outcome:       audit.Outcome(r.Outcome),
			CorrelationID: r.CorrelationID.String,
			SourceIP:      r.SourceIp.String, UserAgent: r.UserAgent.String,
			Origin: audit.Origin(r.Origin),
		},
		Seq: r.Seq, CommitSeq: AuditCommitSeq(r.Seq), RecordedAt: recorded, ScopeClass: "instance", RawPayload: r.Payload,
	}, nil
}

func auditEventFromPGTenant(r pggen.AuditTenantEvent) (AuditEvent, error) {
	if !r.OccurredAt.Valid || !r.RecordedAt.Valid || !r.CommitSeq.Valid {
		return AuditEvent{}, fmt.Errorf("store: audit event %s: null timestamp or commit order", r.ID)
	}
	return AuditEvent{
		Event: audit.Event{
			ID: r.ID, Type: audit.EventType(r.Type), SchemaVersion: int(r.SchemaVersion),
			OccurredAt: r.OccurredAt.Time.UTC(), OccurredAsserted: r.OccurredAsserted,
			Actor: audit.Actor{
				ID: r.ActorID.String, Class: audit.ActorClass(r.ActorClass),
				CredentialID: r.ActorCredentialID.String,
			},
			AuthorityID:   r.AuthorityID.String,
			Object:        audit.Object{Type: r.ObjectType.String, ID: r.ObjectID.String},
			Outcome:       audit.Outcome(r.Outcome),
			CorrelationID: r.CorrelationID.String,
			SourceIP:      r.SourceIp.String, UserAgent: r.UserAgent.String,
			Origin: audit.Origin(r.Origin),
		},
		Seq: r.Seq, CommitSeq: AuditCommitSeq(r.CommitSeq.Int64), RecordedAt: r.RecordedAt.Time.UTC(), ScopeClass: r.ScopeClass,
		OrgID: r.OrgID, ProjectID: r.ProjectID.String, EnvID: r.EnvID.String,
		RawPayload: r.Payload,
	}, nil
}

func auditEventFromPGInstance(r pggen.AuditInstanceEvent) (AuditEvent, error) {
	if !r.OccurredAt.Valid || !r.RecordedAt.Valid || !r.CommitSeq.Valid {
		return AuditEvent{}, fmt.Errorf("store: audit event %s: null timestamp or commit order", r.ID)
	}
	return AuditEvent{
		Event: audit.Event{
			ID: r.ID, Type: audit.EventType(r.Type), SchemaVersion: int(r.SchemaVersion),
			OccurredAt: r.OccurredAt.Time.UTC(), OccurredAsserted: r.OccurredAsserted,
			Actor: audit.Actor{
				ID: r.ActorID.String, Class: audit.ActorClass(r.ActorClass),
				CredentialID: r.ActorCredentialID.String,
			},
			AuthorityID:   r.AuthorityID.String,
			Object:        audit.Object{Type: r.ObjectType.String, ID: r.ObjectID.String},
			Outcome:       audit.Outcome(r.Outcome),
			CorrelationID: r.CorrelationID.String,
			SourceIP:      r.SourceIp.String, UserAgent: r.UserAgent.String,
			Origin: audit.Origin(r.Origin),
		},
		Seq: r.Seq, CommitSeq: AuditCommitSeq(r.CommitSeq.Int64), RecordedAt: r.RecordedAt.Time.UTC(), ScopeClass: "instance", RawPayload: r.Payload,
	}, nil
}
