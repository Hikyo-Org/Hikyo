package app

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
)

func TestBackupRewrapToHybrid(t *testing.T) {
	oldIdentity, oldRecipient, err := backup.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	newIdentity, newRecipient, err := backup.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	plain := bytes.Repeat([]byte("archive"), 40_000) // more than one age chunk
	var sealed bytes.Buffer
	w, err := backup.Encrypt(&sealed, backup.Options{Recipients: []string{oldRecipient}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	identityFile := filepath.Join(dir, "identity")
	if err := os.WriteFile(identityFile, []byte(oldIdentity+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "hikyo-sqlite-20260101T000000Z.age")
	truncated := filepath.Join(dir, "truncated.age")
	if err := os.WriteFile(source, sealed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(truncated, sealed.Bytes()[:sealed.Len()-100], 0o600); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	rewrap := func(from, recipient string) error {
		return RunBackup(t.Context(), bootstrapConfig(t), quietLogger(),
			[]string{"rewrap", "--from", from, "--identity-file", identityFile, "--recipient", recipient, "--out", out}, &bytes.Buffer{}, nil, nil)
	}
	entries := func() int {
		list, err := os.ReadDir(out)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}

	if err := rewrap(source, oldRecipient); err == nil || !strings.Contains(err.Error(), "hybrid recipients only") {
		t.Fatalf("classical recipient = %v, want refusal", err)
	}
	if err := rewrap(truncated, newRecipient); err == nil {
		t.Fatal("a truncated source was re-encrypted")
	}
	if entries() != 0 {
		t.Fatal("a refused rewrap left files behind")
	}

	if err := rewrap(source, newRecipient); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(out, "hikyo-sqlite-20260101T000000Z-hybrid.age")
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := backup.ExtractTo(&got, bytes.NewReader(raw), backup.Unlock{Identity: newIdentity}); err != nil || !bytes.Equal(got.Bytes(), plain) {
		t.Fatalf("hybrid copy did not round-trip: %v", err)
	}
	if err := backup.ExtractTo(io.Discard, bytes.NewReader(raw), backup.Unlock{Identity: oldIdentity}); err == nil {
		t.Fatal("the old classical identity still opens the copy")
	}
	if after, err := os.ReadFile(source); err != nil || !bytes.Equal(after, sealed.Bytes()) {
		t.Fatalf("the original changed: %v", err)
	}
	if err := rewrap(source, newRecipient); err == nil || entries() != 1 {
		t.Fatalf("a second rewrap must not overwrite: %v (%d entries)", err, entries())
	}
}
