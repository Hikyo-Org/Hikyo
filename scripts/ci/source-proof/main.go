// Command source-proof verifies reusable, exact-source full CI evidence.
// It reads only GitHub metadata and immutable repository files. It never treats
// a candidate-authored artifact or a same-name check as validation authority.
package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

const proofSchema = "hikyo.dev/source-validation/v1"

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var repoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// The repository is pasted into API paths, where a dot segment would change the route.
func validRepository(name string) bool {
	if !repoPattern.MatchString(name) {
		return false
	}
	owner, repo, _ := strings.Cut(name, "/")
	return owner != "." && owner != ".." && repo != "." && repo != ".."
}

type proof struct {
	Schema              string `json:"schema"`
	Repository          string `json:"repository"`
	RepositoryID        int64  `json:"repository_id"`
	Commit              string `json:"commit"`
	Ref                 string `json:"ref"`
	WorkflowPath        string `json:"workflow_path"`
	Event               string `json:"event"`
	RunID               int64  `json:"run_id"`
	RunAttempt          int64  `json:"run_attempt"`
	WorkflowID          int64  `json:"workflow_id"`
	AuthorityCommit     string `json:"authority_commit"`
	ConfigurationSHA256 string `json:"configuration_sha256"`
	// Set only for a narrowed promotion: the dev push run that proved the rest.
	DevCommit     string `json:"dev_commit,omitzero"`
	DevRunID      int64  `json:"dev_run_id,omitzero"`
	DevRunAttempt int64  `json:"dev_run_attempt,omitzero"`
	// Set only when this run raced a part of the packages: the queue or ci-main run
	// of an earlier main commit that raced them all.
	RaceCommit     string `json:"race_commit,omitzero"`
	RaceRunID      int64  `json:"race_run_id,omitzero"`
	RaceRunAttempt int64  `json:"race_run_attempt,omitzero"`
}

type options struct {
	Repository, Mode, Commit, Authority, Output, GitHubOutput, FailureClass string
	Latest, FullRace                                                        bool
}

// readError marks a failed or unreadable GitHub answer, or authority that moved
// mid-check, as opposed to a proof that is missing or wrong: "could not look" is
// not "not green".
type readError struct{ err error }

func (e readError) Error() string { return e.err.Error() }
func (e readError) Unwrap() error { return e.err }

// The classes a caller may read from --failure-class. A caller that runs this
// through "go run" cannot see the exit status, so it pre-writes lookupFailedClass
// and only a definite verdict replaces it: a build failure or a crash before the
// verdict leaves "could not look", never "not green".
const (
	lookupFailedClass = "lookup"
	notGreenClass     = "not-green"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := execute(ctx, os.Args[1:], os.Stdout, nil); err != nil {
		fmt.Fprintln(os.Stderr, "source proof:", err)
		os.Exit(1)
	}
}

// execute runs the proof. When --failure-class names a file, a failed GitHub read
// writes lookupFailedClass to it and a definite verdict (the proof is missing or
// wrong) writes notGreenClass; a refusal of the arguments writes nothing. Once the
// proof has passed, a failure to write the receipt or the outputs is not a verdict
// about the commit and is classified as a lookup failure. A nil api reads GitHub
// through the gh CLI; tests pass their own.
func execute(ctx context.Context, args []string, stdout io.Writer, api reader) (err error) {
	var opt options
	flags := flag.NewFlagSet("source-proof", flag.ContinueOnError)
	flags.StringVar(&opt.Repository, "repository", "", "canonical OWNER/REPO")
	flags.StringVar(&opt.Mode, "mode", "", "main, dev, or macos for the macOS run that a stable release needs")
	flags.StringVar(&opt.Commit, "commit", "", "exact source SHA")
	flags.StringVar(&opt.Authority, "authority-commit", "", "immutable approved main definition SHA")
	flags.StringVar(&opt.Output, "output", "", "small verified JSON receipt")
	flags.StringVar(&opt.GitHubOutput, "github-output", "", "append validated Actions outputs")
	flags.StringVar(&opt.FailureClass, "failure-class", "", "file that receives \"lookup\" when the failure was a failed GitHub read and \"not-green\" for a definite no")
	candidate := flags.Bool("candidate-only", false, "check dev tip eligibility without issuing a validation receipt")
	flags.BoolVar(&opt.Latest, "latest", false, "select last fully validated dev ancestor")
	flags.BoolVar(&opt.FullRace, "full-race", false, "refuse a main commit whose own run raced only some packages, as a stable release does")
	if err := flags.Parse(args); err != nil {
		return err
	}
	decided, passed := false, false
	defer func() {
		var read readError
		switch {
		case err == nil || opt.FailureClass == "":
		case errors.As(err, &read), passed:
			_ = os.WriteFile(opt.FailureClass, []byte(lookupFailedClass+"\n"), 0o600)
		case decided:
			_ = os.WriteFile(opt.FailureClass, []byte(notGreenClass+"\n"), 0o600)
		}
	}()
	if flags.NArg() != 0 || !validRepository(opt.Repository) || (opt.Mode != "main" && opt.Mode != "dev" && opt.Mode != "macos") ||
		(opt.Latest && (opt.Mode != "dev" || opt.Commit != "")) || (!opt.Latest && !shaPattern.MatchString(opt.Commit)) ||
		(opt.Authority != "" && !shaPattern.MatchString(opt.Authority)) || (opt.FullRace && opt.Mode != "main") {
		return errors.New("require --repository OWNER/REPO --mode main|dev|macos and either --commit SHA or --mode dev --latest")
	}
	if api == nil {
		gh := os.Getenv("GH_BIN")
		if gh == "" {
			gh = "gh"
		}
		api = githubCLI{binary: gh}
	}
	r := resolver{api: api, requested: opt.Repository}
	if *candidate {
		if opt.Mode != "dev" || opt.Latest || opt.Authority == "" || opt.Output != "" || opt.GitHubOutput != "" || opt.FailureClass != "" {
			return errors.New("candidate-only requires exact dev and authority commits and cannot publish proof")
		}
		return r.candidate(ctx, opt)
	}
	decided = true
	verified, err := r.resolve(ctx, opt)
	if err != nil {
		return err
	}
	passed = true
	data, err := json.Marshal(verified, jsonwire.Stable, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if opt.Output != "" {
		if err := os.WriteFile(opt.Output, data, 0o600); err != nil {
			return fmt.Errorf("write receipt: %w", err)
		}
	}
	if opt.GitHubOutput != "" {
		f, err := os.OpenFile(opt.GitHubOutput, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		_, writeErr := fmt.Fprintf(f, "commit=%s\nrun_id=%d\nrun_attempt=%d\nworkflow_path=%s\nconfiguration_sha256=%s\n", verified.Commit, verified.RunID, verified.RunAttempt, verified.WorkflowPath, verified.ConfigurationSHA256)
		if err := errors.Join(writeErr, f.Close()); err != nil {
			return err
		}
	}
	_, err = stdout.Write(data)
	return err
}

type reader interface {
	read(context.Context, string, any) error
}

type githubCLI struct{ binary string }

type boundedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(data []byte) (int, error) {
	if len(data) > b.limit-b.Len() {
		return 0, errors.New("GitHub response exceeded limit")
	}
	return b.Buffer.Write(data)
}

var errBadGateway = errors.New("HTTP 502")

func (g githubCLI) read(ctx context.Context, endpoint string, target any) error {
	cmd := exec.CommandContext(ctx, g.binary, "api", "--hostname", "github.com", "--method", "GET", endpoint)
	var stdout = boundedBuffer{limit: 16 << 20}
	var stderr = boundedBuffer{limit: 8 << 10}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		// Do not forward raw command output, which can contain credentials or
		// provider-controlled terminal control sequences.
		// gh reports the status on stderr; only that fact leaves this function.
		if strings.Contains(stderr.String(), "HTTP 502") {
			err = fmt.Errorf("%w: %w", errBadGateway, err)
		}
		return readError{fmt.Errorf("GitHub read failed for %s: %w", endpoint, err)}
	}
	if err := decode(stdout.Bytes(), target); err != nil {
		return readError{err}
	}
	return nil
}

func decode(data []byte, target any) error {
	if err := uniqueMembers(data); err != nil {
		return err
	}
	d := jsontext.NewDecoder(bytes.NewReader(data))
	if err := json.UnmarshalDecode(d, target); err != nil {
		return err
	}
	if _, err := d.ReadValue(); !errors.Is(err, io.EOF) {
		return errors.New("GitHub response contains trailing data")
	}
	return nil
}

func uniqueMembers(data []byte) error {
	// The scanner reports duplicates itself, so the tokenizer must not stop first.
	d := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true))
	var value func() error
	value = func() error {
		token, err := d.ReadToken()
		if err != nil {
			return err
		}
		switch token.Kind() {
		case '{':
			seen := map[string]bool{}
			for d.PeekKind() != '}' {
				name, err := d.ReadToken()
				if err != nil {
					return err
				}
				if name.Kind() != '"' || seen[name.String()] {
					return errors.New("duplicate or invalid JSON member")
				}
				seen[name.String()] = true
				if err := value(); err != nil {
					return err
				}
			}
		case '[':
			for d.PeekKind() != ']' {
				if err := value(); err != nil {
					return err
				}
			}
		default:
			return nil
		}
		_, err = d.ReadToken()
		return err
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := d.ReadToken(); !errors.Is(err, io.EOF) {
		return errors.New("GitHub response contains multiple JSON documents")
	}
	return nil
}

func equalRepository(a repository, b repository) bool {
	return a.ID == b.ID && strings.EqualFold(a.FullName, b.FullName)
}
