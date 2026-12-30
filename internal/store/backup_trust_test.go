package store

import (
	"archive/tar"
	"bytes"
	"encoding/json/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
)

// The rows below are upgrade_control as 1.0.0 and 1.1.0 lay it out.
func TestReadArchivedInstallation(t *testing.T) {
	t.Parallel()
	root := strings.Repeat("a", 64)
	row := strings.Join([]string{"1", "1", `{"a":"\\t"}`, root, "ins_1", "production", "{}", "m", "s", "7", "i", "4", "0"}, "\t") + "\n"
	for name, c := range map[string]struct {
		tables []string
		row    string
		found  bool
		fails  bool
	}{
		"released row":       {[]string{"upgrade_control"}, row, true, false},
		"before the ledger":  {[]string{"orgs"}, "", false, false},
		"empty ledger":       {[]string{"upgrade_control"}, "", false, false},
		"unreadable row":     {[]string{"upgrade_control"}, "1\t1\n", false, true},
		"not a release root": {[]string{"upgrade_control"}, strings.Replace(row, root, "x", 1), false, true},
		"escaped tab":        {[]string{"upgrade_control"}, strings.Replace(row, "ins_1\tproduction", "ins\\\tproduction\tlocal-development", 1), false, true},
		"not an epoch":       {[]string{"upgrade_control"}, strings.Replace(row, "\t7\t", "\tx\t", 1), false, true},
		"not a generation":   {[]string{"upgrade_control"}, strings.Replace(row, "\t4\t", "\tx\t", 1), false, true},
		"second row":         {[]string{"upgrade_control"}, row + row, false, true},
		// Listed twice, the table's member is written twice.
		"repeated member": {[]string{"upgrade_control", "upgrade_control"}, "", false, true},
	} {
		var archive bytes.Buffer
		w := tar.NewWriter(&archive)
		member := func(name string, raw []byte) {
			if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(raw))}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(raw); err != nil {
				t.Fatal(err)
			}
		}
		manifest, err := json.Marshal(Manifest{Format: ArchiveFormat, Engine: EnginePostgres, CreatedAt: time.Now().UTC(), Tables: c.tables})
		if err != nil {
			t.Fatal(err)
		}
		member(manifestMember, manifest)
		for _, table := range c.tables {
			member(pgMemberPrefix+table, []byte(c.row))
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		got, found, err := ReadArchivedInstallation(t.Context(), &archive, filepath.Join(t.TempDir(), "unused"))
		if found != c.found || (err != nil) != c.fails {
			t.Errorf("%s: found=%t err=%v", name, found, err)
		}
		if c.found && got != (ArchivedInstallation{ReleaseRoot: releaseidentity.Digest(root), TrustDomain: "production", InstanceID: "ins_1", RestoreEpoch: 7, Generation: 4}) {
			t.Errorf("%s: read %+v", name, got)
		}
	}
}
