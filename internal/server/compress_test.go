package server_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

const (
	compressProject = api.PathPrefix + "/orgs/" + testOrgID + "/projects/" + testProjectID
	compressEnv     = compressProject + "/environments/" + testEnvID
)

var compressTime = time.Unix(1_800_000_000, 0).UTC()

type listedEnvs struct {
	stubEnvs
	rows int
}

func (s listedEnvs) List(context.Context, service.Actor, domain.Scope) ([]service.Environment, error) {
	if s.err != nil {
		return nil, s.err
	}
	out := make([]service.Environment, s.rows)
	for i := range out {
		out[i] = service.Environment{ID: testEnvID, OrgID: testOrgID, ProjectID: testProjectID, Name: fmt.Sprintf("env-%d", i), DisplayOrder: int64(i), CreatedAt: compressTime}
	}
	return out, nil
}

type listedKeys struct {
	stubKeys
	rows int
}

func (s listedKeys) List(context.Context, service.Actor, domain.Scope) ([]service.Key, int64, error) {
	if s.err != nil {
		return nil, 0, s.err
	}
	out := make([]service.Key, s.rows)
	for i := range out {
		out[i] = service.Key{
			ID: testKeyID, OrgID: testOrgID, ProjectID: testProjectID, Name: fmt.Sprintf("KEY_%d", i), Classification: "config",
			Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}, Presence: schema.DefaultPresenceRules(), CreatedAt: compressTime,
		}
	}
	return out, 1, nil
}

type listedGroups struct {
	stubKeyGroups
	rows int
}

func (s listedGroups) List(context.Context, service.Actor, domain.Scope) ([]service.KeyGroupView, error) {
	if s.err != nil {
		return nil, s.err
	}
	out := make([]service.KeyGroupView, s.rows)
	for i := range out {
		out[i] = service.KeyGroupView{ID: testKeyID, OrgID: testOrgID, ProjectID: testProjectID, Name: fmt.Sprintf("group-%d", i), CreatedAt: compressTime}
	}
	return out, nil
}

type listedRevisions struct {
	stubRevisions
	rows int
}

func (s listedRevisions) History(context.Context, service.Actor, domain.Scope, int64, int) ([]service.RevisionView, error) {
	if s.err != nil {
		return nil, s.err
	}
	out := make([]service.RevisionView, s.rows)
	for i := range out {
		out[i] = service.RevisionView{Revision: int64(s.rows - i), SchemaRevision: 1, PublishedBy: testPrincipalID, PublishedAt: compressTime, PayloadPresent: true}
	}
	return out, nil
}

func (s listedRevisions) Signals(context.Context, service.Actor, domain.Scope) (service.EnvironmentSignals, error) {
	if s.err != nil {
		return service.EnvironmentSignals{}, s.err
	}
	out := service.EnvironmentSignals{EnvironmentID: testEnvID, Revision: 1, Cells: make([]service.CellSignal, s.rows)}
	for i := range out.Cells {
		out.Cells[i] = service.CellSignal{EnvironmentID: testEnvID, KeyID: testKeyID, Name: fmt.Sprintf("KEY_%d", i), Classification: "secret"}
	}
	return out, nil
}

func compressServer(t *testing.T, rows int, err error) *httptest.Server {
	t.Helper()
	outcome := stubHierarchy{err: err}
	srv := httptest.NewServer(server.New(&server.API{
		Auth:         stubAuth{identity: liveIdentityFn},
		Environments: listedEnvs{stubEnvs{outcome}, rows},
		Keys:         listedKeys{stubKeys{outcome}, rows},
		KeyGroups:    listedGroups{stubKeyGroups{outcome}, rows},
		Revisions:    listedRevisions{stubRevisions{outcome}, rows},
		Values:       bulkyValues{},
		Delivery:     bulkyDelivery{},
	}, nil))
	t.Cleanup(srv.Close)
	return srv
}

// wireGet returns the bytes as sent: the standard client would otherwise ask
// for gzip by itself and hide the encoding.
func wireGet(t *testing.T, srv *httptest.Server, method, path, acceptEncoding string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer hik_1_cli_stub")
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

func TestListedMetadataIsCompressed(t *testing.T) {
	full, small := compressServer(t, 50, nil), compressServer(t, 1, nil)
	refused := compressServer(t, 0, domain.ErrNotFound)
	for name, path := range map[string]string{
		"listKeys": compressProject + "/keys", "listKeyGroups": compressProject + "/key-groups",
		"listEnvironments": compressProject + "/environments",
		"listRevisions":    compressEnv + "/revisions", "getEnvironmentSignals": compressEnv + "/signals",
	} {
		t.Run(name, func(t *testing.T) {
			_, plain := wireGet(t, full, http.MethodGet, path, "")
			for _, tc := range []struct {
				name, accept string
				srv          *httptest.Server
				method       string
				status       int
				gzipped      bool
			}{
				{"gzip", "gzip, deflate, br", full, http.MethodGet, 200, true},
				{"wildcard", "*", full, http.MethodGet, 200, true},
				{"no header", "", full, http.MethodGet, 200, false},
				{"identity", "identity", full, http.MethodGet, 200, false},
				{"gzip refused", "gzip;q=0, *", full, http.MethodGet, 200, false},
				{"other coding", "br", full, http.MethodGet, 200, false},
				{"small body", "gzip", small, http.MethodGet, 200, false},
				{"refusal", "gzip", refused, http.MethodGet, 404, false},
				{"HEAD", "gzip", full, http.MethodHead, 404, false},
			} {
				resp, body := wireGet(t, tc.srv, tc.method, path, tc.accept)
				if resp.StatusCode != tc.status || (resp.Header.Get("Content-Encoding") == "gzip") != tc.gzipped {
					t.Fatalf("%s: status %d, Content-Encoding %q, want %d, gzip %v", tc.name, resp.StatusCode, resp.Header.Get("Content-Encoding"), tc.status, tc.gzipped)
				}
				assertNoStore(t, resp.Header)
				if tc.method == http.MethodGet && !strings.Contains(strings.Join(resp.Header.Values("Vary"), ","), "Accept-Encoding") {
					t.Errorf("%s: Vary = %q, missing Accept-Encoding", tc.name, resp.Header.Values("Vary"))
				}
				if tc.gzipped {
					if len(body) >= len(plain) {
						t.Errorf("%s: %d bytes on the wire, %d uncompressed", tc.name, len(body), len(plain))
					}
					reader, err := gzip.NewReader(bytes.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					if body, err = io.ReadAll(reader); err != nil {
						t.Fatal(err)
					}
				}
				if tc.status == http.StatusOK && tc.srv == full && !bytes.Equal(body, plain) {
					t.Errorf("%s: the decoded body differs from the uncompressed one", tc.name)
				}
			}
		})
	}
}

var bulkyPlaintext = strings.Repeat("disclosed-", 1000)

type bulkyValues struct{ stubValues }

func (bulkyValues) Get(_ context.Context, _ service.Actor, _ domain.Scope, key string, _ bool) (service.ValueCell, error) {
	return service.ValueCell{KeyID: testKeyID, Name: key, Classification: "secret", Set: true, Revealed: true, Value: bulkyPlaintext, UpdatedBy: testPrincipalID, UpdatedAt: compressTime}, nil
}

func (s bulkyValues) List(ctx context.Context, actor service.Actor, scope domain.Scope, reveal bool) ([]service.ValueCell, error) {
	cell, err := s.Get(ctx, actor, scope, "API_URL", reveal)
	return []service.ValueCell{cell}, err
}

type bulkyDelivery struct{ stubDelivery }

func (s bulkyDelivery) Fetch(ctx context.Context, presented string, scope domain.Scope, cursor string, opts service.FetchOptions) (service.FetchResult, error) {
	result, err := s.stubDelivery.Fetch(ctx, presented, scope, cursor, opts)
	result.Cursor = "v1:cursor"
	result.Keys[0].Value = &bulkyPlaintext
	return result, err
}

// TestPlaintextIsNeverCompressed drives the public router, so it also fails if
// some other layer starts compressing the whole API.
func TestPlaintextIsNeverCompressed(t *testing.T) {
	srv := compressServer(t, 1, nil)
	for name, target := range map[string][2]string{
		"fetchDelivery": {http.MethodGet, deliveryPath},
		"getValue":      {http.MethodGet, compressEnv + "/values/API_URL"},
		"listValues":    {http.MethodGet, compressEnv + "/values"},
		"revealValue":   {http.MethodPost, compressEnv + "/values/API_URL/reveal"},
	} {
		t.Run(name, func(t *testing.T) {
			resp, body := wireGet(t, srv, target[0], target[1], "gzip, deflate, br, zstd")
			if encoding := resp.Header.Get("Content-Encoding"); encoding != "" {
				t.Fatalf("Content-Encoding = %q on a response that carries plaintext", encoding)
			}
			if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(bulkyPlaintext)) {
				t.Fatalf("status %d, want 200 with the plaintext: %.200q", resp.StatusCode, body)
			}
		})
	}
}
