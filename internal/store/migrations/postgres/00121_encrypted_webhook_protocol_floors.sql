-- +goose Up
-- Every protocol version, 2 or 3, with which an encrypted webhook origin confirmed a
-- delivery since this migration (#1128, R-1128-B). The highest one is the floor of the
-- origin. The registry is an operator file, so the way back to an older protocol is closed
-- here. Written with the OUTCOME. Rows are only added. A login set with
-- HIKYO_DB_RUNTIME has no right to change or delete one. An origin without a row has no
-- floor.
-- hikyo:table encrypted_webhook_protocol_floors class=instance chain=-
CREATE TABLE encrypted_webhook_protocol_floors (
    origin TEXT NOT NULL,
    protocol BIGINT NOT NULL CHECK (protocol IN (2, 3)),
    PRIMARY KEY (origin, protocol)
);
