package config

import (
	"errors"
)

// ApplyManagedNodeValues applies a complete node projection while retaining the
// supplied owner's effective policy. It performs no filesystem or network I/O.
func ApplyManagedNodeValues(base *Config, values map[string]string) (*Config, error) {
	if base == nil {
		return nil, errors.New("managed node configuration requires explicit bootstrap context")
	}
	return ApplyManagedOwnerAndNodeValues(base, base.ManagedOwnerValues(), values)
}

// ValidateManagedOwnerValues checks syntax and cross-owner dependencies without
// claiming a node can activate the configuration. Listener trust, development
// origin permission and backup destination checks require ApplyManagedOwnerValues
// with the actual node. Cryptographic policy and capacity checks belong to their
// owning runtime components; config remains a parsing-only leaf package.
func ValidateManagedOwnerValues(values map[string]string) error {
	_, err := applyManagedOwnerValues(&Config{}, values, false)
	return err
}
