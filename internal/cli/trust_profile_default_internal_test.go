package cli

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

// New HTTPS entries are strict; an explicit choice wins, and an origin that is
// already trusted keeps the profile it has, including the omitted (compat) one.
func TestNewTrustEntryProfile(t *testing.T) {
	const origin = "https://hikyo.example"
	strict, compat := TLSProfile(tlspolicy.ProfileStrict), TLSProfile(tlspolicy.ProfileCompat)
	for name, tc := range map[string]struct {
		prior []TrustEntry
		entry TrustEntry
		want  TLSProfile
	}{
		"new https":                {nil, TrustEntry{Name: "a", Origin: origin}, strict},
		"explicit compat":          {nil, TrustEntry{Name: "a", Origin: origin, TLSProfile: compat}, compat},
		"socket or plaintext":      {nil, TrustEntry{Name: "a", Origin: "http://127.0.0.1:8200"}, ""},
		"existing omitted":         {[]TrustEntry{{Name: "a", Origin: origin}}, TrustEntry{Name: "a", Origin: origin}, ""},
		"second alias inherits":    {[]TrustEntry{{Name: "a", Origin: origin}}, TrustEntry{Name: "b", Origin: origin}, ""},
		"name moved to new origin": {[]TrustEntry{{Name: "a", Origin: "https://old.example"}}, TrustEntry{Name: "a", Origin: origin}, strict},
	} {
		t.Run(name, func(t *testing.T) {
			store := &TrustStore{dir: t.TempDir()}
			for _, prior := range tc.prior {
				prior.TLSMode = TLSModeSystemCA
				if err := store.Put(prior); err != nil {
					t.Fatal(err)
				}
			}
			got, err := newEntryProfile(store, tc.entry)
			if err != nil || got != tc.want {
				t.Fatalf("profile = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
