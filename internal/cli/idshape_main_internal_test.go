package cli

import (
	"os"
	"strings"
	"testing"
)

// Fixtures across the package use short IDs (org_70, env_one). They are treated
// as IDs here so those tests need no list endpoints; the name-resolution tests
// restore the real shape with strictIDShape.
func TestMain(m *testing.M) {
	serverIDShape = func(prefix, v string) bool { return strings.HasPrefix(v, prefix) }
	os.Exit(m.Run())
}

func strictIDShape(t *testing.T) {
	t.Helper()
	loose := serverIDShape
	serverIDShape = isImmutableID
	t.Cleanup(func() { serverIDShape = loose })
}
