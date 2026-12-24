package service

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

// roundTripTracer counts how often a PostgreSQL client waits for the server:
// once per statement and once per batch, however many rows the batch carries.
type roundTripTracer struct{ trips atomic.Int64 }

func (r *roundTripTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	r.trips.Add(1)
	return ctx
}
func (*roundTripTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (r *roundTripTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	r.trips.Add(1)
	return ctx
}
func (*roundTripTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*roundTripTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func importAll(t testing.TB, f deliveryPollFixture) {
	t.Helper()
	overwrite := make([]string, len(f.entries))
	for i, entry := range f.entries {
		overwrite[i] = entry.Key
	}
	result, err := f.values.Import(t.Context(), f.admin, f.scope, ImportRequest{Entries: f.entries, Overwrite: overwrite})
	if err != nil || len(result.Imported) != len(f.entries) {
		t.Fatalf("import: imported=%d err=%v", len(result.Imported), err)
	}
}

// A changed poll and an import write several rows per key. On PostgreSQL those
// rows travel in batches, so neither may wait for the server once per key.
func TestPostgresRoundTripsDoNotGrowPerKey(t *testing.T) {
	trips := map[string][]int64{}
	for _, keys := range []int{20, 60} {
		t.Run(fmt.Sprintf("keys=%d", keys), func(t *testing.T) {
			tracer := &roundTripTracer{}
			cfg := selfConfigPostgres(t)
			cfg.PostgresTracer = tracer
			f := newDeliveryPollFixture(t, cfg, keys, keys*64)
			cases := deliveryPollCases(t, f)
			before, _ := deliveryPollCursors(t, f, cases)
			measure := func(name string, run func()) {
				run() // warm the statement and key caches
				start := tracer.trips.Load()
				run()
				trips[name] = append(trips[name], tracer.trips.Load()-start)
			}
			measure("changed poll", func() {
				out, err := f.svc.Fetch(t.Context(), cases[0].bearer, f.scope, before[0], cases[0].options)
				checkDeliveryPoll(t, out, err, cases[0], false)
			})
			measure("import", func() { importAll(t, f) })
		})
	}
	for name, got := range trips {
		t.Logf("%s: %v round trips at 20 and 60 keys", name, got)
		if len(got) == 2 && got[0] != got[1] {
			t.Errorf("%s round trips grow with the key count: %v at 20 and 60 keys", name, got)
		}
	}
}

// CI benchmark smoke and CodSpeed do not provision PostgreSQL, so this runs only
// where HIKYO_TEST_POSTGRES_DSN is set. SQLite imports have their own benchmark.
func BenchmarkPostgresImportOverwrite(b *testing.B) {
	if os.Getenv("HIKYO_TEST_POSTGRES_DSN") == "" {
		b.Skip("optional PostgreSQL benchmark: HIKYO_TEST_POSTGRES_DSN not set")
	}
	for _, keys := range []int{100, 1000} {
		b.Run(fmt.Sprintf("keys=%d", keys), func(b *testing.B) {
			tracer := &roundTripTracer{}
			cfg := selfConfigPostgres(b)
			cfg.PostgresTracer = tracer
			f := newDeliveryPollFixture(b, cfg, keys, keys*64)
			importAll(b, f)
			start := tracer.trips.Load()
			b.ReportAllocs()
			for b.Loop() {
				importAll(b, f)
			}
			b.ReportMetric(float64(tracer.trips.Load()-start)/float64(b.N), "round-trips/op")
		})
	}
}
