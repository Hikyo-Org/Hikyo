-- Tenant-scoped statements. The reserved chain_* parameters are bound by the
-- store's binding layer from proof fields only - never from caller
-- arguments; the SQL predicate analyzer enforces the conjunct shape.

-- name: CreateProject :exec
INSERT INTO projects (id, org_id, name, created_at)
VALUES (sqlc.arg(id), sqlc.arg(chain_org_id), sqlc.arg(name), sqlc.arg(created_at));

-- Keep ordinary metadata reads compatible with pre-capacity recovery schemas.
-- Capacity policy is read through its separate proof-gated query below.
-- name: GetProject :one
SELECT id, org_id, name, created_at,
       retention_revision_count, retention_age_seconds, definitions_source,
       machine_reveal, machine_reveal_generation,
       identity_hue, identity_mark, identity_image_version
FROM projects
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- name: ListProjects :many
SELECT id, org_id, name, created_at,
       retention_revision_count, retention_age_seconds, definitions_source,
       machine_reveal, machine_reveal_generation,
       identity_hue, identity_mark, identity_image_version
FROM projects
WHERE org_id = sqlc.arg(chain_org_id) ORDER BY name;

-- ListAllProjects is the multi-instance directory's cross-org enumeration
-- (#71): the served listing is org/project names and counts across the whole
-- instance, so it addresses no tenant and carries no chain conjunct. It is
-- annotated instance-scoped for exactly the reason ListOrgs is - the read is
-- cross-tenant by definition, not by omission. Only (org_id, name) is
-- selected: the directory needs names and counts, and a row shape carrying
-- created_at would be foreign structure nobody asked for.
-- hikyo:instance-scoped
-- name: ListAllProjects :many
SELECT org_id, name FROM projects WHERE NOT EXISTS (SELECT 1 FROM self_config_binding b WHERE b.org_id=projects.org_id) ORDER BY org_id, name;

-- name: RenameProject :execrows
UPDATE projects SET name = sqlc.arg(name)
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- name: SetProjectRetention :execrows
UPDATE projects
SET retention_age_seconds = sqlc.narg(retention_age_seconds),
    retention_revision_count = sqlc.narg(retention_revision_count)
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- SetProjectDefinitionsSource flips a project between db- and git-managed
-- definitions (#70). It is a project-settings write, deliberately off the
-- definitions-edit path so a blocked editor cannot disable its own guard.
-- name: SetProjectDefinitionsSource :execrows
UPDATE projects SET definitions_source = sqlc.arg(definitions_source)
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- SetProjectMachineReveal flips the per-project machine-reveal opt-in (see the
-- sqlite statement).
-- name: SetProjectMachineReveal :execrows
UPDATE projects SET machine_reveal = sqlc.arg(machine_reveal), machine_reveal_generation = machine_reveal_generation + 1
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- name: DeleteProject :execrows
DELETE FROM projects WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- LockProject takes the project row for the length of the transaction, so
-- every environment-set mutation on one project serializes. It is what makes
-- the environment cap and the append position race-free: two creates at cap-1
-- would otherwise both read the same count and both insert. Postgres needs the
-- explicit row lock; sqlite serializes writes by construction (see its copy).
-- NO KEY UPDATE admits one holder like UPDATE does, but lets a foreign key check
-- on the project pass. The retention sweep makes such a check while a publish that
-- holds this lock waits for the sweep; UPDATE would deadlock the two.
--
-- It also turns sequential scans off for the rest of the transaction. PostgreSQL
-- reads a small table whole even when an index serves the query, and under
-- SERIALIZABLE that locks the table against every other org's writes, so
-- publishes in unrelated orgs aborted each other over pending_changes. Writes
-- without a project lock keep the server's setting: some scan large tables, and
-- through a poor index that takes many times longer. The exception is
-- PostgresTransaction.PreferIndexes, for the few reads of drafts, values and
-- approvals that authorization makes before the lock, or without one for a vote
-- that an access rule allows.
-- name: LockProject :one
SELECT id, set_config('enable_seqscan', 'off', true)::text AS enable_seqscan FROM projects WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id) FOR NO KEY UPDATE;

-- name: GetProjectCapacity :one
SELECT key_limit_override, key_limit_revision FROM projects
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- SetProjectCapacity advances the independent policy revision only if the
-- caller still holds the policy version it read under the project lock.
-- name: SetProjectCapacity :execrows
UPDATE projects SET key_limit_override = sqlc.narg(key_limit_override), key_limit_revision = key_limit_revision + 1
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id) AND key_limit_revision = sqlc.arg(expected_revision);

-- Chrome identity (hue, short mark, uploaded image). Get/List never select
-- the image bytes; GetProjectIdentityImage is the only reader.
-- name: SetProjectIdentity :execrows
UPDATE projects SET identity_hue = sqlc.arg(identity_hue), identity_mark = sqlc.narg(identity_mark)
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- name: SetProjectIdentityImage :execrows
UPDATE projects SET identity_image = sqlc.narg(identity_image),
    identity_image_type = sqlc.narg(identity_image_type),
    identity_image_version = sqlc.narg(identity_image_version)
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- name: GetProjectIdentityImage :one
SELECT identity_image, identity_image_type, identity_image_version FROM projects
WHERE org_id = sqlc.arg(chain_org_id) AND id = sqlc.arg(chain_project_id);

-- ListProjectIDs reads only the id column so the upgrade drill can enumerate
-- projects in a restored scratch database that predates later project columns.
-- name: ListProjectIDs :many
SELECT id FROM projects
WHERE org_id = $1 ORDER BY id;
