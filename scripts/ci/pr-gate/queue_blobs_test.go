package main

import (
	"context"
	"errors"
	"strings"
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
