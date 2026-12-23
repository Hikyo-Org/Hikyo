-- +goose Up
-- Unused on SQLite, which has no database roles; both engines declare every table.
-- hikyo:table audit_prune_floor class=instance chain=-
CREATE TABLE audit_prune_floor (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    access_days INTEGER NOT NULL CHECK (access_days BETWEEN 1 AND 3650),
    security_days INTEGER NOT NULL CHECK (security_days BETWEEN access_days AND 3650),
    access_types TEXT NOT NULL
);
