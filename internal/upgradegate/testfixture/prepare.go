// Package testfixture invokes the actual signed development gate for owned
// databases. It has no runtime-store dependency and constructs no authority.
package testfixture

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/devupgrade"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

func Prepare(t testing.TB, cfg upgrade.Config, migrations embed.FS, directory string, root []byte) upgrade.Admission {
	t.Helper()
	admission, _ := PrepareWithMaterial(t, cfg, migrations, directory, root)
	return admission
}

// PrepareWithMaterial retains public bundle material for tests that must repeat
// genuine verification after an explicit restore. It exposes no signing key or
// alternate admission path.
func PrepareWithMaterial(t testing.TB, cfg upgrade.Config, migrations embed.FS, directory string, root []byte) (upgrade.Admission, devupgrade.Material) {
	t.Helper()
	if cfg.Engine == releaseidentity.SQLite {
		SkipSQLiteUnderRace(t)
	}
	custody, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(custody, 0700); err != nil {
		t.Fatal(err)
	}
	material, err := devupgrade.Open(t.Context(), custody)
	if err != nil {
		t.Fatal(err)
	}
	return boot(t, request(cfg, material, migrations, directory, root, upgradegate.Boot)), material
}

// PrepareTemplate is Prepare for tests that need an isolated current schema,
// not an independent installation. SQLite copies the schema-applied bytes and
// public evidence of one Migrate-mode gate run per test binary, migration set
// and directory. The copy then passes the real boot gate with root, which
// initializes its own encryption hierarchy, and with migrations disallowed.
// Copies share that run's instance ID and release root, so PrepareTemplate
// refuses a second copy in one test: call Prepare for any further database.
// Other engines run Prepare.
func PrepareTemplate(t testing.TB, cfg upgrade.Config, migrations embed.FS, directory string, root []byte) upgrade.Admission {
	t.Helper()
	if cfg.Engine != releaseidentity.SQLite {
		// shortcut: PostgreSQL still migrates per test; template it with CREATE DATABASE ... TEMPLATE once its tests gain per-binary cleanup.
		return Prepare(t, cfg, migrations, directory, root)
	}
	SkipSQLiteUnderRace(t)
	if _, again := templateUsers.LoadOrStore(t, struct{}{}); again {
		t.Fatal("PrepareTemplate copies share one instance ID; call Prepare for a second database in one test")
	}
	t.Cleanup(func() { templateUsers.Delete(t) })
	template, err := schemaFor(migrations, directory)
	if err != nil {
		t.Fatal(err)
	}
	copied := request(cfg, template.install(t, cfg.Path), migrations, directory, root, upgradegate.Boot)
	copied.AllowMigrations = false
	return boot(t, copied)
}

var schemas, templateUsers sync.Map

type schemaKey struct {
	migrations embed.FS // comparable: it wraps one pointer to the embedded files
	directory  string
}

// schemaTemplate holds only schema-applied bytes and public evidence: never a
// root key, an encryption hierarchy or an admission.
type schemaTemplate struct {
	once     sync.Once
	err      error
	database []byte
	bundle   map[string][]byte
	pinned   releasetrust.PinnedTrust
}

func schemaFor(migrations embed.FS, directory string) (*schemaTemplate, error) {
	value, _ := schemas.LoadOrStore(schemaKey{migrations: migrations, directory: directory}, &schemaTemplate{})
	template := value.(*schemaTemplate)
	template.once.Do(func() { template.err = template.build(migrations, directory) })
	if template.err == nil && template.database == nil {
		return nil, errors.New("schema template build did not complete")
	}
	return template, template.err
}

func (template *schemaTemplate) build(migrations embed.FS, directory string) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	temporary, err := os.MkdirTemp("", "hikyo-schema-template-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(temporary)) }()
	dir, err := filepath.EvalSymlinks(temporary)
	if err != nil {
		return err
	}
	material, err := devupgrade.Open(ctx, dir)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "schema.db")
	result, err := upgradegate.RunDevelopment(ctx, request(upgrade.Config{Engine: releaseidentity.SQLite, Path: path}, material, migrations, directory, nil, upgradegate.Migrate))
	if err != nil {
		return err
	}
	if !result.SchemaOnly || result.Admission.Valid() {
		return errors.New("schema template unexpectedly admitted runtime access")
	}
	// The gate has closed every connection; the copy must be this one file.
	for _, suffix := range []string{"-wal", "-journal"} {
		if info, err := os.Stat(path + suffix); err == nil && info.Size() != 0 {
			return errors.New("schema template left a nonempty " + suffix)
		}
	}
	database, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	bundle := map[string][]byte{}
	public := os.DirFS(material.Directory)
	if err := fs.WalkDir(public, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		if !entry.Type().IsRegular() {
			return errors.New("schema template contains non-regular public evidence")
		}
		contents, err := fs.ReadFile(public, name)
		bundle[name] = contents
		return err
	}); err != nil {
		return err
	}
	template.database, template.bundle, template.pinned = database, bundle, material.Pinned
	return nil
}

// install writes a copy of the schema and of the public evidence. It refuses
// an existing path so it never resets a database a test populated.
func (template *schemaTemplate) install(t testing.TB, path string) devupgrade.Material {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(template.database)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	material := devupgrade.Material{Directory: t.TempDir(), Pinned: template.pinned}
	material.Pinned.Root = bytes.Clone(template.pinned.Root)
	material.Pinned.RecoveryPublicKey = bytes.Clone(template.pinned.RecoveryPublicKey)
	for name, contents := range template.bundle {
		destination := filepath.Join(material.Directory, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(destination, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return material
}

func request(cfg upgrade.Config, material devupgrade.Material, migrations embed.FS, directory string, root []byte, mode upgradegate.Mode) upgradegate.Request {
	return upgradegate.Request{
		Store: cfg, BundleDirectory: material.Directory, Pinned: material.Pinned,
		Migrations: migrations, MigrationDirectory: directory, RootKey: root,
		Mode: mode, AllowMigrations: true,
	}
}

func boot(t testing.TB, request upgradegate.Request) upgrade.Admission {
	t.Helper()
	result, err := upgradegate.RunDevelopment(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Admission.Valid() {
		t.Fatal("development gate did not return runtime admission")
	}
	return result.Admission
}
