package cli

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/compose"
)

// Which answers settle a record decides between a stuck client and lost audit
// evidence, so every class of answer is pinned here.
func TestFlushOfflineRecords(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	const total = offlineUploadMax + 1
	type answer struct {
		status       int
		code, detail string
		retryAfter   string
		noDate       bool
		missing      int  // records the reply does not account for
		duplicates   bool // the reply counts duplicates instead of accepted
	}
	ok, bad := answer{status: 200}, answer{status: 400, code: "bad_request", detail: receiptRefused}
	old := bad
	old.detail += "; fetch online to refresh the snapshot" // v1.0 and v1.1 servers
	throttled := answer{status: 429, code: "too_many_requests"}
	waitable := throttled
	waitable.retryAfter = "60"
	noDate, badGateway := bad, bad
	noDate.noDate = true
	badGateway.status = 502
	otherAccount := bad
	otherAccount.detail = receiptOtherAccount + "; retry with a token of that account"
	badRequest := func(detail string) []answer { return []answer{{status: 400, code: "bad_request", detail: detail}} }
	for _, tt := range []struct {
		name          string
		answers       []answer      // the last one repeats
		ahead         time.Duration // of the server; a minute behind when unset
		pending, kept int
		waits         int
		uploads       int  // expected uploads, checked when set
		alternate     bool // every second record belongs to another credential
		keepFails     bool
		wantErr       bool
	}{
		{name: "all accepted in bounded uploads", answers: []answer{ok}},
		{name: "refused upload does not block the next", answers: []answer{bad, ok}, kept: offlineUploadMax},
		{name: "progress survives throttling", answers: []answer{ok, throttled}, pending: 1, wantErr: true},
		{name: "throttling is waited out", answers: []answer{ok, waitable, ok}, waits: 1},
		{name: "throttling is not waited out forever", answers: []answer{waitable}, pending: total, waits: 1, wantErr: true},
		{name: "older server's refusal is set aside", answers: []answer{old}, kept: total},
		{name: "other service account stays pending", answers: []answer{otherAccount}, pending: total, wantErr: true},
		{name: "cut-off upload stays pending", answers: badRequest("body"), pending: total, wantErr: true},
		{name: "wrong id in config stays pending", answers: badRequest("environment"), pending: total, wantErr: true},
		{name: "refusal text with another status stays pending", answers: []answer{badGateway}, pending: total, wantErr: true},
		{name: "another account's records do not hold back ours", answers: []answer{otherAccount, ok}, alternate: true, uploads: 2, pending: total/2 + 1, wantErr: true},
		{name: "mixed credentials still use full uploads", answers: []answer{ok}, alternate: true, uploads: 2},
		{name: "another account's backlog is tried once", answers: []answer{otherAccount}, uploads: 1, pending: total, wantErr: true},
		{name: "unconfirmed success stays pending", answers: []answer{{status: 200, missing: offlineUploadMax}}, pending: total, wantErr: true},
		{name: "partly confirmed upload stays pending", answers: []answer{{status: 200, missing: 1}}, pending: total, wantErr: true},
		{name: "records the server already has are cleared", answers: []answer{{status: 200, duplicates: true}}},
		{name: "nothing is cleared when the kept copy fails", answers: []answer{bad}, keepFails: true, pending: total, wantErr: true},
		{name: "unknown server time stays pending", answers: []answer{noDate}, pending: total, wantErr: true},
		{name: "lost access stays pending", answers: []answer{{status: 403, code: "forbidden"}}, pending: total, wantErr: true},
		{name: "revoked login stays pending", answers: []answer{{status: 401, code: "unauthenticated"}}, pending: total, wantErr: true},
		{name: "not found stays pending", answers: []answer{{status: 404, code: "not_found"}}, pending: total, wantErr: true},
		{name: "fault stays pending", answers: []answer{{status: 500, code: "internal"}}, pending: total, wantErr: true},
		{name: "bare proxy 400 stays pending", answers: []answer{{status: 400}}, pending: total, wantErr: true},
		{name: "slightly fast clock is retried", answers: []answer{bad}, ahead: time.Minute, pending: total, wantErr: true},
		{name: "just inside the slack is retried", answers: []answer{bad}, ahead: -4 * time.Second, pending: total, wantErr: true},
		{name: "at the slack is set aside", answers: []answer{bad}, ahead: -5 * time.Second, kept: total},
		{name: "at the clock limit is retried", answers: []answer{bad}, ahead: 5 * time.Minute, pending: total, wantErr: true},
		{name: "past the clock limit is set aside", answers: []answer{bad}, ahead: 5*time.Minute + time.Second, kept: total},
		{name: "answer just after the record's time is retried", answers: []answer{bad}, ahead: -time.Second, pending: total, wantErr: true},
		{name: "far fast clock is set aside", answers: []answer{bad}, ahead: time.Hour, kept: total},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body apigen.ReconcileOfflineRecordsRequest
				if err := json.UnmarshalRead(r.Body, &body); err != nil || len(body.Records) == 0 || len(body.Records) > offlineUploadMax {
					t.Errorf("upload of %d records, err=%v", len(body.Records), err)
				}
				for _, rec := range body.Records {
					if rec.CredentialId != body.Records[0].CredentialId {
						t.Errorf("one upload mixes credentials %q and %q", body.Records[0].CredentialId, rec.CredentialId)
						break
					}
				}
				a := tt.answers[min(calls, len(tt.answers)-1)]
				calls++
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Date", now.Format(http.TimeFormat))
				if a.noDate {
					w.Header()["Date"] = nil
				}
				if a.retryAfter != "" {
					w.Header().Set("Retry-After", a.retryAfter)
				}
				w.WriteHeader(a.status)
				switch {
				case a.code != "":
					_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":"refused","detail":%q}}`, a.code, a.detail)
				case a.status == 200:
					accepted, duplicates := len(body.Records)-a.missing, 0
					if a.duplicates {
						accepted, duplicates = duplicates, accepted
					}
					_, _ = fmt.Fprintf(w, `{"accepted":%d,"duplicates":%d}`, accepted, duplicates)
				default:
					_, _ = fmt.Fprint(w, "plain proxy text")
				}
			}))
			defer server.Close()

			state := t.TempDir()
			var records []compose.OfflineRecord
			for i := range total {
				records = append(records, compose.OfflineRecord{
					RecordID: fmt.Sprintf("rec_%d", i), KeyID: "key_1", KeyName: "TOKEN", Classification: "config",
					OccurredAt: now.Add(cmp.Or(tt.ahead, -time.Minute)).Format(time.RFC3339Nano), CredentialID: "cred_1",
					Generation: "v1-00000000000000000000000000000000", ServedFrom: now.Add(-time.Hour).Format(time.RFC3339Nano),
					SnapshotReceipt: "receipt",
				})
			}
			for i := range records {
				if tt.alternate && i%2 == 1 {
					records[i].CredentialID = "cred_2"
				}
			}
			if err := compose.Append(state, records); err != nil {
				t.Fatal(err)
			}
			if tt.keepFails {
				if err := os.WriteFile(filepath.Join(state, compose.KeptOfflineDir), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stderr strings.Builder
			waits := 0
			client := &Client{HTTP: server.Client(), Entry: TrustEntry{Origin: server.URL},
				sleep: func(context.Context, time.Duration) error { waits++; return nil }}
			err := flushOfflineRecords(t.Context(), &stderr, client, "org_1", "prj_1", "env_1", state)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.uploads > 0 && calls != tt.uploads {
				t.Fatalf("uploads = %d, want %d", calls, tt.uploads)
			}
			if waits != tt.waits {
				t.Fatalf("waits = %d, want %d", waits, tt.waits)
			}
			left, _, perr := compose.Pending(state)
			if perr != nil || len(left) != tt.pending {
				t.Fatalf("pending = %d (%v), want %d", len(left), perr, tt.pending)
			}
			if kept := countKept(t, state); kept != tt.kept {
				t.Fatalf("kept = %d, want %d", kept, tt.kept)
			}
			if warned := strings.Contains(stderr.String(), "WARNING"); warned != (tt.kept > 0) {
				t.Fatalf("warning printed = %v, kept = %d: %s", warned, tt.kept, &stderr)
			}
		})
	}
}

func countKept(t *testing.T, state string) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(state, compose.KeptOfflineDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var batch []compose.OfflineRecord
		if err := json.Unmarshal(raw, &batch); err != nil {
			t.Fatal(err)
		}
		total += len(batch)
	}
	return total
}
