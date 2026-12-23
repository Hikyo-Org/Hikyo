package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/jsontext"
	"net/http"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// catalogueResponse is a catalogue read a poll can revalidate: the body with
// its ETag or, when the caller already holds that body, a 304 without one.
//
// Never use it for a body that carries values: a digest of values is a
// comparison oracle.
type catalogueResponse struct {
	etag string
	body []byte // nil when the caller already holds it
}

// revalidatable encodes a catalogue body and compares it with ifNoneMatch.
// Callers run the authorized read first, so a refused caller never gets here.
func revalidatable(body any, ifNoneMatch *string) (catalogueResponse, error) {
	var encoded bytes.Buffer
	// Replace invalid UTF-8, as every generated response writer does.
	if err := jsonwire.Encode(&encoded, body, jsontext.AllowInvalidUTF8(true)); err != nil {
		return catalogueResponse{}, err
	}
	digest := sha256.Sum256(encoded.Bytes())
	opaque := `"` + base64.RawURLEncoding.EncodeToString(digest[:]) + `"`
	// Weak, so the same tag holds when a layer above compresses the body.
	out := catalogueResponse{etag: "W/" + opaque, body: encoded.Bytes()}
	if ifNoneMatch == nil {
		return out, nil
	}
	for held := range strings.SplitSeq(*ifNoneMatch, ",") {
		if held = strings.TrimSpace(held); held == "*" || strings.TrimPrefix(held, "W/") == opaque {
			out.body = nil
		}
	}
	return out, nil
}

func (r catalogueResponse) write(w http.ResponseWriter) error {
	w.Header().Set("ETag", r.etag)
	if r.body == nil {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	_, err := w.Write(r.body)
	return err
}

func (r catalogueResponse) VisitListEnvironmentsResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r catalogueResponse) VisitListKeysResponse(w http.ResponseWriter) error { return r.write(w) }

func (r catalogueResponse) VisitListKeyGroupsResponse(w http.ResponseWriter) error { return r.write(w) }
