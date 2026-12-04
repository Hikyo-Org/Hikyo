package runtimeconfig

import "testing"

// Only a node that had a certificate and stays declared without it counts; a
// node leaving the fleet and a node that never had one do not.
func TestDropsCertificate(t *testing.T) {
	bundle := func(nodes map[string]string) *Bundle {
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
		"kept":        {map[string]string{"a": "pem", "b": ""}, false},
		"dropped":     {map[string]string{"a": "", "b": ""}, true},
		"node left":   {map[string]string{"b": ""}, false},
		"node gained": {map[string]string{"a": "pem", "b": "pem"}, false},
	} {
		if got := bundle(tc.after).DropsCertificate(before); got != tc.want {
			t.Errorf("%s: DropsCertificate = %t, want %t", name, got, tc.want)
		}
	}
}
