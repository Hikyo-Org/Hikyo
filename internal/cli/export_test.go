package cli

import "testing"

// StrictIDShape runs one test with the production ID rule (prefix plus UUID),
// for the external tests: the package TestMain loosens it for older fixtures.
func StrictIDShape(t *testing.T) { strictIDShape(t) }
