package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

func TestRenderCleansControlCharactersInTableCells(t *testing.T) {
	var out bytes.Buffer
	table := cli.Table{Columns: []string{"ID", "NAME"}, Rows: [][]string{{"a1", "be\x1b[2Jfore\r\nafter\tend"}}}
	if err := cli.Render(&out, cli.FormatTable, table); err != nil {
		t.Fatal(err)
	}
	if want := "ID  NAME\na1  be[2Jforeafterend\n"; out.String() != want {
		t.Fatalf("table = %q, want %q", out.String(), want)
	}
}

func TestRenderKeepsStoredValuesExact(t *testing.T) {
	var out bytes.Buffer
	value := "-----BEGIN-----\r\n\tline\n-----END-----"
	table := cli.Table{Columns: []string{"KEY", "VALUE"}, Rows: [][]string{{"TLS\x1b_CERT", value}}, Verbatim: []string{"VALUE"}}
	if err := cli.Render(&out, cli.FormatTable, table); err != nil {
		t.Fatal(err)
	}
	// tabwriter itself treats the tabs and line breaks of a value as layout, as
	// it did before; what matters is that no byte of the value is dropped.
	for _, part := range []string{"TLS_CERT", "-----BEGIN-----\r\n", "line\n-----END-----"} {
		if !strings.Contains(out.String(), part) {
			t.Fatalf("table = %q, missing %q", out.String(), part)
		}
	}
}
