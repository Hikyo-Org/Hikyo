package lint

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// sqlc 1.31 writes interface{} and 1.32 writes any, the same type.
func TestGeneratedContractsReadBothEmptyInterfaceSpellings(t *testing.T) {
	const template = `package sqlitegen
const listKeys = "SELECT id, seen_at FROM keys WHERE org_id=?1 AND id IN (/*SLICE:ids*/?)"
type ListKeysParams struct { ChainOrg EMPTY; Ids []string }
type ListKeysRow struct { ID string; SeenAt EMPTY }
func (q *Queries) ListKeys(ctx context.Context, arg ListKeysParams) ([]ListKeysRow, error) {
	query := listKeys
	var queryParams []EMPTY
	queryParams = append(queryParams, arg.ChainOrg)
	if len(arg.Ids) > 0 {
		for _, v := range arg.Ids {
			queryParams = append(queryParams, v)
		}
		query = strings.Replace(query, "/*SLICE:ids*/?", strings.Repeat(",?", len(arg.Ids))[1:], 1)
	} else {
		query = strings.Replace(query, "/*SLICE:ids*/?", "NULL", 1)
	}
	rows, err := q.db.QueryContext(ctx, query, queryParams...)
	_ = rows
	_ = err
}
const putKey = "INSERT INTO keys (id) VALUES (?1)"
func (q *Queries) PutKey(ctx context.Context, any string) error { _, err := q.db.ExecContext(ctx, putKey, any); return err }
`
	read := func(t *testing.T, source string) (map[string]generatedContract, error) {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "queries.sql.go"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		return readGeneratedContracts(osSource{}, dir, "sqlite")
	}
	var spellings []map[string]generatedContract
	for _, empty := range []string{"interface{}", "any"} {
		t.Run(empty, func(t *testing.T) {
			source := strings.ReplaceAll(template, "EMPTY", empty)
			contracts, err := read(t, source)
			if err != nil {
				t.Fatal(err)
			}
			list := contracts["ListKeys"]
			if !list.BindSitesKnown || !slices.Equal(list.BindSites, []string{"Org", "Ids"}) {
				t.Fatalf("slice bind sites = %v, known %t", list.BindSites, list.BindSitesKnown)
			}
			// A value named any is not the type.
			if put := contracts["PutKey"]; !slices.Equal(put.BindSites, []string{"Any"}) {
				t.Fatalf("bind sites of a parameter named any = %v", put.BindSites)
			}
			spellings = append(spellings, contracts)

			// Another element type is not the canonical rewrite, so it has no contract.
			bad := strings.Replace(source, "var queryParams []"+empty, "var queryParams []fmt.Stringer", 1)
			contracts, err = read(t, bad)
			if err != nil {
				t.Fatal(err)
			}
			findings := compareQueryContracts("ListKeys", Query{}, Query{}, contracts["ListKeys"], list)
			if !slices.ContainsFunc(findings, func(f string) bool { return strings.Contains(f, "has no generated bind-site contract") }) {
				t.Fatalf("missing contract accepted: %q", findings)
			}
		})
	}
	if len(spellings) == 2 && !reflect.DeepEqual(spellings[0], spellings[1]) {
		t.Fatalf("spellings differ:\n%+v\n%+v", spellings[0], spellings[1])
	}
	t.Run("redeclared any", func(t *testing.T) {
		if _, err := read(t, "package sqlitegen\ntype any = string\n"); err == nil {
			t.Fatal("a redeclared any was read as interface{}")
		}
	})
}
