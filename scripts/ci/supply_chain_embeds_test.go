package ci_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Compiling a package compiles everything it imports, so a //go:embed file of any package of this
// module that the job's packages import can break the job. By owner decision (2026-12-10) such a
// file is treated like that package's Go source: not a list input, but the classifier must send it
// to the Go test job. The embeds of the tested packages themselves stay list inputs. The import
// graph is the compiler's to know, so go list reports it, for the runner's platform.

// supplyChainImportedEmbeds returns, with the directory of the embedding package, each tracked file
// embedded by the tested packages (their tests and test imports included), the built ones and
// everything they import.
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
		for dec := jsontext.NewDecoder(bytes.NewReader(data)); ; {
			var pkg struct {
				ImportPath, Dir                             string
				EmbedFiles, TestEmbedFiles, XTestEmbedFiles []string
				Module                                      *struct{ Main bool }
			}
			if err := json.UnmarshalDecode(dec, &pkg); errors.Is(err, io.EOF) {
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
					out[p] = filepath.ToSlash(rel)
				}
			}
		}
	}
	return out, nil
}

// supplyChainAddImportedEmbeds adds, to a derivation of the real tree, the embeds of the tested
// packages as inputs and those of every other compiled package as importedEmbeds.
func supplyChainAddImportedEmbeds(t *testing.T, root string, r supplyChainRepo, runs map[string]string, d *supplyChainDerivation) {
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
	supplyChainSplitEmbeds(embeds, tested, d)
}

// supplyChainSplitEmbeds lists the embeds of tested packages as inputs and records those of
// compiled-only packages as importedEmbeds.
func supplyChainSplitEmbeds(embeds map[string]string, tested []string, d *supplyChainDerivation) {
	d.importedEmbeds = map[string]string{}
	for p, dir := range embeds {
		if slices.Contains(tested, dir) {
			if _, ok := d.inputs[p]; !ok {
				d.inputs[p] = "go:embed of " + dir + ", which the job tests"
			}
		} else {
			// Also an input when a fixture reads it: it still needs the Go test routing.
			d.importedEmbeds[p] = dir
		}
	}
}

// supplyChainUncoveredImportedEmbeds probes every imported embed: like the Go source of its
// package, it must select the Go test job.
func supplyChainUncoveredImportedEmbeds(t *testing.T, classifier, registry string, d supplyChainDerivation) []string {
	t.Helper()
	var bad []string
	for file, dir := range d.importedEmbeds {
		cmd := exec.CommandContext(context.Background(), "sh", classifier, "--files")
		cmd.Env = append(os.Environ(), "CI_JOB_REGISTRY="+registry)
		cmd.Stdin = strings.NewReader(file + "\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("classify %s: %v", file, err)
		}
		var plan map[string]bool
		if err := json.Unmarshal(out, &plan); err != nil {
			t.Fatal(err)
		}
		if !plan["test"] {
			bad = append(bad, fmt.Sprintf("%s (go:embed of %s, which the supply-chain job compiles) does not select the test job: classify it like the Go source of that package", file, dir))
		}
	}
	sort.Strings(bad)
	return bad
}
