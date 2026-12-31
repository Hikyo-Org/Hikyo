package cli

import (
	"encoding/json/jsontext"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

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
	// with visible escapes. Every other cell is cleaned.
	Verbatim []string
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
			if i < len(t.Columns) && slices.Contains(t.Verbatim, t.Columns[i]) {
				cells[i] = cell
				if terminal {
					cells[i] = visibleControls(cell)
				}
			} else {
				// A line break would end the row, so it becomes a space.
				cells[i] = cleanName(strings.ReplaceAll(cell, "\n", " "))
			}
		}
		_, _ = fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	return tw.Flush()
}

// isTerminal is a variable so a test can stand in for a terminal.
var isTerminal = func(w io.Writer) bool {
	f, ok := w.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(int(f.Fd()))
}

// visibleControls writes control and invisible format characters as escapes.
// Tabs, line breaks and the joiner inside an emoji stay.
func visibleControls(value string) string {
	var b strings.Builder
	var previous rune
	for i, r := range value {
		keep := r == '\t' || r == '\n' || (r == '\r' && strings.HasPrefix(value[i:], "\r\n")) ||
			(r == '\u200d' && previous > unicode.MaxASCII)
		previous = r
		if keep || !unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			b.WriteRune(r)
			continue
		}
		quoted := strconv.QuoteRuneToASCII(r)
		b.WriteString(quoted[1 : len(quoted)-1])
	}
	return b.String()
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
