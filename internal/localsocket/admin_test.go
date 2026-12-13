package localsocket

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClassify(t *testing.T) {
	for _, test := range []struct {
		name, remote, header string
		proxy, socket, optIn bool
		host                 bool
	}{
		{name: "socket", remote: "@", socket: true, host: true},
		{name: "unmarked socket", remote: "@", optIn: true},
		{name: "loopback without opt-in", remote: "127.0.0.1:5000"},
		{name: "loopback", remote: "127.0.0.1:5000", optIn: true, host: true},
		{name: "loopback v6", remote: "[::1]:5000", optIn: true, host: true},
		{name: "IPv4-mapped loopback", remote: "[::ffff:127.0.0.1]:5000", optIn: true, host: true},
		{name: "IPv4-mapped remote", remote: "[::ffff:192.0.2.1]:5000", optIn: true},
		{name: "remote", remote: "192.0.2.1:5000", optIn: true},
		{name: "private network", remote: "10.0.0.2:5000", optIn: true},
		{name: "loopback proxy", remote: "127.0.0.1:5000", proxy: true, optIn: true},
		{name: "Forwarded", remote: "127.0.0.1:5000", header: "Forwarded", optIn: true},
		{name: "X-Forwarded-For", remote: "127.0.0.1:5000", header: "X-Forwarded-For", optIn: true},
		{name: "X-Forwarded-Port", remote: "127.0.0.1:5000", header: "X-Forwarded-Port", optIn: true},
		{name: "Via", remote: "127.0.0.1:5000", header: "Via", optIn: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			if test.socket {
				ctx = Mark(ctx)
			}
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			r.RemoteAddr = test.remote
			if test.header != "" {
				r.Header.Set(test.header, "192.0.2.1")
			}
			classified := Classify(r.Context(), r, func(string) bool { return test.proxy }, Policy{LoopbackIsHost: test.optIn, Refuse: true})
			public, refused := Public(classified)
			if public == test.host || refused == test.host {
				t.Fatalf("public=%v refused=%v, want host=%v", public, refused, test.host)
			}
		})
	}
}

func TestUnmarkedContextIsPublic(t *testing.T) {
	if public, _ := Public(context.Background()); !public {
		t.Fatal("a context nobody marked counted as local host access")
	}
}
