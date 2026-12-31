package isolation

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Hikyo-Org/hikyo/internal/app"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/transit"
)

// Operational cases for the transit ML-DSA-65 key (#1129): restore, instance
// re-encryption, another node taking over, and an older binary. Each runs on a
// real booted instance with a root key in custody, on both engines.

func forDrillEngines(t *testing.T, run func(t *testing.T, target drillTarget, c custody)) {
	t.Parallel()
	for name, target := range map[string]func(*testing.T, string, string) drillTarget{
		"sqlite": sqliteTarget, "postgres": postgresTarget,
	} {
		t.Run(name, func(t *testing.T) {
			c := newCustody(t)
			run(t, target(t, t.TempDir(), c.recipient(t)), c)
		})
	}
}

// pqNode is one server process: its own datastore handle and its own keyring,
// loaded from the datastore under the root in custody.
type pqNode struct {
	db  *store.DB
	kr  *crypto.Keyring
	svc *service.Transit
}

func newPQNode(t *testing.T, db *store.DB, c custody) pqNode {
	t.Helper()
	kr, err := crypto.LoadKeyring(t.Context(), &keyring.Store{DB: db}, c.rootKey(t))
	if err != nil {
		t.Fatal(err)
	}
	return pqNode{db: db, kr: kr, svc: &service.Transit{
		DB: db, Keyring: kr, Custody: transit.NewRegistry(&transit.Software{Keyring: kr}),
	}}
}

// buildPQInstance is a booted instance whose usr_alice manages and uses transit
// keys, holding one ML-DSA key.
func buildPQInstance(t *testing.T, target drillTarget, c custody) (pqNode, service.TransitKeyView) {
	t.Helper()
	db, _ := buildInstance(t, target, c)
	for _, g := range []struct{ id, capability, env string }{
		{"g_pq_manage", "crypto-manage", "NULL"},
		{"g_pq_use", "crypto-use", "'env_a1'"},
	} {
		execRaw(t, db, `INSERT INTO grants (id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES ('`+g.id+`','usr_alice','`+g.capability+`','org_a','prj_a1',`+g.env+`,`+ts+`)`)
	}
	// Reconciling after a restore drops a grant that has no origin.
	seedOrigins(t, db)
	node := newPQNode(t, db, c)
	return node, mustTransitKey(t, node.svc, service.CreateTransitKeyRequest{Name: "pq-ops", Algorithm: "mldsa65"})
}

var pqMessage = []byte("signed before the event")

func pqSign(t *testing.T, node pqNode, name string) string {
	t.Helper()
	signed, err := node.svc.Sign(t.Context(), service.LocalPrincipal(alice), transitScope, name, pqMessage, 0)
	if err != nil {
		t.Fatal(err)
	}
	return signed.Value
}

// pqVerifies checks a signature through the node and against the published key
// with the standard library alone.
func pqVerifies(t *testing.T, node pqNode, name string, version uint32, publicKey []byte, value string) {
	t.Helper()
	got, err := node.svc.Verify(t.Context(), service.LocalPrincipal(alice), transitScope, name, pqMessage, value)
	if err != nil || !got.Valid || got.KeyVersion != version {
		t.Fatalf("verify v%d = %+v, %v", version, got, err)
	}
	if !independentVerify(t, publicKey, pqMessage, value) {
		t.Fatalf("v%d: the standard library refused the signature", version)
	}
}

func pqRotate(t *testing.T, node pqNode, name string) service.TransitKeyView {
	t.Helper()
	me := service.LocalPrincipal(alice)
	if _, err := node.svc.RotateKey(t.Context(), me, transitScope, name); err != nil {
		t.Fatal(err)
	}
	view, err := node.svc.GetKey(t.Context(), me, transitScope, name)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func pqSealed(t *testing.T, db *store.DB, keyID string) string {
	t.Helper()
	return queryString(t, db, sealedHexQuery(db, keyID))
}

// A restore puts no hold on a transit key, unlike a CA issuer or a rotation
// schedule: it returns the key set as of the backup, usable once the principal
// that uses it has been reconciled.
func TestTransitMLDSA65Restore(t *testing.T) {
	forDrillEngines(t, func(t *testing.T, target drillTarget, c custody) {
		node, key := buildPQInstance(t, target, c)
		me := service.LocalPrincipal(alice)
		pub1 := publicKeyOf(t, key, 1)
		sig1 := pqSign(t, node, key.Name)
		pub2 := publicKeyOf(t, pqRotate(t, node, key.Name), 2)
		sig2 := pqSign(t, node, key.Name)
		sealed := pqSealed(t, node.db, key.ID)
		archive := exportArchive(t, target)

		// After the backup: a version and a signature the restore must not know.
		pqRotate(t, node, key.Name)
		late := pqSign(t, node, key.Name)

		target.destroy(t)
		if err := app.RunRestore(t.Context(), target.cfg, drillLogger(),
			[]string{"run", "--from", archive, "--identity-file", c.identityFile()}, io.Discard, nil, nil); err != nil {
			t.Fatalf("restore: %v", err)
		}
		recoverRestoredTarget(t, target, c)
		restored := newPQNode(t, target.open(t), c)

		if got := pqSealed(t, restored.db, key.ID); got != sealed {
			t.Fatal("the restore changed the sealed ML-DSA material")
		}
		if _, err := restored.svc.Sign(t.Context(), me, transitScope, key.Name, pqMessage, 0); err == nil {
			t.Fatal("an unreconciled principal signed on a restored instance")
		}
		if _, err := (&service.Restore{DB: restored.db}).Reconcile(t.Context(), alice); err != nil {
			t.Fatalf("reconcile: %v", err)
		}

		view, err := restored.svc.GetKey(t.Context(), me, transitScope, key.Name)
		if err != nil || view.State != "active" || view.LatestVersion != 2 {
			t.Fatalf("restored key = %+v, %v", view.TransitKeyRecord, err)
		}
		if !bytes.Equal(publicKeyOf(t, view, 1), pub1) || !bytes.Equal(publicKeyOf(t, view, 2), pub2) {
			t.Fatal("a restored public key differs")
		}
		pqVerifies(t, restored, key.Name, 1, pub1, sig1)
		pqVerifies(t, restored, key.Name, 2, pub2, sig2)
		_, err = restored.svc.Verify(t.Context(), me, transitScope, key.Name, pqMessage, late)
		wantConflictCause(t, err, "version")
		pqVerifies(t, restored, key.Name, 2, pub2, pqSign(t, restored, key.Name))
	})
}

// Transit material is sealed under the project DEK, so the instance walk has
// nothing of it to re-seal: a root rotation, an instance DEK rotation and
// reencrypt --instance leave it in place and usable, also for a node that
// starts afterwards under the new root.
func TestTransitMLDSA65InstanceReencrypt(t *testing.T) {
	forDrillEngines(t, func(t *testing.T, target drillTarget, c custody) {
		node, key := buildPQInstance(t, target, c)
		pub := publicKeyOf(t, key, 1)
		before := pqSign(t, node, key.Name)
		sealed := pqSealed(t, node.db, key.ID)

		rotateRootThroughEveryPhase(t, node.db, c, c.rootKey(t))
		node = newPQNode(t, node.db, c)
		rotation := &service.Rotation{DB: node.db, Keyring: node.kr}
		if _, err := rotation.RotateDEK(t.Context(), service.LocalPrincipal(root), service.DEKScope{Instance: true}); err != nil {
			t.Fatalf("rotate-dek --instance: %v", err)
		}
		res, err := (&service.Reencrypt{DB: node.db, Keyring: node.kr, ChunkPause: -1}).ReencryptInstance(t.Context(), service.LocalPrincipal(root))
		if err != nil || res.RowsMoved == 0 {
			t.Fatalf("reencrypt --instance = %+v, %v", res, err)
		}

		if pqSealed(t, node.db, key.ID) != sealed {
			t.Fatal("the instance walk rewrote project-sealed transit material")
		}
		for _, n := range []pqNode{node, newPQNode(t, node.db, c)} {
			pqVerifies(t, n, key.Name, 1, pub, before)
			pqVerifies(t, n, key.Name, 1, pub, pqSign(t, n, key.Name))
		}
	})
}

// Another node takes over an ML-DSA key from nothing but the datastore and the
// root. On PostgreSQL the first node stays up with its cached keys, as a
// partitioned or slow node would, while the second rotates and re-encrypts; on
// SQLite, a single-process engine, the first is closed before the second opens.
func TestTransitMLDSA65NodeTakeover(t *testing.T) {
	forDrillEngines(t, func(t *testing.T, target drillTarget, c custody) {
		first, key := buildPQInstance(t, target, c)
		me := service.LocalPrincipal(alice)
		pub1 := publicKeyOf(t, key, 1)
		sig1 := pqSign(t, first, key.Name)
		sqlite := first.db.Engine() == store.EngineSQLite
		if sqlite {
			if err := first.db.Close(); err != nil {
				t.Fatal(err)
			}
		}

		second := newPQNode(t, target.open(t), c)
		if !sqlite {
			// With cfg.HA, boot makes each node revalidate its cached project keys.
			first.kr.SetHAFreshness(true)
			second.kr.SetHAFreshness(true)
		}
		pqVerifies(t, second, key.Name, 1, pub1, sig1)
		pqVerifies(t, second, key.Name, 1, pub1, pqSign(t, second, key.Name))
		rotation := &service.Rotation{DB: second.db, Keyring: second.kr}
		if _, err := rotation.RotateDEK(t.Context(), service.LocalPrincipal(root), service.DEKScope{OrgID: string(orgA), ProjectID: string(prjA1)}); err != nil {
			t.Fatal(err)
		}
		sealed := pqSealed(t, second.db, key.ID)
		if _, err := (&service.Reencrypt{DB: second.db, Keyring: second.kr, ChunkPause: -1}).ReencryptProject(t.Context(), service.LocalPrincipal(root), string(orgA), string(prjA1)); err != nil {
			t.Fatal(err)
		}
		if pqSealed(t, second.db, key.ID) == sealed {
			t.Fatal("the second node did not re-seal the ML-DSA material")
		}
		pub2 := publicKeyOf(t, pqRotate(t, second, key.Name), 2)
		sig2 := pqSign(t, second, key.Name)
		if sqlite {
			return
		}

		// The first node has seen neither the new DEK version nor key version 2.
		pqVerifies(t, first, key.Name, 1, pub1, sig1)
		pqVerifies(t, first, key.Name, 2, pub2, sig2)
		pqVerifies(t, first, key.Name, 2, pub2, pqSign(t, first, key.Name))
		view, err := first.svc.GetKey(t.Context(), me, transitScope, key.Name)
		if err != nil || view.LatestVersion != 2 {
			t.Fatalf("first node view = %+v, %v", view.TransitKeyRecord, err)
		}
	})
}

// An older build's own bundle lists only the migrations before 00084, and the
// upgrade gate's source inspection refuses the datastore against that manifest.
// A binary rolled back under a newer bundle takes another path (build matching
// before that inspection, route planning after it), which this test does not run.
func TestTransitMLDSA65OlderBinaryRefused(t *testing.T) {
	const mldsaMigration = 84
	forDrillEngines(t, func(t *testing.T, target drillTarget, c custody) {
		node, _ := buildPQInstance(t, target, c)
		engine := releaseidentity.Engine(node.db.Engine())
		cfg := target.storeConfig()
		installed := upgrade.Config{Engine: engine, Path: cfg.Path, DSN: cfg.DSN}
		directory := "migrations/" + string(engine)

		current, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, directory, engine)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := fs.ReadDir(store.MigrationsFS, directory)
		if err != nil {
			t.Fatal(err)
		}
		older := fstest.MapFS{}
		for _, entry := range entries {
			number, _, _ := strings.Cut(entry.Name(), "_")
			version, err := strconv.Atoi(number)
			if err != nil {
				t.Fatalf("migration name %s: %v", entry.Name(), err)
			}
			if version >= mldsaMigration {
				continue
			}
			name := path.Join(directory, entry.Name())
			data, err := fs.ReadFile(store.MigrationsFS, name)
			if err != nil {
				t.Fatal(err)
			}
			older[name] = &fstest.MapFile{Data: data}
		}
		previous, err := releaseidentity.BuildMigrationManifest(older, directory, engine)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := upgrade.InspectInstalled(t.Context(), installed, current); err != nil {
			t.Fatalf("this binary refuses its own datastore: %v", err)
		}
		if _, err := upgrade.InspectInstalled(t.Context(), installed, previous); !errors.Is(err, upgrade.ErrConflict) {
			t.Fatalf("an older binary's manifest = %v, want %v", err, upgrade.ErrConflict)
		}
	})
}
