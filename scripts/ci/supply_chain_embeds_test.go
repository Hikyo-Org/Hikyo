package ci_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

// Compiling a package compiles everything it imports, so a //go:embed file of any package of this
// module that the job's packages import breaks the job like one of their own. The import graph is
// the compiler's to know, so go list reports it, for the runner's platform.

// supplyChainImportedEmbeds returns, with its origin, each tracked file embedded by the tested
// packages (their tests and test imports included), the built ones and everything they import.
func supplyChainImportedEmbeds(root string, r supplyChainRepo, tested, built []string) (map[string]string, error) {
	out := map[string]string{}
	for _, set := range []struct {
		flags, dirs []string
	}{{[]string{"-test"}, tested}, {nil, built}} {
		if len(set.dirs) == 0 {
			continue
		}
		args := append([]string{"list", "-deps", "-json=ImportPath,Dir,EmbedFiles,TestEmbedFiles,XTestEmbedFiles,Module"}, set.flags...)
		for _, dir := range set.dirs {
			args = append(args, "./"+dir)
		}
		cmd := exec.CommandContext(context.Background(), "go", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1")
		data, err := cmd.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				err = fmt.Errorf("%w: %s", err, exit.Stderr)
			}
			return nil, fmt.Errorf("go list of the job's packages: %w", err)
		}
		for dec := json.NewDecoder(bytes.NewReader(data)); ; {
			var pkg struct {
				ImportPath, Dir                             string
				EmbedFiles, TestEmbedFiles, XTestEmbedFiles []string
				Module                                      *struct{ Main bool }
			}
			if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return nil, fmt.Errorf("go list output: %w", err)
			}
			if pkg.Module == nil || !pkg.Module.Main {
				continue
			}
			rel, err := filepath.Rel(root, pkg.Dir)
			if err != nil {
				return nil, err
			}
			files := pkg.EmbedFiles
			// An imported package's own tests are not compiled.
			if slices.Contains(set.dirs, filepath.ToSlash(rel)) && set.flags != nil {
				files = slices.Concat(files, pkg.TestEmbedFiles, pkg.XTestEmbedFiles)
			}
			for _, f := range files {
				p := path.Join(filepath.ToSlash(rel), f)
				if _, tracked := r.files[p]; tracked && path.Ext(p) != ".go" {
					out[p] = "go:embed of " + filepath.ToSlash(rel) + ", which the job compiles"
				}
			}
		}
	}
	return out, nil
}

// supplyChainAddImportedEmbeds adds the imported embeds to a derivation of the real tree.
func supplyChainAddImportedEmbeds(t *testing.T, root string, r supplyChainRepo, runs map[string]string, d supplyChainDerivation) {
	t.Helper()
	goRuns, err := supplyChainGoRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	var tested, built []string
	for dir := range goRuns {
		tested = append(tested, dir)
	}
	for dir := range d.goDirs {
		built = append(built, dir)
	}
	sort.Strings(tested)
	sort.Strings(built)
	embeds, err := supplyChainImportedEmbeds(root, r, tested, built)
	if err != nil {
		t.Fatal(err)
	}
	for p, origin := range embeds {
		if _, ok := d.inputs[p]; !ok {
			d.inputs[p] = origin
		}
	}
}
