package app

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
)

func TestARegistryCannotGoBelowTheProtocolFloorOfAnOrigin(t *testing.T) {
	// "payments" has protocol 1, "payments-pq" protocol 2, "payments-psk" protocol 3.
	registry := encryptedWebhookRegistryV2(t)
	psk := registry.Targets[1]
	ackEd, err := webhookenvelope.ParsePublicKey(psk.AckKey)
	if err != nil {
		t.Fatal(err)
	}
	ackPQ, err := webhookenvelope.ParseMLDSAPublicKey(psk.AckKeyMLDSA65)
	if err != nil {
		t.Fatal(err)
	}
	key, err := webhookenvelope.GeneratePSK()
	if err != nil {
		t.Fatal(err)
	}
	psk.ID, psk.Origin, psk.Protocol, psk.PreSharedKey = "payments-psk", "https://recv3.example", 3, []byte(key)
	if psk.ConfirmedFingerprint, err = webhookenvelope.FingerprintV3(psk.Origin, psk.RecipientKey, ackEd, ackPQ, 1); err != nil {
		t.Fatal(err)
	}
	registry.Targets = append(registry.Targets, psk)
	endpoints, err := activateEncryptedWebhookEndpoints(registry)
	if err != nil {
		t.Fatal(err)
	}
	const refusal = "encrypted webhook: an origin that confirmed a delivery with a newer protocol cannot go back to an older one: raise the protocol of targets "
	for name, test := range map[string]struct {
		floors  []adapter.ProtocolFloor
		refused string
	}{
		"nothing delivered yet":               {nil, ""},
		"same protocol":                       {[]adapter.ProtocolFloor{{Origin: "https://recv2.example", Protocol: 2}}, ""},
		"newer protocol than the floor":       {[]adapter.ProtocolFloor{{Origin: "https://recv3.example", Protocol: 2}}, ""},
		"origin that is no longer configured": {[]adapter.ProtocolFloor{{Origin: "https://gone.example", Protocol: 3}}, ""},
		"back to protocol 1":                  {[]adapter.ProtocolFloor{{Origin: "https://recv.example", Protocol: 2}}, refusal + "payments (https://recv.example, protocol 1, needs at least 2)"},
		"back to protocol 2":                  {[]adapter.ProtocolFloor{{Origin: "https://recv2.example", Protocol: 3}}, refusal + "payments-pq (https://recv2.example, protocol 2, needs at least 3)"},
		"several floors": {
			[]adapter.ProtocolFloor{{Origin: "https://gone.example", Protocol: 3}, {Origin: "https://recv.example", Protocol: 2}, {Origin: "https://recv2.example", Protocol: 3}, {Origin: "https://recv3.example", Protocol: 3}},
			refusal + "payments (https://recv.example, protocol 1, needs at least 2), payments-pq (https://recv2.example, protocol 2, needs at least 3)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := ""
			if err := checkWebhookProtocolFloors(endpoints, test.floors); err != nil {
				got = err.Error()
			}
			if got != test.refused {
				t.Fatalf("check = %q, want %q", got, test.refused)
			}
		})
	}
}

// protocol2RegistryEnv writes a registry with two protocol 2 targets, "payments-pq" and
// "payments-pq-2", and returns the environment that names it and their origins.
func (f strictBootFixture) protocol2RegistryEnv(t *testing.T) (map[string]string, [2]string) {
	t.Helper()
	cfg := encryptedWebhookRegistryV2(t)
	first := cfg.Targets[1]
	ackEd, err := webhookenvelope.ParsePublicKey(first.AckKey)
	if err != nil {
		t.Fatal(err)
	}
	ackPQ, err := webhookenvelope.ParseMLDSAPublicKey(first.AckKeyMLDSA65)
	if err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID, second.Origin = "payments-pq-2", "https://recv4.example"
	if second.ConfirmedFingerprint, err = webhookenvelope.FingerprintV2(second.Origin, second.RecipientKey, ackEd, ackPQ, 1); err != nil {
		t.Fatal(err)
	}
	var targets []any
	for _, target := range []config.EncryptedWebhookTarget{first, second} {
		targets = append(targets, map[string]any{
			"id": target.ID, "origin": target.Origin, "protocol": target.Protocol, "generation": target.Generation,
			"recipient_key": target.RecipientKey, "ack_key": target.AckKey, "ack_key_mldsa65": target.AckKeyMLDSA65,
			"timeout_seconds": 5, "max_response_bytes": target.MaxResponseBytes, "confirmed_fingerprint": target.ConfirmedFingerprint,
		})
	}
	registry, err := json.Marshal(map[string]any{
		"instance_id": cfg.InstanceID, "signing_key_file": "signing.pem", "signing_key_file_mldsa65": "signing-mldsa65.pem", "targets": targets,
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"registry.json": registry, "signing.pem": cfg.SigningKeyPEM, "signing-mldsa65.pem": cfg.SigningKeyMLDSA65PEM} {
		if err := os.WriteFile(filepath.Join(f.dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return map[string]string{"HIKYO_ENCRYPTED_WEBHOOK_FILE": filepath.Join(f.dir, "registry.json")}, [2]string{first.Origin, second.Origin}
}

func recordProtocolFloor(t *testing.T, srv *Server, origin string, protocol int) {
	t.Helper()
	var stored int
	queryRow(t, srv, &stored, "INSERT INTO encrypted_webhook_protocol_floors (origin, protocol) VALUES (?, ?) RETURNING protocol", origin, protocol)
}

// The real boot reads the floor from the database.
func TestBootRefusesARegistryBelowTheProtocolFloor(t *testing.T) {
	t.Parallel()
	f := newStrictBootFixture(t)
	env, origins := f.protocol2RegistryEnv(t)
	for _, floor := range []int{2, 3} {
		srv, err := f.boot(t, "", true, env)
		if err != nil {
			t.Fatalf("boot before floor %d: %v", floor, err)
		}
		func() {
			defer serveUntilStopped(t, srv)()
			recordProtocolFloor(t, srv, origins[0], floor)
		}()
	}
	if srv, err := f.boot(t, "", true, env); err == nil || !strings.Contains(err.Error(), "refusing to serve") || !strings.Contains(err.Error(), "payments-pq ("+origins[0]+", protocol 2, needs at least 3)") {
		if srv != nil {
			serveUntilStopped(t, srv)()
		}
		t.Fatalf("boot below the floor = %v", err)
	}
}

// Another replica raised the floor. This one keeps serving, but a change that rebuilds
// its generation is refused. So is one that cannot read the floors.
func TestAManagedChangeBelowTheProtocolFloorKeepsTheServedGeneration(t *testing.T) {
	t.Parallel()
	f := newStrictBootFixture(t)
	env, origins := f.protocol2RegistryEnv(t)
	srv, err := f.boot(t, "", true, env)
	if err != nil {
		t.Fatal(err)
	}
	defer serveUntilStopped(t, srv)()
	served := srv.owner.current.graph
	prepare := func(key, value string) error {
		t.Helper()
		prepared, err := srv.owner.Prepare(t.Context(), ownerCandidate(t, srv, func(values map[string]string) { values[key] = value }))
		if err == nil {
			_ = prepared.Close()
		}
		return err
	}
	const warning = "this node cannot apply managed configuration"
	refused := func(want string, warnings int) {
		t.Helper()
		if err := prepare("HIKYO_ARGON2_TIME", "4"); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("prepare = %v, want %q", err, want)
		}
		f.requireHybridOnly(t, srv)
		if srv.owner.current.graph != served {
			t.Fatal("a refused change replaced the served generation")
		}
		if n := strings.Count(f.logs.String(), warning); n != warnings {
			t.Fatalf("the server log warns %d times, want %d", n, warnings)
		}
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := srv.db.SQLiteWrite().ExecContext(t.Context(), "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Fatal(err)
		}
	}
	if err := prepare("HIKYO_ARGON2_TIME", "4"); err != nil {
		t.Fatalf("the change without a floor: %v", err)
	}
	rename("encrypted_webhook_protocol_floors", "elsewhere")
	refused("read encrypted webhook protocol floors", 0)
	// A change that keeps the generation reads no floor.
	if err := prepare("HIKYO_UPDATE_CHANNEL", "off"); err != nil {
		t.Fatalf("a change of only the update channel: %v", err)
	}
	rename("elsewhere", "encrypted_webhook_protocol_floors")
	// The change itself shows only a code. A node repeats it, but the log need not.
	below := "payments-pq (" + origins[0] + ", protocol 2, needs at least 3)"
	recordProtocolFloor(t, srv, origins[0], 3)
	refused(below, 1)
	refused(below, 1)
	both := below + ", payments-pq-2 (" + origins[1] + ", protocol 2, needs at least 3)"
	recordProtocolFloor(t, srv, origins[1], 3)
	refused(both, 2)
	for _, targets := range []string{below, both} {
		if !strings.Contains(f.logs.String(), "then restart this node\" targets=\""+targets+"\"") {
			t.Fatalf("the server log does not name %s", targets)
		}
	}
}
