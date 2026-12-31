// Command oci keeps the version tags of a stable release out of the registry until the
// release is public. The build pushes the chart by digest, publication adds the tags.
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

const usage = "usage: oci push-chart PACKAGE REPOSITORY | publish-tags MANIFEST | verify-tags MANIFEST"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "release OCI: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	switch {
	case len(args) == 3 && args[0] == "push-chart":
		digest, err := pushChart(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, digest)
		return err
	case len(args) == 2 && args[0] == "publish-tags":
		subjects, err := readSubjects(args[1])
		if err != nil {
			return err
		}
		return publishTags(ctx, subjects, out)
	case len(args) == 2 && args[0] == "verify-tags":
		subjects, err := readSubjects(args[1])
		if err != nil {
			return err
		}
		return verifyTags(ctx, subjects, 15*time.Minute, 10*time.Second, out)
	}
	return errors.New(usage)
}

// subject is one OCI artifact of a release: the bytes and the version tag they get.
type subject struct {
	digest name.Digest
	tag    name.Tag
}

// readSubjects reads the image and the chart from a release manifest that the caller has
// already authenticated.
func readSubjects(file string) ([]subject, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var manifest struct {
		Version   string `json:"version"`
		Artifacts []struct {
			Kind   string `json:"kind"`
			Image  string `json:"image"`
			Chart  string `json:"chart"`
			Digest string `json:"digest"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("release manifest: %w", err)
	}
	var subjects []subject
	found := map[string]int{}
	for _, artifact := range manifest.Artifacts {
		repository := artifact.Image
		switch artifact.Kind {
		case "image":
		case "chart-digest":
			repository = artifact.Chart
		default:
			continue
		}
		found[artifact.Kind]++
		digest, err := name.NewDigest(repository+"@"+artifact.Digest, name.StrictValidation)
		if err != nil {
			return nil, fmt.Errorf("release manifest: %w", err)
		}
		tag, err := name.NewTag(repository+":"+manifest.Version, name.StrictValidation)
		if err != nil {
			return nil, fmt.Errorf("release manifest: %w", err)
		}
		subjects = append(subjects, subject{digest: digest, tag: tag})
	}
	if len(subjects) != 2 || found["image"] != 1 || found["chart-digest"] != 1 {
		return nil, errors.New("release manifest must name exactly one image and one chart")
	}
	return subjects, nil
}

var errUnused = errors.New("tag does not exist")

// checkTag returns nil when the tag holds the released bytes and errUnused when the
// registry says that it does not exist. Everything else is a refusal.
func checkTag(s subject, options ...remote.Option) error {
	found, err := remote.Head(s.tag, options...)
	var response *transport.Error
	if errors.As(err, &response) && response.StatusCode == http.StatusNotFound {
		return errUnused
	}
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", s.tag, err)
	}
	if found.Digest.String() != s.digest.DigestStr() {
		return &differentBytesError{tag: s.tag, found: found.Digest, want: s.digest.DigestStr()}
	}
	return nil
}

type differentBytesError struct {
	tag   name.Tag
	found v1.Hash
	want  string
}

func (e *differentBytesError) Error() string {
	return fmt.Sprintf("%s already holds %s, not the released %s", e.tag, e.found, e.want)
}

// publishTags gives the released digests their version tag. It never moves a tag, and a
// repeated run leaves a tag that already holds the released bytes alone.
func publishTags(ctx context.Context, subjects []subject, out io.Writer) error {
	options := []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain)}
	// Read everything before the first write, so a refusal leaves no half-tagged release.
	missing := map[name.Tag]*remote.Descriptor{}
	for _, s := range subjects {
		err := checkTag(s, options...)
		if err == nil {
			continue
		}
		if !errors.Is(err, errUnused) {
			return err
		}
		released, err := remote.Get(s.digest, options...)
		if err != nil {
			return fmt.Errorf("cannot read the released %s: %w", s.digest, err)
		}
		missing[s.tag] = released
	}
	for _, s := range subjects {
		if released := missing[s.tag]; released != nil {
			if err := remote.Tag(s.tag, released, options...); err != nil {
				return fmt.Errorf("cannot create %s: %w", s.tag, err)
			}
		}
		if err := checkTag(s, options...); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "%s is %s\n", s.tag, s.digest.DigestStr()); err != nil {
			return err
		}
	}
	return nil
}

// verifyTags waits until an anonymous client gets the released bytes under every version tag.
func verifyTags(ctx context.Context, subjects []subject, limit, interval time.Duration, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for _, s := range subjects {
		var last error
		for waiting := false; ; waiting = true {
			err := checkTag(s, remote.WithContext(ctx), remote.WithAuth(authn.Anonymous))
			if err == nil {
				break
			}
			var different *differentBytesError
			if errors.As(err, &different) {
				return err
			}
			if ctx.Err() == nil {
				last = err
			}
			if !waiting {
				if _, err := fmt.Fprintf(out, "waiting for %s\n", s.tag); err != nil {
					return err
				}
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("%s: %w", s.tag, errors.Join(ctx.Err(), last))
			case <-time.After(interval):
			}
		}
		if _, err := fmt.Fprintf(out, "%s is %s\n", s.tag, s.digest.DigestStr()); err != nil {
			return err
		}
	}
	return nil
}

// pushChart uploads a packaged chart to repository by digest and returns that digest.
// `helm push` always creates the version tag, so it pushes to a registry inside this
// process and only the manifest and blobs that Helm made are copied.
func pushChart(ctx context.Context, pkg, repository string) (string, error) {
	target, err := name.NewRepository(repository, name.StrictValidation)
	if err != nil {
		return "", err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	server := &http.Server{Handler: registry.New(registry.Logger(log.New(io.Discard, "", 0))), ReadHeaderTimeout: time.Minute}
	defer func() { _ = server.Close() }()
	go func() { _ = server.Serve(listener) }()

	local := listener.Addr().String() + "/local"
	// #nosec G204 -- Fixed command; the arguments are the workflow's own package and a loopback address.
	helm := exec.CommandContext(ctx, "helm", "push", pkg, "oci://"+local, "--plain-http")
	helm.Stdout, helm.Stderr = os.Stderr, os.Stderr
	if err := helm.Run(); err != nil {
		return "", fmt.Errorf("helm push: %w", err)
	}
	source, err := name.NewRepository(local + "/" + path.Base(repository))
	if err != nil {
		return "", err
	}
	tags, err := remote.List(source, remote.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("read the packaged chart: %w", err)
	}
	if len(tags) != 1 {
		return "", fmt.Errorf("the packaged chart has %d versions, want 1", len(tags))
	}
	chart, err := remote.Image(source.Tag(tags[0]), remote.WithContext(ctx))
	if err != nil {
		return "", err
	}
	digest, err := chart.Digest()
	if err != nil {
		return "", err
	}
	if err := remote.Write(target.Digest(digest.String()), chart, remote.WithContext(ctx),
		remote.WithAuthFromKeychain(authn.DefaultKeychain)); err != nil {
		return "", fmt.Errorf("push the chart: %w", err)
	}
	return digest.String(), nil
}
