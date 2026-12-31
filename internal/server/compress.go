package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"sync"

	"github.com/Hikyo-Org/hikyo/api"
)

// gzipOperations is the closed list of contract operations whose 200 response
// may be compressed. Everything else stays raw, including an operation nobody
// has reviewed: compressing a secret beside text another person can influence
// can leak the secret through the body length (BREACH). No member of an entry's
// response may be a value, credential, token or receipt.
// TestOnlyReviewedOperationsAreCompressed pins each entry and its response shape.
var gzipOperations = map[string]bool{
	"getEnvironmentSignals": true,
	"listEnvironments":      true,
	"listKeyGroups":         true,
	"listKeys":              true,
	"listRevisions":         true,
}

// gzipMinBytes keeps a body that fits one packet anyway uncompressed.
const gzipMinBytes = 1024

// gzipWriters exists because one compressor allocates about 0.8 MB. BestSpeed
// takes a third of the CPU of level 5 on a key list for 8% more bytes.
var gzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed) // errs only on an invalid level
	return w
}}

// compressListed gzips the listed operations for a client that accepts it. It
// reads the operation row contract validation attached, so it must run after
// validateAgainstContract.
func compressListed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op, _ := api.OperationFromContext(r.Context())
		if !gzipOperations[op.ID] {
			next.ServeHTTP(w, r)
			return
		}
		// Not addVary: it would drop the separate `Vary: Origin` line.
		w.Header().Add("Vary", "Accept-Encoding")
		if contentCodingQuality(headerList(r.Header, "Accept-Encoding"), "gzip") <= 0 {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		next.ServeHTTP(gw, r)
		// Not deferred: after a panic the stream must stay visibly truncated.
		gw.finish()
	})
}

// gzipWriter decides the encoding at the first Write, because the handlers write
// a whole body in one call; until then it holds a 200 header back. Any other
// status passes through raw. It has no Flush or Unwrap, so a streaming
// operation cannot be listed by mistake and silently buffer.
type gzipWriter struct {
	http.ResponseWriter
	committed bool
	gz        *gzip.Writer
}

func (w *gzipWriter) WriteHeader(code int) {
	if code == http.StatusOK && !w.committed {
		return
	}
	w.committed = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipWriter) Write(body []byte) (int, error) {
	if !w.committed {
		w.committed = true
		if len(body) >= gzipMinBytes {
			w.Header().Set("Content-Encoding", "gzip")
			w.gz = gzipWriters.Get().(*gzip.Writer)
			w.gz.Reset(w.ResponseWriter)
		}
		w.ResponseWriter.WriteHeader(http.StatusOK)
	}
	if w.gz != nil {
		return w.gz.Write(body)
	}
	return w.ResponseWriter.Write(body)
}

// finish ends the gzip stream. A held 200 without a body needs nothing: net/http
// sends it when the handler returns.
func (w *gzipWriter) finish() {
	if w.gz != nil {
		_ = w.gz.Close() // fails only when the client is gone
		gzipWriters.Put(w.gz)
	}
}
