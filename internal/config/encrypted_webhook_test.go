package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const encryptedWebhookJSON = `{
  "instance_id": "hikyo-prod",
  "signing_key_file": "signing.pem",
  "targets": [{
    "id": "payments", "origin": "https://recv.example", "recipient_key": "age1x", "ack_key": "ed25519:y",
    "generation": 1, "timeout_seconds": 5, "max_response_bytes": 4096, "confirmed_fingerprint": "sha256:z"
  }]
}`

func TestParseEncryptedWebhookConfigResolvesKeyRelativeToFile(t *testing.T) {
	var asked string
	cfg, err := parseEncryptedWebhookConfig([]byte(encryptedWebhookJSON), "/etc/hikyo", func(p string) ([]byte, error) {
		asked = p
		return []byte("PEM"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if asked != "/etc/hikyo/signing.pem" || string(cfg.SigningKeyPEM) != "PEM" || cfg.InstanceID != "hikyo-prod" {
		t.Fatalf("cfg = %+v asked %q", cfg, asked)
	}
	if got := cfg.Targets[0]; got.Timeout != 5*time.Second || got.MaxResponseBytes != 4096 || got.ConfirmedFingerprint != "sha256:z" {
		t.Fatalf("target = %+v", got)
	}
}

func TestParseEncryptedWebhookConfigFailsClosed(t *testing.T) {
	key := func(string) ([]byte, error) { return []byte("PEM"), nil }
	cases := map[string]string{
		"unknown field":   strings.Replace(encryptedWebhookJSON, `"generation"`, `"callback_url": "https://x", "generation"`, 1),
		"no fingerprint":  strings.Replace(encryptedWebhookJSON, `"sha256:z"`, `""`, 1),
		"long timeout":    strings.Replace(encryptedWebhookJSON, `"timeout_seconds": 5`, `"timeout_seconds": 11`, 1),
		"large response":  strings.Replace(encryptedWebhookJSON, `"max_response_bytes": 4096`, `"max_response_bytes": 65537`, 1),
		"zero generation": strings.Replace(encryptedWebhookJSON, `"generation": 1`, `"generation": 0`, 1),
		"no targets":      `{"instance_id":"i","signing_key_file":"k","targets":[]}`,
		"trailing":        encryptedWebhookJSON + `{}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseEncryptedWebhookConfig([]byte(raw), "/", key); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	dup := strings.Replace(encryptedWebhookJSON, `}]`, `}, {"id": "payments", "origin": "https://other.example", "recipient_key": "a", "ack_key": "b", "generation": 1, "timeout_seconds": 1, "max_response_bytes": 1, "confirmed_fingerprint": "c"}]`, 1)
	if _, err := parseEncryptedWebhookConfig([]byte(dup), "/", key); err == nil {
		t.Fatal("duplicate id accepted")
	}
	if _, err := parseEncryptedWebhookConfig([]byte(encryptedWebhookJSON), "/", func(string) ([]byte, error) { return nil, errors.New("gone") }); err == nil {
		t.Fatal("unreadable key accepted")
	}
}

func TestSigningKeyFileRefusesLooseModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes only")
	}
	path := filepath.Join(t.TempDir(), "k.pem")
	if err := os.WriteFile(path, []byte("PEM"), 0o644); err != nil {
		t.Fatal(err)
	}
	// WriteFile applies the caller's umask. Set the deliberately unsafe fixture
	// mode explicitly so a restrictive runner still exercises the refusal.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readSigningKeyFile(path); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("loose mode accepted: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readSigningKeyFile(path); err != nil || string(got) != "PEM" {
		t.Fatalf("0600 key refused: %v", err)
	}
}

const encryptedWebhookJSONV2 = `{
  "instance_id": "hikyo-prod",
  "signing_key_file": "signing.pem",
  "signing_key_file_mldsa65": "signing-mldsa65.pem",
  "targets": [{
    "id": "payments", "origin": "https://recv.example", "protocol": 2, "recipient_key": "age1pq1x", "ack_key": "ed25519:y",
    "ack_key_mldsa65": "mldsa65:z", "generation": 2, "timeout_seconds": 5, "max_response_bytes": 4096, "confirmed_fingerprint": "swh2-x"
  }]
}`

func TestParseEncryptedWebhookConfigProtocolTwo(t *testing.T) {
	var asked []string
	cfg, err := parseEncryptedWebhookConfig([]byte(encryptedWebhookJSONV2), "/etc/hikyo", func(p string) ([]byte, error) {
		asked = append(asked, p)
		return []byte("PEM:" + filepath.Base(p)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Targets[0]; got.Protocol != 2 || got.AckKeyMLDSA65 != "mldsa65:z" || string(cfg.SigningKeyMLDSA65PEM) != "PEM:signing-mldsa65.pem" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if len(asked) != 2 || asked[1] != "/etc/hikyo/signing-mldsa65.pem" {
		t.Fatalf("key files read = %v", asked)
	}
	// A version 1 file without any v2 member parses as protocol 1 and never
	// reads a second key file.
	v1, err := parseEncryptedWebhookConfig([]byte(encryptedWebhookJSON), "/", func(p string) ([]byte, error) { return []byte("PEM"), nil })
	if err != nil || v1.Targets[0].Protocol != 1 || v1.SigningKeyMLDSA65PEM != nil {
		t.Fatalf("v1 file = %+v, %v", v1, err)
	}
}

func TestParseEncryptedWebhookConfigProtocolTwoFailsClosed(t *testing.T) {
	key := func(string) ([]byte, error) { return []byte("PEM"), nil }
	cases := map[string]string{
		"protocol 4":                        strings.Replace(encryptedWebhookJSONV2, `"protocol": 2`, `"protocol": 4`, 1),
		"v3 without psk_file":               strings.Replace(encryptedWebhookJSONV2, `"protocol": 2`, `"protocol": 3`, 1),
		"psk_file on a v2 target":           strings.Replace(encryptedWebhookJSONV2, `"protocol": 2`, `"protocol": 2, "psk_file": "psk.key"`, 1),
		"protocol 0":                        strings.Replace(encryptedWebhookJSONV2, `"protocol": 2`, `"protocol": 0`, 1),
		"v2 without the ml-dsa ack key":     strings.Replace(encryptedWebhookJSONV2, `"ack_key_mldsa65": "mldsa65:z", `, ``, 1),
		"v2 without the ml-dsa signing key": strings.Replace(encryptedWebhookJSONV2, `"signing_key_file_mldsa65": "signing-mldsa65.pem",`, ``, 1),
		"ml-dsa signing key, no v2 target":  strings.Replace(strings.Replace(encryptedWebhookJSONV2, `"protocol": 2, `, ``, 1), `"ack_key_mldsa65": "mldsa65:z", `, ``, 1),
		"v1 target with an ml-dsa ack key":  strings.Replace(encryptedWebhookJSONV2, `"protocol": 2, `, ``, 1),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseEncryptedWebhookConfig([]byte(raw), "/", key); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if _, err := parseEncryptedWebhookConfig([]byte(encryptedWebhookJSONV2), "/", func(p string) ([]byte, error) {
		if strings.Contains(p, "mldsa65") {
			return nil, errors.New("gone")
		}
		return []byte("PEM"), nil
	}); err == nil {
		t.Fatal("unreadable ML-DSA key accepted")
	}
}

func TestEncryptedWebhookFileEnvAcceptsDeprecatedNameWithWarning(t *testing.T) {
	env := func(k, v string) func(string) string {
		return func(key string) string {
			if key == k {
				return v
			}
			return ""
		}
	}
	var warnings []string
	got, err := getenvDeprecatedAlias(env("HIKYO_SEALED_WEBHOOK_FILE", "/old.json"), "HIKYO_ENCRYPTED_WEBHOOK_FILE", "HIKYO_SEALED_WEBHOOK_FILE", &warnings)
	if err != nil || got != "/old.json" || len(warnings) != 1 || !strings.Contains(warnings[0], "HIKYO_ENCRYPTED_WEBHOOK_FILE") {
		t.Fatalf("old name = %q, %v, %v", got, err, warnings)
	}
	both := func(key string) string {
		return map[string]string{"HIKYO_ENCRYPTED_WEBHOOK_FILE": "/new.json", "HIKYO_SEALED_WEBHOOK_FILE": "/old.json"}[key]
	}
	if _, err := getenvDeprecatedAlias(both, "HIKYO_ENCRYPTED_WEBHOOK_FILE", "HIKYO_SEALED_WEBHOOK_FILE", &warnings); err == nil {
		t.Fatal("conflicting old and new values accepted")
	}
	same := func(key string) string { return "/same.json" }
	if got, err := getenvDeprecatedAlias(same, "HIKYO_ENCRYPTED_WEBHOOK_FILE", "HIKYO_SEALED_WEBHOOK_FILE", &warnings); err != nil || got != "/same.json" {
		t.Fatalf("equal values = %q, %v", got, err)
	}
}

func TestParseEncryptedWebhookConfigProtocolThree(t *testing.T) {
	raw := strings.Replace(encryptedWebhookJSONV2, `"protocol": 2`, `"protocol": 3, "psk_file": "payments.psk"`, 1)
	cfg, err := parseEncryptedWebhookConfig([]byte(raw), "/etc/hikyo", func(p string) ([]byte, error) { return []byte("FILE:" + filepath.Base(p)), nil })
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Targets[0]; got.Protocol != 3 || string(got.PreSharedKey) != "FILE:payments.psk" || cfg.SigningKeyMLDSA65PEM == nil {
		t.Fatalf("cfg = %+v", got.Protocol)
	}
	// An unreadable key file fails the whole load: no earlier protocol is tried.
	_, err = parseEncryptedWebhookConfig([]byte(raw), "/etc/hikyo", func(p string) ([]byte, error) {
		if strings.HasSuffix(p, ".psk") {
			return nil, os.ErrNotExist
		}
		return []byte("PEM"), nil
	})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing pre-shared key file = %v", err)
	}
}

func TestParseEncryptedWebhookConfigReadsCABundle(t *testing.T) {
	dir := t.TempDir()
	key := func(string) ([]byte, error) { return []byte("PEM"), nil }
	raw := []byte(strings.Replace(encryptedWebhookJSONV2, `"protocol": 2`, `"protocol": 2, "ca_bundle_file": "home-ca.pem"`, 1))
	if _, err := parseEncryptedWebhookConfig(raw, dir, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing CA bundle = %v", err)
	}
	unnamed := []byte(strings.Replace(string(raw), "home-ca.pem", "", 1))
	if _, err := parseEncryptedWebhookConfig(unnamed, dir, key); err == nil || !strings.Contains(err.Error(), "names no file") {
		t.Fatalf("empty ca_bundle_file = %v", err)
	}
	for _, content := range []string{"", "CERTIFICATES"} {
		if err := os.WriteFile(filepath.Join(dir, "home-ca.pem"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := parseEncryptedWebhookConfig(raw, dir, key)
		if content == "" {
			// An empty file must not fall back to the system roots.
			if err == nil {
				t.Fatal("empty CA bundle accepted")
			}
			continue
		}
		if err != nil || cfg.Targets[0].CABundlePEM != content {
			t.Fatalf("cfg = %+v, %v", cfg, err)
		}
	}
}
