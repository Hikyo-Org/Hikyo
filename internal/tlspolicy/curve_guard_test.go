package tlspolicy

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Go's default group list contains X25519MLKEM768. Any code that sets its own
// list can silently remove it, including on third-party hops that stay compat,
// so only this package may set one.
func TestOnlyThisPackageSetsCurvePreferences(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if name := entry.Name(); name == "testdata" || name == "tlspolicy" || name == "tlstest" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(source), "CurvePreferences") {
				t.Errorf("%s sets or names CurvePreferences; apply a tlspolicy profile instead", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
