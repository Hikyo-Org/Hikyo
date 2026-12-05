package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/securitydeployment"
)

func TestCoordinatorReleaseTrustIsNeverCompatFromAnUnreadEnvironment(t *testing.T) {
	// Never read the host's own coordinator file.
	previous := coordinatorEnvironmentFile
	t.Cleanup(func() { coordinatorEnvironmentFile = previous })
	coordinatorEnvironmentFile = filepath.Join(t.TempDir(), "absent.env")
	file := filepath.Join(t.TempDir(), "install.env")
	compose := SecurityMaintenanceConfiguration{Kind: "compose", Deployment: &securitydeployment.Config{Compose: &securitydeployment.ComposeConfig{EnvironmentFile: file}}}
	empty := func(string) string { return "" }
	if _, err := coordinatorReleaseTrust(compose, empty); err == nil {
		t.Fatal("a missing deployment environment passed for compat")
	}
	if err := os.WriteFile(file, []byte("HIKYO_SERVER_IMAGE=example\nHIKYO_PQ_ROOT_FILE=/etc/hikyo/pq/root.json\nHIKYO_PQ_ROOT_SHA256=abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if trust, err := coordinatorReleaseTrust(compose, empty); err != nil || !trust.Pinned() {
		t.Fatalf("the deployment's pin was lost: %+v %v", trust, err)
	}
	// Compose expands "$" in this file; this reader does not.
	if err := os.WriteFile(file+".expanded", []byte("HIKYO_SERVER_IMAGE=$OTHER\nHIKYO_PQ_ROOT_FILE=${HIKYO_CONFIG_DIR}/root.json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fileReleaseTrust(file + ".expanded"); err == nil || !strings.Contains(err.Error(), "HIKYO_PQ_ROOT_FILE") {
		t.Fatalf("an unexpanded substitution was accepted: %v", err)
	}
	if err := os.WriteFile(file+".literal", []byte("HIKYO_SERVER_IMAGE=$OTHER\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fileReleaseTrust(file + ".literal"); err != nil {
		t.Fatalf("a literal dollar outside release trust was refused: %v", err)
	}
	set := func(key string) func(string) string {
		return func(asked string) string {
			if asked == key {
				return "x"
			}
			return ""
		}
	}
	for _, key := range releasetrust.ReleaseTrustKeys {
		if _, err := coordinatorReleaseTrust(compose, set(key)); err == nil || !strings.Contains(err.Error(), file) {
			t.Fatalf("%s in the coordinator's environment was accepted: %v", key, err)
		}
	}
	ecs := SecurityMaintenanceConfiguration{Kind: "ecs"}
	if _, err := coordinatorReleaseTrust(ecs, empty); err == nil {
		t.Fatal("an unstated ECS posture passed for compat")
	}
	stated := func(key string) string {
		if key == "HIKYO_RELEASE_TRUST" {
			return "compat"
		}
		return ""
	}
	if trust, err := coordinatorReleaseTrust(ecs, stated); err != nil || trust.Strict() {
		t.Fatalf("explicit compat refused: %+v %v", trust, err)
	}
	inCluster := SecurityMaintenanceConfiguration{Kind: "kubernetes", Deployment: &securitydeployment.Config{Kubernetes: &securitydeployment.KubernetesConfig{}}}
	if _, err := coordinatorReleaseTrust(inCluster, empty); err != nil {
		t.Fatalf("the chart coordinator's own environment was refused: %v", err)
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return
	}
	// The ownership walk refuses symlinks, which macOS temporary directories are behind.
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	coordinatorEnvironmentFile = filepath.Join(directory, "security-maintenance.env")
	if err := os.WriteFile(coordinatorEnvironmentFile, []byte("HIKYO_RELEASE_TRUST=compat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Compose reads its own file, but the unit loads this one for every kind.
	composeFile := filepath.Join(directory, "install.env")
	if err := os.WriteFile(composeFile, []byte("HIKYO_RELEASE_TRUST=compat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	composeOwn := SecurityMaintenanceConfiguration{Kind: "compose", Deployment: &securitydeployment.Config{Compose: &securitydeployment.ComposeConfig{EnvironmentFile: composeFile}}}
	unset := func(string) string { return "" }
	for mode, accepted := range map[os.FileMode]bool{0o600: true, 0o620: false, 0o602: false, 0o644: false} {
		// Chmod, because the umask masks WriteFile's mode.
		if err := os.Chmod(coordinatorEnvironmentFile, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := coordinatorReleaseTrust(ecs, stated); (err == nil) != accepted {
			t.Fatalf("coordinator environment file mode %04o: %v", mode, err)
		}
		if _, err := coordinatorReleaseTrust(composeOwn, unset); (err == nil) != accepted {
			t.Fatalf("compose with coordinator environment file mode %04o: %v", mode, err)
		}
	}
}
