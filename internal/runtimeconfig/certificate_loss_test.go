package runtimeconfig

import "testing"

// A node that stays declared without its certificate is a proven loss. Removing
// or introducing the whole node document without proof of a certificate is a
// possible one. A node leaving the fleet and a node that never had a
// certificate are neither.
func TestCertificateLoss(t *testing.T) {
	type loss struct{ possible, proven bool }
	none, unproven, proven := loss{}, loss{possible: true}, loss{possible: true, proven: true}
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
	declared := bundle(map[string]string{"a": "pem", "b": ""})
	undeclared := bundle(nil)
	for name, tc := range map[string]struct {
		before *Bundle
		after  map[string]string
		want   loss
	}{
		"kept":                      {declared, map[string]string{"a": "pem", "b": ""}, none},
		"dropped":                   {declared, map[string]string{"a": "", "b": ""}, proven},
		"node left":                 {declared, map[string]string{"b": ""}, none},
		"node gained":               {declared, map[string]string{"a": "pem", "b": "pem"}, none},
		"document removed":          {declared, nil, unproven},
		"still undeclared":          {undeclared, nil, none},
		"added with certificate":    {undeclared, map[string]string{"a": "pem"}, none},
		"added without certificate": {undeclared, map[string]string{"a": ""}, unproven},
	} {
		possible, certain := bundle(tc.after).CertificateLoss(tc.before)
		if got := (loss{possible, certain}); got != tc.want {
			t.Errorf("%s: CertificateLoss = %+v, want %+v", name, got, tc.want)
		}
	}
}
