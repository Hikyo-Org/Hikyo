-- +goose Up
-- Flips of environments.protected, so a copy can refuse a destination whose
-- protection changed after it was cleared even if it is protected again now (#1879).
ALTER TABLE environments ADD COLUMN protection_generation INTEGER NOT NULL DEFAULT 0;
