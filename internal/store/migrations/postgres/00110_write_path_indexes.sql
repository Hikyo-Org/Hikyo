-- +goose Up
-- Every adapter claim closes the effects its target left open, inside the claim
-- transaction. adapter_effects is never pruned, so without this each claim scans
-- the whole push history. The index holds only effects without an outcome.
CREATE INDEX adapter_effects_open ON adapter_effects (target_id) WHERE outcome IS NULL;
-- A target's findings filter the environment's jobs by generation, then read the
-- effects of the few that match. Target writes run this in their transaction and
-- the target page polls it while a push is under way.
CREATE INDEX adapter_effects_job ON adapter_effects (job_id);
-- Recording a conflict first looks for the same open one, in the same transaction.
CREATE INDEX adapter_conflicts_open ON adapter_conflicts (target_id, target_generation) WHERE adopted_at IS NULL;
-- SQLite also indexes the leased rotation runs here. Not on PostgreSQL: taking a
-- lease would then add index entries, and under SERIALIZABLE one node's claim
-- could abort another node's settle.
-- Deleting a service account counts its certificates, then the foreign key check
-- on its principal looks for them again.
CREATE INDEX pki_certificates_principal ON pki_certificates (principal_id);
