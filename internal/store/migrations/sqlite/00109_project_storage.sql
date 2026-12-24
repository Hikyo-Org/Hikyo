-- +goose Up
-- The stored payload the publish check compares with the project storage
-- high-water (#185), kept as one row per project. Summing snapshot_entries
-- instead read every retained revision of every org on every publish.
--
-- The database keeps the row exact: a snapshot header carries the size of the
-- payload it holds, a live cell carries its ciphertext, and the triggers below
-- add and subtract both. The PostgreSQL migration says why a sum over the
-- payload tables also aborted unrelated publishes there.
--
-- hikyo:table project_storage class=project chain=org_id,project_id

-- Entry ciphertext plus the parameter contract ('{}' counts as nothing), zero
-- once retention collects the payload.
ALTER TABLE snapshots ADD COLUMN payload_bytes INTEGER NOT NULL DEFAULT 0 CHECK (payload_bytes >= 0);

UPDATE snapshots SET payload_bytes = (
    SELECT COALESCE(SUM(LENGTH(e.ciphertext)), 0) FROM snapshot_entries e WHERE e.snapshot_id = snapshots.id
) + CASE WHEN parameter_contract = '{}' THEN 0 ELSE LENGTH(CAST(parameter_contract AS BLOB)) END;

CREATE TABLE project_storage (
    org_id TEXT NOT NULL,
    project_id TEXT NOT NULL,
    value_bytes INTEGER NOT NULL DEFAULT 0 CHECK (value_bytes >= 0),
    snapshot_bytes INTEGER NOT NULL DEFAULT 0 CHECK (snapshot_bytes >= 0),
    PRIMARY KEY (org_id, project_id),
    FOREIGN KEY (org_id, project_id) REFERENCES projects (org_id, id) ON DELETE CASCADE
);

INSERT INTO project_storage (org_id, project_id, value_bytes, snapshot_bytes)
SELECT p.org_id, p.id, COALESCE(v.bytes, 0), COALESCE(s.bytes, 0)
FROM projects p
LEFT JOIN (SELECT org_id, project_id, SUM(LENGTH(ciphertext)) AS bytes FROM value_entries GROUP BY org_id, project_id) v
    ON v.org_id = p.org_id AND v.project_id = p.id
LEFT JOIN (SELECT org_id, project_id, SUM(payload_bytes) AS bytes FROM snapshots GROUP BY org_id, project_id) s
    ON s.org_id = p.org_id AND s.project_id = p.id;

-- +goose StatementBegin
CREATE TRIGGER projects_open_storage AFTER INSERT ON projects
BEGIN
    INSERT INTO project_storage (org_id, project_id) VALUES (NEW.org_id, NEW.id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER value_entries_storage_insert AFTER INSERT ON value_entries
BEGIN
    UPDATE project_storage SET value_bytes = value_bytes + LENGTH(NEW.ciphertext)
    WHERE org_id = NEW.org_id AND project_id = NEW.project_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER value_entries_storage_delete AFTER DELETE ON value_entries
BEGIN
    UPDATE project_storage SET value_bytes = value_bytes - LENGTH(OLD.ciphertext)
    WHERE org_id = OLD.org_id AND project_id = OLD.project_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER value_entries_storage_update AFTER UPDATE OF ciphertext ON value_entries
BEGIN
    UPDATE project_storage SET value_bytes = value_bytes + LENGTH(NEW.ciphertext) - LENGTH(OLD.ciphertext)
    WHERE org_id = NEW.org_id AND project_id = NEW.project_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER snapshots_storage_insert AFTER INSERT ON snapshots
BEGIN
    UPDATE project_storage SET snapshot_bytes = snapshot_bytes + NEW.payload_bytes
    WHERE org_id = NEW.org_id AND project_id = NEW.project_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER snapshots_storage_delete AFTER DELETE ON snapshots
BEGIN
    UPDATE project_storage SET snapshot_bytes = snapshot_bytes - OLD.payload_bytes
    WHERE org_id = OLD.org_id AND project_id = OLD.project_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER snapshots_storage_update AFTER UPDATE OF payload_bytes ON snapshots
BEGIN
    UPDATE project_storage SET snapshot_bytes = snapshot_bytes + NEW.payload_bytes - OLD.payload_bytes
    WHERE org_id = NEW.org_id AND project_id = NEW.project_id;
END;
-- +goose StatementEnd
