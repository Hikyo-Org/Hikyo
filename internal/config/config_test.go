package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func env(pairs ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		m[pairs[i]] = pairs[i+1]
	}
	return func(k string) string { return m[k] }
}

func environFrom(pairs ...string) []string {
	var out []string
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, pairs[i]+"="+pairs[i+1])
	}
	return out
}

func TestServerWithoutDatastoreRefuses(t *testing.T) {
	_, _, err := Load("server", nil, env(), nil)
	if err == nil {
		t.Fatal("production start without explicit datastore config must refuse")
	}
	if !strings.Contains(err.Error(), "HIKYO_DB") {
		t.Fatalf("error should name HIKYO_DB, got: %v", err)
	}
}

func TestDevBootsZeroConfigSQLite(t *testing.T) {
	cfg, _, err := Load("server", []string{"--dev"}, env(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Store.Engine != EngineSQLite {
		t.Fatalf("engine = %q, want sqlite", cfg.Store.Engine)
	}
	if cfg.Store.Path == "" {
		t.Fatal("dev sqlite path must be set")
	}
	if !cfg.Dev {
		t.Fatal("Dev flag not set")
	}
}

func TestExplicitSQLiteDSN(t *testing.T) {
	cfg, _, err := Load("server", nil, env("HIKYO_DB", "sqlite:/data/hikyo.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Store.Engine != EngineSQLite || cfg.Store.Path != "/data/hikyo.db" {
		t.Fatalf("got %+v", cfg.Store)
	}
}

func TestSQLiteDSNEmptyPathRefuses(t *testing.T) {
	_, _, err := Load("server", nil, env("HIKYO_DB", "sqlite:"), nil)
	if err == nil {
		t.Fatal("empty sqlite path must refuse")
	}
}

func TestPostgresLoopbackAllowed(t *testing.T) {
	for _, dsn := range []string{
		"postgres://u:p@localhost:5432/hikyo",
		"postgres://u:p@127.0.0.1/hikyo",
		"postgresql://u:p@[::1]/hikyo",
	} {
		cfg, _, err := Load("server", nil, env("HIKYO_DB", dsn), nil)
		if err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		if cfg.Store.Engine != EnginePostgres {
			t.Fatalf("%s: engine %q", dsn, cfg.Store.Engine)
		}
	}
}

func TestPostgresPoolMaxConfig(t *testing.T) {
	cfg, warnings, err := Load("server", nil,
		env("HIKYO_DB", "postgres://u:p@localhost/hikyo", "HIKYO_PG_POOL_MAX", "17"),
		environFrom("HIKYO_DB", "postgres://u:p@localhost/hikyo", "HIKYO_PG_POOL_MAX", "17"))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("configured pool maximum must be recognized, got warnings %v", warnings)
	}
	if cfg.Store.PostgresPoolMax != 17 {
		t.Fatalf("PostgresPoolMax = %d, want 17", cfg.Store.PostgresPoolMax)
	}
}

func TestPostgresPoolMaxInvalidValuesRefuse(t *testing.T) {
	for _, value := range []string{"0", "-1", "2147483648", "many"} {
		t.Run(value, func(t *testing.T) {
			_, _, err := Load("server", nil,
				env("HIKYO_DB", "postgres://u:p@localhost/hikyo", "HIKYO_PG_POOL_MAX", value), nil)
			if err == nil || !strings.Contains(err.Error(), "HIKYO_PG_POOL_MAX") {
				t.Fatalf("HIKYO_PG_POOL_MAX=%q error = %v, want named refusal", value, err)
			}
		})
	}
}

func TestPostgresPoolMaxRefusedForSQLite(t *testing.T) {
	_, _, err := Load("server", nil,
		env("HIKYO_DB", "sqlite:/data/hikyo.db", "HIKYO_PG_POOL_MAX", "8"), nil)
	if err == nil || !strings.Contains(err.Error(), "requires a PostgreSQL datastore") {
		t.Fatalf("SQLite with HIKYO_PG_POOL_MAX error = %v, want backend mismatch refusal", err)
	}
}

func TestPostgresRemotePlaintextRefuses(t *testing.T) {
	for _, dsn := range []string{
		"postgres://u:p@db.example.com/hikyo",
		"postgres://u:p@db.example.com/hikyo?sslmode=disable",
		"postgres://u:p@10.0.0.5/hikyo?sslmode=prefer",
	} {
		_, _, err := Load("server", nil, env("HIKYO_DB", dsn), nil)
		if err == nil {
			t.Fatalf("%s: remote postgres without verified TLS must refuse", dsn)
		}
	}
}

func TestPostgresRemoteVerifiedTLSAllowed(t *testing.T) {
	dsn := "postgres://u:p@db.example.com/hikyo?sslmode=verify-full"
	if _, _, err := Load("server", nil, env("HIKYO_DB", dsn), nil); err != nil {
		t.Fatalf("%s: %v", dsn, err)
	}
}

func TestPostgresRemoteCAOnlyTLSRefused(t *testing.T) {
	dsn := "postgres://u:p@db.example.com/hikyo?sslmode=verify-ca"
	if _, _, err := Load("server", nil, env("HIKYO_DB", dsn), nil); err == nil {
		t.Fatalf("%s: CA-only verification without hostname binding must refuse", dsn)
	}
}

func TestPostgresHostParamCannotBypassTLSCheck(t *testing.T) {
	for _, dsn := range []string{
		// libpq-style host param
		"postgres:///hikyo?host=remote.example.com",
		// empty authority + host param
		"postgres://u:p@/hikyo?host=10.0.0.5&sslmode=prefer",
		// no host at all (implicit PGHOST)
		"postgres:///hikyo",
		"postgres://u:p@localhost/hikyo?host=remote.example.com", // conflicting hosts
		"postgres:///hikyo?host=a,b",                             // multi-host
	} {
		if _, _, err := Load("server", nil, env("HIKYO_DB", dsn), nil); err == nil {
			t.Errorf("%s: must refuse", dsn)
		}
	}
	// Socket path via host param stays allowed.
	if _, _, err := Load("server", nil, env("HIKYO_DB", "postgres:///hikyo?host=/var/run/postgresql"), nil); err != nil {
		t.Errorf("socket host param: %v", err)
	}
}

func TestRolloutPostgresDSNUsesStartupValidation(t *testing.T) {
	for _, raw := range []string{
		"host=localhost dbname=hikyo sslmode=disable",
		"postgres:///hikyo",
		"postgres://u:p@db.example.com/hikyo?sslmode=disable",
	} {
		if err := ValidatePostgresDSN(raw); err == nil {
			t.Errorf("ValidatePostgresDSN(%q) accepted a descriptor startup rejects", raw)
		}
	}
	if err := ValidatePostgresDSN("postgres://u:p@localhost/hikyo"); err != nil {
		t.Fatalf("startup-compatible DSN refused: %v", err)
	}
}

func TestUnknownEngineRefuses(t *testing.T) {
	_, _, err := Load("server", nil, env("HIKYO_DB", "mysql://u@localhost/db"), nil)
	if err == nil {
		t.Fatal("unknown datastore scheme must refuse")
	}
}

func TestErrorsNeverEchoCredentials(t *testing.T) {
	const secret = "hunter2sentinel"
	for _, dsn := range []string{
		"mysql://user:" + secret + "@db.example.com/db",  // unsupported scheme
		"postgres://user:" + secret + "@db\x7f.bad/db",   // url.Parse failure
		"postgres://user:" + secret + "@db.example.com/", // TLS refusal
	} {
		_, _, err := Load("server", nil, env("HIKYO_DB", dsn), nil)
		if err == nil {
			t.Fatalf("%q: expected refusal", dsn)
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks credentials: %v", err)
		}
	}
}

func TestPositionalArgumentsRefused(t *testing.T) {
	for _, sub := range []string{"server", "migrate"} {
		_, _, err := Load(sub, []string{"--dev", "typo"}, env(), nil)
		if err == nil {
			t.Errorf("%s: stray positional argument must refuse", sub)
		}
	}
}

func TestUnknownHikyoKeysWarn(t *testing.T) {
	_, warnings, err := Load("server", []string{"--dev"}, env(), environFrom("HIKYO_TYPO", "x", "HIKYO_DB", ""))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range warnings {
		if strings.Contains(w, "HIKYO_TYPO") {
			found = true
		}
	}
	if !found {
		t.Fatalf("unknown HIKYO_ key must warn, got %v", warnings)
	}
}

func TestAutoMigrateDefaultOnAndDisable(t *testing.T) {
	cfg, _, err := Load("server", []string{"--dev"}, env(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AutoMigrate {
		t.Fatal("auto-migrate must default on")
	}
	cfg, _, err = Load("server", []string{"--dev", "--auto-migrate=false"}, env(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AutoMigrate {
		t.Fatal("--auto-migrate=false must disable")
	}
}

func TestListenPrecedenceFlagOverEnv(t *testing.T) {
	cfg, _, err := Load("server", []string{"--dev", "--listen", "127.0.0.1:9999"}, env("HIKYO_LISTEN", "127.0.0.1:8888"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:9999" {
		t.Fatalf("listen = %q", cfg.Listen)
	}
	cfg, _, err = Load("server", []string{"--dev"}, env("HIKYO_LISTEN", "127.0.0.1:8888"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:8888" {
		t.Fatalf("listen = %q", cfg.Listen)
	}
}

func TestNonLoopbackListenRequiresTrustedProxyCIDRs(t *testing.T) {
	_, _, err := Load("server", []string{"--dev", "--listen", "0.0.0.0:8080"}, env(), nil)
	if err == nil || !strings.Contains(err.Error(), "HIKYO_TRUSTED_PROXY_CIDRS") {
		t.Fatalf("non-loopback plaintext listen must refuse without trusted proxies, got %v", err)
	}

	cfg, warnings, err := Load("server", []string{"--dev", "--listen", "0.0.0.0:8080"},
		env("HIKYO_TRUSTED_PROXY_CIDRS", "10.42.0.0/16,fd00:42::/64"),
		environFrom("HIKYO_TRUSTED_PROXY_CIDRS", "10.42.0.0/16,fd00:42::/64"))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("trusted proxy setting must be recognized, got warnings %v", warnings)
	}
	if len(cfg.TrustedProxyCIDRs) != 2 {
		t.Fatalf("trusted proxy CIDRs = %v", cfg.TrustedProxyCIDRs)
	}

	_, _, err = Load("server", []string{"--dev", "--listen", "0.0.0.0:8080"},
		env("HIKYO_TRUSTED_PROXY_CIDRS", "not-a-cidr"), nil)
	if err == nil || !strings.Contains(err.Error(), "invalid CIDR") {
		t.Fatalf("invalid trusted proxy CIDR must refuse, got %v", err)
	}
}

func TestNativeTLSConfigIsFailClosedAndSetsHTTPSOrigin(t *testing.T) {
	certPath, keyPath := "tls.crt", "tls.key"
	base := []string{
		"HIKYO_TLS_CERT_FILE", certPath,
		"HIKYO_TLS_KEY_FILE", keyPath,
	}
	cfg, warnings, err := Load("server", []string{"--dev", "--listen", "0.0.0.0:8443"}, env(base...), environFrom(base...))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
	if cfg.ExternalOrigin != "https://localhost:8443" {
		t.Fatalf("ExternalOrigin = %q, want https scheme", cfg.ExternalOrigin)
	}
	if cfg.OperationalListen != "127.0.0.1:8081" {
		t.Fatalf("OperationalListen = %q", cfg.OperationalListen)
	}

	for _, missing := range []string{"cert", "key"} {
		var pairs []string
		if missing == "cert" {
			pairs = []string{"HIKYO_TLS_KEY_FILE", keyPath}
		} else {
			pairs = []string{"HIKYO_TLS_CERT_FILE", certPath}
		}
		if _, _, err := Load("server", []string{"--dev"}, env(pairs...), nil); err == nil || !strings.Contains(err.Error(), "configured together") {
			t.Errorf("missing %s: err = %v", missing, err)
		}
	}
}

func TestExternalOriginMustBeCanonicalAndCannotContainCredentials(t *testing.T) {
	for _, origin := range []string{
		"https://user:password@hikyo.example.com",
		"https://hikyo.example.com/path",
		"https://hikyo.example.com?token=secret",
		"https://hikyo.example.com#fragment",
		"https://hikyo.example.com?",
		"https://:443",
		"ftp://hikyo.example.com",
	} {
		t.Run(origin, func(t *testing.T) {
			_, _, err := Load("server", nil, env(
				"HIKYO_DB", "sqlite:/data/hikyo.db",
				"HIKYO_EXTERNAL_ORIGIN", origin,
			), nil)
			if err == nil || !strings.Contains(err.Error(), "HIKYO_EXTERNAL_ORIGIN") {
				t.Fatalf("Load() error = %v, want HIKYO_EXTERNAL_ORIGIN refusal", err)
			}
		})
	}
}

func TestListenDerivedOriginUsesLocalHostnameWithoutChangingBinding(t *testing.T) {
	for _, listen := range []string{"127.0.0.1:8090", "0.0.0.0:8090", "[::1]:8090", "[::]:8090", "[::ffff:127.0.0.1]:8090", ":8090"} {
		for _, tls := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/tls=%t", listen, tls), func(t *testing.T) {
				pairs := []string{"HIKYO_TRUSTED_PROXY_CIDRS", "10.42.0.0/16"}
				scheme := "http"
				if tls {
					pairs = append(pairs, "HIKYO_TLS_CERT_FILE", "tls.crt", "HIKYO_TLS_KEY_FILE", "tls.key")
					scheme = "https"
				}
				cfg, _, err := Load("server", []string{"--dev", "--listen", listen}, env(pairs...), nil)
				if err != nil {
					t.Fatal(err)
				}
				if cfg.Listen != listen || cfg.ExternalOrigin != scheme+"://localhost:8090" || cfg.ExternalOriginExplicit {
					t.Fatalf("Listen=%q ExternalOrigin=%q explicit=%t", cfg.Listen, cfg.ExternalOrigin, cfg.ExternalOriginExplicit)
				}
			})
		}
	}
}

func TestLoopbackAliasRequiresAnExplicitHostnameOrigin(t *testing.T) {
	for _, listen := range []string{"127.0.0.2:8090", "[::ffff:127.0.0.2]:8090"} {
		t.Run(listen, func(t *testing.T) {
			_, _, err := Load("server", []string{"--dev", "--listen", listen}, env(), nil)
			if err == nil || !strings.Contains(err.Error(), "HIKYO_EXTERNAL_ORIGIN") || !strings.Contains(err.Error(), "hostname") {
				t.Fatalf("a loopback alias cannot infer localhost, got %v", err)
			}
			const origin = "http://hikyo-loopback.example.test:8090"
			cfg, _, err := Load("server", []string{"--dev", "--listen", listen}, env("HIKYO_EXTERNAL_ORIGIN", origin), nil)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Listen != listen || cfg.ExternalOrigin != origin || !cfg.ExternalOriginExplicit {
				t.Fatalf("Listen=%q ExternalOrigin=%q explicit=%t", cfg.Listen, cfg.ExternalOrigin, cfg.ExternalOriginExplicit)
			}
		})
	}
}

func TestExternalHostnameOriginIsPreserved(t *testing.T) {
	for _, origin := range []string{"http://localhost:4310", "https://hikyo.example.com", "https://hikyo.example.com:9443"} {
		t.Run(origin, func(t *testing.T) {
			cfg, _, err := Load("server", []string{"--dev"}, env("HIKYO_EXTERNAL_ORIGIN", origin), nil)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.ExternalOrigin != origin || !cfg.ExternalOriginExplicit || cfg.Listen != "127.0.0.1:8080" {
				t.Fatalf("Listen=%q ExternalOrigin=%q explicit=%t", cfg.Listen, cfg.ExternalOrigin, cfg.ExternalOriginExplicit)
			}
		})
	}
}

func TestNonlocalListenRequiresAHostnameOrigin(t *testing.T) {
	pairs := []string{"HIKYO_DB", "sqlite:/data/hikyo.db", "HIKYO_TRUSTED_PROXY_CIDRS", "192.0.2.0/24"}
	if _, _, err := Load("server", []string{"--listen", "192.0.2.5:8090"}, env(pairs...), nil); err == nil || !strings.Contains(err.Error(), "hostname") {
		t.Fatalf("an inferred nonlocal IP origin must require operator configuration, got %v", err)
	}
	for _, explicit := range []bool{false, true} {
		originPairs := append([]string{}, pairs...)
		if explicit {
			originPairs = append(originPairs, "HIKYO_EXTERNAL_ORIGIN", "https://public.example.com:9443")
		}
		cfg, _, err := Load("server", []string{"--listen", "hikyo.example.com:8090"}, env(originPairs...), nil)
		if err != nil {
			t.Fatal(err)
		}
		want := "http://hikyo.example.com:8090"
		if explicit {
			want = "https://public.example.com:9443"
		}
		if cfg.Listen != "hikyo.example.com:8090" || cfg.ExternalOrigin != want || cfg.ExternalOriginExplicit != explicit {
			t.Fatalf("Listen=%q ExternalOrigin=%q explicit=%t", cfg.Listen, cfg.ExternalOrigin, cfg.ExternalOriginExplicit)
		}
	}
}

func TestServerIPOriginsRefuseWithHostnameMigrationGuidance(t *testing.T) {
	for _, origin := range []string{"http://127.0.0.1:8080", "https://192.0.2.1", "https://0.0.0.0:8443", "http://[::1]:8080", "https://[::]", "https://[::ffff:127.0.0.1]", "http://127.1:8080", "http://2130706433:8080", "http://0x7f000001:8080", "http://127.0.0.1.:8080"} {
		t.Run(origin, func(t *testing.T) {
			for _, args := range [][]string{nil, {"--dev"}} {
				_, _, err := Load("server", args, env("HIKYO_DB", "sqlite:/data/hikyo.db", "HIKYO_EXTERNAL_ORIGIN", origin), nil)
				if err == nil || !strings.Contains(err.Error(), "HIKYO_EXTERNAL_ORIGIN") || !strings.Contains(err.Error(), "hostname") || !strings.Contains(err.Error(), "http://localhost:PORT") {
					t.Fatalf("origin %q args=%v: expected actionable hostname refusal, got %v", origin, args, err)
				}
			}
		})
	}
	// Offline commands do not construct a WebAuthn relying party. An old
	// server origin must not prevent an operator from maintaining its datastore.
	for _, command := range []string{"admin", "migrate", "backup"} {
		cfg, _, err := Load(command, nil, env("HIKYO_DB", "sqlite:/data/hikyo.db", "HIKYO_EXTERNAL_ORIGIN", "http://127.0.0.1:8080"), nil)
		if err != nil || cfg.ExternalOrigin != "http://127.0.0.1:8080" {
			t.Fatalf("%s: cfg=%+v error=%v", command, cfg, err)
		}
	}
}

// A listen-derived origin is not an explicit public origin (#606,
// `no-public-origin`): only an operator-supplied value counts.
func TestExternalOriginExplicitness(t *testing.T) {
	derived, _, err := Load("server", nil, env("HIKYO_DB", "sqlite:/data/hikyo.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if derived.ExternalOrigin != "http://localhost:8080" || derived.ExternalOriginExplicit {
		t.Fatalf("derived origin %q explicit=%t, want a local hostname default that is not explicit", derived.ExternalOrigin, derived.ExternalOriginExplicit)
	}
	if _, ok := derived.ManagedOwnerValues()["HIKYO_EXTERNAL_ORIGIN"]; ok {
		t.Fatal("an inferred local hostname must not become an explicit managed public origin")
	}
	explicit, _, err := Load("server", nil, env(
		"HIKYO_DB", "sqlite:/data/hikyo.db",
		"HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com",
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !explicit.ExternalOriginExplicit {
		t.Fatal("an operator-supplied HIKYO_EXTERNAL_ORIGIN is explicit")
	}
}

func TestMCPIsFeatureGatedAndRequiresItsPinnedPublicOriginProfile(t *testing.T) {
	base := []string{"HIKYO_DB", "sqlite:/data/hikyo.db"}

	disabled, warnings, err := Load("server", nil, env(base...), environFrom(base...))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
	if disabled.MCPEnabled {
		t.Fatal("MCP enabled without HIKYO_MCP_ENABLED")
	}

	enabled, warnings, err := Load("server", nil, env(append(base,
		"HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com",
		"HIKYO_MCP_ENABLED", "true",
		"HIKYO_MCP_ALLOWED_ORIGINS", "https://assistant.example.com,http://localhost:4310",
	)...), environFrom(
		"HIKYO_MCP_ENABLED", "true",
		"HIKYO_MCP_ALLOWED_ORIGINS", "https://assistant.example.com,http://localhost:4310",
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("MCP settings must be recognized, got warnings %v", warnings)
	}
	if !enabled.MCPEnabled {
		t.Fatal("HIKYO_MCP_ENABLED=true did not enable MCP")
	}
	if enabled.MCPWriteEnabled {
		t.Fatal("MCP write surface enabled without HIKYO_MCP_WRITE_ENABLED")
	}
	withWrite, _, err := Load("server", nil, env(append(base,
		"HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com",
		"HIKYO_MCP_ENABLED", "true",
		"HIKYO_MCP_WRITE_ENABLED", "true",
	)...), environFrom("HIKYO_MCP_ENABLED", "true", "HIKYO_MCP_WRITE_ENABLED", "true"))
	if err != nil {
		t.Fatal(err)
	}
	if !withWrite.MCPWriteEnabled {
		t.Fatal("HIKYO_MCP_WRITE_ENABLED=true did not enable the MCP write surface")
	}
	if withWrite.ManagedOwnerValues()["HIKYO_MCP_WRITE_ENABLED"] != "true" {
		t.Fatal("managed owner export omits HIKYO_MCP_WRITE_ENABLED")
	}
	wantOrigins := []string{"https://assistant.example.com", "http://localhost:4310"}
	if !slices.Equal(enabled.MCPAllowedOrigins, wantOrigins) {
		t.Fatalf("MCPAllowedOrigins = %v, want %v", enabled.MCPAllowedOrigins, wantOrigins)
	}

	for _, tc := range []struct {
		name string
		args []string
		env  []string
		want string
	}{
		{
			name: "malformed enable",
			env:  append(base, "HIKYO_MCP_ENABLED", "sometimes"),
			want: "HIKYO_MCP_ENABLED",
		},
		{
			name: "production plaintext",
			env: append(base,
				"HIKYO_EXTERNAL_ORIGIN", "http://localhost:8080",
				"HIKYO_MCP_ENABLED", "true"),
			want: "requires an https HIKYO_EXTERNAL_ORIGIN",
		},
		{
			name: "development public plaintext",
			args: []string{"--dev"},
			env: []string{
				"HIKYO_EXTERNAL_ORIGIN", "http://hikyo.example.com",
				"HIKYO_MCP_ENABLED", "true",
			},
			want: "loopback",
		},
		{
			name: "wildcard origin",
			env: append(base,
				"HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com",
				"HIKYO_MCP_ENABLED", "true",
				"HIKYO_MCP_ALLOWED_ORIGINS", "*"),
			want: "HIKYO_MCP_ALLOWED_ORIGINS",
		},
		{
			name: "unused allowlist",
			env: append(base,
				"HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com",
				"HIKYO_MCP_ALLOWED_ORIGINS", "https://assistant.example.com"),
			want: "HIKYO_MCP_ENABLED",
		},
		{
			name: "malformed write enable",
			env: append(base,
				"HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com",
				"HIKYO_MCP_ENABLED", "true",
				"HIKYO_MCP_WRITE_ENABLED", "sometimes"),
			want: "HIKYO_MCP_WRITE_ENABLED",
		},
		{
			name: "write surface without the read transport",
			env: append(base,
				"HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com",
				"HIKYO_MCP_WRITE_ENABLED", "true"),
			want: "HIKYO_MCP_WRITE_ENABLED requires HIKYO_MCP_ENABLED=true",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := Load("server", tc.args, env(tc.env...), environFrom(tc.env...))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}

	dev, _, err := Load("server", []string{"--dev"}, env("HIKYO_MCP_ENABLED", "true"), nil)
	if err != nil {
		t.Fatalf("development loopback MCP was refused: %v", err)
	}
	if !dev.MCPEnabled {
		t.Fatal("development loopback MCP was not enabled")
	}
}

func TestListenTransportMatrix(t *testing.T) {
	certPath, keyPath := "tls.crt", "tls.key"
	for _, listen := range []struct {
		name        string
		address     string
		nonLoopback bool
	}{
		{"loopback", "127.0.0.1:9443", false},
		{"non-loopback", "0.0.0.0:9443", true},
	} {
		for _, transport := range []struct {
			name  string
			pairs []string
		}{
			{"neither", nil},
			{"proxy", []string{"HIKYO_TRUSTED_PROXY_CIDRS", "10.42.0.0/16"}},
			{"tls", []string{"HIKYO_TLS_CERT_FILE", certPath, "HIKYO_TLS_KEY_FILE", keyPath}},
			{"both", []string{"HIKYO_TRUSTED_PROXY_CIDRS", "10.42.0.0/16", "HIKYO_TLS_CERT_FILE", certPath, "HIKYO_TLS_KEY_FILE", keyPath}},
		} {
			t.Run(listen.name+"/"+transport.name, func(t *testing.T) {
				_, _, err := Load("server", []string{"--dev", "--listen", listen.address}, env(transport.pairs...), nil)
				wantError := listen.nonLoopback && transport.name == "neither"
				if (err != nil) != wantError {
					t.Fatalf("Load error = %v, wantError %t", err, wantError)
				}
			})
		}
	}
}

func TestOperationalListenMustDifferFromPublic(t *testing.T) {
	_, _, err := Load("server", []string{"--dev", "--listen", "127.0.0.1:9000", "--operational-listen", "127.0.0.1:9000"}, env(), nil)
	if err == nil || !strings.Contains(err.Error(), "must differ") {
		t.Fatalf("equal public and operational listeners: err = %v", err)
	}
}

func TestCLISocketIsAbsoluteCanonicalBootstrapConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hikyo.sock")
	cfg, _, err := Load("server", []string{"--dev", "--cli-socket", path}, env(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CLISocket != path {
		t.Fatalf("CLISocket = %q, want %q", cfg.CLISocket, path)
	}
	if _, _, err := Load("server", []string{"--dev"}, env("HIKYO_CLI_SOCKET", "relative.sock"), nil); err == nil || !strings.Contains(err.Error(), "absolute canonical") {
		t.Fatalf("relative socket error = %v", err)
	}
}

func TestSecurityMaintenanceStatusFileIsOptionalAbsoluteCanonicalPath(t *testing.T) {
	cfg, _, err := Load("server", []string{"--dev"}, env(), nil)
	if err != nil {
		t.Fatalf("unset: %v", err)
	}
	if cfg.SecurityMaintenanceStatusFile != "" {
		t.Fatalf("unset: file = %q", cfg.SecurityMaintenanceStatusFile)
	}
	path := filepath.Join(t.TempDir(), "status.json")
	cfg, _, err = Load("server", []string{"--dev"}, env("HIKYO_SECURITY_MAINTENANCE_STATUS_FILE", path), nil)
	if err != nil {
		t.Fatalf("absolute: %v", err)
	}
	if cfg.SecurityMaintenanceStatusFile != path {
		t.Fatalf("absolute: file = %q, want %q", cfg.SecurityMaintenanceStatusFile, path)
	}
	for _, bad := range []string{"status.json", "/run/../status.json", "/run//status.json"} {
		if _, _, err := Load("server", []string{"--dev"}, env("HIKYO_SECURITY_MAINTENANCE_STATUS_FILE", bad), nil); err == nil || !strings.Contains(err.Error(), "absolute canonical") {
			t.Fatalf("%q: err = %v", bad, err)
		}
	}
}

// The per-IP pre-auth allowance is a security ceiling. It is overridable for
// exactly one traffic shape — a test harness driving every login of every flow
// from one loopback address — and the override is fail-closed twice: a
// production server refuses to start when it is set at all, and a malformed
// value is an error rather than a quiet fallback to the default.
func TestDevAdmissionOverrideIsRefusedOutsideDevMode(t *testing.T) {
	_, _, err := Load("server", nil,
		env("HIKYO_DB", "sqlite:x.db", "HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE", "200"), nil)
	if err == nil {
		t.Fatal("a production server accepted a development-only admission override")
	}
	if !strings.Contains(err.Error(), "development-mode override") {
		t.Fatalf("error should say why it is refused, got: %v", err)
	}
}

func TestDevAdmissionOverrideAppliesInDevMode(t *testing.T) {
	cfg, _, err := Load("server", []string{"--dev"},
		env("HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE", "200"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DevAdmissionPerIPPerMinute != 200 {
		t.Fatalf("override = %d, want 200", cfg.DevAdmissionPerIPPerMinute)
	}
}

func TestAdapterEgressPolicyIsOriginScopedAndCanonical(t *testing.T) {
	path := filepath.Join(t.TempDir(), "adapter-egress.json")
	if err := os.WriteFile(path, []byte(`{"https://git.internal.example":["10.42.0.0/16","fd00:42::/64"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings, err := Load("server", []string{"--dev"},
		env("HIKYO_ADAPTER_EGRESS_POLICY_FILE", path),
		environFrom("HIKYO_ADAPTER_EGRESS_POLICY_FILE", path))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("policy key must be recognized: %v", warnings)
	}
	prefixes := cfg.AdapterEgressPolicy["https://git.internal.example"]
	if len(prefixes) != 2 || prefixes[0].String() != "10.42.0.0/16" || prefixes[1].String() != "fd00:42::/64" {
		t.Fatalf("policy = %#v", cfg.AdapterEgressPolicy)
	}
}

func TestAdapterEgressPolicyRefusesNonCanonicalOriginAndMalformedCIDR(t *testing.T) {
	for name, body := range map[string]string{
		"path":  `{"https://git.internal.example/api":["10.0.0.0/8"]}`,
		"slash": `{"https://git.internal.example/":["10.0.0.0/8"]}`,
		"http":  `{"http://git.internal.example":["10.0.0.0/8"]}`,
		"cidr":  `{"https://git.internal.example":["not-a-cidr"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "policy.json")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err := Load("server", []string{"--dev"}, env("HIKYO_ADAPTER_EGRESS_POLICY_FILE", path), nil)
			if err == nil || !strings.Contains(err.Error(), "HIKYO_ADAPTER_EGRESS_POLICY_FILE") {
				t.Fatalf("Load() = %v, want named refusal", err)
			}
		})
	}
}

func TestDevAdmissionOverrideRefusesNonsense(t *testing.T) {
	for _, raw := range []string{"0", "-1", "lots", "10.5"} {
		if _, _, err := Load("server", []string{"--dev"},
			env("HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE", raw), nil); err == nil {
			t.Fatalf("%q was accepted as an allowance", raw)
		}
	}
}

func TestAdmissionOverrideUnsetLeavesTheDefault(t *testing.T) {
	cfg, _, err := Load("server", []string{"--dev"}, env(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DevAdmissionPerIPPerMinute != 0 {
		t.Fatalf("override = %d, want 0 (meaning: the locked default)", cfg.DevAdmissionPerIPPerMinute)
	}
}

func TestDevServiceBudgetDisableIsRefusedOutsideDevMode(t *testing.T) {
	_, _, err := Load("server", nil,
		env("HIKYO_DB", "sqlite:x.db", "HIKYO_DEV_SERVICE_BUDGETS_DISABLED", "true"), nil)
	if err == nil {
		t.Fatal("a production server accepted a development-only service-budget override")
	}
	if !strings.Contains(err.Error(), "development-mode override") {
		t.Fatalf("error should say why it is refused, got: %v", err)
	}
}

func TestDevServiceBudgetDisableAppliesInDevMode(t *testing.T) {
	cfg, _, err := Load("server", []string{"--dev"},
		env("HIKYO_DEV_SERVICE_BUDGETS_DISABLED", "true"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.DevServiceBudgetsDisabled {
		t.Fatal("development service budgets remain enabled")
	}
}

func TestDevAdapterFakeProviderRefusedOutsideDev(t *testing.T) {
	_, _, err := Load("server", nil,
		env("HIKYO_DB", "sqlite:x.db", "HIKYO_DEV_ADAPTER_FAKE_PROVIDER", "true"), nil)
	if err == nil {
		t.Fatal("a production server accepted the development-only fake adapter provider")
	}
	if !strings.Contains(err.Error(), "development-mode override") {
		t.Fatalf("error should say why it is refused, got: %v", err)
	}
	if _, _, err := Load("server", []string{"--dev"},
		env("HIKYO_DEV_ADAPTER_FAKE_PROVIDER", "sometimes"), nil); err == nil {
		t.Fatal("a non-boolean fake-provider switch was accepted")
	}
	cfg, _, err := Load("server", []string{"--dev"},
		env("HIKYO_DEV_ADAPTER_FAKE_PROVIDER", "true"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.DevAdapterFakeProvider {
		t.Fatal("the fake adapter provider was not enabled in dev mode")
	}
}

func TestDevServiceBudgetDisableRefusesNonsense(t *testing.T) {
	if _, _, err := Load("server", []string{"--dev"},
		env("HIKYO_DEV_SERVICE_BUDGETS_DISABLED", "sometimes"), nil); err == nil {
		t.Fatal("a malformed service-budget override was accepted")
	}
}

func TestDevServiceBudgetDisableUnsetLeavesBudgetsEnabled(t *testing.T) {
	cfg, _, err := Load("server", []string{"--dev"}, env(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DevServiceBudgetsDisabled {
		t.Fatal("service budgets were disabled without an explicit override")
	}
}

func TestAdmissionBudgetRefusesValuesThatCannotFitEverySupportedInt(t *testing.T) {
	_, _, err := Load("server", []string{"--dev"},
		env("HIKYO_ADMISSION_BUDGET_MIB", "4294967295"), nil)
	if err == nil {
		t.Fatal("an admission budget that overflows a 32-bit int was accepted")
	}
	if !strings.Contains(err.Error(), "HIKYO_ADMISSION_BUDGET_MIB") {
		t.Fatalf("error should name HIKYO_ADMISSION_BUDGET_MIB, got: %v", err)
	}
}

func TestReauthWindowDefaultsZeroInProductionAndFifteenMinutesInDev(t *testing.T) {
	prod, _, err := Load("server", nil, env("HIKYO_DB", "sqlite:/data/hikyo.db", "HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if prod.ReauthWindow != 0 {
		t.Fatalf("production default must be a 0 window (every disclosure takes its own ceremony), got %s", prod.ReauthWindow)
	}
	dev, _, err := Load("server", []string{"--dev"}, env(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if dev.ReauthWindow != 15*time.Minute {
		t.Fatalf("--dev default must be 15m, got %s", dev.ReauthWindow)
	}
	explicit, _, err := Load("server", []string{"--dev"}, env("HIKYO_REAUTH_WINDOW_SECONDS", "0"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if explicit.ReauthWindow != 0 {
		t.Fatalf("an explicit 0 under --dev must win over the dev default, got %s", explicit.ReauthWindow)
	}
	if _, _, err := Load("server", nil, env("HIKYO_DB", "sqlite:/data/hikyo.db", "HIKYO_REAUTH_WINDOW_SECONDS", "90000"), nil); err == nil {
		t.Fatal("a window above 24h must refuse")
	}
}

// HSTS is a promise about the PUBLIC origin, not about which process holds the
// certificate: a reverse proxy terminating TLS in front of a plaintext
// listener is exactly as https to the browser as native TLS is. The four
// deployment shapes below are the whole matrix. The browser-visible scheme
// and host decide, not the internal bind. A development instance must not pin
// `localhost` to https in the browser's HSTS store for every other project on
// the machine, while a same-host proxy may safely bind Hikyo to loopback.
func TestHSTSFollowsTheExternalOriginSchemeNotTheCertificate(t *testing.T) {
	certPairs := []string{"HIKYO_TLS_CERT_FILE", "tls.crt", "HIKYO_TLS_KEY_FILE", "tls.key"}
	proxyPairs := []string{"HIKYO_TRUSTED_PROXY_CIDRS", "10.42.0.0/16"}
	for _, tc := range []struct {
		name   string
		listen string
		pairs  []string
		want   bool
	}{
		{
			name:   "native TLS on a public listener",
			listen: "0.0.0.0:8443",
			pairs:  append(append([]string{}, certPairs...), "HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com:8443"),
			want:   true,
		},
		{
			name:   "reverse proxy in front of an https origin",
			listen: "127.0.0.1:8080",
			pairs:  append(append([]string{}, proxyPairs...), "HIKYO_EXTERNAL_ORIGIN", "https://hikyo.example.com"),
			want:   true,
		},
		{
			name:   "reverse proxy in front of a plaintext origin",
			listen: "0.0.0.0:8080",
			pairs:  append(append([]string{}, proxyPairs...), "HIKYO_EXTERNAL_ORIGIN", "http://hikyo.example.com"),
			want:   false,
		},
		{
			name:   "loopback public origin on a wildcard listener",
			listen: "0.0.0.0:8443",
			pairs:  append(append([]string{}, proxyPairs...), "HIKYO_EXTERNAL_ORIGIN", "https://localhost"),
			want:   false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _, err := Load("server", []string{"--dev", "--listen", tc.listen}, env(tc.pairs...), environFrom(tc.pairs...))
			if err != nil {
				t.Fatal(err)
			}
			if got := EmitHSTS(cfg.ExternalOrigin); got != tc.want {
				t.Fatalf("EmitHSTS(%q) = %t, want %t", cfg.ExternalOrigin, got, tc.want)
			}
		})
	}
}

func TestHSTSRejectsEquivalentLoopbackHostnames(t *testing.T) {
	for _, origin := range []string{
		"https://LOCALHOST",
		"https://localhost.",
		"https://LOCALHOST.:8443",
		"https://app.localhost",
		"https://127.0.0.1.",
		"https://127.1",
		"https://127.0.1",
		"https://2130706433",
		"https://0x7f000001",
		"https://017700000001",
	} {
		t.Run(origin, func(t *testing.T) {
			if EmitHSTS(origin) {
				t.Fatalf("EmitHSTS(%q) = true, want false for loopback", origin)
			}
		})
	}
}

func TestHSTSAcceptsLegacyNonLoopbackIPv4Hostname(t *testing.T) {
	if !EmitHSTS("https://126.1") {
		t.Fatal("EmitHSTS(https://126.1) = false, want true for browser-canonicalized 126.0.0.1")
	}
}

func TestBackupScheduleDefaultsAndBounds(t *testing.T) {
	policy := []string{"HIKYO_DB", "sqlite:/data/hikyo.db",
		"HIKYO_BACKUP_RECIPIENTS", "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq",
		"HIKYO_BACKUP_DIR", "/var/backups/hikyo"}
	cfg, _, err := Load("server", nil, env(policy...), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.BackupScheduled() {
		t.Fatal("a complete export policy must enable the schedule")
	}
	if cfg.BackupInterval != DefaultBackupInterval || cfg.BackupRPO != DefaultBackupRPO ||
		cfg.BackupRetainCount != DefaultBackupRetainCount || cfg.BackupRetainDays != DefaultBackupRetainDays ||
		cfg.BackupRTOTarget != DefaultBackupRTOTarget {
		t.Fatalf("defaults = %+v", cfg)
	}

	cfg, _, err = Load("server", nil, env(append(policy,
		"HIKYO_BACKUP_INTERVAL", "6h", "HIKYO_BACKUP_RPO", "8h",
		"HIKYO_BACKUP_RETAIN_COUNT", "3", "HIKYO_BACKUP_RETAIN_DAYS", "30",
		"HIKYO_BACKUP_RTO_TARGET", "45m")...), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BackupInterval != 6*time.Hour || cfg.BackupRPO != 8*time.Hour || cfg.BackupRetainCount != 3 ||
		cfg.BackupRetainDays != 30 || cfg.BackupRTOTarget != 45*time.Minute {
		t.Fatalf("explicit knobs = %+v", cfg)
	}

	for name, over := range map[string][]string{
		"interval below the hour floor":  {"HIKYO_BACKUP_INTERVAL", "30m"},
		"rpo shorter than the interval":  {"HIKYO_BACKUP_INTERVAL", "12h", "HIKYO_BACKUP_RPO", "6h"},
		"retain count of zero":           {"HIKYO_BACKUP_RETAIN_COUNT", "0"},
		"retain count above ceiling":     {"HIKYO_BACKUP_RETAIN_COUNT", "100001"},
		"retain days above the ceiling":  {"HIKYO_BACKUP_RETAIN_DAYS", "181"},
		"retain days of zero":            {"HIKYO_BACKUP_RETAIN_DAYS", "0"},
		"malformed duration":             {"HIKYO_BACKUP_INTERVAL", "daily"},
		"non-positive rto target":        {"HIKYO_BACKUP_RTO_TARGET", "0s"},
		"malformed count is not default": {"HIKYO_BACKUP_RETAIN_COUNT", "seven"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := Load("server", nil, env(append(policy, over...)...), nil); err == nil {
				t.Fatal("misconfiguration was accepted; the ops spec requires a startup error")
			}
		})
	}
}

func TestBackupScheduleKnobsWithoutPolicyRefuse(t *testing.T) {
	// A schedule knob on an instance that exports nothing describes a
	// schedule that never runs; the operator who set it believes otherwise.
	for _, key := range []string{"HIKYO_BACKUP_INTERVAL", "HIKYO_BACKUP_RPO", "HIKYO_BACKUP_RETAIN_COUNT", "HIKYO_BACKUP_RETAIN_DAYS"} {
		value := "12h"
		if strings.HasSuffix(key, "COUNT") || strings.HasSuffix(key, "DAYS") {
			value = "5"
		}
		if _, _, err := Load("server", nil, env("HIKYO_DB", "sqlite:/data/hikyo.db", key, value), nil); err == nil {
			t.Fatalf("%s without an export policy was accepted", key)
		}
	}
	// The RTO target is the drill's verdict line and the drill needs no
	// export policy of its own, so it stands alone.
	cfg, _, err := Load("server", nil, env("HIKYO_DB", "sqlite:/data/hikyo.db", "HIKYO_BACKUP_RTO_TARGET", "20m"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BackupScheduled() || cfg.BackupRTOTarget != 20*time.Minute {
		t.Fatalf("standalone RTO target: scheduled=%v target=%s", cfg.BackupScheduled(), cfg.BackupRTOTarget)
	}
}

func TestOIDCEgressPolicyIsExplicitAndOriginScoped(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"private", `{"https://idp.internal.example":["10.42.0.0/16"]}`, true},
		{"uppercase", `{"https://IDP.example":["10.0.0.0/8"]}`, false},
		{"empty-invalid-origin", `{"https://IDP.example":[]}`, false},
		{"userinfo", `{"https://user:synthetic-config-secret@idp.example":["10.0.0.0/8"]}`, false},
		{"query", `{"https://idp.example?":["10.0.0.0/8"]}`, false},
		{"http", `{"http://127.0.0.1":["127.0.0.1/32"]}`, false},
		{"cidr", `{"https://idp.example":["bad"]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "oidc-egress.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, warnings, err := Load("server", []string{"--dev"}, env("HIKYO_OIDC_EGRESS_POLICY_FILE", path), environFrom("HIKYO_OIDC_EGRESS_POLICY_FILE", path))
			if !tc.valid {
				if err == nil || !strings.Contains(err.Error(), "HIKYO_OIDC_EGRESS_POLICY_FILE") {
					t.Fatalf("invalid policy: %v", err)
				}
				if strings.Contains(err.Error(), "synthetic-config-secret") {
					t.Fatal("invalid policy leaked credential-like userinfo")
				}
				return
			}
			if err != nil || len(warnings) != 0 {
				t.Fatalf("valid policy: %v warnings=%v", err, warnings)
			}
			if len(cfg.OIDCEgressPolicy["https://idp.internal.example"]) != 1 || len(cfg.AdapterEgressPolicy) != 0 {
				t.Fatal("policy authority was not separately scoped")
			}
		})
	}
}

func TestReleaseTrustSettings(t *testing.T) {
	env := map[string]string{
		"HIKYO_DB": "sqlite:hikyo.db", "HIKYO_RELEASE_TRUST": "mode", "HIKYO_PQ_ROOT_FILE": "file",
		"HIKYO_PQ_ROOT_SHA256": "fingerprint", "HIKYO_PQ_EVIDENCE_DIR": "evidence", "HIKYO_RELEASE_APPROVED_SHA256": "approved",
	}
	// config only carries the settings; the caller validates them.
	cfg, _, err := Load("server", nil, func(key string) string { return env[key] }, nil)
	if want := (ReleaseTrustSettings{Mode: "mode", PQRootFile: "file", PQRootSHA256: "fingerprint", PQEvidenceDir: "evidence", ApprovedSHA256: "approved"}); err != nil || cfg.ReleaseTrust != want {
		t.Fatalf("release trust settings: %v", err)
	}
}

func TestBootDeadlineParsing(t *testing.T) {
	for value, want := range map[string]time.Duration{"": DefaultBootDeadline, "0": 0, "45m": 45 * time.Minute} {
		cfg, _, err := Load("server", nil, env("HIKYO_DB", "sqlite:/data/hikyo.db", "HIKYO_BOOT_DEADLINE", value), nil)
		if err != nil || cfg.BootDeadline != want {
			t.Fatalf("HIKYO_BOOT_DEADLINE=%q: got %v, %v; want %v", value, cfg.BootDeadline, err, want)
		}
	}
	for _, value := range []string{"45", "-5m", "soon"} {
		_, _, err := Load("server", nil, env("HIKYO_DB", "sqlite:/data/hikyo.db", "HIKYO_BOOT_DEADLINE", value), nil)
		if err == nil || !strings.Contains(err.Error(), "HIKYO_BOOT_DEADLINE") {
			t.Fatalf("HIKYO_BOOT_DEADLINE=%q: error = %v, want a named refusal", value, err)
		}
	}
}
