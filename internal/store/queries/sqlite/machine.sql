-- Machine identities (#61). Service accounts and their credentials live on
-- the enumerated resolution surface for the same reason the session
-- lifecycle does: a machine credential resolves at the chokepoint that mints
-- the proof, so it cannot be read from behind one. Every query here is
-- annotated and pinned.
-- ASCII only: multibyte characters shift sqlite statement offsets.

-- hikyo:authn-resolution
-- name: InsertServiceAccount :exec
INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- The management read. It carries the full chain in its predicate even
-- though the annotation exempts it: a caller authorized for one project must
-- not be able to address another project's service account by id.
-- hikyo:authn-resolution
-- name: GetServiceAccount :one
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by, allowed_networks
FROM service_accounts
WHERE org_id = ? AND project_id = ? AND id = ?;

-- The authentication read. It resolves BY ID with no chain predicate, which
-- is the one place that is correct: the id came from the credential row the
-- presented verifier resolved to, not from a caller.
-- hikyo:authn-resolution
-- name: GetServiceAccountByID :one
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by, allowed_networks
FROM service_accounts
WHERE id = ?;

-- The OWNING project of a machine principal, read from the row that records
-- it rather than inferred from the grants it already holds. A freshly created
-- service account holds none, so an inference has nothing to say and would
-- let its FIRST grant name any project in any org.
-- hikyo:authn-resolution
-- name: GetServiceAccountByPrincipal :one
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by, allowed_networks
FROM service_accounts
WHERE principal_id = ?;

-- hikyo:authn-resolution
-- name: ListServiceAccounts :many
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by, allowed_networks
FROM service_accounts
WHERE org_id = ? AND project_id = ?
ORDER BY name, id;

-- Deleting a service account revokes every credential and every grant in one
-- transaction (#15's atomic revocation); this is the last statement of that
-- sequence, so the FK from machine_credentials is already satisfied.
-- hikyo:authn-resolution
-- name: DeleteServiceAccount :execrows
DELETE FROM service_accounts WHERE org_id = ? AND project_id = ? AND id = ?;

-- The mint. It writes BOTH credential kinds: the binding columns are NULL for
-- a bearer credential and the verifier/prefix columns are NULL for a federated
-- binding, and the table's two shape CHECKs make each pairing total, so one
-- statement cannot produce a half-shaped row of either kind. The project comes
-- from the service account itself, so no caller can name another one.
-- hikyo:authn-resolution
-- name: InsertMachineCredential :exec
INSERT INTO machine_credentials (
    id, service_account_id, kind, verifier, prefix_hint, lifetime, expires_at,
    credential_epoch, created_at, created_by, revoked_at, last_used_at,
    issuer_id, subject, audience, required_claims, reactivated_at, org_id, project_id
) VALUES (sqlc.arg(id), sqlc.arg(service_account_id), sqlc.arg(kind), sqlc.arg(verifier),
          sqlc.arg(prefix_hint), sqlc.arg(lifetime), sqlc.arg(expires_at),
          sqlc.arg(credential_epoch), sqlc.arg(created_at), sqlc.arg(created_by), NULL, NULL,
          sqlc.arg(issuer_id), sqlc.arg(subject), sqlc.arg(audience),
          sqlc.arg(required_claims), NULL,
          (SELECT a.org_id FROM service_accounts a WHERE a.id = sqlc.arg(service_account_id)),
          (SELECT a.project_id FROM service_accounts a WHERE a.id = sqlc.arg(service_account_id)));

-- Authentication's single indexed read. It returns the row unconditionally --
-- revoked, expired and epoch-superseded rows included -- because the caller
-- evaluates every predicate together after a FIXED number of reads. Filtering
-- here would make an unknown credential cost one query and a revoked one
-- two, which is a query-count oracle for which credentials exist.
-- hikyo:authn-resolution
-- name: MachineCredentialByVerifier :one
SELECT id, service_account_id, kind, verifier, prefix_hint, lifetime, expires_at,
       credential_epoch, created_at, created_by, revoked_at, last_used_at,
       issuer_id, subject, audience, required_claims, reactivated_at, last_used_ip
FROM machine_credentials
WHERE verifier = ?;

-- hikyo:authn-resolution
-- name: ListMachineCredentials :many
SELECT mc.id, mc.service_account_id, mc.kind, mc.prefix_hint, mc.lifetime, mc.expires_at,
       mc.credential_epoch, mc.created_at, mc.created_by, mc.revoked_at, mc.last_used_at,
       mc.issuer_id, mc.subject, mc.audience, mc.required_claims, mc.reactivated_at,
       mc.last_used_ip, nr.last_refused_ip, nr.last_refused_at
FROM machine_credentials mc
LEFT JOIN network_refusals nr ON nr.credential_id = mc.id
WHERE mc.service_account_id = ?
ORDER BY mc.created_at, mc.id;

-- The concurrent-credential cap's census: live means not revoked, at the
-- current epoch, and either indefinite or not yet expired.
-- hikyo:authn-resolution
-- name: CountLiveMachineCredentials :one
SELECT COUNT(*) FROM machine_credentials
WHERE service_account_id = ?
  AND revoked_at IS NULL
  AND credential_epoch = ?
  AND (lifetime = 'indefinite' OR expires_at > ?);

-- Revocation is idempotent by predicate, not by read-then-write: the
-- revoked_at IS NULL guard means two concurrent revokes cannot both report
-- having performed one.
-- The project's live-credential census in ONE query. Listing service
-- accounts otherwise costs a count per account, which makes an
-- administrative list scale with the fleet it is describing.
--
-- The IN-subquery is the analyzer's rejected shape, so this rides the
-- resolution surface's annotation like every other query here, and it
-- carries the full chain predicate anyway.
-- hikyo:authn-resolution
-- name: CountLiveMachineCredentialsInProject :many
SELECT service_account_id, COUNT(*) AS live FROM machine_credentials
WHERE service_account_id IN (
        SELECT a.id FROM service_accounts a WHERE a.org_id = ? AND a.project_id = ?
    )
  AND revoked_at IS NULL
  AND credential_epoch = ?
  AND (lifetime = 'indefinite' OR expires_at > ?)
GROUP BY service_account_id;

-- hikyo:authn-resolution
-- name: RevokeMachineCredential :execrows
UPDATE machine_credentials SET revoked_at = ?
WHERE id = ? AND service_account_id = ? AND revoked_at IS NULL;

-- hikyo:authn-resolution
-- name: RevokeAllMachineCredentials :execrows
UPDATE machine_credentials SET revoked_at = ?
WHERE service_account_id = ? AND revoked_at IS NULL;

-- last_used_at is observability, not authorization: nothing reads it to
-- decide anything, so it is the one machine-credential write that is not
-- part of a decision.
-- hikyo:authn-resolution
-- name: TouchMachineCredential :exec
UPDATE machine_credentials SET last_used_at = sqlc.arg(last_used_at), last_used_ip = sqlc.arg(last_used_ip)
WHERE id = sqlc.arg(id) AND revoked_at IS NULL
  AND (last_used_at IS NULL OR last_used_at < sqlc.arg(stale_before));

-- The clamp's enumeration: every live finite credential whose expiry is
-- beyond a proposed ceiling, listed to the actor BEFORE the change commits.
-- hikyo:authn-resolution
-- name: ListCredentialsBeyondCeiling :many
SELECT id, service_account_id, expires_at FROM machine_credentials
WHERE revoked_at IS NULL AND lifetime = 'finite' AND expires_at > ?
ORDER BY expires_at, id;

-- hikyo:authn-resolution
-- name: ListIndefiniteCredentials :many
SELECT id, service_account_id FROM machine_credentials
WHERE revoked_at IS NULL AND lifetime = 'indefinite'
ORDER BY id;

-- The clamp itself. It moves expiry DOWN to the new ceiling and never up: a
-- credential already inside the ceiling is untouched.
-- hikyo:authn-resolution
-- name: ClampCredentialExpiry :execrows
UPDATE machine_credentials SET expires_at = sqlc.arg(ceiling)
WHERE revoked_at IS NULL AND lifetime = 'finite' AND expires_at > sqlc.arg(ceiling);

-- The policy row lock. A mint reads the ceiling and the cap and then
-- inserts; a tightening reads the affected set and then clamps. Without a
-- shared lock the two interleave and a credential is written under a
-- ceiling that no longer exists. sqlite's single writer serializes;
-- postgres takes FOR UPDATE.
-- hikyo:authn-resolution
-- name: LockCredentialPolicy :one
SELECT id FROM credential_policy WHERE id = 1;

-- Withdrawing the indefinite opt-in CLAMPS, it does not merely enumerate:
-- an unbounded credential surviving a withdrawal is the control not being
-- withdrawn. The typed lifetime moves with the instant, so the pair stays
-- total and the row is an ordinary finite credential afterwards.
-- hikyo:authn-resolution
-- name: ClampIndefiniteCredentials :execrows
UPDATE machine_credentials SET lifetime = 'finite', expires_at = ?
WHERE revoked_at IS NULL AND lifetime = 'indefinite';

-- hikyo:authn-resolution
-- name: GetCredentialPolicy :one
SELECT max_finite_lifetime_seconds, allow_indefinite, max_live_credentials, updated_at, updated_by
FROM credential_policy WHERE id = 1;

-- hikyo:authn-resolution
-- name: SetCredentialPolicy :exec
UPDATE credential_policy
SET max_finite_lifetime_seconds = ?, allow_indefinite = ?, max_live_credentials = ?,
    updated_at = ?, updated_by = ?
WHERE id = 1;

-- Deleting a service account releases its grants in the same transaction.
-- The origin rows go first (the FK is RESTRICT, deliberately), then the
-- grants themselves.
-- hikyo:authn-resolution
-- name: DeleteGrantOriginsForPrincipal :execrows
DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE principal_id = ?);

-- hikyo:authn-resolution
-- name: DeleteGrantsForPrincipal :execrows
DELETE FROM grants WHERE principal_id = ?;

-- hikyo:authn-resolution
-- name: DeletePrincipal :execrows
DELETE FROM principals WHERE id = ?;

-- The deleted service account's credential rows. The revoke ran first, so
-- the trail records the transition before the rows stop existing.
-- hikyo:authn-resolution
-- name: DeleteMachineCredentials :execrows
DELETE FROM machine_credentials WHERE service_account_id = ?;

-- The universe the mint and widen reachability computations range over. A
-- service account's grants are confined to its owning project's subtree, so
-- this project's environments ARE every environment its credentials reach.
-- hikyo:authn-resolution
-- name: ListEnvironmentIDsInProject :many
SELECT id FROM environments WHERE org_id = ? AND project_id = ? ORDER BY id;

-- Born reconciled to the current restore epoch, for the reason
-- InsertPrincipal states (#76).
-- hikyo:authn-resolution
-- name: InsertMachinePrincipal :exec
INSERT INTO principals (id, kind, class, session_generation, created_at, reconciled_epoch)
VALUES (?, 'machine', ?, 1, ?, (SELECT restore_epoch FROM auth_instance_state WHERE auth_instance_state.id = 1));

-- Issuance history retains the principal even after the certificate expires.
-- hikyo:authn-resolution
-- name: CountServiceAccountPKICertificates :one
SELECT COUNT(*) FROM pki_certificates AS c
WHERE c.principal_id = sqlc.arg(principal_id)
  AND EXISTS (SELECT 1 FROM service_accounts AS sa
    WHERE sa.org_id = sqlc.arg(org_id) AND sa.project_id = sqlc.arg(project_id)
      AND sa.principal_id = sqlc.arg(principal_id));

-- Rows that can name a service account whose reference to its principal does not
-- cascade. Drafts are confined to the org: row-level security needs one.
-- hikyo:reason Account deletion resolves by principal whether any retained record still names the account, before its first write. Leases, plans, requests and policy rows are counted in every org, because each one blocks the delete; the count returns no tenant data.
-- hikyo:authn-resolution
-- name: CountServiceAccountRetainedRecords :one
SELECT COUNT(*) FROM (
  SELECT l.id FROM dynamic_leases AS l WHERE l.principal_id = sqlc.arg(principal_id)
  UNION ALL
  SELECT c.id FROM pending_changes AS c WHERE c.org_id = sqlc.arg(org_id) AND c.owner_id = sqlc.arg(principal_id)
  UNION ALL
  SELECT d.id FROM definitions_plans AS d WHERE d.created_by = sqlc.arg(principal_id)
  UNION ALL
  SELECT a.id FROM approval_requests AS a WHERE a.requester_principal_id = sqlc.arg(principal_id)
  UNION ALL
  SELECT b.principal_id FROM approval_policy_bypassers AS b WHERE b.principal_id = sqlc.arg(principal_id)
) AS retained;

-- Separate from the count above: a schema before 66 has no access policies.
-- hikyo:reason Account deletion resolves by principal whether an access policy still lists the account, before its first write. Rows are counted in every org, because each one blocks the delete; the count returns no tenant data.
-- hikyo:authn-resolution
-- name: CountServiceAccountAccessBypasses :one
SELECT COUNT(*) FROM access_policy_bypassers WHERE principal_id = sqlc.arg(principal_id);

-- Incident enumeration of the created-by relation: the service accounts one
-- principal created, in id order and bounded by the limit, narrowed to one org
-- when the incident is org-bounded.
-- hikyo:reason Incident enumeration reads the service accounts one principal created after the operation authorized credential-reset at the incident scope; it returns metadata only, no credential, and the page is bounded.
-- hikyo:authn-resolution
-- name: ListServiceAccountsCreatedBy :many
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by, allowed_networks
FROM service_accounts
WHERE created_by = sqlc.arg(created_by) AND (CAST(sqlc.arg(org_id) AS TEXT) = '' OR org_id = sqlc.arg(org_id)) AND id > sqlc.arg(after_id)
ORDER BY id LIMIT sqlc.arg(row_limit);

-- One credential of one project by id, so the incident path's cost does not grow
-- with the project's service accounts.
-- hikyo:reason Incident revoke confirmation reads one credential of one project by id behind the org credential-reset operation of the incident; no bearer can be recovered.
-- hikyo:authn-resolution
-- name: GetMachineCredentialInProject :one
SELECT mc.id, mc.service_account_id, mc.kind, mc.prefix_hint, mc.lifetime, mc.expires_at,
       mc.credential_epoch, mc.created_at, mc.created_by, mc.revoked_at, mc.last_used_at,
       mc.issuer_id, mc.subject, mc.audience, mc.required_claims, mc.reactivated_at,
       mc.last_used_ip, nr.last_refused_ip, nr.last_refused_at
FROM machine_credentials mc
JOIN service_accounts sa ON sa.id = mc.service_account_id
LEFT JOIN network_refusals nr ON nr.credential_id = mc.id
WHERE sa.org_id = sqlc.arg(org_id) AND sa.project_id = sqlc.arg(project_id) AND mc.id = sqlc.arg(id);

-- Whether a credential id exists anywhere in the instance, so incident
-- confirmation tells one deleted apart from one held by any other service account.
-- hikyo:reason Incident revoke confirmation reads only whether one credential id exists in the instance behind the org credential-reset operation of the incident, or behind the instance operation when the placement org no longer resolves; an id found in any org keeps the item live (owner decision: gone means gone from the instance), and only a count is returned.
-- hikyo:authn-resolution
-- name: MachineCredentialExistsInInstance :one
SELECT COUNT(*) FROM machine_credentials WHERE id = sqlc.arg(id);

-- Allowed networks (machine-identities ADR, amendment). The whole list is
-- replaced; empty text means any network.
-- hikyo:reason Replaces one account's allowed-networks list after the operation authorized manage-identities at its project; the full chain is in the predicate.
-- hikyo:authn-resolution
-- name: SetServiceAccountNetworks :execrows
UPDATE service_accounts SET allowed_networks = sqlc.arg(allowed_networks)
WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id) AND id = sqlc.arg(id);

-- The postgres dialect takes its cross-node lock here; the single sqlite
-- writer already serializes refusals.
-- hikyo:reason Serializes refusal accounting; reads no row of any tenant.
-- hikyo:authn-resolution
-- name: LockNetworkRefusals :exec
SELECT 1 AS locked;

-- The database clock the refusal windows are cut by, shared by every node.
-- hikyo:reason Reads the database clock only; no row of any tenant.
-- hikyo:authn-resolution
-- name: NetworkRefusalClock :one
SELECT CAST(unixepoch('now') AS INTEGER) AS now_seconds;

-- hikyo:reason Counts one account's refusal events in one window while recording a refusal of its own credential, before any principal exists.
-- hikyo:authn-resolution
-- name: CountSeparateNetworkRefusals :one
SELECT CAST(COALESCE(SUM(window_events), 0) AS INTEGER) AS events FROM network_refusals
WHERE service_account_id = sqlc.arg(service_account_id) AND window_start = sqlc.arg(window_start);

-- hikyo:reason Reads one credential's refusal counters by the id its own resolved row carries.
-- hikyo:authn-resolution
-- name: GetNetworkRefusal :one
SELECT credential_id, service_account_id, org_id, project_id, last_refused_ip, last_refused_at,
       window_start, window_events, window_total, window_addresses
FROM network_refusals WHERE credential_id = sqlc.arg(credential_id);

-- hikyo:reason Writes one resolved credential's last refusal and counters under the refusal lock; nothing authorizes on it.
-- hikyo:authn-resolution
-- name: SaveNetworkRefusal :exec
INSERT INTO network_refusals (credential_id, service_account_id, org_id, project_id, last_refused_ip,
    last_refused_at, window_start, window_events, window_total, window_addresses)
VALUES (sqlc.arg(credential_id), sqlc.arg(service_account_id), sqlc.arg(org_id), sqlc.arg(project_id),
    sqlc.arg(last_refused_ip), sqlc.arg(last_refused_at), sqlc.arg(window_start), sqlc.arg(window_events),
    sqlc.arg(window_total), sqlc.arg(window_addresses))
ON CONFLICT (credential_id) DO UPDATE SET
    last_refused_ip = excluded.last_refused_ip, last_refused_at = excluded.last_refused_at,
    window_start = excluded.window_start, window_events = excluded.window_events,
    window_total = excluded.window_total, window_addresses = excluded.window_addresses;

-- Aged-out windows holding refusals that got no event of their own, and windows
-- ahead of the clock: it stepped back, and the sweep moves those to the current
-- minute (#2350).
-- hikyo:reason The system sweep lists windows still owing a summary; counters and owning ids only, bounded page.
-- hikyo:authn-resolution
-- name: ListUnsealedNetworkRefusals :many
SELECT credential_id, service_account_id, org_id, project_id, last_refused_ip, last_refused_at,
       window_start, window_events, window_total, window_addresses
FROM network_refusals
WHERE window_total > window_events
  AND (window_start <= sqlc.arg(started_before) OR window_start > sqlc.arg(started_before) + 60)
ORDER BY window_start, credential_id
LIMIT 100;

-- hikyo:reason The system sweep removes counters whose credential was deleted, once their window ended and they owe no summary.
-- hikyo:authn-resolution
-- name: DeleteOrphanedNetworkRefusals :exec
DELETE FROM network_refusals
WHERE window_total <= window_events AND window_start <= sqlc.arg(started_before)
  AND NOT EXISTS (SELECT 1 FROM machine_credentials mc WHERE mc.id = network_refusals.credential_id);

-- The upgrade drill's read of a source schema older than allowed networks
-- (before migration 112): the scratch has no such column.
-- hikyo:reason The upgrade drill reads one account of an older source schema under the guarded recovery database; the full chain is in the predicate.
-- hikyo:authn-resolution
-- name: RecoveryGetServiceAccountBeforeNetworks :one
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by
FROM service_accounts
WHERE org_id = ? AND project_id = ? AND id = ?;

-- The upgrade drill's mint in a source schema older than project-scoped
-- bindings (before migration 117): the scratch has no org or project column.
-- hikyo:reason The upgrade drill mints one short-lived credential in an older source schema under the guarded recovery database.
-- hikyo:authn-resolution
-- name: RecoveryInsertMachineCredentialBeforeBindingScope :exec
INSERT INTO machine_credentials (
    id, service_account_id, kind, verifier, prefix_hint, lifetime, expires_at,
    credential_epoch, created_at, created_by, revoked_at, last_used_at,
    issuer_id, subject, audience, required_claims, reactivated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?, ?, NULL);
