-- +goose Up
-- DEC-24 (post-quantum worst-case amendments, #1653): the postgres twin of the
-- sqlite migration. Existing rows keep `compat`; `hikyo admin create` records
-- `required` for a new install.
ALTER TABLE auth_instance_state ADD COLUMN instance_step_up TEXT NOT NULL DEFAULT 'compat' CHECK (instance_step_up IN ('required', 'compat'));
ALTER TABLE sessions ADD COLUMN stepped_up_at TIMESTAMPTZ;
