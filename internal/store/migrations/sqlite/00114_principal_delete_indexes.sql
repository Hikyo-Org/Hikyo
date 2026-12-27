-- +goose Up
-- Deleting a principal makes the foreign key check look for it in every
-- referencing table, inside the write transaction. These two are never pruned or
-- live as long as their environment, so without an index each delete reads them
-- whole, and on PostgreSQL a concurrent insert then aborts the serializable
-- delete. The other referencing columns are small enough to scan.
CREATE INDEX adapter_outbox_authority ON adapter_outbox (authority_principal_id);
CREATE INDEX dynamic_leases_principal ON dynamic_leases (principal_id);
