package autoretry

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// errNotFound marks a call the API answered with HTTP 404.
var errNotFound = errors.New("not found")

// API is the GitHub surface the control uses; tests replace it.
type API interface {
	Get(path string, target any) error
	// Page reads page n (1-based) of a list endpoint whose path already has a query.
	Page(path string, n int, target any) error
	Send(method, path string, fields map[string]string) error
	// GraphQL runs a query; variables are passed as strings (IDs, object ids).
	GraphQL(query string, variables map[string]string, target any) error
	// Enqueue puts a PR in the merge queue at the given head.
	Enqueue(pullRequestID, headOID string) error
	// CanEnqueue reports whether the merge-queue app credential is present.
	CanEnqueue() bool
}

var errNoEnqueueToken = errors.New("no merge-queue app token: set the CI_RETRY_APP_CLIENT_ID variable and the CI_RETRY_APP_PRIVATE_KEY secret of the ci-retry-app environment (GITHUB_TOKEN starts no merge-queue CI)")

// token overrides the ambient GH_TOKEN when set; enqueueToken is the
// merge-queue app credential that Enqueue alone uses.
type ghAPI struct{ token, enqueueToken string }

// run executes gh; what names the call (the API path) in errors, which end up
// in PR comments, so it never carries tokens or request bodies.
func (g ghAPI) run(what string, target any, args ...string) error {
	command := exec.CommandContext(context.Background(), "gh", args...) //nolint:gosec // fixed gh binary, no shell; args are API paths built from validated repository, number and id values
	var stderr bytes.Buffer
	command.Stderr = io.MultiWriter(os.Stderr, &stderr)
	if g.token != "" {
		command.Env = append(os.Environ(), "GH_TOKEN="+g.token)
	}
	raw, err := command.Output()
	if err != nil {
		if strings.Contains(stderr.String(), "(HTTP 404)") {
			err = fmt.Errorf("%w: %w", errNotFound, err)
		}
		// gh prints GitHub's message (never the token) on stderr; keep its last line.
		if lines := strings.Split(strings.TrimSpace(stderr.String()), "\n"); lines[len(lines)-1] != "" {
			return fmt.Errorf("GitHub %s: %s: %w", what, lines[len(lines)-1], err)
		}
		return fmt.Errorf("GitHub %s: %w", what, err)
	}
	if target == nil {
		return nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("GitHub decode %s: %w", what, err)
	}
	return nil
}

func (g ghAPI) Get(path string, target any) error { return g.run(path, target, "api", path) }

func (g ghAPI) Page(path string, n int, target any) error {
	return g.Get(fmt.Sprintf("%s&page=%d", path, n), target)
}

func (g ghAPI) Send(method, path string, fields map[string]string) error {
	args := []string{"api", "--method", method, path}
	for k, v := range fields {
		args = append(args, "--raw-field", k+"="+v)
	}
	return g.run(method+" "+path, nil, args...)
}

func (g ghAPI) GraphQL(query string, variables map[string]string, target any) error {
	args := []string{"api", "graphql", "--raw-field", "query=" + query}
	for k, v := range variables {
		args = append(args, "--raw-field", k+"="+v)
	}
	return g.run("graphql", target, args...)
}

func (g ghAPI) CanEnqueue() bool { return g.enqueueToken != "" }

const enqueueMutation = `mutation($id:ID!,$oid:GitObjectID!){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$oid}){mergeQueueEntry{id}}}`

// Enqueue uses the app token: GitHub starts no merge_group run for an entry
// enqueued with GITHUB_TOKEN, so the entry would stall until its check timeout.
func (g ghAPI) Enqueue(pullRequestID, headOID string) error {
	if !g.CanEnqueue() {
		return errNoEnqueueToken
	}
	return ghAPI{token: g.enqueueToken}.GraphQL(enqueueMutation, map[string]string{"id": pullRequestID, "oid": headOID}, nil)
}
