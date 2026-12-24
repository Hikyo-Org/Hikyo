package server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

type strangerSCIM struct{ server.SCIMWireService }

func (strangerSCIM) Authenticate(context.Context, service.Actor, domain.OrgID, string) error {
	return domain.ErrUnauthenticated
}

// A parameter sent twice passes contract validation and fails in the generated
// router. That refusal keeps the contract's error shape, and on the SCIM wire
// it stays behind authentication.
func TestRepeatedParameterRefusal(t *testing.T) {
	srv := httptest.NewServer(server.New(&server.API{
		Auth: stubAuth{}, Environments: stubEnvs{}, SCIMWire: strangerSCIM{},
	}, nil))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		name, path, contentType, body string
		header                        []string
		status                        int
	}{
		{"catalogue validator", "/projects/" + testProjectID + "/environments", "application/json", `"detail":"If-None-Match"`,
			[]string{`"a"`, `"b"`}, http.StatusBadRequest},
		{"scim page from a stranger", "/scim/v2/" + testBindingID + "/Users?count=1&count=2", "application/scim+json", `"status":"401"`,
			nil, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/v1/orgs/"+testOrgID+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer x")
			if tc.header != nil {
				req.Header["If-None-Match"] = tc.header
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status || !strings.HasPrefix(resp.Header.Get("Content-Type"), tc.contentType) || !strings.Contains(string(body), tc.body) {
				t.Fatalf("%d %s %s, want %d %s containing %s", resp.StatusCode, resp.Header.Get("Content-Type"), body, tc.status, tc.contentType, tc.body)
			}
		})
	}
}
