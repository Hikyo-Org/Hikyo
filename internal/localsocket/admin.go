package localsocket

import (
	"context"
	"net"
	"net/http"
)

type connectionKey struct{}

// Mark records that a request arrived on the local CLI socket. Only the server
// that serves that socket calls it.
func Mark(ctx context.Context) context.Context { return context.WithValue(ctx, connectionKey{}, true) }

// FromHost reports local host access, a DEC-23 channel: the CLI socket, or a
// direct loopback connection. A loopback peer that is a configured proxy, or
// that sends forwarding headers, relays someone else and does not count.
//
// shortcut: a same-host proxy that is neither configured nor sends forwarding
// headers is indistinguishable from a local client; a dedicated admin listener
// (#1654) removes the guess.
func FromHost(r *http.Request, proxy func(addr string) bool) bool {
	if marked, _ := r.Context().Value(connectionKey{}).(bool); marked {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() || proxy(host) {
		return false
	}
	for _, header := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip"} {
		if len(r.Header.Values(header)) != 0 {
			return false
		}
	}
	return true
}
