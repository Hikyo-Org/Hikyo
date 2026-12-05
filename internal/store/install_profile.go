package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// InstallProfile is the install state migration 00100 recorded.
type InstallProfile struct {
	// Fresh is true for an install that had never been initialized when it
	// first ran this schema: new-install defaults apply to it.
	Fresh bool
	// RecordedAt is when the install first ran these rules, kept as a record.
	// Deadlines are fixed dates and do not depend on it.
	RecordedAt time.Time
}

// InstallProfile reads the recorded install state. Boot reads it before any
// request exists, and it addresses no tenant, so it takes no proof.
func (d *DB) InstallProfile(ctx context.Context) (InstallProfile, error) {
	var fresh bool
	var stamp string
	switch d.engine {
	case EnginePostgres:
		tx, err := d.BeginPostgres(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			return InstallProfile{}, fmt.Errorf("store: install profile: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		row, err := pggen.New(tx).InstallProfile(ctx)
		if err != nil {
			return InstallProfile{}, fmt.Errorf("store: install profile: %w", err)
		}
		fresh, stamp = row.FreshInstall, pgStoredStamp(row.InstallProfileAt)
	case EngineSQLite:
		tx, err := d.BeginSQLite(ctx, true)
		if err != nil {
			return InstallProfile{}, fmt.Errorf("store: install profile: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		row, err := sqlitegen.New(tx).InstallProfile(ctx)
		if err != nil {
			return InstallProfile{}, fmt.Errorf("store: install profile: %w", err)
		}
		fresh, stamp = row.FreshInstall == 1, row.InstallProfileAt.String
	default:
		return InstallProfile{}, fmt.Errorf("store: install profile: unknown engine %q", d.engine)
	}
	at, err := readStoredTime(stamp)
	if err != nil || at == nil {
		return InstallProfile{}, errors.Join(errors.New("store: install profile has no recorded time"), err)
	}
	return InstallProfile{Fresh: fresh, RecordedAt: *at}, nil
}
