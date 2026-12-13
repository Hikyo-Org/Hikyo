package lint

import (
	"path/filepath"
	"testing"
)

// Each file under banned holds one SQL form that changes synchronous_commit.
func TestSyncCommitForms(t *testing.T) {
	exts := []string{".go", ".sql"}
	root := filepath.Join("testdata", "synccommit", "banned")
	paths, err := osSource{}.WalkFiles(filepath.Join(root, "internal", "store"), exts)
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, path := range paths {
		body, err := osSource{}.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := syncCommitFinding(root, path, body); !ok {
			t.Errorf("%s: not reported", path)
		}
	}
	for _, finding := range checkNoSyncCommitDowngrade(osSource{}, filepath.Join("testdata", "synccommit", "allowed"), exts) {
		t.Errorf("allowed form reported: %s", finding)
	}
}
