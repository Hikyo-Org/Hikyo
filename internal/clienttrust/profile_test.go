package clienttrust

import (
	"crypto/tls"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// The identity probe applies the entry's profile, so a strict entry is never
// established from a handshake its own connections would refuse.
func TestInspectIdentityAppliesTheEntryProfile(t *testing.T) {
	for name, options := range map[string]tlstest.PeerOptions{
		"TLS 1.2":   {MaxVersion: tls.VersionTLS12},
		"classical": {Curves: []tls.CurveID{tls.X25519}},
		"hybrid":    {},
	} {
		peer := tlstest.StartPeer(t, options)
		for _, profile := range []Profile{"", Profile(tlspolicy.ProfileStrict)} {
			_, err := InspectIdentity(t.Context(), peer.URL, 5*time.Second, ModeSPKI, profile)
			if want := profile == "" || name == "hybrid"; (err == nil) != want {
				t.Errorf("%s peer, profile %q: err = %v, want success %v", name, profile, err, want)
			}
		}
	}
}
