-- Revisions, drafts and publishing (#51). Tenant-scoped statements: the
-- reserved chain_* parameters are bound by the store's binding layer from
-- proof fields only - never from caller arguments; the SQL predicate analyzer
-- enforces the conjunct shape.
--
-- `environment_id` is an ordinary column on all four tables (see the
-- migration), and every environment-addressed statement below binds it from
-- the proof's resolved chain - spelled `chain_env_id`, the same reserved name
-- values.sql uses. The project-scoped statements are the ones that must span
-- environments: publish reads the publisher's whole working state across the
-- project before it knows which environments it touches, the matrix signals
-- are a project-wide question, and a key delete cascades across every
-- environment at once.

-- name: InsertPendingChange :exec
INSERT INTO pending_changes (
    id, org_id, project_id, environment_id, key_id, owner_id,
    operation, ciphertext, staged_from_revision, staged_from_entry, created_at, source, secret, material_secret
) VALUES (
    sqlc.arg(id), sqlc.arg(chain_org_id), sqlc.arg(chain_project_id),
    sqlc.arg(chain_env_id), sqlc.arg(key_id), sqlc.arg(owner_id),
    sqlc.arg(operation), sqlc.narg(ciphertext), sqlc.arg(staged_from_revision),
    sqlc.arg(staged_from_entry), sqlc.arg(created_at), sqlc.arg(source), sqlc.arg(secret), sqlc.arg(material_secret)
);

-- DeletePendingChangeForCell collects the superseded version. Editing a cell
-- mints a new version id rather than mutating the old row, and the old row is
-- removed in the same transaction: only the latest version per (owner, key,
-- environment) is publishable, so keeping the predecessor would store draft
-- material nothing may ever publish.
-- name: DeletePendingChangeForCell :execrows
DELETE FROM pending_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND key_id = sqlc.arg(key_id)
  AND owner_id = sqlc.arg(owner_id);

-- name: DeletePendingChangesByID :execrows
DELETE FROM pending_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND id = ANY(sqlc.arg(ids)::text[]);

-- name: DeletePendingChangesForEnvironment :execrows
DELETE FROM pending_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id);

-- DeletePendingChangesForKey is the key-delete cascade: deleting a key
-- invalidates every pending change referencing it, so a publish naming one of
-- those versions is refused loudly instead of resurrecting a key the schema no
-- longer declares.
-- name: DeletePendingChangesForKey :execrows
DELETE FROM pending_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND key_id = sqlc.arg(key_id);

-- ListPendingChangesForOwner is the publish path's read: a publish carries
-- ONLY the publisher's own pending changes, so the query that returns draft
-- material is keyed on the owner and there is no statement that hands one
-- principal another's ciphertext.
-- name: ListPendingChangesForOwner :many
SELECT id, org_id, project_id, environment_id, key_id, owner_id,
       operation, ciphertext, staged_from_revision, staged_from_entry, created_at, source, secret, material_secret
FROM pending_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND owner_id = sqlc.arg(owner_id)
ORDER BY environment_id, key_id;

-- ListPendingChangesForOwnerInEnvironment is the preview read. Owner and
-- environment are both predicates in SQL, so the preview cannot hand one
-- principal another's ciphertext or material from another environment.
-- name: ListPendingChangesForOwnerInEnvironment :many
SELECT id, org_id, project_id, environment_id, key_id, owner_id,
       operation, ciphertext, staged_from_revision, staged_from_entry, created_at, source, secret, material_secret
FROM pending_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND owner_id = sqlc.arg(owner_id)
ORDER BY key_id;

-- ListPendingMarkers is the matrix signal's read and the group-closure
-- collision check's read. It returns NO ciphertext: what another principal's
-- draft may disclose is write-presence and nothing else, and the cheapest way
-- to hold that rule is a statement that cannot carry the material.
-- ListPendingChangesForOwnerInEnvironmentPage is the MCP-bounded keyset read
-- (#629). (env, key, owner) is UNIQUE, so key_id is a stable single-column
-- cursor for one owner's drafts in one environment. No JOIN: the caller resolves
-- the page's key names and classifications with ListKeysByID, under the same proof.
-- name: ListPendingChangesForOwnerInEnvironmentPage :many
SELECT id, org_id, project_id, environment_id, key_id, owner_id,
       operation, ciphertext, staged_from_revision, staged_from_entry, created_at, source, secret, material_secret
FROM pending_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND owner_id = sqlc.arg(owner_id)
  AND key_id > sqlc.arg(after_key_id)
ORDER BY key_id LIMIT sqlc.arg(page_limit);

-- name: ListPendingMarkers :many
SELECT id, environment_id, key_id, owner_id, operation
FROM pending_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
ORDER BY environment_id, key_id, owner_id;

-- name: InsertSnapshot :exec
INSERT INTO snapshots (
    id, org_id, project_id, environment_id, revision,
    schema_revision, published_by, published_at, parameter_contract, payload_bytes
) VALUES (
    sqlc.arg(id), sqlc.arg(chain_org_id), sqlc.arg(chain_project_id),
    sqlc.arg(chain_env_id), sqlc.arg(revision), sqlc.arg(schema_revision),
    sqlc.arg(published_by), sqlc.arg(published_at), sqlc.arg(parameter_contract), sqlc.arg(payload_bytes)
);

-- GetLatestSnapshot is the delivery-shaped read: a workload fetch defaults to
-- the latest published snapshot for its (project, environment).
-- name: GetLatestSnapshot :one
SELECT id, org_id, project_id, environment_id, revision, schema_revision,
       published_by, published_at, payload_present, collected_at, collected_policy, parameter_contract, payload_bytes
FROM snapshots
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id)
ORDER BY revision DESC
LIMIT 1;

-- name: GetSnapshotByRevision :one
SELECT id, org_id, project_id, environment_id, revision, schema_revision,
       published_by, published_at, payload_present, collected_at, collected_policy, parameter_contract, payload_bytes
FROM snapshots
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND revision = sqlc.arg(revision);

-- ProjectSnapshotRevisions returns the latest published revision per
-- environment across the project, the definitions plan/apply pin (#70). The
-- aggregate transfers one row per environment rather than the lifetime history;
-- the analyzer proves the chain predicate through GROUP BY, which only groups
-- rows the chain conjuncts already confined.
-- name: ProjectSnapshotRevisions :many
SELECT environment_id, MAX(revision)::bigint AS revision FROM snapshots
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
GROUP BY environment_id;

-- ListSnapshots is the environment's whole revision header set, newest first:
-- the pin retention-consequence read, which ranks one snapshot against every
-- sibling. Header projection only; the parameter contract has its own read.
-- name: ListSnapshots :many
SELECT id, org_id, project_id, environment_id, revision, schema_revision,
       published_by, published_at, payload_present, collected_at, collected_policy
FROM snapshots
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id)
ORDER BY revision DESC;

-- ListSnapshotsPage is the bounded keyset read behind revision history (#629).
-- revision is UNIQUE and monotonic per environment, so it is a stable
-- single-column cursor in descending order: the statement fetches strictly
-- below the last returned revision and never materializes the whole history to
-- slice a limit afterwards. It is a metadata projection: the parameter
-- contract is payload and has its own point read.
-- name: ListSnapshotsPage :many
SELECT id, org_id, project_id, environment_id, revision, schema_revision,
       published_by, published_at, payload_present, collected_at, collected_policy
FROM snapshots
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id)
  AND revision < sqlc.arg(before_revision)
ORDER BY revision DESC LIMIT sqlc.arg(page_limit);

-- name: DeleteSnapshotsForEnvironment :execrows
DELETE FROM snapshots
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id);

-- name: InsertSnapshotEntry :batchexec
INSERT INTO snapshot_entries (
    id, org_id, project_id, environment_id, snapshot_id,
    key_id, key_name, classification, ciphertext, value_entry_id
) VALUES (
    sqlc.arg(id), sqlc.arg(chain_org_id), sqlc.arg(chain_project_id),
    sqlc.arg(chain_env_id), sqlc.arg(snapshot_id), sqlc.arg(key_id),
    sqlc.arg(key_name), sqlc.arg(classification), sqlc.arg(ciphertext),
    sqlc.arg(value_entry_id)
);

-- name: ListSnapshotEntries :many
SELECT id, org_id, project_id, environment_id, snapshot_id,
       key_id, key_name, classification, ciphertext, value_entry_id
FROM snapshot_entries
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND snapshot_id = sqlc.arg(snapshot_id)
ORDER BY key_name;

-- RecordSecretValueOccurrence is idempotent on the value-entry primary key:
-- a publish records each secret occurrence it materializes without first
-- enumerating the environment's lifetime occurrence history.
-- name: RecordSecretValueOccurrence :batchexec
INSERT INTO secret_value_occurrences (
    value_entry_id, org_id, project_id, environment_id
) VALUES (
    sqlc.arg(value_entry_id), sqlc.arg(chain_org_id),
    sqlc.arg(chain_project_id), sqlc.arg(chain_env_id)
) ON CONFLICT (value_entry_id) DO NOTHING;

-- ListSecretValueOccurrenceIDsIn reads only the requested candidates in the
-- proof's environment, never the lifetime sensitivity history.
-- name: ListSecretValueOccurrenceIDsIn :many
SELECT value_entry_id FROM secret_value_occurrences
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND value_entry_id = ANY(sqlc.arg(value_entry_ids)::text[]);

-- name: DeleteSecretValueOccurrencesForEnvironment :execrows
DELETE FROM secret_value_occurrences
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id);

-- snapshot_entries has no index that starts with the chain, so the entries are
-- found through their snapshots. It is the largest table an instance holds, and
-- on SQLite the scan would keep the only writer waiting.
-- LockSnapshotsForEnvironment precedes the environment delete's first entry.
-- The retention sweep locks a snapshot and then its entries, in revision
-- order; the opposite order deadlocks the two. SQLite has one writer.
-- name: LockSnapshotsForEnvironment :exec
SELECT id FROM snapshots
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id)
ORDER BY revision
FOR UPDATE;

-- name: DeleteSnapshotEntriesForEnvironment :execrows
DELETE FROM snapshot_entries
WHERE snapshot_entries.org_id = sqlc.arg(chain_org_id) AND snapshot_entries.project_id = sqlc.arg(chain_project_id)
  AND snapshot_entries.environment_id = sqlc.arg(chain_env_id)
  AND snapshot_entries.snapshot_id IN (
      SELECT s.id FROM snapshots s
      WHERE s.org_id = sqlc.arg(chain_org_id) AND s.project_id = sqlc.arg(chain_project_id)
        AND s.environment_id = sqlc.arg(chain_env_id)
  );

-- name: InsertRevisionKeyChange :batchexec
INSERT INTO revision_key_changes (
    org_id, project_id, environment_id, revision, key_id, key_name, change
) VALUES (
    sqlc.arg(chain_org_id), sqlc.arg(chain_project_id), sqlc.arg(chain_env_id),
    sqlc.arg(revision), sqlc.arg(key_id), sqlc.arg(key_name), sqlc.arg(change)
);

-- name: ListRevisionKeyChanges :many
SELECT org_id, project_id, environment_id, revision, key_id, key_name, change
FROM revision_key_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND revision = sqlc.arg(revision)
ORDER BY key_name;

-- ListRevisionKeyChangesInRange is the history page's lineage read: every
-- change row of the revisions in [min_revision, max_revision], newest revision
-- first, so one statement serves a whole page instead of one per revision.
-- name: ListRevisionKeyChangesInRange :many
SELECT org_id, project_id, environment_id, revision, key_id, key_name, change
FROM revision_key_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id)
  AND revision >= sqlc.arg(min_revision) AND revision <= sqlc.arg(max_revision)
ORDER BY revision DESC, key_name;

-- name: GetRevisionPinForWorkload :one
SELECT id, org_id, project_id, environment_id, workload_principal_id,
       snapshot_id, revision, authority_principal_id, expires_at, created_at,
       authorized_at, history_authorized, schema_override
FROM revision_pins
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id)
  AND workload_principal_id = sqlc.arg(workload_principal_id);

-- name: ListRevisionPins :many
SELECT id, org_id, project_id, environment_id, workload_principal_id,
       snapshot_id, revision, authority_principal_id, expires_at, created_at,
       authorized_at, history_authorized, schema_override
FROM revision_pins
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id)
ORDER BY workload_principal_id;

-- name: CountRevisionPinsForProject :one
SELECT COUNT(*) FROM revision_pins
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id);

-- name: InsertRevisionPin :exec
INSERT INTO revision_pins (
    id, org_id, project_id, environment_id, workload_principal_id,
    snapshot_id, revision, authority_principal_id, expires_at, created_at,
    authorized_at, history_authorized, schema_override
) VALUES (
    sqlc.arg(id), sqlc.arg(chain_org_id), sqlc.arg(chain_project_id),
    sqlc.arg(chain_env_id), sqlc.arg(workload_principal_id), sqlc.arg(snapshot_id),
    sqlc.arg(revision), sqlc.arg(authority_principal_id), sqlc.arg(expires_at),
    sqlc.arg(created_at), sqlc.arg(authorized_at), sqlc.arg(history_authorized),
    sqlc.arg(schema_override)
);

-- name: DeleteRevisionPin :execrows
DELETE FROM revision_pins
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id)
  AND workload_principal_id = sqlc.arg(workload_principal_id);

-- name: DeleteRevisionPinsForEnvironment :execrows
DELETE FROM revision_pins
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id);

-- name: DeleteRevisionKeyChangesForEnvironment :execrows
DELETE FROM revision_key_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id);

-- name: CountPendingChangesForProject :one
SELECT COUNT(*) FROM pending_changes
WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id);

-- name: CountPendingChangeForCell :one
SELECT COUNT(*) FROM pending_changes
WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id) AND environment_id = sqlc.arg(environment_id) AND key_id = sqlc.arg(key_id) AND owner_id = sqlc.arg(owner_id);
-- Reencrypt walk (#75/#187): page and re-seal project_field ciphertext in place.
-- name: ListSnapshotEntriesForReencrypt :many
SELECT id, environment_id, snapshot_id, key_id, ciphertext FROM snapshot_entries
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND id > sqlc.arg(cursor) ORDER BY id LIMIT sqlc.arg(page_limit);

-- name: ReencryptSnapshotEntry :execrows
UPDATE snapshot_entries SET ciphertext = sqlc.arg(new_ciphertext)
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND id = sqlc.arg(id) AND ciphertext = sqlc.arg(old_ciphertext);

-- pending_changes ciphertext is NULL for an `unset` draft; skip those rows.
-- name: ListPendingForReencrypt :many
SELECT id, environment_id, key_id, ciphertext FROM pending_changes
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND id > sqlc.arg(cursor)
ORDER BY id LIMIT sqlc.arg(page_limit);

-- name: ReencryptPendingChange :execrows
UPDATE pending_changes SET ciphertext = sqlc.arg(new_ciphertext)
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND id = sqlc.arg(id) AND ciphertext = sqlc.arg(old_ciphertext);

-- ProjectSnapshotBytes is the stored payload of a project's snapshots across
-- every environment and revision, from the project's one accounting row. Paired
-- with ProjectValueBytes, it is the other half of the per-project storage
-- high-water accounting (ops-spec section 8 / section 141). It adds nothing to
-- the row and reads what the row held: a SELECT would lock an index page that
-- other orgs' publishes write under SERIALIZABLE. A missing row is an error.
-- name: ProjectSnapshotBytes :one
SELECT (add_project_storage(sqlc.arg(chain_org_id), sqlc.arg(chain_project_id), 0, 0)).snapshot_bytes::bigint AS bytes;

-- SumSnapshotPayloadByProject groups the published snapshot-entry ciphertext
-- bytes by owning project across the whole instance -- the operator storage
-- surface (doctor warn, metric). Cross-tenant by definition, so it is annotated
-- instance-scoped and content-pinned.
-- hikyo:instance-scoped
-- name: SumSnapshotPayloadByProject :many
-- Project sizes only, never whole encrypted payloads in a sorter.
WITH payload_sizes AS (
    SELECT org_id, project_id, OCTET_LENGTH(ciphertext) AS bytes FROM snapshot_entries
    UNION ALL
    SELECT org_id, project_id, OCTET_LENGTH(parameter_contract) AS bytes FROM snapshots
    WHERE parameter_contract <> '{}'
)
SELECT org_id, project_id, COALESCE(SUM(bytes), 0)::bigint AS bytes
FROM payload_sizes GROUP BY org_id, project_id;

-- name: GetSnapshotParameterContract :one
SELECT parameter_contract FROM snapshots
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND id = sqlc.arg(snapshot_id);
