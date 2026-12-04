-- +goose Up
-- DEC-24 (post-quantum worst-case amendments, #1653): whether instance-admin
-- authority needs a factor hikyo verifies itself, and when a session last
-- presented one. Rows that exist when this runs keep `compat` (DEC-05: no
-- silent flip); `hikyo admin create` records `required` for a new install.
ALTER TABLE auth_instance_state ADD COLUMN instance_step_up TEXT NOT NULL DEFAULT 'compat' CHECK (instance_step_up IN ('required', 'compat'));
ALTER TABLE sessions ADD COLUMN stepped_up_at TEXT;
