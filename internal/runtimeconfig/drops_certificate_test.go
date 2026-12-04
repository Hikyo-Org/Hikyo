package runtimeconfig

import "testing"

// A node that stays declared without its certificate counts, as does removing
// or introducing the whole node document without proof of one. A node leaving
// the fleet and a node that never had a certificate do not.
func TestDropsCertificate(t *testing.T) {
	bundle := func(nodes map[string]string) *Bundle {
		if nodes == nil {
			return &Bundle{}
		}
		values := map[string]map[string]string{}
		for id, certificate := range nodes {
			values[id] = map[string]string{"HIKYO_TLS_CERT_PEM": certificate}
		}
		return &Bundle{nodeValues: values}
	}
	before := bundle(map[string]string{"a": "pem", "b": ""})
	for name, tc := range map[string]struct {
		after map[string]string
		want  bool
	}{
		"kept":             {map[string]string{"a": "pem", "b": ""}, false},
		"dropped":          {map[string]string{"a": "", "b": ""}, true},
		"node left":        {map[string]string{"b": ""}, false},
		"node gained":      {map[string]string{"a": "pem", "b": "pem"}, false},
		"document removed": {nil, true},
	} {
		if got := bundle(tc.after).DropsCertificate(before); got != tc.want {
			t.Errorf("%s: DropsCertificate = %t, want %t", name, got, tc.want)
		}
	}
	undeclared := bundle(nil)
	for name, tc := range map[string]struct {
		after map[string]string
		want  bool
	}{
		"still undeclared":          {nil, false},
		"added with certificate":    {map[string]string{"a": "pem"}, false},
		"added without certificate": {map[string]string{"a": ""}, true},
	} {
		if got := bundle(tc.after).DropsCertificate(undeclared); got != tc.want {
			t.Errorf("%s: DropsCertificate = %t, want %t", name, got, tc.want)
		}
	}
}
