package freetext

import "testing"

func TestPrintedCommandQuoting(t *testing.T) {
	for _, c := range []struct{ goos, in, want string }{
		{"linux", "plain-1", "plain-1"},
		{"linux", "my ctx", "'my ctx'"},
		{"linux", "a'b", `'a'"'"'b'`},
		{"linux", `C:\x`, `'C:\x'`},
		{"windows", "plain-1", "plain-1"},
		{"windows", "my ctx", `"my ctx"`},
		{"windows", `C:\proj\values.env`, `C:\proj\values.env`},
		{"windows", `C:\My Files\v.env`, `"C:\My Files\v.env"`},
		{"windows", "@name", `"@name"`},
		{"windows", "a&b|c>d^e'f", `"a&b|c>d^e'f"`},
		// cmd.exe and PowerShell read these differently, so none is printed.
		{"windows", `a"b`, ManualValue},
		{"windows", "a%PATH%", ManualValue},
		{"windows", "$(calc)", ManualValue},
		{"windows", "a`b", ManualValue},
		{"windows", "a!b", ManualValue},
		{"windows", "a\u201cb", ManualValue},
		{"windows", "a\nb", ManualValue},
		{"windows", `C:\My Files\`, ManualValue},
	} {
		if got := wordFor(c.goos, c.in); got != c.want {
			t.Errorf("wordFor(%s, %q) = %s, want %s", c.goos, c.in, got, c.want)
		}
	}
}
