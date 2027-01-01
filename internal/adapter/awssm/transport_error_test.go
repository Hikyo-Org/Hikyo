package awssm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

type safeErrorTransport func(*http.Request) (*http.Response, error)

func (f safeErrorTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type safeErrorTimeout struct{}

func (safeErrorTimeout) Error() string   { return "PRIVATE_RECEIVER_CANARY" }
func (safeErrorTimeout) Timeout() bool   { return true }
func (safeErrorTimeout) Temporary() bool { return true }

func TestTransportErrorsHideCauseAndPreserveClassification(t *testing.T) {
	const marker = "PRIVATE_RECEIVER_CANARY"
	for _, cause := range []error{errors.New(marker), fmt.Errorf("%s: %w", marker, context.Canceled), fmt.Errorf("%s: %w", marker, context.DeadlineExceeded), safeErrorTimeout{}} {
		t.Run(fmt.Sprintf("%T", cause), func(t *testing.T) {
			client, err := NewClient(ClientConfig{Origin: "https://secretsmanager.eu-west-1.amazonaws.com", Credential: staticDescriptor("eu-west-1"), Deadline: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Forget()
			client.http.Transport = safeErrorTransport(func(r *http.Request) (*http.Response, error) {
				return nil, cause
			})
			_, err = client.DescribeSecret(t.Context(), "test-name")
			if err == nil {
				t.Fatal("transport failure unexpectedly succeeded")
			}
			if !errors.Is(err, cause) {
				t.Fatal("transport cause identity lost")
			}
			for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded} {
				if errors.Is(cause, sentinel) != errors.Is(err, sentinel) {
					t.Fatal("context classification lost")
				}
			}
			var returnedTimeout net.Error
			if originalTimeout, ok := cause.(net.Error); ok && (!errors.As(err, &returnedTimeout) || returnedTimeout.Timeout() != originalTimeout.Timeout()) {
				t.Fatal("timeout classification lost")
			}
			var logs bytes.Buffer
			slog.New(slog.NewTextHandler(&logs, nil)).Error("provider failed", "error", err)
			for _, text := range []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), logs.String()} {
				if strings.Contains(text, marker) {
					t.Fatalf("transport cause escaped into error/log: %q", text)
				}
			}
		})
	}
}

// STS is the first call of a connection test, so a network failure there gets
// the same plain answer as one at Secrets Manager (#2333).
func TestSTSTransportFailureIsTheNetworkClass(t *testing.T) {
	client, err := NewClient(ClientConfig{Origin: "https://secretsmanager.eu-west-1.amazonaws.com", Credential: staticDescriptor("eu-west-1"), Deadline: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Forget()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = client.ResolveIdentity(cancelled)
	if got := adapter.ConnectionRefusal(adapter.AWSSecretsManagerProvider, err); got.Error() != "receiver unreachable or untrusted" {
		t.Fatalf("refusal = %v (from %v)", got, err)
	}
}

// A credential failure that never reached the network is not an unreachable
// receiver.
func TestLocalCredentialFailureIsNotTheNetworkClass(t *testing.T) {
	err := credentialError(&fs.PathError{Op: "open", Path: "/var/run/token", Err: syscall.ENOENT})
	if got := adapter.ConnectionRefusal(adapter.AWSSecretsManagerProvider, err); !errors.Is(got, adapter.ErrConnectionRefused) {
		t.Fatalf("refusal = %v (from %v)", got, err)
	}
}

// An outage of STS says nothing about the credential, so a job tries again.
func TestAnOutageOfTheCredentialSourceIsNoRefusal(t *testing.T) {
	for status, class := range map[int]adapter.ErrorClass{400: adapter.ErrorClassAuth, 403: adapter.ErrorClassAuth, 408: adapter.ErrorClassNetwork, 429: adapter.ErrorClassProviderLimit, 500: adapter.ErrorClassNetwork, 503: adapter.ErrorClassNetwork} {
		err := credentialError(&smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: &smithy.GenericAPIError{Code: "Other"}})
		var definite interface{ Definite() bool }
		if adapter.ClassifyError(err) != class || errors.As(err, &definite) {
			t.Errorf("status %d: %v has the class %s, want %s", status, err, adapter.ClassifyError(err), class)
		}
	}
	// STS answers this one with 400, so an error with that status would stop a move.
	err := credentialError(&smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 400}}, Err: &smithy.GenericAPIError{Code: "IDPCommunicationError"}})
	var status adapter.HTTPStatusError
	if adapter.ClassifyError(err) != adapter.ErrorClassNetwork || errors.As(err, &status) {
		t.Errorf("an unreachable identity provider = %v with the class %s", err, adapter.ClassifyError(err))
	}
}

func TestARedirectIsRefusedByName(t *testing.T) {
	if err := vettedHTTPClient(time.Second, nil, nil).CheckRedirect(nil, nil); !errors.Is(err, adapter.ErrRedirectRefused) {
		t.Fatalf("redirect = %v, want %v", err, adapter.ErrRedirectRefused)
	}
}

// A credential source may name any code; it never speaks for a secret.
func TestCredentialRefusalIsNotASecretAnswer(t *testing.T) {
	for _, code := range []string{"ResourceNotFoundException", "ResourceExistsException", "AccessDenied"} {
		err := credentialError(&smithy.GenericAPIError{Code: code})
		var definite interface{ Definite() bool }
		if IsNotFound(err) || IsExists(err) || errors.As(err, &definite) || !errors.Is(err, adapter.ErrProviderAuth) {
			t.Errorf("%s: %v", code, err)
		}
	}
}
