package cli

import (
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
