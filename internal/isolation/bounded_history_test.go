package isolation

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

const (
	finishedRows = 5000
	keptHistory  = 200
)

// finishedStart is when the first history row was created.
var finishedStart = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// finishedAt makes finish order the reverse of id and creation order, so a cut
// that follows either of those keeps the wrong rows. The rows on both sides of
// the cut finish together, and the higher id wins.
func finishedAt(n int) time.Time {
	if n == keptHistory-1 {
		n = keptHistory
	}
	return finishedStart.Add(time.Duration(2*finishedRows-n) * time.Minute)
}

func historyID(prefix string, n int) string {
	return fmt.Sprintf("%s_0193f0b4-1f2a-7c31-9c1e-%012d", prefix, n)
}

// insertRows sends the tuples in batches: SQLite caps one statement's size.
func insertRows(t *testing.T, db *store.DB, into string, tuples []string) {
	t.Helper()
	for batch := range slices.Chunk(tuples, 500) {
		execRaw(t, db, "INSERT INTO "+into+" VALUES "+strings.Join(batch, ","))
	}
}

type boundedList struct {
	Items []struct {
		ID string `json:"id"`
	} `json:"items"`
	HistoryTruncated bool `json:"history_truncated"`
}

// keptIDs names the most recently finished rows, oldest created first.
func keptIDs(prefix string) []string {
	ids := make([]string, 0, keptHistory)
	for n := range keptHistory - 1 {
		ids = append(ids, historyID(prefix, n))
	}
	return append(ids, historyID(prefix, keptHistory))
}

// deleteCut removes the finished rows the listing leaves out, so that exactly
// the kept number is left: a complete listing, not a cut one.
func deleteCut(t *testing.T, db *store.DB, table, prefix string) {
	t.Helper()
	execRaw(t, db, fmt.Sprintf("DELETE FROM %s WHERE id = '%s' OR (id > '%s' AND id < '%s')",
		table, historyID(prefix, keptHistory-1), historyID(prefix, keptHistory), historyID(prefix, finishedRows)))
}

// requireBounded lists path and checks that exactly these rows come back, in
// this order.
func requireBounded(t *testing.T, e accessWireEnv, path string, want []string, truncated bool) {
	t.Helper()
	status, body := e.call(t, http.MethodGet, path, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, status, body)
	}
	var list boundedList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s %s: %d rows, %d bytes", e.db.Engine(), path[strings.LastIndex(path, "/")+1:], len(list.Items), len(body))
	got := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		got = append(got, item.ID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("listed %d rows, want %d: every live row and the %d most recently finished, in list order", len(got), len(want), keptHistory)
	}
	if list.HistoryTruncated != truncated {
		t.Errorf("history_truncated = %t, want %t", list.HistoryTruncated, truncated)
	}
}

// withLists serves the bounded listings for the wire environment.
func withLists(t *testing.T, db *store.DB) (accessWireEnv, string) {
	t.Helper()
	e := newAccessWireEnv(t, db)
	srv := httptest.NewServer(server.New(&server.API{
		Auth: e.auth, Dynamic: &service.Dynamic{DB: db}, Approvals: &service.Approvals{DB: db},
		DeveloperCredentials: &service.DeveloperCredentials{DB: db}, Access: &service.Access{DB: db}, Version: "wire",
	}, nil))
	t.Cleanup(srv.Close)
	e.srv = srv
	return e, "/api/v1/orgs/" + e.org + "/projects/" + e.project + "/environments/" + e.env
}

func TestLeaseListKeepsLiveRowsAndBoundsHistory(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, base := withLists(t, db)
		provider := historyID("dpr", 0)
		execRaw(t, db, fmt.Sprintf(`INSERT INTO dynamic_providers (id,org_id,project_id,kind,origin,tls_mode,grant_role,authority_principal_id,state,created_at) VALUES ('%s','%s','%s','postgres','postgres://db.example/app','verify-full','reader','%s','active',%s)`,
			provider, e.org, e.project, e.admin, ts))
		lease := func(id, state string, created, transition time.Time) string {
			return fmt.Sprintf("('%s','%s','%s','%s','%s','%s','human','hikyo_%s','%s',%s,%s,3600,%s,%s,%s)",
				id, e.org, e.project, e.env, provider, e.admin, id, state, pkiStamp(db, created), pkiStamp(db, created.Add(time.Hour)),
				pkiStamp(db, transition), pkiStamp(db, transition), pkiStamp(db, created))
		}
		var rows, live []string
		terminal := []string{"revoked", "expired", "failed"}
		for n := range finishedRows {
			rows = append(rows, lease(historyID("lse", n), terminal[n%len(terminal)], finishedStart.Add(time.Duration(n)*time.Minute), finishedAt(n)))
		}
		// Every live state, moved last long before any of the history finished.
		for n, state := range []string{"minting", "active", "renewing", "revoking", "unknown"} {
			id := historyID("lse", finishedRows+n)
			live = append(live, id)
			rows = append(rows, lease(id, state, finishedStart.Add(-time.Hour), finishedStart.Add(-time.Hour)))
		}
		insertRows(t, db, "dynamic_leases (id,org_id,project_id,environment_id,provider_id,principal_id,principal_class,provider_handle,state,issued_at,expires_at,max_ttl_seconds,last_transition_at,next_attempt_at,created_at)", rows)

		want := slices.Concat(keptIDs("lse"), live) // by id
		requireBounded(t, e, base+"/leases", want, true)
		deleteCut(t, db, "dynamic_leases", "lse")
		requireBounded(t, e, base+"/leases", want, false)
	})
}

func TestApprovalRequestListKeepsActiveRowsAndBoundsHistory(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, base := withLists(t, db)
		request := func(id, state string, created time.Time, resolved string) string {
			return fmt.Sprintf(`('%s','%s','%s','%s','%s',1,'%s','["%s"]','[]','["%s","%s"]','%s',1,'rotate the database password','%s',%s,%s,%s)`,
				id, e.org, e.project, e.env, historyID("apl", 0), e.admin, historyID("pcv", 0), historyID("key", 0), historyID("key", 1),
				strings.Repeat("a", 64), state, pkiStamp(db, created), pkiStamp(db, created.Add(time.Hour)), resolved)
		}
		vote := func(n int) string {
			return fmt.Sprintf("('%s','%s','%s','%s','%s','%s','approve',%s)",
				historyID("apv", n), e.org, e.project, e.env, historyID("apr", n), e.admin, pkiStamp(db, finishedStart))
		}
		var rows, votes, active []string
		terminal := []string{"merged", "rejected", "expired", "invalidated", "bypassed"}
		for n := range finishedRows {
			rows = append(rows, request(historyID("apr", n), terminal[n%len(terminal)], finishedStart.Add(time.Duration(n)*time.Minute), pkiStamp(db, finishedAt(n))))
			votes = append(votes, vote(n))
		}
		for n, state := range []string{"open", "approved"} {
			id := historyID("apr", finishedRows+n)
			active = append(active, id)
			rows = append(rows, request(id, state, finishedStart.Add(-time.Hour), "NULL"))
			votes = append(votes, vote(finishedRows+n))
		}
		insertRows(t, db, "approval_requests (id,org_id,project_id,environment_id,policy_id,policy_version,requester_principal_id,version_ids,closed_version_ids,key_ids,preview_token_digest,base_revision,purpose,state,created_at,expires_at,resolved_at)", rows)
		insertRows(t, db, "approval_votes (id,org_id,project_id,environment_id,request_id,principal_id,decision,created_at)", votes)

		kept := keptIDs("apr")
		slices.Reverse(kept)
		want := slices.Concat(kept, active) // newest created first
		requireBounded(t, e, base+"/approval-requests", want, true)
		deleteCut(t, db, "approval_requests", "apr")
		requireBounded(t, e, base+"/approval-requests", want, false)
	})
}

func TestDeveloperCredentialListKeepsLiveRowsAndBoundsHistory(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, _ := withLists(t, db)
		now := time.Now().UTC()
		var principals, rows []string
		credential := func(n int, created, expires time.Time, revoked string) {
			principals = append(principals, fmt.Sprintf("('%s','machine',%s)", historyID("devp", n), ts))
			verifier := fmt.Sprintf("%064x", n)
			if db.Engine() == store.EnginePostgres {
				verifier = `'\x` + verifier + `'`
			} else {
				verifier = "X'" + verifier + "'"
			}
			rows = append(rows, fmt.Sprintf("('%s','%s','%s','%s','%s','%s',%s,'hik_dev_example','ses_gone','','','','local',1,1,%s,%s,%s)",
				historyID("devc", n), historyID("devp", n), e.admin, e.org, e.project, e.env, verifier, pkiStamp(db, created), pkiStamp(db, expires), revoked))
		}
		for n := range finishedRows {
			// A third expired, a third was revoked while live, and a third was swept
			// up by a bulk revocation long after it expired, which is not recent.
			ended, revoked := finishedAt(n), "NULL"
			expires := ended
			switch n % 3 {
			case 1:
				expires, revoked = ended.Add(time.Hour), pkiStamp(db, ended)
			case 2:
				revoked = pkiStamp(db, now)
			}
			credential(n, finishedStart.Add(-time.Hour+time.Duration(n)*time.Second), expires, revoked)
		}
		credential(finishedRows, now.Add(-time.Hour), now.Add(time.Hour), "NULL")
		want := append(keptIDs("devc"), historyID("devc", finishedRows)) // oldest created first
		insertRows(t, db, "principals (id,kind,created_at)", principals)
		insertRows(t, db, "developer_credentials (id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at)", rows)

		mine, project := "/api/v1/auth/developer-credentials", "/api/v1/orgs/"+e.org+"/projects/"+e.project+"/developer-credentials"
		requireBounded(t, e, mine, want, true)
		requireBounded(t, e, project, want, true)
		deleteCut(t, db, "developer_credentials", "devc")
		requireBounded(t, e, mine, want, false)
	})
}

// accessRequestRow is one raw access_requests tuple. A nil time is NULL.
func accessRequestRow(db *store.DB, e accessWireEnv, id, state string, created, reviewExpires time.Time, expires, resolved *time.Time) string {
	stamp := func(at *time.Time) string {
		if at == nil {
			return "NULL"
		}
		return pkiStamp(db, *at)
	}
	granted := "NULL"
	if expires != nil {
		granted = pkiStamp(db, created)
	}
	return fmt.Sprintf(`('%s','%s','%s','%s','%s',1,'%s','["reveal"]',600,'incident 42','%s',%s,%s,%s,%s,%s)`,
		id, e.org, e.project, e.env, historyID("xpol", 0), e.admin, state,
		pkiStamp(db, created), pkiStamp(db, reviewExpires), granted, stamp(expires), stamp(resolved))
}

const accessRequestColumns = "access_requests (id,org_id,project_id,environment_id,policy_id,policy_version,requester_principal_id,capabilities,duration_seconds,reason,state,created_at,review_expires_at,granted_at,expires_at,resolved_at)"

func TestAccessRequestListKeepsLiveRowsAndBoundsHistory(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, base := withLists(t, db)
		old, later := finishedStart.Add(-time.Hour), time.Now().UTC().Add(time.Hour)
		var rows []string
		terminal := []string{"rejected", "cancelled", "expired", "invalidated", "revoked"}
		for n := range finishedRows {
			id, created, ended := historyID("xreq", n), finishedStart.Add(time.Duration(n)*time.Minute), finishedAt(n)
			switch n {
			case 0: // A lapsed grant the sweep has not reached yet.
				rows = append(rows, accessRequestRow(db, e, id, "granted", created, ended, &ended, nil))
			case 1: // A lapsed open request the sweep has not reached yet.
				rows = append(rows, accessRequestRow(db, e, id, "open", created, ended, nil, nil))
			default:
				rows = append(rows, accessRequestRow(db, e, id, terminal[n%len(terminal)], created, ended, nil, &ended))
			}
		}
		// Live rows older than the whole history.
		open, granted := historyID("xreq", finishedRows), historyID("xreq", finishedRows+1)
		rows = append(rows,
			accessRequestRow(db, e, open, "open", old, later, nil, nil),
			accessRequestRow(db, e, granted, "granted", old, old, &later, nil))
		// Lapsed long ago and not swept: finished all the same, so cut.
		rows = append(rows,
			accessRequestRow(db, e, historyID("xreq", finishedRows+2), "open", old, old, nil, nil),
			accessRequestRow(db, e, historyID("xreq", finishedRows+3), "granted", old, old, &old, nil),
			// Lapsed long ago and swept just now: ranked by its deadline.
			accessRequestRow(db, e, historyID("xreq", finishedRows+4), "expired", old, old, nil, &later))
		insertRows(t, db, accessRequestColumns, rows)

		kept := keptIDs("xreq")
		slices.Reverse(kept)
		want := append(kept, open, granted) // newest created first, then id
		requireBounded(t, e, base+"/access-requests", want, true)
		deleteCut(t, db, "access_requests", "xreq")
		execRaw(t, db, fmt.Sprintf("DELETE FROM access_requests WHERE id IN ('%s','%s','%s')",
			historyID("xreq", finishedRows+2), historyID("xreq", finishedRows+3), historyID("xreq", finishedRows+4)))
		requireBounded(t, e, base+"/access-requests", want, false)
	})
}

// Past the live bound the oldest are kept, the caller's own are added, and the
// answer says how many there are.
func TestAccessRequestListBoundsLiveRows(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, base := withLists(t, db)
		other := e
		other.admin = domain.PrincipalID(historyID("usr", 0))
		execRaw(t, db, fmt.Sprintf("INSERT INTO principals (id,kind,created_at) VALUES ('%s','human',%s)", other.admin, ts))
		later := time.Now().UTC().Add(time.Hour)
		live := func(who accessWireEnv, n int) string {
			return accessRequestRow(db, who, historyID("xreq", n), "open", finishedStart.Add(time.Duration(n)*time.Minute), later, nil, nil)
		}
		var rows, want []string
		for n := range 1100 {
			rows = append(rows, live(other, n))
		}
		// The caller's own: one inside the bound, two newer than everything.
		rows[5] = live(e, 5)
		rows = append(rows, live(e, 1100), live(e, 1101))
		insertRows(t, db, accessRequestColumns, rows)
		total := func() (ids []string, live int) {
			t.Helper()
			status, body := e.call(t, http.MethodGet, base+"/access-requests", nil)
			if status != http.StatusOK {
				t.Fatalf("GET = %d %s", status, body)
			}
			var list struct {
				boundedList
				LiveTotal int `json:"live_total"`
			}
			if err := json.Unmarshal(body, &list); err != nil {
				t.Fatal(err)
			}
			for _, item := range list.Items {
				ids = append(ids, item.ID)
			}
			return ids, list.LiveTotal
		}
		for _, n := range []int{1101, 1100} {
			want = append(want, historyID("xreq", n))
		}
		for n := 999; n >= 0; n-- {
			want = append(want, historyID("xreq", n))
		}
		got, count := total()
		if !slices.Equal(got, want) || count != 1102 {
			t.Errorf("listed %d rows with live_total %d, want the oldest 1000 and the caller's 2 of 1102", len(got), count)
		}
		execRaw(t, db, fmt.Sprintf("DELETE FROM access_requests WHERE id >= '%s' AND id < '%s'", historyID("xreq", 1000), historyID("xreq", 1100)))
		// 1002 live: the two past the bound are the caller's, so all are listed.
		if got, count := total(); len(got) != 1002 || count != 0 {
			t.Errorf("listed %d rows with live_total %d, want all 1002 and no total", len(got), count)
		}
		execRaw(t, db, fmt.Sprintf("DELETE FROM access_requests WHERE id IN ('%s','%s')", historyID("xreq", 1100), historyID("xreq", 1101)))
		if got, count := total(); len(got) != 1000 || count != 0 {
			t.Errorf("listed %d rows with live_total %d, want all 1000 and no total", len(got), count)
		}
	})
}

// The queue concatenates its live and finished halves, so with less history
// than the bound every row comes back exactly once only if the two predicates
// are complements.
func TestAccessRequestQueueHalvesAreComplements(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, base := withLists(t, db)
		past, future := time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(time.Hour)
		var rows, want []string
		add := func(state string, review time.Time, expires, resolved *time.Time) {
			id := historyID("xreq", len(rows))
			want = append(want, id)
			rows = append(rows, accessRequestRow(db, e, id, state, past, review, expires, resolved))
		}
		for _, state := range []string{"open", "granted", "rejected", "cancelled", "expired", "invalidated", "revoked"} {
			for _, review := range []time.Time{past, future} {
				for _, expires := range []*time.Time{nil, &past, &future} {
					// The table forbids a granted open request and an unexpiring grant.
					if (state == "open" && expires != nil) || (state == "granted" && expires == nil) {
						continue
					}
					var resolved *time.Time
					if state != "open" && state != "granted" {
						resolved = &past
					}
					add(state, review, expires, resolved)
				}
			}
		}
		insertRows(t, db, accessRequestColumns, rows)
		requireBounded(t, e, base+"/access-requests", want, false)
	})
}
