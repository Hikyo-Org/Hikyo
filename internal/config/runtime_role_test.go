package config

import (
	"strings"
	"testing"
)

func TestRuntimeRoleDSN(t *testing.T) {
	const owner, runtime = "postgres://owner:pw@localhost/hikyo", "postgres://server:pw@localhost/hikyo"
	load := func(values map[string]string) (*Config, error) {
		cfg, _, err := LoadBootstrap("migrate", nil, func(key string) string { return values[key] }, nil)
		return cfg, err
	}
	cfg, err := load(map[string]string{"HIKYO_DB": owner, "HIKYO_DB_RUNTIME": runtime, "HIKYO_AUDIT_ACCESS_RETAIN_DAYS": "30"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Store.DSN != owner || cfg.Store.RuntimeDSN != runtime {
		t.Fatalf("DSNs = %q, %q", cfg.Store.DSN, cfg.Store.RuntimeDSN)
	}
	// The bootstrap load defers owner settings, so the minimum must still come from the environment.
	if access, security, err := cfg.HostAuditRetention(); err != nil || access != 30 || security != 365 {
		t.Fatalf("host retention = %d, %d, %v; want 30, 365", access, security, err)
	}
	for name, values := range map[string]map[string]string{
		"sqlite owner":   {"HIKYO_DB": "sqlite:/tmp/x.db", "HIKYO_DB_RUNTIME": runtime},
		"sqlite runtime": {"HIKYO_DB": owner, "HIKYO_DB_RUNTIME": "sqlite:/tmp/x.db"},
		"plaintext host": {"HIKYO_DB": owner, "HIKYO_DB_RUNTIME": "postgres://server:pw@db.example/hikyo"},
	} {
		if _, err := load(values); err == nil || !strings.Contains(err.Error(), "HIKYO_DB_RUNTIME") || strings.Contains(err.Error(), "server:pw") {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}
