package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// incidentItemServer serves n open items the way the server pages them: a full
// page carries next_after, even when it is the last.
func incidentItemServer(t *testing.T, n int) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
		if err != nil || limit < 1 || limit > 500 {
			t.Errorf("limit %q", r.URL.Query().Get("limit"))
		}
		start := 0
		if after := r.URL.Query().Get("after"); after != "" {
			start, _ = strconv.Atoi(strings.TrimPrefix(after, "itm_"))
			start++
		}
		out := apigen.IncidentItemList{Items: []apigen.IncidentItem{}}
		for i := start; i < n && len(out.Items) < limit; i++ {
			out.Items = append(out.Items, apigen.IncidentItem{Id: fmt.Sprintf("itm_%d", i)})
		}
		if len(out.Items) == limit {
			next := out.Items[limit-1].Id
			out.NextAfter = &next
		}
		w.Header().Set("Content-Type", "application/json")
		_ = jsonwire.Encode(w, out)
	}))
	t.Cleanup(srv.Close)
	return &Client{Entry: TrustEntry{Origin: srv.URL}, Bearer: "human-session", HTTP: srv.Client(), meta: &apigen.Meta{ApiRevision: api.Revision}, metaOrigin: srv.URL}
}

// The page cap bounds items, not pages read: a ledger of exactly the cap is listed
// in full, and one item more is refused with a command that names the incident.
func TestIncidentOpenItemsListsALedgerOfExactlyTheCap(t *testing.T) {
	t.Parallel()
	most := incidentOpenItemPages * 500
	items, err := incidentOpenItems(t.Context(), incidentItemServer(t, most), "inc_one", "")
	if err != nil || len(items) != most {
		t.Fatalf("a ledger of exactly %d open items: got %d, %v", most, len(items), err)
	}
	_, err = incidentOpenItems(t.Context(), incidentItemServer(t, most+1), "inc_one", " --context work")
	if err == nil || !strings.Contains(err.Error(), "hikyo incident items inc_one --open --context work") {
		t.Fatalf("a ledger of %d open items: %v; want a refusal naming the incident", most+1, err)
	}
}
