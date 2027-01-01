// Package authn is the authorization package's enumerated resolution surface
// (tenant-isolation ADR § bootstrap carve-out): authorize() cannot run under
// a proof, so the reads it needs to mint one — chain resolution and grant
// lookup — live here, and nowhere else may read chain tables with
// request-supplied identifiers. The import-boundary test allows exactly
// internal/authz and internal/store/tx (which constructs a Resolver per
// transaction) to import this package; its surface is part of the trusted
// set and is the highest-scrutiny diff target in the repo.
//
// Resolver is deliberately a concrete type, not an interface: were it an
// interface, any package could satisfy it structurally (no import needed)
// and hand authorize() a fabricated chain — a proof forgery the boundary
// test would never see. A concrete type can only be built from live
// transaction handles this package's constructors accept.
package authn

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// Resolver answers the two questions authorize() asks, inside the same
// transaction the eventual store calls run in.
type Resolver struct {
	historicalRecoveryBeforePrivacy          bool
	historicalRecoveryBeforeSelfConfig       bool
	historicalRecoveryBeforeAccess           bool
	historicalRecoveryBeforePKI              bool
	historicalRecoveryBeforeRules            bool
	historicalRecoveryBeforeEmailInvitations bool
	historicalRecoveryBeforeContainment      bool
	historicalRecoveryBeforeAllProjects      bool
	historicalRecoveryBeforeEnvNames         bool
	historicalRecoveryBeforeNetworks         bool
	historicalRecoveryBeforeBindingScope     bool
	selfConfigOrgID                          domain.OrgID
	sq                                       *sqlitegen.Queries
	pg                                       *pggen.Queries
	// The raw handles behind sq/pg, for the one catalog probe no sqlc query
	// can express (restoredPostLegacyTables).
	sqdb sqlitegen.DBTX
	pgdb pggen.DBTX
	// clock is the transaction's evaluation instant for time-bound grants
	// (#152). Zero means the wall clock at the moment of the lookup.
	clock time.Time
}

// SetClock fixes the instant time-bound grants are evaluated against for the
// rest of this transaction. The service layer sets it from its own clock at
// the top of every authorized operation, so an injected test clock and the
// production wall clock take the same path. Zero restores wall-clock evaluation
// at each lookup.
func (r *Resolver) SetClock(now time.Time) { r.clock = now.UTC() }

// evaluationTime returns the fixed UTC clock, or the current UTC time if unset.
func (r *Resolver) evaluationTime() time.Time {
	if r.clock.IsZero() {
		return time.Now().UTC()
	}
	return r.clock
}

// NewSQLite binds a Resolver to an open sqlite transaction (or, for
// read-only authorization, a read-pool connection's transaction).
func NewSQLite(db sqlitegen.DBTX) *Resolver {
	observer := queryObserver.Load()
	failure := mutationFailureObserver.Load()
	if observer != nil || failure != nil {
		db = observedSQLite{db: db, observer: observer, failure: failure}
	}
	return &Resolver{sq: sqlitegen.New(db), sqdb: db}
}

// NewPG binds a Resolver to an open postgres transaction.
func NewPG(db pggen.DBTX) *Resolver {
	observer := queryObserver.Load()
	failure := mutationFailureObserver.Load()
	if observer != nil || failure != nil {
		db = observedPG{db: db, observer: observer, failure: failure}
	}
	return &Resolver{pg: pggen.New(db), pgdb: db}
}

// The query-observer seam. It exists so the acceptance suite can count the
// queries a REAL SERVICE CALL issues — not only the ones a direct Authorize
// issues — without the isolation harness having to rebuild the transaction
// the service opens for itself.
//
// It lives on the resolution surface for two reasons. This is the package the
// generated queries may be imported into at all (the driver-handle allowlist),
// and on a REFUSED request the resolution surface is the entire query traffic:
// authorization runs before any store call, so a request that does not
// authorize issues nothing else. Counting here therefore counts the whole
// stack for exactly the legs the timing control is about.
//
// Nil in production: the wrapper is installed at Resolver construction, so an
// unset observer costs one atomic load per transaction, never per query.
//
// The callback receives the SQL TEXT, which sqlc prefixes with its own
// `-- name: <Query> :one` header — a stable query IDENTITY. A count alone
// cannot tell two different query SEQUENCES of equal length apart, and the
// cross-org oracle fixtures need exactly that distinction: an attach path and a
// create path that issue different lookups must not cancel out to the same
// number.
var queryObserver atomic.Pointer[func(string)]

// mutationFailureObserver is the failure-injection half of the acceptance
// seam. It runs before generated mutation statements and can return an error,
// letting both real engines prove that every aggregate step rolls back the
// surrounding transaction. Like queryObserver, it is nil in production and
// installed only when a Resolver is constructed for the owning test.
var mutationFailureObserver atomic.Pointer[func(string) error]

// SetQueryObserver installs a test-only per-query callback and returns a
// function that removes it. Not for production code; there is no call site
// outside tests, and the boundary test pins that.
func SetQueryObserver(f func(sql string)) func() {
	queryObserver.Store(&f)
	return func() { queryObserver.Store(nil) }
}

// SetMutationFailureObserver installs a test-only pre-mutation failure hook
// and returns a function that removes it. The hook receives sqlc's statement
// text, including its stable query-name header. Not for production code.
func SetMutationFailureObserver(f func(sql string) error) func() {
	mutationFailureObserver.Store(&f)
	return func() { mutationFailureObserver.Store(nil) }
}

type observedSQLite struct {
	db       sqlitegen.DBTX
	observer *func(string)
	failure  *func(string) error
}

func (o observedSQLite) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if o.observer != nil {
		(*o.observer)(q)
	}
	if o.failure != nil {
		if err := (*o.failure)(q); err != nil {
			return nil, err
		}
	}
	return o.db.ExecContext(ctx, q, args...)
}

func (o observedSQLite) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	return o.db.PrepareContext(ctx, q)
}

func (o observedSQLite) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	if o.observer != nil {
		(*o.observer)(q)
	}
	return o.db.QueryContext(ctx, q, args...)
}

func (o observedSQLite) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	if o.observer != nil {
		(*o.observer)(q)
	}
	return o.db.QueryRowContext(ctx, q, args...)
}

type observedPG struct {
	db       pggen.DBTX
	observer *func(string)
	failure  *func(string) error
}

// PreferIndexes keeps an observed transaction on the path production takes. The
// observer does not see it, because it is no query and often sends nothing.
func (o observedPG) PreferIndexes(ctx context.Context) error {
	tx, ok := o.db.(interface{ PreferIndexes(context.Context) error })
	if !ok {
		return nil
	}
	return tx.PreferIndexes(ctx)
}

func (o observedPG) Exec(ctx context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	if o.observer != nil {
		(*o.observer)(q)
	}
	if o.failure != nil {
		if err := (*o.failure)(q); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	return o.db.Exec(ctx, q, args...)
}

func (o observedPG) Query(ctx context.Context, q string, args ...any) (pgx.Rows, error) {
	if o.observer != nil {
		(*o.observer)(q)
	}
	return o.db.Query(ctx, q, args...)
}

func (o observedPG) QueryRow(ctx context.Context, q string, args ...any) pgx.Row {
	if o.observer != nil {
		(*o.observer)(q)
	}
	return o.db.QueryRow(ctx, q, args...)
}

func (o observedPG) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	for _, queued := range b.QueuedQueries {
		if o.observer != nil {
			(*o.observer)(queued.SQL)
		}
		if o.failure != nil {
			if err := (*o.failure)(queued.SQL); err != nil {
				return pgx.FailedBatchResults(b, err)
			}
		}
	}
	return o.db.SendBatch(ctx, b)
}

// ResolveChain resolves the addressed chain in a single query, one round
// trip, one code path regardless of which level is missing (tenant-isolation
// ADR: the query-count uniformity is the application-layer half of
// unauthorized ≡ nonexistent; engine-internal microtiming is the stated
// residual). Zero rows — whether the org, the project, or the environment is
// the missing link — return domain.ErrNotFound. The denormalized chain
// columns plus the composite ancestry FKs make the addressed row's own chain
// authoritative, so no per-level walk exists to diverge on.
func (r *Resolver) ResolveChain(ctx context.Context, scope domain.Scope) (domain.Scope, error) {
	level, err := scope.Level()
	if err != nil {
		return domain.Scope{}, err
	}
	switch level {
	case domain.LevelOrg:
		return r.resolveOrg(ctx, scope)
	case domain.LevelProject:
		return r.resolveProject(ctx, scope)
	case domain.LevelEnv:
		return r.resolveEnv(ctx, scope)
	default:
		return domain.Scope{}, errors.New("authn: cannot resolve an empty scope")
	}
}

func (r *Resolver) resolveOrg(ctx context.Context, s domain.Scope) (domain.Scope, error) {
	if r.sq != nil {
		id, err := r.sq.ResolveOrgChain(ctx, string(s.Org))
		if err != nil {
			return domain.Scope{}, notFoundOr(err)
		}
		return domain.Scope{Org: domain.OrgID(id)}, nil
	}
	id, err := r.pg.ResolveOrgChain(ctx, string(s.Org))
	if err != nil {
		return domain.Scope{}, notFoundOr(err)
	}
	return domain.Scope{Org: domain.OrgID(id)}, nil
}

func (r *Resolver) resolveProject(ctx context.Context, s domain.Scope) (domain.Scope, error) {
	if r.sq != nil {
		row, err := r.sq.ResolveProjectChain(ctx, sqlitegen.ResolveProjectChainParams{
			OrgID: string(s.Org), ID: string(s.Project),
		})
		if err != nil {
			return domain.Scope{}, notFoundOr(err)
		}
		return domain.Scope{Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ID)}, nil
	}
	row, err := r.pg.ResolveProjectChain(ctx, pggen.ResolveProjectChainParams{
		OrgID: string(s.Org), ID: string(s.Project),
	})
	if err != nil {
		return domain.Scope{}, notFoundOr(err)
	}
	return domain.Scope{Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ID)}, nil
}

func (r *Resolver) resolveEnv(ctx context.Context, s domain.Scope) (domain.Scope, error) {
	if r.sq != nil {
		row, err := r.sq.ResolveEnvChain(ctx, sqlitegen.ResolveEnvChainParams{
			OrgID: string(s.Org), ProjectID: string(s.Project), ID: string(s.Env),
		})
		if err != nil {
			return domain.Scope{}, notFoundOr(err)
		}
		return domain.Scope{
			Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ProjectID), Env: domain.EnvID(row.ID),
		}, nil
	}
	row, err := r.pg.ResolveEnvChain(ctx, pggen.ResolveEnvChainParams{
		OrgID: string(s.Org), ProjectID: string(s.Project), ID: string(s.Env),
	})
	if err != nil {
		return domain.Scope{}, notFoundOr(err)
	}
	return domain.Scope{
		Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ProjectID), Env: domain.EnvID(row.ID),
	}, nil
}

// Grants returns the principal's full grant set for formula evaluation. An
// unknown principal simply has no grants; indistinguishable from a revoked
// one, which is the contract. Current policy is read inside the operation's
// own transaction; there is no authorization cache (permission-model ADR).
// On schemas with temporary access, grants expiring at or before the evaluation
// clock are excluded. Query and stored-grant conversion errors are propagated.
func (r *Resolver) Grants(ctx context.Context, p domain.PrincipalID) ([]domain.Grant, error) {
	r.selfConfigOrgID = ""
	if r.historicalRecoveryBeforePrivacy {
		return r.recoveryGrantsBeforePrivacy(ctx, p)
	}
	if r.historicalRecoveryBeforeSelfConfig {
		return r.recoveryGrantsBeforeSelfConfig(ctx, p)
	}
	if r.historicalRecoveryBeforeAccess {
		return r.recoveryGrantsBeforeAccess(ctx, p)
	}
	if r.historicalRecoveryBeforeContainment {
		return r.recoveryGrantsBeforeContainment(ctx, p)
	}
	if r.sq != nil {
		rows, err := r.sq.ListGrantsForPrincipal(ctx, sqlitegen.ListGrantsForPrincipalParams{
			PrincipalID: string(p), Now: encodeTime(r.evaluationTime()),
		})
		if err != nil {
			return nil, err
		}
		out := make([]domain.Grant, 0, len(rows))
		for _, row := range rows {
			r.selfConfigOrgID = domain.OrgID(row.SelfConfigOrgID)
			g, err := grantFrom(row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String)
			if err != nil {
				return nil, err
			}
			out = append(out, g)
		}
		return out, nil
	}
	rows, err := r.pg.ListGrantsForPrincipal(ctx, pggen.ListGrantsForPrincipalParams{
		PrincipalID: string(p), Now: pgTimestamp(r.evaluationTime()),
	})
	if err != nil {
		return nil, err
	}
	out := make([]domain.Grant, 0, len(rows))
	for _, row := range rows {
		r.selfConfigOrgID = domain.OrgID(row.SelfConfigOrgID)
		g, err := grantFrom(row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// GrantsInOrg is Grants narrowed to the instance-scope grants and the grants
// in org (instance scope only when org is empty): the only ones that can cover
// a scope there. It marks the protected org exactly as Grants does.
func (r *Resolver) GrantsInOrg(ctx context.Context, p domain.PrincipalID, org domain.OrgID) ([]domain.Grant, error) {
	if r.historicalRecoveryBeforePrivacy || r.historicalRecoveryBeforeSelfConfig ||
		r.historicalRecoveryBeforeAccess || r.historicalRecoveryBeforeContainment {
		// Older recovery schemas have their own full reads, which decide alike.
		return r.Grants(ctx, p)
	}
	r.selfConfigOrgID = ""
	var out []domain.Grant
	add := func(capability, org, project, env, selfConfigOrg string) error {
		r.selfConfigOrgID = domain.OrgID(selfConfigOrg)
		if capability == "" {
			return nil // the marker row
		}
		g, err := grantFrom(capability, org, project, env)
		if err != nil {
			return err
		}
		out = append(out, g)
		return nil
	}
	if r.sq != nil {
		rows, err := r.sq.ListGrantsForPrincipalInOrg(ctx, sqlitegen.ListGrantsForPrincipalInOrgParams{
			PrincipalID: string(p), OrgID: nullString(string(org)), Now: encodeTime(r.evaluationTime()),
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if err := add(row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String, row.SelfConfigOrgID); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	rows, err := r.pg.ListGrantsForPrincipalInOrg(ctx, pggen.ListGrantsForPrincipalInOrgParams{
		PrincipalID: string(p), OrgID: pgText(string(org)), Now: pgTimestamp(r.evaluationTime()),
	})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if err := add(row.Capability, row.OrgID.String, row.ProjectID.String, row.EnvID.String, row.SelfConfigOrgID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// OrgIdentity is an organisation as a navigation destination: enough to name
// it and route to it, and nothing else. Metadata and the active flag are
// operator-set state, read through the proof-gated org repository.
type OrgIdentity struct {
	ID   domain.OrgID
	Name string
	// Chrome identity: hue, optional short mark and the content-hash version of
	// the uploaded image (nil when there is none). Never the image bytes.
	Hue          int
	Mark         *string
	ImageVersion *string
}

// OrgImage is an org's uploaded avatar bytes with the exact validated content
// type and its content-hash version.
type OrgImage struct {
	Bytes       []byte
	ContentType string
	Version     string
}

// OrgsForPrincipal projects the principal's own grant rows onto the set of
// organisations those grants name, at org scope or below.
//
// This is the navigation surface, and it deliberately is NOT an enumeration:
// it can only ever return organisations the caller already holds a grant in,
// which is why it needs no capability and authorizes nothing. Two consequences
// follow from the scope lattice and both are correct:
//
//   - a grant at project or environment depth still names its org, so the
//     developer who holds `read` on one environment sees the org that
//     environment lives in — without it the rail would be empty for exactly
//     the persona the permission-model ADR says drives the product;
//   - an INSTANCE-scoped grant names no org, so a principal holding only
//     instance capabilities gets an empty set. Instance scope inherits
//     downward, so expanding it here would silently reproduce the operator's
//     org enumeration — which is MFA-mandatory — on a surface that is not.
//
// The result is ordered by name so the rail is stable between loads. The
// authorizer's includeSelfConfig flag can only narrow the protected org's
// grant-based visibility; it never substitutes for its instance-config grant.
func (r *Resolver) OrgsForPrincipal(ctx context.Context, p domain.PrincipalID, includeSelfConfig bool) ([]OrgIdentity, error) {
	ids, err := r.visibleOrgIDs(ctx, p, includeSelfConfig)
	if err != nil {
		return nil, err
	}
	// ponytail: one read per org. A human belongs to a handful; if machine
	// principals ever need this, batch it with an IN-list query.
	out := make([]OrgIdentity, 0, len(ids))
	for _, id := range ids {
		row, err := r.orgIdentity(ctx, id)
		if errors.Is(err, domain.ErrNotFound) {
			// A grant whose org has been deleted names nothing to navigate to.
			// The grant row is #55's to reap; the rail simply does not show a
			// destination that is not there.
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b OrgIdentity) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

// visibleOrgIDs is the set OrgsForPrincipal projects, before the per-org
// identity reads: every org the principal's own grants and valid live rules
// name, minus the self-config org unless includeSelfConfig and an
// instance-config grant allow it. The image read shares it so the rail and the
// avatar bytes can never disagree about visibility.
func (r *Resolver) visibleOrgIDs(ctx context.Context, p domain.PrincipalID, includeSelfConfig bool) ([]domain.OrgID, error) {
	grants, err := r.Grants(ctx, p)
	if err != nil {
		return nil, err
	}
	instanceConfig := false
	for _, g := range grants {
		if includeSelfConfig && g.Capability == domain.CapInstanceConfig && g.Scope == (domain.Scope{}) {
			instanceConfig = true
		}
	}
	seen := map[domain.OrgID]bool{}
	ids := make([]domain.OrgID, 0, len(grants))
	for _, g := range grants {
		if g.Scope.Org == "" || seen[g.Scope.Org] || (!instanceConfig && g.Scope.Org == r.selfConfigOrgID) {
			continue
		}
		seen[g.Scope.Org] = true
		ids = append(ids, g.Scope.Org)
	}
	// Valid live human rules name their own organisations just as grants do.
	rules, err := r.Rules(ctx, p)
	if err != nil {
		return nil, err
	}
	for _, rule := range rules {
		if seen[rule.Org] || (!instanceConfig && rule.Org == r.selfConfigOrgID) {
			continue
		}
		seen[rule.Org] = true
		ids = append(ids, rule.Org)
	}
	return ids, nil
}

// OrgVisibleTo reports whether the org is in the principal's navigation
// projection, the same set listMyOrgs returns.
func (r *Resolver) OrgVisibleTo(ctx context.Context, p domain.PrincipalID, includeSelfConfig bool, org domain.OrgID) (bool, error) {
	ids, err := r.visibleOrgIDs(ctx, p, includeSelfConfig)
	if err != nil {
		return false, err
	}
	return slices.Contains(ids, org), nil
}

func (r *Resolver) orgIdentity(ctx context.Context, id domain.OrgID) (OrgIdentity, error) {
	if r.sq != nil {
		row, err := r.sq.GetOrgIdentity(ctx, string(id))
		if err != nil {
			return OrgIdentity{}, notFoundOr(err)
		}
		return OrgIdentity{
			ID: domain.OrgID(row.ID), Name: row.Name, Hue: int(row.IdentityHue),
			Mark: nullText(row.IdentityMark), ImageVersion: nullText(row.IdentityImageVersion),
		}, nil
	}
	row, err := r.pg.GetOrgIdentity(ctx, string(id))
	if err != nil {
		return OrgIdentity{}, notFoundOr(err)
	}
	return OrgIdentity{
		ID: domain.OrgID(row.ID), Name: row.Name, Hue: int(row.IdentityHue),
		Mark: pgNullText(row.IdentityMark), ImageVersion: pgNullText(row.IdentityImageVersion),
	}, nil
}

// OrgImage reads an org's uploaded avatar; the caller has already proven
// visibility. domain.ErrNotFound when the org has no image.
func (r *Resolver) OrgImage(ctx context.Context, id domain.OrgID) (OrgImage, error) {
	var data []byte
	var contentType, version *string
	if r.sq != nil {
		row, err := r.sq.GetOrgIdentityImage(ctx, string(id))
		if err != nil {
			return OrgImage{}, notFoundOr(err)
		}
		data, contentType, version = row.IdentityImage, nullText(row.IdentityImageType), nullText(row.IdentityImageVersion)
	} else {
		row, err := r.pg.GetOrgIdentityImage(ctx, string(id))
		if err != nil {
			return OrgImage{}, notFoundOr(err)
		}
		data, contentType, version = row.IdentityImage, pgNullText(row.IdentityImageType), pgNullText(row.IdentityImageVersion)
	}
	if len(data) == 0 || contentType == nil || version == nil {
		return OrgImage{}, domain.ErrNotFound
	}
	return OrgImage{Bytes: data, ContentType: *contentType, Version: *version}, nil
}

func nullText(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func pgNullText(v pgtype.Text) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

// grantFrom parses a grant row, re-validating the no-gaps chain rule the
// CHECK constraint already enforces — parse, don't trust.
func grantFrom(capability, org, project, env string) (domain.Grant, error) {
	g := domain.Grant{
		Capability: domain.Capability(capability),
		Scope: domain.Scope{
			Org: domain.OrgID(org), Project: domain.ProjectID(project), Env: domain.EnvID(env),
		},
	}
	if _, err := g.Scope.Level(); err != nil {
		return domain.Grant{}, fmt.Errorf("authn: grant row for capability %q: %w", capability, err)
	}
	return g, nil
}

func notFoundOr(err error) error {
	if isNoRows(err) {
		return domain.ErrNotFound
	}
	return err
}
