package adapter

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/netpolicy"
)

type statusError int

func (statusError) Error() string     { return "status" }
func (e statusError) HTTPStatus() int { return int(e) }

// Every provider names what a user can act on and never shows the cause's own
// text (#2333).
func TestConnectionRefusalNamesActionableCauses(t *testing.T) {
	const marker = "10.0.0.7:8443"
	for want, cause := range map[string]error{
		"the adapter has no stored credential; set one first":                                         fmt.Errorf("%w: %s", ErrNoStoredCredential, marker),
		"the instance administrator does not allow the server's own identity; use static credentials": fmt.Errorf("%w: %s", ErrServerIdentityDisabled, marker),
		"the provider refused the credential":                                                         fmt.Errorf("%w: %s", ErrProviderAuth, marker),
		"the provider is rate limiting requests; try again later":                                     &RateLimitError{},
		"the provider version is below the supported minimum":                                         fmt.Errorf("%w: %s", ErrVersionFloor, marker),
		"the destination is not the one this target is bound to":                                      fmt.Errorf("%w: %s", ErrDestinationID, marker),
		"the destination was not found or the credential lacks permission for it":                     fmt.Errorf("%s: %w", marker, statusError(http.StatusNotFound)),
		"the provider refused the credential, or it lacks permission for the destination":             errors.Join(ErrProviderAuth, statusError(http.StatusForbidden)),
		"the credential's type, scope or reach is not accepted":                                       fmt.Errorf("%w: %s", ErrCredentialUnsuitable, marker),
		"the provider did not accept the test":                                                        fmt.Errorf("%s: %w", marker, statusError(http.StatusBadGateway)),
	} {
		for _, provider := range []Provider{ForgejoProvider, GitHubActionsProvider, GitLabProvider, VaultKVProvider, AWSSecretsManagerProvider, CloudflareProvider} {
			got := ConnectionRefusal(provider, cause)
			if got.Error() != "connection test refused: "+want || !errors.Is(got, ErrConnectionRefused) || !errors.Is(got, cause) {
				t.Errorf("%s: refusal = %v, want %q", provider, got, want)
			}
			if diagnosis, ok := ConnectionDiagnosis(got); !ok || diagnosis != cause.Error() {
				t.Errorf("%s: diagnosis = %q", provider, diagnosis)
			}
		}
	}
}

func TestConnectionRefusalNamesInputRefusedByShape(t *testing.T) {
	got := ConnectionRefusal(VaultKVProvider, InputError("fixture: malformed"))
	if got.Error() != "connection test refused: the credential's type, scope or reach is not accepted" {
		t.Errorf("refusal = %v", got)
	}
	if diagnosis, ok := ConnectionDiagnosis(got); !ok || diagnosis != "fixture: malformed" {
		t.Errorf("diagnosis = %q", diagnosis)
	}
	got = ConnectionRefusal(EncryptedWebhookProvider, InputError("fixture: origin"))
	if got.Error() != "connection test refused: the origin is not an endpoint the instance administrator configured" {
		t.Errorf("webhook refusal = %v", got)
	}
}

// A refused private address, a host that does not answer and every other
// network failure answer alike; only the server log tells them apart.
func TestConnectionRefusalNetworkAnswerIsUniform(t *testing.T) {
	refusedAddress, err := netpolicy.NewPublicDialer(nil, staticLookup{netip.MustParseAddr("10.0.0.7")}, &net.Dialer{})
	if err != nil {
		t.Fatal(err)
	}
	_, private := refusedAddress.DialContext(t.Context(), "tcp", "vault.internal:8200")
	if !errors.Is(private, netpolicy.ErrNonPublic) {
		t.Fatalf("private dial = %v", private)
	}
	for reason, cause := range map[string]error{
		"this server's network policy does not allow its address": private,
		"it did not answer in time":                               context.DeadlineExceeded,
		"its host name did not resolve":                           &net.DNSError{Name: "vault.internal"},
		"it gave no valid answer":                                 errors.New("tls: internal.example:8200"),
	} {
		got := ConnectionRefusal(VaultKVProvider, SafeTransportError(cause))
		var safe interface{ SafeDetail() string }
		if !errors.As(got, &safe) || safe.SafeDetail() != "receiver unreachable or untrusted" || got.Error() != "receiver unreachable or untrusted" {
			t.Errorf("%s: answer = %v", reason, got)
		}
		if diagnosis, ok := ConnectionDiagnosis(got); !ok || !strings.HasPrefix(diagnosis, reason+": ") {
			t.Errorf("diagnosis = %q, want %q", diagnosis, reason)
		}
	}
}

type staticLookup struct{ address netip.Addr }

func (s staticLookup) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{s.address}, nil
}
