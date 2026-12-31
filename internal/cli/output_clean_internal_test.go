package cli

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// Every table that carries a stored value must say which of its columns does,
// or Render would clean the value.
func TestValueTablesMarkTheirStoredValueColumns(t *testing.T) {
	label := func(id string) string { return id }
	list := apigen.ValueList{Items: []apigen.ValueCell{{Name: "A"}}, Count: 1}
	for name, tc := range map[string]struct {
		table Table
		want  []string
	}{
		"values":   {valueTable(list), []string{"VALUE"}},
		"draft":    {cellTable(list.Items[0], &apigen.PendingDraft{}), []string{"VALUE", "DRAFT"}},
		"diff":     {diffTable(apigen.ValueDiff{}), []string{"LEFT", "RIGHT"}},
		"declare":  {declareTable(list, []string{"env_1"}, label, "v"), []string{"VALUE"}},
		"export":   {exportTable(apigen.ExportedValues{}), []string{"VALUE"}},
		"pattern":  {parameterTable(nil), []string{"PATTERN"}},
		"rollback": {rollbackTable(apigen.RollbackResult{}, label), []string{"BEFORE", "AFTER"}},
	} {
		if !slices.Equal(tc.table.Verbatim, tc.want) {
			t.Errorf("%s: verbatim columns = %v, want %v", name, tc.table.Verbatim, tc.want)
		}
		for _, column := range tc.want {
			if !slices.Contains(tc.table.Columns, column) {
				t.Errorf("%s: no column %q", name, column)
			}
		}
	}
}

// The text a person reads is cleaned; Error.Detail keeps what the server sent,
// because commands match on it.
func TestRefusalCleansMessageAndDetail(t *testing.T) {
	err := refusalFromResponse(http.StatusBadRequest, http.Header{},
		[]byte(`{"error":{"code":"bad_request","message":"no\u001b such\r key","detail":"name\u202e a\nb"}}`))
	var refusal *Error
	if !errors.As(err, &refusal) {
		t.Fatalf("error = %v, want a refusal", err)
	}
	if want := "no such key (name ab)"; refusal.Error() != want {
		t.Errorf("message = %q, want %q", refusal.Error(), want)
	}
	if want := "name\u202e a\nb"; refusal.Detail != want {
		t.Errorf("detail = %q, want %q", refusal.Detail, want)
	}
}

func TestTargetEchoCleansNames(t *testing.T) {
	r := Resolved{Values: map[Dimension]string{DimProject: "sh\x1bop"}, Sources: map[Dimension]Source{DimProject: "flag"}}
	if got, want := r.Echo(), "project=shop (flag)"; got != want {
		t.Errorf("echo = %q, want %q", got, want)
	}
}

func TestRenderShowsControlCharactersOfValuesOnATerminal(t *testing.T) {
	original := isTerminal
	t.Cleanup(func() { isTerminal = original })
	// One cell per row, so the column padding stays out of the comparison.
	table := Table{Columns: []string{"VALUE"}, Verbatim: []string{"VALUE"}, Rows: [][]string{
		{"a\x1bb\u202ec\u009b\rd"},
		{"Grüße 🎉 👨\u200d👩 one\r\ntwo"},
	}}
	for terminal, want := range map[bool]string{
		true:  "VALUE\na\\x1bb\\u202ec\\u009b\\rd\nGrüße 🎉 👨\u200d👩 one\r\ntwo\n",
		false: "VALUE\na\x1bb\u202ec\u009b\rd\nGrüße 🎉 👨\u200d👩 one\r\ntwo\n",
	} {
		isTerminal = func(io.Writer) bool { return terminal }
		var out bytes.Buffer
		if err := Render(&out, FormatTable, table); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Errorf("terminal=%v: table = %q, want %q", terminal, out.String(), want)
		}
	}
}
