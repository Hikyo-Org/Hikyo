package app

import (
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// After adoption a changed environment value or an overwritten certificate file
// does nothing, so boot names it. Unchanged inputs stay quiet and no value is
// ever logged.
func TestAdoptedBootNamesDifferingStartupInputs(t *testing.T) {
	t.Parallel()
	f := newStrictBootFixture(t)
	f.adoptStrict(t, nil)
	if logged := f.logs.String(); strings.Contains(logged, "is ignored;") {
		t.Fatalf("a boot before adoption warned:\n%s", logged)
	}
	boot := func(extra map[string]string) string {
		before := len(f.logs.String())
		srv, err := f.boot(t, "", true, extra)
		if err != nil {
			t.Fatal(err)
		}
		stop := serveUntilStopped(t, srv)
		stop()
		return f.logs.String()[before:]
	}
	// Other spellings of the adopted settings, and of defaults, are not changes.
	if logged := boot(map[string]string{
		"HIKYO_MCP_ENABLED": "0", "HIKYO_SECOND_FACTOR": "Required", "HIKYO_REAUTH_WINDOW_SECONDS": "0900",
		"HIKYO_ADAPTER_AWS_WORKLOAD_IDENTITY": "deny",
	}); strings.Contains(logged, "is ignored;") {
		t.Fatalf("an unchanged restart warned:\n%s", logged)
	}
	renewedCert, renewedKey, _ := tlstest.MintServerCert(t, "127.0.0.1")
	tlstest.WritePair(t, f.dir, renewedCert, renewedKey)
	logged := boot(map[string]string{
		"HIKYO_MCP_ENABLED": "true", "HIKYO_TRUSTED_PROXY_CIDRS": "10.9.8.0/24",
		"HIKYO_MAIL_PASSWORD_FILE": f.dir + "/missing-mail-password",
	})
	for _, input := range []string{"HIKYO_MCP_ENABLED", "HIKYO_TRUSTED_PROXY_CIDRS", "HIKYO_TLS_CERT_FILE", "HIKYO_TLS_KEY_FILE", "HIKYO_MAIL_PASSWORD_FILE"} {
		if !strings.Contains(logged, "input="+input) {
			t.Errorf("no warning names %s:\n%s", input, logged)
		}
	}
	if !strings.Contains(logged, "startup file cannot be read") {
		t.Errorf("an unreadable file was not reported as such:\n%s", logged)
	}
	if strings.Contains(logged, "10.9.8.0") || strings.Contains(logged, "PRIVATE KEY") || strings.Contains(logged, "missing-mail-password") {
		t.Errorf("a warning disclosed a value:\n%s", logged)
	}
}
