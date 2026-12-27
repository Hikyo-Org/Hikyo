package config

import "testing"

func TestFoldInputIgnoresOnlyWhatTheParserIgnores(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		key, a, b string
		same      bool
	}{
		{"HIKYO_TLS_CERT_PEM", "pem\n", "pem", true},
		{"HIKYO_TRUSTED_PROXY_CIDRS", "10.0.0.0/8, 192.168.0.0/16", "192.168.0.0/16,10.0.0.0/8", true},
		{"HIKYO_MAIL_ALLOWED_CIDRS", "10.1.2.3/8", "10.0.0.0/8", true},
		{"HIKYO_MAIL_ALLOWED_CIDRS", "10.0.0.0/8,10.0.0.0/8", "10.0.0.0/8", true},
		{"HIKYO_BACKUP_DIR", "/backups ", "/backups", false},
		{"HIKYO_MAIL_PASSWORD", "a,b", "b,a", false},
		{"HIKYO_MAIL_PASSWORD", "t", "1", false},
	} {
		if got := foldInput(c.key, c.a) == foldInput(c.key, c.b); got != c.same {
			t.Errorf("%s: %q and %q same = %t, want %t", c.key, c.a, c.b, got, c.same)
		}
	}
}

func TestSameParsedIgnoresEgressPrefixOrderAndRepeats(t *testing.T) {
	t.Parallel()
	base := &Config{Dev: true, Store: Datastore{Engine: EnginePostgres}}
	const key = "HIKYO_ADAPTER_EGRESS_POLICY_JSON"
	managed := map[string]string{
		"HIKYO_LISTEN": "127.0.0.1:8080", "HIKYO_OPERATIONAL_LISTEN": "127.0.0.1:8081", "HIKYO_ADMISSION_BUDGET_MIB": "272",
		key: `{"https://adapter.example":["10.0.0.0/8","192.168.0.0/16"]}`,
	}
	parse := func(values map[string]string) (*Config, error) { return parseManagedNodeValues(base, values) }
	if _, err := parse(managed); err != nil {
		t.Fatal(err)
	}
	if !sameParsed(key, `{"https://adapter.example":["192.168.0.0/16","10.0.0.0/8","10.0.0.0/8"]}`, managed, parse) {
		t.Error("reordered and repeated prefixes differ")
	}
	if sameParsed(key, `{"https://adapter.example":["10.0.0.0/8"]}`, managed, parse) {
		t.Error("a narrowed policy is the same")
	}
}
