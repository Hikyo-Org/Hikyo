package adapter

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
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
		{&net.OpError{Op: "dial", Err: os.NewSyscallError("connectex", syscall.Errno(10061))}, "it refused the connection"},
		{&net.OpError{Op: "dial", Err: os.NewSyscallError("connectex", syscall.Errno(10060))}, "it did not answer in time"},
		// The dialer joins one error per address tried.
		{errors.Join(syscall.Errno(10051), syscall.Errno(10061)), "it refused the connection"},
		// A body that stalls after the headers ends as the client's deadline.
		{fmt.Errorf("body could not be read: %w", context.DeadlineExceeded), "it did not answer in time"},
		{errors.New(secret), "it gave no valid answer"},
	} {
		err := ReceiverUnreachable(SafeTransportError(c.cause))
		want := "receiver unreachable or untrusted: " + c.want
		if err.Error() != want || !errors.Is(err, ErrReceiverUnreachable) || !errors.Is(err, c.cause) {
			t.Errorf("%T: %q, want %q with the cause kept", c.cause, err, want)
		}
	}
}
