//go:build darwin || linux

// The ECS fixture this shares with ecs_test.go runs only where the adapter does.

package securitydeployment

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"
)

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
