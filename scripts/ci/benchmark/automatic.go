package benchmark

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

type changedFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
}

func performanceChanges(repository string, pr pull) (bool, error) {
	selected, err := changedWorkloads(repository, pr)
	return selected != 0, err
}

// skipAutomatic records the reason on the job, not in the comment: an edit is
// new PR activity that wakes agents and tools watching it, although nothing ran.
func skipAutomatic(pr pull, reason string) error {
	message := fmt.Sprintf("Automatic benchmark not run for PR #%d at %s: %s. Manual requests remain subject to the budget.\n", pr.Number, pr.Head.SHA, reason)
	fmt.Print(message)
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		return appendFile(path, message)
	}
	return nil
}

func automaticRequest(repository string, e controlEvent) (pull, comment, bool, error) {
	r := e.WorkflowRun
	if r.Event != "pull_request" || r.Status != "completed" || r.Conclusion != "success" || r.Attempt != 1 {
		return pull{}, comment{}, false, nil
	}
	parts := runTitlePattern.FindStringSubmatch(r.Title)
	if r.ID <= 0 || parts == nil {
		return pull{}, comment{}, false, fmt.Errorf("invalid automatic benchmark run identity")
	}
	number, err := strconv.Atoi(parts[1])
	if err != nil {
		return pull{}, comment{}, false, err
	}
	// Recheck the provider-owned run before using any event metadata to spend.
	var live benchmarkRun
	if err := readAPI(fmt.Sprintf("repos/%s/actions/runs/%d", repository, r.ID), &live); err != nil {
		return pull{}, comment{}, false, err
	}
	if live.Attempt > 1 {
		return pull{}, comment{}, false, nil
	}
	if live != r {
		return pull{}, comment{}, false, fmt.Errorf("automatic benchmark run identity changed")
	}
	pr, err := currentPull(repository, number)
	if err != nil || pr.State != "open" || pr.Draft || pr.Head.SHA != r.Head || !strings.EqualFold(pr.Head.Repo.FullName, repository) {
		return pr, comment{}, false, err
	}
	if err := prepare(repository, controlEvent{Number: number}); err != nil {
		return pr, comment{}, false, err
	}
	c, err := botComment(repository, number)
	if err != nil {
		return pr, c, false, err
	}
	identity, err := parseRequest(c.Body)
	if err != nil {
		return pr, c, false, err
	}
	// An idle comment may still show an older head; the claim moves it here.
	if identity.run != 0 || checked(c.Body, checkbox) {
		return pr, c, false, nil // Another request already owns the comment.
	}
	relevant, err := performanceChanges(repository, pr)
	if err != nil {
		return pr, c, false, err
	}
	latest, err := currentPull(repository, number)
	if err != nil || latest.Head.SHA != pr.Head.SHA || latest.State != "open" || latest.Draft {
		return pr, c, false, err
	}
	if !relevant {
		return pr, c, false, skipAutomatic(pr, "no performance-relevant changes")
	}
	return pr, c, true, nil
}
