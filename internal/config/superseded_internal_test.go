package config

import "testing"

func TestFoldInputIgnoresPaddingAndCIDROrderOnly(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		key, a, b string
		same      bool
	}{
		{"HIKYO_TLS_CERT_PEM", "pem\n", "pem", true},
		{"HIKYO_TRUSTED_PROXY_CIDRS", "10.0.0.0/8, 192.168.0.0/16", "192.168.0.0/16,10.0.0.0/8", true},
		{"HIKYO_MAIL_PASSWORD", "a,b", "b,a", false},
		{"HIKYO_MAIL_PASSWORD", "t", "1", false},
	} {
		if got := foldInput(c.key, c.a) == foldInput(c.key, c.b); got != c.same {
			t.Errorf("%s: %q and %q same = %t, want %t", c.key, c.a, c.b, got, c.same)
		}
	}
}
