package domain

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func networks(t *testing.T, entries ...string) []netip.Prefix {
	t.Helper()
	out, err := ParseAllowedNetworks(entries)
	if err != nil {
		t.Fatalf("parse %v: %v", entries, err)
	}
	return out
}

func TestParseAllowedNetworks(t *testing.T) {
	tooMany := make([]string, MaxAllowedNetworks+1)
	for i := range tooMany {
		tooMany[i] = "10.0.0.0/8"
	}
	for name, tc := range map[string]struct {
		entries []string
		reason  string
	}{
		"empty":           {nil, ""},
		"v4 and v6":       {[]string{"10.0.0.0/8", "2001:db8::/32"}, ""},
		"zero":            {[]string{"0.0.0.0/0", "::/0"}, ""},
		"host bits":       {[]string{"10.0.0.1/8"}, "host bits"},
		"v4 written v6":   {[]string{"::ffff:10.0.0.0/104"}, "written as IPv6"},
		"bare address":    {[]string{"10.0.0.1"}, "CIDR"},
		"nonsense":        {[]string{"office"}, "CIDR"},
		"zone":            {[]string{"fe80::%en0/64"}, "CIDR"},
		"duplicate":       {[]string{"10.0.0.0/8", "10.0.0.0/8"}, "twice"},
		"duplicate again": {[]string{"2001:DB8::/32", "2001:db8::/32"}, "twice"},
		"too many":        {tooMany, "at most 20"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseAllowedNetworks(tc.entries)
			if tc.reason == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("err = %v, want ErrInvalid naming %q", err, tc.reason)
			}
		})
	}
}

func TestNetworksNarrow(t *testing.T) {
	for _, tc := range []struct {
		current, next []string
		narrow        bool
	}{
		{nil, nil, true},
		{nil, []string{"10.0.0.0/8"}, true},
		{nil, []string{"0.0.0.0/0", "::/0"}, true},
		// The reverse admits callers whose address is unknown.
		{[]string{"0.0.0.0/0", "::/0"}, nil, false},
		{[]string{"10.0.0.0/8"}, nil, false},
		{[]string{"0.0.0.0/0"}, nil, false},
		{[]string{"10.0.0.0/8"}, []string{"10.1.0.0/16"}, true},
		{[]string{"10.0.0.0/8"}, []string{"10.0.0.0/8"}, true},
		{[]string{"10.1.0.0/16"}, []string{"10.0.0.0/8"}, false},
		{[]string{"10.0.0.0/8"}, []string{"10.1.0.0/16", "192.0.2.0/24"}, false},
		// Two halves that together cover one current entry still lie inside it.
		{[]string{"10.0.0.0/8"}, []string{"10.0.0.0/9", "10.128.0.0/9"}, true},
		// One new entry spanning two adjacent current entries is inside neither.
		{[]string{"10.0.0.0/9", "10.128.0.0/9"}, []string{"10.0.0.0/8"}, false},
		{[]string{"10.0.0.0/8"}, []string{"2001:db8::/32"}, false},
		{[]string{"2001:db8::/32"}, []string{"2001:db8:1::/48"}, true},
		{[]string{"::/0"}, []string{"10.0.0.0/8"}, false},
		{[]string{"0.0.0.0/0"}, []string{"2001:db8::/32"}, false},
	} {
		got := NetworksNarrow(networks(t, tc.current...), networks(t, tc.next...))
		if got != tc.narrow {
			t.Errorf("NetworksNarrow(%v, %v) = %v, want %v", tc.current, tc.next, got, tc.narrow)
		}
	}
}

func TestNetworksAllow(t *testing.T) {
	list := []string{"192.0.2.0/24", "2001:db8::/64"}
	for addr, want := range map[string]bool{
		"192.0.2.7":         true,
		"::ffff:192.0.2.7":  true,
		"2001:db8::1":       true,
		"2001:db8::1%en0":   true,
		"198.51.100.1":      false,
		"2001:db8:1::1":     false,
		"::ffff:198.51.0.1": false,
	} {
		if got := NetworksAllow(networks(t, list...), netip.MustParseAddr(addr)); got != want {
			t.Errorf("allow %s = %v, want %v", addr, got, want)
		}
	}
	if NetworksAllow(networks(t, list...), netip.Addr{}) {
		t.Error("a list admitted a caller with no usable address")
	}
	if NetworksAllow(networks(t, "0.0.0.0/0", "::/0"), netip.Addr{}) {
		t.Error("an any-network list admitted a caller with no usable address")
	}
	if !NetworksAllow(nil, netip.Addr{}) {
		t.Error("an empty list refused a caller with no usable address")
	}
}
