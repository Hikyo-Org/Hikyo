package awssm

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
)

func TestWorkloadIdentityRejectsNonAWSDestinations(t *testing.T) {
	for _, mode := range []AuthMode{AuthAmbient, AuthAssumeRole, AuthWebIdentity} {
		for _, origin := range []string{
			"https://attacker.example", "https://secretsmanager.eu-west-1.amazonaws.com.attacker.example",
			"https://attacker.amazonaws.com", "https://vpce-1.ec2.eu-west-1.vpce.amazonaws.com",
			"https://vpce-1.secretsmanager.eu-west-1.vpce.amazonaws.com.attacker.example",
			"https://secretsmanager.eu-west-1.amazonaws.com:8443",
			"https://secretsmanager.cn-north-1.amazonaws.com",
			"https://secretsmanager.eu-west-1.amazonaws.com.cn",
			"https://vpce-1.secretsmanager.us-east-1.vpce.amazonaws.com",
		} {
			if _, err := resolveRoute(origin, Descriptor{Mode: mode, Region: "eu-west-1"}); err == nil {
				t.Errorf("%s accepted %s", mode, origin)
			}
		}
	}
}

func TestWorkloadIdentityRecognizesAWSServiceEndpoints(t *testing.T) {
	for _, tc := range []struct{ host, region string }{
		{"secretsmanager.eu-west-1.amazonaws.com", "eu-west-1"},
		{"secretsmanager-fips.us-gov-west-1.amazonaws.com", "us-gov-west-1"},
		{"secretsmanager.cn-north-1.amazonaws.com.cn", "cn-north-1"},
		{"secretsmanager.eu-west-1.amazonaws.com:443", "eu-west-1"},
		{"vpce-1234a5678b9012c-12345678.secretsmanager.eu-west-1.vpce.amazonaws.com", "eu-west-1"},
		{"vpce-1234a5678b9012c-12345678-eu-west-1a.secretsmanager.eu-west-1.vpce.amazonaws.com", "eu-west-1"},
		{"vpce-123-secretsmanager.us-east-1.vpce.amazonaws.com", "us-east-1"},
		{"vpce-123.secretsmanager-fips.us-gov-west-1.vpce.amazonaws.com", "us-gov-west-1"},
		{"vpce-123.secretsmanager.cn-north-1.vpce.amazonaws.com.cn", "cn-north-1"},
	} {
		for _, mode := range []AuthMode{AuthAmbient, AuthAssumeRole, AuthWebIdentity} {
			if _, err := resolveRoute("https://"+tc.host, Descriptor{Mode: mode, Region: tc.region}); err != nil {
				t.Errorf("%s %s: %v", mode, tc.host, err)
			}
		}
	}
}

func TestTenantEndpointCannotReceiveWorkloadIdentity(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(200) }))
	defer server.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAEXAMPLENODEKEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "node-secret")
	t.Setenv("AWS_SESSION_TOKEN", "node-session-token")
	for _, mode := range []AuthMode{AuthAmbient, AuthAssumeRole, AuthWebIdentity} {
		d := Descriptor{Mode: mode, Region: "eu-west-1"}
		if mode != AuthAmbient {
			d.RoleARN = "arn:aws:iam::123456789012:role/test"
		}
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		client, err := NewClient(ClientConfig{Origin: server.URL, Credential: string(raw), Deadline: time.Second, WorkloadIdentity: true, AllowedCIDRs: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}})
		if err == nil || client != nil {
			if client != nil {
				client.Forget()
			}
			t.Fatalf("%s accepted tenant endpoint", mode)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("tenant endpoint received a request")
	}
}

// The worker, the health class and the callers know one type for a refusal by shape.
func TestAConfigErrorIsARefusalByShape(t *testing.T) {
	err := fmt.Errorf("build: %w", (&Module{}).ValidateConfig(adapter.Config{Origin: "http://secretsmanager.eu-west-1.amazonaws.com"}))
	var input adapter.InputError
	const want = "aws-secrets-manager: origin must be HTTPS without credentials, query, or fragment"
	if !errors.As(err, &input) || input != want || err.Error() != "build: "+want || adapter.ClassifyError(err) != adapter.ErrorClassRefused {
		t.Fatalf("%v is not a refusal by shape, but %q with the class %q", err, input, adapter.ClassifyError(err))
	}
}

// The refusal reaches the server log, and a secret can be in the wrong field.
func TestADescriptorRefusalQuotesNoField(t *testing.T) {
	const secret = "pasted-secret"
	const roleARN = "arn:aws:iam::123456789012:role/test"
	for _, d := range []Descriptor{
		{Mode: AuthStatic, Region: secret},
		{Mode: AuthStatic, Region: "eu-west-1", STSOrigin: "https://user:" + secret + "%zz@sts.example"},
		{Mode: AuthMode(secret), Region: "eu-west-1"},
		{Mode: AuthAssumeRole, Region: "eu-west-1", RoleARN: secret},
		{Mode: AuthAssumeRole, Region: "eu-west-1", RoleARN: roleARN, ExternalID: secret + " "},
		{Mode: AuthAssumeRole, Region: "eu-west-1", RoleARN: roleARN, AccessKeyID: secret},
		{Mode: AuthWebIdentity, Region: "eu-west-1", RoleARN: roleARN, ExternalID: secret},
		{Mode: AuthAmbient, Region: "eu-west-1", RoleARN: secret},
		{Mode: AuthAmbient, Region: "eu-west-1", SecretKey: secret},
		{Mode: AuthStatic, Region: "eu-west-1", RoleARN: secret, AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretKey: secret},
		{Mode: AuthStatic, Region: "eu-west-1", AccessKeyID: secret, SecretKey: secret},
	} {
		if err := d.validate(); err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("%+v is refused with %v", d, err)
		}
	}
	// This one has the shape of a region, so only the route refuses it.
	const region = "my-" + secret + "-1"
	d := Descriptor{Mode: AuthStatic, Region: region, AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretKey: secret}
	if err := d.validate(); err == nil {
		_, err = resolveRoute("https://secretsmanager.eu-west-1.amazonaws.com", d)
		if err == nil || strings.Contains(err.Error(), region) {
			t.Errorf("the route is refused with %v", err)
		}
	} else {
		t.Error(err)
	}
	if err := verifyARN("arn:aws:secretsmanager:eu-west-1:123456789012:secret:app", "123456789012", region); !errors.Is(err, adapter.ErrDestinationID) || strings.Contains(err.Error(), region) {
		t.Errorf("the ARN is refused with %v", err)
	}
}
