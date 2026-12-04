package config

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/testutil/pqtls"
)

func TestPostQuantumListenerPairValidation(t *testing.T) {
	classicalCert, classicalKey := managedNodeTestTLS(t)
	pq := pqtls.New(t, pqtls.MLDSA65, pqtls.MLDSA65)
	node := func(extra map[string]string) error {
		values := managedNodeTestValues()
		maps.Copy(values, extra)
		return ValidateManagedNodeValues(values)
	}
	good := map[string]string{
		"HIKYO_TLS_CERT_PEM": classicalCert, "HIKYO_TLS_KEY_PEM": classicalKey,
		"HIKYO_TLS_PQ_CERT_PEM": string(pq.CertPEM), "HIKYO_TLS_PQ_KEY_PEM": string(pq.KeyPEM),
	}
	if err := node(good); err != nil {
		t.Fatalf("valid dual chain: %v", err)
	}
	for name, extra := range map[string]map[string]string{
		"classical pair as PQ":  {"HIKYO_TLS_PQ_CERT_PEM": classicalCert, "HIKYO_TLS_PQ_KEY_PEM": classicalKey},
		"PQ without primary":    {"HIKYO_TLS_CERT_PEM": "", "HIKYO_TLS_KEY_PEM": ""},
		"unpaired PQ cert":      {"HIKYO_TLS_PQ_KEY_PEM": ""},
		"mismatched PQ keypair": {"HIKYO_TLS_PQ_KEY_PEM": classicalKey},
	} {
		values := maps.Clone(good)
		maps.Copy(values, extra)
		maps.DeleteFunc(values, func(_, v string) bool { return v == "" })
		if err := node(values); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}

	paths := map[string]string{}
	for name, content := range map[string]string{
		"HIKYO_TLS_CERT_FILE": classicalCert, "HIKYO_TLS_KEY_FILE": classicalKey,
		"HIKYO_TLS_PQ_CERT_FILE": string(pq.CertPEM), "HIKYO_TLS_PQ_KEY_FILE": string(pq.KeyPEM),
	} {
		paths[name] = filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(paths[name], []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func(omit ...string) error {
		input := maps.Clone(paths)
		for _, name := range omit {
			delete(input, name)
		}
		_, _, err := Load("server", []string{"--dev"}, func(key string) string { return input[key] }, nil)
		return err
	}
	if err := load(); err != nil {
		t.Fatalf("file-configured dual chain: %v", err)
	}
	if load("HIKYO_TLS_PQ_KEY_FILE") == nil || load("HIKYO_TLS_CERT_FILE", "HIKYO_TLS_KEY_FILE") == nil {
		t.Fatal("an incomplete post-quantum file configuration was accepted")
	}
}
