package main

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
)

func TestLoadRefusesInvalidReleaseTrust(t *testing.T) {
	load := func(env map[string]string) error {
		env["HIKYO_DB"] = "sqlite:hikyo.db"
		_, _, err := checkReleaseTrust(config.Load("server", nil, func(key string) string { return env[key] }, nil))
		return err
	}
	if err := load(map[string]string{"HIKYO_RELEASE_TRUST": "strict"}); err != nil {
		t.Fatal(err)
	}
	if load(map[string]string{"HIKYO_PQ_ROOT_FILE": "/etc/hikyo/pq-root.json"}) == nil {
		t.Fatal("a pin without a fingerprint loaded")
	}
}
