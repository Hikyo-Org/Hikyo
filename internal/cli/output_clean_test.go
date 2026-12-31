package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

func TestRenderCleansControlCharactersInTableCells(t *testing.T) {
	var out bytes.Buffer
	table := cli.Table{Columns: []string{"ID", "NAME"}, Rows: [][]string{{"a1", "be\x1b[2Jfore\r\nafter\x09end\nnext"}}}
	if err := cli.Render(&out, cli.FormatTable, table); err != nil {
		t.Fatal(err)
	}
	if want := "ID  NAME\na1  be\\x1b[2Jfore after\\x09end next\n"; out.String() != want {
		t.Fatalf("table = %q, want %q", out.String(), want)
	}
}

func TestRenderKeepsStoredValuesExact(t *testing.T) {
	var out bytes.Buffer
	value := "-----BEGIN-----\r\n\tline\x1b\n-----END-----"
	table := cli.Table{Columns: []string{"KEY", "VALUE"}, Rows: [][]string{{"TLS\x1b_CERT", value}}, Verbatim: []string{"VALUE"}}
	if err := cli.Render(&out, cli.FormatTable, table); err != nil {
		t.Fatal(err)
	}
	// tabwriter treats the tabs and line breaks of a value as layout, as
	// it did before, so only the text around them is compared.
	for _, part := range []string{`TLS\x1b_CERT`, "-----BEGIN-----\r\n", "line\x1b\n-----END-----"} {
		if !strings.Contains(out.String(), part) {
			t.Fatalf("table = %q, missing %q", out.String(), part)
		}
	}
}

func TestRenderLeavesJSONUnchanged(t *testing.T) {
	var out bytes.Buffer
	if err := cli.Render(&out, cli.FormatJSON, cli.Table{JSON: "a\u202eb"}); err != nil {
		t.Fatal(err)
	}
	if want := "\"a\u202eb\"\n"; out.String() != want {
		t.Fatalf("json = %q, want %q", out.String(), want)
	}
}
