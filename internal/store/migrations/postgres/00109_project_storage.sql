-- +goose Up
-- The stored payload the publish check compares with the project storage
-- high-water (#185), kept as one row per project. Summing the payload tables
-- instead read every retained revision of every org, and under SERIALIZABLE a
-- sum over more than 32 pages locks the whole table, so publishes in unrelated
-- orgs aborted each other. A publish now touches only its own row.
--
-- The database keeps the row exact: a snapshot header carries the size of the
-- payload it holds, a live cell carries its ciphertext, and the triggers below
-- add and subtract both.
--
-- hikyo:table project_storage class=project chain=org_id,project_id

-- Entry ciphertext plus the parameter contract ('{}' counts as nothing), zero
-- once retention collects the payload. It is on the header because a trigger on
-- snapshot_entries would update the project row once per key of every publish.
ALTER TABLE snapshots ADD COLUMN payload_bytes BIGINT NOT NULL DEFAULT 0 CHECK (payload_bytes >= 0);

UPDATE snapshots SET payload_bytes = held.bytes
FROM (
    SELECT s.id, COALESCE(SUM(OCTET_LENGTH(e.ciphertext)), 0)
        + CASE WHEN s.parameter_contract = '{}' THEN 0 ELSE OCTET_LENGTH(s.parameter_contract) END AS bytes
    FROM snapshots s LEFT JOIN snapshot_entries e ON e.snapshot_id = s.id
    GROUP BY s.id
) held
WHERE snapshots.id = held.id AND held.bytes > 0;

-- PostgreSQL checks the foreign key again on the second and every later change of
-- the row in one transaction. The project lock must let that check pass (see
-- LockProject).
CREATE TABLE project_storage (
    org_id TEXT NOT NULL,
    project_id TEXT NOT NULL,
    value_bytes BIGINT NOT NULL DEFAULT 0 CHECK (value_bytes >= 0),
    snapshot_bytes BIGINT NOT NULL DEFAULT 0 CHECK (snapshot_bytes >= 0),
    PRIMARY KEY (org_id, project_id),
    FOREIGN KEY (org_id, project_id) REFERENCES projects (org_id, id) ON DELETE CASCADE
);

INSERT INTO project_storage (org_id, project_id, value_bytes, snapshot_bytes)
SELECT p.org_id, p.id, COALESCE(v.bytes, 0), COALESCE(s.bytes, 0)
FROM projects p
LEFT JOIN (SELECT org_id, project_id, SUM(OCTET_LENGTH(ciphertext)) AS bytes FROM value_entries GROUP BY org_id, project_id) v
    ON v.org_id = p.org_id AND v.project_id = p.id
LEFT JOIN (SELECT org_id, project_id, SUM(payload_bytes) AS bytes FROM snapshots GROUP BY org_id, project_id) s
    ON s.org_id = p.org_id AND s.project_id = p.id;

-- Adds to a project's totals and returns them as they were; adding nothing reads
-- them. Always through ON CONFLICT, never SELECT or UPDATE: those find the row
-- with a scan, which under SERIALIZABLE locks an index page that other projects
-- share, or the whole table while it is small, and the next publish of another
-- org conflicts with that. The conflict check of an upsert takes no predicate
-- lock. A project without a row is an error, never zero.
-- shortcut: each call walks the versions of the row this transaction made, so
-- 5,000 replaced values (the import limit) add about 0.6 s; collect the changes
-- per transaction once a bulk import is fast enough to notice.
-- +goose StatementBegin
CREATE FUNCTION add_project_storage(org TEXT, project TEXT, value_delta BIGINT, snapshot_delta BIGINT) RETURNS project_storage
LANGUAGE plpgsql AS $$
DECLARE
    held project_storage;
BEGIN
    IF current_setting('transaction_read_only')::BOOLEAN THEN
        SELECT * INTO held FROM project_storage WHERE org_id = org AND project_id = project;
    ELSE
        INSERT INTO project_storage (org_id, project_id) VALUES (org, project)
        ON CONFLICT (org_id, project_id) DO UPDATE
        SET value_bytes = project_storage.value_bytes + value_delta,
            snapshot_bytes = project_storage.snapshot_bytes + snapshot_delta
        RETURNING old.* INTO held;
    END IF;
    IF held.project_id IS NULL THEN
        RAISE EXCEPTION 'project % has no storage accounting row', project;
    END IF;
    RETURN held;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION open_project_storage() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO project_storage (org_id, project_id) VALUES (NEW.org_id, NEW.id);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER projects_open_storage
AFTER INSERT ON projects
FOR EACH ROW EXECUTE FUNCTION open_project_storage();

-- +goose StatementBegin
CREATE FUNCTION account_value_storage() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
DECLARE
    delta BIGINT := COALESCE(OCTET_LENGTH(NEW.ciphertext), 0) - COALESCE(OCTET_LENGTH(OLD.ciphertext), 0);
BEGIN
    IF delta <> 0 THEN
        PERFORM add_project_storage(COALESCE(NEW.org_id, OLD.org_id), COALESCE(NEW.project_id, OLD.project_id), delta, 0);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER value_entries_account_storage
AFTER INSERT OR DELETE OR UPDATE OF ciphertext ON value_entries
FOR EACH ROW EXECUTE FUNCTION account_value_storage();

-- +goose StatementBegin
CREATE FUNCTION account_snapshot_storage() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
DECLARE
    delta BIGINT := COALESCE(NEW.payload_bytes, 0) - COALESCE(OLD.payload_bytes, 0);
BEGIN
    IF delta <> 0 THEN
        PERFORM add_project_storage(COALESCE(NEW.org_id, OLD.org_id), COALESCE(NEW.project_id, OLD.project_id), 0, delta);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER snapshots_account_storage
AFTER INSERT OR DELETE OR UPDATE OF payload_bytes ON snapshots
FOR EACH ROW EXECUTE FUNCTION account_snapshot_storage();
