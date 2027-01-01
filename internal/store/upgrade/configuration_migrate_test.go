package upgrade

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/schema"
)

func migrationCatalogue(t *testing.T) *CandidateConfiguration {
	t.Helper()
	p := &CandidateConfiguration{SchemaVersion: runtimeconfig.SchemaVersion}
	for _, key := range runtimeconfig.Catalogue() {
		compiled, err := schema.CompileClassified(key.Classification, key.Declaration)
		if err != nil {
			t.Fatal(err)
		}
		declaration, err := compiled.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		p.Catalogue = append(p.Catalogue, CandidateConfigurationKey{Name: key.Name, Classification: string(key.Classification), Declaration: string(declaration), RequiredMode: "none", ForbiddenMode: "none"})
	}
	return p
}

func TestConfigurationMigrationPreview(t *testing.T) {
	for _, scenario := range []string{"old-catalogue", "old-pairing-catalogue", "missing-value", "true", "false", "zero-and-empty", "unexpected", "incompatible", "invalid", "missing-unregistered"} {
		t.Run(scenario, func(t *testing.T) {
			p := migrationCatalogue(t)
			values := map[string]string{"HIKYO_REAUTH_WINDOW_SECONDS": "0", "HIKYO_MAIL_PASSWORD": ""}
			switch scenario {
			case "old-pairing-catalogue":
				for i, key := range p.Catalogue {
					if key.Name == "HIKYO_PAIRING_SPKI_PIN" {
						p.Catalogue = append(p.Catalogue[:i], p.Catalogue[i+1:]...)
						break
					}
				}
			case "old-catalogue":
				for i, k := range p.Catalogue {
					if k.Name == "HIKYO_MCP_WRITE_ENABLED" {
						p.Catalogue = append(p.Catalogue[:i], p.Catalogue[i+1:]...)
						break
					}
				}
			case "true", "false":
				values["HIKYO_MCP_WRITE_ENABLED"] = scenario
			case "unexpected":
				p.Catalogue = append(p.Catalogue, CandidateConfigurationKey{Name: "UNEXPECTED"})
			case "incompatible":
				p.Catalogue[0].Declaration = "{}"
			case "invalid":
				values["HIKYO_MCP_WRITE_ENABLED"] = "bad"
			case "missing-unregistered":
				p.Catalogue = p.Catalogue[1:]
			}
			before := maps.Clone(values)
			beforeCatalogue := append([]CandidateConfigurationKey(nil), p.Catalogue...)
			got, next, err := PreviewConfigurationMigrations(p, values)
			wantError := scenario == "unexpected" || scenario == "incompatible" || scenario == "invalid" || scenario == "missing-unregistered"
			if (err != nil) != wantError {
				t.Fatalf("preview error: %v", err)
			}
			if !reflect.DeepEqual(before, values) || !reflect.DeepEqual(beforeCatalogue, p.Catalogue) {
				t.Fatal("preview mutated source")
			}
			if wantError {
				return
			}
			want := "false"
			if scenario == "true" {
				want = "true"
			}
			if next["HIKYO_MCP_WRITE_ENABLED"] != want || next["HIKYO_REAUTH_WINDOW_SECONDS"] != "0" || next["HIKYO_MAIL_PASSWORD"] != "" {
				t.Fatal("operator bytes or default changed")
			}
			if len(got.Catalogue) != len(runtimeconfig.Catalogue()) {
				t.Fatal("declaration not migrated")
			}
			if _, present := next["HIKYO_PAIRING_SPKI_PIN"]; present {
				t.Fatal("optional pairing pin received a fabricated default")
			}
		})
	}
}

type migrationKeyStore struct {
	*freshKeyStore
	reader *candidateKeys
}

func (f *migrationKeyStore) ActiveMasterWrappers(ctx context.Context) ([]crypto.WrappedKey, error) {
	return f.reader.ActiveMasterWrappers(ctx)
}
func (f *migrationKeyStore) AllOpenableTier3(ctx context.Context) ([]crypto.WrappedKey, error) {
	return f.reader.AllOpenableTier3(ctx)
}
func (f *migrationKeyStore) Tier3Versions(ctx context.Context, p crypto.Purpose, org, project string) ([]crypto.WrappedKey, error) {
	rows, err := f.reader.AllOpenableTier3(ctx)
	if err != nil {
		return nil, err
	}
	var out []crypto.WrappedKey
	for _, k := range rows {
		if k.Purpose == p && k.OrgID == org && k.ProjectID == project {
			out = append(out, k)
		}
	}
	return out, nil
}
func (f *migrationKeyStore) ActiveTier3(ctx context.Context, p crypto.Purpose, org, project string) (crypto.WrappedKey, error) {
	rows, err := f.Tier3Versions(ctx, p, org, project)
	if err != nil {
		return crypto.WrappedKey{}, err
	}
	if len(rows) == 0 {
		return crypto.WrappedKey{}, crypto.ErrNoKey
	}
	return rows[len(rows)-1], nil
}
func (f *migrationKeyStore) CreateTier3(ctx context.Context, k crypto.WrappedKey) error {
	_, err := f.session.conn.ExecContext(ctx, "INSERT INTO tier3_keys(id,purpose,org_id,project_id,version,master_key_version,state,blob,created_at) VALUES($1,$2,$3,$4,$5,$6,'active',$7,$8)", k.ID, string(k.Purpose), k.OrgID, k.ProjectID, k.Version, k.MasterKeyVersion, k.Blob, "2026-09-19T00:00:00Z")
	return err
}

func seedConfigurationMigration(t *testing.T, s *Session, scenario string) (State, []byte, map[string]string) {
	t.Helper()
	ctx := t.Context()
	state := prepareSessionMigration(t, s, "testdata/session-key-inventory")
	var err error
	state, err = s.Advance(ctx, state, SchemaWriteStarted)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.applyEmbedded(ctx, os.DirFS("../migrations/"+string(s.engine))); err != nil {
		t.Fatal(err)
	}
	state, err = s.Advance(ctx, state, SchemaApplied)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := s.CandidateKeys(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	root := bytes.Repeat([]byte{7}, crypto.KeySize)
	fresh := &freshKeyStore{session: s}
	if err := crypto.InitializeFreshHierarchy(ctx, fresh, bytes.Clone(root)); err != nil {
		t.Fatal(err)
	}
	ks := &migrationKeyStore{freshKeyStore: fresh, reader: reader}
	kr, err := crypto.LoadKeyring(ctx, ks, bytes.Clone(root))
	if err != nil {
		t.Fatal(err)
	}
	wrapped, sealer, err := kr.PrepareNewProject("org", "project")
	if err != nil {
		t.Fatal(err)
	}
	if err := ks.CreateTier3(ctx, wrapped); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO orgs(id,name,active,metadata,created_at) VALUES('org','owner',TRUE,'{}','2026-09-19T00:00:00Z'),('remote','remote',TRUE,'{}','2026-09-19T00:00:00Z')",
		"INSERT INTO projects(id,org_id,name,created_at) VALUES('project','org','self','2026-09-19T00:00:00Z'),('remote','remote','remote','2026-09-19T00:00:00Z')",
		"INSERT INTO environments(id,org_id,project_id,name,note,created_at,display_order) VALUES('env','org','project','runtime','','2026-09-19T00:00:00Z',0)",
		"INSERT INTO project_schema_revisions VALUES('org','project',27),('remote','remote',0)",
		"INSERT INTO snapshots(id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at) VALUES('snapshot','org','project','env',1,27,'operator','2026-09-19T00:00:00Z')",
	} {
		if _, err := s.conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.conn.ExecContext(ctx, "INSERT INTO self_config_binding(id,owner_instance_id,adoption_key,adopted_by,org_id,project_id,environment_id,schema_version,generation,desired_revision,desired_snapshot_id,incarnation,created_at,updated_at) VALUES(1,$1,'adoption','operator','org','project','env',1,1,1,'snapshot','incarnation','2026-09-19T00:00:00Z','2026-09-19T00:00:00Z')", state.InstanceID); err != nil {
		t.Fatal(err)
	}
	incarnation, err := state.RecoveryIncarnation.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.ExecContext(ctx, "UPDATE self_config_binding SET incarnation=$1", string(incarnation)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.ExecContext(ctx, "INSERT INTO self_config_retention VALUES('desired','snapshot')"); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{"HIKYO_REAUTH_WINDOW_SECONDS": "0", "HIKYO_MAIL_PASSWORD": "  preserve\nbytes  ", "HIKYO_MCP_ENABLED": "false"}
	if scenario == "old-pairing-catalogue" || scenario == "existing-pairing-pin" || scenario == "old-tls-profile-catalogue" {
		values["HIKYO_MCP_WRITE_ENABLED"] = "false"
		values["HIKYO_SECOND_FACTOR"] = "optional"
		values["HIKYO_MAX_KEYS_PER_PROJECT"] = "10000"
		values["HIKYO_DEFAULT_KEYS_PER_PROJECT"] = "1000"
		if scenario == "existing-pairing-pin" {
			values["HIKYO_PAIRING_SPKI_PIN"] = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
			values["HIKYO_TLS_PROFILE"] = "compat"
		}
		version := 4
		if scenario == "old-tls-profile-catalogue" {
			version = 5
		}
		if _, err := s.conn.ExecContext(ctx, "UPDATE self_config_binding SET migration_version=$1", version); err != nil {
			t.Fatal(err)
		}
	}
	if scenario == "old-key-limit-catalogue" {
		values["HIKYO_MCP_WRITE_ENABLED"] = "false"
		values["HIKYO_SECOND_FACTOR"] = "optional"
		if _, err := s.conn.ExecContext(ctx, "UPDATE self_config_binding SET migration_version=2"); err != nil {
			t.Fatal(err)
		}
	}
	if scenario == "existing-strict-profile" {
		// An operator-chosen strict profile is a stored value and must survive.
		values["HIKYO_MCP_WRITE_ENABLED"] = "false"
		values["HIKYO_SECOND_FACTOR"] = "optional"
		values["HIKYO_MAX_KEYS_PER_PROJECT"] = "10000"
		values["HIKYO_DEFAULT_KEYS_PER_PROJECT"] = "1000"
		values["HIKYO_TLS_PROFILE"] = "strict"
	}
	if scenario == "existing-true" {
		values["HIKYO_TLS_PROFILE"] = "compat"
		values["HIKYO_MCP_ENABLED"] = "true"
		values["HIKYO_MCP_WRITE_ENABLED"] = "true"
		values["HIKYO_SECOND_FACTOR"] = "optional"
		values["HIKYO_MAX_KEYS_PER_PROJECT"] = "10000"
		values["HIKYO_DEFAULT_KEYS_PER_PROJECT"] = "1000"
	}
	if scenario == "existing-false" {
		values["HIKYO_TLS_PROFILE"] = "compat"
		values["HIKYO_MCP_WRITE_ENABLED"] = "false"
		values["HIKYO_SECOND_FACTOR"] = "optional"
		values["HIKYO_MAX_KEYS_PER_PROJECT"] = "2500"
		values["HIKYO_DEFAULT_KEYS_PER_PROJECT"] = "1000"
	}
	if scenario == "invalid-value" {
		values["HIKYO_MCP_ENABLED"] = "invalid"
	}
	descriptions := map[string]string{}
	for _, key := range runtimeconfig.Catalogue() {
		descriptions[key.Name] = key.Description
	}
	for _, key := range migrationCatalogue(t).Catalogue {
		if key.Name == "HIKYO_PAIRING_SPKI_PIN" && scenario == "old-pairing-catalogue" {
			continue
		}
		if key.Name == "HIKYO_TLS_PROFILE" && scenario == "old-tls-profile-catalogue" {
			continue
		}
		if (key.Name == "HIKYO_MAX_KEYS_PER_PROJECT" || key.Name == "HIKYO_DEFAULT_KEYS_PER_PROJECT") && scenario == "old-key-limit-catalogue" {
			continue
		}
		if key.Name == "HIKYO_MCP_WRITE_ENABLED" && scenario != "missing-value" && scenario != "existing-true" && scenario != "existing-false" && scenario != "old-key-limit-catalogue" && scenario != "old-pairing-catalogue" && scenario != "existing-pairing-pin" && scenario != "old-tls-profile-catalogue" && scenario != "existing-strict-profile" {
			continue
		}
		if _, err := s.conn.ExecContext(ctx, "INSERT INTO keys(id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,created_at) VALUES($1,'org','project',$1,'',$2,$4,FALSE,'',$3,'none','none','2026-09-19T00:00:00Z')", key.Name, key.Classification, key.Declaration, descriptions[key.Name]); err != nil {
			t.Fatal(err)
		}
		value, ok := values[key.Name]
		if !ok {
			continue
		}
		valID := "value-" + key.Name
		entryID := "entry-" + key.Name
		cipher, err := sealer.SealValue(crypto.ValueAAD{OrgID: "org", ProjectID: "project", EnvID: "env", KeyID: key.Name, RowID: valID, FieldTag: "value"}, []byte(value))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.conn.ExecContext(ctx, "INSERT INTO value_entries VALUES($1,'org','project','env',$2,$3,'2026-09-19T00:00:00Z','operator')", valID, key.Name, cipher); err != nil {
			t.Fatal(err)
		}
		cipher, err = sealer.SealField(crypto.ProjectFieldAAD{OrgID: "org", ProjectID: "project", EnvironmentID: "env", SnapshotID: "snapshot", KeyID: key.Name, OwnerTable: "snapshot_entries", OwnerRowID: entryID, FieldTag: "snapshot_value"}, []byte(value))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.conn.ExecContext(ctx, "INSERT INTO snapshot_entries VALUES($1,'org','project','env','snapshot',$2,$2,$3,$4,$5)", entryID, key.Name, key.Classification, cipher, valID); err != nil {
			t.Fatal(err)
		}
	}
	return state, root, values
}

// Each scenario migrates two databases, and the CI race planner cannot divide one
// top-level test over its shards, so the scenarios are spread over three (#2417).
func TestManagedConfigurationMigrationAddsSettingsBothDatabases(t *testing.T) {
	testManagedConfigurationMigration(t, "old-catalogue", "old-key-limit-catalogue", "old-pairing-catalogue", "old-tls-profile-catalogue", "missing-value", "restored", "restored-suspended")
}

func TestManagedConfigurationMigrationKeepsValuesBothDatabases(t *testing.T) {
	testManagedConfigurationMigration(t, "existing-true", "existing-false", "existing-pairing-pin", "existing-strict-profile")
}

func TestManagedConfigurationMigrationRefusalsBothDatabases(t *testing.T) {
	testManagedConfigurationMigration(t, "invalid-value", "catalogue-drift", "foreign-owner", "rollback", "stale-generation", "suspended", "suspended-current-version", "retiring-only")
}

func testManagedConfigurationMigration(t *testing.T, scenarios ...string) {
	t.Helper()
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			both(t, func(t *testing.T, cfg Config) {
				err := WithLock(t.Context(), cfg, func(s *Session) error {
					state, root, values := seedConfigurationMigration(t, s, scenario)
					ctx := t.Context()
					beforePayload := retainedMigrationPayload(t, s)
					switch scenario {
					case "catalogue-drift":
						if _, err := s.conn.ExecContext(ctx, "UPDATE keys SET declaration='{}' WHERE name='HIKYO_MCP_ENABLED'"); err != nil {
							return err
						}
					case "foreign-owner":
						if _, err := s.conn.ExecContext(ctx, "UPDATE self_config_binding SET owner_instance_id='remote'"); err != nil {
							return err
						}
					case "retiring-only":
						if _, err := s.conn.ExecContext(ctx, "UPDATE tier3_keys SET state='retiring' WHERE purpose='project'"); err != nil {
							return err
						}
					case "suspended":
						if _, err := s.conn.ExecContext(ctx, "UPDATE self_config_binding SET suspended=TRUE"); err != nil {
							return err
						}
					// No setting to add must not let the upgrade past the pending Apply.
					case "suspended-current-version":
						if _, err := s.conn.ExecContext(ctx, "UPDATE self_config_binding SET suspended=TRUE,migration_version=$1", runtimeconfig.MigrationVersion); err != nil {
							return err
						}
					// A restore or an operator key rotation leaves the row on the old
					// incarnation, whatever its suspended flag was (#1791).
					case "restored", "restored-suspended":
						if _, err := s.conn.ExecContext(ctx, "UPDATE self_config_binding SET incarnation='stale',suspended=$1", scenario == "restored-suspended"); err != nil {
							return err
						}
					case "stale-generation":
						state.Generation++
					case "rollback":
						s.beforeCommit = func() error { return errors.New("commit refused") }
					}
					check := func(_ context.Context, p *CandidateConfiguration, v map[string]string) error {
						if len(p.Catalogue) != len(runtimeconfig.Catalogue()) {
							return errors.New("catalogue incomplete")
						}
						for k, want := range values {
							if v[k] != want {
								return fmt.Errorf("changed %s", k)
							}
						}
						return nil
					}
					beforeState := migrationStateCounts(t, s)
					err := s.MigrateConfiguration(ctx, state, bytes.Clone(root), check)
					if !reflect.DeepEqual(beforePayload, retainedMigrationPayload(t, s)) {
						return errors.New("migration rewrote existing ciphertext")
					}
					failure := scenario == "invalid-value" || scenario == "catalogue-drift" || scenario == "foreign-owner" || scenario == "rollback" || scenario == "stale-generation" || strings.HasPrefix(scenario, "suspended") || scenario == "retiring-only"
					if failure {
						if !reflect.DeepEqual(beforeState, migrationStateCounts(t, s)) {
							return errors.New("failed migration left partial writes")
						}
						if err == nil {
							return errors.New("invalid migration accepted")
						}
						// This installation ran and could Apply, so an upgrade waits for it.
						if strings.HasPrefix(scenario, "suspended") && !strings.Contains(err.Error(), "an upgrade needs its Apply first") {
							return fmt.Errorf("suspended refusal: %w", err)
						}
						var count int
						if err := s.conn.QueryRowContext(ctx, "SELECT count(*) FROM snapshots").Scan(&count); err != nil {
							return err
						}
						if count != 1 {
							return errors.New("failure changed snapshots")
						}
						return nil
					}
					if err != nil {
						return err
					}
					keys, err := s.CandidateKeys(ctx, state)
					if err != nil {
						return err
					}
					p, err := keys.Configuration(ctx)
					if err != nil {
						return err
					}
					got, err := crypto.OpenExistingProjectFields(ctx, keys, bytes.Clone(root), p.OrgID, p.ProjectID, p.Fields)
					if err != nil {
						return err
					}
					want := maps.Clone(values)
					if _, ok := want["HIKYO_MCP_WRITE_ENABLED"]; !ok {
						want["HIKYO_MCP_WRITE_ENABLED"] = "false"
					}
					if _, ok := want["HIKYO_SECOND_FACTOR"]; !ok {
						want["HIKYO_SECOND_FACTOR"] = "optional"
					}
					if _, ok := want["HIKYO_MAX_KEYS_PER_PROJECT"]; !ok {
						want["HIKYO_MAX_KEYS_PER_PROJECT"] = "10000"
					}
					if _, ok := want["HIKYO_DEFAULT_KEYS_PER_PROJECT"]; !ok {
						want["HIKYO_DEFAULT_KEYS_PER_PROJECT"] = "1000"
					}
					if _, ok := want["HIKYO_TLS_PROFILE"]; !ok {
						// #1127: an upgraded instance records the explicit compatible profile.
						want["HIKYO_TLS_PROFILE"] = "compat"
					}
					if !reflect.DeepEqual(got, want) {
						return errors.New("operator values changed")
					}
					var generation, revision, version, count, audits int
					if err := s.conn.QueryRowContext(ctx, "SELECT generation,desired_revision,migration_version FROM self_config_binding").Scan(&generation, &revision, &version); err != nil {
						return err
					}
					changed := scenario != "existing-true" && scenario != "existing-false" && scenario != "existing-pairing-pin" && scenario != "existing-strict-profile"
					wantRevision := 1
					if changed {
						wantRevision = 2
					}
					if generation != wantRevision || revision != wantRevision || version != int(runtimeconfig.MigrationVersion) {
						return fmt.Errorf("revision semantics %d %d %d", generation, revision, version)
					}
					// The fixture's own snapshot is written raw and carries no payload size.
					var valueBytes, snapshotBytes, heldValues, heldSnapshots int64
					if err := s.conn.QueryRowContext(ctx, `SELECT value_bytes, snapshot_bytes,
						(SELECT COALESCE(SUM(octet_length(ciphertext)), 0) FROM value_entries),
						(SELECT COALESCE(SUM(octet_length(ciphertext)), 0) FROM snapshot_entries WHERE snapshot_id <> 'snapshot')
						FROM project_storage WHERE project_id='project'`).Scan(&valueBytes, &snapshotBytes, &heldValues, &heldSnapshots); err != nil {
						return err
					}
					if valueBytes != heldValues || snapshotBytes != heldSnapshots || changed != (heldSnapshots > 0) {
						return fmt.Errorf("storage accounted %d and %d, stored %d and %d", valueBytes, snapshotBytes, heldValues, heldSnapshots)
					}
					var schemaRevision int
					if err := s.conn.QueryRowContext(ctx, "SELECT revision FROM project_schema_revisions WHERE org_id='org' AND project_id='project'").Scan(&schemaRevision); err != nil {
						return err
					}
					expectedSchema := 27
					if scenario == "old-catalogue" || scenario == "restored" || scenario == "restored-suspended" {
						expectedSchema = 28
					}
					if scenario == "old-key-limit-catalogue" {
						expectedSchema = 28
					}
					if scenario == "old-pairing-catalogue" || scenario == "old-tls-profile-catalogue" {
						expectedSchema = 28
					}
					if schemaRevision != expectedSchema {
						return fmt.Errorf("schema revision %d want %d", schemaRevision, expectedSchema)
					}
					if scenario == "old-pairing-catalogue" {
						var classification, declaration, required, forbidden string
						if err := s.conn.QueryRowContext(ctx, "SELECT classification,declaration,required_mode,forbidden_mode FROM keys WHERE org_id='org' AND project_id='project' AND name='HIKYO_PAIRING_SPKI_PIN'").Scan(&classification, &declaration, &required, &forbidden); err != nil {
							return err
						}
						for _, expected := range migrationCatalogue(t).Catalogue {
							if expected.Name == "HIKYO_PAIRING_SPKI_PIN" && (classification != expected.Classification || declaration != expected.Declaration || required != "none" || forbidden != "none") {
								return errors.New("pairing declaration changed classification or presence policy")
							}
						}
						for _, query := range []string{
							"SELECT count(*) FROM value_entries WHERE key_id IN (SELECT id FROM keys WHERE name='HIKYO_PAIRING_SPKI_PIN')",
							"SELECT count(*) FROM snapshot_entries WHERE key_id IN (SELECT id FROM keys WHERE name='HIKYO_PAIRING_SPKI_PIN')",
						} {
							if err := s.conn.QueryRowContext(ctx, query).Scan(&count); err != nil {
								return err
							}
							if count != 0 {
								return errors.New("optional pairing pin acquired a stored value")
							}
						}
					}
					if changed {
						var previous, desired string
						if err := s.conn.QueryRowContext(ctx, "SELECT snapshot_id FROM self_config_retention WHERE slot='previous'").Scan(&previous); err != nil {
							return err
						}
						if err := s.conn.QueryRowContext(ctx, "SELECT snapshot_id FROM self_config_retention WHERE slot='desired'").Scan(&desired); err != nil {
							return err
						}
						if previous != "snapshot" || desired == "snapshot" || desired != p.Fields[0].AAD.SnapshotID {
							return errors.New("retention did not preserve source")
						}
						var id string
						var cipher []byte
						if err := s.conn.QueryRowContext(ctx, "SELECT id,ciphertext FROM value_entries WHERE org_id='org' AND project_id='project' AND environment_id='env' AND key_id IN (SELECT id FROM keys WHERE name='HIKYO_MCP_WRITE_ENABLED')").Scan(&id, &cipher); err != nil {
							return err
						}
						if err := crypto.WithExistingProjectSealer(ctx, keys, bytes.Clone(root), "org", "project", func(sealer *crypto.ProjectSealer) error {
							var keyID string
							for _, field := range p.Fields {
								if field.Name == "HIKYO_MCP_WRITE_ENABLED" {
									keyID = field.AAD.KeyID
								}
							}
							plain, err := sealer.OpenValue(crypto.ValueAAD{OrgID: "org", ProjectID: "project", EnvID: "env", KeyID: keyID, RowID: id, FieldTag: "value"}, cipher)
							defer crypto.Zero(plain)
							if err != nil {
								return err
							}
							if string(plain) != "false" {
								return errors.New("live default is not disabled")
							}
							return nil
						}); err != nil {
							return err
						}
					}
					for range 2 {
						if err := s.MigrateConfiguration(ctx, state, bytes.Clone(root), check); err != nil {
							return err
						}
					}
					if err := s.conn.QueryRowContext(ctx, "SELECT count(*) FROM snapshots").Scan(&count); err != nil {
						return err
					}
					if count != wantRevision {
						return errors.New("retry duplicated snapshots")
					}
					if scenario == "restored" || scenario == "restored-suspended" {
						// The fence is the started server's decision, never this step's.
						var incarnation string
						var suspended bool
						if err := s.conn.QueryRowContext(ctx, "SELECT incarnation,suspended FROM self_config_binding").Scan(&incarnation, &suspended); err != nil {
							return err
						}
						if incarnation != "stale" || suspended != (scenario == "restored-suspended") {
							return fmt.Errorf("migration touched the restore fence: %s %t", incarnation, suspended)
						}
					}
					if err := s.conn.QueryRowContext(ctx, "SELECT count(*) FROM audit_instance_events WHERE type='self_config.migrated'").Scan(&audits); err != nil {
						return err
					}
					if audits != wantRevision-1 {
						return errors.New("audit missing or duplicated")
					}
					if err := s.conn.QueryRowContext(ctx, "SELECT count(*) FROM keys WHERE org_id='remote'").Scan(&count); err != nil {
						return err
					}
					if count != 0 {
						return errors.New("remote mutated")
					}
					healthy, err := s.Advance(ctx, state, Healthy)
					if err != nil {
						return err
					}
					if err := s.MigrateConfiguration(ctx, healthy, bytes.Clone(root), check); !errors.Is(err, ErrConflict) {
						return fmt.Errorf("healthy fence: %v", err)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestMissingMigrationNamesSetting(t *testing.T) {
	p := migrationCatalogue(t)
	p.Catalogue = p.Catalogue[1:]
	_, _, err := PreviewConfigurationMigrations(p, nil)
	if err == nil || !strings.Contains(err.Error(), "HIKYO_MAIL_ADDR") || !strings.Contains(err.Error(), "operator input") {
		t.Fatalf("actionable refusal: %v", err)
	}
}

func TestConfigurationMigrationsUsePerSettingDefaults(t *testing.T) {
	text := func(value string) *string { return &value }
	for _, tc := range []struct {
		name, key string
		fallback  *string
		existing  *string
		want      string
		refused   bool
	}{
		{name: "integer default", key: "HIKYO_REAUTH_WINDOW_SECONDS", fallback: text("600"), want: "600"},
		{name: "string default", key: "HIKYO_UPDATE_CHANNEL", fallback: text("stable"), want: "stable"},
		{name: "explicit zero", key: "HIKYO_REAUTH_WINDOW_SECONDS", fallback: text("600"), existing: text("0"), want: "0"},
		{name: "explicit empty", key: "HIKYO_MAIL_PASSWORD", fallback: text("default"), existing: text(""), want: ""},
		{name: "missing default", key: "HIKYO_UPDATE_CHANNEL", refused: true},
		{name: "invalid default", key: "HIKYO_REAUTH_WINDOW_SECONDS", fallback: text("false"), refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{}
			if tc.existing != nil {
				values[tc.key] = *tc.existing
			}
			_, err := planConfigurationMigrationsWith(migrationCatalogue(t), values, 0, []runtimeconfig.Migration{{Version: 1, Name: tc.key, Default: tc.fallback}})
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), tc.key) || !strings.Contains(err.Error(), "operator input") {
					t.Fatalf("actionable error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if values[tc.key] != tc.want {
				t.Fatalf("got %q want %q", values[tc.key], tc.want)
			}
		})
	}
}

func retainedMigrationPayload(t *testing.T, s *Session) map[string]string {
	t.Helper()
	rows, err := s.conn.QueryContext(t.Context(), "SELECT id,ciphertext FROM snapshot_entries WHERE snapshot_id='snapshot' UNION ALL SELECT id,ciphertext FROM value_entries WHERE id LIKE 'value-%'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id string
		var cipher []byte
		if err := rows.Scan(&id, &cipher); err != nil {
			t.Fatal(err)
		}
		out[id] = string(cipher)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
func migrationStateCounts(t *testing.T, s *Session) []int64 {
	t.Helper()
	queries := []string{"SELECT count(*) FROM keys", "SELECT count(*) FROM snapshots", "SELECT count(*) FROM snapshot_entries", "SELECT count(*) FROM value_entries", "SELECT count(*) FROM revision_key_changes", "SELECT count(*) FROM audit_instance_events", "SELECT count(*) FROM self_config_retention", "SELECT revision FROM project_schema_revisions WHERE org_id='org' AND project_id='project'", "SELECT migration_version FROM self_config_binding", "SELECT generation FROM self_config_binding", "SELECT desired_revision FROM self_config_binding"}
	var out []int64
	for _, query := range queries {
		var n int64
		if err := s.conn.QueryRowContext(t.Context(), query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

const (
	publishAhead    = "INSERT INTO snapshots(id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at) VALUES('ahead','org','project','env',2,27,'operator','2026-09-20T00:00:00Z')"
	unfinishedApply = "INSERT INTO self_config_jobs(id,idempotency_key,principal_id,snapshot_id,revision,schema_version,expected_generation,generation,status,created_at,updated_at) VALUES('job','job','operator','snapshot',1,1,1,2,'preparing','2026-09-20T00:00:00Z','2026-09-20T00:00:00Z')"
	suspend         = "UPDATE self_config_binding SET suspended=TRUE"
	restore         = "UPDATE self_config_binding SET suspended=TRUE,incarnation='stale'"
	targetCommitted = "INSERT INTO audit_tenant_events(id,type,schema_version,occurred_at,occurred_asserted,recorded_at,actor_class,scope_class,org_id,outcome,origin,payload) VALUES($1,'self_config.target_committed',1,'2026-09-20T00:00:00Z',FALSE,'2026-09-20T00:00:00Z','system','org','org','success','system',$2)"
)

// The early check on the healthy source and the late one after the schema
// migration must give the same answer: an early refusal the late check would not
// give blocks an upgrade that works, and a missing one costs a restore.
// The cases of a scenario share one database, because migrating it is most of
// the work: first every late answer, then every early one.
func TestConfigurationIsCheckedEarlyExactlyAsLate(t *testing.T) {
	const awaiting, unfinished, suspended = "has a published revision awaiting Apply; on the source release, apply it, or publish and apply a revision that undoes it", "Apply is unfinished", "an upgrade needs its Apply first"
	type stored struct {
		name       string
		statements []string
		want       string
	}
	for scenario, cases := range map[string][]stored{
		"old-tls-profile-catalogue": {
			{"applied", nil, ""},
			{"unapplied revision", []string{publishAhead}, awaiting},
			{"unfinished Apply", []string{unfinishedApply}, unfinished},
			{"suspended by its own server", []string{suspend}, suspended},
			{"restored", []string{restore}, ""},
			{"restored and unapplied", []string{restore, publishAhead}, ""},
			{"restored, Apply left open", []string{restore, unfinishedApply}, ""},
			{"current version, unapplied", []string{publishAhead, "UPDATE self_config_binding SET migration_version=6"}, ""},
		},
		"existing-strict-profile": {
			{"old version, nothing to add", []string{publishAhead}, ""},
			{"old version, Apply left open", []string{unfinishedApply}, ""},
			{"missing value only", []string{publishAhead, "UPDATE snapshot_entries SET snapshot_id='ahead' WHERE key_name='HIKYO_TLS_PROFILE'"}, awaiting},
			{"restored, missing value only", []string{restore, publishAhead, "UPDATE snapshot_entries SET snapshot_id='ahead' WHERE key_name='HIKYO_TLS_PROFILE'"}, ""},
		},
	} {
		t.Run(scenario, func(t *testing.T) {
			both(t, func(t *testing.T, cfg Config) {
				err := WithLock(t.Context(), cfg, func(s *Session) error {
					ctx := t.Context()
					state, root, _ := seedConfigurationMigration(t, s, scenario)
					clean := migrationStateCounts(t, s)
					var version int64
					if err := s.conn.QueryRowContext(ctx, "SELECT migration_version FROM self_config_binding").Scan(&version); err != nil {
						return err
					}
					ask := func(when string, check func() error) error {
						for _, tc := range cases {
							for _, statement := range tc.statements {
								if _, err := s.conn.ExecContext(ctx, statement); err != nil {
									return fmt.Errorf("%s: %w", tc.name, err)
								}
							}
							before := migrationStateCounts(t, s)
							err := check()
							if (tc.want == "") != (err == nil) || tc.want != "" && !strings.Contains(err.Error(), tc.want) {
								t.Errorf("%s, %s: %v, want %q", tc.name, when, err, tc.want)
							}
							// Nothing was written yet, so nobody may be told to restore.
							if when == "early" && err != nil && strings.Contains(err.Error(), "backup") {
								t.Errorf("%s: early refusal gives late advice: %v", tc.name, err)
							}
							if !reflect.DeepEqual(before, migrationStateCounts(t, s)) {
								t.Errorf("%s, %s: the check wrote something", tc.name, when)
							}
							for _, statement := range []string{
								"UPDATE snapshot_entries SET snapshot_id='snapshot' WHERE snapshot_id='ahead'",
								"DELETE FROM snapshots WHERE id='ahead'",
								"DELETE FROM self_config_jobs",
								fmt.Sprintf("UPDATE self_config_binding SET suspended=FALSE,incarnation=(SELECT incarnation FROM upgrade_control),migration_version=%d", version),
							} {
								if _, err := s.conn.ExecContext(ctx, statement); err != nil {
									return fmt.Errorf("undo %s: %w", tc.name, err)
								}
							}
							// The counts do not cover what else a case may change.
							var restored bool
							if err := s.conn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM self_config_binding b JOIN upgrade_control c ON c.incarnation=b.incarnation WHERE NOT b.suspended)=1
								AND NOT EXISTS (SELECT 1 FROM self_config_jobs) AND NOT EXISTS (SELECT 1 FROM snapshot_entries WHERE snapshot_id<>'snapshot')`).Scan(&restored); err != nil {
								return err
							}
							if !restored || !reflect.DeepEqual(clean, migrationStateCounts(t, s)) {
								return fmt.Errorf("%s left something for the next case", tc.name)
							}
						}
						return nil
					}
					check := func(context.Context, *CandidateConfiguration, map[string]string) error { return nil }
					rolledBack := errors.New("rolled back")
					if err := ask("late", func() error {
						// A started upgrade is not the early check's business, whatever is stored.
						if err := s.CheckConfigurationApplied(ctx, state); err != nil {
							t.Errorf("started upgrade: %v", err)
						}
						s.beforeCommit = func() error { return rolledBack }
						defer func() { s.beforeCommit = nil }()
						err := s.MigrateConfiguration(ctx, state, bytes.Clone(root), check)
						if errors.Is(err, rolledBack) {
							return nil
						}
						return err
					}); err != nil {
						return err
					}
					healthy, err := s.Advance(ctx, state, Healthy)
					if err != nil {
						return err
					}
					if healthy.Maintenance {
						return errors.New("the fixture did not finish its route")
					}
					if err := ask("early", func() error { return s.CheckConfigurationApplied(ctx, healthy) }); err != nil {
						return err
					}
					if after, err := s.Read(ctx); err != nil || !equalRecord(after, healthy) {
						t.Errorf("the check changed the control state: %v", err)
					}
					// A configuration from before migration versions, then none at all.
					for _, statements := range [][]string{
						{"ALTER TABLE self_config_binding RENAME COLUMN migration_version TO other_version"},
						{"ALTER TABLE self_config_binding RENAME COLUMN other_version TO migration_version", "DELETE FROM self_config_binding"},
					} {
						for _, statement := range statements {
							if _, err := s.conn.ExecContext(ctx, statement); err != nil {
								return err
							}
						}
						if err := s.CheckConfigurationApplied(ctx, healthy); err != nil {
							t.Errorf("%s: %v", statements, err)
						}
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// An upgrade shows the descriptions of its own release, also when that release
// adds no setting (#1562).
func TestMigrationRefreshesStoredDescriptions(t *testing.T) {
	both(t, func(t *testing.T, cfg Config) {
		if err := WithLock(t.Context(), cfg, func(s *Session) error {
			ctx := t.Context()
			state, root, _ := seedConfigurationMigration(t, s, "existing-strict-profile")
			for _, statement := range []string{
				fmt.Sprintf("UPDATE self_config_binding SET migration_version=%d", runtimeconfig.MigrationVersion),
				"UPDATE keys SET description='An older text.' WHERE name IN ('HIKYO_MAIL_PASSWORD','HIKYO_TLS_PROFILE')",
				"INSERT INTO keys(id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,created_at) SELECT 'remote-key','remote','remote',name,'',classification,'Somebody else wrote this.',FALSE,'',declaration,'none','none',created_at FROM keys WHERE name='HIKYO_MAIL_PASSWORD'",
			} {
				if _, err := s.conn.ExecContext(ctx, statement); err != nil {
					return err
				}
			}
			before := migrationStateCounts(t, s)
			for range 2 { // A second run must change nothing.
				if err := s.MigrateConfiguration(ctx, state, bytes.Clone(root), func(context.Context, *CandidateConfiguration, map[string]string) error { return nil }); err != nil {
					return err
				}
			}
			before[7]++ // The schema revision, and nothing else.
			if after := migrationStateCounts(t, s); !reflect.DeepEqual(before, after) {
				t.Errorf("counts %v, want %v", after, before)
			}
			for _, key := range runtimeconfig.Catalogue() {
				var stored string
				if err := s.conn.QueryRowContext(ctx, "SELECT description FROM keys WHERE org_id='org' AND name=$1", key.Name).Scan(&stored); err != nil {
					return err
				}
				if stored != key.Description {
					t.Errorf("%s keeps %q", key.Name, stored)
				}
			}
			var remote string
			if err := s.conn.QueryRowContext(ctx, "SELECT description FROM keys WHERE org_id='remote'").Scan(&remote); err != nil {
				return err
			}
			if remote != "Somebody else wrote this." {
				t.Errorf("another project's key now says %q", remote)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// A backup can hold a published revision nobody applied, or an Apply that was
// under way. Restored into a release that adds a setting, the applied
// configuration goes on as the newest revision, and the pending one stays whole
// in the history, where a restore can publish it again. An Apply that committed
// its target made that the applied configuration (#2150).
func TestRestoredConfigurationSetsThePendingRevisionAside(t *testing.T) {
	for _, apply := range []string{"pending", "committed", "under repair", "ended by an earlier restore", "completed", "aborted, then recovered by hand"} {
		t.Run(apply, func(t *testing.T) { restoredConfiguration(t, apply) })
	}
}

func restoredConfiguration(t *testing.T, apply string) {
	committed, open, previous := apply != "pending", 1, "snapshot"
	const edited, cleared, added = "HIKYO_SECOND_FACTOR", "HIKYO_MAIL_PASSWORD", "HIKYO_PAIRING_SPKI_PIN"
	both(t, func(t *testing.T, cfg Config) {
		if err := WithLock(t.Context(), cfg, func(s *Session) error {
			ctx := t.Context()
			state, root, applied := seedConfigurationMigration(t, s, "old-tls-profile-catalogue")
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := s.conn.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			keys, err := s.CandidateKeys(ctx, state)
			if err != nil {
				return err
			}
			sealed := func(use func(*crypto.ProjectSealer) error) {
				t.Helper()
				if err := crypto.WithExistingProjectSealer(ctx, keys, bytes.Clone(root), "org", "project", use); err != nil {
					t.Fatal(err)
				}
			}
			pending := maps.Clone(applied)
			pending[edited], pending[added] = "required", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
			delete(pending, cleared)
			// What a publish writes: the changed live values under new ids, and a
			// snapshot of all of them.
			exec(publishAhead)
			exec("DELETE FROM value_entries WHERE key_id IN ($1,$2)", edited, cleared)
			exec("INSERT INTO secret_value_occurrences VALUES('value-'||$1,'org','project','env')", cleared)
			sealed(func(sealer *crypto.ProjectSealer) error {
				for key, value := range pending {
					valueID, entryID := "value-"+key, "ahead-"+key
					if key == edited || key == added {
						valueID = "pending-" + key
						cipher, err := sealer.SealValue(crypto.ValueAAD{OrgID: "org", ProjectID: "project", EnvID: "env", KeyID: key, RowID: valueID, FieldTag: "value"}, []byte(value))
						if err != nil {
							return err
						}
						exec("INSERT INTO value_entries VALUES($1,'org','project','env',$2,$3,'2026-09-20T00:00:00Z','operator')", valueID, key, cipher)
					}
					cipher, err := sealer.SealField(crypto.ProjectFieldAAD{OrgID: "org", ProjectID: "project", EnvironmentID: "env", SnapshotID: "ahead", KeyID: key, OwnerTable: "snapshot_entries", OwnerRowID: entryID, FieldTag: "snapshot_value"}, []byte(value))
					if err != nil {
						return err
					}
					exec("INSERT INTO snapshot_entries SELECT $1,'org','project','env','ahead',id,name,classification,$2,$3 FROM keys WHERE org_id='org' AND id=$4", entryID, cipher, valueID, key)
				}
				return nil
			})
			// What StartJob and CommitJob write.
			job := strings.Replace(unfinishedApply, "'snapshot',1", "'ahead',2", 1)
			if committed {
				job = strings.Replace(job, "'preparing'", "'partial'", 1)
				exec("UPDATE self_config_binding SET desired_snapshot_id='ahead',desired_revision=2,previous_snapshot_id='snapshot',generation=2")
				exec("UPDATE self_config_retention SET snapshot_id='ahead' WHERE slot='desired'")
				exec("INSERT INTO self_config_retention VALUES('previous','snapshot')")
				applied = pending
			}
			exec(job)
			// Only a commit writes this event.
			if committed && apply != "aborted, then recovered by hand" {
				exec(targetCommitted, "commit", `{"generation":2,"job_id":"job"}`)
			}
			exec("INSERT INTO self_config_retention VALUES('candidate','ahead')")
			switch apply {
			case "under repair":
				exec("UPDATE self_config_jobs SET status='superseded'")
				exec(strings.NewReplacer("'job','job'", "'repair','repair'", "'snapshot',1,1,1,2", "'ahead',2,1,2,3").Replace(unfinishedApply))
			case "ended by an earlier restore":
				exec("UPDATE self_config_jobs SET status='aborted',error_code='restored'")
				open = 0
			case "completed":
				exec("UPDATE self_config_jobs SET status='applied'")
				open, previous = 0, "ahead"
			case "aborted, then recovered by hand":
				exec("UPDATE self_config_jobs SET status='aborted',error_code='preparation_failed'")
				open, previous = 0, "ahead"
			}
			exec(restore)

			// held opens what a table holds: each key's value and value identity.
			type held struct{ value, id string }
			read := func(query string, open func(*crypto.ProjectSealer, string, string, string, []byte) ([]byte, error)) map[string]held {
				t.Helper()
				out := map[string]held{}
				sealed(func(sealer *crypto.ProjectSealer) error {
					rows, err := s.conn.QueryContext(ctx, query)
					if err != nil {
						return err
					}
					defer func() { _ = rows.Close() }()
					for rows.Next() {
						var id, key, name, valueID string
						var cipher []byte
						if err := rows.Scan(&id, &key, &name, &valueID, &cipher); err != nil {
							return err
						}
						plain, err := open(sealer, id, key, valueID, cipher)
						if err != nil {
							return fmt.Errorf("%s: %w", name, err)
						}
						out[name] = held{string(plain), valueID}
					}
					return rows.Err()
				})
				return out
			}
			live := func() map[string]held {
				return read("SELECT v.id,v.key_id,k.name,v.id,v.ciphertext FROM value_entries v JOIN keys k ON k.id=v.key_id", func(sealer *crypto.ProjectSealer, id, key, _ string, cipher []byte) ([]byte, error) {
					return sealer.OpenValue(crypto.ValueAAD{OrgID: "org", ProjectID: "project", EnvID: "env", KeyID: key, RowID: id, FieldTag: "value"}, cipher)
				})
			}
			revision := func(number int) map[string]held {
				var snapshot string
				if err := s.conn.QueryRowContext(ctx, "SELECT id FROM snapshots WHERE environment_id='env' AND revision=$1", number).Scan(&snapshot); err != nil {
					t.Fatalf("revision %d: %v", number, err)
				}
				return read("SELECT id,key_id,key_name,value_entry_id,ciphertext FROM snapshot_entries WHERE snapshot_id='"+snapshot+"'", func(sealer *crypto.ProjectSealer, id, key, _ string, cipher []byte) ([]byte, error) {
					return sealer.OpenField(crypto.ProjectFieldAAD{OrgID: "org", ProjectID: "project", EnvironmentID: "env", SnapshotID: snapshot, KeyID: key, OwnerTable: "snapshot_entries", OwnerRowID: id, FieldTag: "snapshot_value"}, cipher)
				})
			}
			source, ahead := revision(1), revision(2)
			if !reflect.DeepEqual(live(), ahead) {
				return errors.New("the fixture did not publish the pending revision")
			}

			check := func(_ context.Context, _ *CandidateConfiguration, values map[string]string) error {
				for key, want := range applied {
					if values[key] != want {
						return fmt.Errorf("the candidate changed %s", key)
					}
				}
				return nil
			}
			for range 2 { // A second run must add nothing.
				if err := s.MigrateConfiguration(ctx, state, bytes.Clone(root), check); err != nil {
					return err
				}
			}

			migrated := revision(3)
			want, history := maps.Clone(ahead), map[string]string{"HIKYO_TLS_PROFILE": "added"}
			want["HIKYO_TLS_PROFILE"] = held{"compat", migrated["HIKYO_TLS_PROFILE"].id}
			if !committed {
				delete(want, added)
				history[edited], history[cleared], history[added] = "edited", "added", "removed"
				for _, key := range []string{edited, cleared} {
					want[key] = held{source[key].value, migrated[key].id}
					if id := migrated[key].id; id == source[key].id || id == ahead[key].id {
						t.Errorf("%s reuses a value identity", key)
					}
				}
				var secret int
				if err := s.conn.QueryRowContext(ctx, "SELECT count(*) FROM secret_value_occurrences WHERE value_entry_id=$1", migrated[cleared].id).Scan(&secret); err != nil {
					return err
				}
				if secret != 1 {
					t.Error("a secret value lost its mark")
				}
			}
			if !reflect.DeepEqual(migrated, want) {
				t.Error("the migrated revision is not the applied configuration plus the new setting")
			}
			if !reflect.DeepEqual(live(), migrated) {
				t.Error("the live values are not those of the newest revision")
			}
			if !reflect.DeepEqual(revision(1), source) || !reflect.DeepEqual(revision(2), ahead) {
				t.Error("the migration changed an earlier revision")
			}
			changes := map[string]string{}
			rows, err := s.conn.QueryContext(ctx, "SELECT key_name,change FROM revision_key_changes WHERE environment_id='env' AND revision=3")
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var name, change string
				if err := rows.Scan(&name, &change); err != nil {
					return err
				}
				changes[name] = change
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if !maps.Equal(changes, history) {
				t.Errorf("history of the migrated revision: %v, want %v", changes, history)
			}
			// The started server suspends the row and ends the Apply, never this step.
			generation := 2
			if committed {
				generation = 3
			}
			var ok bool
			if err := s.conn.QueryRowContext(ctx, `SELECT desired_revision=3 AND generation=$1 AND incarnation='stale'
				AND previous_snapshot_id=$3 AND (SELECT snapshot_id FROM self_config_retention WHERE slot='previous')=$3
				AND (SELECT snapshot_id FROM self_config_retention WHERE slot='desired')=desired_snapshot_id
				AND (SELECT count(*) FROM snapshots WHERE environment_id='env')=3
				AND (SELECT count(*) FROM self_config_jobs WHERE status IN ('preparing','partial'))=$2
				AND (SELECT count(*) FROM audit_instance_events WHERE type='self_config.migrated')=1
				AND (SELECT value_bytes FROM project_storage WHERE project_id='project')=(SELECT SUM(octet_length(ciphertext)) FROM value_entries)
				FROM self_config_binding`, generation, open, previous).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				t.Error("the binding, the open Apply, the audit trail or the accounted storage is wrong")
			}
			// A second hop of the same route, as a later release with another
			// setting would write it. No server started in between.
			var first string
			if err := s.conn.QueryRowContext(ctx, "SELECT desired_snapshot_id FROM self_config_binding").Scan(&first); err != nil {
				return err
			}
			exec("DELETE FROM snapshot_entries WHERE snapshot_id=$1 AND key_name='HIKYO_TLS_PROFILE'", first)
			exec("DELETE FROM value_entries WHERE key_id IN (SELECT id FROM keys WHERE name='HIKYO_TLS_PROFILE')")
			exec("UPDATE self_config_binding SET migration_version=$1", runtimeconfig.MigrationVersion-1)
			if err := s.MigrateConfiguration(ctx, state, bytes.Clone(root), check); err != nil {
				return err
			}
			// An Apply that never completed keeps the last completed target.
			// Otherwise the first hop's snapshot is it, as before.
			want2 := first
			if committed && previous == "snapshot" {
				want2 = previous
			}
			if err := s.conn.QueryRowContext(ctx, `SELECT generation=$1 AND previous_snapshot_id=$2
				AND (SELECT snapshot_id FROM self_config_retention WHERE slot='previous')=$2
				FROM self_config_binding`, generation+1, want2).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				t.Error("the second hop lost the last completed target")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// addsConfiguration answers from names alone what the real plan answers from
// decrypted values, for every setting a release added and every older version.
func TestAddsConfigurationMatchesThePlan(t *testing.T) {
	complete := map[string]string{}
	for _, migration := range runtimeconfig.Migrations() {
		if migration.Default != nil {
			complete[migration.Name] = *migration.Default
		}
	}
	for version := int64(0); version <= runtimeconfig.MigrationVersion; version++ {
		for _, missing := range append(runtimeconfig.Migrations(), runtimeconfig.Migration{}) {
			for _, keyMissing := range []bool{false, true} {
				projection, values := migrationCatalogue(t), map[string]string{}
				for name, value := range complete {
					if name != missing.Name {
						values[name] = value
					}
				}
				if keyMissing {
					kept := projection.Catalogue[:0]
					for _, key := range projection.Catalogue {
						if key.Name != missing.Name {
							kept = append(kept, key)
						}
					}
					projection.Catalogue = kept
				}
				for name := range values {
					projection.Fields = append(projection.Fields, crypto.ExistingProjectField{Name: name})
				}
				got, held := addsConfiguration(projection, version), len(values)
				added, err := planConfigurationMigrations(projection, values, version)
				if err != nil {
					continue // refused late for another reason, which the early check leaves alone
				}
				if want := len(added) > 0 || len(values) > held; got != want {
					t.Errorf("version %d without %q (key missing %t): %t, the plan says %t", version, missing.Name, keyMissing, got, want)
				}
			}
		}
	}
}

// Which configurations count as unconverged, by the Apply jobs, the commit
// events and the generations that migration hops produced. A generation above
// the last commit that no hop produced is a host recovery. The scenarios are
// three tests, because the race planner spreads only whole tests over shards.
func TestConfigurationUnconvergedByCommittedJobs(t *testing.T) {
	testConfigurationUnconverged(t, map[string]convergeCase{
		"no job":                  {generation: 1},
		"no job, two hops":        {generation: 3, hops: []int{2, 3}},
		"applied":                 {generation: 2, jobs: []convergeJob{committedJob(2, currentSnapshot, "applied", "")}},
		"applied, then two hops":  {generation: 4, hops: []int{3, 4}, jobs: []convergeJob{committedJob(2, aheadSnapshot, "applied", "")}},
		"partial":                 {generation: 2, jobs: []convergeJob{committedJob(2, currentSnapshot, "partial", "")}, want: true},
		"applying":                {generation: 2, jobs: []convergeJob{committedJob(2, currentSnapshot, "applying", "")}, want: true},
		"partial, then two hops":  {generation: 4, hops: []int{3, 4}, jobs: []convergeJob{committedJob(2, aheadSnapshot, "partial", "")}, want: true},
		"restored":                {generation: 2, jobs: []convergeJob{committedJob(2, currentSnapshot, "aborted", "restored")}, want: true},
		"restored, then two hops": {generation: 4, hops: []int{3, 4}, jobs: []convergeJob{committedJob(2, aheadSnapshot, "aborted", "restored")}, want: true},
	})
}

func TestConfigurationUnconvergedByPreparedJobsAndPrunedEvents(t *testing.T) {
	testConfigurationUnconverged(t, map[string]convergeCase{
		"preparation failed":                  {generation: 1, jobs: []convergeJob{preparedJob(2, aheadSnapshot, "aborted", "preparation_failed")}},
		"preparing, never committed":          {generation: 1, jobs: []convergeJob{preparedJob(2, aheadSnapshot, "preparing", "")}},
		"preparing, then two hops":            {generation: 3, hops: []int{2, 3}, jobs: []convergeJob{preparedJob(2, aheadSnapshot, "preparing", "")}},
		"applied, restored prepare, two hops": {generation: 4, hops: []int{3, 4}, jobs: []convergeJob{committedJob(2, aheadSnapshot, "applied", ""), preparedJob(3, aheadSnapshot, "aborted", "restored")}},
		// A repair that was only prepared holds the generation and snapshot that
		// a later host recovery made current.
		"prepared only":                           {generation: 2, jobs: []convergeJob{preparedJob(2, currentSnapshot, "aborted", "restored")}},
		"prepare restored, then recovered":        {generation: 3, jobs: []convergeJob{supersededJob, preparedJob(3, currentSnapshot, "aborted", "restored")}},
		"prepare restored, recovered, then a hop": {generation: 4, hops: []int{4}, jobs: []convergeJob{supersededJob, preparedJob(3, currentSnapshot, "aborted", "restored")}},
		"commit event pruned":                     {generation: 2, jobs: []convergeJob{preparedJob(2, currentSnapshot, "partial", "")}, want: true},
		"superseded, commit events pruned":        {generation: 3, hops: []int{3}, jobs: []convergeJob{preparedJob(2, aheadSnapshot, "superseded", "superseded")}, want: true},
		"aborted, commit event pruned":            {generation: 2, jobs: []convergeJob{preparedJob(2, aheadSnapshot, "aborted", "restored")}},
		"hop event pruned":                        {generation: 4, hops: []int{4}, jobs: []convergeJob{committedJob(2, aheadSnapshot, "partial", "")}},
	})
}

func TestConfigurationUnconvergedAfterSupersededJobs(t *testing.T) {
	testConfigurationUnconverged(t, map[string]convergeCase{
		"superseded under repair":            {generation: 3, jobs: []convergeJob{supersededJob, committedJob(3, currentSnapshot, "partial", "")}, want: true},
		"superseded, prepare restored, hops": {generation: 4, hops: []int{3, 4}, jobs: []convergeJob{supersededJob, preparedJob(3, aheadSnapshot, "aborted", "restored")}, want: true},
		"superseded, then recovered":         {generation: 3, jobs: []convergeJob{supersededJob, preparedJob(3, aheadSnapshot, "aborted", "recovered")}},
		"superseded, recovered, then a hop":  {generation: 4, hops: []int{4}, jobs: []convergeJob{supersededJob, preparedJob(3, aheadSnapshot, "aborted", "recovered")}},
		"superseded, failed, then recovered": {generation: 3, jobs: []convergeJob{supersededJob, preparedJob(3, aheadSnapshot, "aborted", "preparation_failed")}},
		"partial recovered":                  {generation: 3, jobs: []convergeJob{committedJob(2, aheadSnapshot, "aborted", "recovered")}},
		"recovered without an open job":      {generation: 3, jobs: []convergeJob{supersededJob}},
		"recovered, then two hops":           {generation: 5, hops: []int{4, 5}, jobs: []convergeJob{supersededJob}},
	})
}

type convergeJob struct {
	generation             int
	snapshot, status, code string
	committed              bool
}

type convergeCase struct {
	generation int
	hops       []int
	jobs       []convergeJob
	want       bool
}

// Jobs need an existing snapshot, so aheadSnapshot stands for any other target.
const currentSnapshot, aheadSnapshot = "snapshot", "ahead"

var supersededJob = committedJob(2, aheadSnapshot, "superseded", "superseded")

func committedJob(generation int, snapshot, status, code string) convergeJob {
	return convergeJob{generation, snapshot, status, code, true}
}

func preparedJob(generation int, snapshot, status, code string) convergeJob {
	return convergeJob{generation, snapshot, status, code, false}
}

func testConfigurationUnconverged(t *testing.T, cases map[string]convergeCase) {
	t.Helper()
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			both(t, func(t *testing.T, cfg Config) {
				if err := WithLock(t.Context(), cfg, func(s *Session) error {
					ctx := t.Context()
					state, root, _ := seedConfigurationMigration(t, s, "old-tls-profile-catalogue")
					exec := func(query string, args ...any) {
						t.Helper()
						if _, err := s.conn.ExecContext(ctx, query, args...); err != nil {
							t.Fatal(err)
						}
					}
					exec(publishAhead)
					exec("UPDATE self_config_binding SET generation=$1", tt.generation)
					for i, j := range tt.jobs {
						id := fmt.Sprintf("job%d", i)
						row := strings.NewReplacer("'job','job'", "'"+id+"','"+id+"'",
							"'snapshot',1,1,1,2", fmt.Sprintf("'snapshot',1,1,%d,%d", j.generation-1, j.generation),
							"'preparing'", "'"+j.status+"'").Replace(unfinishedApply)
						exec(row)
						exec("UPDATE self_config_jobs SET error_code=$1,snapshot_id=$2 WHERE id=$3", j.code, j.snapshot, id)
						if j.committed {
							exec(targetCommitted, "commit-"+id, fmt.Sprintf(`{"generation":%d,"job_id":"%s"}`, j.generation, id))
						}
					}
					for _, generation := range tt.hops {
						exec("INSERT INTO audit_instance_events(id,type,schema_version,occurred_at,occurred_asserted,recorded_at,actor_class,outcome,origin,payload) VALUES($1,'self_config.migrated',1,'2026-09-20T00:00:00Z',FALSE,'2026-09-20T00:00:00Z','system','success','system',$2)",
							fmt.Sprintf("hop%d", generation), fmt.Sprintf(`{"generation":%d}`, generation))
					}
					keys, err := s.CandidateKeys(ctx, state)
					if err != nil {
						return err
					}
					defer clear(root)
					projection, err := keys.Configuration(ctx)
					if err != nil {
						return err
					}
					binding, err := s.configurationBinding(ctx, state, projection)
					if err != nil {
						return err
					}
					if binding.unconverged != tt.want {
						t.Errorf("unconverged = %v, want %v", binding.unconverged, tt.want)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}
