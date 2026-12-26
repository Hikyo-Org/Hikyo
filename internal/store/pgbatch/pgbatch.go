// Package pgbatch runs sqlc's :batchexec queries: many rows in one PostgreSQL
// round trip, each still its own statement in the caller's transaction.
package pgbatch

import (
	"context"
	"slices"
)

// maxRows bounds what one batch holds in memory and on the wire: at most 500
// values of schema.MaxValueBytes, 32 MiB. The default key limit
// (config.DefaultKeysPerProject) fits in a few batches, and a larger project
// only adds batches.
const maxRows = 500

// results is what every generated :batchexec query returns.
type results interface {
	Exec(func(int, error))
	Close() error
}

// Exec runs query for rows, in order, and returns the first failed row's
// error unwrapped, so callers map it as they map a single statement's. A
// failure aborts the transaction, so later rows never land.
func Exec[P any, R results](ctx context.Context, query func(context.Context, []P) R, rows []P) error {
	for chunk := range slices.Chunk(rows, maxRows) {
		batch := query(ctx, chunk)
		var failed error
		batch.Exec(func(_ int, err error) {
			if failed == nil {
				failed = err
			}
		})
		// The generated Exec drops the error of its own Close; a second Close
		// returns it.
		if err := batch.Close(); failed == nil {
			failed = err
		}
		if failed != nil {
			return failed
		}
	}
	return nil
}
