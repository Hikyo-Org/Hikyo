package upgrade

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/google/uuid"
)

// configurationBinding is the managed configuration row and what an upgrade
// must know about it. What the early check uses is read in one statement, so
// that a server which still runs cannot change one half between two reads;
// unconverged is read after it and counts only under migration exclusion.
type configurationBinding struct {
	version, generation, revision, latest, jobs     int64
	snapshot, previous, latestSnapshot, environment string
	suspended                                       bool
	// unconverged is a configuration whose last committed Apply never completed,
	// with nothing since but migration hops. It needs positive proof of both. A
	// commit is proven by the audit event only it writes, or by a job status only
	// a committed job reaches; each later generation by its hop event. Without
	// them the desired snapshot counts as the last target. An aborted job may
	// never have committed, so one whose event audit retention removed falls
	// back to that on purpose.
	unconverged bool
	// restored is a row on another recovery incarnation: a restore or an operator
	// key rotation, nothing else changes it. Both invalidate the pending operation,
	// so the next one needs fresh evidence. Resuming or continuing that operation
	// reuses the evidence it recorded when it began. No server has started on this
	// incarnation, so nobody could Apply yet and it must not be required (#1791).
	// The first server that starts suspends the row and ends an open Apply.
	restored bool
}

func (s *Session) configurationBinding(ctx context.Context, expected State, projection *CandidateConfiguration) (configurationBinding, error) {
	var b configurationBinding
	incarnation, err := expected.RecoveryIncarnation.MarshalText()
	if err != nil {
		return b, err
	}
	err = s.conn.QueryRowContext(ctx, `SELECT b.migration_version,b.generation,b.desired_revision,b.desired_snapshot_id,b.previous_snapshot_id,b.environment_id,b.incarnation<>$1,b.suspended,l.revision,l.id,
 (SELECT count(*) FROM self_config_jobs WHERE status IN ('preparing','applying','partial'))
 FROM self_config_binding b JOIN snapshots l ON l.org_id=b.org_id AND l.project_id=b.project_id AND l.environment_id=b.environment_id
 WHERE b.id=1 AND b.owner_instance_id=$2 AND b.org_id=$3 AND b.project_id=$4 ORDER BY l.revision DESC LIMIT 1`, string(incarnation), expected.InstanceID, projection.OrgID, projection.ProjectID).Scan(
		&b.version, &b.generation, &b.revision, &b.snapshot, &b.previous, &b.environment, &b.restored, &b.suspended, &b.latest, &b.latestSnapshot, &b.jobs)
	if err != nil {
		return b, err
	}
	var job string
	var committed int64
	hops := map[int64]bool{}
	events, err := s.conn.QueryContext(ctx, `SELECT type,payload FROM audit_instance_events WHERE type='self_config.migrated'
 UNION ALL SELECT type,payload FROM audit_tenant_events WHERE org_id=$1 AND type='self_config.target_committed' AND outcome='success'`, projection.OrgID)
	if err != nil {
		return b, err
	}
	defer func() { _ = events.Close() }()
	for events.Next() {
		var kind string
		var raw []byte
		var payload struct {
			Generation int64  `json:"generation"`
			Job        string `json:"job_id"`
		}
		if err := events.Scan(&kind, &raw); err != nil {
			return b, err
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return b, err
		}
		if kind == "self_config.migrated" {
			hops[payload.Generation] = true
		} else if payload.Generation <= b.generation && payload.Generation > committed {
			committed, job = payload.Generation, payload.Job
		}
	}
	if err := events.Err(); err != nil {
		return b, err
	}
	// Audit retention can remove the event. These statuses follow only a commit.
	var proven string
	var at int64
	err = s.conn.QueryRowContext(ctx, "SELECT id,generation FROM self_config_jobs WHERE status IN ('applying','partial','applied','superseded') AND generation<=$1 ORDER BY generation DESC LIMIT 1", b.generation).Scan(&proven, &at)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return b, err
	}
	if at > committed {
		committed, job = at, proven
	}
	if committed == 0 {
		return b, nil
	}
	for generation := committed + 1; generation <= b.generation; generation++ {
		if !hops[generation] {
			return b, nil
		}
	}
	err = s.conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM self_config_jobs WHERE id=$1 AND generation=$2 AND status<>'applied')", job, committed).Scan(&b.unconverged)
	return b, err
}

// checkSuspended refuses a configuration whose own server suspended it: that
// server ran, so its Apply was possible.
// advice is the way out, which depends on whether the upgrade already wrote.
func (b configurationBinding) checkSuspended(advice string) error {
	if b.suspended && !b.restored {
		return errors.New("managed configuration is still suspended after an earlier restore or operator key rotation, and an upgrade needs its Apply first; " + advice)
	}
	return nil
}

// checkApplied matters only when the upgrade publishes a new revision. A pending
// published configuration must never be implicitly activated or replaced by a
// revision cloned from the older desired configuration. For a restored one
// MigrateConfiguration keeps the pending revision in the history, and nothing
// opens before an Apply.
func (b configurationBinding) checkApplied() error {
	if b.restored {
		return nil
	}
	if b.latest != b.revision {
		return errors.New("managed configuration has a published revision awaiting Apply; on the source release, apply it, or publish and apply a revision that undoes it, before upgrading")
	}
	if b.jobs != 0 {
		return errors.New("managed configuration Apply is unfinished; complete it on the source release before upgrading")
	}
	return nil
}

// addsConfiguration reports whether MigrateConfiguration will publish a new
// revision: exactly when planConfigurationMigrations adds a key or a value. It
// needs only names, so a caller without the root key can ask.
func addsConfiguration(projection *CandidateConfiguration, version int64) bool {
	keys, values := make(map[string]bool), make(map[string]bool)
	for _, key := range projection.Catalogue {
		keys[key.Name] = true
	}
	for _, field := range projection.Fields {
		values[field.Name] = true
	}
	for _, migration := range runtimeconfig.Migrations() {
		if migration.Version > version && (!keys[migration.Name] || !migration.Optional && !values[migration.Name]) {
			return true
		}
	}
	return false
}

// CheckConfigurationApplied refuses, before a new upgrade writes anything, what
// MigrateConfiguration would refuse after the schema migration, when only a
// restore helps. It reads only, and answers only for a healthy source: a
// restored, frozen or already started one is left to MigrateConfiguration.
func (s *Session) CheckConfigurationApplied(ctx context.Context, current State) error {
	if current.Pending == nil || current.Pending.Phase != Healthy {
		return nil
	}
	// The oldest releases with an upgrade ledger do not record a migration version.
	columns := "SELECT count(*) FROM pragma_table_info('self_config_binding') WHERE name='migration_version'"
	if s.engine == releaseidentity.Postgres {
		columns = "SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='self_config_binding' AND column_name='migration_version'"
	}
	var versioned int
	if err := s.conn.QueryRowContext(ctx, columns).Scan(&versioned); err != nil || versioned == 0 {
		return err
	}
	keys, err := s.HealthyKeys(ctx, current)
	if err != nil {
		return err
	}
	projection, err := keys.Configuration(ctx)
	if err != nil || projection == nil {
		return err
	}
	binding, err := s.configurationBinding(ctx, current, projection)
	if err != nil {
		return err
	}
	if err := binding.checkSuspended("start the source release, Apply, then upgrade again"); err != nil {
		return err
	}
	if !addsConfiguration(projection, binding.version) {
		return nil
	}
	return binding.checkApplied()
}

// CheckConfigurationApplied asks the same for a manual upgrade export. Data
// recovery holds this admission too and must never be refused, so the export
// asks for itself.
func (a PreparationAdmission) CheckConfigurationApplied(ctx context.Context) error {
	if !a.Valid() {
		return ErrConflict
	}
	if a.state.source.Ledger == nil {
		return nil // a legacy source predates managed configuration
	}
	return a.state.session.CheckConfigurationApplied(ctx, *a.state.source.Ledger)
}

// MigrateConfiguration is the only managed-data writer admitted before runtime.
// It is restricted to the exact schema-applied candidate, existing owner and
// existing project keys. Source snapshots are immutable; all writes, the binding
// CAS, migration version and audit event commit together under migration exclusion.
func (s *Session) MigrateConfiguration(ctx context.Context, expected State, root []byte, check func(context.Context, *CandidateConfiguration, map[string]string) error) error {
	defer crypto.Zero(root)
	if check == nil {
		return nil
	}
	keys, err := s.CandidateKeys(ctx, expected)
	if err != nil {
		return err
	}
	return s.transaction(ctx, func() error {
		if err := keys.check(ctx); err != nil {
			return err
		}
		projection, err := keys.Configuration(ctx)
		if err != nil || projection == nil {
			return err
		}
		binding, err := s.configurationBinding(ctx, expected, projection)
		if err != nil {
			return err
		}
		// Leave incarnation and suspended untouched: the server fences the stale row
		// (FenceRestored) and opens nothing before an Apply.
		if err := binding.checkSuspended("restore the backup from before this upgrade, start it, Apply, then upgrade again"); err != nil {
			return err
		}
		if err := s.refreshDescriptions(ctx, projection); err != nil {
			return err
		}
		version, generation, snapshot, environment := binding.version, binding.generation, binding.snapshot, binding.environment
		if version == runtimeconfig.MigrationVersion {
			return nil
		}
		values, err := crypto.OpenExistingProjectFields(ctx, keys, bytes.Clone(root), projection.OrgID, projection.ProjectID, projection.Fields)
		if err != nil {
			return err
		}
		defer clear(values)
		originalCount := len(values)
		additions, err := planConfigurationMigrations(projection, values, version)
		if err != nil {
			return err
		}
		// Validate the complete effective candidate before persisting even one key.
		if err := check(ctx, projection, values); err != nil {
			return err
		}
		if len(additions) == 0 && len(values) == originalCount {
			return s.configurationVersionCAS(ctx, expected, version, generation, snapshot)
		}
		if generation == math.MaxInt64 || binding.latest == math.MaxInt64 {
			return ErrConflict
		}
		if err := binding.checkApplied(); err != nil {
			return err
		}
		// Only a restored configuration gets here with a pending revision. The live
		// values are always those of the newest revision, and that becomes the applied
		// configuration again: drop what only the pending one holds. It keeps its own
		// copy, so a restore from the history can publish it again.
		pending := binding.latest != binding.revision
		if pending {
			if _, err := s.conn.ExecContext(ctx, `DELETE FROM value_entries WHERE id IN (SELECT value_entry_id FROM snapshot_entries WHERE snapshot_id=$1)
 AND id NOT IN (SELECT value_entry_id FROM snapshot_entries WHERE snapshot_id=$2)`, binding.latestSnapshot, snapshot); err != nil {
				return err
			}
		}
		at := time.Now().UTC()
		stamp := at.Format("2006-01-02T15:04:05.000000Z")
		scope := []any{projection.OrgID, projection.ProjectID, environment}
		ids := make(map[string]string)
		for _, field := range projection.Fields {
			ids[field.Name] = field.AAD.KeyID
		}
		for _, key := range projection.Catalogue {
			if ids[key.Name] != "" {
				continue
			}
			var id string
			err := s.conn.QueryRowContext(ctx, "SELECT id FROM keys WHERE org_id=$1 AND project_id=$2 AND name=$3", projection.OrgID, projection.ProjectID, key.Name).Scan(&id)
			if err == nil {
				ids[key.Name] = id
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		for _, key := range additions {
			id, err := configurationID("key")
			if err != nil {
				return err
			}
			ids[key.Name] = id
			compiled, err := schema.CompileClassified(key.Classification, key.Declaration)
			if err != nil {
				return err
			}
			declaration, err := compiled.Canonical()
			if err != nil {
				return err
			}
			_, err = s.conn.ExecContext(ctx, "INSERT INTO keys(id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,group_id,created_at) VALUES($1,$2,$3,$4,'',$5,$6,FALSE,'',$7,'none','none',NULL,$8)", id, projection.OrgID, projection.ProjectID, key.Name, string(key.Classification), key.Description, string(declaration), stamp)
			if err != nil {
				return err
			}
		}
		if len(additions) > 0 {
			result, err := s.conn.ExecContext(ctx, "UPDATE project_schema_revisions SET revision=revision+1 WHERE org_id=$1 AND project_id=$2", scope[:2]...)
			if err := configurationOneRow(result, err); err != nil {
				return err
			}
		}
		var schemaRevision int64
		if err := s.conn.QueryRowContext(ctx, "SELECT revision FROM project_schema_revisions WHERE org_id=$1 AND project_id=$2", scope[:2]...).Scan(&schemaRevision); err != nil {
			return err
		}
		nextSnapshot, err := configurationID("snp")
		if err != nil {
			return err
		}
		nextRevision := binding.latest + 1
		_, err = s.conn.ExecContext(ctx, "INSERT INTO snapshots(id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at,parameter_contract) SELECT $1,org_id,project_id,environment_id,$2,$3,'', $4,parameter_contract FROM snapshots WHERE org_id=$5 AND project_id=$6 AND environment_id=$7 AND id=$8", nextSnapshot, nextRevision, schemaRevision, stamp, projection.OrgID, projection.ProjectID, environment, snapshot)
		if err != nil {
			return err
		}
		// Ciphertext is never copied between AAD owners. Historical payloads and the
		// live value rows the new revision keeps retain their original bytes; the new
		// snapshot is sealed.
		err = crypto.WithExistingProjectSealer(ctx, keys, bytes.Clone(root), projection.OrgID, projection.ProjectID, func(sealer *crypto.ProjectSealer) error {
			for _, key := range projection.Catalogue {
				value, present := values[key.Name]
				if !present {
					continue
				}
				var valueID string
				live := true
				err := s.conn.QueryRowContext(ctx, "SELECT value_entry_id FROM snapshot_entries WHERE org_id=$1 AND project_id=$2 AND environment_id=$3 AND snapshot_id=$4 AND key_id=$5", projection.OrgID, projection.ProjectID, environment, snapshot, ids[key.Name]).Scan(&valueID)
				if errors.Is(err, sql.ErrNoRows) {
					// An existing live value is an operator choice. Never replace it to fill
					// a missing desired snapshot value.
					var liveID string
					err = s.conn.QueryRowContext(ctx, "SELECT id FROM value_entries WHERE org_id=$1 AND project_id=$2 AND environment_id=$3 AND key_id=$4", projection.OrgID, projection.ProjectID, environment, ids[key.Name]).Scan(&liveID)
					if err == nil {
						return fmt.Errorf("managed configuration %s has a newer stored value; publish and Apply it before upgrading", key.Name)
					}
					if !errors.Is(err, sql.ErrNoRows) {
						return err
					}
					live, err = false, nil
				} else if err == nil && pending {
					err = s.conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM value_entries WHERE id=$1)", valueID).Scan(&live)
				}
				if err != nil {
					return err
				}
				if !live {
					// A value identity is never used twice, not even for the same value.
					former := valueID
					valueID, err = configurationID("val")
					if err != nil {
						return err
					}
					ciphertext, err := sealer.SealValue(crypto.ValueAAD{OrgID: projection.OrgID, ProjectID: projection.ProjectID, EnvID: environment, KeyID: ids[key.Name], RowID: valueID, FieldTag: "value"}, []byte(value))
					if err != nil {
						return err
					}
					_, err = s.conn.ExecContext(ctx, "INSERT INTO value_entries(id,org_id,project_id,environment_id,key_id,ciphertext,updated_at,updated_by) VALUES($1,$2,$3,$4,$5,$6,$7,'')", valueID, projection.OrgID, projection.ProjectID, environment, ids[key.Name], ciphertext, stamp)
					if err != nil {
						return err
					}
					// Once secret, a value stays secret under its new identity.
					_, err = s.conn.ExecContext(ctx, "INSERT INTO secret_value_occurrences(value_entry_id,org_id,project_id,environment_id) SELECT $1,org_id,project_id,environment_id FROM secret_value_occurrences WHERE value_entry_id=$2", valueID, former)
					if err != nil {
						return err
					}
				}
				entryID, err := configurationID("sne")
				if err != nil {
					return err
				}
				ciphertext, err := sealer.SealField(crypto.ProjectFieldAAD{OrgID: projection.OrgID, ProjectID: projection.ProjectID, EnvironmentID: environment, SnapshotID: nextSnapshot, KeyID: ids[key.Name], OwnerTable: "snapshot_entries", OwnerRowID: entryID, FieldTag: "snapshot_value"}, []byte(value))
				if err != nil {
					return err
				}
				_, err = s.conn.ExecContext(ctx, "INSERT INTO snapshot_entries(id,org_id,project_id,environment_id,snapshot_id,key_id,key_name,classification,ciphertext,value_entry_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)", entryID, projection.OrgID, projection.ProjectID, environment, nextSnapshot, ids[key.Name], key.Name, key.Classification, ciphertext, valueID)
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		// The history compares each revision with the one before it, by value identity.
		for _, statement := range []string{
			`INSERT INTO revision_key_changes(org_id,project_id,environment_id,revision,key_id,key_name,change)
 SELECT s.org_id,s.project_id,s.environment_id,s.revision,n.key_id,n.key_name,CASE WHEN o.id IS NULL THEN 'added' ELSE 'edited' END
 FROM snapshots s JOIN snapshot_entries n ON n.snapshot_id=s.id LEFT JOIN snapshot_entries o ON o.snapshot_id=$1 AND o.key_id=n.key_id
 WHERE s.id=$2 AND (o.id IS NULL OR o.value_entry_id<>n.value_entry_id)`,
			`INSERT INTO revision_key_changes(org_id,project_id,environment_id,revision,key_id,key_name,change)
 SELECT s.org_id,s.project_id,s.environment_id,s.revision,o.key_id,o.key_name,'removed'
 FROM snapshots s JOIN snapshot_entries o ON o.snapshot_id=$1
 WHERE s.id=$2 AND NOT EXISTS (SELECT 1 FROM snapshot_entries n WHERE n.snapshot_id=s.id AND n.key_id=o.key_id)`,
		} {
			if _, err := s.conn.ExecContext(ctx, statement, binding.latestSnapshot, nextSnapshot); err != nil {
				return err
			}
		}
		_, err = s.conn.ExecContext(ctx, "UPDATE snapshots SET payload_bytes=(SELECT COALESCE(SUM(octet_length(ciphertext)),0) FROM snapshot_entries WHERE snapshot_id=$1)+CASE WHEN parameter_contract='{}' THEN 0 ELSE octet_length(parameter_contract) END WHERE id=$2", nextSnapshot, nextSnapshot)
		if err != nil {
			return err
		}
		// Previous is the last completed target, as in CommitJob.
		previous := snapshot
		if binding.unconverged {
			previous = binding.previous
		}
		result, err := s.conn.ExecContext(ctx, "UPDATE self_config_binding SET previous_snapshot_id=$1,desired_snapshot_id=$2,desired_revision=$3,generation=generation+1,migration_version=$4,updated_at=$5 WHERE id=1 AND owner_instance_id=$6 AND org_id=$7 AND project_id=$8 AND environment_id=$9 AND migration_version=$10 AND generation=$11 AND desired_snapshot_id=$12", previous, nextSnapshot, nextRevision, runtimeconfig.MigrationVersion, stamp, expected.InstanceID, projection.OrgID, projection.ProjectID, environment, version, generation, snapshot)
		if err := configurationOneRow(result, err); err != nil {
			return err
		}
		for slot, id := range map[string]string{"desired": nextSnapshot, "previous": previous} {
			if _, err := s.conn.ExecContext(ctx, "INSERT INTO self_config_retention(slot,snapshot_id) VALUES($1,$2) ON CONFLICT(slot) DO UPDATE SET snapshot_id=excluded.snapshot_id", slot, id); err != nil {
				return err
			}
		}
		eventID, err := audit.NewEventID()
		if err != nil {
			return err
		}
		event := audit.Event{ID: eventID, Type: audit.EventSelfConfigMigrated, SchemaVersion: 1, OccurredAt: at, Actor: audit.Actor{Class: audit.ActorSystem}, Outcome: audit.OutcomeSuccess, Origin: audit.OriginSystem, Payload: audit.Payload{"migration_version": runtimeconfig.MigrationVersion, "owner_instance_id": expected.InstanceID, "revision": nextRevision, "generation": generation + 1}}
		if err := audit.Validate(event, audit.TrailInstance, domain.Scope{}); err != nil {
			return err
		}
		payload, err := json.Marshal(event.Payload, jsonwire.Stable)
		if err != nil {
			return err
		}
		_, err = s.conn.ExecContext(ctx, "INSERT INTO audit_instance_events(id,type,schema_version,occurred_at,occurred_asserted,recorded_at,actor_class,outcome,origin,payload) VALUES($1,$2,1,$3,FALSE,$3,'system','success','system',$4)", event.ID, string(event.Type), stamp, string(payload))
		if err != nil {
			return err
		}
		return keys.check(ctx)
	})
}

// refreshDescriptions gives each stored setting the description of this release.
// Nobody can edit them, so a difference is always an older release's text. As
// when a key's metadata is edited, that raises the schema revision and publishes
// nothing.
func (s *Session) refreshDescriptions(ctx context.Context, projection *CandidateConfiguration) error {
	var refreshed int64
	for _, key := range runtimeconfig.Catalogue() {
		result, err := s.conn.ExecContext(ctx, "UPDATE keys SET description=$1 WHERE org_id=$2 AND project_id=$3 AND name=$4 AND description<>$1", key.Description, projection.OrgID, projection.ProjectID, key.Name)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		refreshed += n
	}
	if refreshed == 0 {
		return nil
	}
	result, err := s.conn.ExecContext(ctx, "UPDATE project_schema_revisions SET revision=revision+1 WHERE org_id=$1 AND project_id=$2", projection.OrgID, projection.ProjectID)
	return configurationOneRow(result, err)
}

func configurationOneRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}
func (s *Session) configurationVersionCAS(ctx context.Context, expected State, version, generation int64, snapshot string) error {
	result, err := s.conn.ExecContext(ctx, "UPDATE self_config_binding SET migration_version=$1 WHERE id=1 AND owner_instance_id=$2 AND migration_version=$3 AND generation=$4 AND desired_snapshot_id=$5", runtimeconfig.MigrationVersion, expected.InstanceID, version, generation, snapshot)
	return configurationOneRow(result, err)
}

func configurationID(prefix string) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	return prefix + "_" + id.String(), nil
}
