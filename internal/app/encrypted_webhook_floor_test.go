package app

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
)

func TestARegistryCannotGoBelowTheProtocolFloorOfAnOrigin(t *testing.T) {
	// "payments" has protocol 1, "payments-pq" protocol 2.
	endpoints, err := activateEncryptedWebhookEndpoints(encryptedWebhookRegistryV2(t))
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		floors  []adapter.ProtocolFloor
		refused string
	}{
		"nothing delivered yet":               {nil, ""},
		"same protocol":                       {[]adapter.ProtocolFloor{{Origin: "https://recv2.example", Protocol: 2}}, ""},
		"origin that is no longer configured": {[]adapter.ProtocolFloor{{Origin: "https://gone.example", Protocol: 3}}, ""},
		"back to protocol 1":                  {[]adapter.ProtocolFloor{{Origin: "https://recv.example", Protocol: 2}}, "targets payments (protocol 1, needs at least 2)"},
		"back to protocol 2":                  {[]adapter.ProtocolFloor{{Origin: "https://recv2.example", Protocol: 3}}, "targets payments-pq (protocol 2, needs at least 3)"},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkWebhookProtocolFloors(endpoints, test.floors)
			if (err != nil) != (test.refused != "") || err != nil && !strings.HasSuffix(err.Error(), test.refused) {
				t.Fatalf("check = %v, want a refusal ending in %q", err, test.refused)
			}
		})
	}
}

// The real boot reads the floor from the database.
func TestBootRefusesARegistryBelowTheProtocolFloor(t *testing.T) {
	t.Parallel()
	f := newStrictBootFixture(t)
	cfg := encryptedWebhookRegistryV2(t)
	target := cfg.Targets[1]
	registry, err := json.Marshal(map[string]any{
		"instance_id": cfg.InstanceID, "signing_key_file": "signing.pem", "signing_key_file_mldsa65": "signing-mldsa65.pem",
		"targets": []any{map[string]any{
			"id": target.ID, "origin": target.Origin, "protocol": target.Protocol, "generation": target.Generation,
			"recipient_key": target.RecipientKey, "ack_key": target.AckKey, "ack_key_mldsa65": target.AckKeyMLDSA65,
			"timeout_seconds": 5, "max_response_bytes": target.MaxResponseBytes, "confirmed_fingerprint": target.ConfirmedFingerprint,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"registry.json": registry, "signing.pem": cfg.SigningKeyPEM, "signing-mldsa65.pem": cfg.SigningKeyMLDSA65PEM} {
		if err := os.WriteFile(filepath.Join(f.dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{"HIKYO_ENCRYPTED_WEBHOOK_FILE": filepath.Join(f.dir, "registry.json")}
	for _, floor := range []int{2, 3} {
		srv, err := f.boot(t, "", true, env)
		if err != nil {
			t.Fatalf("boot before floor %d: %v", floor, err)
		}
		stop := serveUntilStopped(t, srv)
		var stored int
		queryRow(t, srv, &stored, "INSERT INTO encrypted_webhook_protocol_floors (origin, protocol) VALUES (?, ?) ON CONFLICT (origin) DO UPDATE SET protocol = excluded.protocol RETURNING protocol", target.Origin, floor)
		stop()
	}
	if srv, err := f.boot(t, "", true, env); err == nil || !strings.Contains(err.Error(), "refusing to serve") || !strings.Contains(err.Error(), "payments-pq (protocol 2, needs at least 3)") {
		if srv != nil {
			serveUntilStopped(t, srv)()
		}
		t.Fatalf("boot below the floor = %v", err)
	}
}
