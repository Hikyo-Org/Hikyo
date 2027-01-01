package store

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	sqlite "modernc.org/sqlite"
	sqlitelib "modernc.org/sqlite/lib"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// This file is the store's binding layer: every repository method verifies
// the proof at the boundary (authz.Verify — nil, foreign-transaction,
// ended-transaction and operation-mismatched proofs die here, before any
// query), and binds the chain parameters of every statement exclusively
// from the verified proof's resolved chain. Caller arguments cannot reach a
// chain predicate or a chain column of an insert: the caller-facing
// signatures expose no chain parameters at all, and the conformance suite
// asserts this file is where every chain parameter comes from.

// SQLiteTxRepos and PGTxRepos bind repositories to an open transaction and
// its identity token; they exist for internal/store/tx, which owns the
// transactional boundary.
func SQLiteTxRepos(tx sqlitegen.DBTX, tok *authz.TxToken) Repos { return sqliteRepos{db: tx, tok: tok} }
func PGTxRepos(tx pggen.DBTX, tok *authz.TxToken) Repos {
	return pgRepos{db: proofScoped(tx, tok), tok: tok}
}

// SQLiteTxReadRepos and PGTxReadRepos narrow to the read side for read
// transactions, so the compiler — not convention — keeps writes off the
// read pool.
func SQLiteTxReadRepos(tx sqlitegen.DBTX, tok *authz.TxToken) ReadRepos {
	return sqliteReadRepos{sqliteRepos{db: tx, tok: tok}}
}
func PGTxReadRepos(tx pggen.DBTX, tok *authz.TxToken) ReadRepos {
	return pgReadRepos{pgRepos{db: proofScoped(tx, tok), tok: tok}}
}

type sqliteReadRepos struct{ r sqliteRepos }

func (s sqliteReadRepos) SCIM() SCIMMembershipReader      { return s.r.SCIM() }
func (s sqliteReadRepos) Orgs() OrgReader                 { return s.r.Orgs() }
func (s sqliteReadRepos) Keys() KeyReader                 { return s.r.Keys() }
func (s sqliteReadRepos) Catalogue() CatalogueReader      { return s.r.Catalogue() }
func (s sqliteReadRepos) Values() ValueReader             { return s.r.Values() }
func (s sqliteReadRepos) Pending() PendingReader          { return s.r.Pending() }
func (s sqliteReadRepos) Snapshots() SnapshotReader       { return s.r.Snapshots() }
func (s sqliteReadRepos) Pins() RevisionPinReader         { return s.r.Pins() }
func (s sqliteReadRepos) Retention() RetentionReader      { return s.r.Retention() }
func (s sqliteReadRepos) BackupState() BackupStateReader  { return s.r.BackupState() }
func (s sqliteReadRepos) Projects() ProjectReader         { return s.r.Projects() }
func (s sqliteReadRepos) Environments() EnvironmentReader { return s.r.Environments() }
func (s sqliteReadRepos) Folders() FolderReader           { return s.r.Folders() }
func (s sqliteReadRepos) Audit() AuditReader              { return s.r.Audit() }
func (s sqliteReadRepos) Remotes() RemoteReader           { return s.r.Remotes() }
func (s sqliteReadRepos) Adapters() AdapterReader         { return s.r.Adapters() }
func (s sqliteReadRepos) Dynamic() DynamicReader          { return s.r.Dynamic() }
func (s sqliteReadRepos) Rotations() RotationReader       { return s.r.Rotations() }
func (s sqliteReadRepos) SSH() SSHReader                  { return s.r.SSH() }
func (s sqliteReadRepos) Definitions() DefinitionsReader  { return s.r.Definitions() }

type pgReadRepos struct{ r pgRepos }

func (p pgReadRepos) SCIM() SCIMMembershipReader      { return p.r.SCIM() }
func (p pgReadRepos) Orgs() OrgReader                 { return p.r.Orgs() }
func (p pgReadRepos) Keys() KeyReader                 { return p.r.Keys() }
func (p pgReadRepos) Catalogue() CatalogueReader      { return p.r.Catalogue() }
func (p pgReadRepos) Values() ValueReader             { return p.r.Values() }
func (p pgReadRepos) Pending() PendingReader          { return p.r.Pending() }
func (p pgReadRepos) Snapshots() SnapshotReader       { return p.r.Snapshots() }
func (p pgReadRepos) Pins() RevisionPinReader         { return p.r.Pins() }
func (p pgReadRepos) Retention() RetentionReader      { return p.r.Retention() }
func (p pgReadRepos) BackupState() BackupStateReader  { return p.r.BackupState() }
func (p pgReadRepos) Projects() ProjectReader         { return p.r.Projects() }
func (p pgReadRepos) Environments() EnvironmentReader { return p.r.Environments() }
func (p pgReadRepos) Folders() FolderReader           { return p.r.Folders() }
func (p pgReadRepos) Audit() AuditReader              { return p.r.Audit() }
func (p pgReadRepos) Remotes() RemoteReader           { return p.r.Remotes() }
func (p pgReadRepos) Adapters() AdapterReader         { return p.r.Adapters() }
func (p pgReadRepos) Dynamic() DynamicReader          { return p.r.Dynamic() }
func (p pgReadRepos) Rotations() RotationReader       { return p.r.Rotations() }
func (p pgReadRepos) SSH() SSHReader                  { return p.r.SSH() }
func (p pgReadRepos) Definitions() DefinitionsReader  { return p.r.Definitions() }

// CanonTime fixes the canonical cross-engine timestamp semantics: UTC,
// microsecond precision (postgres timestamptz cannot hold more; sqlite text
// stores the same so both engines round-trip identically). Callers producing
// timestamps use it too, so the rule lives in exactly one place.
func CanonTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

const timeFormat = time.RFC3339Nano

// fixedStampLayout is the fixed-width microsecond UTC form. SQLite compares
// scheduling and lease timestamps lexically, so every column a query ORDERs or
// range-filters on MUST be written this width: a bare RFC3339Nano value with a
// short or absent fraction ('...05Z') sorts after a fully padded one and breaks
// the ordering. Migration 00034 repaired the rows written before this codec was
// enforced; fixedStamp keeps them consistent going forward.
//
// WRITE fixed-width, PARSE with RFC3339Nano: time.Parse(RFC3339Nano) accepts
// both this fixed form and any variable-width fraction, so parseStamp reads
// old and new rows alike.
const fixedStampLayout = "2006-01-02T15:04:05.000000Z"

func fixedStamp(t time.Time) string { return CanonTime(t).Format(fixedStampLayout) }

func parseStamp(s string) (time.Time, error) { return time.Parse(timeFormat, s) }

func validMetadata(m jsontext.Value) error {
	if !m.IsValid() {
		return errors.New("store: org metadata is not valid JSON")
	}
	return nil
}

func parseTime(kind, id, raw string) (time.Time, error) {
	t, err := time.Parse(timeFormat, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: %s %s created_at %q: %w", kind, id, raw, err)
	}
	return t.UTC(), nil
}

func retentionPolicy(kind, id, mode string, ageSeconds, revisions int64) (RetentionPolicy, error) {
	if ageSeconds <= 0 || revisions <= 0 {
		return RetentionPolicy{}, fmt.Errorf("store: %s %s: invalid retention bounds", kind, id)
	}
	policy := RetentionPolicy{
		MaxAge: time.Duration(ageSeconds) * time.Second, LastRevisions: revisions,
	}
	switch mode {
	case "keep-if-either":
		return policy, nil
	case "unlimited":
		policy.Unlimited = true
		return policy, nil
	default:
		return RetentionPolicy{}, fmt.Errorf("store: %s %s: unknown retention mode %q", kind, id, mode)
	}
}

// constraint maps an engine's integrity-constraint failure onto ErrConflict,
// in exactly one place per engine.
//
// The classes this surface can hit are a duplicate name among live siblings and
// a parent still referenced by children (v1 deletes never cascade). Both are
// the same answer to the caller — "the current state refuses this" — and the
// fixed-message-per-code rule means the response could not distinguish them
// anyway.
//
// Detection is by TYPED extended code on both engines, never by matching the
// driver's message text: a message is a locale- and version-dependent string,
// and a caller-visible outcome that hinges on one is a silent behaviour change
// waiting for a dependency bump. The named set is also deliberately narrow —
// NOT NULL is absent from it, because a NULL reaching a NOT NULL column is a
// defect in this package, not a state the caller can fix, and mapping it to
// 409 is how a storage bug becomes a conflict nobody investigates.
func constraint(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505", "23503", "23514": // unique_violation, foreign_key_violation, check_violation
			return fmt.Errorf("%w: %s", ErrConflict, pgErr.ConstraintName)
		}
		return err
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() {
		case sqlitelib.SQLITE_CONSTRAINT_UNIQUE,
			sqlitelib.SQLITE_CONSTRAINT_PRIMARYKEY,
			sqlitelib.SQLITE_CONSTRAINT_FOREIGNKEY,
			sqlitelib.SQLITE_CONSTRAINT_CHECK:
			return fmt.Errorf("%w: sqlite constraint %d", ErrConflict, se.Code())
		}
	}
	return err
}

// affected turns an :execrows result into the canonical outcome: zero rows
// touched on a chain-addressed mutation means the row is not there or not
// reachable, which are the same answer by design.
func affected(n int64, err error) error {
	if err != nil {
		return constraint(err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- sqlite ---

type sqliteRepos struct {
	db  sqlitegen.DBTX
	tok *authz.TxToken
}

func (r sqliteRepos) SCIM() SCIMRepo { return scimRepo{sq: sqlitegen.New(r.db), tok: r.tok} }

func (r sqliteRepos) Orgs() OrgRepo { return sqliteOrgs{q: sqlitegen.New(r.db), tok: r.tok} }
func (r sqliteRepos) Projects() ProjectRepo {
	return sqliteProjects{q: sqlitegen.New(r.db), tok: r.tok}
}
func (r sqliteRepos) Environments() EnvironmentRepo {
	return sqliteEnvs{q: sqlitegen.New(r.db), tok: r.tok}
}
func (r sqliteRepos) Folders() FolderRepo {
	return sqliteFolders{q: sqlitegen.New(r.db), tok: r.tok}
}
func (r sqliteRepos) Catalogue() CatalogueRepo {
	return sqliteCatalogue{q: sqlitegen.New(r.db), tok: r.tok}
}

func (r sqliteRepos) Values() ValueRepo {
	return sqliteValues{q: sqlitegen.New(r.db), tok: r.tok}
}

func (r sqliteRepos) Definitions() DefinitionsRepo {
	return sqliteDefinitions{q: sqlitegen.New(r.db), tok: r.tok}
}

func (r sqliteRepos) Pending() PendingRepo {
	return sqlitePending{q: sqlitegen.New(r.db), tok: r.tok}
}

func (r sqliteRepos) Snapshots() SnapshotRepo {
	return sqliteSnapshots{q: sqlitegen.New(r.db), tok: r.tok}
}

func (r sqliteRepos) Pins() RevisionPinRepo {
	return sqlitePins{q: sqlitegen.New(r.db), tok: r.tok}
}

func (r sqliteRepos) Retention() RetentionRepo {
	return sqliteRetention{q: sqlitegen.New(r.db), tok: r.tok}
}

func (r sqliteRepos) BackupState() BackupStateRepo {
	return sqliteBackupState{q: sqlitegen.New(r.db), tok: r.tok}
}

type sqliteOrgs struct {
	q   *sqlitegen.Queries
	tok *authz.TxToken
}

func (o sqliteOrgs) Create(ctx context.Context, p authz.Proof, org Org) error {
	if _, err := authz.Verify(p, authz.StoreOrgsCreate, o.tok); err != nil {
		return err
	}
	if err := validMetadata(org.Metadata); err != nil {
		return err
	}
	active := boolInt(org.Active)
	return constraint(o.q.CreateOrg(ctx, sqlitegen.CreateOrgParams{
		ID:        org.ID,
		Name:      org.Name,
		Active:    active,
		Metadata:  string(org.Metadata),
		CreatedAt: CanonTime(org.CreatedAt).Format(timeFormat),
		Origin:    orgOrigin(org.Origin),
		RegistrationPolicyID: sql.NullString{
			String: org.RegistrationPolicyID, Valid: org.RegistrationPolicyID != "",
		},
	}))
}

func (o sqliteOrgs) Get(ctx context.Context, p authz.Proof) (Org, error) {
	chain, err := authz.Verify(p, authz.StoreOrgsGet, o.tok)
	if err != nil {
		return Org{}, err
	}
	row, err := o.q.GetOrg(ctx, string(chain.Org))
	if errors.Is(err, sql.ErrNoRows) {
		return Org{}, ErrNotFound
	}
	if err != nil {
		return Org{}, err
	}
	return orgFromSQLite(row)
}

func (o sqliteOrgs) Lock(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreOrgsLock, o.tok)
	if err != nil {
		return err
	}
	_, err = o.q.LockOrg(ctx, string(chain.Org))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (o sqliteOrgs) List(ctx context.Context, p authz.Proof) ([]Org, error) {
	if _, err := authz.Verify(p, authz.StoreOrgsList, o.tok); err != nil {
		return nil, err
	}
	rows, err := o.q.ListOrgs(ctx, boolInt(authz.IncludesSelfConfig(p)))
	if err != nil {
		return nil, err
	}
	out := make([]Org, 0, len(rows))
	for _, row := range rows {
		org, err := orgFromSQLite(sqlitegen.GetOrgRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, org)
	}
	return out, nil
}

func (o sqliteOrgs) ListIDs(ctx context.Context, p authz.Proof) ([]domain.OrgID, error) {
	if _, err := authz.Verify(p, authz.StoreOrgsListIDs, o.tok); err != nil {
		return nil, err
	}
	ids, err := o.q.ListOrgIDs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.OrgID, 0, len(ids))
	for _, id := range ids {
		out = append(out, domain.OrgID(id))
	}
	return out, nil
}

func (o sqliteOrgs) Count(ctx context.Context, p authz.Proof) (int64, error) {
	if _, err := authz.Verify(p, authz.StoreOrgsCount, o.tok); err != nil {
		return 0, err
	}
	return o.q.CountOrgs(ctx, boolInt(authz.IncludesSelfConfig(p)))
}

func (o sqliteOrgs) Rename(ctx context.Context, p authz.Proof, name string) error {
	chain, err := authz.Verify(p, authz.StoreOrgsRename, o.tok)
	if err != nil {
		return err
	}
	return affected(o.q.RenameOrg(ctx, sqlitegen.RenameOrgParams{
		Name: name,
		ID:   string(chain.Org),
	}))
}

func (o sqliteOrgs) SetIdentity(ctx context.Context, p authz.Proof, hue int, mark *string) error {
	chain, err := authz.Verify(p, authz.StoreOrgsSetIdentity, o.tok)
	if err != nil {
		return err
	}
	return affected(o.q.SetOrgIdentity(ctx, sqlitegen.SetOrgIdentityParams{
		IdentityHue: int64(hue), IdentityMark: idNullSQL(mark), ID: string(chain.Org),
	}))
}

func (o sqliteOrgs) SetIdentityImage(ctx context.Context, p authz.Proof, img *ChromeImage) error {
	chain, err := authz.Verify(p, authz.StoreOrgsSetIdentityImage, o.tok)
	if err != nil {
		return err
	}
	params := sqlitegen.SetOrgIdentityImageParams{ID: string(chain.Org)}
	if img != nil {
		params.IdentityImage = img.Bytes
		params.IdentityImageType = sql.NullString{String: img.ContentType, Valid: true}
		params.IdentityImageVersion = sql.NullString{String: img.Version, Valid: true}
	}
	return affected(o.q.SetOrgIdentityImage(ctx, params))
}

func (o sqliteOrgs) SetRetention(ctx context.Context, p authz.Proof, policy RetentionPolicy) error {
	chain, err := authz.Verify(p, authz.StoreOrgsSetRetention, o.tok)
	if err != nil {
		return err
	}
	mode := "keep-if-either"
	if policy.Unlimited {
		mode = "unlimited"
	}
	return affected(o.q.SetOrgRetention(ctx, sqlitegen.SetOrgRetentionParams{
		RetentionMode: mode, RetentionAgeSeconds: int64(policy.MaxAge / time.Second),
		RetentionRevisionCount: policy.LastRevisions, ID: string(chain.Org),
	}))
}

func (o sqliteOrgs) Delete(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreOrgsDelete, o.tok)
	if err != nil {
		return err
	}
	return affected(o.q.DeleteOrg(ctx, string(chain.Org)))
}

// orgFromSQLite converts a queried organization into the shared store model.
func orgFromSQLite(row sqlitegen.GetOrgRow) (Org, error) {
	created, err := parseTime("org", row.ID, row.CreatedAt)
	if err != nil {
		return Org{}, err
	}
	// The CHECK constraint enforces 0/1 at write time; parse-don't-cast on
	// the way out too rather than coercing unknown integers to true.
	if row.Active != 0 && row.Active != 1 {
		return Org{}, fmt.Errorf("store: org %s: active = %d, not a boolean", row.ID, row.Active)
	}
	metadata := jsontext.Value(row.Metadata)
	if err := validMetadata(metadata); err != nil {
		return Org{}, fmt.Errorf("store: org %s: %w", row.ID, err)
	}
	retention, err := retentionPolicy("org", row.ID, row.RetentionMode, row.RetentionAgeSeconds, row.RetentionRevisionCount)
	if err != nil {
		return Org{}, err
	}
	return Org{
		ID:        row.ID,
		Name:      row.Name,
		Active:    row.Active == 1,
		Metadata:  metadata,
		CreatedAt: created,
		Retention: retention,
		Origin:    row.Origin, RegistrationPolicyID: row.RegistrationPolicyID.String,
		Identity: ChromeIdentity{
			Hue: int(row.IdentityHue), Mark: idString(row.IdentityMark), ImageVersion: idString(row.IdentityImageVersion),
		},
	}, nil
}

type sqliteProjects struct {
	q   *sqlitegen.Queries
	tok *authz.TxToken
}

func (r sqliteProjects) Create(ctx context.Context, p authz.Proof, proj NewProject) error {
	chain, err := authz.Verify(p, authz.StoreProjectsCreate, r.tok)
	if err != nil {
		return err
	}
	if err := constraint(r.q.CreateProject(ctx, sqlitegen.CreateProjectParams{
		ID:        proj.ID,
		OrgID:     string(chain.Org),
		Name:      proj.Name,
		CreatedAt: CanonTime(proj.CreatedAt).Format(timeFormat),
	})); err != nil {
		return err
	}
	// The project's key-catalogue revision row is born with the project (#49).
	// It rides inside this method, not beside it, so there is no window in
	// which a project exists without the revision every later schema change
	// advances — and no second store operation to authorize for a row nobody
	// addresses independently.
	return constraint(r.q.InsertProjectSchemaRevision(ctx, sqlitegen.InsertProjectSchemaRevisionParams{
		OrgID:     string(chain.Org),
		ProjectID: proj.ID, // the row being created, like ID above
	}))
}

func (r sqliteProjects) Get(ctx context.Context, p authz.Proof) (Project, error) {
	chain, err := authz.Verify(p, authz.StoreProjectsGet, r.tok)
	if err != nil {
		return Project{}, err
	}
	row, err := r.q.GetProject(ctx, sqlitegen.GetProjectParams{
		OrgID: string(chain.Org),
		ID:    string(chain.Project),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	if err != nil {
		return Project{}, err
	}
	return projectFromSQLite(row)
}

func (r sqliteProjects) List(ctx context.Context, p authz.Proof) ([]Project, error) {
	chain, err := authz.Verify(p, authz.StoreProjectsList, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListProjects(ctx, string(chain.Org))
	if err != nil {
		return nil, err
	}
	out := make([]Project, 0, len(rows))
	for _, row := range rows {
		proj, err := projectFromSQLite(sqlitegen.GetProjectRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, proj)
	}
	return out, nil
}

func (r sqliteProjects) ListIDs(ctx context.Context, p authz.Proof) ([]string, error) {
	chain, err := authz.Verify(p, authz.StoreProjectsListIDs, r.tok)
	if err != nil {
		return nil, err
	}
	return r.q.ListProjectIDs(ctx, string(chain.Org))
}

func (r sqliteProjects) ListAll(ctx context.Context, p authz.Proof) ([]ProjectName, error) {
	// No chain: the proof is instance-scope and addresses no tenant, which is
	// why the statement carries no conjunct and is annotated instance-scoped.
	if _, err := authz.Verify(p, authz.StoreProjectsListAll, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProjectName, 0, len(rows))
	for _, row := range rows {
		out = append(out, ProjectName{OrgID: row.OrgID, Name: row.Name})
	}
	return out, nil
}

func (r sqliteProjects) Lock(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreProjectsLock, r.tok)
	if err != nil {
		return err
	}
	_, err = r.q.LockProject(ctx, sqlitegen.LockProjectParams{
		OrgID: string(chain.Org),
		ID:    string(chain.Project),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (r sqliteProjects) Rename(ctx context.Context, p authz.Proof, name string) error {
	chain, err := authz.Verify(p, authz.StoreProjectsRename, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.RenameProject(ctx, sqlitegen.RenameProjectParams{
		Name:  name,
		OrgID: string(chain.Org),
		ID:    string(chain.Project),
	}))
}

func (r sqliteProjects) SetIdentity(ctx context.Context, p authz.Proof, hue int, mark *string) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetIdentity, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.SetProjectIdentity(ctx, sqlitegen.SetProjectIdentityParams{
		IdentityHue: int64(hue), IdentityMark: idNullSQL(mark), OrgID: string(chain.Org), ID: string(chain.Project),
	}))
}

func (r sqliteProjects) SetIdentityImage(ctx context.Context, p authz.Proof, img *ChromeImage) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetIdentityImage, r.tok)
	if err != nil {
		return err
	}
	params := sqlitegen.SetProjectIdentityImageParams{OrgID: string(chain.Org), ID: string(chain.Project)}
	if img != nil {
		params.IdentityImage = img.Bytes
		params.IdentityImageType = sql.NullString{String: img.ContentType, Valid: true}
		params.IdentityImageVersion = sql.NullString{String: img.Version, Valid: true}
	}
	return affected(r.q.SetProjectIdentityImage(ctx, params))
}

func (r sqliteProjects) GetIdentityImage(ctx context.Context, p authz.Proof) (ChromeImage, error) {
	chain, err := authz.Verify(p, authz.StoreProjectsGetIdentityImage, r.tok)
	if err != nil {
		return ChromeImage{}, err
	}
	row, err := r.q.GetProjectIdentityImage(ctx, sqlitegen.GetProjectIdentityImageParams{OrgID: string(chain.Org), ID: string(chain.Project)})
	if errors.Is(err, sql.ErrNoRows) {
		return ChromeImage{}, ErrNotFound
	}
	if err != nil {
		return ChromeImage{}, err
	}
	return chromeImage(row.IdentityImage, idString(row.IdentityImageType), idString(row.IdentityImageVersion))
}

func (r sqliteProjects) SetRetention(ctx context.Context, p authz.Proof, policy *RetentionPolicy) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetRetention, r.tok)
	if err != nil {
		return err
	}
	params := sqlitegen.SetProjectRetentionParams{
		OrgID: string(chain.Org), ID: string(chain.Project),
	}
	if policy != nil {
		params.RetentionAgeSeconds = sql.NullInt64{Int64: int64(policy.MaxAge / time.Second), Valid: true}
		params.RetentionRevisionCount = sql.NullInt64{Int64: policy.LastRevisions, Valid: true}
	}
	return affected(r.q.SetProjectRetention(ctx, params))
}

func (r sqliteProjects) SetDefinitionsSource(ctx context.Context, p authz.Proof, source string) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetDefinitionsSource, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.SetProjectDefinitionsSource(ctx, sqlitegen.SetProjectDefinitionsSourceParams{
		DefinitionsSource: source,
		OrgID:             string(chain.Org),
		ID:                string(chain.Project),
	}))
}

func (r sqliteProjects) Delete(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreProjectsDelete, r.tok)
	if err != nil {
		return err
	}
	// The key-catalogue revision row dies with the project, inside the same
	// store operation that created it (#49). It is the project's own counter,
	// not content: a project holding keys or groups is refused by THEIR foreign
	// keys, which is the non-empty-parent refusal, and this row must not add a
	// second refusal for an empty one.
	// Plans are immutable while their project exists. Explicit project deletion
	// removes its plan ledger atomically; audit history remains independent.
	if err := constraint(r.q.DeleteProjectDefinitionsPlans(ctx, sqlitegen.DeleteProjectDefinitionsPlansParams{
		OrgID: string(chain.Org), ProjectID: string(chain.Project),
	})); err != nil {
		return err
	}
	if err := constraint(r.q.DeleteProjectSchemaRevision(ctx, sqlitegen.DeleteProjectSchemaRevisionParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
	})); err != nil {
		return err
	}
	return affected(r.q.DeleteProject(ctx, sqlitegen.DeleteProjectParams{
		OrgID: string(chain.Org),
		ID:    string(chain.Project),
	}))
}

func (r sqliteProjects) SetMachineReveal(ctx context.Context, p authz.Proof, enabled bool) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetMachineReveal, r.tok)
	if err != nil {
		return err
	}
	flag := boolInt(enabled)
	return affected(r.q.SetProjectMachineReveal(ctx, sqlitegen.SetProjectMachineRevealParams{
		MachineReveal: flag,
		OrgID:         string(chain.Org),
		ID:            string(chain.Project),
	}))
}

func projectFromSQLite(row sqlitegen.GetProjectRow) (Project, error) {
	created, err := parseTime("project", row.ID, row.CreatedAt)
	if err != nil {
		return Project{}, err
	}
	project := Project{ID: row.ID, OrgID: row.OrgID, Name: row.Name, CreatedAt: created, DefinitionsSource: row.DefinitionsSource, MachineReveal: row.MachineReveal == 1,
		Identity: ChromeIdentity{Hue: int(row.IdentityHue), Mark: idString(row.IdentityMark), ImageVersion: idString(row.IdentityImageVersion)}}
	if row.RetentionAgeSeconds.Valid != row.RetentionRevisionCount.Valid {
		return Project{}, fmt.Errorf("store: project %s: partial retention override", row.ID)
	}
	if row.RetentionAgeSeconds.Valid {
		if row.RetentionAgeSeconds.Int64 <= 0 || row.RetentionRevisionCount.Int64 <= 0 {
			return Project{}, fmt.Errorf("store: project %s: invalid retention bounds", row.ID)
		}
		project.RetentionOverride = &RetentionPolicy{
			MaxAge:        time.Duration(row.RetentionAgeSeconds.Int64) * time.Second,
			LastRevisions: row.RetentionRevisionCount.Int64,
		}
	}
	return project, nil
}

type sqliteEnvs struct {
	q   *sqlitegen.Queries
	tok *authz.TxToken
}

func (r sqliteEnvs) Create(ctx context.Context, p authz.Proof, env NewEnvironment) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsCreate, r.tok)
	if err != nil {
		return err
	}
	return constraint(r.q.CreateEnvironment(ctx, sqlitegen.CreateEnvironmentParams{
		ID:           env.ID,
		OrgID:        string(chain.Org),
		ProjectID:    string(chain.Project),
		Name:         env.Name,
		Note:         env.Note,
		DisplayOrder: env.DisplayOrder,
		CreatedAt:    CanonTime(env.CreatedAt).Format(timeFormat),
	}))
}

func (r sqliteEnvs) Get(ctx context.Context, p authz.Proof) (Environment, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsGet, r.tok)
	if err != nil {
		return Environment{}, err
	}
	row, err := r.q.GetEnvironment(ctx, sqlitegen.GetEnvironmentParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
		ID:        string(chain.Env),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Environment{}, ErrNotFound
	}
	if err != nil {
		return Environment{}, err
	}
	created, err := parseTime("environment", row.ID, row.CreatedAt)
	if err != nil {
		return Environment{}, err
	}
	return Environment{
		ID: row.ID, OrgID: row.OrgID, ProjectID: row.ProjectID,
		Name: row.Name, Note: row.Note, DisplayOrder: row.DisplayOrder, CreatedAt: created,
	}, nil
}

func (r sqliteEnvs) List(ctx context.Context, p authz.Proof) ([]Environment, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsList, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListEnvironments(ctx, sqlitegen.ListEnvironmentsParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Environment, 0, len(rows))
	for _, row := range rows {
		created, err := parseTime("environment", row.ID, row.CreatedAt)
		if err != nil {
			return nil, err
		}
		out = append(out, Environment{
			ID: row.ID, OrgID: row.OrgID, ProjectID: row.ProjectID,
			Name: row.Name, Note: row.Note, DisplayOrder: row.DisplayOrder, CreatedAt: created,
		})
	}
	return out, nil
}

func (r sqliteEnvs) Count(ctx context.Context, p authz.Proof) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsCount, r.tok)
	if err != nil {
		return 0, err
	}
	return r.q.CountEnvironments(ctx, sqlitegen.CountEnvironmentsParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
	})
}

func (r sqliteEnvs) NextOrder(ctx context.Context, p authz.Proof) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsNextOrder, r.tok)
	if err != nil {
		return 0, err
	}
	return r.q.NextEnvironmentOrder(ctx, sqlitegen.NextEnvironmentOrderParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
	})
}

// Settings / SetSettings: the protected-environment flag and the
// per-environment reauthentication window (#55). Both columns are non-chain,
// so they mutate under the ordinary binding rule; the chain still comes
// exclusively from the proof.
func (r sqliteEnvs) Settings(ctx context.Context, p authz.Proof) (EnvironmentSettings, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsGetSettings, r.tok)
	if err != nil {
		return EnvironmentSettings{}, err
	}
	row, err := r.q.GetEnvironmentSettings(ctx, sqlitegen.GetEnvironmentSettingsParams{
		OrgID: string(chain.Org), ProjectID: string(chain.Project), ID: string(chain.Env),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return EnvironmentSettings{}, ErrNotFound
	}
	if err != nil {
		return EnvironmentSettings{}, err
	}
	return EnvironmentSettings{
		Protected:            row.Protected == 1,
		HasWindow:            row.ReauthWindowSeconds.Valid,
		Window:               time.Duration(row.ReauthWindowSeconds.Int64) * time.Second,
		ProtectionGeneration: row.ProtectionGeneration,
	}, nil
}

func (r sqliteEnvs) ListProtection(ctx context.Context, p authz.Proof) ([]EnvironmentProtection, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsListProtection, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListEnvironmentProtection(ctx, sqlitegen.ListEnvironmentProtectionParams{
		OrgID: string(chain.Org), ProjectID: string(chain.Project),
	})
	if err != nil {
		return nil, err
	}
	out := make([]EnvironmentProtection, 0, len(rows))
	for _, row := range rows {
		out = append(out, EnvironmentProtection{ID: row.ID, Protected: row.Protected != 0})
	}
	return out, nil
}

func (r sqliteEnvs) SetSettings(ctx context.Context, p authz.Proof, s EnvironmentSettings) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsSetSettings, r.tok)
	if err != nil {
		return err
	}
	protected := boolInt(s.Protected)
	return affected(r.q.SetEnvironmentSettings(ctx, sqlitegen.SetEnvironmentSettingsParams{
		Protected:           protected,
		ReauthWindowSeconds: nullWindow(s),
		ChainOrgID:          string(chain.Org),
		ChainProjectID:      string(chain.Project),
		ChainEnvID:          string(chain.Env),
	}))
}

// nullWindow renders "no window of its own" as SQL NULL rather than a zero,
// because 0 is a legal window value (every disclosure reauthenticates) and
// must never be confused with "inherit the instance default".
func nullWindow(s EnvironmentSettings) sql.NullInt64 {
	if !s.HasWindow {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(s.Window / time.Second), Valid: true}
}

func (r sqliteEnvs) UpdateNote(ctx context.Context, p authz.Proof, note string) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsUpdateNote, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.UpdateEnvironmentNote(ctx, sqlitegen.UpdateEnvironmentNoteParams{
		Note:      note,
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
		ID:        string(chain.Env),
	}))
}

func (r sqliteEnvs) Rename(ctx context.Context, p authz.Proof, name string) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsRename, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.RenameEnvironment(ctx, sqlitegen.RenameEnvironmentParams{
		Name:      name,
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
		ID:        string(chain.Env),
	}))
}

func (r sqliteEnvs) SetOrder(ctx context.Context, p authz.Proof, id string, order int64) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsSetOrder, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.SetEnvironmentOrder(ctx, sqlitegen.SetEnvironmentOrderParams{
		DisplayOrder: order,
		OrgID:        string(chain.Org),
		ProjectID:    string(chain.Project),
		ID:           id,
	}))
}

func (r sqliteEnvs) Delete(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsDelete, r.tok)
	if err != nil {
		return err
	}
	// Backstop for any caller that skips purgeEnvironmentLiveRows, which purges
	// terminal certificate history and names live certificates (#1420). A
	// remaining row is refused: even a revoked certificate may still require CRL
	// publication.
	count, err := r.q.CountEnvironmentPKICertificates(ctx, sqlitegen.CountEnvironmentPKICertificatesParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), ChainEnvID: string(chain.Env),
	})
	if err != nil {
		return err
	}
	if count != 0 {
		return ErrPKICertificateAppeared
	}
	return affected(r.q.DeleteEnvironment(ctx, sqlitegen.DeleteEnvironmentParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
		ID:        string(chain.Env),
	}))
}

type sqliteFolders struct {
	q   *sqlitegen.Queries
	tok *authz.TxToken
}

func (r sqliteFolders) Create(ctx context.Context, p authz.Proof, folder NewFolder) error {
	chain, err := authz.Verify(p, authz.StoreFoldersCreate, r.tok)
	if err != nil {
		return err
	}
	return constraint(r.q.CreateFolder(ctx, sqlitegen.CreateFolderParams{
		ID:        folder.ID,
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
		Path:      folder.Path,
		CreatedAt: CanonTime(folder.CreatedAt).Format(timeFormat),
	}))
}

func (r sqliteFolders) Get(ctx context.Context, p authz.Proof, id string) (Folder, error) {
	chain, err := authz.Verify(p, authz.StoreFoldersGet, r.tok)
	if err != nil {
		return Folder{}, err
	}
	row, err := r.q.GetFolder(ctx, sqlitegen.GetFolderParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
		ID:        id,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Folder{}, ErrNotFound
	}
	if err != nil {
		return Folder{}, err
	}
	return folderFromSQLite(row)
}

func (r sqliteFolders) List(ctx context.Context, p authz.Proof) ([]Folder, error) {
	chain, err := authz.Verify(p, authz.StoreFoldersList, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListFolders(ctx, sqlitegen.ListFoldersParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Folder, 0, len(rows))
	for _, row := range rows {
		folder, err := folderFromSQLite(row)
		if err != nil {
			return nil, err
		}
		out = append(out, folder)
	}
	return out, nil
}

func (r sqliteFolders) Rename(ctx context.Context, p authz.Proof, id, path string) error {
	chain, err := authz.Verify(p, authz.StoreFoldersRename, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.RenameFolder(ctx, sqlitegen.RenameFolderParams{
		Path:      path,
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
		ID:        id,
	}))
}

func (r sqliteFolders) Delete(ctx context.Context, p authz.Proof, id string) error {
	chain, err := authz.Verify(p, authz.StoreFoldersDelete, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.DeleteFolder(ctx, sqlitegen.DeleteFolderParams{
		OrgID:     string(chain.Org),
		ProjectID: string(chain.Project),
		ID:        id,
	}))
}

func folderFromSQLite(row sqlitegen.Folder) (Folder, error) {
	created, err := parseTime("folder", row.ID, row.CreatedAt)
	if err != nil {
		return Folder{}, err
	}
	return Folder{ID: row.ID, OrgID: row.OrgID, ProjectID: row.ProjectID, Path: row.Path, CreatedAt: created}, nil
}

// --- postgres ---

type pgRepos struct {
	db  pggen.DBTX
	tok *authz.TxToken
}

func (r pgRepos) SCIM() SCIMRepo                { return scimRepo{pg: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Orgs() OrgRepo                 { return pgOrgs{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Projects() ProjectRepo         { return pgProjects{q: pggen.New(r.db), tok: r.tok, db: r.db} }
func (r pgRepos) Environments() EnvironmentRepo { return pgEnvs{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Folders() FolderRepo           { return pgFolders{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Catalogue() CatalogueRepo      { return pgCatalogue{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Values() ValueRepo             { return pgValues{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Definitions() DefinitionsRepo  { return pgDefinitions{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Pending() PendingRepo          { return pgPending{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Snapshots() SnapshotRepo       { return pgSnapshots{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Pins() RevisionPinRepo         { return pgPins{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) Retention() RetentionRepo      { return pgRetention{q: pggen.New(r.db), tok: r.tok} }
func (r pgRepos) BackupState() BackupStateRepo  { return pgBackupState{q: pggen.New(r.db), tok: r.tok} }

type pgOrgs struct {
	q   *pggen.Queries
	tok *authz.TxToken
}

func (o pgOrgs) Create(ctx context.Context, p authz.Proof, org Org) error {
	if _, err := authz.Verify(p, authz.StoreOrgsCreate, o.tok); err != nil {
		return err
	}
	if err := validMetadata(org.Metadata); err != nil {
		return err
	}
	return constraint(o.q.CreateOrg(ctx, pggen.CreateOrgParams{
		ID:        org.ID,
		Name:      org.Name,
		Active:    org.Active,
		Metadata:  string(org.Metadata),
		CreatedAt: pgtype.Timestamptz{Time: CanonTime(org.CreatedAt), Valid: true},
		Origin:    orgOrigin(org.Origin),
		RegistrationPolicyID: pgtype.Text{
			String: org.RegistrationPolicyID, Valid: org.RegistrationPolicyID != "",
		},
	}))
}

func (o pgOrgs) Get(ctx context.Context, p authz.Proof) (Org, error) {
	chain, err := authz.Verify(p, authz.StoreOrgsGet, o.tok)
	if err != nil {
		return Org{}, err
	}
	row, err := o.q.GetOrg(ctx, string(chain.Org))
	if errors.Is(err, pgx.ErrNoRows) {
		return Org{}, ErrNotFound
	}
	if err != nil {
		return Org{}, err
	}
	return orgFromPG(row)
}

func (o pgOrgs) Lock(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreOrgsLock, o.tok)
	if err != nil {
		return err
	}
	_, err = o.q.LockOrg(ctx, string(chain.Org))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (o pgOrgs) List(ctx context.Context, p authz.Proof) ([]Org, error) {
	if _, err := authz.Verify(p, authz.StoreOrgsList, o.tok); err != nil {
		return nil, err
	}
	rows, err := o.q.ListOrgs(ctx, boolInt(authz.IncludesSelfConfig(p)))
	if err != nil {
		return nil, err
	}
	out := make([]Org, 0, len(rows))
	for _, row := range rows {
		org, err := orgFromPG(pggen.GetOrgRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, org)
	}
	return out, nil
}

func (o pgOrgs) ListIDs(ctx context.Context, p authz.Proof) ([]domain.OrgID, error) {
	if _, err := authz.Verify(p, authz.StoreOrgsListIDs, o.tok); err != nil {
		return nil, err
	}
	ids, err := o.q.ListOrgIDs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.OrgID, 0, len(ids))
	for _, id := range ids {
		out = append(out, domain.OrgID(id))
	}
	return out, nil
}

func (o pgOrgs) Count(ctx context.Context, p authz.Proof) (int64, error) {
	if _, err := authz.Verify(p, authz.StoreOrgsCount, o.tok); err != nil {
		return 0, err
	}
	return o.q.CountOrgs(ctx, boolInt(authz.IncludesSelfConfig(p)))
}

func (o pgOrgs) Rename(ctx context.Context, p authz.Proof, name string) error {
	chain, err := authz.Verify(p, authz.StoreOrgsRename, o.tok)
	if err != nil {
		return err
	}
	return affected(o.q.RenameOrg(ctx, pggen.RenameOrgParams{
		Name:       name,
		ChainOrgID: string(chain.Org),
	}))
}

func (o pgOrgs) SetIdentity(ctx context.Context, p authz.Proof, hue int, mark *string) error {
	chain, err := authz.Verify(p, authz.StoreOrgsSetIdentity, o.tok)
	if err != nil {
		return err
	}
	return affected(o.q.SetOrgIdentity(ctx, pggen.SetOrgIdentityParams{
		IdentityHue: int32(hue), IdentityMark: idNullPG(mark), ChainOrgID: string(chain.Org),
	}))
}

func (o pgOrgs) SetIdentityImage(ctx context.Context, p authz.Proof, img *ChromeImage) error {
	chain, err := authz.Verify(p, authz.StoreOrgsSetIdentityImage, o.tok)
	if err != nil {
		return err
	}
	params := pggen.SetOrgIdentityImageParams{ChainOrgID: string(chain.Org)}
	if img != nil {
		params.IdentityImage = img.Bytes
		params.IdentityImageType = pgtype.Text{String: img.ContentType, Valid: true}
		params.IdentityImageVersion = pgtype.Text{String: img.Version, Valid: true}
	}
	return affected(o.q.SetOrgIdentityImage(ctx, params))
}

func (o pgOrgs) SetRetention(ctx context.Context, p authz.Proof, policy RetentionPolicy) error {
	chain, err := authz.Verify(p, authz.StoreOrgsSetRetention, o.tok)
	if err != nil {
		return err
	}
	mode := "keep-if-either"
	if policy.Unlimited {
		mode = "unlimited"
	}
	return affected(o.q.SetOrgRetention(ctx, pggen.SetOrgRetentionParams{
		RetentionMode: mode, RetentionAgeSeconds: int64(policy.MaxAge / time.Second),
		RetentionRevisionCount: policy.LastRevisions, ChainOrgID: string(chain.Org),
	}))
}

func (o pgOrgs) Delete(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreOrgsDelete, o.tok)
	if err != nil {
		return err
	}
	return affected(o.q.DeleteOrg(ctx, string(chain.Org)))
}

// orgFromPG converts a queried organization into the shared store model.
func orgFromPG(row pggen.GetOrgRow) (Org, error) {
	if !row.CreatedAt.Valid {
		return Org{}, fmt.Errorf("store: org %s: null created_at", row.ID)
	}
	metadata := jsontext.Value(row.Metadata)
	if err := validMetadata(metadata); err != nil {
		return Org{}, fmt.Errorf("store: org %s: %w", row.ID, err)
	}
	retention, err := retentionPolicy("org", row.ID, row.RetentionMode, row.RetentionAgeSeconds, row.RetentionRevisionCount)
	if err != nil {
		return Org{}, err
	}
	return Org{
		ID:        row.ID,
		Name:      row.Name,
		Active:    row.Active,
		Metadata:  metadata,
		CreatedAt: row.CreatedAt.Time.UTC(),
		Retention: retention,
		Origin:    row.Origin, RegistrationPolicyID: row.RegistrationPolicyID.String,
		Identity: ChromeIdentity{
			Hue: int(row.IdentityHue), Mark: idPGString(row.IdentityMark), ImageVersion: idPGString(row.IdentityImageVersion),
		},
	}, nil
}

// orgOrigin defaults an unset origin to manual: every writer but the
// registration sign-up (#607) is an operator's org.create. The column CHECK
// refuses anything outside the closed set.
func orgOrigin(origin string) string {
	if origin == "" {
		return "manual"
	}
	return origin
}

type pgProjects struct {
	q   *pggen.Queries
	tok *authz.TxToken
	db  pggen.DBTX
}

func (r pgProjects) Create(ctx context.Context, p authz.Proof, proj NewProject) error {
	chain, err := authz.Verify(p, authz.StoreProjectsCreate, r.tok)
	if err != nil {
		return err
	}
	if err := constraint(r.q.CreateProject(ctx, pggen.CreateProjectParams{
		ID:         proj.ID,
		ChainOrgID: string(chain.Org),
		Name:       proj.Name,
		CreatedAt:  pgtype.Timestamptz{Time: CanonTime(proj.CreatedAt), Valid: true},
	})); err != nil {
		return err
	}
	// See the sqlite copy: the key-catalogue revision row is born with the
	// project, inside the same store operation.
	return constraint(r.q.InsertProjectSchemaRevision(ctx, pggen.InsertProjectSchemaRevisionParams{
		ChainOrgID: string(chain.Org),
		ProjectID:  proj.ID, // the row being created, like ID above
	}))
}

func (r pgProjects) Get(ctx context.Context, p authz.Proof) (Project, error) {
	chain, err := authz.Verify(p, authz.StoreProjectsGet, r.tok)
	if err != nil {
		return Project{}, err
	}
	row, err := r.q.GetProject(ctx, pggen.GetProjectParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	if err != nil {
		return Project{}, err
	}
	return projectFromPG(row)
}

func (r pgProjects) List(ctx context.Context, p authz.Proof) ([]Project, error) {
	chain, err := authz.Verify(p, authz.StoreProjectsList, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListProjects(ctx, string(chain.Org))
	if err != nil {
		return nil, err
	}
	out := make([]Project, 0, len(rows))
	for _, row := range rows {
		proj, err := projectFromPG(pggen.GetProjectRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, proj)
	}
	return out, nil
}

func (r pgProjects) ListIDs(ctx context.Context, p authz.Proof) ([]string, error) {
	chain, err := authz.Verify(p, authz.StoreProjectsListIDs, r.tok)
	if err != nil {
		return nil, err
	}
	return r.q.ListProjectIDs(ctx, string(chain.Org))
}

func (r pgProjects) ListAll(ctx context.Context, p authz.Proof) ([]ProjectName, error) {
	// No chain: the proof is instance-scope and addresses no tenant, which is
	// why the statement carries no conjunct and is annotated instance-scoped.
	if _, err := authz.Verify(p, authz.StoreProjectsListAll, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProjectName, 0, len(rows))
	for _, row := range rows {
		out = append(out, ProjectName{OrgID: row.OrgID, Name: row.Name})
	}
	return out, nil
}

func (r pgProjects) Lock(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreProjectsLock, r.tok)
	if err != nil {
		return err
	}
	_, err = r.q.LockProject(ctx, pggen.LockProjectParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if tx, ok := r.db.(interface{ indexesPreferred() }); ok {
		tx.indexesPreferred()
	}
	return nil
}

func (r pgProjects) Rename(ctx context.Context, p authz.Proof, name string) error {
	chain, err := authz.Verify(p, authz.StoreProjectsRename, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.RenameProject(ctx, pggen.RenameProjectParams{
		Name:           name,
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	}))
}

func (r pgProjects) SetIdentity(ctx context.Context, p authz.Proof, hue int, mark *string) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetIdentity, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.SetProjectIdentity(ctx, pggen.SetProjectIdentityParams{
		IdentityHue: int32(hue), IdentityMark: idNullPG(mark), ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
	}))
}

func (r pgProjects) SetIdentityImage(ctx context.Context, p authz.Proof, img *ChromeImage) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetIdentityImage, r.tok)
	if err != nil {
		return err
	}
	params := pggen.SetProjectIdentityImageParams{ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project)}
	if img != nil {
		params.IdentityImage = img.Bytes
		params.IdentityImageType = pgtype.Text{String: img.ContentType, Valid: true}
		params.IdentityImageVersion = pgtype.Text{String: img.Version, Valid: true}
	}
	return affected(r.q.SetProjectIdentityImage(ctx, params))
}

func (r pgProjects) GetIdentityImage(ctx context.Context, p authz.Proof) (ChromeImage, error) {
	chain, err := authz.Verify(p, authz.StoreProjectsGetIdentityImage, r.tok)
	if err != nil {
		return ChromeImage{}, err
	}
	row, err := r.q.GetProjectIdentityImage(ctx, pggen.GetProjectIdentityImageParams{ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project)})
	if errors.Is(err, pgx.ErrNoRows) {
		return ChromeImage{}, ErrNotFound
	}
	if err != nil {
		return ChromeImage{}, err
	}
	return chromeImage(row.IdentityImage, idPGString(row.IdentityImageType), idPGString(row.IdentityImageVersion))
}

func (r pgProjects) SetRetention(ctx context.Context, p authz.Proof, policy *RetentionPolicy) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetRetention, r.tok)
	if err != nil {
		return err
	}
	params := pggen.SetProjectRetentionParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
	}
	if policy != nil {
		params.RetentionAgeSeconds = pgtype.Int8{Int64: int64(policy.MaxAge / time.Second), Valid: true}
		params.RetentionRevisionCount = pgtype.Int8{Int64: policy.LastRevisions, Valid: true}
	}
	return affected(r.q.SetProjectRetention(ctx, params))
}

func (r pgProjects) SetDefinitionsSource(ctx context.Context, p authz.Proof, source string) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetDefinitionsSource, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.SetProjectDefinitionsSource(ctx, pggen.SetProjectDefinitionsSourceParams{
		DefinitionsSource: source,
		ChainOrgID:        string(chain.Org),
		ChainProjectID:    string(chain.Project),
	}))
}

func (r pgProjects) Delete(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreProjectsDelete, r.tok)
	if err != nil {
		return err
	}
	// See the sqlite copy: the revision row dies with the project.
	if err := constraint(r.q.DeleteProjectDefinitionsPlans(ctx, pggen.DeleteProjectDefinitionsPlansParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
	})); err != nil {
		return err
	}
	if err := constraint(r.q.DeleteProjectSchemaRevision(ctx, pggen.DeleteProjectSchemaRevisionParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	})); err != nil {
		return err
	}
	return affected(r.q.DeleteProject(ctx, pggen.DeleteProjectParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	}))
}

func (r pgProjects) SetMachineReveal(ctx context.Context, p authz.Proof, enabled bool) error {
	chain, err := authz.Verify(p, authz.StoreProjectsSetMachineReveal, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.SetProjectMachineReveal(ctx, pggen.SetProjectMachineRevealParams{
		MachineReveal:  enabled,
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	}))
}

func projectFromPG(row pggen.GetProjectRow) (Project, error) {
	if !row.CreatedAt.Valid {
		return Project{}, fmt.Errorf("store: project %s: null created_at", row.ID)
	}
	project := Project{ID: row.ID, OrgID: row.OrgID, Name: row.Name, CreatedAt: row.CreatedAt.Time.UTC(), DefinitionsSource: row.DefinitionsSource, MachineReveal: row.MachineReveal,
		Identity: ChromeIdentity{Hue: int(row.IdentityHue), Mark: idPGString(row.IdentityMark), ImageVersion: idPGString(row.IdentityImageVersion)}}
	if row.RetentionAgeSeconds.Valid != row.RetentionRevisionCount.Valid {
		return Project{}, fmt.Errorf("store: project %s: partial retention override", row.ID)
	}
	if row.RetentionAgeSeconds.Valid {
		if row.RetentionAgeSeconds.Int64 <= 0 || row.RetentionRevisionCount.Int64 <= 0 {
			return Project{}, fmt.Errorf("store: project %s: invalid retention bounds", row.ID)
		}
		project.RetentionOverride = &RetentionPolicy{
			MaxAge:        time.Duration(row.RetentionAgeSeconds.Int64) * time.Second,
			LastRevisions: row.RetentionRevisionCount.Int64,
		}
	}
	return project, nil
}

type pgEnvs struct {
	q   *pggen.Queries
	tok *authz.TxToken
}

func (r pgEnvs) Create(ctx context.Context, p authz.Proof, env NewEnvironment) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsCreate, r.tok)
	if err != nil {
		return err
	}
	return constraint(r.q.CreateEnvironment(ctx, pggen.CreateEnvironmentParams{
		ID:             env.ID,
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		Name:           env.Name,
		Note:           env.Note,
		DisplayOrder:   env.DisplayOrder,
		CreatedAt:      pgtype.Timestamptz{Time: CanonTime(env.CreatedAt), Valid: true},
	}))
}

func (r pgEnvs) Get(ctx context.Context, p authz.Proof) (Environment, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsGet, r.tok)
	if err != nil {
		return Environment{}, err
	}
	row, err := r.q.GetEnvironment(ctx, pggen.GetEnvironmentParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ChainEnvID:     string(chain.Env),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Environment{}, ErrNotFound
	}
	if err != nil {
		return Environment{}, err
	}
	if !row.CreatedAt.Valid {
		return Environment{}, fmt.Errorf("store: environment %s: null created_at", row.ID)
	}
	return Environment{
		ID: row.ID, OrgID: row.OrgID, ProjectID: row.ProjectID,
		Name: row.Name, Note: row.Note, DisplayOrder: row.DisplayOrder,
		CreatedAt: row.CreatedAt.Time.UTC(),
	}, nil
}

func (r pgEnvs) List(ctx context.Context, p authz.Proof) ([]Environment, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsList, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListEnvironments(ctx, pggen.ListEnvironmentsParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Environment, 0, len(rows))
	for _, row := range rows {
		if !row.CreatedAt.Valid {
			return nil, fmt.Errorf("store: environment %s: null created_at", row.ID)
		}
		out = append(out, Environment{
			ID: row.ID, OrgID: row.OrgID, ProjectID: row.ProjectID,
			Name: row.Name, Note: row.Note, DisplayOrder: row.DisplayOrder,
			CreatedAt: row.CreatedAt.Time.UTC(),
		})
	}
	return out, nil
}

func (r pgEnvs) Count(ctx context.Context, p authz.Proof) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsCount, r.tok)
	if err != nil {
		return 0, err
	}
	return r.q.CountEnvironments(ctx, pggen.CountEnvironmentsParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	})
}

func (r pgEnvs) NextOrder(ctx context.Context, p authz.Proof) (int64, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsNextOrder, r.tok)
	if err != nil {
		return 0, err
	}
	return r.q.NextEnvironmentOrder(ctx, pggen.NextEnvironmentOrderParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	})
}

func (r pgEnvs) UpdateNote(ctx context.Context, p authz.Proof, note string) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsUpdateNote, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.UpdateEnvironmentNote(ctx, pggen.UpdateEnvironmentNoteParams{
		Note:           note,
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ChainEnvID:     string(chain.Env),
	}))
}

func (r pgEnvs) Settings(ctx context.Context, p authz.Proof) (EnvironmentSettings, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsGetSettings, r.tok)
	if err != nil {
		return EnvironmentSettings{}, err
	}
	row, err := r.q.GetEnvironmentSettings(ctx, pggen.GetEnvironmentSettingsParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), ChainEnvID: string(chain.Env),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return EnvironmentSettings{}, ErrNotFound
	}
	if err != nil {
		return EnvironmentSettings{}, err
	}
	return EnvironmentSettings{
		Protected:            row.Protected,
		HasWindow:            row.ReauthWindowSeconds.Valid,
		Window:               time.Duration(row.ReauthWindowSeconds.Int64) * time.Second,
		ProtectionGeneration: row.ProtectionGeneration,
	}, nil
}

func (r pgEnvs) ListProtection(ctx context.Context, p authz.Proof) ([]EnvironmentProtection, error) {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsListProtection, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListEnvironmentProtection(ctx, pggen.ListEnvironmentProtectionParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project),
	})
	if err != nil {
		return nil, err
	}
	out := make([]EnvironmentProtection, 0, len(rows))
	for _, row := range rows {
		out = append(out, EnvironmentProtection{ID: row.ID, Protected: row.Protected})
	}
	return out, nil
}

func (r pgEnvs) SetSettings(ctx context.Context, p authz.Proof, s EnvironmentSettings) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsSetSettings, r.tok)
	if err != nil {
		return err
	}
	window := pgtype.Int8{}
	if s.HasWindow {
		window = pgtype.Int8{Int64: int64(s.Window / time.Second), Valid: true}
	}
	return affected(r.q.SetEnvironmentSettings(ctx, pggen.SetEnvironmentSettingsParams{
		Protected:           s.Protected,
		ReauthWindowSeconds: window,
		ChainOrgID:          string(chain.Org),
		ChainProjectID:      string(chain.Project),
		ChainEnvID:          string(chain.Env),
	}))
}

func (r pgEnvs) Rename(ctx context.Context, p authz.Proof, name string) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsRename, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.RenameEnvironment(ctx, pggen.RenameEnvironmentParams{
		Name:           name,
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ChainEnvID:     string(chain.Env),
	}))
}

func (r pgEnvs) SetOrder(ctx context.Context, p authz.Proof, id string, order int64) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsSetOrder, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.SetEnvironmentOrder(ctx, pggen.SetEnvironmentOrderParams{
		DisplayOrder:   order,
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ID:             id,
	}))
}

func (r pgEnvs) Delete(ctx context.Context, p authz.Proof) error {
	chain, err := authz.Verify(p, authz.StoreEnvironmentsDelete, r.tok)
	if err != nil {
		return err
	}
	// Backstop for any caller that skips purgeEnvironmentLiveRows, which purges
	// terminal certificate history and names live certificates (#1420). A
	// remaining row is refused: even a revoked certificate may still require CRL
	// publication.
	count, err := r.q.CountEnvironmentPKICertificates(ctx, pggen.CountEnvironmentPKICertificatesParams{
		ChainOrgID: string(chain.Org), ChainProjectID: string(chain.Project), ChainEnvID: string(chain.Env),
	})
	if err != nil {
		return err
	}
	if count != 0 {
		return ErrPKICertificateAppeared
	}
	return affected(r.q.DeleteEnvironment(ctx, pggen.DeleteEnvironmentParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ChainEnvID:     string(chain.Env),
	}))
}

type pgFolders struct {
	q   *pggen.Queries
	tok *authz.TxToken
}

func (r pgFolders) Create(ctx context.Context, p authz.Proof, folder NewFolder) error {
	chain, err := authz.Verify(p, authz.StoreFoldersCreate, r.tok)
	if err != nil {
		return err
	}
	return constraint(r.q.CreateFolder(ctx, pggen.CreateFolderParams{
		ID:             folder.ID,
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		Path:           folder.Path,
		CreatedAt:      pgtype.Timestamptz{Time: CanonTime(folder.CreatedAt), Valid: true},
	}))
}

func (r pgFolders) Get(ctx context.Context, p authz.Proof, id string) (Folder, error) {
	chain, err := authz.Verify(p, authz.StoreFoldersGet, r.tok)
	if err != nil {
		return Folder{}, err
	}
	row, err := r.q.GetFolder(ctx, pggen.GetFolderParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ID:             id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Folder{}, ErrNotFound
	}
	if err != nil {
		return Folder{}, err
	}
	return folderFromPG(row)
}

func (r pgFolders) List(ctx context.Context, p authz.Proof) ([]Folder, error) {
	chain, err := authz.Verify(p, authz.StoreFoldersList, r.tok)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListFolders(ctx, pggen.ListFoldersParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Folder, 0, len(rows))
	for _, row := range rows {
		folder, err := folderFromPG(row)
		if err != nil {
			return nil, err
		}
		out = append(out, folder)
	}
	return out, nil
}

func (r pgFolders) Rename(ctx context.Context, p authz.Proof, id, path string) error {
	chain, err := authz.Verify(p, authz.StoreFoldersRename, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.RenameFolder(ctx, pggen.RenameFolderParams{
		Path:           path,
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ID:             id,
	}))
}

func (r pgFolders) Delete(ctx context.Context, p authz.Proof, id string) error {
	chain, err := authz.Verify(p, authz.StoreFoldersDelete, r.tok)
	if err != nil {
		return err
	}
	return affected(r.q.DeleteFolder(ctx, pggen.DeleteFolderParams{
		ChainOrgID:     string(chain.Org),
		ChainProjectID: string(chain.Project),
		ID:             id,
	}))
}

func folderFromPG(row pggen.Folder) (Folder, error) {
	if !row.CreatedAt.Valid {
		return Folder{}, fmt.Errorf("store: folder %s: null created_at", row.ID)
	}
	return Folder{
		ID: row.ID, OrgID: row.OrgID, ProjectID: row.ProjectID,
		Path: row.Path, CreatedAt: row.CreatedAt.Time.UTC(),
	}, nil
}

func (s sqliteReadRepos) SelfConfig() SelfConfigReader { return s.r.SelfConfig() }
func (p pgReadRepos) SelfConfig() SelfConfigReader     { return p.r.SelfConfig() }
func (r sqliteRepos) SelfConfig() SelfConfigRepo {
	return selfConfigRepo{q: sqliteSelfConfigStorage{q: sqlitegen.New(r.db)}, tok: r.tok}
}
func (r pgRepos) SelfConfig() SelfConfigRepo {
	return selfConfigRepo{q: pgSelfConfigStorage{q: pggen.New(r.db)}, tok: r.tok}
}

// chromeImage assembles a stored avatar, refusing a half-written row: bytes,
// type and version are written together or not at all.
func chromeImage(data []byte, contentType, version *string) (ChromeImage, error) {
	if len(data) == 0 || contentType == nil || version == nil {
		return ChromeImage{}, ErrNotFound
	}
	return ChromeImage{Bytes: data, ContentType: *contentType, Version: *version}, nil
}

func idString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func idPGString(v pgtype.Text) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func idNullSQL(v *string) sql.NullString {
	if v == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *v, Valid: true}
}

func idNullPG(v *string) pgtype.Text {
	if v == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *v, Valid: true}
}
