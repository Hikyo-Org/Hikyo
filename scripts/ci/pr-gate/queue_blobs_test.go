package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The blob reader accepts only a regular file whose git object ID hashes its bytes: a
// symlink, a tree or bytes that do not match the ID refuse. A blob GitHub sends no exact
// text for (binary, or truncated past 512,000 bytes) is read once more through REST, and
// those bytes must hash to the same ID. GraphQL errors refuse even beside valid data.
func TestBlobsRefuseAnythingButTheExactCommittedBytes(t *testing.T) {
	const path = ".github/workflows/ci.yml"
	rev := strings.Repeat("a", 40)
	good := "jobs: {}\n"
	for name, tc := range map[string]struct {
		file    map[string]any
		rest    map[string]string // the REST contents fixture, when GraphQL has no exact text
		errors  bool
		wantErr bool
	}{
		"regular file":                      {file: blob(0o100644, good, good)},
		"executable file":                   {file: blob(0o100755, good, good)},
		"symlink":                           {file: blob(0o120000, good, good), wantErr: true},
		"tree":                              {file: map[string]any{"mode": 0o40000, "object": map[string]any{"__typename": "Tree"}}, wantErr: true},
		"binary blob without a REST copy":   {file: blob(0o100644, good, nil), wantErr: true},
		"binary blob with its REST copy":    {file: blob(0o100644, good, nil), rest: encodedFile(path, good)},
		"truncated text with its REST copy": {file: blob(0o100644, good, good[:4]), rest: encodedFile(path, good)},
		"truncated text, other REST bytes":  {file: blob(0o100644, good, good[:4]), rest: encodedFile(path, "other"), wantErr: true},
		"empty file":                        {file: blob(0o100644, "", ""), wantErr: true},
		"missing file":                      {wantErr: true},
		"valid data beside a GraphQL error": {file: blob(0o100644, good, good), errors: true, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newQueueFixture(t)
			query, err := blobQuery(f.c.repoName, [][2]string{{path, rev}})
			if err != nil {
				t.Fatal(err)
			}
			var file any
			if tc.file != nil {
				file = tc.file
			}
			response := map[string]any{"data": map[string]any{"repository": map[string]any{"f0": map[string]any{"file": file}}}}
			if tc.errors {
				response["errors"] = []map[string]any{{"type": "NOT_FOUND", "message": "Could not resolve file"}}
			}
			f.api.responses[query] = response
			if tc.rest != nil {
				f.api.responses[f.c.endpoint("contents/"+path+"?ref="+rev)] = tc.rest
			}
			data, err := f.q.blobs(context.Background(), [][2]string{{path, rev}})
			if (err != nil) != tc.wantErr || (err == nil && string(data[0]) != good) {
				t.Fatalf("got %q, %v; want error %t", data, err, tc.wantErr)
			}
		})
	}
}

// blob is a GraphQL tree entry whose blob ID hashes committed; text is what GitHub returns.
func blob(mode int, committed string, text any) map[string]any {
	return map[string]any{"mode": mode, "object": map[string]any{"__typename": "Blob", "oid": gitBlobOID([]byte(committed)), "text": text}}
}

func TestBlobQueryRefusesARevisionThatIsNotACommitSHA(t *testing.T) {
	if _, err := blobQuery("Hikyo-Org/Hikyo", [][2]string{{"a", "main"}}); err == nil {
		t.Fatal("a branch name names no fixed bytes")
	}
}

// A failed batch caches nothing: each file is then read alone, so the caller sees that
// file's own error in its own order, as the serial reads did.
func TestPassReadsLoadFallsBackToPerFileReadsOnABatchFailure(t *testing.T) {
	f := newQueueFixture(t)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	const path = ".github/workflows/ci.yml"
	f.api.responses[f.c.endpoint("contents/"+path+"?ref="+a)] = encodedFile(path, "first")
	missing := errors.New("second copy failed")
	f.api.responses[f.c.endpoint("contents/"+path+"?ref="+b)] = missing
	reads := f.q.newPassReads()
	reads.load(context.Background(), [2]string{path, a}, [2]string{path, b})
	if data, err := reads.contents(context.Background(), path, a); err != nil || string(data) != "first" {
		t.Fatalf("the first copy must still read alone: %q %v", data, err)
	}
	if _, err := reads.contents(context.Background(), path, b); !errors.Is(err, missing) {
		t.Fatalf("got %v, want the second copy's own failure", err)
	}
	batch, err := blobQuery(f.c.repoName, [][2]string{{path, a}, {path, b}})
	if err != nil {
		t.Fatal(err)
	}
	if f.api.reads[batch] != 1 {
		t.Fatalf("the batch was read %d times, want 1", f.api.reads[batch])
	}
}

// A loaded batch serves every pair from the memo: no further request.
func TestPassReadsLoadServesEveryPairFromOneQuery(t *testing.T) {
	f := newQueueFixture(t)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	const path = ".github/workflows/ci.yml"
	f.api.responses[f.c.endpoint("contents/"+path+"?ref="+a)] = encodedFile(path, "first")
	f.api.responses[f.c.endpoint("contents/"+path+"?ref="+b)] = encodedFile(path, "second")
	counter := &countingAPI{inner: f.api}
	f.c.api = counter
	reads := f.q.newPassReads()
	reads.load(context.Background(), [2]string{path, a}, [2]string{path, b}, [2]string{path, a})
	for rev, want := range map[string]string{a: "first", b: "second"} {
		if data, err := reads.contents(context.Background(), path, rev); err != nil || string(data) != want {
			t.Fatalf("%s: got %q %v, want %q", rev, data, err, want)
		}
	}
	if counter.reads.Load() != 1 {
		t.Fatalf("spent %d reads, want 1", counter.reads.Load())
	}
}

// alteredBlobAPI records every batched file read and rewrites, or fails, the answers to those
// that read only files of target: one phase's query and its per-file retries.
type alteredBlobAPI struct {
	api
	alter   func(response map[string]any) error
	target  map[string]bool
	mu      sync.Mutex
	queries [][]string
	altered int
}

// blobFiles names each file a batched read asks for, as revision and path.
func blobFiles(query string) []string {
	var files []string
	for _, m := range blobField.FindAllStringSubmatch(query, -1) {
		files = append(files, m[2]+" "+m[3])
	}
	return files
}

func (a *alteredBlobAPI) read(ctx context.Context, path string, result any) error {
	if !strings.HasPrefix(path, "graphql:") || !strings.Contains(path, "...on Commit{file(path:") {
		return a.api.read(ctx, path, result)
	}
	files := blobFiles(path)
	hit := !slices.ContainsFunc(files, func(file string) bool { return !a.target[file] })
	a.mu.Lock()
	a.queries = append(a.queries, files)
	if hit {
		a.altered++
	}
	a.mu.Unlock()
	if !hit {
		return a.api.read(ctx, path, result)
	}
	var response map[string]any
	if err := a.api.read(ctx, path, &response); err != nil {
		return err
	}
	if err := a.alter(response); err != nil {
		return err
	}
	raw, err := json.Marshal(response, stableJSON)
	if err != nil {
		return err
	}
	return decode(raw, result)
}

// The gate decides what may merge, so a whole pass must publish no success on a missing,
// partial or rate-limited GraphQL answer. An untouched pass succeeds and lists its file
// reads; each of them is then broken alone, with its per-file retries, while the other phases
// stay intact, so no other phase can refuse for it.
func TestNoPassSucceedsOnAnIncompleteBlobAnswer(t *testing.T) {
	t.Setenv("GITHUB_REF", "refs/heads/main")
	dev := func(f *queueFixture) error {
		return f.q.executeDev(context.Background(), "workflow_dispatch", event{Repository: f.c.repo}, f.pr.Number)
	}
	passes := map[string]struct {
		fixture func(*testing.T) *queueFixture
		run     func(*queueFixture) error
	}{
		"group": {newQueueFixture, (*queueFixture).group},
		"group, main moved": {func(t *testing.T) *queueFixture {
			f := newQueueFixture(t)
			f.advanceMain("same trusted full validation definition")
			return f
		}, (*queueFixture).group},
		"dev backmerge": {backmergeAdmission, dev},
		"dev backmerge, policy files changed": {func(t *testing.T) *queueFixture {
			f := backmergeAdmission(t)
			editPolicyFilesKeepingTheSupplyChainJob(f, sortedDevPolicyPaths())
			return f
		}, dev},
	}
	files := func(response map[string]any) map[string]any {
		return response["data"].(map[string]any)["repository"].(map[string]any)
	}
	answers := map[string]func(map[string]any) error{
		"rate limited": func(map[string]any) error {
			return &githubReadError{path: "graphql:", cause: errors.New("exit status 1"), rejected: true, rateLimited: true}
		},
		"rate limited payload without data": func(r map[string]any) error {
			r["data"] = nil
			r["errors"] = []any{map[string]any{"type": "RATE_LIMITED", "message": "API rate limit exceeded"}}
			return nil
		},
		"errors beside complete data": func(r map[string]any) error {
			r["errors"] = []any{map[string]any{"type": "RATE_LIMITED", "message": "API rate limit exceeded"}}
			return nil
		},
		"no data and no errors": func(r map[string]any) error {
			r["data"] = nil
			return nil
		},
		"first file missing": func(r map[string]any) error {
			delete(files(r), "f0")
			return nil
		},
		"first commit null": func(r map[string]any) error {
			files(r)["f0"] = nil
			return nil
		},
		"first file null": func(r map[string]any) error {
			files(r)["f0"] = map[string]any{"file": nil}
			return nil
		},
	}
	for passName, pass := range passes {
		t.Run(passName, func(t *testing.T) {
			f := pass.fixture(t)
			intact := &alteredBlobAPI{api: f.api}
			f.c.api = intact
			if err := pass.run(f); err != nil {
				t.Fatal(err)
			}
			if last := f.api.writes[len(f.api.writes)-1]; last["conclusion"] != "success" {
				t.Fatalf("the untouched pass must succeed: %+v", last)
			}
			if len(intact.queries) == 0 {
				t.Fatal("the pass read no file through GraphQL")
			}
			for answer, alter := range answers {
				for n, files := range intact.queries {
					t.Run(fmt.Sprintf("%s in query %d of %d", answer, n+1, len(intact.queries)), func(t *testing.T) {
						f := pass.fixture(t)
						altered := &alteredBlobAPI{api: f.api, alter: alter, target: map[string]bool{}}
						for _, file := range files {
							altered.target[file] = true
						}
						f.c.api = altered
						_ = pass.run(f) // a refusal may be an error or a written verdict
						if altered.altered == 0 {
							t.Fatal("the pass never reached the broken read")
						}
						f.assertNoSuccess(t)
					})
				}
			}
		})
	}
}
