package postgres

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/Hikyo-Org/hikyo/internal/dynamic"
)

func TestCanonicalDSNRejectsUnsafeOrigins(t *testing.T) {
	for _, origin := range []string{
		"",                                         // empty
		"https://db.example/app",                   // wrong scheme
		"postgres://db.example:5432/app",           // no user
		"postgres://u:p@db.example:5432/app",       // embedded password
		"postgres://u@db.example:5432",             // no database
		"postgres://u@:5432/app",                   // no host
		"postgres://u@db.example:5432/app?x=1&y=2", // extra query is fine? no: allowed, sslmode is added
	} {
		_, _, err := canonicalDSN(origin, "pw")
		// The last case (extra query) IS permitted; assert only the genuinely
		// unsafe ones fail. Recompute per-case.
		unsafe := origin == "" ||
			strings.HasPrefix(origin, "https://") ||
			!strings.Contains(origin, "@") ||
			strings.Contains(origin, ":p@") ||
			origin == "postgres://u@db.example:5432" ||
			origin == "postgres://u@:5432/app"
		if unsafe && err == nil {
			t.Errorf("canonicalDSN(%q) accepted an unsafe origin", origin)
		}
	}
}

func TestCanonicalDSNRejectsMultiHostOrigins(t *testing.T) {
	for _, origin := range []string{
		"postgres://u@h1:5432,h2:5432/db",
		"postgres://u@h1,h2:5432/db",
		"postgres://u@h1:5432:5433/db",
	} {
		if _, _, err := canonicalDSN(origin, "pw"); err == nil {
			t.Errorf("canonicalDSN(%q) accepted a multi-host origin", origin)
		}
		if _, err := New(Config{Origin: origin, Password: "pw", Deadline: time.Second}); err == nil {
			t.Errorf("New(%q) accepted a multi-host origin", origin)
		}
	}
}

func TestCanonicalDSNForcesVerifyFull(t *testing.T) {
	dsn, host, err := canonicalDSN("postgres://admin@db.example:5432/app", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if host != "db.example" {
		t.Errorf("host = %q, want db.example", host)
	}
	if !strings.Contains(dsn, "sslmode=verify-full") {
		t.Errorf("dsn %q does not force sslmode=verify-full", dsn)
	}
	if !strings.Contains(dsn, "admin:s3cret@") {
		t.Errorf("dsn %q did not inject the password", dsn)
	}
}

func TestClassifyExec(t *testing.T) {
	if err := classifyExec(nil); err != nil {
		t.Errorf("nil -> %v", err)
	}
	// A server-side error (PgError) is a DEFINITE refusal.
	pgErr := &pgconn.PgError{Code: "42704", Message: "role \"x\" does not exist"}
	if err := classifyExec(pgErr); !errors.Is(err, dynamic.ErrRefused) {
		t.Errorf("PgError -> %v, want ErrRefused", err)
	}
	// A connect failure passed through stays ErrUnreachable (definite).
	if err := classifyExec(dynamic.ErrUnreachable); !errors.Is(err, dynamic.ErrUnreachable) {
		t.Errorf("unreachable -> %v, want ErrUnreachable", err)
	}
	// A context/transport error after connect is AMBIGUOUS.
	if err := classifyExec(context.DeadlineExceeded); !errors.Is(err, dynamic.ErrAmbiguous) {
		t.Errorf("deadline -> %v, want ErrAmbiguous", err)
	}
}

func TestCreateRoleSQLIsInjectionSafe(t *testing.T) {
	pw, _ := dynamic.GeneratePassword()
	sql := createRoleSQL(dynamic.CreateRoleRequest{
		Name: "hikyo_dls0192abcd", Password: pw, GrantRole: "app_reader",
		ValidUntil: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	for _, want := range []string{
		`CREATE ROLE "hikyo_dls0192abcd" LOGIN PASSWORD '`,
		`VALID UNTIL '2030-01-02T03:04:05.000000Z'`,
		`IN ROLE "app_reader"`,
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("createRoleSQL missing %q in %q", want, sql)
		}
	}
	// The password is charset-validated upstream, but the literal is escaped
	// regardless: a grant role with a quote is doubled by pgx.Identifier, never
	// breaking out.
	evil := createRoleSQL(dynamic.CreateRoleRequest{Name: "hikyo_x", Password: pw, GrantRole: `a"; DROP ROLE hikyo_x; --`, ValidUntil: time.Now()})
	if strings.Contains(evil, `; DROP ROLE hikyo_x; --"`) && !strings.Contains(evil, `"a""; DROP ROLE hikyo_x; --"`) {
		t.Errorf("grant role identifier was not safely quoted: %q", evil)
	}
}

// Hikyo records expiries to the microsecond and promises the role lives at
// least that long, so VALID UNTIL must not drop the fraction.
func TestValidUntilKeepsRecordedPrecision(t *testing.T) {
	expiry := time.Date(2030, 1, 2, 3, 4, 5, 500000999, time.UTC)
	const want = `VALID UNTIL '2030-01-02T03:04:05.500000Z'`
	for _, sql := range []string{
		createRoleSQL(dynamic.CreateRoleRequest{Name: "hikyo_x", GrantRole: "app_reader", ValidUntil: expiry}),
		extendRoleSQL("hikyo_x", expiry),
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("missing %s in %q", want, sql)
		}
	}
}

func TestQuoteLiteralDoublesQuotes(t *testing.T) {
	if got := quoteLiteral("a'b"); got != "'a''b'" {
		t.Errorf("quoteLiteral(a'b) = %q, want 'a''b'", got)
	}
}

func TestNewRejectsWeakConfig(t *testing.T) {
	if _, err := New(Config{Origin: "postgres://u@h:5432/db", Password: "", Deadline: time.Second}); err == nil {
		t.Error("New accepted an empty password")
	}
	if _, err := New(Config{Origin: "postgres://u@h:5432/db", Password: "p", Deadline: 0}); err == nil {
		t.Error("New accepted a zero deadline")
	}
}

func TestNewBoundsPostgresWireMessageBody(t *testing.T) {
	provider, err := New(Config{Origin: "postgres://admin@db.example:5432/app", Password: "p", Deadline: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if provider.connConfig.BuildFrontend == nil {
		t.Fatal("provider does not install the bounded wire decoder")
	}
	message := []byte{'E', 0, 0, 0, 0}
	binary.BigEndian.PutUint32(message[1:], maxPostgresMessageBody+5)
	frontend := provider.connConfig.BuildFrontend(bytes.NewReader(message), io.Discard)
	_, err = frontend.Receive()
	var exceeded *pgproto3.ExceededMaxBodyLenErr
	if !errors.As(err, &exceeded) {
		t.Fatalf("oversized provider message = %v, want bounded-header rejection before reading body", err)
	}
	frontend = provider.connConfig.BuildFrontend(bytes.NewReader([]byte{'Z', 0, 0, 0, 5, 'I'}), io.Discard)
	if _, err := frontend.Receive(); err != nil {
		t.Fatalf("valid provider message refused: %v", err)
	}
}

func TestBoundedStatementUsesLessThanTheRemainingTime(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	got := boundedStatement(ctx, "CREATE ROLE x")
	var ms int
	if _, err := fmt.Sscanf(got, "SET statement_timeout = %d; CREATE ROLE x", &ms); err != nil {
		t.Fatalf("statement %q: %v", got, err)
	}
	if ms < 1 || ms > 3000 {
		t.Fatalf("statement_timeout = %dms, want a bound under three quarters of 4s", ms)
	}
	if got := boundedStatement(context.Background(), "CREATE ROLE x"); got != "CREATE ROLE x" {
		t.Fatalf("a context without a deadline changed the statement: %q", got)
	}
}
