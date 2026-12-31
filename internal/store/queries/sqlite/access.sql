-- Approval-mediated temporary access (#152). ASCII ONLY: sqlc's sqlite path
-- silently mis-slices statements containing non-ASCII.
--
-- Tenant-scoped statements bind org_id and project_id from the proof's
-- resolved chain, never from caller arguments; environment_id is bound from
-- the proof on the environment-addressed statements. Every statement is
-- single-table so the predicate analyzer can prove tenant scoping; the
-- installation-wide sweep and metric statements carry the instance-scoped
-- annotation and are content-pinned instead.
--
-- No statement here updates a request's capabilities, duration, reason or
-- pinned policy version: a request cannot expand once written.

-- name: InsertAccessPolicy :exec
INSERT INTO access_policies (
    id, org_id, project_id, environment_id, capabilities, max_duration_seconds,
    min_approvals, allow_self_approval, request_ttl_seconds, enabled, version,
    created_by, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetAccessPolicy :one
SELECT id, org_id, project_id, environment_id, capabilities, max_duration_seconds,
    min_approvals, allow_self_approval, request_ttl_seconds, enabled, version,
    created_by, created_at, updated_at
FROM access_policies
WHERE org_id = ? AND project_id = ? AND id = ?;

-- GetAccessPolicyForEnvironment is the coverage lookup: the concrete
-- environment's policy, else the project-wide '' one (DESC sorts '' last).
-- Disabled policies are returned too; the service refuses on them by name.
-- name: GetAccessPolicyForEnvironment :one
SELECT id, org_id, project_id, environment_id, capabilities, max_duration_seconds,
    min_approvals, allow_self_approval, request_ttl_seconds, enabled, version,
    created_by, created_at, updated_at
FROM access_policies
WHERE org_id = ? AND project_id = ? AND environment_id IN (?, '')
ORDER BY environment_id DESC LIMIT 1;

-- name: ListAccessPolicies :many
SELECT id, org_id, project_id, environment_id, capabilities, max_duration_seconds,
    min_approvals, allow_self_approval, request_ttl_seconds, enabled, version,
    created_by, created_at, updated_at
FROM access_policies
WHERE org_id = ? AND project_id = ?
ORDER BY environment_id, id;

-- UpdateAccessPolicy bumps version so every open request pinned to the older
-- version fails closed at its next decision.
-- name: UpdateAccessPolicy :execrows
UPDATE access_policies
SET capabilities = ?, max_duration_seconds = ?, min_approvals = ?,
    allow_self_approval = ?, request_ttl_seconds = ?, enabled = ?,
    version = version + 1, updated_at = ?
WHERE org_id = ? AND project_id = ? AND id = ?;

-- name: DeleteAccessPolicy :execrows
DELETE FROM access_policies
WHERE org_id = ? AND project_id = ? AND id = ?;

-- name: InsertAccessPolicyApprover :exec
INSERT INTO access_policy_approvers (
    id, org_id, project_id, policy_id, kind, subject_id, scope_binding_id
) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: ListAccessPolicyApprovers :many
SELECT id, org_id, project_id, policy_id, kind, subject_id, scope_binding_id
FROM access_policy_approvers
WHERE org_id = ? AND project_id = ? AND policy_id = ?
ORDER BY kind, subject_id;

-- name: DeleteAccessPolicyApprovers :execrows
DELETE FROM access_policy_approvers
WHERE org_id = ? AND project_id = ? AND policy_id = ?;

-- name: InsertAccessPolicyBypasser :exec
INSERT INTO access_policy_bypassers (
    id, org_id, project_id, policy_id, principal_id
) VALUES (?, ?, ?, ?, ?);

-- name: ListAccessPolicyBypassers :many
SELECT id, org_id, project_id, policy_id, principal_id
FROM access_policy_bypassers
WHERE org_id = ? AND project_id = ? AND policy_id = ?
ORDER BY principal_id;

-- name: DeleteAccessPolicyBypassers :execrows
DELETE FROM access_policy_bypassers
WHERE org_id = ? AND project_id = ? AND policy_id = ?;

-- name: GetAccessPolicyBypasser :one
SELECT id FROM access_policy_bypassers
WHERE org_id = ? AND project_id = ? AND policy_id = ? AND principal_id = ?;

-- name: InsertAccessRequest :exec
INSERT INTO access_requests (
    id, org_id, project_id, environment_id, policy_id, policy_version,
    requester_principal_id, capabilities, duration_seconds, reason, bypassed,
    state, resolved_by, created_at, review_expires_at, granted_at, expires_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetAccessRequest :one
SELECT id, org_id, project_id, environment_id, policy_id, policy_version,
    requester_principal_id, capabilities, duration_seconds, reason, bypassed,
    state, invalidated_cause, resolved_by, created_at, review_expires_at,
    granted_at, expires_at, resolved_at
FROM access_requests
WHERE org_id = ? AND project_id = ? AND environment_id = ? AND id = ?;

-- The request queue is read in two halves whose state predicates are exact
-- complements: every unresolved request, plus the most recently resolved ones.
-- An unresolved request past its deadline is moved to the finished half by the
-- store, so it does not wait for the expiry sweep.
-- name: ListUnresolvedAccessRequestsForEnvironment :many
SELECT id, org_id, project_id, environment_id, policy_id, policy_version,
    requester_principal_id, capabilities, duration_seconds, reason, bypassed,
    state, invalidated_cause, resolved_by, created_at, review_expires_at,
    granted_at, expires_at, resolved_at
FROM access_requests
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND state IN ('open', 'granted');

-- shortcut: sorts all of the environment's resolved rows (100k: 140 ms sqlite,
-- 20 ms postgres); add an index on this order if it grows.
-- name: ListResolvedAccessRequestsForEnvironment :many
SELECT id, org_id, project_id, environment_id, policy_id, policy_version,
    requester_principal_id, capabilities, duration_seconds, reason, bypassed,
    state, invalidated_cause, resolved_by, created_at, review_expires_at,
    granted_at, expires_at, resolved_at
FROM access_requests
WHERE org_id = sqlc.arg(chain_org_id) AND project_id = sqlc.arg(chain_project_id)
  AND environment_id = sqlc.arg(chain_env_id) AND state NOT IN ('open', 'granted')
ORDER BY CASE WHEN state = 'expired' THEN COALESCE(expires_at, review_expires_at) ELSE resolved_at END DESC, id DESC
LIMIT sqlc.arg(page_limit);

-- ListActiveAccessRequestsInOrg finds what one member still has requested or
-- granted anywhere in the org, for ending all their access there (#1831, #1832).
-- name: ListActiveAccessRequestsInOrg :many
SELECT id, project_id, environment_id, capabilities, state, expires_at
FROM access_requests
WHERE org_id = sqlc.arg(chain_org_id) AND requester_principal_id = sqlc.arg(requester)
  AND state IN ('open', 'granted')
ORDER BY id;

-- GrantAccessRequest moves an OPEN request to granted with its absolute
-- expiry. The state guard (always 'open', bound as a parameter so the
-- predicate analyzer sees a column-OP-param shape) makes a racing decision
-- lose rather than grant twice.
-- name: GrantAccessRequest :execrows
UPDATE access_requests
SET state = 'granted', granted_at = ?, expires_at = ?
WHERE org_id = ? AND project_id = ? AND environment_id = ? AND id = ? AND state = ?;

-- ResolveAccessRequest moves an ACTIVE request to a terminal state. from_state
-- is the state the caller read, so a concurrent resolution makes this a no-op
-- the caller can detect.
-- name: ResolveAccessRequest :execrows
UPDATE access_requests
SET state = sqlc.arg(to_state), invalidated_cause = sqlc.arg(cause),
    resolved_by = sqlc.arg(resolved_by), resolved_at = sqlc.arg(resolved_at)
WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id)
  AND environment_id = sqlc.arg(environment_id) AND id = sqlc.arg(id)
  AND state = sqlc.arg(from_state);

-- name: InsertAccessVote :exec
INSERT INTO access_votes (
    id, org_id, project_id, environment_id, request_id, principal_id, decision, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetAccessVote :one
SELECT id, org_id, project_id, environment_id, request_id, principal_id, decision, created_at
FROM access_votes
WHERE org_id = ? AND project_id = ? AND environment_id = ? AND request_id = ? AND principal_id = ?;

-- ReadAccessPolicy is GetAccessPolicy without the row lock, for read transactions.
-- name: ReadAccessPolicy :one
SELECT id, org_id, project_id, environment_id, capabilities, max_duration_seconds,
    min_approvals, allow_self_approval, request_ttl_seconds, enabled, version,
    created_by, created_at, updated_at
FROM access_policies
WHERE org_id = ? AND project_id = ? AND id = ?;

-- ReadAccessPolicyForEnvironment is GetAccessPolicyForEnvironment without the row lock, for read transactions.
-- name: ReadAccessPolicyForEnvironment :one
SELECT id, org_id, project_id, environment_id, capabilities, max_duration_seconds,
    min_approvals, allow_self_approval, request_ttl_seconds, enabled, version,
    created_by, created_at, updated_at
FROM access_policies
WHERE org_id = ? AND project_id = ? AND environment_id IN (?, '')
ORDER BY environment_id DESC LIMIT 1;

-- name: ListAccessVotes :many
SELECT id, org_id, project_id, environment_id, request_id, principal_id, decision, created_at
FROM access_votes
WHERE org_id = ? AND project_id = ? AND environment_id = ? AND request_id = ?
ORDER BY created_at, id;

-- name: ListAccessVotesForRequests :many
SELECT id, org_id, project_id, environment_id, request_id, principal_id, decision, created_at
FROM access_votes
WHERE org_id = ? AND project_id = ? AND environment_id = ? AND request_id IN (sqlc.slice('request_ids'))
ORDER BY created_at, id;

-- SelectDueAccessRequests is one bounded installation-wide sweep batch: open
-- requests whose review window lapsed and granted requests whose absolute
-- expiry passed. Expiry is already enforced by the chokepoint's row filter;
-- the sweep is bookkeeping, session rotation and the audit event.
-- hikyo:instance-scoped
-- name: SelectDueAccessRequests :many
SELECT id, org_id, project_id, environment_id, policy_id, requester_principal_id, state
FROM access_requests
WHERE (state = 'open' AND review_expires_at <= sqlc.arg(now))
   OR (state = 'granted' AND expires_at <= sqlc.arg(now))
ORDER BY id
LIMIT 100;

-- MarkAccessRequestExpired resolves one active request as expired, guarded by
-- the state it was selected in so a concurrent decision or revoke wins.
-- hikyo:instance-scoped
-- name: MarkAccessRequestExpired :execrows
UPDATE access_requests
SET state = 'expired', resolved_at = sqlc.arg(resolved_at)
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from_state);

-- hikyo:instance-scoped
-- name: CountOpenAccessRequests :one
SELECT COUNT(*) FROM access_requests WHERE state = 'open';

-- hikyo:instance-scoped
-- name: CountActiveAccessGrants :one
SELECT COUNT(*) FROM access_requests WHERE state = 'granted' AND expires_at > ?;
