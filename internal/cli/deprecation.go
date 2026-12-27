package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// Deprecation is a warning for the person running the command, so it goes to
// stderr and the flag is stripped from whatever is rendered or injected.

func warnDeprecated(stderr io.Writer, names []string) {
	if len(names) == 0 {
		return
	}
	slices.Sort(names)
	_, _ = fmt.Fprintf(stderr, "warning: deprecated key(s) in use: %s (see `hikyo key show` for the note)\n", strings.Join(names, ", "))
}

func warnDeliveredDeprecations(stderr io.Writer, keys []apigen.DeliveredKey) {
	var names []string
	for _, key := range keys {
		if key.Deprecated != nil && *key.Deprecated {
			names = append(names, key.Name)
		}
	}
	warnDeprecated(stderr, names)
}

func warnExportedDeprecations(stderr io.Writer, items []apigen.ExportedValue) {
	var names []string
	for i := range items {
		if items[i].Deprecated != nil && *items[i].Deprecated {
			names = append(names, items[i].Name)
		}
		items[i].Deprecated = nil
	}
	warnDeprecated(stderr, names)
}

func warnListedDeprecations(stderr io.Writer, items []apigen.ValueCell) {
	var names []string
	for i := range items {
		if items[i].Deprecated != nil && *items[i].Deprecated {
			names = append(names, items[i].Name)
		}
		items[i].Deprecated = nil
	}
	warnDeprecated(stderr, names)
}
