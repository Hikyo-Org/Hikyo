package localsocket

import (
	"net"
	"net/http"
)

// directLoopback reports a loopback connection that does not look relayed. A
// loopback peer that is a configured proxy, or that sends forwarding headers,
// relays someone else and does not count.
//
// shortcut: a same-host proxy that is neither configured nor sends forwarding
// headers is indistinguishable from a local client, which is why loopback
// counts only on opt-in; a dedicated admin listener (#1654) removes the guess.
func directLoopback(r *http.Request, proxy func(addr string) bool) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() || proxy(host) {
		return false
	}
	for _, header := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Port", "X-Forwarded-Proto", "X-Real-Ip", "Via"} {
		if len(r.Header.Values(header)) != 0 {
			return false
		}
	}
	return true
}
