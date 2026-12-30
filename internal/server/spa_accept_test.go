package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Repeated Accept fields are one list: a later q=0 for text/html still refuses
// the document a `text/*` in the first field would have asked for (#2302).
func TestWantsHTMLReadsEveryAcceptField(t *testing.T) {
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.Header.Add("Accept", "text/*")
	if !wantsHTML(r) {
		t.Fatal("text/* must ask for a document")
	}
	r.Header.Add("Accept", "text/html;q=0")
	if wantsHTML(r) {
		t.Fatal("a second field refusing text/html was ignored")
	}
}
