-- +goose Up
-- DEC-24 (post-quantum worst-case amendments, #1653): whether instance-admin
-- authority needs a Hikyo-verified TOTP factor. Rows that exist when this runs
-- keep `compat` (DEC-05: no silent flip) and start the 180-day clock here;
-- `hikyo admin create` records `required` for a new install.
ALTER TABLE auth_instance_state ADD COLUMN instance_step_up TEXT NOT NULL DEFAULT 'compat' CHECK (instance_step_up IN ('required', 'compat'));
ALTER TABLE auth_instance_state ADD COLUMN instance_step_up_since TEXT NOT NULL DEFAULT '1970-01-01T00:00:00.000000Z';
UPDATE auth_instance_state SET instance_step_up_since = strftime('%Y-%m-%dT%H:%M:%f000Z', 'now');
