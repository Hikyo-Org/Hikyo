package socketdir

import (
	"net"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewHoldsASocketUnderALongTMPDIR(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), strings.Repeat("x", 90)))
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(New(t), "wire-status.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
}
