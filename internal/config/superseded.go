package config

import (
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"
)

// SupersededInput names one environment variable, flag or file that managed
// configuration overrides. Only the name: several of these inputs are secrets.
type SupersededInput struct {
	Name       string
	Unreadable bool // a file source that cannot be read, so nothing was compared
}

// SupersededInputs reports the bootstrap inputs that would change this node's
// configuration if the environment decided, which after adoption it does not.
// Each is judged by the parser that judges the managed value, so another
// spelling of the same setting stays quiet. A flag is named by its variable.
//
// delivery holds the mail and update channel settings, which have no parsed
// form in Config. HIKYO_TLS_PROFILE has its own boot warning.
func (c *Config) SupersededInputs(effective *Config, owner, node, delivery map[string]string) []SupersededInput {
	inputs := maps.Clone(c.ManagedInputs)
	if inputs == nil {
		inputs = map[string]string{}
	}
	maps.Copy(inputs, c.ManagedNodeInputs)
	fileContent := map[string]string{}
	for _, variable := range VariableInventory() {
		if variable.FileContentKey != "" {
			fileContent[variable.Key] = variable.FileContentKey
		}
	}
	var superseded []SupersededInput
	for _, key := range slices.Sorted(maps.Keys(inputs)) {
		value, target := inputs[key], key
		if key == TLSProfileKey {
			continue
		}
		if content, isFile := fileContent[key]; isFile {
			read, err := readManagedSeedFile(value)
			if err != nil {
				superseded = append(superseded, SupersededInput{Name: key, Unreadable: true})
				continue
			}
			value, target = read, content
		}
		var same bool
		switch {
		case slices.Contains(ManagedOwnerKeys(), target):
			same = sameParsed(target, value, owner, func(values map[string]string) (*Config, error) {
				return ApplyManagedOwnerValues(effective, values)
			})
		case slices.Contains(managedNodeKeys, target):
			same = sameParsed(target, value, node, func(values map[string]string) (*Config, error) {
				return parseManagedNodeValues(effective, values)
			})
		default:
			same = foldInput(target, value) == foldInput(target, delivery[target])
		}
		if !same {
			superseded = append(superseded, SupersededInput{Name: key})
		}
	}
	return superseded
}

// foldInput drops what the parser ignores but keeps verbatim: outer padding (a
// PEM file's final newline) and the order, spacing and host bits of a CIDR
// list. A directory is a path, where padding names a different place.
func foldInput(key, value string) string {
	if strings.HasSuffix(key, "_DIR") {
		return value
	}
	value = strings.TrimSpace(value)
	if !strings.HasSuffix(key, "_CIDRS") {
		return value
	}
	items := strings.Split(value, ",")
	for i := range items {
		items[i] = strings.TrimSpace(items[i])
		if prefix, err := netip.ParsePrefix(items[i]); err == nil {
			items[i] = prefix.Masked().String()
		}
	}
	slices.Sort(items)
	return strings.Join(slices.Compact(items), ",")
}

// sortEgress orders and deduplicates each origin's prefixes: an address is
// permitted by any of them.
func sortEgress(cfg *Config) {
	for _, policy := range []map[string][]netip.Prefix{cfg.AdapterEgressPolicy, cfg.OIDCEgressPolicy, cfg.DynamicEgressPolicy} {
		for origin, prefixes := range policy {
			slices.SortFunc(prefixes, func(a, b netip.Prefix) int { return strings.Compare(a.String(), b.String()) })
			policy[origin] = slices.Compact(prefixes)
		}
	}
}

// sameParsed reports whether replacing one managed value with the startup input
// leaves the parsed configuration unchanged. An input the parser refuses differs.
func sameParsed(key, value string, managed map[string]string, parse func(map[string]string) (*Config, error)) bool {
	folded := map[string]string{}
	for name, stored := range managed {
		folded[name] = foldInput(name, stored)
	}
	overridden := maps.Clone(folded)
	overridden[key] = foldInput(key, value)
	current, err := parse(folded)
	if err != nil {
		return false
	}
	candidate, err := parse(overridden)
	if err != nil {
		return false
	}
	sortEgress(current)
	sortEgress(candidate)
	return reflect.DeepEqual(current, candidate)
}
