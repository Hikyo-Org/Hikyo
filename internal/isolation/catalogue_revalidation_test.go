package isolation

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

func TestCatalogueRevalidation(t *testing.T) {
	forEngines(t, runCatalogueRevalidation)
}

// runCatalogueRevalidation holds the catalogue poll to three promises: an
// unchanged body is not sent again, any edit is sent at once, and a reader who
// lost access gets the refusal whatever validator they present.
func runCatalogueRevalidation(t *testing.T, db *store.DB) {
	kr := probeKeyring(t, db)
	auth := authServiceForKeyring(t, db, kr)
	keys := &service.Keys{DB: db, Keyring: kr}
	groups := &service.KeyGroups{DB: db, Keyring: kr}
	envs := &service.Environments{DB: db, Keyring: kr, Auth: auth}
	srv := httptest.NewServer(server.New(&server.API{Auth: auth, Environments: envs, Keys: keys, KeyGroups: groups}, nil))
	t.Cleanup(srv.Close)

	const org, project, env, key, group = "org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fa0", "prj_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fa1",
		"env_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fa2", "key_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fa3", "kgr_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fa4"
	execRaw(t, db, `INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('`+org+`', 'poll-org', TRUE, '{}', `+ts+`)`)
	execRaw(t, db, `INSERT INTO projects (id, org_id, name, created_at) VALUES ('`+project+`', '`+org+`', 'poll', `+ts+`)`)
	execRaw(t, db, `INSERT INTO project_schema_revisions (org_id, project_id, revision) VALUES ('`+org+`', '`+project+`', 0)`)
	execRaw(t, db, `INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('`+env+`', '`+org+`', '`+project+`', 'dev', '', `+ts+`, 0)`)
	execRaw(t, db, `INSERT INTO key_groups (id, org_id, project_id, name, created_at) VALUES ('`+group+`', '`+org+`', '`+project+`', 'smtp', `+ts+`)`)
	execRaw(t, db, `INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, group_id, created_at) VALUES ('`+
		key+`', '`+org+`', '`+project+`', 'SMTP_HOST', '', 'config', 'before', FALSE, '', '{"rule":{"type":"string"}}', 'none', 'none', NULL, `+ts+`)`)
	for _, capability := range []string{"read", "definitions-edit"} {
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_poll_`+capability+`', '`+string(custodian)+`', '`+capability+`', '`+org+`', NULL, NULL, `+ts+`)`)
	}
	scope := domain.Scope{Org: domain.OrgID(org), Project: domain.ProjectID(project)}
	token := cliSessionFor(t, db, custodian, "catalogue-poll")

	// A poll as the wire carries it, checked against the contract.
	poll := func(path, etag string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			srv.URL+api.PathPrefix+"/orgs/"+org+"/projects/"+project+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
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
		if err := api.ValidateResponse(req, resp.StatusCode, resp.Header, body); err != nil {
			t.Errorf("GET %s answered outside the contract: %v", path, err)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s Cache-Control = %q, want no-store", path, got)
		}
		return resp, string(body)
	}

	edits := map[string]func() error{
		"/environments": func() error {
			_, err := envs.RenameConfirming(t.Context(), service.LocalPrincipal(custodian),
				domain.Scope{Org: scope.Org, Project: scope.Project, Env: env}, "renamed", nil, nil)
			return err
		},
		// The schema revision does not move on a description edit, so it could
		// not have been the validator.
		"/keys": func() error {
			after := "after"
			_, err := keys.UpdateMetadata(t.Context(), service.LocalPrincipal(custodian), scope, key,
				service.KeyMetadataUpdate{Description: &after}, nil)
			return err
		},
		"/key-groups": func() error {
			_, err := groups.Rename(t.Context(), service.LocalPrincipal(custodian), scope, group, "renamed", nil)
			return err
		},
	}
	current := map[string]string{}
	for path, edit := range edits {
		first, body := poll(path, "")
		etag := first.Header.Get("ETag")
		if first.StatusCode != http.StatusOK || !strings.HasPrefix(etag, `W/"`) {
			t.Fatalf("GET %s = %d with ETag %q, want 200 and a weak ETag", path, first.StatusCode, etag)
		}
		for _, held := range []string{etag, strings.TrimPrefix(etag, "W/"), `"other", ` + etag, "*"} {
			same, empty := poll(path, held)
			if same.StatusCode != http.StatusNotModified || empty != "" || same.Header.Get("ETag") != etag || same.Header.Get("Content-Type") != "" {
				t.Errorf("GET %s holding %s = %d %q (ETag %q, Content-Type %q), want an empty 304 naming the same ETag",
					path, held, same.StatusCode, empty, same.Header.Get("ETag"), same.Header.Get("Content-Type"))
			}
		}
		if err := edit(); err != nil {
			t.Fatalf("edit %s: %v", path, err)
		}
		changed, next := poll(path, etag)
		if changed.StatusCode != http.StatusOK || next == body || changed.Header.Get("ETag") == etag {
			t.Errorf("GET %s after an edit = %d %q, want 200 with the new body and ETag", path, changed.StatusCode, next)
		}
		current[path] = changed.Header.Get("ETag")
	}

	clearOrgGrants(t, db, org)
	for path, etag := range current {
		refused, body := poll(path, etag)
		if refused.StatusCode != http.StatusNotFound || refused.Header.Get("ETag") != "" {
			t.Errorf("GET %s after revocation = %d %q (ETag %q), want the uniform 404 without an ETag",
				path, refused.StatusCode, body, refused.Header.Get("ETag"))
		}
	}
}
