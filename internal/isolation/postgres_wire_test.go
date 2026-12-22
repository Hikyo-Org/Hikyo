package isolation

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

// postgresWire is a TCP relay in front of the test server that records what
// clients send. It counts what a network pays for: one round trip for each
// simple query or extended-protocol Sync, whatever the driver calls it.
type postgresWire struct {
	mu         sync.Mutex
	statements []string
	roundTrips int
}

type wireCost struct {
	transactions, statements, roundTrips int
	sql                                  []string
}

// startPostgresWire routes every fixture opened later in this test through the
// relay by replacing HIKYO_TEST_POSTGRES_DSN.
func startPostgresWire(t *testing.T) *postgresWire {
	t.Helper()
	dsn, err := url.Parse(postgresTestDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	upstream := dsn.Host
	if dsn.Port() == "" {
		upstream = net.JoinHostPort(dsn.Hostname(), "5432")
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	dsn.Host = listener.Addr().String()
	query := dsn.Query()
	query.Set("sslmode", "disable") // the relay reads the client's messages
	dsn.RawQuery = query.Encode()
	t.Setenv("HIKYO_TEST_POSTGRES_DSN", dsn.String())

	w := &postgresWire{}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", upstream)
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() { _, _ = io.Copy(client, server); _ = client.Close() }()
			go func() { _ = w.relay(client, server); _ = server.Close() }()
		}
	}()
	return w
}

func (w *postgresWire) relay(client io.Reader, server io.Writer) error {
	// The startup message, or a cancel request, has no type byte.
	if _, err := forwardMessage(client, server, nil); err != nil {
		return err
	}
	prepared := map[string]string{}
	portals := map[string]string{}
	for {
		var kind [1]byte
		if _, err := io.ReadFull(client, kind[:]); err != nil {
			return err
		}
		body, err := forwardMessage(client, server, kind[:])
		if err != nil {
			return err
		}
		fields := strings.SplitN(string(body), "\x00", 3)
		w.mu.Lock()
		switch kind[0] {
		case 'Q':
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
	}
}

// forwardMessage relays one length-prefixed message after its type byte.
func forwardMessage(client io.Reader, server io.Writer, kind []byte) ([]byte, error) {
	var length [4]byte
	if _, err := io.ReadFull(client, length[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(length[:])
	if size < 4 {
		return nil, errors.New("postgres wire: short message")
	}
	body := make([]byte, size-4)
	if _, err := io.ReadFull(client, body); err != nil {
		return nil, err
	}
	_, err := server.Write(slices.Concat(kind, length[:], body))
	return body, err
}

// measure returns what run costs. Nothing else may use the database meanwhile.
func (w *postgresWire) measure(run func()) wireCost {
	w.mu.Lock()
	w.statements, w.roundTrips = nil, 0
	w.mu.Unlock()
	run()
	w.mu.Lock()
	defer w.mu.Unlock()
	cost := wireCost{statements: len(w.statements), roundTrips: w.roundTrips, sql: slices.Clone(w.statements)}
	for _, statement := range w.statements {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(statement)), "BEGIN") {
			cost.transactions++
		}
	}
	return cost
}
