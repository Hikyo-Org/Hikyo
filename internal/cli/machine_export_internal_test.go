package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

func TestMachineExportUsesAuthorizedDelivery(t *testing.T) {
	for _, tc := range []struct {
		name         string
		flags        []string
		projection   string
		secret       bool
		wantOK       bool
		wantRequests int
	}{
		{"config only", nil, "config-only", false, true, 1},
		{"explicit reveal", []string{"--reveal", "--dangerously-print"}, "", true, true, 1},
		{"incomplete reveal refused", []string{"--reveal", "--dangerously-print"}, "", false, false, 1},
		{"arbitrary history refused", []string{"--revision", "3"}, "", false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == api.PathPrefix+"/meta" {
					_ = jsonwire.Encode(w, apigen.Meta{ServerVersion: "fixture-current", ApiRevision: api.Revision})
					return
				}
				requests++
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/delivery") || r.URL.Query().Get("projection") != tc.projection || r.URL.Query().Get("cursor") != "" || r.URL.Query().Get("omit_snapshot_receipts") != "true" {
					t.Errorf("unexpected export request: %s %s", r.Method, r.URL)
				}
				if r.URL.Query().Get("parameters") != `{"PR_NUMBER":"123"}` || r.Header.Get("Authorization") != "Bearer automation-token" {
					t.Error("missing fetch parameters or machine authorization")
				}
				keys := []apigen.DeliveredKey{{Name: "APP_URL", Classification: apigen.KeyClassificationConfig, Presence: apigen.DeliveredKeyPresenceSet, Value: strPtr("https://pr-123.example.test")}}
				if tc.projection == "" {
					secret := apigen.DeliveredKey{Name: "PASSWORD", Classification: apigen.KeyClassificationSecret, Presence: apigen.DeliveredKeyPresenceSet}
					if tc.secret {
						secret.Value = strPtr("export-secret")
					}
					keys = append(keys, secret)
				}
				_ = jsonwire.Encode(w, apigen.DeliveryResponse{Revision: 7, Keys: keys})
			}))
			defer srv.Close()
			_, stateDir := machineState(t, srv.URL, SPKIFingerprint(srv.Certificate()))
			ios, stdout, stderr := composeIO(stateDir, t.TempDir(), "automation-token", nil)
			args := []string{"values", "export", "--format", "json", "--param", "PR_NUMBER=123", "--instance", "local", "--org", "org_one", "--project", "prj_one", "--env", "env_one"}
			args = append(args, tc.flags...)
			code := Run(t.Context(), ios, args)
			if (code == ExitOK) != tc.wantOK || requests != tc.wantRequests {
				t.Fatalf("exit=%d requests=%d stderr=%s", code, requests, stderr)
			}
			if !tc.wantOK {
				if stdout.Len() != 0 {
					t.Fatalf("refused export emitted partial output: %s", stdout)
				}
				return
			}
			var out apigen.ExportedValues
			if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Revision != 7 || out.Items[0].Value == nil || *out.Items[0].Value != "https://pr-123.example.test" {
				t.Fatalf("wrong delivered export: %s", stdout)
			}
			if note := strings.Contains(stderr.String(), "secret keys are not included without --reveal"); note != (tc.projection != "") {
				t.Fatalf("reveal note present=%v for projection %q: %q", note, tc.projection, stderr.String())
			}
			if strings.Contains(stdout.String(), "export-secret") != tc.secret {
				t.Fatal("secret disclosure did not match explicit request")
			}
		})
	}
}

func TestMachineExportRefusesOldServerAndUnexpectedConditionalResponse(t *testing.T) {
	for _, revision := range []int{2, api.Revision} {
		t.Run(string(rune('0'+revision)), func(t *testing.T) {
			requests := 0
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == api.PathPrefix+"/meta" {
					_ = jsonwire.Encode(w, apigen.Meta{ServerVersion: "fixture", ApiRevision: revision})
					return
				}
				requests++
				_ = jsonwire.Encode(w, apigen.DeliveryResponse{Current: true})
			}))
			defer srv.Close()
			client, err := NewClient(pinnedTestEntry("test", srv), "machine-test")
			if err != nil {
				t.Fatal(err)
			}
			out, err := machineExport(t.Context(), client, io.Discard, api.PathPrefix+"/orgs/org_test/projects/prj_test/environments/env_test", false, 0, nil)
			if err == nil || len(out.Items) != 0 {
				t.Fatalf("out=%v err=%v", out, err)
			}
			if revision < 3 && (requests != 0 || !strings.Contains(err.Error(), "needs revision 3")) {
				t.Fatalf("requests=%d err=%v", requests, err)
			}
			if revision >= 3 && (requests != 1 || !strings.Contains(err.Error(), "unconditional machine export")) {
				t.Fatalf("requests=%d err=%v", requests, err)
			}
		})
	}
}

// throttledDelivery answers each /delivery request with the next scripted
// Retry-After ("" for a 429 without one, "ok" for success) and counts requests.
func throttledDelivery(t *testing.T, script []string, requests *int) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == api.PathPrefix+"/meta" {
			_ = jsonwire.Encode(w, apigen.Meta{ServerVersion: "fixture-current", ApiRevision: api.Revision})
			return
		}
		step := script[min(*requests, len(script)-1)]
		*requests++
		if step == "ok" {
			_ = jsonwire.Encode(w, apigen.DeliveryResponse{Revision: 7})
			return
		}
		if step != "" {
			w.Header().Set("Retry-After", step)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		var body apigen.Error
		body.Error.Code, body.Error.Message = apigen.ErrorCodeTooManyRequests, "too many requests"
		_ = jsonwire.Encode(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A throttled export is recognisable without reading prose (#806): it exits
// with the distinct rate-limited code and prints the server's Retry-After.
func TestThrottledMachineExportExitsRateLimitedWithRetryAfter(t *testing.T) {
	requests := 0
	// 61 s is past the retry ceiling, so the CLI reports rather than sleeps.
	srv := throttledDelivery(t, []string{"61"}, &requests)
	_, stateDir := machineState(t, srv.URL, SPKIFingerprint(srv.Certificate()))
	ios, stdout, stderr := composeIO(stateDir, t.TempDir(), "automation-token", nil)
	code := Run(t.Context(), ios, []string{"values", "export", "--format", "json", "--instance", "local", "--org", "org_one", "--project", "prj_one", "--env", "env_one"})
	if code != ExitRateLimited {
		t.Fatalf("exit %d, want %d (rate limited); stderr=%s", code, ExitRateLimited, stderr)
	}
	if !strings.Contains(stderr.String(), "Retry-After: 61") {
		t.Fatalf("stderr does not carry the Retry-After seconds: %q", stderr)
	}
	if requests != 1 || stdout.Len() != 0 {
		t.Fatalf("requests=%d stdout=%q, want one request and no output", requests, stdout)
	}
}

// Cancelling during a Retry-After wait reports the cancellation, not the
// throttle: the caller stopped waiting, the server did not refuse again.
func TestMachineExportCancelledDuringThrottleWaitReportsCancellation(t *testing.T) {
	requests := 0
	srv := throttledDelivery(t, []string{"12", "ok"}, &requests)
	client, err := NewClient(pinnedTestEntry("test", srv), "machine-test")
	if err != nil {
		t.Fatal(err)
	}
	client.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	var stderr strings.Builder
	_, err = machineExport(t.Context(), client, &stderr, api.PathPrefix+"/orgs/org_test/projects/prj_test/environments/env_test", false, 0, nil)
	if !errors.Is(err, context.Canceled) || requests != 1 {
		t.Fatalf("err=%v requests=%d, want context.Canceled after one request", err, requests)
	}
}

func TestMachineExportRetriesThrottledReadWithinItsBound(t *testing.T) {
	for _, tc := range []struct {
		name         string
		script       []string
		wantSleeps   []time.Duration
		wantRequests int
		wantOK       bool
	}{
		{"honours Retry-After then succeeds", []string{"12", "ok"}, []time.Duration{12 * time.Second}, 2, true},
		{"stops after the retry cap", []string{"5"}, []time.Duration{5 * time.Second, 5 * time.Second}, maxThrottledRetries + 1, false},
		{"never sleeps past the total ceiling", []string{"40"}, []time.Duration{40 * time.Second}, 2, false},
		{"a wait beyond the ceiling is not slept", []string{"61"}, nil, 1, false},
		{"no Retry-After, no retry", []string{""}, nil, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			srv := throttledDelivery(t, tc.script, &requests)
			client, err := NewClient(pinnedTestEntry("test", srv), "machine-test")
			if err != nil {
				t.Fatal(err)
			}
			var slept []time.Duration
			client.sleep = func(_ context.Context, d time.Duration) error {
				slept = append(slept, d)
				return nil
			}
			var stderr strings.Builder
			out, err := machineExport(t.Context(), client, &stderr, api.PathPrefix+"/orgs/org_test/projects/prj_test/environments/env_test", false, 0, nil)
			if tc.wantOK != (err == nil) || requests != tc.wantRequests || !slices.Equal(slept, tc.wantSleeps) {
				t.Fatalf("err=%v requests=%d slept=%v, want ok=%v requests=%d slept=%v", err, requests, slept, tc.wantOK, tc.wantRequests, tc.wantSleeps)
			}
			if tc.wantOK {
				if out.Revision != 7 {
					t.Fatalf("revision %d after retry", out.Revision)
				}
				return
			}
			var ce *Error
			if !errors.As(err, &ce) || ce.Code != ExitRateLimited {
				t.Fatalf("final error %v is not the rate-limited exit", err)
			}
			if got := strings.Count(stderr.String(), "retrying in"); got != len(tc.wantSleeps) {
				t.Fatalf("announced %d retries on stderr, want %d: %q", got, len(tc.wantSleeps), stderr.String())
			}
		})
	}
}
