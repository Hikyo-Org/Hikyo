package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// compose's dotenv parser quotes the offending value in its error, so a failed
// `compose config` must not carry stderr into the findings.
func TestDoctorDockerConfigFailureDoesNotEchoStderr(t *testing.T) {
	docker := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\nif [ \"$2\" = version ]; then echo 2.30.0; exit 0; fi\necho 'unexpected character in TOKEN=\"SYNTHETIC_SECRET' >&2\nexit 1\n"
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ios := IO{Env: Env{Getenv: func(k string) string {
		if k == "HIKYO_COMPOSE_DOCKER" {
			return docker
		}
		return ""
	}}}
	findings, _, _ := doctorDocker(t.Context(), ios, t.TempDir())
	if !hasCode(findings, "docker_config_failed") {
		t.Fatalf("findings = %+v, want docker_config_failed", findings)
	}
	for _, f := range findings {
		if strings.Contains(f.Message, "SYNTHETIC_SECRET") {
			t.Fatalf("finding leaks compose stderr: %q", f.Message)
		}
	}
}
