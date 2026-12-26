package app

import (
	"strings"
	"testing"
)

func TestDevBannerNamesTheURLTheDirectoryAndTheNextCommand(t *testing.T) {
	var out strings.Builder
	writeDevBanner(&out, "http://localhost:8080", "/srv/eval")
	for _, want := range []string{"Open http://localhost:8080", "directory /srv/eval", "hikyo admin --dev create"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("banner lacks %q:\n%s", want, out.String())
		}
	}
}
