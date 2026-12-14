package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The site's CLI reference maps every command family the client help lists, so
// a new family cannot ship with only the generated help page describing it.
func TestCLIReferenceMapsEveryCommandFamily(t *testing.T) {
	t.Parallel()
	help, err := os.ReadFile(filepath.Join("testdata", "help.txt"))
	if err != nil {
		t.Fatal(err)
	}
	reference, err := os.ReadFile(filepath.Join("..", "..", "docs", "site", "src", "content", "docs", "docs", "cli-reference.mdx"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  hikyo ([a-z][a-z0-9-]*)`).FindAllStringSubmatch(string(help), -1) {
		family := m[1]
		if seen[family] {
			continue
		}
		seen[family] = true
		if !strings.Contains(string(reference), "`"+family+"`") && !strings.Contains(string(reference), "`"+family+" ") && !strings.Contains(string(reference), "hikyo "+family) {
			t.Errorf("docs/site/src/content/docs/docs/cli-reference.mdx does not mention the %s command family", family)
		}
	}
}
