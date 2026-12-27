package adapter

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"syscall"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/netpolicy"
)

func TestReceiverUnreachableNamesOnlyAFixedReason(t *testing.T) {
	secret := "10.1.2.3 internal.host.example"
	for _, c := range []struct {
		cause error
		want  string
	}{
		{&net.DNSError{Err: secret, Name: secret}, "its host name did not resolve"},
		{fmt.Errorf("%w %s", netpolicy.ErrNonPublic, secret), "this server's network policy does not allow its address"},
		{&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, "its certificate is not trusted"},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "it refused the connection"},
		{&net.OpError{Op: "read", Err: syscall.ETIMEDOUT}, "it did not answer in time"},
		// The HTTP client wraps the dialer's joined errors, which hides Timeout().
		{&url.Error{Op: "Post", Err: errors.Join(&net.OpError{Op: "dial", Err: syscall.ETIMEDOUT})}, "it did not answer in time"},
		{errors.New(secret), "it gave no valid answer"},
	} {
		err := ReceiverUnreachable(SafeTransportError(c.cause))
		want := "receiver unreachable or untrusted: " + c.want
		if err.Error() != want || !errors.Is(err, ErrReceiverUnreachable) || !errors.Is(err, c.cause) {
			t.Errorf("%T: %q, want %q with the cause kept", c.cause, err, want)
		}
	}
}
