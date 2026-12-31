-- +goose Up
-- The highest protocol version with which an encrypted webhook origin confirmed a
-- delivery (#1128, R-1128-B). The registry is an operator file, so the way back to an
-- older protocol is closed here. Written with the OUTCOME, never lowered or deleted.
-- An origin without a row has no floor.
-- hikyo:table encrypted_webhook_protocol_floors class=instance chain=-
CREATE TABLE encrypted_webhook_protocol_floors (
    origin TEXT PRIMARY KEY,
    protocol INTEGER NOT NULL CHECK (protocol >= 2)
);
