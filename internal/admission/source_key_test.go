package admission

import (
	"context"
	"testing"
	"time"
)

// The per-source allowances are counted per IPv4 address and per IPv6 /64.
func TestPerSourceAllowanceKeys(t *testing.T) {
	cases := []struct {
		name          string
		first, second string
		shared        bool
	}{
		{"IPv6 same /64", "2001:db8:1:2::1", "2001:db8:1:2:ffff:ffff:ffff:ffff", true},
		{"IPv6 other spelling", "2001:db8:1:2::1", "2001:0DB8:0001:0002:0000:0000:0000:0009", true},
		{"IPv6 other /64", "2001:db8:1:2::1", "2001:db8:1:3::1", false},
		{"IPv6 zone", "fe80::1%eth0", "fe80::2%eth1", true},
		{"IPv4 neighbours", "192.0.2.1", "192.0.2.2", false},
		{"IPv4-mapped is IPv4", "192.0.2.1", "::ffff:192.0.2.1", true},
		{"IPv4-mapped neighbours", "::ffff:192.0.2.1", "::ffff:192.0.2.2", false},
		{"not an address", "proxy-a", "proxy-b", false},
	}
	buckets := []struct {
		name      string
		allowance int
		admit     func(*Limiter, string) bool
	}{
		{"verification", PerIPPerMinute, func(l *Limiter, ip string) bool {
			release, err := l.Enter(context.Background(), ip)
			if err != nil {
				return false
			}
			release()
			return true
		}},
		{"discovery", MetaPerIPPerMinute, (*Limiter).AllowDiscovery},
		{"device poll", PollPerIPPerMinute, func(l *Limiter, ip string) bool {
			release, err := l.EnterPoll(context.Background(), ip)
			if err != nil {
				return false
			}
			release()
			return true
		}},
	}
	for _, mode := range []string{"memory", "shared"} {
		for _, bucket := range buckets {
			for _, tc := range cases {
				t.Run(mode+"/"+bucket.name+"/"+tc.name, func(t *testing.T) {
					now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
					l, err := New(Config{ArgonMemoryKiB: 64 * 1024, Now: fixedClock(&now)})
					if err != nil {
						t.Fatal(err)
					}
					if mode == "shared" {
						l.UseShared(newFakeShared(), nil)
					}
					for range bucket.allowance {
						if !bucket.admit(l, tc.first) {
							t.Fatalf("%s refused inside its allowance", tc.first)
						}
					}
					if got := !bucket.admit(l, tc.second); got != tc.shared {
						t.Fatalf("after %s spent its allowance, %s refused = %v, want %v", tc.first, tc.second, got, tc.shared)
					}
				})
			}
		}
	}
}
