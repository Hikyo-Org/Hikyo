package adapter

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
)

// Where a project user chose the origin, every cause answers alike; elsewhere
// the refusal names the cause (#2333). Neither shows the cause's own text.
func TestConnectionRefusalDetailDependsOnWhoChoseTheOrigin(t *testing.T) {
	const marker = "10.0.0.7:8443 HTTP 401"
	causes := map[string]struct {
		cause  error
		detail string
	}{
		"transport": {SafeTransportError(&net.DNSError{Name: marker}), "receiver unreachable or untrusted: its host name did not resolve"},
		"auth":      {fmt.Errorf("%w: %s", ErrProviderAuth, marker), "connection test refused: the provider refused the credential"},
		"limited":   {&RateLimitError{}, "connection test refused: the provider is rate limiting requests; try again later"},
		"moved":     {fmt.Errorf("%w: %s", ErrDestinationID, marker), "connection test refused: the destination is not the one this target is bound to"},
		"status":    {errors.New(marker), "connection test refused: the provider did not accept the test"},
	}
	origins := []struct {
		provider Provider
		origin   string
		detailed bool
	}{
		{ForgejoProvider, "https://forge.internal", false},
		{GitLabProvider, "https://gitlab.com", false},
		{VaultKVProvider, "https://vault.internal", false},
		{AWSSecretsManagerProvider, "https://secretsmanager.eu-west-1.amazonaws.com", false},
		{GitHubActionsProvider, "https://ghes.internal/api/v3", false},
		{GitHubActionsProvider, "https://api.github.com", true},
		{CloudflareProvider, "https://api.cloudflare.com", true},
		{Provider("unknown"), "https://unknown.internal", false},
	}
	for _, o := range origins {
		for name, c := range causes {
			want := "receiver unreachable or untrusted"
			if o.detailed {
				want = c.detail
			}
			got := ConnectionRefusal(o.provider, o.origin, c.cause)
			var safe interface{ SafeDetail() string }
			if !errors.As(got, &safe) || safe.SafeDetail() != want {
				t.Errorf("%s %s %s: detail = %v, want %q", o.provider, o.origin, name, got, want)
			}
			if strings.Contains(got.Error(), marker) || !errors.Is(got, c.cause) {
				t.Errorf("%s %s: cause shown or lost: %v", o.provider, name, got)
			}
		}
	}
}
