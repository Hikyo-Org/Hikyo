package store

// Datastore export and restore (#76, encryption-model ADR § Backups and exports,
// ops spec § 11). This file owns the CONTENTS of a backup archive; the
// age container around it is internal/crypto/backup's, and the orchestration
// that composes the two — plus the credential-epoch bump a restore performs —
// is internal/app's.
//
// The archive is a tar (stdlib, no dependency) whose FIRST member is always
// the manifest, so a reader knows what it is holding before it reads a byte
// of payload. What follows is engine-native, because the engine's own
// consistent-snapshot mechanism is both the cheapest and the most faithful
// thing to reach for:
//
//   - sqlite: one `VACUUM INTO` file. SQLite takes the snapshot; the restore
//     is a file placement. Page-exact, including the goose version table.
//   - postgres: one `COPY … TO STDOUT` stream per table, taken inside a
//     SERIALIZABLE READ ONLY DEFERRABLE transaction so every table is read at
//     one instant, in a foreign-key-safe order derived from pg_constraint
//     (never a curated list — a new migration must not silently drop a table
//     out of the backup). Sequence positions ride in the manifest.
//
// An archive restores into the SAME engine that produced it; the manifest
// names the engine and the schema version, and both are checked before any
// state is touched. Cross-engine migration is deliberately not offered here:
// it is a different feature with different failure modes, and pretending a
// backup is one would make the restore path the place it broke.

import (
	"archive/tar"
	"context"
	"database/sql"
	"embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/filedurability"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/pathutil"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"modernc.org/sqlite"
)

// ArchiveFormat is the archive's format identifier. A reader that does not
// recognise it refuses rather than guessing at the layout.
const ArchiveFormat = "hikyo-backup/v1"

// Archive member names. The manifest is first by construction.
const (
	manifestMember = "manifest.json"
	sqliteMember   = "payload/sqlite.db"
	pgMemberPrefix = "payload/postgres/"
)

// Manifest describes an archive: what produced it, and what a restore needs
// to know before it commits anything.
type Manifest struct {
	Upgrade *backupreceipt.Snapshot `json:"upgrade,omitzero"`
	Format  string                  `json:"format"`
	Engine  Engine                  `json:"engine"`
	// SchemaVersion is the highest applied goose migration. Restore refuses
	// an archive this binary's migration set does not contain.
	SchemaVersion int64     `json:"schema_version"`
	CreatedAt     time.Time `json:"created_at"`
	// Tables is the postgres COPY member order — foreign-key-safe, so the
	// restore replays it as-is. Empty for sqlite.
	Tables []string `json:"tables,omitempty"`
	// Sequences carries each postgres sequence's position, because COPY
	// restores rows and not the counters behind them: a restored instance
	// whose audit sequence starts at 1 would collide on its next write.
	Sequences map[string]int64 `json:"sequences,omitempty"`
}

// ErrArchiveFormat reports an archive this build cannot read.
var ErrArchiveFormat = errors.New("store: unrecognised backup archive")

// ErrEngineMismatch reports an archive taken on the other engine. It is its
// own sentinel because the operator error is specific and the fix is
// specific: restore it on the engine that produced it.
var ErrEngineMismatch = errors.New("store: backup archive was taken on a different datastore engine")

// ErrTargetNotEmpty reports a restore aimed at a datastore that already holds
// state. Restore never merges: it reconstructs an instance, and merging a
// backup into a live instance is how two identity sets become one.
var ErrTargetNotEmpty = errors.New("store: restore target is not an empty datastore")

// ErrNoSchema reports a datastore with no goose version table at all: a
// datastore no migration has ever touched. Callers that treat "fresh
// instance" differently from "the store is broken" (the pre-migration export
// preflight) branch on this by name; every other failure stays an error.
var ErrNoSchema = errors.New("store: datastore has no schema (goose version table missing)")

const schemaVersionQuery = "SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version"

func schemaVersionResult(v int64, err error) (int64, error) {
	if err != nil {
		if isMissingGooseTable(err) {
			return 0, fmt.Errorf("%w: %v", ErrNoSchema, err)
		}
		return 0, fmt.Errorf("store: read schema version: %w", err)
	}
	return v, nil
}

// isMissingGooseTable matches exactly "the goose version table does not
// exist" on both engines — postgres undefined_table (42P01), sqlite's
// "no such table" — and nothing broader, so a connection failure or a
// permission error never reads as a fresh instance.
func isMissingGooseTable(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "42P01"
	}
	var se *sqlite.Error
	return errors.As(err, &se) && strings.Contains(se.Error(), "no such table: goose_db_version")
}

// Export writes a complete archive to w. workDir holds the engine's snapshot
// while it is being framed; the caller owns it and its cleanup.
//
// Export needs no root key and produces none: every sensitive field in the
// snapshot is already envelope ciphertext, and the wrapped key hierarchy
// travels with it. That is what makes a backup readable only by someone
// holding BOTH the backup identity and the root key.
func Export(ctx context.Context, db *DB, w io.Writer, workDir string) (Manifest, error) {
	return exportArchive(ctx, db, w, workDir, nil)
}

func exportArchive(ctx context.Context, db *DB, w io.Writer, workDir string, upgrade *UpgradeExportRequest) (Manifest, error) {
	m := Manifest{
		Format:    ArchiveFormat,
		Engine:    db.engine,
		CreatedAt: CanonTime(time.Now()),
	}
	tw := tar.NewWriter(w)
	var err error
	switch db.engine {
	case EngineSQLite:
		err = exportSQLite(ctx, db, tw, &m, workDir, upgrade)
	case EnginePostgres:
		err = exportPostgres(ctx, db, tw, &m, workDir, upgrade)
	default:
		err = fmt.Errorf("store: export for unknown engine %q", db.engine)
	}
	if err != nil {
		return Manifest{}, err
	}
	if err := tw.Close(); err != nil {
		return Manifest{}, fmt.Errorf("store: finish archive: %w", err)
	}
	return m, nil
}

// exportSQLite snapshots through VACUUM INTO — sqlite's own consistent
// online snapshot — and frames the resulting file.
func exportSQLite(ctx context.Context, db *DB, tw *tar.Writer, m *Manifest, workDir string, upgrade *UpgradeExportRequest) (exportErr error) {
	if upgrade == nil || !upgrade.preparation.Valid() {
		guard, err := db.admission.LockSQLite(ctx)
		if err != nil {
			return err
		}
		defer func() { exportErr = errors.Join(exportErr, guard.Close()) }()
		tx, err := db.sqRead.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		checkErr := guard.Check(ctx, tx)
		if err := errors.Join(checkErr, tx.Rollback()); err != nil {
			return err
		}
	}

	snapshot := filepath.Join(workDir, "snapshot.db")
	// Create the target empty and owner-only first: SQLite would otherwise
	// create it under the process umask, and VACUUM INTO accepts an existing
	// empty file. The work directory is fresh per export, so a stale snapshot
	// cannot be framed as this one. SQLite's -journal side files, if a kill
	// leaves any, are created by SQLite itself and share the file's mode.
	pre, err := createStaged(snapshot)
	if err != nil {
		return fmt.Errorf("store: stage sqlite snapshot: %w", err)
	}
	if err := pre.Close(); err != nil {
		return fmt.Errorf("store: stage sqlite snapshot: %w", err)
	}
	if _, err := db.sqWrite.ExecContext(ctx, "VACUUM INTO ?", snapshot); err != nil {
		return fmt.Errorf("store: sqlite snapshot: %w", err)
	}
	// Belt and braces: the copy must be owner-only whatever SQLite did.
	if err := os.Chmod(snapshot, 0o600); err != nil {
		return fmt.Errorf("store: restrict sqlite snapshot: %w", err)
	}
	// Read the archived database itself. Reading the live version before
	// VACUUM can attach an older schema version to a newer snapshot.
	archived, err := sql.Open("sqlite", "file:"+url.PathEscape(snapshot)+"?mode=ro")
	if err != nil {
		return fmt.Errorf("store: open snapshot schema: %w", err)
	}
	var version int64
	scanErr := archived.QueryRowContext(ctx, schemaVersionQuery).Scan(&version)
	if scanErr == nil && upgrade != nil {
		scanErr = upgrade.bindSQLite(ctx, archived, m)
	}
	closeErr := archived.Close()
	m.SchemaVersion, err = schemaVersionResult(version, scanErr)
	if err := errors.Join(err, closeErr); err != nil {
		return fmt.Errorf("store: read snapshot schema: %w", err)
	}
	// The manifest is written first, so a reader knows the engine before it
	// meets the payload. The snapshot exists by now, so the manifest cannot
	// describe an export that then failed to take one.
	if err := writeManifest(tw, *m); err != nil {
		return err
	}
	return writeFileMember(tw, sqliteMember, snapshot)
}

// exportPostgres owns admission in the same serializable snapshot as COPY.
// The snapshot setup (admission guard, schema version, table and sequence
// listing) writes nothing to the archive, so a serialization failure there is
// retried on a fresh transaction; once COPY streams into the archive a failure
// stays loud. No DEFERRABLE safe-snapshot claim is made.
func exportPostgres(ctx context.Context, db *DB, tw *tar.Writer, m *Manifest, workDir string, upgrade *UpgradeExportRequest) error {
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire connection for export: %w", err)
	}
	defer conn.Release()

	bound, err := db.boundByRowSecurity(ctx, conn.Conn())
	if err != nil {
		return err
	}
	var tx pgx.Tx
	var tables []string
	err = retryPostgresSerialization(ctx, func() error {
		var err error
		var locked, locks []string
		if bound {
			if locked, locks, err = lockForBackup(ctx, conn.Conn()); err != nil {
				return err
			}
		}
		tx, err = beginPostgresExportSnapshot(ctx, conn, func(tx pgx.Tx) error {
			var err error
			for _, statement := range locks {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return fmt.Errorf("store: lock the tables for the backup: %w", err)
				}
			}
			if upgrade != nil && upgrade.preparation.Valid() {
				err = upgrade.preparation.GuardPostgres(ctx, tx)
			} else {
				err = db.admission.GuardPostgres(ctx, tx)
			}
			if err != nil {
				return err
			}
			var version int64
			scanErr := tx.QueryRow(ctx, schemaVersionQuery).Scan(&version)
			m.SchemaVersion, err = schemaVersionResult(version, scanErr)
			if err != nil {
				return err
			}
			// An archive must never miss a row: COPY omits what a policy hides.
			restricted, err := showEveryRow(ctx, tx)
			if err != nil {
				return err
			}
			tables, err = pgTableOrder(ctx, tx)
			if err != nil {
				return err
			}
			// A table that appeared after the locks, or a login that policies bind only since
			// this process asked, would be copied unlocked.
			if restricted && !slices.Equal(locked, slices.Sorted(slices.Values(tables))) {
				db.rowSecurity.Clear() // The next run asks again.
				return errors.New("store: the tables changed while the backup started; run it again")
			}
			sequences, err := pgSequencePositions(ctx, tx)
			if err != nil {
				return err
			}
			m.Tables, m.Sequences = tables, sequences
			if upgrade != nil {
				return upgrade.bindPostgres(ctx, tx, m)
			}
			return nil
		})
		return err
	})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := writeManifest(tw, *m); err != nil {
		return err
	}

	for _, table := range tables {
		baseClean := filepath.Clean(workDir)
		targetClean := filepath.Clean(filepath.Join(baseClean, "copy-"+table))
		if !pathutil.Within(baseClean, targetClean) {
			return fmt.Errorf("invalid file path")
		}
		f, err := createStaged(targetClean)
		if err != nil {
			return fmt.Errorf("store: stage copy stream for %s: %w", table, err)
		}
		_, copyErr := tx.Conn().PgConn().CopyTo(ctx, f, "COPY "+pgIdent(table)+" TO STDOUT")
		closeErr := f.Close()
		if copyErr != nil {
			return fmt.Errorf("store: copy out %s: %w", table, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("store: stage copy stream for %s: %w", table, closeErr)
		}
		if err := writeFileMember(tw, pgMemberPrefix+table, targetClean); err != nil {
			return err
		}
	}
	return nil
}

// beginPostgresExportSnapshot opens the export transaction and runs setup in
// it. The statements stay in exportPostgres, the reviewed engine protocol. On
// error the transaction is already rolled back and none is returned.
func beginPostgresExportSnapshot(ctx context.Context, conn *pgxpool.Conn, setup func(pgx.Tx) error) (pgx.Tx, error) {
	opened, err := conn.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.Serializable,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("store: begin export snapshot: %w", err)
	}
	if err := setup(opened); err != nil {
		// opened is a local, so the rollback target survives the error returns.
		_ = opened.Rollback(ctx)
		return nil, err
	}
	return opened, nil
}

// IsPostgresSerializationFailure reports SQLSTATE 40001 (serialization_failure)
// or 40P01 (deadlock_detected): transient conflicts that succeed on a new transaction.
func IsPostgresSerializationFailure(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}

// postgresRetryBackoff is one jittered delay per retry: an initial try plus 3 retries.
var postgresRetryBackoff = [...]time.Duration{10 * time.Millisecond, 50 * time.Millisecond, 250 * time.Millisecond}

// retryPostgresSerialization runs attempt, retrying only transient Postgres
// serialization failures and lock timeouts (55P03) a bounded number of times with jittered backoff.
// attempt must leave no side effects when it fails.
func retryPostgresSerialization(ctx context.Context, attempt func() error) error {
	var err error
	for i := 0; i <= len(postgresRetryBackoff); i++ {
		if i > 0 {
			d := postgresRetryBackoff[i-1]
			select {
			case <-time.After(d/2 + rand.N(d/2)):
			case <-ctx.Done():
				return errors.Join(ctx.Err(), err)
			}
		}
		err = attempt()
		var pgErr *pgconn.PgError
		if err == nil || !IsPostgresSerializationFailure(err) && (!errors.As(err, &pgErr) || pgErr.Code != "55P03") {
			return err
		}
	}
	return fmt.Errorf("store: postgres retries exhausted after %d attempts: %w", len(postgresRetryBackoff)+1, err)
}

// pgTableOrder returns every table in the current schema, parents before
// children. The order is derived from the live foreign keys rather than
// curated, so a migration that adds a table or an edge cannot leave the
// restore inserting a child before its parent.
func pgTableOrder(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT c.relname
		FROM pg_class AS c
		JOIN pg_namespace AS n ON n.oid = c.relnamespace
		WHERE c.relkind = 'r' AND n.nspname = current_schema()
		ORDER BY c.relname`)
	if err != nil {
		return nil, fmt.Errorf("store: list tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, fmt.Errorf("store: list tables: %w", err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list tables: %w", err)
	}
	if len(tables) == 0 {
		return nil, errors.New("store: export found no tables — refusing to write an empty archive")
	}

	edges, err := tx.Query(ctx, `SELECT child.relname, parent.relname
		FROM pg_constraint AS con
		JOIN pg_class AS child ON child.oid = con.conrelid
		JOIN pg_class AS parent ON parent.oid = con.confrelid
		JOIN pg_namespace AS n ON n.oid = con.connamespace
		WHERE con.contype = 'f' AND n.nspname = current_schema()`)
	if err != nil {
		return nil, fmt.Errorf("store: list foreign keys: %w", err)
	}
	parents := map[string]map[string]bool{}
	for edges.Next() {
		var child, parent string
		if err := edges.Scan(&child, &parent); err != nil {
			edges.Close()
			return nil, fmt.Errorf("store: list foreign keys: %w", err)
		}
		if child == parent {
			continue // self-reference: one table, already in order with itself
		}
		if parents[child] == nil {
			parents[child] = map[string]bool{}
		}
		parents[child][parent] = true
	}
	edges.Close()
	if err := edges.Err(); err != nil {
		return nil, fmt.Errorf("store: list foreign keys: %w", err)
	}
	return topoSort(tables, parents)
}

// topoSort emits tables parents-first. A cycle is a loud refusal: silently
// picking an order would produce an archive that cannot be restored, and
// discovering that at restore time is the worst possible moment.
func topoSort(tables []string, parents map[string]map[string]bool) ([]string, error) {
	placed := map[string]bool{}
	out := make([]string, 0, len(tables))
	for len(out) < len(tables) {
		progress := false
		for _, t := range tables {
			if placed[t] {
				continue
			}
			ready := true
			for parent := range parents[t] {
				if !placed[parent] {
					ready = false
					break
				}
			}
			if ready {
				placed[t] = true
				out = append(out, t)
				progress = true
			}
		}
		if !progress {
			var stuck []string
			for _, t := range tables {
				if !placed[t] {
					stuck = append(stuck, t)
				}
			}
			slices.Sort(stuck)
			return nil, fmt.Errorf("store: foreign-key cycle among %s — no restore order exists", strings.Join(stuck, ", "))
		}
	}
	return out, nil
}

// pgSequencePositions records every sequence's current value. COPY moves
// rows, never the counters behind them.
func pgSequencePositions(ctx context.Context, tx pgx.Tx) (map[string]int64, error) {
	rows, err := tx.Query(ctx,
		`SELECT sequencename, COALESCE(last_value, 1) FROM pg_sequences WHERE schemaname = current_schema()`)
	if err != nil {
		return nil, fmt.Errorf("store: list sequences: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var name string
		var value int64
		if err := rows.Scan(&name, &value); err != nil {
			return nil, fmt.Errorf("store: list sequences: %w", err)
		}
		out[name] = value
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list sequences: %w", err)
	}
	return out, nil
}

type pgSequenceBound struct {
	min int64
	max int64
}

// A structurally valid manifest must not place a noncycling counter at (or
// arbitrarily close to) exhaustion. Reserve at least half the canonical range.
// Hikyo's BIGINT audit counters retain over 4e18 allocations; restoring a
// genuinely exhausted installation requires a supported counter migration,
// not silently admitting an archive that disables future audited mutations.
func validRestoredSequencePosition(bound pgSequenceBound, value int64) bool {
	if bound.max <= bound.min || value < bound.min {
		return false
	}
	// Unsigned subtraction avoids overflow for ranges spanning negative values.
	midpoint := bound.min + int64((uint64(bound.max)-uint64(bound.min))/2)
	return value <= midpoint
}

func pgSequenceBounds(ctx context.Context, tx pgx.Tx) (map[string]pgSequenceBound, error) {
	rows, err := tx.Query(ctx,
		`SELECT sequencename, min_value, max_value FROM pg_sequences WHERE schemaname = current_schema()`)
	if err != nil {
		return nil, fmt.Errorf("store: list sequence bounds: %w", err)
	}
	defer rows.Close()
	out := map[string]pgSequenceBound{}
	for rows.Next() {
		var name string
		var bound pgSequenceBound
		if err := rows.Scan(&name, &bound.min, &bound.max); err != nil {
			return nil, fmt.Errorf("store: list sequence bounds: %w", err)
		}
		out[name] = bound
	}
	return out, rows.Err()
}

func writeManifest(tw *tar.Writer, m Manifest) error {
	body, err := json.Marshal(m, jsonwire.Stable, jsontext.WithIndent("  "))
	if err != nil {
		return fmt.Errorf("store: encode manifest: %w", err)
	}
	hdr := &tar.Header{Name: manifestMember, Mode: 0o600, Size: int64(len(body)), ModTime: m.CreatedAt}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("store: write manifest header: %w", err)
	}
	if _, err := tw.Write(body); err != nil {
		return fmt.Errorf("store: write manifest: %w", err)
	}
	return nil
}

// createStaged creates a plaintext staging file owner-only, refusing an
// existing one.
func createStaged(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// writeFileMember archives one staged plaintext file and removes it as soon as
// it is archived, so a killed export has less plaintext on disk. Nothing reads
// a staged file again after this call, and every export stages into a fresh
// directory, so no retry depends on the file surviving.
func writeFileMember(tw *tar.Writer, name, path string) error {
	if err := copyFileMember(tw, name, path); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("store: remove staged archive member %s: %w", name, err)
	}
	return nil
}

func copyFileMember(tw *tar.Writer, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("store: read archive member %s: %w", name, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("store: stat archive member %s: %w", name, err)
	}
	hdr := &tar.Header{Name: name, Mode: 0o600, Size: info.Size(), ModTime: info.ModTime()}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("store: write archive header %s: %w", name, err)
	}
	if _, err := io.Copy(tw, f); err != nil {
		return fmt.Errorf("store: write archive member %s: %w", name, err)
	}
	return nil
}

// ReadManifest reads the archive's first member. It is separate from the
// restore itself because every refusal a restore can make on shape —
// unrecognised format, wrong engine, unknown schema version — is decidable
// from the manifest alone, and deciding them before opening a datastore is
// what "refused before any state is committed" means in practice.
func ReadManifest(archive io.Reader) (Manifest, error) {
	_, m, err := openArchive(archive)
	return m, err
}

// ArchivedInstallation is what an archive's upgrade ledger says about the
// installation that wrote it.
type ArchivedInstallation struct {
	ReleaseRoot  releaseidentity.Digest
	TrustDomain  upgrade.TrustDomain
	InstanceID   string
	RestoreEpoch int64
	Generation   int64
}

// ReadArchivedInstallation reads the archive's upgrade ledger without touching
// any datastore, so a restore can be refused before it writes. found is false
// for an archive that has none (taken before the ledger). The SQLite payload is
// staged beside target exactly as the restore stages it, and removed again
// before returning.
func ReadArchivedInstallation(ctx context.Context, archive io.Reader, target string) (installation ArchivedInstallation, found bool, retErr error) {
	none := ArchivedInstallation{}
	tr, m, err := openArchive(archive)
	if err != nil {
		return none, false, err
	}
	member := sqliteMember
	if m.Engine == EnginePostgres {
		if !slices.Contains(m.Tables, "upgrade_control") {
			return none, false, nil
		}
		member = pgMemberPrefix + "upgrade_control"
	}
	for {
		header, err := tr.Next()
		if err != nil {
			return none, false, fmt.Errorf("%w: member %q: %w", ErrArchiveFormat, member, err)
		}
		if header.Name == member {
			break
		}
	}
	if m.Engine == EnginePostgres {
		// One COPY text row. The archive records no column names, so this relies on
		// upgrade_control's order, unchanged since 1.0.0: singleton, format,
		// floor_json, release_root_digest [3], instance_id [4], trust_domain [5],
		// applied_json, migration_digest, schema_digest, restore_epoch [9],
		// incarnation, generation [11], ... None of the five values needs escaping.
		raw, err := io.ReadAll(io.LimitReader(tr, (1<<20)+1))
		if err != nil {
			return none, false, err
		}
		// The restore loads every member of this name, so a second one could carry
		// a row this check never saw.
		for {
			header, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil || header.Name == member {
				return none, false, fmt.Errorf("%w: repeated or unreadable member %q", ErrArchiveFormat, member)
			}
		}
		if len(raw) == 0 {
			return none, false, nil
		}
		// The ledger is one bounded row, checked before the schema is written: a
		// second row would fail the load only afterwards. COPY reads backslash
		// plus tab as part of a value, which would move the columns under a plain
		// split. A genuine row holds neither.
		row := strings.TrimSuffix(string(raw), "\n")
		fields := strings.Split(row, "\t")
		if len(raw) > 1<<20 || len(fields) < 12 || strings.ContainsAny(row, "\r\n") || strings.Contains(row, "\\\t") {
			return none, false, fmt.Errorf("%w: upgrade control row", ErrArchiveFormat)
		}
		epoch, epochErr := strconv.ParseInt(fields[9], 10, 64)
		generation, generationErr := strconv.ParseInt(fields[11], 10, 64)
		if epochErr != nil || generationErr != nil {
			return none, false, fmt.Errorf("%w: upgrade control row", ErrArchiveFormat)
		}
		installation = ArchivedInstallation{ReleaseRoot: releaseidentity.Digest(fields[3]), TrustDomain: upgrade.TrustDomain(fields[5]), InstanceID: fields[4], RestoreEpoch: epoch, Generation: generation}
	} else {
		staging, err := createSQLiteRestoreStaging(target, defaultSQLiteRestoreOperations())
		if err != nil {
			return none, false, err
		}
		defer func() { retErr = errors.Join(retErr, staging.cleanup()) }()
		_, copyErr := io.Copy(staging.file, tr)
		if err := errors.Join(copyErr, staging.close()); err != nil {
			return none, false, err
		}
		state, err := upgrade.InspectControl(ctx, upgrade.Config{Engine: releaseidentity.SQLite, Path: staging.database})
		if errors.Is(err, upgrade.ErrAbsent) {
			return none, false, nil
		}
		if err != nil {
			return none, false, err
		}
		installation = ArchivedInstallation{ReleaseRoot: state.ReleaseRootDigest, TrustDomain: state.TrustDomain, InstanceID: state.InstanceID, RestoreEpoch: state.RestoreEpoch, Generation: state.Generation}
	}
	if installation.ReleaseRoot.Validate() != nil || installation.TrustDomain.Validate() != nil || installation.InstanceID == "" {
		return none, false, fmt.Errorf("%w: upgrade control row", ErrArchiveFormat)
	}
	return installation, true, nil
}

// openArchive consumes the manifest member and hands back the live tar
// reader positioned on it. One reader for the whole archive is not a detail:
// a second tar.Reader over the same stream would start mid-member.
func openArchive(archive io.Reader) (*tar.Reader, Manifest, error) {
	tr := tar.NewReader(archive)
	hdr, err := tr.Next()
	if err != nil {
		return nil, Manifest{}, fmt.Errorf("%w: %v", ErrArchiveFormat, err)
	}
	if hdr.Name != manifestMember {
		return nil, Manifest{}, fmt.Errorf("%w: first member is %q, want %q", ErrArchiveFormat, hdr.Name, manifestMember)
	}
	raw, err := io.ReadAll(io.LimitReader(tr, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return nil, Manifest{}, fmt.Errorf("%w: manifest exceeds bound", ErrArchiveFormat)
	}
	var m Manifest
	if definitions.DecodeStrict(raw, &m) != nil {
		return nil, Manifest{}, fmt.Errorf("%w: invalid manifest", ErrArchiveFormat)
	}
	if m.Format != ArchiveFormat && m.Format != UpgradeArchiveFormat {
		return nil, Manifest{}, fmt.Errorf("%w: unsupported format", ErrArchiveFormat)
	}
	if (m.Format == UpgradeArchiveFormat) != (m.Upgrade != nil) {
		return nil, Manifest{}, fmt.Errorf("%w: upgrade manifest binding missing or unexpected", ErrArchiveFormat)
	}
	if m.Upgrade != nil && (m.Upgrade.Validate() != nil || m.Upgrade.Engine != releaseidentity.Engine(m.Engine) || !m.Upgrade.CreatedAt.Equal(m.CreatedAt)) {
		return nil, Manifest{}, fmt.Errorf("%w: upgrade snapshot identity mismatch", ErrArchiveFormat)
	}

	switch m.Engine {
	case EngineSQLite, EnginePostgres:
	default:
		return nil, Manifest{}, fmt.Errorf("%w: engine %q", ErrArchiveFormat, m.Engine)
	}
	return tr, m, nil
}

// RestoreSQLite writes the archive's snapshot to path, which must not exist.
// The file is fully written and fsynced under a temporary name and then
// linked into place, so a crash mid-restore cannot leave a half-written
// database where a complete one is expected.
//
// mutate runs against the restored file BEFORE it is published, which is
// where the credential-epoch bump belongs: a restored datastore must never be
// reachable, even for an instant, in a state where its pre-restore bearer
// credentials still authenticate.
func RestoreSQLite(ctx context.Context, archive io.Reader, path string, mutate func(ctx context.Context, tx *sql.Tx) error) (Manifest, error) {
	return restoreSQLite(ctx, archive, path, mutate, defaultSQLiteRestoreOperations())
}

// ErrRestoreDurabilityUnconfirmed means the restored target was published but
// its directory durability could not be confirmed. The target and its recovery
// epoch changes are retained; callers must not roll forward or clean it up.
var ErrRestoreDurabilityUnconfirmed = errors.New("restored database published but durability unconfirmed")

type sqliteRestoreOperations struct {
	createTemp    func(string, string) (*os.File, error)
	closeFile     func(*os.File) error
	openDatabase  func(context.Context, string) (*sql.DB, error)
	closeDatabase func(*sql.DB) error
	fsyncFile     func(string) error
	syncDirectory func(string) error
	link          func(string, string) error
	remove        func(string) error
}

func defaultSQLiteRestoreOperations() sqliteRestoreOperations {
	return sqliteRestoreOperations{
		createTemp:    os.CreateTemp,
		closeFile:     func(file *os.File) error { return file.Close() },
		openDatabase:  openSQLiteRestore,
		closeDatabase: func(db *sql.DB) error { return db.Close() },
		fsyncFile:     fsyncFile,
		syncDirectory: filedurability.SyncDirectory,
		link:          os.Link,
		remove:        os.Remove,
	}
}

func restoreSQLite(ctx context.Context, archive io.Reader, path string, mutate func(ctx context.Context, tx *sql.Tx) error, operations sqliteRestoreOperations) (manifest Manifest, restoreErr error) {
	return restoreSQLitePlan(ctx, archive, path, upgradecompat.Plan{}, mutate, operations)
}

func RestoreUpgradeSQLite(ctx context.Context, archive io.Reader, path string, plan upgradecompat.Plan, mutate func(context.Context, *sql.Tx) error) (Manifest, error) {
	if !plan.Valid() {
		return Manifest{}, errors.New("upgrade restore requires a verified route")
	}
	return restoreSQLitePlan(ctx, archive, path, plan, mutate, defaultSQLiteRestoreOperations())
}

func restoreSQLitePlan(ctx context.Context, archive io.Reader, path string, plan upgradecompat.Plan, mutate func(context.Context, *sql.Tx) error, operations sqliteRestoreOperations) (manifest Manifest, restoreErr error) {
	return restoreSQLiteChecked(ctx, archive, path, plan, mutate, operations, true, nil)
}

func RestoreDataSQLite(ctx context.Context, archive io.Reader, path string, plan upgradecompat.Plan, mutate func(context.Context, *sql.Tx) error) (Manifest, error) {
	if !plan.Valid() {
		return Manifest{}, upgrade.ErrConflict
	}
	return restoreSQLiteChecked(ctx, archive, path, plan, mutate, defaultSQLiteRestoreOperations(), false, nil)
}

// RollbackUpgradeSQLite replaces the live database with the fenced snapshot in an
// authenticated upgrade archive. Only the rollback lock's admission reaches it. It
// skips credential invalidation on purpose: nothing was written since the snapshot.
func RollbackUpgradeSQLite(ctx context.Context, archive io.Reader, plan upgradecompat.Plan, admission upgrade.RollbackAdmission) (Manifest, error) {
	path, err := admission.Path()
	if err != nil || !plan.Valid() {
		return Manifest{}, errors.Join(upgrade.ErrConflict, err)
	}
	verify := func(ctx context.Context, tx *sql.Tx) error {
		state, err := upgrade.ReadSQLiteSnapshot(ctx, tx)
		if err != nil {
			return err
		}
		return admission.CheckRestored(state)
	}
	return restoreSQLiteChecked(ctx, archive, path, plan, verify, defaultSQLiteRestoreOperations(), true, &admission)
}

// RollbackUpgradePostgres empties the owned schema, replays the source migrations and
// imports the fenced snapshot, checking rule 3 inside the import transaction. It is
// several steps, not one transaction: the journal's "rolling-back" phase repeats it.
func RollbackUpgradePostgres(ctx context.Context, cfg Config, archive *backupreceipt.AuthenticatedArchive, plan upgradecompat.Plan, admission upgrade.RollbackAdmission, migrations embed.FS, directory string) error {
	if err := admission.ResetPostgres(ctx); err != nil {
		return err
	}
	if err := admission.ApplyRestoreSchema(ctx, plan, migrations, directory); err != nil {
		return err
	}
	authority, err := admission.ValidateRestoreDestination(ctx, archive, plan)
	if err != nil {
		return err
	}
	destination, err := OpenRestoreDestination(ctx, cfg, authority, archive, plan)
	if err != nil {
		return err
	}
	_, err = destination.RestorePostgres(ctx, func(ctx context.Context, tx pgx.Tx) error {
		state, err := upgrade.ReadPostgresSnapshot(ctx, tx)
		if err != nil {
			return err
		}
		return admission.CheckRestored(state)
	})
	return errors.Join(err, destination.Close())
}

// restoreSQLiteChecked publishes onto a missing target. With a rollback admission the
// target is the live database: it is removed, with its sidecars, just before publication.
func restoreSQLiteChecked(ctx context.Context, archive io.Reader, path string, plan upgradecompat.Plan, mutate func(context.Context, *sql.Tx) error, operations sqliteRestoreOperations, requireUpgradeReceipt bool, rollback *upgrade.RollbackAdmission) (manifest Manifest, restoreErr error) {
	tr, m, err := openArchive(archive)
	if err != nil {
		return Manifest{}, err
	}
	if !requireUpgradeReceipt && m.Upgrade != nil {
		return Manifest{}, errors.New("data-only restore requires an ordinary v1 archive")
	}
	if m.Engine != EngineSQLite {
		return Manifest{}, fmt.Errorf("%w: archive is %s, target is sqlite", ErrEngineMismatch, m.Engine)
	}
	if _, err := os.Stat(path); err == nil && rollback == nil {
		return Manifest{}, fmt.Errorf("%w: %s already exists", ErrTargetNotEmpty, path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Manifest{}, fmt.Errorf("store: check restore target: %w", err)
	}

	syncPaths, err := filedurability.DirectoryAncestry(filepath.Dir(path))
	if err != nil {
		return Manifest{}, fmt.Errorf("store: resolve restore destination: %w", err)
	}

	staging, err := createSQLiteRestoreStaging(path, operations)
	if err != nil {
		return Manifest{}, err
	}
	defer func() {
		if cleanupErr := staging.cleanup(); cleanupErr != nil {
			restoreErr = errors.Join(restoreErr, cleanupErr)
		}
	}()
	if err := extractMemberTo(tr, sqliteMember, staging.file, staging.database); err != nil {
		return Manifest{}, err
	}
	if err := staging.close(); err != nil {
		return Manifest{}, fmt.Errorf("store: write %s: %w", staging.database, err)
	}

	if plan.Valid() {
		if (requireUpgradeReceipt && m.Upgrade == nil) || (m.Upgrade != nil && matchUpgradePlan(*m.Upgrade, plan) != nil) {
			return Manifest{}, errors.New("upgrade restore archive source differs from verified route")
		}
		source, err := plan.SourceManifest(releaseidentity.SQLite)
		if err != nil {
			return Manifest{}, err
		}
		original := mutate
		mutate = func(ctx context.Context, tx *sql.Tx) error {
			actual, err := upgrade.InspectSQLiteSource(ctx, tx, source)
			if err != nil {
				return err
			}
			if actual.Source != plan.Source() || actual.SchemaDigest != plan.SourceSchemaDigest() {
				return upgrade.ErrConflict
			}
			if m.Upgrade != nil {
				if err := matchRestoredUpgradeSnapshot(actual, *m.Upgrade); err != nil {
					return err
				}
			}
			if original == nil {
				return errors.New("upgrade restore requires credential invalidation")
			}
			return original(ctx, tx)
		}
	}
	if mutate != nil {
		db, err := operations.openDatabase(ctx, staging.database)
		if err != nil {
			return Manifest{}, fmt.Errorf("store: open restored snapshot: %w", err)
		}
		mutateErr := mutateSQLiteRestore(ctx, db, mutate)
		closeErr := operations.closeDatabase(db)
		if mutateErr != nil {
			return Manifest{}, mutateErr
		}
		if closeErr != nil {
			return Manifest{}, fmt.Errorf("store: close restored snapshot: %w", closeErr)
		}
	}
	if err := operations.fsyncFile(staging.database); err != nil {
		return Manifest{}, err
	}
	if rollback != nil {
		if err := rollback.RemoveLive(operations.remove); err != nil {
			return Manifest{}, fmt.Errorf("store: remove the live database: %w", err)
		}
		// The removal must be durable before the link: a crash between them must not leave either file ambiguous.
		for _, directory := range syncPaths {
			if err := operations.syncDirectory(directory); err != nil {
				return Manifest{}, fmt.Errorf("store: sync directory %s after removing the live database: %w", directory, err)
			}
		}
	}
	// link(2), not rename(2): the not-exists check above raced everything that
	// happened since, and rename would silently overwrite a database created
	// in the meantime. Link fails on an existing target, which re-asserts
	// "must not exist" at the moment of publication. The staging name is
	// removed by the deferred cleanup.
	if err := operations.link(staging.database, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return Manifest{}, fmt.Errorf("%w: %s appeared during the restore", ErrTargetNotEmpty, path)
		}
		return Manifest{}, fmt.Errorf("store: publish restored database: %w", err)
	}
	for _, directory := range syncPaths {
		if err := operations.syncDirectory(directory); err != nil {
			return Manifest{}, fmt.Errorf("%w: %s (sync directory %s): %w", ErrRestoreDurabilityUnconfirmed, path, directory, err)
		}
	}
	return m, nil
}

// The staging connection is private to restore. It never constructs a runtime
// datastore or starts workers, and closes before the restored file is published.
func openSQLiteRestore(ctx context.Context, path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", SQLiteDSN(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func mutateSQLiteRestore(ctx context.Context, db *sql.DB, mutate func(context.Context, *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := mutate(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// sqliteRestoreStaging is one restore attempt's exclusively owned resource.
// Keeping the database and its SQLite sidecars together prevents cleanup from
// ever deriving or deleting another attempt's paths.
type sqliteRestoreStaging struct {
	database  string
	wal       string
	shm       string
	file      *os.File
	closeFile func(*os.File) error
	remove    func(string) error
}

func createSQLiteRestoreStaging(target string, operations sqliteRestoreOperations) (*sqliteRestoreStaging, error) {
	directory := filepath.Dir(target)
	pattern := filepath.Base(target) + ".restoring-*"
	f, err := operations.createTemp(directory, pattern)
	if err != nil {
		return nil, fmt.Errorf("store: create restore staging file: %w", err)
	}
	staging := &sqliteRestoreStaging{
		database:  f.Name(),
		wal:       f.Name() + "-wal",
		shm:       f.Name() + "-shm",
		file:      f,
		closeFile: operations.closeFile,
		remove:    operations.remove,
	}
	return staging, nil
}

func (s *sqliteRestoreStaging) close() error {
	if s.file == nil {
		return nil
	}
	file := s.file
	s.file = nil
	return s.closeFile(file)
}

// cleanup removes only paths derived from the exact file CreateTemp returned.
// SQLite normally checkpoints and removes its sidecars on close; explicit
// removal also covers failed opens and interrupted mutation attempts.
func (s *sqliteRestoreStaging) cleanup() error {
	var cleanupErrors []error
	if err := s.close(); err != nil {
		cleanupErrors = append(cleanupErrors, fmt.Errorf("close %s: %w", s.database, err))
	}
	for _, path := range []string{s.database, s.wal, s.shm} {
		if err := s.remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("remove %s: %w", path, err))
		}
	}
	if err := errors.Join(cleanupErrors...); err != nil {
		return fmt.Errorf("store: clean restore staging: %w", err)
	}
	return nil
}

// extractMemberTo walks the archive (already positioned past the manifest)
// to the named member and writes it out.
func extractMemberTo(tr *tar.Reader, member string, destination io.Writer, destinationPath string) error {
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%w: no %s member", ErrArchiveFormat, member)
		}
		if err != nil {
			return fmt.Errorf("%w: %v", ErrArchiveFormat, err)
		}
		if hdr.Name != member {
			continue
		}
		if _, err := io.Copy(destination, tr); err != nil {
			return fmt.Errorf("store: write %s: %w", destinationPath, err)
		}
		return nil
	}
}

func fsyncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("store: reopen for fsync: %w", err)
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		return fmt.Errorf("store: fsync restored database: %w", err)
	}
	return nil
}

func restorePostgresChecked(ctx context.Context, db *DB, archive io.Reader, plan upgradecompat.Plan, mutate func(context.Context, pgx.Tx) error, guard func(context.Context, pgx.Tx) error, owner func(context.Context) error, requireUpgradeReceipt bool) (Manifest, error) {
	if !plan.Valid() || guard == nil || owner == nil {
		return Manifest{}, upgrade.ErrConflict
	}
	tr, m, err := openArchive(archive)
	if err != nil {
		return Manifest{}, err
	}
	if !requireUpgradeReceipt && m.Upgrade != nil {
		return Manifest{}, errors.New("data-only restore requires an ordinary v1 archive")
	}
	if m.Engine != EnginePostgres {
		return Manifest{}, fmt.Errorf("%w: archive is %s, target is postgres", ErrEngineMismatch, m.Engine)
	}
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		return Manifest{}, fmt.Errorf("store: acquire connection for restore: %w", err)
	}
	defer conn.Release()

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return Manifest{}, fmt.Errorf("store: begin restore: %w", err)
	}
	defer tx.Rollback(ctx)
	if guard != nil {
		if err := guard(ctx, tx); err != nil {
			return Manifest{}, err
		}
	}

	if plan.Valid() {
		source, err := plan.SourceManifest(releaseidentity.Postgres)
		if err != nil {
			return Manifest{}, err
		}
		if (requireUpgradeReceipt && m.Upgrade == nil) || (m.Upgrade != nil && matchUpgradePlan(*m.Upgrade, plan) != nil) {
			return Manifest{}, errors.New("upgrade restore archive source differs from verified route")
		}
		if plan.Source().Genesis == "" {
			if err := upgrade.PreparePostgresRestoreControlSchema(ctx, tx, source, plan.SourceSchemaDigest()); err != nil {
				return Manifest{}, err
			}
		}
	}
	if guard != nil {
		actualTables, err := pgTableOrder(ctx, tx)
		if err != nil {
			return Manifest{}, err
		}
		archivedTables := slices.Clone(m.Tables)
		slices.Sort(actualTables)
		slices.Sort(archivedTables)
		if !slices.Equal(actualTables, archivedTables) {
			return Manifest{}, errors.New("restore archive table inventory differs from verified source schema")
		}
	}
	sequenceBounds, err := pgSequenceBounds(ctx, tx)
	if err != nil {
		return Manifest{}, err
	}
	if len(sequenceBounds) != len(m.Sequences) {
		return Manifest{}, errors.New("restore archive sequence inventory differs from target schema")
	}
	for name, value := range m.Sequences {
		bound, ok := sequenceBounds[name]
		if !ok {
			return Manifest{}, errors.New("restore archive sequence inventory differs from target schema")
		}
		if !validRestoredSequencePosition(bound, value) {
			return Manifest{}, fmt.Errorf("%w: sequence %q value is outside its safe restore range", ErrArchiveFormat, name)
		}
	}
	quoted := make([]string, 0, len(m.Tables))
	for _, t := range m.Tables {
		quoted = append(quoted, pgIdent(t))
	}
	// Lock first, THEN verify emptiness, THEN truncate — in that order and all
	// in this transaction. The caller's pre-migration emptiness check raced
	// everything since (a server booting against the same DSN could have
	// written rows), and a truncate that trusted it would silently destroy
	// that state. Under the lock the check cannot go stale before the
	// truncate acts on it.
	if _, err := tx.Exec(ctx, "LOCK TABLE "+strings.Join(quoted, ", ")+" IN ACCESS EXCLUSIVE MODE"); err != nil {
		return Manifest{}, fmt.Errorf("store: lock restore target: %w", err)
	}
	if err := assertOnlyMigrationSeeds(ctx, tx, m.Tables); err != nil {
		return Manifest{}, err
	}
	if _, err := tx.Exec(ctx, "TRUNCATE "+strings.Join(quoted, ", ")+" RESTART IDENTITY CASCADE"); err != nil {
		return Manifest{}, fmt.Errorf("store: clear restore target: %w", err)
	}

	// User triggers are OFF for the load, and only for the load. The audit
	// tables carry a BEFORE trigger that stamps recorded_at and a deferred
	// constraint trigger that owns commit_seq and REFUSES a supplied value —
	// both correct for a live append, both wrong for a restore, which must
	// replay history verbatim rather than re-timestamp it and re-number it.
	// Referential integrity is untouched: foreign keys are internal triggers,
	// which `DISABLE TRIGGER USER` does not reach, so the manifest's
	// parents-first order still has to be right.
	if err := setUserTriggers(ctx, tx, m.Tables, false); err != nil {
		return Manifest{}, err
	}
	loaded, err := copyMembersIn(ctx, tx, tr, m.Tables)
	if err != nil {
		return Manifest{}, err
	}
	if err := setUserTriggers(ctx, tx, m.Tables, true); err != nil {
		return Manifest{}, err
	}
	for _, table := range m.Tables {
		if !loaded[table] {
			return Manifest{}, fmt.Errorf("%w: manifest names table %q with no COPY member", ErrArchiveFormat, table)
		}
	}
	for name, value := range m.Sequences {
		if _, err := tx.Exec(ctx, "SELECT setval((quote_ident(current_schema()) || '.' || quote_ident($1))::regclass, $2, true)", name, value); err != nil {
			return Manifest{}, fmt.Errorf("store: restore sequence %s: %w", name, err)
		}
	}
	if plan.Valid() {
		source, err := plan.SourceManifest(releaseidentity.Postgres)
		if err != nil {
			return Manifest{}, err
		}
		actual, err := upgrade.InspectPostgresSource(ctx, tx, source)
		if err != nil {
			return Manifest{}, err
		}
		if actual.Source != plan.Source() || actual.SchemaDigest != plan.SourceSchemaDigest() {
			return Manifest{}, upgrade.ErrConflict
		}
		if m.Upgrade != nil {
			if err := matchRestoredUpgradeSnapshot(actual, *m.Upgrade); err != nil {
				return Manifest{}, err
			}
		}
	}
	if mutate != nil {
		if err := mutate(ctx, tx); err != nil {
			return Manifest{}, err
		}
	}
	if owner != nil {
		if err := owner(ctx); err != nil {
			return Manifest{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Manifest{}, fmt.Errorf("store: commit restore: %w", err)
	}
	return m, nil
}

// migrationSeededTables are the tables a fresh migration run leaves non-empty
// (singleton defaults). Every other table must be empty at the moment the
// restore truncates, or the truncate would be destroying real state rather
// than replacing seeds.
var migrationSeededTables = map[string]bool{
	"auth_instance_state": true,
	"key_generations":     true,
	"credential_policy":   true,
	// The instance's own opaque identity (#71) is minted BY THE MIGRATION,
	// deliberately: the only correct moment for it to exist is the moment the
	// schema does, and a boot mint site would have grown the system-proof
	// operation set that invariant 11 closes. So a freshly migrated target
	// carries exactly one of these rows, and it is a seed like the others.
	// The truncate replacing it with the archive's is right rather than
	// merely tolerable: a restore reconstitutes THAT instance, and a remote
	// that pinned the old identity must keep resolving to it.
	"instance_identity": true,
	// The disaster-recovery health row (#145) is seeded id=1 by the migration
	// like credential_policy: a freshly migrated restore target carries the
	// one default row, and the restore replaces it with the archive's.
	"backup_state": true,
	// The version table is populated by the RunUpTo that created this schema
	// moments ago; its rows are the migration run's own bookkeeping, not
	// instance state, and the truncate replaces them with the archive's.
	"goose_db_version": true,
	// `hikyo migrate` writes the minimum audit ages; every start rewrites them.
	"audit_prune_floor": true,
}

// assertOnlyMigrationSeeds re-verifies, under the restore's own table locks,
// that the target holds nothing but the rows the migrations seed.
func assertOnlyMigrationSeeds(ctx context.Context, tx pgx.Tx, tables []string) error {
	for _, table := range tables {
		if table == "auth_refusal_window" {
			occupied, err := pggen.New(tx).RestoreAuthRefusalSeedOccupied(ctx)
			if err != nil {
				return fmt.Errorf("store: check restore refusal seed: %w", err)
			}
			if occupied {
				return fmt.Errorf("%w: %s has pending refusal evidence", ErrTargetNotEmpty, table)
			}
			continue
		}
		if table == "ops_diagnostics" {
			// Only the migration's untouched public metadata row is replaceable.
			// A later escrow verification or reencrypt completion is real state.
			occupied, err := pggen.New(tx).RestoreDiagnosticsSeedOccupied(ctx)
			if err != nil {
				return fmt.Errorf("store: check restore diagnostics seed: %w", err)
			}
			if occupied {
				return fmt.Errorf("%w: %s has non-seed metadata", ErrTargetNotEmpty, table)
			}
			continue
		}
		if table == "developer_credential_policy" {
			occupied, err := pggen.New(tx).RestoreDeveloperPolicySeedOccupied(ctx)
			if err != nil {
				return fmt.Errorf("store: check restore developer policy seed: %w", err)
			}
			if occupied {
				return fmt.Errorf("%w: %s has non-seed policy", ErrTargetNotEmpty, table)
			}
			continue
		}
		if migrationSeededTables[table] {
			continue
		}
		var occupied bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+pgIdent(table)+")").Scan(&occupied); err != nil {
			return fmt.Errorf("store: check restore target %s: %w", table, err)
		}
		if occupied {
			return fmt.Errorf("%w: %s has rows", ErrTargetNotEmpty, table)
		}
	}
	return nil
}

// setUserTriggers flips every restored table's user triggers. It runs inside
// the restore transaction, so an aborted restore leaves them enabled.
func setUserTriggers(ctx context.Context, tx pgx.Tx, tables []string, enabled bool) error {
	action := "DISABLE"
	if enabled {
		action = "ENABLE"
	}
	for _, name := range tables {
		table := pgIdent(name)
		if _, err := tx.Exec(ctx, "ALTER TABLE "+table+" "+action+" TRIGGER USER"); err != nil {
			return fmt.Errorf("store: %s triggers on %s during restore: %w", strings.ToLower(action), table, err)
		}
	}
	return nil
}

func copyMembersIn(ctx context.Context, tx pgx.Tx, tr *tar.Reader, tables []string) (map[string]bool, error) {
	want := map[string]bool{}
	for _, t := range tables {
		want[t] = true
	}
	loaded := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return loaded, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrArchiveFormat, err)
		}
		table, ok := strings.CutPrefix(hdr.Name, pgMemberPrefix)
		if !ok {
			continue
		}
		if !want[table] {
			return nil, fmt.Errorf("%w: archive carries COPY member %q the manifest does not name", ErrArchiveFormat, table)
		}
		if _, err := tx.Conn().PgConn().CopyFrom(ctx, tr, "COPY "+pgIdent(table)+" FROM STDIN"); err != nil {
			return nil, fmt.Errorf("store: copy in %s: %w", table, err)
		}
		loaded[table] = true
	}
}

// pgIdent quotes an identifier. Every name reaching it comes from the
// catalogue or from a manifest this build wrote, but a backup file is
// operator-supplied input by the time it is read back.
func pgIdent(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
