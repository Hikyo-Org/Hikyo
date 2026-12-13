package webauthnrp

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/webauthntest"
)

// Only an ML-DSA-65 passkey is reported as one (DEC-24).
func TestAssertionReportsMLDSA(t *testing.T) {
	rp, err := FromExternalOrigin("https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		device *webauthntest.Device
		want   bool
	}{
		"ES256":     {webauthntest.New("example.com", "https://example.com"), false},
		"ML-DSA-65": {webauthntest.NewMLDSA("example.com", "https://example.com"), true},
	} {
		t.Run(name, func(t *testing.T) {
			user := User{Handle: []byte("handle"), Name: "a", DisplayName: "A"}
			options, session, _, err := rp.BeginEnrol(user, true)
			if err != nil {
				t.Fatal(err)
			}
			response, err := test.device.Enrol(options)
			if err != nil {
				t.Fatal(err)
			}
			registered, err := rp.FinishEnrol(user, session, response)
			if err != nil {
				t.Fatal(err)
			}
			user.Credentials = []Credential{{ID: registered.CredentialID, PublicKey: registered.PublicKey}}
			options, session, _, err = rp.BeginDiscoverableLogin()
			if err != nil {
				t.Fatal(err)
			}
			response, err = test.device.Assert(options)
			if err != nil {
				t.Fatal(err)
			}
			assertion, err := rp.FinishDiscoverableLogin(session, response, func(_, _ []byte) (User, error) { return user, nil })
			if err != nil {
				t.Fatal(err)
			}
			if assertion.MLDSA != test.want {
				t.Fatalf("MLDSA = %v, want %v", assertion.MLDSA, test.want)
			}
		})
	}
}
