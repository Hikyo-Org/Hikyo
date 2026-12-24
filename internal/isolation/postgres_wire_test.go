package isolation

import (
	"encoding/binary"
	"io"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

// postgresWire records what clients send to the test server. It counts what a
// network pays for: one round trip for each simple query or extended-protocol
// Sync, whatever the driver calls it.
type postgresWire struct {
	mu         sync.Mutex
	statements []string
	roundTrips int
}

type wireCost struct {
	transactions, roundTrips int
	statements               []string
}

// startPostgresWire routes every fixture opened later in this test through the
// recorder by replacing HIKYO_TEST_POSTGRES_DSN.
func startPostgresWire(t *testing.T) *postgresWire {
	t.Helper()
	dsn, err := url.Parse(postgresTestDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	w := &postgresWire{}
	dsn.Host = relayPostgres(t, dsn.Host, w.record, func(client io.Writer, upstream io.Reader) { _, _ = io.Copy(client, upstream) })
	t.Setenv("HIKYO_TEST_POSTGRES_DSN", dsn.String())
	return w
}

// record forwards one connection's messages until either side closes it.
func (w *postgresWire) record(upstream io.Writer, client io.Reader) {
	prepared := map[string]string{}
	portals := map[string]string{}
	for {
		var header [5]byte
		if _, err := io.ReadFull(client, header[:]); err != nil {
			return
		}
		size := binary.BigEndian.Uint32(header[1:])
		if size < 4 {
			return
		}
		body := make([]byte, size-4)
		if _, err := io.ReadFull(client, body); err != nil {
			return
		}
		fields := strings.SplitN(string(body), "\x00", 3)
		w.mu.Lock()
		switch header[0] {
		case 'Q':
			if fields[0] == "-- ping" { // the pool probing a connection that idled
				break
			}
			w.roundTrips++
			w.statements = append(w.statements, strings.Split(strings.TrimSuffix(fields[0], ";"), ";")...)
		case 'P':
			prepared[fields[0]] = fields[1]
		case 'B':
			portals[fields[0]] = prepared[fields[1]]
		case 'E':
			w.statements = append(w.statements, portals[fields[0]])
		case 'S':
			w.roundTrips++
		}
		w.mu.Unlock()
		if _, err := upstream.Write(slices.Concat(header[:], body)); err != nil {
			return
		}
	}
}

// measure returns what run costs. Nothing else may use the database meanwhile.
func (w *postgresWire) measure(run func()) wireCost {
	w.mu.Lock()
	w.statements, w.roundTrips = nil, 0
	w.mu.Unlock()
	run()
	w.mu.Lock()
	defer w.mu.Unlock()
	cost := wireCost{roundTrips: w.roundTrips, statements: slices.Clone(w.statements)}
	for _, statement := range w.statements {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(statement)), "BEGIN") {
			cost.transactions++
		}
	}
	return cost
}
