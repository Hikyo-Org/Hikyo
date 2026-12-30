package cli

import (
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

func TestDeprecationHelpersWarnAndStrip(t *testing.T) {
	yes := true
	var out strings.Builder
	items := []apigen.ExportedValue{{Name: "OLD_B", Deprecated: &yes}, {Name: "NEW"}, {Name: "OLD_A", Deprecated: &yes}}
	warnExportedDeprecations(&out, items)
	warnDeliveredDeprecations(&out, []apigen.DeliveredKey{{Name: "OLD_C", Deprecated: &yes}, {Name: "NEW"}})
	for _, want := range []string{"deprecated key(s): OLD_A, OLD_B (", "deprecated key(s): OLD_C ("} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("warnings %q miss %q", out.String(), want)
		}
	}
	if items[0].Deprecated != nil || items[2].Deprecated != nil {
		t.Error("the flag stayed in the export output")
	}
}
