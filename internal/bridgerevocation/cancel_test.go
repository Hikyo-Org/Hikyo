package bridgerevocation_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// cancelingFetcher serves the list, then cancels the caller's context with cause while
// fetching asset (".json" or ".sigstore.json"); the transport reports a plain EOF.
func cancelingFetcher(t *testing.T, asset string, cancel func()) bridgerevocation.HTTPFetcher {
	t.Helper()
	fetcher := fetcherFor(t, "https://revocations.invalid/r", nil)
	fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/r"+asset) {
			cancel()
			return nil, io.EOF
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
	})
	return fetcher
}

// The caller giving up is never the endpoint's silence, whatever cause it gives and
// whichever asset was in flight: the check refuses, records nothing, and the error keeps
// the cancellation for errors.Is.
func TestACallerCancellationNeverFallsBack(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	for _, asset := range []string{".json", ".sigstore.json"} {
		for name, cause := range map[string]error{
			"plain cancel":                  nil,
			"cause wrapping ErrUnreachable": fmt.Errorf("the caller's own dependency: %w", bridgerevocation.ErrUnreachable),
		} {
			t.Run(asset+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				directory := t.TempDir()
				checker := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: cancelingFetcher(t, asset, func() { cancel(cause) }), Directory: directory, Now: func() time.Time { return testNow }}
				result, err := checker.Check(ctx, snapshot)
				if err == nil || result.Outcome == bridgerevocation.Unreachable {
					t.Fatalf("a canceled check fell back: %+v %v", result, err)
				}
				if !errors.Is(err, context.Canceled) || (cause != nil && !errors.Is(err, cause)) {
					t.Errorf("the cancellation is lost from %v", err)
				}
				if outcome, _, _, _ := bridgerevocation.LastCheck(directory); outcome == bridgerevocation.Unreachable {
					t.Errorf("a canceled check recorded a fallback")
				}

				// Fetch itself keeps the chain too, for any caller that is not a Checker.
				again, cancelAgain := context.WithCancelCause(t.Context())
				defer cancelAgain(nil)
				_, _, err = cancelingFetcher(t, asset, func() { cancelAgain(cause) }).Fetch(again)
				if !errors.Is(err, context.Canceled) || (cause != nil && !errors.Is(err, cause)) {
					t.Errorf("Fetch lost the cancellation: %v", err)
				}
			})
		}
	}
}
