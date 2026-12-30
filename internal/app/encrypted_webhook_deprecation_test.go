package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

func TestCheckProtocol1Webhooks(t *testing.T) {
	recorded := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	cfg := &config.EncryptedWebhookConfig{Targets: []config.EncryptedWebhookTarget{{ID: "old", Protocol: 1}, {ID: "new", Protocol: 3}}}
	run := func(cfg *config.EncryptedWebhookConfig, profile store.InstallProfile, readErr error) (string, int, time.Time, error) {
		var out bytes.Buffer
		legacy, err := checkProtocol1Webhooks(t.Context(), cfg, func(context.Context) (store.InstallProfile, error) { return profile, readErr }, slog.New(slog.NewTextHandler(&out, nil)))
		if legacy == nil {
			return out.String(), 0, time.Time{}, err
		}
		return out.String(), legacy.Targets, legacy.DegradedAfter, err
	}
	if _, _, _, err := run(cfg, store.InstallProfile{Fresh: true, RecordedAt: recorded}, nil); err == nil || !strings.Contains(err.Error(), "old") || strings.Contains(err.Error(), "new,") {
		t.Fatalf("new install = %v, want a refusal naming the protocol 1 target", err)
	}
	// A late upgrade gets the same deadline: DEC-05 anchors on the release.
	log, targets, deadline, err := run(cfg, store.InstallProfile{RecordedAt: recorded.AddDate(1, 0, 0)}, nil)
	if err != nil || targets != 1 || !deadline.Equal(recorded.AddDate(0, 0, 180)) || !strings.Contains(log, "level=WARN") || !strings.Contains(log, "2027-06-02") {
		t.Fatalf("existing install = %d %v %v %q", targets, deadline, err, log)
	}
	// Protocol 1 keeps its date when the shared compat date moves with a release.
	shared := domain.PQCompatDegradedFrom
	defer func() { domain.PQCompatDegradedFrom = shared }()
	domain.PQCompatDegradedFrom = shared.AddDate(1, 0, 0)
	if _, _, deadline, err := run(cfg, store.InstallProfile{RecordedAt: recorded}, nil); err != nil || !deadline.Equal(shared) {
		t.Fatalf("moved compat date = %v %v, want protocol 1 to keep %v", deadline, err, shared)
	}
	if _, _, _, err := run(cfg, store.InstallProfile{}, errors.New("unreadable")); err == nil {
		t.Fatal("unreadable install state admitted protocol 1")
	}
	// Without a protocol 1 target the install state is not consulted.
	modern := &config.EncryptedWebhookConfig{Targets: cfg.Targets[1:]}
	for _, c := range []*config.EncryptedWebhookConfig{nil, modern} {
		if _, targets, _, err := run(c, store.InstallProfile{}, errors.New("must not be read")); err != nil || targets != 0 {
			t.Fatalf("modern registry = %d, %v", targets, err)
		}
	}
}
