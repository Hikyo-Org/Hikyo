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

func TestBannerOriginNamesTheBoundPortForADerivedPortZero(t *testing.T) {
	for _, c := range []struct {
		origin   string
		explicit bool
		want     string
	}{
		{"http://localhost:0", false, "http://localhost:49152"},
		{"http://localhost:0", true, "http://localhost:0"},
		{"http://localhost:8080", false, "http://localhost:8080"},
	} {
		if got := bannerOrigin(c.origin, c.explicit, "127.0.0.1:49152"); got != c.want {
			t.Errorf("bannerOrigin(%q, %t) = %q, want %q", c.origin, c.explicit, got, c.want)
		}
	}
}
