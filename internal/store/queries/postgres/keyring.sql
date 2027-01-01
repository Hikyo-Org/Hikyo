-- name: GetActiveMasterKeys :many
SELECT version, root_key_epoch, state, blob, created_at
FROM master_keys WHERE state = 'active' ORDER BY root_key_epoch DESC;

-- name: InsertMasterKey :exec
INSERT INTO master_keys (version, root_key_epoch, state, blob, created_at)
VALUES ($1, $2, 'active', $3, $4);

-- name: GetActiveTier3Key :one
SELECT id, purpose, org_id, project_id, version, master_key_version, state, blob, created_at
FROM tier3_keys WHERE purpose = $1 AND org_id = $2 AND project_id = $3 AND state = 'active';

-- name: GetActiveTokenKeyForReceipt :one
SELECT id, purpose, org_id, project_id, version, master_key_version, state, blob, created_at
FROM tier3_keys WHERE purpose = 'token' AND org_id = '' AND project_id = '' AND state = 'active'
FOR SHARE;

-- GetTier3Versions returns every still-openable version of one scope's key --
-- the 'active' version new writes use plus every 'retiring' version whose
-- ciphertext a reencrypt has not yet moved. 'retired' rows are excluded: a
-- version reaches that state only when zero ciphertexts reference it, so
-- loading it would unwrap key material nothing can open. Newest version first.
-- name: GetTier3Versions :many
SELECT id, purpose, org_id, project_id, version, master_key_version, state, blob, created_at
FROM tier3_keys
WHERE purpose = $1 AND org_id = $2 AND project_id = $3 AND state IN ('active', 'retiring')
ORDER BY version DESC;

-- name: InsertTier3Key :exec
INSERT INTO tier3_keys (id, purpose, org_id, project_id, version, master_key_version, state, blob, created_at)
VALUES ($1, $2, $3, $4, $5, $6, 'active', $7, $8);

-- AllOpenableTier3 returns every still-openable tier-3 key across every scope
-- (active + retiring), for `rotate-master-key` to re-wrap under a new master.
-- Retired rows are excluded: they hold zero live ciphertext, so their key
-- material is never unwrapped and re-wrapping it would be work with no reader.
-- name: AllOpenableTier3 :many
SELECT id, purpose, org_id, project_id, version, master_key_version, state, blob, created_at
FROM tier3_keys WHERE state IN ('active', 'retiring') ORDER BY purpose, org_id, project_id, version;

-- ListTier3KeysInUse is AllOpenableTier3 without the keys of projects that do not
-- exist. Only a master key rotation needs those.
-- When row-level security hides projects from this login, it cannot tell, and
-- returns every key.
-- hikyo:reason The checks at start, in drills, escrow and rollout, and the hourly sweep cover every wrapped key the instance still needs, so they read the keys of all existing projects.
-- hikyo:instance-scoped
-- name: ListTier3KeysInUse :many
SELECT i.id, i.purpose, i.org_id, i.project_id, i.version, i.master_key_version, i.state, i.blob, i.created_at
FROM tier3_keys i WHERE i.purpose IN ('instance', 'token', 'scanning') AND i.state IN ('active', 'retiring')
UNION ALL
SELECT k.id, k.purpose, k.org_id, k.project_id, k.version, k.master_key_version, k.state, k.blob, k.created_at
FROM projects p JOIN tier3_keys k ON k.org_id = p.org_id AND k.project_id = p.id
WHERE k.purpose = 'project' AND k.state IN ('active', 'retiring')
UNION ALL
SELECT h.id, h.purpose, h.org_id, h.project_id, h.version, h.master_key_version, h.state, h.blob, h.created_at
FROM tier3_keys h WHERE row_security_active('projects') AND h.purpose = 'project' AND h.state IN ('active', 'retiring')
    AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.org_id = h.org_id AND p.id = h.project_id)
ORDER BY purpose, org_id, project_id, version;

-- UpdateTier3Wrapping re-points one tier-3 key at a new master: same key
-- material, re-sealed blob, new master_key_version. Addressed by (id, version)
-- because a scope has one row per version and the id is unique.
-- name: UpdateTier3Wrapping :execrows
UPDATE tier3_keys SET blob = sqlc.arg(blob), master_key_version = sqlc.arg(master_key_version)
WHERE id = sqlc.arg(id) AND version = sqlc.arg(version);

-- CountOpenableTier3NotAtMaster is rotate-master-key's zero-reference check,
-- run INSIDE the hierarchy fence: after re-wrapping, no still-openable tier-3
-- key may reference a master other than the new version. A non-zero count means
-- a tier-3 key was created or version-appended in the window before the fence,
-- under the old master, and is not in the re-wrapped set -- the rotation must
-- refuse and be retried rather than strand that key under the retired master.
-- name: CountOpenableTier3NotAtMaster :one
SELECT COUNT(*) FROM tier3_keys
WHERE state IN ('active', 'retiring') AND master_key_version != sqlc.arg(master_key_version);

-- RetireMasterAtVersion retires the single active master as a compare-and-swap:
-- zero rows means a concurrent master rotation already moved it. Refused while
-- the root is dual-wrapped (two active masters) by the count check in the store.
-- name: RetireMasterAtVersion :execrows
UPDATE master_keys SET state = 'retired' WHERE version = sqlc.arg(version) AND state = 'active';

-- RetireMasterWrapperAtEpoch retires one wrapper of the dual-wrapped master by
-- its epoch (rotate-root-key --finalize dropping the old root's wrapper). The
-- other wrapper (same version, new epoch) stays active, so after finalize only
-- the new root boots and the old root fails with a root-mismatch.
-- name: RetireMasterWrapperAtEpoch :execrows
UPDATE master_keys SET state = 'retired'
WHERE version = sqlc.arg(version) AND root_key_epoch = sqlc.arg(root_key_epoch) AND state = 'active';

-- name: AcquireHierarchyGeneration :one
SELECT generation FROM key_generations WHERE scope = 'hierarchy' FOR UPDATE;

-- AcquireScopeGeneration takes the per-scope fence a version append or a
-- retirement runs inside. FOR UPDATE excludes concurrent scope-state changes
-- and the FOR SHARE writers hold, so a retirement's zero-reference check cannot
-- race a writer still sealing under the version it is about to retire.
-- name: AcquireScopeGeneration :one
SELECT generation FROM key_generations WHERE scope = $1 FOR UPDATE;

-- AssertActiveTier3Version is the writer fence: a ciphertext write reads the
-- state of the exact DEK version it sealed under, in its own transaction, and
-- proceeds only if that version is still 'active'. FOR SHARE locks the version
-- row so rotate-dek's demote and reencrypt's retire (which UPDATE it) block
-- until in-flight writers commit, closing the window where a write could land
-- under a version being retired. A stale sealer sealing under a now-retiring or
-- retired version reads a non-active state and is refused.
-- name: AssertActiveTier3Version :one
SELECT state FROM tier3_keys
WHERE purpose = $1 AND org_id = $2 AND project_id = $3 AND version = $4
FOR SHARE;

-- DemoteActiveTier3ToRetiring is `rotate-dek`'s first half: the outgoing active
-- version steps down to 'retiring' -- no longer written, still openable until
-- reencrypt moves its ciphertext -- so the new active can take the one-active
-- index slot. Compare-and-swap on the predecessor version: zero rows means a
-- concurrent rotation already moved the active, and the caller must refuse.
-- name: DemoteActiveTier3ToRetiring :execrows
UPDATE tier3_keys SET state = 'retiring'
WHERE purpose = sqlc.arg(purpose) AND org_id = sqlc.arg(org_id)
  AND project_id = sqlc.arg(project_id) AND state = 'active'
  AND version = sqlc.arg(version);

-- name: InsertKeyGeneration :exec
INSERT INTO key_generations (scope, generation) VALUES ($1, 1);

-- RetireTier3KeyAtVersion retires the active key for one scope as a
-- compare-and-swap: only when it is still the version the caller prepared its
-- successor against. It is an UPDATE rather than a delete: the superseded
-- row's blob is what still opens material written under it. Zero rows means a concurrent rotation won -- the caller
-- must refuse, not stack a second successor on the wrong predecessor.
-- name: RetireTier3KeyAtVersion :execrows
UPDATE tier3_keys SET state = 'retired'
WHERE purpose = sqlc.arg(purpose) AND org_id = sqlc.arg(org_id)
  AND project_id = sqlc.arg(project_id) AND state = 'active'
  AND version = sqlc.arg(version);

-- RetireRetiringTier3ForScope completes a reencrypt: once the walk has moved
-- every ciphertext in the scope onto the active version, its retiring versions
-- reference nothing and are retired. Run inside the scope fence, which the
-- writer fence's FOR SHARE blocks against, so no write lands under a version
-- between the walk finishing and this retiring it.
-- name: RetireRetiringTier3ForScope :execrows
UPDATE tier3_keys SET state = 'retired'
WHERE purpose = sqlc.arg(purpose) AND org_id = sqlc.arg(org_id)
  AND project_id = sqlc.arg(project_id) AND state = 'retiring';

-- CountProjectKeysInUse counts the project keys that a project or an environment
-- refers to.
-- hidden: row-level security keeps some projects or environments from this login,
-- so their keys would look unused.
-- hikyo:reason Break-glass host authority counts projects and the project keys they use across the instance; it returns counts only, no tenant rows and no key bytes.
-- hikyo:instance-scoped
-- name: CountProjectKeysInUse :one
SELECT
    (SELECT COUNT(*) FROM projects)::bigint AS projects,
    (SELECT COUNT(*) FROM tier3_keys k WHERE k.purpose = 'project' AND (k.org_id, k.project_id) IN
        (SELECT p.org_id, p.id FROM projects p UNION SELECT e.org_id, e.project_id FROM environments e))::bigint AS in_use,
    (row_security_active('projects') OR row_security_active('environments'))::boolean AS hidden;

-- hikyo:reason Break-glass host authority counts the project keys whose project does not exist; it returns one count, no tenant rows and no key bytes.
-- hikyo:instance-scoped
-- name: CountUnusedProjectKeys :one
SELECT COUNT(*) FROM tier3_keys k WHERE k.purpose = 'project' AND NOT EXISTS
    (SELECT 1 FROM projects p WHERE p.org_id = k.org_id AND p.id = k.project_id);

-- hikyo:reason Break-glass host authority deletes one bounded batch of project keys whose project does not exist, behind the key hierarchy fence; no key of an existing project can match.
-- hikyo:instance-scoped
-- name: DeleteUnusedProjectKeys :execrows
DELETE FROM tier3_keys WHERE id IN
    (SELECT k.id FROM tier3_keys k WHERE k.purpose = 'project' AND NOT EXISTS
        (SELECT 1 FROM projects p WHERE p.org_id = k.org_id AND p.id = k.project_id)
    LIMIT sqlc.arg(max_rows));

-- hikyo:reason Break-glass host authority deletes one bounded batch of generation rows that belong to project keys without a project, in the transaction that deletes such keys.
-- hikyo:instance-scoped
-- name: DeleteUnusedProjectKeyGenerations :execrows
DELETE FROM key_generations WHERE scope IN
    (SELECT g.scope FROM key_generations g WHERE g.scope LIKE 'tier3:project:%' AND g.scope NOT IN
        (SELECT 'tier3:project:' || p.org_id || ':' || p.id FROM projects p)
    LIMIT sqlc.arg(max_rows));
