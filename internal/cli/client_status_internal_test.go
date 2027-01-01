package cli

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A non-JSON refusal falls back to its status. Every status the wire error
// table maps to a refusal code must exit the same way here, or a plain-text
// 413 or 422 from a proxy would read as an internal failure.
func TestExitForStatusMatchesTheRefusalCodes(t *testing.T) {
	for status, want := range map[int]int{
		http.StatusBadRequest:            ExitRefused,
		http.StatusForbidden:             ExitRefused,
		http.StatusConflict:              ExitRefused,
		http.StatusRequestEntityTooLarge: ExitRefused,
		http.StatusUnprocessableEntity:   ExitRefused,
		http.StatusUnauthorized:          ExitAuth,
		http.StatusNotFound:              ExitNotFound,
		http.StatusTooManyRequests:       ExitRateLimited,
		http.StatusServiceUnavailable:    ExitUnavailable,
		http.StatusTeapot:                ExitInternal,
	} {
		if got := exitForStatus(status); got != want {
			t.Errorf("exitForStatus(%d) = %d, want %d", status, got, want)
		}
	}
}

// A 429 whose JSON body carries some other code (a proxy's own error
// document) is still throttling: exit 7 with its Retry-After kept.
func TestJSON429WithForeignCodeIsRateLimited(t *testing.T) {
	header := http.Header{"Retry-After": []string{"9"}}
	err := errorFromResponse(http.StatusTooManyRequests, header, []byte(`{"error":{"code":"internal","message":"slow down"}}`))
	var ce *Error
	var limited *RateLimitedError
	if !errors.As(err, &ce) || ce.Code != ExitRateLimited || !errors.As(err, &limited) || limited.RetryAfter != 9*time.Second {
		t.Fatalf("err=%v, want exit %d with Retry-After 9s", err, ExitRateLimited)
	}
}

// A proxy's JSON 429 without the API's error fields still says what happened.
func TestJSON429WithoutErrorFieldsNamesTheStatus(t *testing.T) {
	err := errorFromResponse(http.StatusTooManyRequests, http.Header{}, []byte(`{"message":"slow down"}`))
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != ExitRateLimited || !strings.Contains(err.Error(), "server returned 429") {
		t.Fatalf("err=%v, want exit %d naming the status", err, ExitRateLimited)
	}
}

// A refused incident resume for an account with no proof credential reads as the
// web dialog does, not as the generic contract refusal with a detail suffix.
func TestNoProofCredentialDetailHasItsOwnWording(t *testing.T) {
	payload := []byte(`{"error":{"code":"bad_request","message":"the request does not satisfy the API contract","detail":"no_proof_credential"}}`)
	err := errorFromResponse(http.StatusBadRequest, http.Header{}, payload)
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != ExitRefused || ce.Detail != "no_proof_credential" {
		t.Fatalf("err=%v, want a refusal carrying the detail", err)
	}
	if got := err.Error(); got != noProofCredentialText {
		t.Fatalf("message = %q, want %q", got, noProofCredentialText)
	}
	// Resume and release share the detail. Only resume has the web app's sign-in, so
	// the message ties that to resume and keeps the way that fits both.
	for _, want := range []string{"To resume an incident, you may be able to sign in again in the web app.", "ask another responder"} {
		if !strings.Contains(noProofCredentialText, want) {
			t.Fatalf("message %q lacks %q", noProofCredentialText, want)
		}
	}
	other := errorFromResponse(http.StatusBadRequest, http.Header{}, []byte(`{"error":{"code":"bad_request","message":"bad","detail":"other"}}`))
	if other.Error() != "bad (other)" {
		t.Fatalf("another detail = %q, want the generic form", other.Error())
	}
	conflict := errorFromResponse(http.StatusConflict, http.Header{}, []byte(`{"error":{"code":"conflict","message":"busy","detail":"no_proof_credential"}}`))
	if conflict.Error() != "busy (no_proof_credential)" {
		t.Fatalf("the detail on another code = %q, want the generic form", conflict.Error())
	}
}
