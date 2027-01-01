-- Incident ledger (incident-containment ADR, O5 option B; #1039 slice S2).
-- Mutable state kept apart from the append-only audit tables. Every statement
-- runs on the proof-free resolution surface AFTER the owning operation
-- authorized credential-reset at the incident's scope. ASCII only: multibyte
-- characters shift sqlite statement offsets.

-- A second open incident for the same scope conflicts on the partial unique
-- index and inserts nothing: opening is idempotent.
-- hikyo:reason Opening an incident writes its one ledger row after the operation authorized credential-reset at the incident scope; the partial unique index makes a repeated open insert nothing.
-- hikyo:authn-resolution
-- name: InsertIncident :execrows
INSERT INTO incidents (id, scope_kind, scope_id, org_id, status, opened_by, opened_at, row_version)
VALUES (sqlc.arg(id), sqlc.arg(scope_kind), sqlc.arg(scope_id), sqlc.arg(org_id), 'open', sqlc.arg(opened_by), sqlc.arg(opened_at), 1)
ON CONFLICT DO NOTHING;

-- hikyo:reason Reading an incident by its generated id happens after the operation authorized credential-reset at the incident scope, which the caller compares to the row.
-- hikyo:authn-resolution
-- name: GetIncident :one
SELECT id, scope_kind, scope_id, org_id, status, opened_by, opened_at, closed_by, closed_at, row_version
FROM incidents WHERE id = sqlc.arg(id);

-- hikyo:reason The incident list reads one owning org's open incidents, or with an empty org those no org owns or whose org is gone (read under instance authority, as by id), after the operation authorized credential-reset there, bounded by the limit.
-- hikyo:authn-resolution
-- name: ListOpenIncidentsOfOrg :many
SELECT id, scope_kind, scope_id, org_id, status, opened_by, opened_at, closed_by, closed_at, row_version
FROM incidents
WHERE incidents.status = 'open' AND incidents.id > sqlc.arg(after_id)
  AND (incidents.org_id = sqlc.arg(org_id) OR (CAST(sqlc.arg(org_id) AS TEXT) = '' AND NOT EXISTS (SELECT 1 FROM orgs WHERE orgs.id = incidents.org_id)))
ORDER BY incidents.id
LIMIT sqlc.arg(row_limit);

-- hikyo:reason The incident hold reads the open incidents covering one write of access or a credential, after that write's own operation authorized at the scope. A sign-up asks after its policy was found active, and so do the two reads that answer as the write would: the preview of an email invitation for the person it is bound to, and the public sign-up door, which shows only that sign-up is paused. A write in an org sees only that org's incidents and, for the accounts involved, the instance's and those whose org is gone; an instance-wide write sees every org's, because it gives access there.
-- hikyo:authn-resolution
-- name: OpenIncidentsCovering :many
SELECT id, scope_kind, scope_id, org_id, status, opened_by, opened_at, closed_by, closed_at, row_version
FROM incidents
WHERE incidents.status = 'open' AND (
    (incidents.scope_kind = 'org' AND (CAST(sqlc.arg(org_id) AS TEXT) = '' OR incidents.org_id = sqlc.arg(org_id)))
    OR (incidents.scope_kind = 'project' AND (CAST(sqlc.arg(org_id) AS TEXT) = '' OR (incidents.org_id = sqlc.arg(org_id)
        AND (CAST(sqlc.arg(project_id) AS TEXT) = '' OR incidents.scope_id = sqlc.arg(project_id)))))
    OR (incidents.scope_kind = 'account' AND (CAST(sqlc.arg(org_id) AS TEXT) = '' OR incidents.org_id IN ('', sqlc.arg(org_id))
            OR NOT EXISTS (SELECT 1 FROM orgs WHERE orgs.id = incidents.org_id))
        AND incidents.scope_id IN (sqlc.arg(maker), sqlc.arg(holder)))
)
ORDER BY incidents.id;

-- hikyo:reason Incident enumeration asks whether the maker of a credential held credential-reset at the incident's owning org or at the instance before the incident was opened, after the operation authorized credential-reset there; only a count is returned.
-- hikyo:authn-resolution
-- name: ResponderGrantsAt :one
SELECT COUNT(*) FROM grants
WHERE grants.principal_id = sqlc.arg(principal_id) AND grants.capability = 'credential-reset' AND grants.created_at < sqlc.arg(at)
  AND (grants.org_id IS NULL OR (grants.org_id = sqlc.arg(org_id) AND grants.project_id IS NULL));

-- hikyo:reason Incident enumeration asks whether the maker of a credential was the subject of an account incident, or was contained by any incident, that is open or closed after the credential was made; it runs after the operation authorized credential-reset at the incident's org, spans orgs because containment does, and returns only a count.
-- hikyo:authn-resolution
-- name: SuspicionsSince :one
SELECT COUNT(*) FROM incidents
WHERE (incidents.closed_at IS NULL OR incidents.closed_at >= sqlc.arg(made_at)) AND (
    (incidents.scope_kind = 'account' AND incidents.scope_id = sqlc.arg(principal_id))
    OR EXISTS (SELECT 1 FROM incident_items WHERE incident_items.incident_id = incidents.id AND incident_items.owner_function = 'account.contain'
        AND incident_items.object_kind = 'account' AND incident_items.object_id = sqlc.arg(principal_id) AND incident_items.outcome = 'done')
);

-- hikyo:reason Incident enumeration asks whether one incident's ledger already has an owner's item for one object or truncation marker, after the operation authorized credential-reset at the incident scope; only a count is returned.
-- hikyo:authn-resolution
-- name: IncidentItemsForObject :one
SELECT COUNT(*) FROM incident_items
WHERE incident_id = sqlc.arg(incident_id) AND owner_function = sqlc.arg(owner_function) AND object_kind = sqlc.arg(object_kind) AND object_id = sqlc.arg(object_id);

-- hikyo:reason Re-opening an incident reads the one open row of the addressed scope and owning org after the operation authorized credential-reset at that scope.
-- hikyo:authn-resolution
-- name: GetOpenIncidentForScope :one
SELECT id, scope_kind, scope_id, org_id, status, opened_by, opened_at, closed_by, closed_at, row_version
FROM incidents WHERE scope_kind = sqlc.arg(scope_kind) AND scope_id = sqlc.arg(scope_id) AND org_id = sqlc.arg(org_id) AND status = 'open';

-- hikyo:reason Closing compare-and-sets the open incident row after the operation authorized credential-reset at the incident scope; a closed incident never reopens.
-- hikyo:authn-resolution
-- name: CloseIncident :execrows
UPDATE incidents
SET status = sqlc.arg(status), closed_by = sqlc.arg(closed_by), closed_at = sqlc.arg(closed_at), row_version = row_version + 1
WHERE id = sqlc.arg(id) AND row_version = sqlc.arg(expected_version) AND status = 'open';

-- A repeated enumeration inserts only the objects the ledger does not hold yet
-- and never touches an existing outcome.
-- hikyo:reason Enumeration writes one pending or out-of-scope row per affected object after the operation authorized credential-reset at the incident scope; the unique key makes a repeat insert nothing and keeps the recorded outcome.
-- hikyo:authn-resolution
-- name: InsertIncidentItem :execrows
INSERT INTO incident_items (id, incident_id, owner_function, object_kind, object_id, scope, outcome, reason, row_version, created_at, updated_at)
SELECT sqlc.arg(id), incidents.id, sqlc.arg(owner_function), sqlc.arg(object_kind), sqlc.arg(object_id), sqlc.arg(scope), sqlc.arg(outcome), sqlc.arg(reason), 1, sqlc.arg(at), sqlc.arg(at)
FROM incidents WHERE incidents.id = sqlc.arg(incident_id) AND incidents.status = 'open'
ON CONFLICT (incident_id, owner_function, object_kind, object_id) DO NOTHING;

-- Keyset paging in id order keeps every read bounded and stable. The key is the
-- first 28 characters of the id, which stay when an open item is renewed, so a
-- listing read across a renewal neither repeats the item nor misses it (#2342). Byte order
-- (COLLATE "C"): some locales sort hex digits out of time order.
-- hikyo:reason The ledger read pages one incident's items by id after the operation authorized credential-reset at the incident scope, bounded by the limit.
-- hikyo:authn-resolution
-- name: ListIncidentItems :many
SELECT id, incident_id, owner_function, object_kind, object_id, scope, outcome, reason, attested_by, attested_at, row_version, created_at, updated_at
FROM incident_items
WHERE incident_id = sqlc.arg(incident_id) AND substr(id, 1, 28) COLLATE "C" > substr(CAST(sqlc.arg(after_id) AS TEXT), 1, 28)
ORDER BY substr(id, 1, 28) COLLATE "C"
LIMIT sqlc.arg(row_limit);

-- hikyo:reason Resume pages the open items of one incident (pending, unknown, blocked) by id after the operation authorized credential-reset at the incident scope, bounded by the limit.
-- hikyo:authn-resolution
-- name: ListOpenIncidentItems :many
SELECT id, incident_id, owner_function, object_kind, object_id, scope, outcome, reason, attested_by, attested_at, row_version, created_at, updated_at
FROM incident_items
WHERE incident_id = sqlc.arg(incident_id) AND substr(id, 1, 28) COLLATE "C" > substr(CAST(sqlc.arg(after_id) AS TEXT), 1, 28) AND outcome IN ('pending', 'unknown', 'blocked')
ORDER BY substr(id, 1, 28) COLLATE "C"
LIMIT sqlc.arg(row_limit);

-- hikyo:reason Closing and the opened event count one incident's items by outcome after the operation authorized credential-reset at the incident scope.
-- hikyo:authn-resolution
-- name: CountIncidentItemsByOutcome :many
SELECT outcome, COUNT(*) AS item_count FROM incident_items WHERE incident_id = sqlc.arg(incident_id) GROUP BY outcome ORDER BY outcome;

-- hikyo:reason The opened, read and closed views count the open items an owner refused (pending with the owner_failed reason) after the operation authorized credential-reset at the incident scope.
-- hikyo:authn-resolution
-- name: CountRefusedIncidentItems :one
SELECT COUNT(*) AS refused_count FROM incident_items WHERE incident_id = sqlc.arg(incident_id) AND outcome = 'pending' AND reason = 'owner_failed';

-- Compare-and-set on the row version, and only while the incident is open and
-- the item is not yet terminal: a stale writer, a closed incident and a repeated
-- result each change no row.
-- hikyo:reason A recorded outcome compare-and-sets one item of an open incident from an open outcome after the operation authorized credential-reset at the incident scope; a stale version or a terminal item changes nothing.
-- hikyo:authn-resolution
-- name: TransitionIncidentItem :execrows
UPDATE incident_items
SET outcome = sqlc.arg(outcome), reason = sqlc.arg(reason),
    attested_by = sqlc.narg(attested_by), attested_at = sqlc.narg(attested_at),
    row_version = row_version + 1, updated_at = sqlc.arg(at)
WHERE incident_items.id = sqlc.arg(id) AND incident_items.incident_id = sqlc.arg(incident_id) AND incident_items.row_version = sqlc.arg(expected_version)
  AND incident_items.outcome IN ('pending', 'unknown', 'blocked')
  AND incident_items.incident_id IN (SELECT incidents.id FROM incidents WHERE incidents.id = sqlc.arg(incident_id) AND incidents.status = 'open');

-- hikyo:reason Resume re-reads one item by its generated id inside its incident after the operation authorized credential-reset at the incident scope, so a stale list never decides the next step.
-- hikyo:authn-resolution
-- name: GetIncidentItem :one
SELECT id, incident_id, owner_function, object_kind, object_id, scope, outcome, reason, attested_by, attested_at, row_version, created_at, updated_at
FROM incident_items WHERE incident_id = sqlc.arg(incident_id) AND id = sqlc.arg(id);

-- A handover gives the receiving incident a principal whose claim may predate the
-- current containment episode, so its evidence is reset: the account.contain item
-- reopens (resume re-confirms it, idempotently) and each attested identity item and
-- cut row for the account becomes unknown, so the operator attests them again.
-- hikyo:reason Close reopens the receiving incident's account.contain item and its attested identity items for one handed-over principal, so no evidence recorded before the handover counts toward a release; the closing caller was authorized at the closing incident and only the receiving incident's rows for that principal change.
-- hikyo:authn-resolution
-- name: ReopenHandedOverIncidentItems :execrows
UPDATE incident_items
SET outcome = CASE WHEN incident_items.outcome = 'done' THEN 'pending' ELSE 'unknown' END,
    reason = CASE WHEN incident_items.outcome = 'done' THEN '' ELSE 'owner_unconfirmed' END,
    attested_by = NULL, attested_at = NULL,
    row_version = row_version + 1, updated_at = sqlc.arg(at)
WHERE incident_items.incident_id = sqlc.arg(incident_id)
  AND ((incident_items.outcome = 'done' AND incident_items.owner_function = 'account.contain' AND incident_items.object_id = sqlc.arg(principal_id))
    OR (incident_items.outcome = 'attested' AND incident_items.owner_function = 'external_identity.remove'
        AND (incident_items.object_id = sqlc.arg(principal_id)
          OR incident_items.object_id IN (SELECT external_identities.id FROM external_identities JOIN accounts ON accounts.id = external_identities.account_id WHERE accounts.principal_id = sqlc.arg(principal_id)))));

-- hikyo:reason A credential revocation that abandons cleanup records the loss in every open incident that already lists the object, after the operation authorized the revocation of that object's credential; only ids of incidents owned by that org or by the instance are selected and none reach the caller.
-- hikyo:authn-resolution
-- name: ListOpenIncidentsHoldingObject :many
SELECT DISTINCT incidents.id FROM incidents
JOIN incident_items ON incident_items.incident_id = incidents.id
WHERE incidents.status = 'open' AND incidents.org_id IN (sqlc.arg(org_id), '') AND incident_items.object_kind = sqlc.arg(object_kind) AND incident_items.object_id = sqlc.arg(object_id)
ORDER BY incidents.id;

-- hikyo:reason A later abandoned cleanup of one object returns its item in an open incident to unknown under a new id, after the operation authorized the revocation of that object's credential, so no attestation given or prepared for an earlier loss covers the new one.
-- hikyo:authn-resolution
-- name: ReopenCleanupAbandonedItem :many
UPDATE incident_items SET id = CASE WHEN outcome = 'attested' THEN CAST(sqlc.arg(new_id) AS TEXT) ELSE substr(id, 1, 28) || substr(CAST(sqlc.arg(new_id) AS TEXT), 29) END, outcome = 'unknown', reason = 'upstream_not_observable', attested_by = NULL, attested_at = NULL, row_version = row_version + 1, updated_at = sqlc.arg(at)
WHERE incident_id = sqlc.arg(incident_id) AND owner_function = 'cleanup.abandoned' AND object_kind = sqlc.arg(object_kind) AND object_id = sqlc.arg(object_id)
  AND EXISTS (SELECT 1 FROM incidents WHERE incidents.id = incident_items.incident_id AND incidents.status = 'open')
RETURNING id;
