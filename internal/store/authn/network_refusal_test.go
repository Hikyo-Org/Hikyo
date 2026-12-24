package authn

import (
	"testing"
	"time"
)

func TestRefusalWindowKeepsTheLatestRefusal(t *testing.T) {
	var w refusalWindow
	at := time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
	w.refusedAt("192.0.2.1", at)
	w.refusedAt("192.0.2.2", at.Add(time.Second))
	w.refusedAt("192.0.2.3", at.Add(-time.Second))
	if w.lastAddress != "192.0.2.2" || !w.lastAt.Equal(at.Add(time.Second)) {
		t.Fatalf("last refusal = %s at %s", w.lastAddress, w.lastAt)
	}
}
