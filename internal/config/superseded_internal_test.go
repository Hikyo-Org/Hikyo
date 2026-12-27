package config

import (
	"net/netip"
	"reflect"
	"testing"
)

func TestFoldInputIgnoresOnlyWhatTheParserIgnores(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		key, a, b string
		same      bool
	}{
		{"HIKYO_TLS_CERT_PEM", "pem\n", "pem", true},
		{"HIKYO_TRUSTED_PROXY_CIDRS", "10.0.0.0/8, 192.168.0.0/16", "192.168.0.0/16,10.0.0.0/8", true},
		{"HIKYO_MAIL_ALLOWED_CIDRS", "10.1.2.3/8", "10.0.0.0/8", true},
		{"HIKYO_BACKUP_DIR", "/backups ", "/backups", false},
		{"HIKYO_MAIL_PASSWORD", "a,b", "b,a", false},
		{"HIKYO_MAIL_PASSWORD", "t", "1", false},
	} {
		if got := foldInput(c.key, c.a) == foldInput(c.key, c.b); got != c.same {
			t.Errorf("%s: %q and %q same = %t, want %t", c.key, c.a, c.b, got, c.same)
		}
	}
}

func TestSortEgressMakesPrefixOrderIrrelevant(t *testing.T) {
	t.Parallel()
	policy := func(prefixes ...string) *Config {
		cfg := &Config{AdapterEgressPolicy: map[string][]netip.Prefix{}}
		for _, p := range prefixes {
			cfg.AdapterEgressPolicy["https://adapter.example"] = append(cfg.AdapterEgressPolicy["https://adapter.example"], netip.MustParsePrefix(p))
		}
		return cfg
	}
	a, b := policy("10.0.0.0/8", "192.168.0.0/16"), policy("192.168.0.0/16", "10.0.0.0/8")
	sortEgress(a)
	sortEgress(b)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("reordered prefixes differ: %v and %v", a.AdapterEgressPolicy, b.AdapterEgressPolicy)
	}
}
