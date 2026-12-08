package mcpserver

import (
	"encoding/json/v2"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

func TestCodexRequestMetaMatchesStableEncoding(t *testing.T) {
	want, err := json.Marshal(map[string]any{
		"io.modelcontextprotocol/protocolVersion":    ProtocolVersion,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]string{"name": "hikyo-codex-profile", "version": "1"},
	}, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	if codexRequestMeta != string(want) {
		t.Fatalf("codexRequestMeta = %s, want %s", codexRequestMeta, want)
	}
}
