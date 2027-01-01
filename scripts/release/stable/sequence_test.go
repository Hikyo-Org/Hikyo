package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

// history is a temporary repository in the working directory, so that the real
// tag lookup runs against it.
type history struct{ t *testing.T }

func newHistory(t *testing.T) history {
	t.Helper()
	stub := nightlyRuns
	nightlyRuns = taggedNightlyRuns
	t.Cleanup(func() { nightlyRuns = stub })
	// A hook sets these, and git would then write into that repository.
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_CONFIG_COUNT"} {
		t.Setenv(name, "") // restores the value afterwards
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Chdir(t.TempDir())
	h := history{t}
	h.git("init", "-q", "-b", "main")
	h.git("config", "user.name", "Fixture")
	h.git("config", "user.email", "fixture@example.invalid")
	return h
}

func (h history) git(args ...string) string {
	h.t.Helper()
	out, err := exec.CommandContext(h.t.Context(), "git", args...).CombinedOutput()
	if err != nil {
		h.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (h history) commit() string {
	h.git("commit", "-q", "--allow-empty", "-m", "change")
	return h.git("rev-parse", "HEAD")
}

func (h history) nightly(run, commit string) {
	h.git("tag", "v1.1.0-nightly.20270101."+run+".g"+commit[:8], commit)
}

func TestTaggedNightlyRun(t *testing.T) {
	for _, test := range []struct {
		name    string
		tags    func(h history, parent, release, later string)
		want    int64
		refused string
	}{
		{name: "highest ancestor decides", tags: func(h history, parent, release, _ string) { h.nightly("9", release); h.nightly("175", parent) }, want: 175},
		{name: "annotated tag", tags: func(h history, parent, _, _ string) {
			h.git("tag", "-a", "-m", "n", "v1.1.0-nightly.20270101.175.g"+parent[:8], parent)
		}, want: 175},
		{name: "non-ancestor ignored", tags: func(h history, parent, _, later string) { h.nightly("175", parent); h.nightly("300", later) }, want: 175},
		{name: "no ancestor nightly", tags: func(h history, _, _, later string) { h.nightly("300", later) }, refused: "no nightly tag"},
		{name: "mismatched suffix", tags: func(h history, parent, release, _ string) {
			h.nightly("9", parent)
			h.git("tag", "v1.1.0-nightly.20270101.175.g"+parent[:8], release)
		}, refused: "does not point at the commit"},
		{name: "two tags of one run, lower mismatched", tags: func(h history, parent, release, _ string) {
			h.nightly("175", parent)
			h.git("tag", "v1.0.0-nightly.20270101.175.g"+parent[:8], release)
		}, refused: "does not point at the commit"},
		{name: "two tags of one run, higher mismatched", tags: func(h history, parent, release, _ string) {
			h.nightly("175", parent)
			h.git("tag", "v1.2.0-nightly.20270101.175.g"+parent[:8], release)
		}, refused: "does not point at the commit"},
		{name: "slash is not a nightly tag", tags: func(h history, parent, _, _ string) {
			h.nightly("175", parent)
			h.git("tag", "v/x-nightly.1", parent)
		}, want: 175},
		{name: "column settings", tags: func(h history, parent, release, _ string) {
			h.git("config", "column.ui", "always")
			h.t.Setenv("COLUMNS", "500") // wide enough for two tags on a line
			h.nightly("9", parent)
			h.nightly("175", release)
		}, want: 175},
		{name: "malformed tag", tags: func(h history, parent, _, _ string) {
			h.nightly("175", parent)
			h.git("tag", "v1.1.0-nightly.latest", parent)
		}, refused: "malformed nightly tag"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHistory(t)
			parent, release, later := h.commit(), h.commit(), h.commit()
			test.tags(h, parent, release, later)
			runs, err := nightlyRuns(release)
			got := int64(0)
			if err == nil {
				got = slices.Max(runs)
			}
			if test.refused != "" {
				if err == nil || !strings.Contains(err.Error(), test.refused) {
					t.Fatalf("got %d, %v", got, err)
				}
			} else if err != nil || got != test.want {
				t.Fatalf("got %d, %v", got, err)
			}
		})
	}
	t.Run("git failure", func(t *testing.T) {
		newHistory(t)
		if _, err := nightlyRuns(strings.Repeat("a", 40)); err == nil || !strings.Contains(err.Error(), "git for-each-ref") {
			t.Fatal(err)
		}
	})
	t.Run("shallow clone", func(t *testing.T) {
		h := newHistory(t)
		h.commit()
		release := h.commit()
		h.nightly("175", release)
		clone := filepath.Join(t.TempDir(), "clone")
		source, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		h.git("clone", "-q", "--depth", "1", "file://"+source, clone)
		t.Chdir(clone)
		if _, err := nightlyRuns(release); err == nil || !strings.Contains(err.Error(), "shallow") {
			t.Fatal(err)
		}
	})
}

func TestStableSequenceIsAboveStableAndNightlies(t *testing.T) {
	trust, _ := fullDraft(t)
	loaded, err := loadTrust(trust)
	if err != nil {
		t.Fatal(err)
	}
	h := newHistory(t)
	parent, release := h.commit(), h.commit()
	h.nightly("175", parent)
	var warned bytes.Buffer
	stderr := warnings
	warnings = &warned
	t.Cleanup(func() { warnings = stderr })
	check := func(highest, signed, want int64) {
		t.Helper()
		trusted := loaded
		if highest != 0 {
			version := "1.0.0"
			trusted.metadata.HighestRelease, trusted.metadata.HighestReleaseSequence = &version, &highest
		}
		got, err := nextCandidate(trusted, "1.2.0", release, signed)
		if (want == 0) != (err != nil) || got.Sequence != want {
			t.Errorf("highest %d, signed %d: got %d, %v", highest, signed, got.Sequence, err)
		}
	}
	check(0, 0, 1751)
	check(2, 0, 1751)
	check(1751, 0, 1752) // the highest stable decides
	check(1759, 0, 0)    // 1760 is the number of nightly run 176
	check(1759, 1760, 0)
	check(0, 1752, 0)    // above what the tags allow
	check(0, 1749, 0)    // below the shared line, and no tagged run gives it
	check(1751, 1751, 0) // not above the highest stable
	check(1751, 1752, 1752)
	check(0, 1751, 1751)
	if warned.Len() != 0 {
		t.Errorf("unexpected warning: %s", warned.String())
	}

	// A nightly that is not in the release history gives no sequence.
	h.nightly("200", h.commit())
	check(0, 2001, 0)

	// A nightly of the release commit, published after the candidate was signed.
	h.nightly("176", release)
	check(0, 0, 1761)
	check(0, 1751, 1751)
	if !strings.Contains(warned.String(), "nightly run 176 (sequence 1760)") {
		t.Errorf("warning: %q", warned.String())
	}
	check(0, 1755, 0) // between the runs, and not one above either

	// An older run still gives its own sequence, but one below the line is refused.
	h.nightly("9", parent)
	check(0, 91, 0)
}

func TestSequenceBelowTheSharedLineIsRefused(t *testing.T) {
	trust, _ := fullDraft(t)
	h := newHistory(t)
	release := h.commit()
	h.nightly("174", release)
	args := []string{"candidate", "--trust", trust, "--version", "1.0.0", "--commit", release, "--out", filepath.Join(t.TempDir(), "candidate.json")}
	if err := run(args, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "1741 is below 1751") {
		t.Fatal(err)
	}
}

// The draft was signed with 1751; a later nightly on the same history must not strand it.
func TestLaterNightlyDoesNotStrandASignedDraft(t *testing.T) {
	trust, directory := fullDraft(t)
	unauthorizeDraft(t, directory)
	stub := nightlyRuns
	nightlyRuns = func(string) ([]int64, error) { return []int64{175, 176}, nil }
	t.Cleanup(func() { nightlyRuns = stub })
	candidatePath := filepath.Join(t.TempDir(), "candidate.json")
	for _, args := range [][]string{
		draftArgs("verify-draft", trust, directory),
		draftArgs("prepare", trust, directory, "--out", filepath.Join(t.TempDir(), "proposal")),
		{"candidate", "--trust", trust, "--version", "1.0.0", "--commit", strings.Repeat("a", 40), "--sequence", "1751", "--out", candidatePath},
	} {
		if err := run(args, &bytes.Buffer{}); err != nil {
			t.Fatalf("%s: %v", args[0], err)
		}
	}
	var candidate releasetrust.Candidate
	readJSON(t, candidatePath, &candidate)
	if candidate.Sequence != 1751 {
		t.Fatalf("candidate --sequence 1751 wrote %d", candidate.Sequence)
	}
}

func TestSequenceAppliesOnlyToCandidate(t *testing.T) {
	for _, command := range []string{"policy", "preflight", "verify-draft", "prepare", "verify", "verify-desktop"} {
		if err := run([]string{command, "--sequence", "1751"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "sequence applies only to candidate") {
			t.Errorf("%s: %v", command, err)
		}
	}
}
