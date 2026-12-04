package localsocket

import (
	"net/http/httptest"
	"testing"
)

func TestFromHost(t *testing.T) {
	for _, test := range []struct {
		name, remote, header string
		proxy, socket, want  bool
	}{
		{name: "loopback", remote: "127.0.0.1:5000", want: true},
		{name: "loopback v6", remote: "[::1]:5000", want: true},
		{name: "socket", remote: "@", socket: true, want: true},
		{name: "unmarked socket", remote: "@"},
		{name: "remote", remote: "192.0.2.1:5000"},
		{name: "private network", remote: "10.0.0.2:5000"},
		{name: "loopback proxy", remote: "127.0.0.1:5000", proxy: true},
		{name: "forwarded", remote: "127.0.0.1:5000", header: "X-Forwarded-For"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = test.remote
			if test.header != "" {
				r.Header.Set(test.header, "192.0.2.1")
			}
			if test.socket {
				r = r.WithContext(Mark(r.Context()))
			}
			if got := FromHost(r, func(string) bool { return test.proxy }); got != test.want {
				t.Fatalf("FromHost = %v, want %v", got, test.want)
			}
		})
	}
}
