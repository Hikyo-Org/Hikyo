package adapter

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/netpolicy"
)

var errRedirectRefused = errors.New("redirects are refused")

// EgressHTTPClient returns the egress-pinned client of a provider adapter: it
// dials only public or explicitly allowed addresses, ignores proxy settings and
// refuses redirects. label prefixes its errors.
func EgressHTTPClient(label string, allowed []netip.Prefix, resolver netpolicy.Resolver, dialer netpolicy.Dialer, tlsConfig *tls.Config, timeout time.Duration, forceHTTP2 bool) (*http.Client, error) {
	publicDialer, err := netpolicy.NewPublicDialer(allowed, resolver, dialer)
	if err != nil {
		return nil, fmt.Errorf("%s: egress policy: %w", label, err)
	}
	return &http.Client{
		Transport: &http.Transport{Proxy: nil, TLSClientConfig: tlsConfig, DialContext: publicDialer.DialContext, ForceAttemptHTTP2: forceHTTP2},
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return fmt.Errorf("%s: %w", label, errRedirectRefused)
		},
	}, nil
}
