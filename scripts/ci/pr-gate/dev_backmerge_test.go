package main

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// backmergeFixture is the deadlock of #1601: main's publisher moved on, dev's copy
// (the PR's admission base) is the older one, and the head is a merge commit whose copy
// is headCopy. status and mergeBase are GitHub's answer to compare main...head; an empty
// status serves no answer.
func backmergeFixture(t *testing.T, headCopy, status, mergeBase string) (*queueFixture, string) {
	t.Helper()
	f := newDevFixture(t)
	f.vouchByLabel()
	main := strings.Repeat("e", 40)
	put := func(revision, content string) {
		f.api.responses[f.c.endpoint("contents/"+devGateWorkflowPath+"?ref="+revision)] = map[string]string{"type": "file", "path": devGateWorkflowPath, "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}
	}
	put(f.pr.Base.SHA, "older main publisher")
	put(f.pr.Head.SHA, headCopy)
	if status != "" {
		f.api.responses[f.c.endpoint(compareRange(main, f.pr.Head.SHA))] = map[string]any{"status": status, "base_commit": map[string]string{"sha": main}, "merge_base_commit": map[string]string{"sha": mergeBase}}
	}
	return f, main
}

func compareReads(f *queueFixture, main string) int {
	return f.api.reads[f.c.endpoint(compareRange(main, f.pr.Head.SHA))]
}

func TestDevPublisherAdmitsBackmergeContainingCurrentMain(t *testing.T) {
	main := strings.Repeat("e", 40)
	for _, status := range []string{"ahead", "identical"} {
		f, _ := backmergeFixture(t, "trusted dev publisher", status, main)
		if err := f.q.devPublisherContract(context.Background(), f.pr); err != nil {
			t.Fatalf("%s: a head containing main's current head with main's copy must be admitted: %v", status, err)
		}
		if got := compareReads(f, main); got != 1 {
			t.Fatalf("%s: ancestry read %d times, want 1", status, got)
		}
	}
}

func TestDevPublisherBackmergeRefusals(t *testing.T) {
	main, older := strings.Repeat("e", 40), strings.Repeat("d", 40)
	for name, tc := range map[string]struct {
		copy, status, mergeBase string
		compareRead             bool
	}{
		"modified copy":                    {"candidate-controlled publisher", "ahead", main, false},
		"does not contain main":            {"trusted dev publisher", "behind", main, true},
		"contains only an older main":      {"trusted dev publisher", "diverged", older, true},
		"ahead but merge base is not main": {"trusted dev publisher", "ahead", older, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, main := backmergeFixture(t, tc.copy, tc.status, tc.mergeBase)
			if err := f.q.devPublisherContract(context.Background(), f.pr); !errors.Is(err, errDevPublisherDiffers) {
				t.Fatalf("want a publisher verdict, got %v", err)
			}
			if got := compareReads(f, main) > 0; got != tc.compareRead {
				t.Fatalf("ancestry read = %v, want %v (spent only where it can matter)", got, tc.compareRead)
			}
		})
	}
}

func TestDevPublisherBackmergeAncestryReadFailsClosed(t *testing.T) {
	main := strings.Repeat("e", 40)
	for name, tc := range map[string]struct{ status, mergeBase string }{
		"unexpected status":    {"weird", main},
		"malformed merge base": {"ahead", "x"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := backmergeFixture(t, "trusted dev publisher", tc.status, tc.mergeBase)
			err := f.q.devPublisherContract(context.Background(), f.pr)
			if err == nil || errors.Is(err, errDevPublisherDiffers) {
				t.Fatalf("a bad ancestry answer must be a read error, not admission or a verdict: %v", err)
			}
		})
	}
	t.Run("read error", func(t *testing.T) {
		f, _ := backmergeFixture(t, "trusted dev publisher", "", "")
		f.q.api = failedQueueRead{api: f.q.api, contains: "compare/"}
		err := f.q.devPublisherContract(context.Background(), f.pr)
		if err == nil || errors.Is(err, errDevPublisherDiffers) {
			t.Fatalf("a failed ancestry read must fail closed as a read error: %v", err)
		}
	})
}

func TestDevPublisherBackmergeRequiresSameRepository(t *testing.T) {
	f, main := backmergeFixture(t, "trusted dev publisher", "ahead", strings.Repeat("e", 40))
	f.pr.Head.Repo.ID, f.pr.Head.Repo.FullName = 11, "contributor/Hikyo"
	if err := f.q.devPublisherContract(context.Background(), f.pr); !errors.Is(err, errDevPublisherDiffers) {
		t.Fatalf("a fork head must be refused, got %v", err)
	}
	if compareReads(f, main) != 0 {
		t.Fatal("a fork head must not spend the ancestry read")
	}
}

// What the sizing pins for a pass that takes the exception: one read more than the 49 of
// TestDevAdmissionReadsThePullRequestTwice on dev, and one request more than every plain attempt-3 bypass (93 against 92 at k = 0).
// The attempt-3 pass is base + 2k (see dev_revoke_test.go), so the ancestry read adds 1 at every k:
// attempt3BackmergePassRequests is k = 1 (ci.yml only), attempt3BackmergePolicyFilesPassRequests is k = 4, and
// attempt3BackmergeWorstPassRequests is k = attempt3PolicyFileCount, the dearest pass the hourly sizing pins.
// All are the dearest pass for their k, whose supply-chain fixtures were skipped.
const (
	backmergePassReads                       = 50
	attempt3BackmergePassRequests            = 100
	attempt3BackmergePlainPassRequests       = 97
	attempt3BackmergePolicyFilesPassRequests = 106
	attempt3BackmergeWorstPassRequests       = 120
)

func backmergeAdmission(t *testing.T) *queueFixture {
	t.Helper()
	f, _ := backmergeFixture(t, "trusted dev publisher", "ahead", strings.Repeat("e", 40))
	f.c.repo = f.pr.Base.Repo
	f.c.repo.DefaultBranch = "main"
	return f
}

func TestDevBackmergeAdmissionCostIsPinnedForTheSizing(t *testing.T) {
	t.Setenv("GITHUB_REF", "refs/heads/main")
	f := backmergeAdmission(t)
	if err := f.q.executeDev(context.Background(), "workflow_dispatch", event{Repository: f.c.repo}, f.pr.Number); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, n := range f.api.reads {
		total += n
	}
	if total != backmergePassReads {
		t.Fatalf("a backmerge admission spent %d reads, the sizing pins %d", total, backmergePassReads)
	}
	requireDevSuccess(t, f)
}

// The retry budget covers the typical label-vouched backmerge: its 50 reads include two live
// vouch checks of 3 reads each (list, label history, labeler permission), and it writes twice.
// nonGroupCost leaves one request beyond that.
func TestNonGroupCostCoversLabelVouchedBackmerge(t *testing.T) {
	const writes = 2
	if nonGroupCost != backmergePassReads+writes+1 {
		t.Fatalf("nonGroupCost %d must equal the label-vouched backmerge pass (%d reads, %d writes) plus one", nonGroupCost, backmergePassReads, writes)
	}
}

func TestDevBackmergeAttempt3UnconfirmedPassCostIsPinnedForTheSizing(t *testing.T) {
	attempt3Env(t)
	f := backmergeAdmission(t)
	reads, writes := attempt3Pass(t, f)
	if got := reads + writes; got != attempt3BackmergePlainPassRequests {
		t.Fatalf("a backmerge pass with a lagging confirmation spends %d requests, the sizing pins %d", got, attempt3BackmergePlainPassRequests)
	}
}

// The dearest backmerge pass also edits ci.yml with the supply-chain-checks block unchanged.
func TestDevBackmergeAttempt3CIEditPassCostIsPinnedForTheSizing(t *testing.T) {
	attempt3Env(t)
	f := backmergeAdmission(t)
	editCIKeepingTheSupplyChainJob(f)
	reads, writes := attempt3Pass(t, f)
	if got := reads + writes; got != attempt3BackmergePassRequests {
		t.Fatalf("a backmerge pass that edits ci.yml spends %d requests (%d reads, %d writes), the sizing pins %d", got, reads, writes, attempt3BackmergePassRequests)
	}
}

// The backmerge pass carries main's copies of the policy files, so all of them can be changed: base + 2k.
func TestDevBackmergeAttempt3PolicyFilePassCostIsPinnedForTheSizing(t *testing.T) {
	if got := len(devPolicyPaths); got != attempt3PolicyFileCount {
		t.Fatalf("devPolicyPaths has %d entries, the worst-case pin was measured at %d: re-measure, then update attempt3BackmergeWorstPassRequests, the hourly sizing and docs/development/ci.md", got, attempt3PolicyFileCount)
	}
	for _, tc := range []struct {
		name  string
		paths []string
		want  int64
	}{
		{"k=4", attempt3FourPolicyFiles, attempt3BackmergePolicyFilesPassRequests},
		{"k=max", sortedDevPolicyPaths(), attempt3BackmergeWorstPassRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if formula := int64(attempt3BackmergePlainPassRequests + attempt3CIFileExtraRequests + attempt3PerPolicyFileRequests*len(tc.paths)); tc.want != formula {
				t.Fatalf("the pin %d is not base + 2k = %d for k = %d", tc.want, formula, len(tc.paths))
			}
			attempt3Env(t)
			f := backmergeAdmission(t)
			editPolicyFilesKeepingTheSupplyChainJob(f, tc.paths)
			reads, writes := attempt3Pass(t, f)
			if got := reads + writes; got != tc.want {
				t.Fatalf("a backmerge pass changing %d policy files spends %d requests (%d reads, %d writes), the sizing pins %d", len(tc.paths), got, reads, writes, tc.want)
			}
		})
	}
}
