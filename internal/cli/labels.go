package cli

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// idWithName renders "id (name)" for a human table. The ID stays in the cell so
// a script can still cut it; a missing or redundant name leaves the bare ID.
// Names are other people's input, so what a terminal would act on is escaped:
// a newline or escape in a name must not forge a row in an audit or grant table.
func idWithName(id string, name *string) string {
	if name == nil {
		return id
	}
	clean := cleanName(*name)
	if clean == "" || clean == id {
		return id
	}
	return id + " (" + clean + ")"
}

// cleanName is for display only: a comparison or a request uses the original.
// It takes a name as stored, once: backslashes before x, u, U or a character that
// gets escaped are doubled, so typed text never reads as an escape. An escape
// then follows an odd number of backslashes, typed text an even number. Controls
// are written as \x.. so that a typed \t or \n is not one of the escapes.
func cleanName(name string) string {
	return cleanText(shortControls.Replace(typedEscapes.ReplaceAllString(name, "${1}${1}${2}")))
}

var shortControls = strings.NewReplacer("\a", `\x07`, "\b", `\x08`, "\t", `\x09`, "\n", `\x0a`, "\v", `\x0b`, "\f", `\x0c`, "\r", `\x0d`)

var typedEscapes = regexp.MustCompile(`(\\+)([xuU\p{Cc}\p{Cf}\p{Zl}\p{Zp}])`)

// cleanText is cleanName for text that may already hold escapes, such as a
// table cell or a server message. Cleaning it again changes nothing.
func cleanText(text string) string {
	return replaceControls(text, func(int, rune) bool { return false })
}

// replaceControls writes every control, invisible format and line separator
// character as an escape, unless keep says otherwise, so none of them is left
// out. A backslash is printable and stays as it is. The joiner inside an emoji
// sequence stays.
func replaceControls(value string, keep func(i int, r rune) bool) string {
	var b strings.Builder
	var base rune // the last rune that is not a skin tone or presentation selector
	for i, r := range value {
		joiner := false
		if r == '\u200d' {
			next, _ := utf8.DecodeRuneInString(value[i+utf8.RuneLen(r):])
			joiner = emoji(base) && emoji(next)
		}
		if r != '\ufe0f' && (r < 0x1f3fb || r > 0x1f3ff) {
			base = r
		}
		// Cf covers the direction controls and zero-width characters; Zl and Zp break lines.
		if joiner || !unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) || keep(i, r) {
			b.WriteRune(r)
			continue
		}
		quoted := strconv.QuoteRuneToASCII(r)
		b.WriteString(quoted[1 : len(quoted)-1])
	}
	return b.String()
}

// emoji reports a rune that a joined emoji sequence is built from: the emoji
// planes, and the few older symbols that Unicode's joined sequences use.
func emoji(r rune) bool {
	return (r >= 0x1f300 && r <= 0x1faff && unicode.Is(unicode.So, r)) ||
		strings.ContainsRune("\u2194\u2195\u2620\u2640\u2642\u2695\u2696\u26a7\u26d3\u26f9\u2708\u2744\u2764\u27a1\u2b1b", r)
}

// lazyLabeler returns a function that labels an ID as "id (name)" from a name
// map fetched at most once, on the first label asked for. Naming is a courtesy:
// a failed fetch (nil map) leaves the bare ID and never fails the command, and
// JSON output never fetches, since it must stay the API's shape.
func lazyLabeler(format Format, fetch func() map[string]string) func(id string) string {
	if format == FormatJSON {
		return func(id string) string { return id }
	}
	var names map[string]string
	loaded := false
	return func(id string) string {
		if !loaded {
			loaded = true
			names = fetch()
		}
		name := names[id]
		return idWithName(id, &name)
	}
}

// environmentLabeler labels environment IDs with the project's environment names.
// A machine credential gets the bare ID: a publish-only CI principal may not read
// the list, and its courtesy lookup would add a grant.denied to every run.
func environmentLabeler(ctx context.Context, client *Client, projectBase string, format Format) func(id string) string {
	return lazyLabeler(format, func() map[string]string {
		if client.machine {
			return nil
		}
		var list apigen.EnvironmentList
		if err := client.Do(ctx, http.MethodGet, projectBase+"/environments", nil, &list); err != nil {
			return nil
		}
		names := make(map[string]string, len(list.Items))
		for _, env := range list.Items {
			names[env.Id] = env.Name
		}
		return names
	})
}
