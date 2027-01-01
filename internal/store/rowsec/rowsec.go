// Package rowsec decides which rows a PostgreSQL statement may see under the
// row-level security policies of migration 00113 (tenant-isolation ADR
// § Amendment: row-level security as a second layer). store.PostgresTransaction
// applies the decision. A missing org is an error here, because in the database
// it would silently hide every row.
package rowsec

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

// Tables lists the tables that carry a policy, in byte order.
var Tables = []string{"audit_tenant_events", "keys", "pending_changes", "personal_values", "snapshot_entries", "snapshots", "value_entries"}

// AllRows pins the queries that see every org's rows: instance-wide sweeps and
// totals, one person's rows in every org, and the configuration binding, a single
// row that supplies the org itself. A test requires a reviewed annotation in
// annotated_queries.json for each of them.
var AllRows = map[string]bool{
	"ClearPersonalSuspensionForOwner":    true,
	"DeletePersonalValuesForOwner":       true,
	"GetSelfConfigPreviousRevision":      true,
	"InsertSelfConfigJob":                true,
	"ListEligibleSnapshotPayloads":       true,
	"ListExpiredTenantAuditUnits":        true,
	"ListPersonalValueOwners":            true,
	"ListPersonalValuesForRetention":     true,
	"PrivacyAuditTenant":                 true,
	"RecordPersonalValueNoticesForOwner": true,
	"RecoverSelfConfigTarget":            true,
	"SampleSecretValueEntry":             true,
	"SumSnapshotPayloadByProject":        true,
	"SumValuePayloadByProject":           true,
}

// SetScope selects the visible rows until the transaction ends. Its arguments
// are Scope.Mode and Scope.Org.
const SetScope = "SELECT pg_catalog.set_config('hikyo.mode', $1, true), pg_catalog.set_config('hikyo.org', $2, true)"

// Scope is one org, or every row. The zero Scope sees nothing.
type Scope struct{ Mode, Org string }

// Every is the all-rows scope.
var Every = Scope{Mode: "bypass"}

type orgKey struct{}

// InOrg names the org for the statements run with the returned context. The org
// comes from a verified proof, a resolved scope or a claimed job.
func InOrg[T ~string](ctx context.Context, org T) context.Context {
	return context.WithValue(ctx, orgKey{}, string(org))
}

// Org returns the org set by InOrg, or "".
func Org(ctx context.Context) string {
	org, _ := ctx.Value(orgKey{}).(string)
	return org
}

// InProofOrg is InOrg for a repository. A proof without an org keeps the org the
// caller named for the row it works on; a proof with one never yields to it.
func InProofOrg(ctx context.Context, org string) (context.Context, error) {
	named := Org(ctx)
	switch {
	case org == "" || named == org:
		return ctx, nil
	case named != "":
		return nil, errors.New("rowsec: the statement names another org than its proof")
	}
	return InOrg(ctx, org), nil
}

// Strict makes a missing org an error on connections that policies do not bind
// too, so the ordinary test suites find it. Set only by tests.
var Strict atomic.Bool

var protected = regexp.MustCompile(`(?i)(?:^|[^\w.])(?:"?public"?\s*\.\s*"?)?(?:` + strings.Join(Tables, "|") + `)(?:\W|$)`)

// A name in a comment or a string literal, as in a catalog lookup, is not a table.
var ignored = regexp.MustCompile(`'(?:[^']|'')*'|--[^\n]*`)

// Quoting that ignored does not parse. Such a statement is matched as it is: a name
// in a comment then asks for an org too, which is an error and not a silent miss.
var otherQuoting = regexp.MustCompile(`(?i)/\*|\$\w*\$|\bE'|"`)

// Touches reports whether a statement names a protected table.
func Touches(sql string) bool {
	if !otherQuoting.MatchString(sql) {
		sql = ignored.ReplaceAllString(sql, "''")
	}
	return protected.MatchString(sql)
}

// touched caches Touches for generated queries, which are a fixed set.
var touched sync.Map

// For returns the scope a statement needs. ok is false when it touches no
// protected table and runs in any scope.
func For(ctx context.Context, sql string) (scope Scope, ok bool, err error) {
	header, generated := strings.CutPrefix(sql, "-- name: ")
	name, _, _ := strings.Cut(header, " ")
	if !generated {
		name = "unnamed statement"
		ok = Touches(sql)
	} else if known, found := touched.Load(sql); found {
		ok = known == true
	} else {
		ok = Touches(sql)
		touched.Store(sql, ok)
	}
	switch org := Org(ctx); {
	case !ok:
		return Scope{}, false, nil
	case generated && AllRows[name]:
		return Every, true, nil
	case org == "":
		return Scope{}, false, fmt.Errorf("rowsec: %s reads or writes a protected table without an org", name)
	default:
		return Scope{Org: org}, true, nil
	}
}
