package config

import (
	"encoding/json/v2"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// supersededFiles maps a startup file source to the managed value that holds its
// contents after adoption.
var supersededFiles = map[string]string{
	"HIKYO_MAIL_PASSWORD_FILE": "HIKYO_MAIL_PASSWORD",
	"HIKYO_MAIL_CA_FILE":       "HIKYO_MAIL_CA_PEM",
}

func init() {
	for _, source := range managedNodeFiles {
		supersededFiles[source.source] = source.target
	}
}

// SupersededInputs names the environment variables, flags and files whose value
// differs from the managed configuration that decides instead. It returns names
// only, never a value: several of these inputs are secrets.
//
// managed holds the stored owner and node values; effective answers for an owner
// setting that is stored as absent. HIKYO_TLS_PROFILE has its own boot warning.
func (c *Config) SupersededInputs(effective *Config, managed map[string]string) []string {
	inputs := maps.Clone(c.ManagedInputs)
	if inputs == nil {
		inputs = map[string]string{}
	}
	maps.Copy(inputs, c.ManagedNodeInputs)
	defaults := effective.ManagedOwnerValues()
	if effective.ExternalOrigin != "" {
		defaults["HIKYO_EXTERNAL_ORIGIN"] = effective.ExternalOrigin
	}
	var names []string
	for _, key := range slices.Sorted(maps.Keys(inputs)) {
		value, target := inputs[key], key
		if key == TLSProfileKey {
			continue
		}
		if content, isFile := supersededFiles[key]; isFile {
			read, err := readManagedSeedFile(value)
			if err != nil {
				names = append(names, key)
				continue
			}
			value, target = read, content
		}
		current, stored := managed[target]
		if !stored {
			current = defaults[target]
		}
		if canonicalSetting(value) != canonicalSetting(current) {
			names = append(names, key)
		}
	}
	return names
}

// canonicalSetting folds spellings the startup parser treats as equal: padding,
// JSON layout, boolean and duration forms, and the order of a comma list.
func canonicalSetting(value string) string {
	value = strings.TrimSpace(value)
	var document any
	if strings.HasPrefix(value, "{") && json.Unmarshal([]byte(value), &document) == nil {
		if raw, err := json.Marshal(document, jsonwire.Stable); err == nil {
			return string(raw)
		}
	}
	if parsed, err := strconv.ParseBool(value); err == nil {
		return strconv.FormatBool(parsed)
	}
	if parsed, err := time.ParseDuration(value); err == nil {
		return parsed.String()
	}
	items := strings.Split(value, ",")
	for i := range items {
		items[i] = strings.TrimSpace(items[i])
	}
	slices.Sort(items)
	return strings.Join(items, ",")
}
