package cli

import (
	"encoding/json/jsontext"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"golang.org/x/term"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// The output grammar (api-cli-surface ADR § Output grammar).
//
// `table` is the default and is deterministic REGARDLESS OF TTY — scripts opt
// into `json` explicitly rather than having a machine format appear because
// stdout happened to be a pipe. Human-oriented table output is explicitly not
// frozen; `-o json` shapes are, with the same unknown-field rule the API
// carries.

// Format is the envelope selector for browse verbs.
type Format string

const (
	FormatTable Format = "table"
	FormatJSON  Format = "json"
)

// ParseFormat validates `-o`.
func ParseFormat(s string) (Format, error) {
	switch Format(s) {
	case FormatTable, FormatJSON:
		return Format(s), nil
	default:
		return "", failf(ExitUsage, "unknown output format %q: use table or json", s)
	}
}

// Table is a rendered result: a header plus rows, or a JSON document. Both
// come from the same value so the two formats cannot describe different
// things.
type Table struct {
	Columns []string
	Rows    [][]string
	// JSON is what `-o json` emits. It is the generated contract type, so the
	// machine shape is the API's shape rather than a hand-written echo of it.
	JSON any
	// Verbatim names the columns that hold stored values, which are not cleaned
	// (tabs and line breaks still act as table layout); a terminal gets them
	// with visible escapes. Every other cell is cleaned as a name.
	Verbatim []string
	// KeepBackslashes: a column belongs here if its cells already went through
	// cleanName or idWithName, or a user copies them and a backslash is literal
	// (values, claims, URIs, file paths, server messages).
	KeepBackslashes []string
}

// noteHistoryTruncated says on stderr that a listing left older finished rows out.
func noteHistoryTruncated(ios IO, truncated *bool, rows string) {
	if truncated != nil && *truncated {
		_, _ = fmt.Fprintf(ios.Stderr, "older %s are not listed; see the audit trail\n", rows)
	}
}

// Render writes the table in the requested format to stdout.
func Render(w io.Writer, format Format, t Table) error {
	if format == FormatJSON {
		return jsonwire.Encode(w, t.JSON, jsontext.WithIndent("  "))
	}
	terminal := isTerminal(w)
	tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
	if len(t.Columns) > 0 {
		fmt.Fprintln(tw, strings.Join(t.Columns, "\t"))
	}
	for _, row := range t.Rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			column := ""
			if i < len(t.Columns) {
				column = t.Columns[i]
			}
			// A line break would end the row, so a cleaned cell gets a space.
			switch {
			case slices.Contains(t.Verbatim, column):
				cells[i] = cell
				if terminal {
					cells[i] = visibleControls(cell)
				}
			case slices.Contains(t.KeepBackslashes, column):
				cells[i] = cleanText(lineBreaks.Replace(cell))
			default:
				cells[i] = cleanName(lineBreaks.Replace(cell))
			}
		}
		_, _ = fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	return tw.Flush()
}

var lineBreaks = strings.NewReplacer("\r\n", " ", "\n", " ")

// isTerminal is a variable so a test can stand in for a terminal.
var isTerminal = func(w io.Writer) bool {
	f, ok := w.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(int(f.Fd()))
}

// visibleControls is cleanText for a stored value: tabs and line breaks stay.
func visibleControls(value string) string {
	return replaceControls(value, func(i int, r rune) bool {
		return r == '\t' || r == '\n' || strings.HasPrefix(value[i:], "\r\n")
	})
}

// parseInterspersed parses a flag set that allows flags AFTER positional
// arguments.
//
// Go's flag package stops at the first non-flag argument, so `hikyo login
// <url> --local` would silently treat --local as a positional and the verb
// would refuse a spelling its own help advertises. The loop is the standard
// idiom: parse, take one positional, parse the rest.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, &Error{Code: ExitUsage, Err: err}
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}
