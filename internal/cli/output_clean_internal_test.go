package cli

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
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
	if want := `no\x1b such\r key (name\u202e a\nb)`; refusal.Error() != want {
		t.Errorf("message = %q, want %q", refusal.Error(), want)
	}
	if want := "name\u202e a\nb"; refusal.Detail != want {
		t.Errorf("detail = %q, want %q", refusal.Detail, want)
	}
}

func TestTargetEchoCleansNames(t *testing.T) {
	r := Resolved{Values: map[Dimension]string{DimProject: "sh\x1bop"}, Sources: map[Dimension]Source{DimProject: "flag"}}
	if got, want := r.Echo(), `project=sh\x1bop (flag)`; got != want {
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
		{"C:\\users\tand\nmore"},
	}}
	for terminal, want := range map[bool]string{
		true:  "VALUE\na\\x1bb\\u202ec\\u009b\\rd\nGrüße 🎉 👨\u200d👩 one\r\ntwo\nC:\\users  and\nmore\n",
		false: "VALUE\na\x1bb\u202ec\u009b\rd\nGrüße 🎉 👨\u200d👩 one\r\ntwo\nC:\\users  and\nmore\n",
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

func TestOnlyTheJoinerInsideAnEmojiStays(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"emoji":     {"👩\u200d💻", "👩\u200d💻"},
		"unjoined":  {"👩💻", "👩💻"},
		"skin tone": {"👩🏽\u200d💻", "👩🏽\u200d💻"},
		"selector":  {"🏳\ufe0f\u200d🌈", "🏳\ufe0f\u200d🌈"},
		"ascii":     {"a\u200db", `a\u200db`},
		"letters":   {"é\u200db", `é\u200db`},
		"trailing":  {"👩\u200d", `👩\u200d`},
		"head":      {"🙂\u200d\u2194\ufe0f", "🙂\u200d\u2194\ufe0f"},
		"symbols":   {"★\u200d★", `★\u200d★`},
		"backslash": {`a\b C:\Temp`, `a\b C:\Temp`},
		"doubled":   {"👩\u200d\u200d💻", `👩\u200d\u200d💻`},
	} {
		if got := cleanName(tc.in); got != tc.want {
			t.Errorf("%s: cleaned = %q, want %q", name, got, tc.want)
		}
		if got := visibleControls(tc.in); got != tc.want {
			t.Errorf("%s: shown = %q, want %q", name, got, tc.want)
		}
		if again := cleanText(cleanName(tc.in)); again != tc.want {
			t.Errorf("%s: cleaned twice = %q, want %q", name, again, tc.want)
		}
	}
}

// Two names that differ only by a joiner must not read the same where a person
// picks between them.
func TestWizardChoicesAndManifestNamesStayDistinct(t *testing.T) {
	var out bytes.Buffer
	p := newTerminalPrompter(IO{Stdin: strings.NewReader("\n"), Stderr: &out})
	if _, err := p.Choose("pick", []string{"a\u200db", `a\u200db`, `a\b`, "👩\u200d💻"}, 0); err != nil {
		t.Fatal(err)
	}
	if want := "pick\n  1) a\\u200db\n  2) a\\\\u200db\n  3) a\\b\n  4) 👩\u200d💻\nchoice [1]: "; out.String() != want {
		t.Errorf("choices = %q, want %q", out.String(), want)
	}
	if quoteImportNames([]string{"👩\u200d💻"}) == quoteImportNames([]string{"👩💻"}) {
		t.Error("manifest names read the same")
	}
}

func TestOriginChipKeepsANameInsideItsQuotes(t *testing.T) {
	name := "Dana\\\"), manual(usr_9 \\\"Eve\x1b\n"
	got := renderOrigins([]apigen.GrantOrigin{{Kind: "manual", Subject: "usr_1"}}, map[string]*string{"usr_1": &name})
	if want := `manual(usr_1 "Dana\\\"), manual(usr_9 \\\"Eve\x1b\x0a")`; got != want {
		t.Errorf("chip = %s, want %s", got, want)
	}
}

func TestOnlyNamesDoubleATypedEscape(t *testing.T) {
	for in, want := range map[string]string{`\x1b`: `\\x1b`, `\u200d`: `\\u200d`, `\U000e0041`: `\\U000e0041`} {
		if got := cleanName(in); got != want {
			t.Errorf("name %q = %q, want %q", in, got, want)
		}
		if got := cleanText(in); got != in {
			t.Errorf("text %q = %q, want it unchanged", in, got)
		}
		if got := visibleControls(in); got != in {
			t.Errorf("value %q = %q, want it unchanged", in, got)
		}
	}
}

// Different names must never show the same. The token mix reaches the spelled
// out escape; the character mix covers every string up to four runes.
func TestCleanedNamesNeverCollide(t *testing.T) {
	for _, pair := range [][2]string{
		{"a\\\u200db", `a\u200db`},
		{"a\\\\\u200d", `a\\u200d`},
		{"a\u200d", `a\u200d`},
		{"a\tb", `a\tb`},
		{"a\nb", `a\nb`},
		{"a\tb", `a\x09b`},
	} {
		if first, second := cleanName(pair[0]), cleanName(pair[1]); first == second {
			t.Errorf("%q and %q both show as %q", pair[0], pair[1], first)
		}
	}
	for _, mix := range []struct {
		parts  []string
		length int
	}{
		{[]string{`\`, "\u200d", "u200d", "a"}, 5},
		{[]string{"a", "u", `\`, "\u200d", "\x1b", "x"}, 4},
		{[]string{`\`, "\t", "\n", "t", "n", "x09"}, 4},
	} {
		seen := map[string]string{}
		names := []string{""}
		for range mix.length {
			var longer []string
			for _, name := range names {
				for _, part := range mix.parts {
					longer = append(longer, name+part)
				}
			}
			names = longer
			for _, name := range names {
				shown := cleanName(name)
				if other, taken := seen[shown]; taken && other != name {
					t.Fatalf("%q and %q both show as %q", other, name, shown)
				}
				seen[shown] = name
			}
		}
	}
}
