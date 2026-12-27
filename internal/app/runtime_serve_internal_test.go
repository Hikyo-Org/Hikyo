package app

import (
	"strings"
	"testing"
)

func TestDevBannerNamesTheURLTheDirectoryAndTheNextCommand(t *testing.T) {
	var out strings.Builder
	writeDevBanner(&out, "http://localhost:8080", "/srv/eval", "./bin/hikyo")
	for _, want := range []string{"Open http://localhost:8080", "directory /srv/eval", "./bin/hikyo admin --dev create", "HIKYO_*"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("banner lacks %q:\n%s", want, out.String())
		}
	}
}
