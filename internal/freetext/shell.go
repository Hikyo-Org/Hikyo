package freetext

import (
	"runtime"
	"strings"
	"unicode"
)

// ShellQuote makes a value safe to paste into a printed command, in a POSIX
// shell or, on Windows, in cmd.exe and PowerShell. Endpoint strings are
// controlled by the IdP metadata and therefore untrusted; Go's %q uses double
// quotes, which would still expand `$()` in a POSIX shell.
func ShellQuote(value string) string { return quoteFor(runtime.GOOS, value) }

// ManualValue stands for a value the reader has to type. It holds no shell
// metacharacter: `<value>` would be a redirection in cmd.exe.
const ManualValue = "TYPE-THE-VALUE"

// quoteFor is ShellQuote for one platform. cmd.exe and PowerShell agree only
// inside double quotes, and only on text neither of them expands or ends the
// string at. Anything else becomes ManualValue.
func quoteFor(goos, value string) string {
	if goos != "windows" {
		return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
	}
	if value == "" || strings.ContainsAny(value, "\"%!$`\u201c\u201d\u201e") || strings.HasSuffix(value, `\`) ||
		strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return ManualValue
	}
	return `"` + value + `"`
}

// ShellWord quotes a value for a pasted command only when it needs it.
func ShellWord(v string) string { return wordFor(runtime.GOOS, v) }

func wordFor(goos, v string) string {
	plain := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-.:/@="
	// A leading `=` expands to a command path in zsh, so it is quoted too.
	quote := strings.HasPrefix(v, "=")
	if goos == "windows" {
		// A path separator is literal here, and a leading `@` splats in PowerShell.
		plain += `\`
		quote = strings.HasPrefix(v, "@")
	}
	if quote || strings.Trim(v, plain) != "" {
		return quoteFor(goos, v)
	}
	return v
}
