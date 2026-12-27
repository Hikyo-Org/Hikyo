package securitydeployment

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var (
	trustPinA    = strings.Repeat("a", 64)
	trustPinB    = strings.Repeat("b", 64)
	trustDigest  = strings.Repeat("c", 64)
	trustCompat  = releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustCompat}
	trustStrict  = releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustStrict}
	trustPinned  = releasetrust.ReleaseTrustSettings{PQRootFile: "/etc/hikyo/pq/root.json", PQRootSHA256: trustPinA}
	strictServer = map[string]string{"HIKYO_RELEASE_TRUST": "strict"}
	pinnedServer = map[string]string{"HIKYO_PQ_ROOT_FILE": "/var/lib/pq/root.json", "HIKYO_PQ_ROOT_SHA256": trustPinA}
)

// serverTrustCases is what each adapter with its own coordinator must decide.
// refused is empty when the coordinator may prepare.
var serverTrustCases = []struct {
	name        string
	server      map[string]string
	coordinator releasetrust.ReleaseTrustSettings
	refused     string
}{
	// Every installation that never stated a setting: it must keep getting updates.
	{"unset server runs compat and a compat coordinator passes", nil, trustCompat, ""},
	{"unset server and an unset coordinator value", nil, releasetrust.ReleaseTrustSettings{}, ""},
	{"server that states empty values", map[string]string{"HIKYO_RELEASE_TRUST": "", "HIKYO_PQ_ROOT_FILE": ""}, trustCompat, ""},
	{"explicit compat equals unset", map[string]string{"HIKYO_RELEASE_TRUST": "compat"}, releasetrust.ReleaseTrustSettings{}, ""},
	{"equal strict", strictServer, trustStrict, ""},
	// Paths are each side's own; the fingerprint is the pin.
	{"equal pins under different paths", pinnedServer, trustPinned, ""},
	{"stricter than an unset server", nil, trustPinned, ""},
	{"pinned coordinator over a strict server", strictServer, trustPinned, ""},
	{"server approves more than the coordinator", map[string]string{"HIKYO_RELEASE_TRUST": "strict", "HIKYO_RELEASE_APPROVED_SHA256": trustDigest}, trustStrict, ""},
	{"compat coordinator, strict server", strictServer, trustCompat, "weaker than the server (server: strict, no PQ root, 0 approved digest(s); coordinator: compat): set HIKYO_RELEASE_TRUST to strict"},
	{"unpinned coordinator, pinned server", pinnedServer, trustStrict, "server: strict, PQ root aaaaaaaaaaaa"},
	{"pins differ", map[string]string{"HIKYO_PQ_ROOT_FILE": "/r", "HIKYO_PQ_ROOT_SHA256": trustPinB}, trustPinned, "the PQ root pins differ"},
	{"coordinator approves a digest the server does not", strictServer, releasetrust.ReleaseTrustSettings{Mode: "strict", ApprovedSHA256: trustDigest}, "approves 1 release digest(s) the server does not"},
	{"server settings the server itself refuses", map[string]string{"HIKYO_RELEASE_TRUST": "strcit"}, trustStrict, "server's release trust settings are invalid"},
	{"server value the platform may expand", map[string]string{"HIKYO_RELEASE_TRUST": "$(TRUST)"}, trustStrict, "takes HIKYO_RELEASE_TRUST from"},
}

func checkServerTrust(t *testing.T, e *Executor, coordinator releasetrust.ReleaseTrustSettings, refused string) {
	t.Helper()
	server, err := e.ServerReleaseTrust(t.Context())
	if err == nil {
		err = coordinator.NotWeakerThan(server)
	}
	if refused == "" {
		if err != nil {
			t.Fatalf("refused: %v", err)
		}
	} else if err == nil || len("release trust: "+err.Error()) > 512 {
		// The status keeps 512 bytes of the cause through a retry backoff.
		t.Fatalf("error = %v, want %q within 512 bytes", err, refused)
	} else if !strings.Contains(err.Error(), refused) {
		t.Fatalf("error = %v, want %q", err, refused)
	}
}

// ecsDeclare appends to the serving task definition's container.
func ecsDeclare(t *testing.T, f *ecsFakeRunner, field string, entries []map[string]string) {
	t.Helper()
	definition := f.definitions[f.service.TaskDefinition]
	var containers []map[string]jsontext.Value
	if err := json.Unmarshal(definition["containerDefinitions"], &containers); err != nil {
		t.Fatal(err)
	}
	var existing []map[string]string
	if err := json.Unmarshal(containers[0][field], &existing); err != nil {
		t.Fatal(err)
	}
	containers[0][field] = ecsRaw(append(existing, entries...))
	definition["containerDefinitions"] = ecsRaw(containers)
}

func TestECSServerReleaseTrust(t *testing.T) {
	for _, test := range serverTrustCases {
		t.Run(test.name, func(t *testing.T) {
			e, f := ecsFixture(t)
			var environment []map[string]string
			for name, value := range test.server {
				environment = append(environment, map[string]string{"name": name, "value": value})
			}
			ecsDeclare(t, f, "environment", environment)
			checkServerTrust(t, e, test.coordinator, test.refused)
		})
	}
	// The settings come from the declaration alone, so a server without this
	// check (or without release trust at all) needs to run nothing for it.
	t.Run("a server older than the check is never asked", func(t *testing.T) {
		e, f := ecsFixture(t)
		checkServerTrust(t, e, trustCompat, "")
		checkServerTrust(t, e, trustStrict, "")
		if want := []string{"ecs/describe-services", "ecs/describe-task-definition"}; !slices.Equal(f.commands, append(want, want...)) {
			t.Fatalf("commands = %v", f.commands)
		}
	})
	// ECS can also load variables from files in S3, which the coordinator cannot
	// read. The contract does not admit that field.
	t.Run("environment files", func(t *testing.T) {
		e, f := ecsFixture(t)
		definition := f.definitions[f.service.TaskDefinition]
		var containers []map[string]jsontext.Value
		if err := json.Unmarshal(definition["containerDefinitions"], &containers); err != nil {
			t.Fatal(err)
		}
		containers[0]["environmentFiles"] = ecsRaw([]map[string]string{{"type": "s3", "value": "arn:aws:s3:::bucket/server.env"}})
		definition["containerDefinitions"] = ecsRaw(containers)
		if _, err := e.ServerReleaseTrust(t.Context()); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("a definition with environment files was read: %v", err)
		}
	})
	// The contract admits only the two database secrets, so a referenced
	// setting never gets as far as a comparison.
	t.Run("setting from a secret", func(t *testing.T) {
		e, f := ecsFixture(t)
		ecsDeclare(t, f, "secrets", []map[string]string{{"name": "HIKYO_RELEASE_TRUST", "valueFrom": e.c.ECS.DatabaseSecretARN}})
		if _, err := e.ServerReleaseTrust(t.Context()); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("a referenced setting was read: %v", err)
		}
		container := ecsContainerDefinition{}
		if err := json.Unmarshal([]byte(`{"secrets":[{"name":"HIKYO_PQ_ROOT_SHA256","valueFrom":"arn"}]}`), &container); err != nil {
			t.Fatal(err)
		}
		if _, err := ecsReleaseTrust(container); err == nil || !strings.Contains(err.Error(), "takes HIKYO_PQ_ROOT_SHA256 from") {
			t.Fatalf("a secret reference passed: %v", err)
		}
	})
}

func TestKubernetesServerReleaseTrust(t *testing.T) {
	declare := func(t *testing.T, change func(*corev1.Container)) *Executor {
		t.Helper()
		f := newKubernetesFixture(t)
		d := f.deployment()
		change(&d.Spec.Template.Spec.Containers[0])
		if _, err := f.client.AppsV1().Deployments(d.Namespace).Update(context.Background(), d, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		return f.executor
	}
	for _, test := range serverTrustCases {
		t.Run(test.name, func(t *testing.T) {
			e := declare(t, func(c *corev1.Container) {
				for name, value := range test.server {
					c.Env = append(c.Env, corev1.EnvVar{Name: name, Value: value})
				}
			})
			checkServerTrust(t, e, test.coordinator, test.refused)
		})
	}
	// Another container of the pod does not speak for the server.
	t.Run("sidecar settings are not the server's", func(t *testing.T) {
		f := newKubernetesFixture(t)
		d := f.deployment()
		d.Spec.Template.Spec.Containers = append([]corev1.Container{{Name: "sidecar", Image: "busybox", Env: []corev1.EnvVar{{Name: "HIKYO_RELEASE_TRUST", Value: "strict"}}}}, d.Spec.Template.Spec.Containers...)
		if _, err := f.client.AppsV1().Deployments(d.Namespace).Update(t.Context(), d, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		checkServerTrust(t, f.executor, trustCompat, "")
	})
	t.Run("sidecar and init settings do not hide the server's", func(t *testing.T) {
		f := newKubernetesFixture(t)
		d := f.deployment()
		compat := []corev1.EnvVar{{Name: "HIKYO_RELEASE_TRUST", Value: "compat"}}
		d.Spec.Template.Spec.Containers[0].Env = append(d.Spec.Template.Spec.Containers[0].Env, corev1.EnvVar{Name: "HIKYO_RELEASE_TRUST", Value: "strict"})
		d.Spec.Template.Spec.Containers = append(d.Spec.Template.Spec.Containers, corev1.Container{Name: "sidecar", Image: "busybox", Env: compat})
		d.Spec.Template.Spec.InitContainers[0].Env = compat
		if _, err := f.client.AppsV1().Deployments(d.Namespace).Update(t.Context(), d, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		checkServerTrust(t, f.executor, trustCompat, "weaker than the server")
	})
	t.Run("a server older than the check is never asked", func(t *testing.T) {
		f := newKubernetesFixture(t)
		f.executor.pods = nil // any exec into the server would panic
		checkServerTrust(t, f.executor, trustCompat, "")
		checkServerTrust(t, f.executor, trustStrict, "")
	})
	secret := &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "trust"}, Key: "mode"}}
	configMap := &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "trust"}, Key: "mode"}}
	for name, source := range map[string]*corev1.EnvVarSource{"secret reference": secret, "config map reference": configMap} {
		t.Run(name, func(t *testing.T) {
			e := declare(t, func(c *corev1.Container) {
				c.Env = append(c.Env, corev1.EnvVar{Name: "HIKYO_RELEASE_TRUST", ValueFrom: source})
			})
			checkServerTrust(t, e, trustPinned, "takes HIKYO_RELEASE_TRUST from")
		})
	}
	// envFrom could set any name the env list does not override.
	envFrom := func(prefix string, env ...corev1.EnvVar) func(*corev1.Container) {
		return func(c *corev1.Container) {
			c.EnvFrom = []corev1.EnvFromSource{{Prefix: prefix, ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "extra"}}}}
			c.Env = append(c.Env, append(env, corev1.EnvVar{Name: "HIKYO_HA", Value: "false"})...)
		}
	}
	t.Run("envFrom", func(t *testing.T) {
		checkServerTrust(t, declare(t, envFrom("")), trustPinned, "takes HIKYO_RELEASE_TRUST, HIKYO_PQ_ROOT_FILE, HIKYO_PQ_ROOT_SHA256, HIKYO_PQ_EVIDENCE_DIR, HIKYO_RELEASE_APPROVED_SHA256 from")
	})
	t.Run("envFrom with every setting overridden", func(t *testing.T) {
		var env []corev1.EnvVar
		for _, key := range releasetrust.ReleaseTrustKeys {
			env = append(env, corev1.EnvVar{Name: key})
		}
		checkServerTrust(t, declare(t, envFrom("", env...)), trustCompat, "")
	})
	t.Run("envFrom under a prefix that cannot name a setting", func(t *testing.T) {
		checkServerTrust(t, declare(t, envFrom("APP_")), trustCompat, "")
	})
}
