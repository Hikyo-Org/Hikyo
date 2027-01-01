-- +goose Up
-- SAML reauthentication records a 'saml' window, which the 00006 CHECK refused.
ALTER TABLE reauth_windows DROP CONSTRAINT reauth_windows_factor_class_check;
ALTER TABLE reauth_windows ADD CONSTRAINT reauth_windows_factor_class_check
    CHECK (factor_class IN ('webauthn', 'totp', 'oidc', 'saml'));
