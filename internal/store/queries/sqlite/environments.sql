-- Tenant-scoped statements. The reserved chain_* parameters are bound by the
-- store's binding layer from proof fields only - never from caller
-- arguments; the SQL predicate analyzer enforces the conjunct shape.

-- name: CreateEnvironment :exec
INSERT INTO environments (id, org_id, project_id, name, note, display_order, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetEnvironment :one
SELECT id, org_id, project_id, name, note, created_at, display_order FROM environments
WHERE org_id = ? AND project_id = ? AND id = ?;

-- name: ListEnvironments :many
SELECT id, org_id, project_id, name, note, created_at, display_order FROM environments
WHERE org_id = ? AND project_id = ? ORDER BY display_order, name;

-- List's display_order/name keyset, bounded. The parenthesized OR only narrows
-- rows the chain conjuncts already confine.
-- name: ListEnvironmentsPage :many
SELECT id, org_id, project_id, name, note, created_at, display_order FROM environments
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND (display_order > sqlc.arg(after_display_order)
    OR (display_order = sqlc.arg(after_display_order) AND name > sqlc.arg(after_name)))
ORDER BY display_order, name LIMIT sqlc.arg(page_limit);

-- name: CountEnvironments :one
SELECT COUNT(*) FROM environments WHERE org_id = ? AND project_id = ?;

-- NextEnvironmentOrder is the append position: one past the highest order in
-- use, NOT the row count. Deleting an environment deliberately leaves a gap, so
-- a count would hand the next create a position another row already holds.
-- The CAST pins the column type; without it sqlc types COALESCE as untyped.
-- name: NextEnvironmentOrder :one
SELECT CAST(COALESCE(MAX(display_order) + 1, 0) AS INTEGER) FROM environments
WHERE org_id = ? AND project_id = ?;

-- name: UpdateEnvironmentNote :execrows
UPDATE environments SET note = ?
WHERE org_id = ? AND project_id = ? AND id = ?;

-- name: RenameEnvironment :execrows
UPDATE environments SET name = ?
WHERE org_id = ? AND project_id = ? AND id = ?;

-- Reorder is authorized at PROJECT depth (it rewrites the project's whole
-- ordered set), so the proof carries no environment id and `id` is an ordinary
-- caller argument. The chain conjuncts confine it: an id from another project
-- matches no row, which is the uniform nonexistent outcome the reorder service
-- turns into a refusal.
-- name: SetEnvironmentOrder :execrows
UPDATE environments SET display_order = ?
WHERE org_id = ? AND project_id = ? AND id = ?;

-- name: DeleteEnvironment :execrows
DELETE FROM environments WHERE org_id = ? AND project_id = ? AND id = ?;

-- Protected-environment flag and per-environment reauthentication window
-- (#55, permission-model ADR - The reveal guard). Both live under
-- `project-settings`; a NULL window means "inherit the instance default".

-- name: GetEnvironmentSettings :one
SELECT protected, reauth_window_seconds, protection_generation FROM environments
WHERE org_id = ? AND project_id = ? AND id = ?;

-- name: SetEnvironmentSettings :execrows
-- protection_generation counts flips of `protected`, so a caller can tell that
-- protection changed between two reads even when it is back where it started.
UPDATE environments SET protected = sqlc.arg(protected), reauth_window_seconds = sqlc.arg(reauth_window_seconds),
  protection_generation = protection_generation + (protected <> sqlc.arg(protected))
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id) AND id = sqlc.arg(chain_env_id);

-- ListEnvironmentProtection reads every environment's protected flag under a
-- PROJECT proof - the definitions plan/apply path pins the project's protected
-- set and refuses if it grew (#70, permission-model ADR section 84). GetEnvironmentSettings
-- is environment-addressed and cannot serve a project-scoped read.
-- name: ListEnvironmentProtection :many
SELECT id, protected FROM environments
WHERE org_id = ? AND project_id = ? ORDER BY id;

-- name: GetEnvironmentParameters :one
SELECT parameters_json FROM environments
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id) AND id = sqlc.arg(chain_env_id);

-- name: SetEnvironmentParameters :execrows
UPDATE environments SET parameters_json = sqlc.arg(parameters_json)
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id) AND id = sqlc.arg(chain_env_id);

-- A certificate's revocation evidence outlives its environment's configuration.
-- name: CountEnvironmentPKICertificates :one
SELECT COUNT(*) FROM pki_certificates
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id) AND environment_id = sqlc.arg(chain_env_id);
