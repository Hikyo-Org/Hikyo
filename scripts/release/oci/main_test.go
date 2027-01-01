package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) != "helm" {
		os.Exit(runTests(m))
	}
	if err := fakeHelm(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// runTests keeps the credential helpers of the machine out of the registry calls.
func runTests(m *testing.M) int {
	config, err := os.MkdirTemp("", "hikyo-oci-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(config) }()
	if err := os.Setenv("DOCKER_CONFIG", config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

// fakeHelm is this binary under the name helm. It answers `helm push PACKAGE
// oci://HOST/local --plain-http` as Helm does, with an artifact under the version tag.
func fakeHelm(args []string) error {
	versions := map[string][]string{"dist/hikyo-1.2.0.tgz": {"1.2.0"}, "two-versions.tgz": {"1.2.0", "1.2.1"}}
	if len(args) != 4 || args[0] != "push" || versions[args[1]] == nil || args[3] != "--plain-http" {
		return fmt.Errorf("unexpected helm arguments %q", args)
	}
	for _, version := range versions[args[1]] {
		tag, err := name.NewTag(strings.TrimPrefix(args[2], "oci://") + "/hikyo:" + version)
		if err != nil {
			return err
		}
		chart, err := random.Image(64, 1)
		if err != nil {
			return err
		}
		if err := remote.Write(tag, chart); err != nil {
			return err
		}
	}
	return nil
}

type fixture struct {
	host     string
	manifest string
	subjects []subject
	writes   atomic.Int32
	// status answers every read of a version tag when it is set.
	status atomic.Int32
	// dropTags accepts the write of a version tag without keeping it.
	dropTags atomic.Bool
	// login is set when a request carried credentials.
	login atomic.Bool
}

// newFixture is a registry that holds the image and the chart by digest only.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{}
	backend := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			f.login.Store(true)
		}
		tag := strings.HasSuffix(r.URL.Path, "/manifests/1.2.0")
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/") {
			f.writes.Add(1)
			if tag && f.dropTags.Load() {
				w.WriteHeader(http.StatusCreated)
				return
			}
		} else if status := f.status.Load(); status != 0 && tag {
			w.WriteHeader(int(status))
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.host = strings.TrimPrefix(server.URL, "http://")

	index, err := random.Index(64, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	imageDigest, err := index.Digest()
	if err != nil {
		t.Fatal(err)
	}
	image, err := name.NewDigest(f.host + "/owner/repo@" + imageDigest.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(image, index); err != nil {
		t.Fatal(err)
	}
	chart, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	chartDigest, err := chart.Digest()
	if err != nil {
		t.Fatal(err)
	}
	chartRef, err := name.NewDigest(f.host + "/owner/charts/hikyo@" + chartDigest.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(chartRef, chart); err != nil {
		t.Fatal(err)
	}
	f.manifest = filepath.Join(t.TempDir(), "release-manifest.json")
	content := fmt.Sprintf(`{"version":"1.2.0","artifacts":[
		{"kind":"binary","name":"a.tar.gz"},
		{"kind":"image","image":"%s/owner/repo","digest":"%s"},
		{"kind":"chart-digest","chart":"%s/owner/charts/hikyo","digest":"%s"}]}`, f.host, imageDigest, f.host, chartDigest)
	if err := os.WriteFile(f.manifest, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if f.subjects, err = readSubjects(f.manifest); err != nil {
		t.Fatal(err)
	}
	f.writes.Store(0)
	return f
}

// occupy puts other bytes under the version tag of one subject.
func (f *fixture) occupy(t *testing.T, s subject) {
	t.Helper()
	other, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(s.tag, other); err != nil {
		t.Fatal(err)
	}
	f.writes.Store(0)
}

func TestPublishTagsNamesTheReleasedBytesAndCanBeRepeated(t *testing.T) {
	f := newFixture(t)
	for _, s := range f.subjects {
		if err := checkTag(s); !errors.Is(err, errUnused) {
			t.Fatalf("%s before publication: %v, want unused", s.tag, err)
		}
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"publish-tags", f.manifest}, &out); err != nil {
		t.Fatal(err)
	}
	for _, s := range f.subjects {
		if err := checkTag(s); err != nil {
			t.Fatal(err)
		}
		if want := s.tag.String() + " is " + s.digest.DigestStr() + "\n"; !strings.Contains(out.String(), want) {
			t.Fatalf("output %q does not name %q", out.String(), want)
		}
	}
	if got := f.writes.Load(); got != 2 {
		t.Fatalf("first run wrote %d manifests, want 2", got)
	}
	if err := run(t.Context(), []string{"publish-tags", f.manifest}, &out); err != nil {
		t.Fatal(err)
	}
	if got := f.writes.Load(); got != 2 {
		t.Fatalf("a repeated run wrote %d more manifests", got-2)
	}
}

func TestPublishTagsFinishesAnInterruptedRun(t *testing.T) {
	f := newFixture(t)
	if err := publishTags(t.Context(), f.subjects[:1], &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := publishTags(t.Context(), f.subjects, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := checkTag(f.subjects[1]); err != nil {
		t.Fatal(err)
	}
}

func TestPublishTagsRefusesWithoutWriting(t *testing.T) {
	for label, prepare := range map[string]func(*testing.T, *fixture){
		"other image bytes under the version": func(t *testing.T, f *fixture) { f.occupy(t, f.subjects[0]) },
		"other chart bytes under the version": func(t *testing.T, f *fixture) { f.occupy(t, f.subjects[1]) },
		"a registry that does not answer":     func(_ *testing.T, f *fixture) { f.status.Store(http.StatusForbidden) },
		"released bytes that are gone": func(t *testing.T, f *fixture) {
			gone, err := name.NewDigest(f.host + "/owner/charts/hikyo@sha256:" + strings.Repeat("0", 64))
			if err != nil {
				t.Fatal(err)
			}
			f.subjects[1].digest = gone
		},
	} {
		t.Run(label, func(t *testing.T) {
			f := newFixture(t)
			prepare(t, f)
			if err := publishTags(t.Context(), f.subjects, &bytes.Buffer{}); err == nil {
				t.Fatal("publication accepted it")
			}
			if got := f.writes.Load(); got != 0 {
				t.Fatalf("a refused publication wrote %d manifests", got)
			}
		})
	}
}

// cancelWhenWaiting ends a verification at the moment it reports a missing tag.
type cancelWhenWaiting context.CancelFunc

func (cancel cancelWhenWaiting) Write(line []byte) (int, error) {
	if bytes.HasPrefix(line, []byte("waiting for ")) {
		cancel()
	}
	return len(line), nil
}

func TestPublishTagsReadsBackWhatItWrote(t *testing.T) {
	f := newFixture(t)
	f.dropTags.Store(true)
	if err := publishTags(t.Context(), f.subjects, &bytes.Buffer{}); !errors.Is(err, errUnused) {
		t.Fatalf("a tag that the registry did not keep: %v, want a refusal", err)
	}
}

func TestVerifyTagsReadsBothAnonymouslyAndWritesNothing(t *testing.T) {
	f := newFixture(t)
	if err := verifyTags(t.Context(), f.subjects, time.Nanosecond, time.Minute, &bytes.Buffer{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v, want that the wait ends at its limit", err)
	}
	for _, s := range f.subjects {
		ctx, cancel := context.WithCancel(t.Context())
		err := verifyTags(ctx, f.subjects, time.Minute, time.Minute, cancelWhenWaiting(cancel))
		cancel()
		if !errors.Is(err, context.Canceled) || !errors.Is(err, errUnused) || !strings.HasPrefix(err.Error(), s.tag.String()+": ") {
			t.Fatalf("%v, want that it waited for the missing %s", err, s.tag)
		}
		if err := publishTags(t.Context(), []subject{s}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}

	config := t.TempDir()
	login := fmt.Sprintf(`{"auths":{"%s":{"username":"maintainer","password":"fixture"}}}`, f.host)
	if err := os.WriteFile(filepath.Join(config, "config.json"), []byte(login), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONFIG", config)
	f.writes.Store(0)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"verify-tags", f.manifest}, &out); err != nil {
		t.Fatal(err)
	}
	if f.login.Load() || f.writes.Load() != 0 {
		t.Fatalf("verification logged in (%t) or wrote %d manifests", f.login.Load(), f.writes.Load())
	}
	for _, s := range f.subjects {
		if !strings.Contains(out.String(), s.tag.String()+" is "+s.digest.DigestStr()+"\n") {
			t.Fatalf("output %q does not confirm %s", out.String(), s.tag)
		}
	}
}

func TestVerifyTagsWaitsForPublicationAndRefusesOtherBytes(t *testing.T) {
	f := newFixture(t)
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := verifyTags(t.Context(), f.subjects, time.Minute, time.Millisecond, writer)
		done <- errors.Join(err, writer.Close())
	}()
	// Publish only after the verification has found the first tag missing.
	lines := bufio.NewScanner(reader)
	if !lines.Scan() || lines.Text() != "waiting for "+f.subjects[0].tag.String() {
		t.Fatalf("first line %q, want that it waits for the image", lines.Text())
	}
	if err := publishTags(t.Context(), f.subjects, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	last := ""
	for lines.Scan() {
		last = lines.Text()
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if want := f.subjects[1].tag.String() + " is " + f.subjects[1].digest.DigestStr(); last != want {
		t.Fatalf("last line %q, want %q", last, want)
	}

	f = newFixture(t)
	f.occupy(t, f.subjects[0])
	var different *differentBytesError
	if err := verifyTags(t.Context(), f.subjects, time.Minute, time.Millisecond, &bytes.Buffer{}); !errors.As(err, &different) {
		t.Fatalf("other bytes: %v, want an immediate refusal", err)
	}
}

func TestReadSubjectsNeedsOneImageAndOneChart(t *testing.T) {
	image := `{"kind":"image","image":"ghcr.io/o/r","digest":"sha256:` + strings.Repeat("1", 64) + `"}`
	chart := `{"kind":"chart-digest","chart":"ghcr.io/o/c","digest":"sha256:` + strings.Repeat("2", 64) + `"}`
	for label, test := range map[string]struct {
		content string
		valid   bool
	}{
		"complete":        {`{"version":"1.2.0","artifacts":[` + image + `,` + chart + `]}`, true},
		"no chart":        {`{"version":"1.2.0","artifacts":[` + image + `]}`, false},
		"two images":      {`{"version":"1.2.0","artifacts":[` + image + `,` + image + `]}`, false},
		"a third subject": {`{"version":"1.2.0","artifacts":[` + image + `,` + chart + `,` + chart + `]}`, false},
		"no version":      {`{"artifacts":[` + image + `,` + chart + `]}`, false},
		"a bad digest":    {`{"version":"1.2.0","artifacts":[` + strings.Replace(image, "sha256:1", "sha256:x", 1) + `,` + chart + `]}`, false},
		"no JSON":         {`release`, false},
	} {
		file := filepath.Join(t.TempDir(), "manifest.json")
		if err := os.WriteFile(file, []byte(test.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readSubjects(file); (err == nil) != test.valid {
			t.Errorf("%s: %v", label, err)
		}
	}
}

func TestPushChartWritesNoVersionTag(t *testing.T) {
	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "helm")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	f := newFixture(t)
	repository := f.host + "/owner/charts/hikyo"
	var out bytes.Buffer
	if err := run(t.Context(), []string{"push-chart", "dist/hikyo-1.2.0.tgz", repository}, &out); err != nil {
		t.Fatal(err)
	}
	pushed, err := name.NewDigest(repository + "@" + strings.TrimSpace(out.String()))
	if err != nil {
		t.Fatalf("output %q is no digest: %v", out.String(), err)
	}
	if _, err := remote.Image(pushed); err != nil {
		t.Fatal(err)
	}
	if err := checkTag(f.subjects[1]); !errors.Is(err, errUnused) {
		t.Fatalf("the version tag after the push: %v, want unused", err)
	}
	for _, refused := range []string{"other.tgz", "two-versions.tgz"} {
		if err := run(t.Context(), []string{"push-chart", refused, repository}, &out); err == nil {
			t.Fatalf("push-chart accepted %s", refused)
		}
	}
}

func TestRunRefusesUnknownArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"publish-tags"}, {"push-chart", "a"}, {"other", "a"}} {
		if err := run(t.Context(), args, &bytes.Buffer{}); err == nil || err.Error() != usage {
			t.Errorf("%q: %v, want the usage", args, err)
		}
	}
}
