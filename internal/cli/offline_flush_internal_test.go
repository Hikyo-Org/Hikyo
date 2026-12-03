package cli

import (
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
		status int
		code   string
	}
	ok, bad := answer{status: 200}, answer{400, "bad_request"}
	for _, tt := range []struct {
		name          string
		answers       []answer // the last one repeats
		ahead         time.Duration
		pending, kept int
		wantErr       bool
	}{
		{name: "all accepted in bounded uploads", answers: []answer{ok}},
		{name: "refused upload does not block the next", answers: []answer{bad, ok}, kept: offlineUploadMax},
		{name: "progress survives throttling", answers: []answer{ok, {429, "too_many_requests"}}, pending: 1, wantErr: true},
		{name: "lost access stays pending", answers: []answer{{403, "forbidden"}}, pending: total, wantErr: true},
		{name: "revoked login stays pending", answers: []answer{{401, "unauthenticated"}}, pending: total, wantErr: true},
		{name: "not found stays pending", answers: []answer{{404, "not_found"}}, pending: total, wantErr: true},
		{name: "fault stays pending", answers: []answer{{500, "internal"}}, pending: total, wantErr: true},
		{name: "bare proxy 400 stays pending", answers: []answer{{status: 400}}, pending: total, wantErr: true},
		{name: "slightly fast clock is retried", answers: []answer{bad}, ahead: time.Minute, pending: total, wantErr: true},
		{name: "far fast clock is set aside", answers: []answer{bad}, ahead: time.Hour, kept: total},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			server := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body apigen.ReconcileOfflineRecordsRequest
				if err := json.UnmarshalRead(r.Body, &body); err != nil || len(body.Records) == 0 || len(body.Records) > offlineUploadMax {
					t.Errorf("upload of %d records, err=%v", len(body.Records), err)
				}
				a := tt.answers[min(calls, len(tt.answers)-1)]
				calls++
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Date", now.Format(http.TimeFormat))
				w.WriteHeader(a.status)
				switch {
				case a.code != "":
					fmt.Fprintf(w, `{"error":{"code":%q,"message":"refused"}}`, a.code)
				case a.status == 200:
					fmt.Fprint(w, `{}`)
				default:
					fmt.Fprint(w, "plain proxy text")
				}
			}))
			defer server.Close()

			state := t.TempDir()
			var records []compose.OfflineRecord
			for i := range total {
				records = append(records, compose.OfflineRecord{
					RecordID: fmt.Sprintf("rec_%d", i), KeyID: "key_1", KeyName: "TOKEN", Classification: "config",
					OccurredAt: now.Add(tt.ahead).Format(time.RFC3339Nano), CredentialID: "cred_1",
					Generation: "v1-00000000000000000000000000000000", ServedFrom: now.Add(-time.Hour).Format(time.RFC3339Nano),
					SnapshotReceipt: "receipt",
				})
			}
			if err := compose.Append(state, records); err != nil {
				t.Fatal(err)
			}
			var stderr strings.Builder
			client := &Client{HTTP: server.Client(), Entry: TrustEntry{Origin: server.URL}}
			err := flushOfflineRecords(t.Context(), &stderr, client, "org_1", "prj_1", "env_1", state)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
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
