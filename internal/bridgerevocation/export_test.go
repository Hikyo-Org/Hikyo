package bridgerevocation

import (
	"context"
	"net/http"
	"os"
	"path/filepath"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

// NewHTTPFetcher refuses anything but an https URL and follows redirects only to
// GitHub's release asset hosts. It honors the proxy environment (HTTPS_PROXY): the
// request carries no credentials, a proxy-only host would otherwise see the endpoint as
// unreachable, and the signed content, not the path, is the authority.
func NewHTTPFetcher(base string) (HTTPFetcher, error) {
	return NewHTTPFetcherWithProxy(base, http.ProxyFromEnvironment)
}

// Revoked adapts Check to the gate's hook: the revoked digests, or the error
// that refuses the bridge.
func (c Checker) Revoked(ctx context.Context, snapshot releasetrust.Snapshot) ([]releaseidentity.Digest, error) {
	result, err := c.Check(ctx, snapshot)
	return result.Revoked, err
}

// LastCheck returns the recorded outcome of the previous check, for logs.
func LastCheck(directory string) (Outcome, int64, string, error) {
	raw, err := os.ReadFile(filepath.Join(directory, checkFile))
	if err != nil {
		return "", 0, "", err
	}
	var record checkRecord
	if err := definitions.DecodeStrict(raw, &record); err != nil {
		return "", 0, "", err
	}
	return record.Outcome, record.Sequence, record.At, nil
}
