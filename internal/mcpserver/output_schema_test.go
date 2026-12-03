package mcpserver

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// Every tool's encoded output must match the schema it advertises. Otherwise the
// SDK answers -32603 instead of the result.
func TestToolOutputsMatchTheirPublishedSchemas(t *testing.T) {
	outputs := map[string]reflect.Type{
		"hikyo_list_definitions":      reflect.TypeFor[definitionsOutput](),
		"hikyo_list_environments":     reflect.TypeFor[environmentsOutput](),
		"hikyo_inspect_configuration": reflect.TypeFor[configurationOutput](),
		"hikyo_list_pending_changes":  reflect.TypeFor[pendingOutput](),
		"hikyo_list_revisions":        reflect.TypeFor[revisionsOutput](),
		"hikyo_stage_change":          reflect.TypeFor[stageOutput](),
		"hikyo_validate_change":       reflect.TypeFor[validateOutput](),
	}
	registry := NewRegistry()
	if err := RegisterProductionTools(registry, envServices()); err != nil {
		t.Fatal(err)
	}
	if err := RegisterWriteTools(registry, WriteServices{Admission: fakeAdmission{}, Staging: &fakeValues{}, Validation: &fakeValues{}}); err != nil {
		t.Fatal(err)
	}
	rows := registry.Rows()
	if len(rows) != len(outputs) {
		t.Errorf("registry has %d tools, this test covers %d", len(rows), len(outputs))
	}
	for _, row := range rows {
		output, ok := outputs[row.Name]
		if !ok {
			t.Errorf("no output type listed for %s", row.Name)
			continue
		}
		var published jsonschema.Schema
		if err := json.Unmarshal(row.OutputSchema, &published); err != nil {
			t.Fatal(err)
		}
		resolved, err := published.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		validate := func(value reflect.Value) error {
			encoded, err := json.Marshal(value.Interface())
			if err != nil {
				t.Fatal(err)
			}
			var decoded any
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			return resolved.Validate(decoded)
		}
		if err := validate(reflect.New(output).Elem()); err != nil {
			t.Errorf("%s empty output: %v", row.Name, err)
		}
		for _, raw := range []string{`{"type":"object"}`, `{}`, `true`, `false`} {
			value := reflect.New(output).Elem()
			fillOutput(t, value, jsontext.Value(raw))
			if err := validate(value); err != nil {
				t.Errorf("%s output with %s: %v", row.Name, raw, err)
			}
		}
		if row.Name != "hikyo_list_definitions" {
			continue
		}
		for _, raw := range []string{`null`, `"x"`, `5`, `[]`, `[1]`} {
			value := reflect.New(output).Elem()
			fillOutput(t, value, jsontext.Value(raw))
			if err := validate(value); err == nil {
				t.Errorf("%s accepts a json_schema of %s", row.Name, raw)
			}
		}
	}
}

// fillOutput sets every field, so no omitted field can hide a wrong schema.
func fillOutput(t *testing.T, value reflect.Value, raw jsontext.Value) {
	t.Helper()
	switch value.Type() {
	case reflect.TypeFor[jsontext.Value]():
		value.Set(reflect.ValueOf(raw))
		return
	case reflect.TypeFor[time.Time]():
		value.Set(reflect.ValueOf(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)))
		return
	}
	switch value.Kind() {
	case reflect.Struct:
		for i := range value.NumField() {
			fillOutput(t, value.Field(i), raw)
		}
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		fillOutput(t, value.Elem(), raw)
	case reflect.Slice:
		value.Set(reflect.MakeSlice(value.Type(), 1, 1))
		fillOutput(t, value.Index(0), raw)
	case reflect.String:
		value.SetString("x")
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Int, reflect.Int64:
		value.SetInt(1)
	default:
		t.Fatalf("no sample for %s", value.Type())
	}
}
