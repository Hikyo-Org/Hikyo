// Command lintvet is the repository's analyzer set as a go vet tool:
//
//	go vet -vettool=$(which lintvet) ./...
//
// It is run only through the driver test in internal/lint, which builds it and
// runs it once per analysis context (lint-analysis driver ADR). The driver
// decodes `go vet -json` and separates the reserved summary diagnostics
// (target presence, redaction pins) from findings; in text mode those summaries
// print as ordinary findings, so do not run the tool by hand. An analyzer that
// reads declared inputs also needs -<analyzer>.root and -<analyzer>.inputs (the
// repository root and the digest of its declared inputs); the driver passes
// them, and the analyzer refuses to run without them.
package main

import (
	"encoding/json/v2"
	"flag"
	"fmt"
	"os"
	"slices"

	"golang.org/x/tools/go/analysis/unitchecker"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/lint"
)

func main() {
	if slices.Equal(os.Args[1:], []string{"-flags"}) {
		if err := printFlags(); err != nil {
			fmt.Fprintln(os.Stderr, "lintvet:", err)
			os.Exit(1)
		}
		return
	}
	unitchecker.Main(lint.Analyzers()...)
}

// toolFlag is one entry of the answer to go vet's -flags query.
type toolFlag struct {
	Name  string
	Bool  bool
	Usage string
}

// printFlags lists the flags the driver passes. unitchecker's own list adds
// -tags, which it ignores: go vet puts each listed flag it is given into its
// cache key, so a context with a build tag would vet again every package the tag
// leaves alone.
func printFlags() error {
	flags := []toolFlag{{Name: "json", Bool: true, Usage: "emit JSON output"}}
	for _, a := range lint.Analyzers() {
		flags = append(flags, toolFlag{Name: a.Name, Bool: true, Usage: "enable only " + a.Name})
		a.Flags.VisitAll(func(f *flag.Flag) {
			b, ok := f.Value.(interface{ IsBoolFlag() bool })
			flags = append(flags, toolFlag{Name: a.Name + "." + f.Name, Bool: ok && b.IsBoolFlag(), Usage: f.Usage})
		})
	}
	return json.MarshalWrite(os.Stdout, flags, jsonwire.Stable)
}
