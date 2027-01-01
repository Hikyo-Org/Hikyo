package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// history is a temporary repository in the working directory, so that the real
// tag lookup runs against it.
type history struct{ t *testing.T }

func newHistory(t *testing.T) history {
	t.Helper()
	stub := highestNightlyRun
	highestNightlyRun = taggedNightlyRun
	t.Cleanup(func() { highestNightlyRun = stub })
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
		{name: "malformed tag", tags: func(h history, parent, _, _ string) {
			h.nightly("175", parent)
			h.git("tag", "v1.1.0-nightly.latest", parent)
		}, refused: "malformed nightly tag"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHistory(t)
			parent, release, later := h.commit(), h.commit(), h.commit()
			test.tags(h, parent, release, later)
			got, err := highestNightlyRun(release)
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
		if _, err := highestNightlyRun(strings.Repeat("a", 40)); err == nil || !strings.Contains(err.Error(), "git tag") {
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
		if _, err := highestNightlyRun(release); err == nil || !strings.Contains(err.Error(), "shallow") {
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
	check(0, 1752, 0)    // above what the tags allow
	check(0, 1750, 0)    // below the shared line
	check(1751, 1751, 0) // not above the highest stable

	// A nightly of the release commit, published after the candidate was signed.
	h.nightly("176", release)
	check(0, 0, 1761)
	check(0, 1751, 1751)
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
	highestNightlyRun = func(string) (int64, error) { return 176, nil }
	t.Cleanup(func() { highestNightlyRun = func(string) (int64, error) { return 175, nil } })
	for _, args := range [][]string{
		draftArgs("verify-draft", trust, directory),
		draftArgs("prepare", trust, directory, "--out", filepath.Join(t.TempDir(), "proposal")),
		{"candidate", "--trust", trust, "--version", "1.0.0", "--commit", strings.Repeat("a", 40), "--sequence", "1751", "--out", filepath.Join(t.TempDir(), "candidate.json")},
	} {
		if err := run(args, &bytes.Buffer{}); err != nil {
			t.Fatalf("%s: %v", args[0], err)
		}
	}
}
