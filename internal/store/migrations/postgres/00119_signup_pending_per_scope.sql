-- +goose Up
-- One pending sign-up per canonical address AND signup scope.
ALTER TABLE registration_signups DROP CONSTRAINT registration_signups_email_key;
CREATE UNIQUE INDEX registration_signups_email_scope ON registration_signups (email, COALESCE(signup_scope_org_id, ''));
