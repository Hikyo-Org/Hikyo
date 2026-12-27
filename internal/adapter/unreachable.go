package adapter

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"syscall"

	"github.com/Hikyo-Org/hikyo/internal/netpolicy"
)

// ErrReceiverUnreachable marks a connection test that got no usable answer from
// the receiver. It is a refusal the caller can act on, not a server fault.
var ErrReceiverUnreachable = errors.New("receiver unreachable or untrusted")

type unreachableError struct {
	reason string
	cause  error
}

// ReceiverUnreachable names why a transport failed, from a fixed list only: the
// cause can carry addresses, certificate text and response content, none of
// which may reach the caller. The cause stays in the chain for typed predicates.
func ReceiverUnreachable(cause error) error {
	var (
		dns     *net.DNSError
		cert    *tls.CertificateVerificationError
		network net.Error
	)
	// Windows reports Winsock numbers that its syscall.E* names do not match.
	const wsaETimedOut, wsaEConnRefused = syscall.Errno(10060), syscall.Errno(10061)
	reason := "it gave no valid answer"
	switch {
	case errors.As(cause, &dns):
		reason = "its host name did not resolve"
	case errors.Is(cause, netpolicy.ErrNonPublic):
		reason = "this server's network policy does not allow its address"
	case errors.As(cause, &cert):
		reason = "its certificate is not trusted"
	case errors.Is(cause, syscall.ECONNREFUSED), errors.Is(cause, wsaEConnRefused):
		reason = "it refused the connection"
	case errors.Is(cause, syscall.ETIMEDOUT), errors.Is(cause, wsaETimedOut), errors.Is(cause, context.DeadlineExceeded), errors.As(cause, &network) && network.Timeout():
		reason = "it did not answer in time"
	}
	return unreachableError{reason: reason, cause: cause}
}

// An empty reason is the plain answer for an origin a project user chose.
func (e unreachableError) Error() string {
	if e.reason == "" {
		return ErrReceiverUnreachable.Error()
	}
	return ErrReceiverUnreachable.Error() + ": " + e.reason
}
func (e unreachableError) SafeDetail() string { return e.Error() }
func (e unreachableError) Unwrap() []error    { return []error{ErrReceiverUnreachable, e.cause} }
