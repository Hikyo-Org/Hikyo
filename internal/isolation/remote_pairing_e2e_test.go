package isolation

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/pairing"
	"github.com/Hikyo-Org/hikyo/internal/remotefetch"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// This harness serves the real router, authorizer, datastore and directory.
type pairingInstance struct {
	db        *store.DB
	service   *service.RemotePairings
	remotes   *service.Remotes
	workspace *service.Workspace
	server    *httptest.Server
	pin       string
	requests  atomic.Int64
	handler   http.Handler
	log       *syncBuffer
	// relay, while set, makes the listener an on-path attacker that holds the
	// instance's own TLS key: it terminates the caller's connection and opens
	// another to a backend serving the same instance at the same address.
	relay atomic.Pointer[pairingRelay]
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type pairingRelay struct {
	backend *httptest.Server
	status  atomic.Int64
	tamper  func(*http.Response)
}

func (i *pairingInstance) intercept(t *testing.T, tamper func(*http.Response)) *pairingRelay {
	t.Helper()
	relay := &pairingRelay{backend: httptest.NewTLSServer(i.handler), tamper: tamper}
	t.Cleanup(relay.backend.Close)
	i.relay.Store(relay)
	return relay
}

func (r *pairingRelay) serve(t *testing.T, w http.ResponseWriter, in *http.Request) {
	out, err := http.NewRequestWithContext(in.Context(), in.Method, r.backend.URL+in.URL.RequestURI(), in.Body)
	if err != nil {
		t.Error(err)
		return
	}
	out.Header = in.Header.Clone()
	out.ContentLength = in.ContentLength
	resp, err := r.backend.Client().Do(out)
	if err != nil {
		t.Error(err)
		return
	}
	// tamper may swap the body, so both the original and its replacement close.
	original := resp.Body
	defer func() { _ = original.Close() }()
	r.status.Store(int64(resp.StatusCode))
	if r.tamper != nil {
		r.tamper(resp)
		defer func() { _ = resp.Body.Close() }()
	}
	for name, values := range resp.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func newPairingInstance(t *testing.T, db *store.DB, clock func() time.Time) *pairingInstance {
	t.Helper()
	auth := authService(t, db)
	auth.Now = clock
	fetch, err := remotefetch.New(remotefetch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	i := &pairingInstance{db: db, log: &syncBuffer{}}
	i.remotes = &service.Remotes{DB: db, Keyring: auth.Keyring, Fetch: fetch, Now: clock}
	i.workspace = &service.Workspace{DB: db, Keyring: auth.Keyring, Log: slog.New(slog.NewTextHandler(i.log, nil)), Version: "pairing-e2e", Now: clock}
	i.service = &service.RemotePairings{DB: db, Keyring: auth.Keyring, Remotes: i.remotes, Now: clock}
	execRaw(t, db, `INSERT INTO grants(id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES('g_pairing_directory','usr_root','instance-directory',NULL,NULL,NULL,`+ts+`)`)
	i.handler = server.New(&server.API{Auth: auth, Remotes: i.remotes, Workspace: i.workspace, Pairings: i.service,
		Version: "pairing-e2e", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, nil)
	i.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i.requests.Add(1)
		if relay := i.relay.Load(); relay != nil {
			relay.serve(t, w, r)
			return
		}
		i.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(i.server.Close)
	i.pin = remotefetch.SPKIFingerprint(i.server.Certificate())
	i.service.Origin = i.server.URL
	i.service.ResolveSPKIPin = func(context.Context) (string, error) { return i.pin, nil }
	return i
}

func secondPairingDB(t *testing.T, engine store.Engine) *store.DB {
	t.Helper()
	return seededDB(t, openDistinct(engine))
}

func newPairingCode(t *testing.T) string {
	t.Helper()
	code, err := pairing.NewCode()
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func (i *pairingInstance) invite(t *testing.T, code string) service.PairingInviteCreated {
	t.Helper()
	created, err := i.service.CreateInvite(t.Context(), service.LocalPrincipal(root), service.CreatePairingInvite{
		Phrase: code, Label: "viewing-instance",
		InviteLifetime: time.Hour, CredentialLifetime: 24 * time.Hour})
	if err != nil {
		t.Fatalf("create invitation: %v", err)
	}
	return created
}

func (i *pairingInstance) request(t *testing.T, method, path string, headers http.Header, body any) (int, []byte) {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body, jsonwire.Stable)
		if err != nil {
			t.Fatal("encode request")
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), method, i.server.URL+path, bytes.NewReader(payload))
	if err != nil {
		t.Fatal("construct request")
	}
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := i.server.Client().Do(req)
	if err != nil {
		t.Fatalf("HTTP request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32769))
	if err != nil || len(raw) > 32768 {
		t.Fatal("read bounded response")
	}
	return resp.StatusCode, raw
}

type pairingBundleFixture struct {
	ID         string `json:"id"`
	Origin     string `json:"origin"`
	Pin        string `json:"spki_pin"`
	Capability string `json:"capability"`
}

func decodePairingBundle(t *testing.T, created service.PairingInviteCreated) pairingBundleFixture {
	t.Helper()
	raw, err := base64.RawURLEncoding.Strict().DecodeString(created.InviteBundle)
	if err != nil {
		t.Fatal("decode invitation")
	}
	var bundle pairingBundleFixture
	if json.Unmarshal(raw, &bundle) != nil || bundle.ID == "" || bundle.Capability == "" {
		t.Fatal("invalid invitation shape")
	}
	return bundle
}

// testBinding stands in for one connection's exporter value in service-level
// tests; the HTTP tests below use real ones.
var testBinding = bytes.Repeat([]byte{0x42}, 32)

func deriveRedemption(t *testing.T, code string, created service.PairingInviteCreated, binding []byte) (string, pairing.Session) {
	t.Helper()
	bundle := decodePairingBundle(t, created)
	secret, err := pairing.ParseCode(code)
	if err != nil {
		t.Fatal(err)
	}
	session, err := pairing.Derive(secret, pairing.Transcript{InviteID: bundle.ID, Origin: bundle.Origin, SPKIPin: bundle.Pin, Capability: bundle.Capability}, binding)
	if err != nil {
		t.Fatal(err)
	}
	return bundle.Capability, session
}

type enrolledPeer struct {
	id, token string
	key       []byte
}

func (i *pairingInstance) enroll(t *testing.T, svc *service.RemotePairings) enrolledPeer {
	t.Helper()
	code := newPairingCode(t)
	capability, session := deriveRedemption(t, code, i.invite(t, code), testBinding)
	redeemed, err := svc.Redeem(t.Context(), capability, session.ClientMAC, testBinding)
	if err != nil {
		t.Fatalf("redeem: %v", err)
	}
	confirmation, err := session.ServerMAC(redeemed.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	if !pairing.Equal(redeemed.ServerMAC, confirmation) {
		t.Fatal("serving instance did not confirm the pairing code")
	}
	token, err := crypto.ArtifactFromBody(crypto.ArtifactInstanceConn, session.TokenBody)
	if err != nil {
		t.Fatal(err)
	}
	return enrolledPeer{redeemed.ConnectionID, token, bytes.Clone(session.RequestKey)}
}

const pairingDirectory = "/api/v1/instance/directory"

func (p enrolledPeer) proof(t *testing.T, origin string, binding []byte, at time.Time) string {
	t.Helper()
	proof, err := pairing.GenerateRequestProof(p.key, pairing.RequestClaims{Method: http.MethodGet, URL: origin + pairingDirectory, AccessToken: p.token, IssuedAt: at, Binding: binding})
	if err != nil {
		t.Fatal(err)
	}
	return proof
}

func (p enrolledPeer) actor(t *testing.T, origin string, at time.Time) service.Actor {
	t.Helper()
	return service.PairedConnectionActor(p.token, &service.PairedRequest{Proof: p.proof(t, origin, testBinding, at), Binding: testBinding})
}

// pairingConn is one real TLS connection with its own exporter value.
type pairingConn struct {
	conn    *tls.Conn
	reader  *bufio.Reader
	binding []byte
}

func (i *pairingInstance) connect(t *testing.T, curves ...tls.CurveID) *pairingConn {
	t.Helper()
	target, err := url.Parse(i.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	config := i.server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	config.MinVersion, config.CurvePreferences, config.NextProtos = tls.VersionTLS13, curves, []string{"http/1.1"}
	conn, err := (&tls.Dialer{Config: config}).DialContext(t.Context(), "tcp", target.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	secure := conn.(*tls.Conn)
	out := &pairingConn{conn: secure, reader: bufio.NewReader(secure)}
	if curves == nil {
		state := secure.ConnectionState()
		if out.binding, err = pairing.ChannelBinding(&state); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func (c *pairingConn) send(t *testing.T, method, target string, headers http.Header, body []byte) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// A peer that never answers fails the test here, not at the package timeout.
	if err := c.conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := req.Write(c.conn); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(c.reader, req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32768))
	if err != nil {
		t.Fatal(err)
	}
	return resp, raw
}

func pairedStoredCredential(t *testing.T, i *pairingInstance, id string) (string, enrolledPeer) {
	var sealed []byte
	var err error
	if i.db.Engine() == store.EnginePostgres {
		err = i.db.PG().QueryRow(t.Context(), "SELECT credential_sealed FROM remotes WHERE id=$1", id).Scan(&sealed)
	} else {
		err = i.db.SQLiteRead().QueryRowContext(t.Context(), "SELECT credential_sealed FROM remotes WHERE id=?", id).Scan(&sealed)
	}
	if err != nil {
		t.Fatal("read sealed stored credential")
	}
	plain, err := i.service.Keyring.ForInstance().OpenField(crypto.InstanceFieldAAD{OwnerTable: "remotes", OwnerRowID: id, FieldTag: "credential"}, sealed)
	if err != nil {
		t.Fatal("open stored credential")
	}
	encoded, ok := strings.CutPrefix(string(plain), "hikyo-paired-v2:")
	if !ok {
		t.Fatal("paired credential lost its reserved storage type")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		t.Fatal("decode stored credential")
	}
	var stored struct {
		Version    int    `json:"version"`
		Token      string `json:"token"`
		RequestKey []byte `json:"request_key"`
	}
	if json.Unmarshal(raw, &stored, json.RejectUnknownMembers(true)) != nil || stored.Version != 2 || stored.Token == "" || len(stored.RequestKey) != 32 {
		t.Fatal("invalid stored key-bound credential")
	}
	return string(plain), enrolledPeer{token: stored.Token, key: stored.RequestKey}
}

func TestRemotePairingTwoInstancesAndProofBoundDirectory(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		serving := newPairingInstance(t, db, nil)
		viewing := newPairingInstance(t, secondPairingDB(t, db.Engine()), nil)
		before := remotefetch.Dials()
		prepared, err := viewing.service.Prepare(t.Context(), service.LocalPrincipal(root), service.PreparePairingRequest{})
		if err != nil {
			t.Fatalf("local preparation: %v", err)
		}
		if remotefetch.Dials() != before || serving.requests.Load() != 0 {
			t.Fatal("preparation contacted a remote before invitation creation")
		}
		created := serving.invite(t, prepared.Phrase)
		raw, err := base64.RawURLEncoding.Strict().DecodeString(created.InviteBundle)
		if err != nil {
			t.Fatal("decode invitation")
		}
		if bytes.Contains(raw, []byte(prepared.Phrase)) || bytes.Contains(raw, []byte("request_key")) {
			t.Fatal("invitation discloses requester secret material")
		}
		var altered map[string]jsontext.Value
		if json.Unmarshal(raw, &altered) != nil {
			t.Fatal("decode invitation fields")
		}
		altered["spki_pin"], err = json.Marshal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)), jsonwire.Stable)
		if err != nil {
			t.Fatal("encode altered pin")
		}
		badBundle, err := json.Marshal(altered, jsonwire.Stable)
		if err != nil {
			t.Fatal("encode altered invitation")
		}
		if _, err := viewing.service.Pair(t.Context(), service.LocalPrincipal(root), service.PairRemoteRequest{
			Name: "wrong-pin", RequesterState: prepared.RequesterState, InviteBundle: base64.RawURLEncoding.EncodeToString(badBundle),
		}); err == nil {
			t.Fatal("pairing accepted the wrong TLS pin")
		}
		if serving.requests.Load() != 0 {
			t.Fatal("pairing sent HTTP bytes before accepting the remote TLS pin")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM remote_pairing_invites WHERE consumed_at IS NOT NULL"); n != 0 {
			t.Fatal("wrong TLS pin reached invitation redemption")
		}
		view, err := viewing.service.Pair(t.Context(), service.LocalPrincipal(root), service.PairRemoteRequest{Name: "paired-serving", RequesterState: prepared.RequesterState, InviteBundle: created.InviteBundle})
		if err != nil {
			t.Fatalf("pair against real TLS router: %v", err)
		}
		if view.State != string(remotefetch.OutcomeOK) || view.Identity == "" || view.OrgCount != 2 || view.ProjectCount != 3 {
			t.Fatal("pairing did not fetch the real serving directory")
		}
		if serving.requests.Load() < 2 {
			t.Fatal("pairing did not traverse redemption and authenticated directory")
		}
		if view.Kind != remotefetch.KindPairingV2 || queryInt(t, viewing.db, "SELECT COUNT(*) FROM remotes WHERE connection_kind='pairing-v2'") != 1 {
			t.Fatalf("paired remote kind = %q, want pairing-v2 recorded", view.Kind)
		}
		stored, peer := pairedStoredCredential(t, viewing, view.ID)
		listing, outcome, err := viewing.remotes.Fetch.Directory(t.Context(), serving.server.URL, serving.pin, stored)
		if err != nil || outcome != remotefetch.OutcomeOK || listing.Identity != view.Identity {
			t.Fatal("subsequent directory fetch did not prove the stored pairing key")
		}
		target := serving.server.URL + pairingDirectory
		present := func(proof string) http.Header {
			return http.Header{"Authorization": {"DPoP " + peer.token}, "Dpop": {proof}}
		}
		conn := serving.connect(t)
		proof := peer.proof(t, serving.server.URL, conn.binding, time.Now())
		resp, body := conn.send(t, http.MethodGet, target, present(proof), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("valid directory proof status %d", resp.StatusCode)
		}
		var answer struct {
			Proof string `json:"pairing_proof"`
		}
		if json.Unmarshal(body, &answer) != nil || pairing.VerifyResponseProof(answer.Proof, peer.key, conn.binding, proof) != nil {
			t.Fatal("serving instance did not prove the pairing key on this connection")
		}
		if resp, _ := conn.send(t, http.MethodGet, target, present(proof), nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("replayed directory proof status %d", resp.StatusCode)
		}
		// A proof captured on one connection is worthless on any other.
		captured := peer.proof(t, serving.server.URL, conn.binding, time.Now())
		if resp, _ := serving.connect(t).send(t, http.MethodGet, target, present(captured), nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("proof moved to another connection status %d", resp.StatusCode)
		}
		wrong := enrolledPeer{token: peer.token, key: bytes.Repeat([]byte{9}, 32)}
		_, classical, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		for name, build := range map[string]func(binding []byte) http.Header{
			"missing-proof": func([]byte) http.Header { return http.Header{"Authorization": {"DPoP " + peer.token}} },
			"bearer-downgrade": func(b []byte) http.Header {
				return http.Header{"Authorization": {"Bearer " + peer.token}, "Dpop": {peer.proof(t, serving.server.URL, b, time.Now())}}
			},
			"wrong-key": func(b []byte) http.Header { return present(wrong.proof(t, serving.server.URL, b, time.Now())) },
			"stale": func(b []byte) http.Header {
				return present(peer.proof(t, serving.server.URL, b, time.Now().Add(-pairing.MaxProofAge-2*time.Second)))
			},
			"future": func(b []byte) http.Header {
				return present(peer.proof(t, serving.server.URL, b, time.Now().Add(pairing.MaxFutureSkew+3*time.Second)))
			},
			"oversized": func([]byte) http.Header { return present(strings.Repeat("a", pairing.MaxRequestProofBytes+1)) },
			"classical-dpop-downgrade": func([]byte) http.Header {
				signed, err := pairing.GenerateDPoP(classical, pairing.DPoPClaims{Method: http.MethodGet, URL: target, AccessToken: peer.token, IssuedAt: time.Now().UTC()})
				if err != nil {
					t.Fatal(err)
				}
				return present(signed)
			},
			"duplicate-proof": func(b []byte) http.Header {
				return http.Header{"Authorization": {"DPoP " + peer.token}, "Dpop": {peer.proof(t, serving.server.URL, b, time.Now()), peer.proof(t, serving.server.URL, b, time.Now())}}
			},
		} {
			t.Run(name, func(t *testing.T) {
				c := serving.connect(t)
				if resp, _ := c.send(t, http.MethodGet, target, build(c.binding), nil); resp.StatusCode != http.StatusUnauthorized {
					t.Fatalf("invalid directory presentation status %d", resp.StatusCode)
				}
			})
		}
		if _, err := serving.workspace.ListOrigins(t.Context(), peer.actor(t, serving.server.URL, time.Now())); err == nil {
			t.Fatal("directory credential reached workspace origin administration")
		}
		if _, err := serving.workspace.ListConnections(t.Context(), service.Bearer(peer.token)); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("paired token reached ordinary bearer authentication: %v", err)
		}
		secondUse := service.PairRemoteRequest{Name: "second-use", RequesterState: prepared.RequesterState, InviteBundle: created.InviteBundle}
		if _, err := viewing.service.Pair(t.Context(), service.LocalPrincipal(root), secondUse); !errors.Is(err, service.ErrPairingCodeRetired) {
			t.Fatalf("used code result: %v", err)
		}
		// A requester that lost its claim is still refused by the serving side.
		execRaw(t, viewing.db, "DELETE FROM remote_pairing_codes")
		if _, err := viewing.service.Pair(t.Context(), service.LocalPrincipal(root), secondUse); !errors.Is(err, service.ErrPairingRemoteRefused) {
			t.Fatalf("consumed invitation result: %v", err)
		}

		// An attacker terminating TLS on both sides, even with the serving
		// instance's own key, relays a faithful request and gets nothing.
		relay := serving.intercept(t, nil)
		_, outcome, err = viewing.remotes.Fetch.Directory(t.Context(), serving.server.URL, serving.pin, stored)
		if err == nil || outcome != remotefetch.OutcomeCredentialRejected || relay.status.Load() != http.StatusUnauthorized {
			t.Fatalf("relayed directory fetch: outcome %v, serving status %d, err %v", outcome, relay.status.Load(), err)
		}
		// The viewer also refuses an answer without the remote's proof for its
		// own connection: forged, missing, or copied from the relayed leg.
		for name, tamper := range map[string]func(*http.Response){
			"missing": func(r *http.Response) { r.StatusCode, r.Body = http.StatusOK, io.NopCloser(strings.NewReader("{}")) },
			"forged": func(r *http.Response) {
				r.StatusCode, r.Body = http.StatusOK, io.NopCloser(strings.NewReader(`{"pairing_proof":"`+strings.Repeat("A", 43)+`"}`))
			},
		} {
			serving.intercept(t, func(r *http.Response) { r.Header.Del("Content-Length"); tamper(r) })
			_, outcome, err := viewing.remotes.Fetch.Directory(t.Context(), serving.server.URL, serving.pin, stored)
			if !errors.Is(err, pairing.ErrInvalidProof) || outcome != remotefetch.OutcomeCredentialRejected {
				t.Fatalf("%s response proof: outcome %v, err %v", name, outcome, err)
			}
		}
		serving.relay.Store(nil)
		if _, outcome, err := viewing.remotes.Fetch.Directory(t.Context(), serving.server.URL, serving.pin, stored); err != nil || outcome != remotefetch.OutcomeOK {
			t.Fatalf("direct fetch after the relay left: %v %v", outcome, err)
		}
	})
}

func TestRemotePairingRedemptionRefusesRelayAndDowngrade(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		serving := newPairingInstance(t, db, nil)
		viewing := newPairingInstance(t, secondPairingDB(t, db.Engine()), nil)
		admin := service.LocalPrincipal(root)
		attempt := func() (service.PairingPrepared, service.PairingInviteCreated) {
			t.Helper()
			prepared, err := viewing.service.Prepare(t.Context(), admin, service.PreparePairingRequest{})
			if err != nil {
				t.Fatal(err)
			}
			return prepared, serving.invite(t, prepared.Phrase)
		}
		pair := func(prepared service.PairingPrepared, bundle string) error {
			_, err := viewing.service.Pair(t.Context(), admin, service.PairRemoteRequest{Name: "refused", RequesterState: prepared.RequesterState, InviteBundle: bundle})
			return err
		}
		consumed := func() int64 {
			return queryInt(t, db, "SELECT COUNT(*) FROM remote_pairing_invites WHERE consumed_at IS NOT NULL")
		}

		// Relay with the same certificate and key: the pin passes, the exporter
		// does not.
		prepared, created := attempt()
		relay := serving.intercept(t, nil)
		if err := pair(prepared, created.InviteBundle); !errors.Is(err, service.ErrPairingRemoteRefused) || relay.status.Load() != http.StatusUnauthorized {
			t.Fatalf("relayed redemption: status %d, err %v", relay.status.Load(), err)
		}
		serving.relay.Store(nil)
		if err := pair(prepared, created.InviteBundle); !errors.Is(err, service.ErrPairingRemoteRefused) || consumed() != 1 {
			t.Fatalf("invitation survived a failed redemption: %v", err)
		}

		// A forged confirmation stores nothing on the viewing side.
		prepared, created = attempt()
		serving.intercept(t, func(r *http.Response) {
			r.StatusCode = http.StatusCreated
			r.Header.Del("Content-Length")
			r.Body = io.NopCloser(strings.NewReader(`{"connection_id":"icn_forged","server_mac":"` + strings.Repeat("A", 43) + `"}`))
		})
		if err := pair(prepared, created.InviteBundle); !errors.Is(err, service.ErrPairingUnconfirmed) {
			t.Fatalf("forged confirmation: %v", err)
		}
		// A peer without the v2 route is never retried with v1.
		prepared, created = attempt()
		before := serving.requests.Load()
		serving.intercept(t, func(r *http.Response) { r.StatusCode = http.StatusNotFound })
		if err := pair(prepared, created.InviteBundle); !errors.Is(err, service.ErrPairingUnsupported) || serving.requests.Load() != before+1 {
			t.Fatalf("peer without protocol v2: %v", err)
		}
		serving.relay.Store(nil)

		// v1 artifacts are refused before any network use.
		prepared, created = attempt()
		raw, err := base64.RawURLEncoding.Strict().DecodeString(created.InviteBundle)
		if err != nil {
			t.Fatal(err)
		}
		before = serving.requests.Load()
		old := base64.RawURLEncoding.EncodeToString(bytes.Replace(raw, []byte(`"version":2`), []byte(`"version":1`), 1))
		if err := pair(prepared, old); !errors.Is(err, service.ErrPairingOutdated) {
			t.Fatalf("v1 invitation: %v", err)
		}
		sealed, err := viewing.service.Keyring.ForInstance().SealField(crypto.InstanceFieldAAD{OwnerTable: "remote_pairing_request", OwnerRowID: string(root), FieldTag: "requester"}, []byte(`{"version":1,"phrase":"old"}`))
		if err != nil {
			t.Fatal(err)
		}
		if err := pair(service.PairingPrepared{RequesterState: base64.RawURLEncoding.EncodeToString(sealed)}, created.InviteBundle); !errors.Is(err, service.ErrPairingOutdated) {
			t.Fatalf("v1 continuation: %v", err)
		}
		if err := pair(prepared, strings.Repeat("a", 8193)); !errors.Is(err, service.ErrPairingInvalid) {
			t.Fatalf("oversized invitation: %v", err)
		}
		if serving.requests.Load() != before {
			t.Fatal("refused artifacts reached the serving instance")
		}
		for _, path := range []string{"start", "finish"} {
			body := map[string]string{"invite_capability": decodePairingBundle(t, created).Capability, "public_jwk": "{}"}
			if path == "finish" {
				body = map[string]string{"exchange": decodePairingBundle(t, created).Capability, "client_message": "{}", "proof": "x"}
			}
			if status, raw := serving.request(t, http.MethodPost, "/api/v1/auth/pairing/"+path, nil, body); status != http.StatusConflict {
				t.Fatalf("v1 %s status %d: %s", path, status, raw)
			}
		}

		// A connection outside the strict profile spends nothing.
		unspent := consumed()
		capability, session := deriveRedemption(t, prepared.Phrase, created, testBinding)
		body, err := json.Marshal(map[string]string{"invite_capability": capability, "client_mac": base64.RawURLEncoding.EncodeToString(session.ClientMAC)}, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		const redeem = "/api/v1/auth/pairing/v2/redeem"
		if resp, raw := serving.connect(t, tls.X25519).send(t, http.MethodPost, serving.server.URL+redeem, nil, body); resp.StatusCode != http.StatusConflict {
			t.Fatalf("classical-group redemption status %d: %s", resp.StatusCode, raw)
		}
		for name, mac := range map[string]string{"short": strings.Repeat("A", 42), "long": strings.Repeat("A", 44)} {
			if status, _ := serving.request(t, http.MethodPost, redeem, nil, map[string]string{"invite_capability": capability, "client_mac": mac}); status != http.StatusBadRequest {
				t.Fatalf("%s client MAC status %d", name, status)
			}
		}
		if consumed() != unspent {
			t.Fatal("refused connection consumed the invitation")
		}

		// A classical-only listener is refused by the requester.
		classical := httptest.NewUnstartedServer(serving.handler)
		classical.TLS = &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}}
		classical.StartTLS()
		t.Cleanup(classical.Close)
		serving.service.Origin = classical.URL
		prepared, created = attempt()
		if err := pair(prepared, created.InviteBundle); !errors.Is(err, service.ErrPairingChannel) {
			t.Fatalf("classical-only listener: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM instance_connections"); n != 0 {
			t.Fatal("refused redemption minted a connection")
		}
		if n := queryInt(t, viewing.db, "SELECT COUNT(*) FROM remotes"); n != 0 {
			t.Fatal("refused redemption committed a remote")
		}
	})
}

func TestRemotePairingLegacyConnectionWorksAndDegrades(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		serving := newPairingInstance(t, db, nil)
		viewing := newPairingInstance(t, secondPairingDB(t, db.Engine()), nil)
		peer := serving.enroll(t, serving.service)
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		public := jose.JSONWebKey{Key: key.Public(), Algorithm: string(jose.EdDSA), Use: "sig"}
		thumbprint, err := pairing.PublicKeyThumbprint(public)
		if err != nil {
			t.Fatal(err)
		}
		jwk, err := json.Marshal(public, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		// A connection as pairing protocol v1 left it.
		execRaw(t, db, "UPDATE remote_paired_connections SET protocol=1, pop_key_sealed=NULL, public_jwk='"+string(jwk)+"', thumbprint='"+thumbprint+"'")
		execRaw(t, db, "UPDATE instance_connections SET expires_at='2099-01-01T00:00:00Z'")
		legacy, err := json.Marshal(map[string]any{"version": 1, "token": peer.token, "private_key": []byte(key)}, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		stored := "hikyo-paired-v1:" + base64.RawURLEncoding.EncodeToString(legacy)
		if _, outcome, err := viewing.remotes.Fetch.Directory(t.Context(), serving.server.URL, serving.pin, stored); err != nil || outcome != remotefetch.OutcomeOK {
			t.Fatalf("v1 connection stopped working: %v %v", outcome, err)
		}
		if !strings.Contains(serving.log.String(), "protocol v1") {
			t.Fatalf("v1 use was not logged: %q", serving.log.String())
		}
		// The v2 proof form does not open a v1 connection.
		conn := serving.connect(t)
		if resp, _ := conn.send(t, http.MethodGet, serving.server.URL+pairingDirectory, http.Header{"Authorization": {"DPoP " + peer.token}, "Dpop": {peer.proof(t, serving.server.URL, conn.binding, time.Now())}}, nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("v2 proof against a v1 connection status %d", resp.StatusCode)
		}
		for _, tc := range []struct {
			at       time.Time
			severity string
		}{{pairing.V1DegradedFrom().Add(-time.Second), "warn"}, {pairing.V1DegradedFrom(), "error"}} {
			// The viewing side grades its own v1 entry the same way, and does
			// not claim "none" while a kind is unrecorded.
			viewingFinding := func() (string, string) {
				health, err := (&service.Retention{DB: viewing.db, Now: func() time.Time { return tc.at }}).GetHealth(t.Context(), service.LocalPrincipal(root))
				if err != nil {
					t.Fatal(err)
				}
				for _, finding := range health.Diagnostics.Findings {
					if finding.Code == "remote-pairing-protocol" {
						return finding.Severity, finding.Message
					}
				}
				return "", ""
			}
			viewingSeverity := func() string {
				severity, _ := viewingFinding()
				return severity
			}
			execRaw(t, viewing.db, "DELETE FROM remotes")
			if got := viewingSeverity(); got != "ok" {
				t.Fatalf("viewing diagnostics without remotes = %q, want ok", got)
			}
			execRaw(t, viewing.db, "INSERT INTO remotes (id, name, url, spki_pin, credential_sealed, created_at, created_by) VALUES ('rmt_v1','v1','https://v1.example','pin','x',"+ts+",'usr_root')")
			if got := viewingSeverity(); got != "unknown" {
				t.Fatalf("viewing diagnostics with an unrecorded entry = %q, want unknown", got)
			}
			execRaw(t, viewing.db, "UPDATE remotes SET connection_kind='pairing-v1'")
			if got := viewingSeverity(); got != tc.severity {
				t.Fatalf("viewing diagnostics at %s = %q, want %q", tc.at, got, tc.severity)
			}
			// An unrecorded entry beside a v1 one is named, not hidden by it.
			execRaw(t, viewing.db, "INSERT INTO remotes (id, name, url, spki_pin, credential_sealed, created_at, created_by) VALUES ('rmt_old','old','https://old.example','pin','x',"+ts+",'usr_root')")
			if severity, message := viewingFinding(); severity != tc.severity || !strings.Contains(message, "1 more have no recorded connection kind") {
				t.Fatalf("viewing diagnostics with v1 and unrecorded entries = %q %q", severity, message)
			}
			health, err := (&service.Retention{DB: db, Now: func() time.Time { return tc.at }}).GetHealth(t.Context(), service.LocalPrincipal(root))
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, finding := range health.Diagnostics.Findings {
				if finding.Code == "pairing-protocol" {
					got = finding.Severity
				}
			}
			if got != tc.severity {
				t.Fatalf("diagnostics at %s = %q, want %q", tc.at, got, tc.severity)
			}
		}
	})
}

func TestRemotePairingInvitationAuthorityAndLifecycle(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		now := time.Now().UTC()
		clock := func() time.Time { return now }
		i := newPairingInstance(t, db, clock)
		ctx := t.Context()
		prepared, err := i.service.Prepare(ctx, service.LocalPrincipal(root), service.PreparePairingRequest{})
		if err != nil {
			t.Fatal(err)
		}
		req := service.CreatePairingInvite{Phrase: prepared.Phrase, Label: "authority-probe", InviteLifetime: time.Hour, CredentialLifetime: 24 * time.Hour}
		for name, actor := range map[string]service.Actor{"anonymous": {}, "unprivileged": service.LocalPrincipal(nobody)} {
			t.Run(name, func(t *testing.T) {
				if _, err := i.service.CreateInvite(ctx, actor, req); err == nil {
					t.Fatal("unprivileged invitation creation succeeded")
				}
				if _, err := i.service.ListInvites(ctx, actor); err == nil {
					t.Fatal("unprivileged invitation listing succeeded")
				}
				if _, err := i.service.Prepare(ctx, actor, service.PreparePairingRequest{}); err == nil {
					t.Fatal("unprivileged requester preparation succeeded")
				}
			})
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM remote_pairing_invites"); n != 0 {
			t.Fatal("refused administrators created invitation state")
		}
		if status, _ := i.request(t, http.MethodGet, "/api/v1/instance/pairing-invites", nil, nil); status != http.StatusUnauthorized {
			t.Fatalf("anonymous invitation listing status%d", status)
		}
		if status, _ := i.request(t, http.MethodPost, "/api/v1/instance/pairing-invites", nil, map[string]any{
			"phrase": prepared.Phrase, "label": "anonymous-create",
			"invite_lifetime_seconds": 3600, "credential_lifetime_seconds": 86400,
		}); status != http.StatusUnauthorized {
			t.Fatalf("anonymous invitation creation status%d", status)
		}
		unknown, _, err := crypto.NewArtifact(crypto.ArtifactHandoffCode)
		if err != nil {
			t.Fatal(err)
		}
		mac := bytes.Repeat([]byte{1}, 32)
		if _, err := i.service.Redeem(ctx, unknown, mac, testBinding); !errors.Is(err, service.ErrPairingInvalid) {
			t.Fatalf("unknown capability result: %v", err)
		}
		for _, kind := range []string{"revoked", "expired", "epoch"} {
			t.Run(kind, func(t *testing.T) {
				code := newPairingCode(t)
				created := i.invite(t, code)
				capability, session := deriveRedemption(t, code, created, testBinding)
				switch kind {
				case "revoked":
					if err := i.service.RevokeInvite(ctx, service.LocalPrincipal(root), created.Invite.ID); err != nil {
						t.Fatal(err)
					}
				case "expired":
					now = now.Add(time.Hour + time.Second)
				case "epoch":
					execRaw(t, db, "UPDATE auth_instance_state SET credential_epoch=credential_epoch+1")
				}
				if _, err := i.service.Redeem(ctx, capability, session.ClientMAC, testBinding); !errors.Is(err, service.ErrPairingInvalid) {
					t.Fatalf("unusable invitation result: %v", err)
				}
			})
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM instance_connections"); n != 0 {
			t.Fatal("unusable invitation minted a connection")
		}
	})
}

func TestRemotePairingAutomaticIdentityAuthorization(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		i := newPairingInstance(t, db, nil)
		ctx := t.Context()
		var resolutions atomic.Int64
		i.service.ResolveSPKIPin = func(context.Context) (string, error) {
			resolutions.Add(1)
			return i.pin, nil
		}
		req := service.CreatePairingInvite{Phrase: newPairingCode(t), Label: "automatic-identity", InviteLifetime: time.Hour, CredentialLifetime: 24 * time.Hour}
		for _, actor := range []service.Actor{{}, service.LocalPrincipal(nobody)} {
			if _, err := i.service.CreateInvite(ctx, actor, req); err == nil {
				t.Fatal("unauthorized actor created invitation")
			}
			if _, err := i.service.ListInvites(ctx, actor); err == nil {
				t.Fatal("unauthorized actor listed invitation configuration")
			}
		}
		if status, _ := i.request(t, http.MethodGet, "/api/v1/instance/pairing-invites", nil, nil); status != http.StatusUnauthorized {
			t.Fatalf("anonymous invitation listing status%d", status)
		}
		if status, _ := i.request(t, http.MethodPost, "/api/v1/instance/pairing-invites", nil, map[string]any{
			"phrase": req.Phrase, "label": req.Label, "invite_lifetime_seconds": 3600, "credential_lifetime_seconds": 86400,
		}); status != http.StatusUnauthorized {
			t.Fatalf("anonymous invitation creation status%d", status)
		}
		if resolutions.Load() != 0 {
			t.Fatal("unauthorized actor invoked TLS identity resolution")
		}
		listed, err := i.service.ListInvites(ctx, service.LocalPrincipal(root))
		if err != nil || listed.Origin != i.server.URL || listed.ConfigurationError != "" {
			t.Fatal("authorized listing omitted configured pairing identity")
		}
		adminToken := mintReauthedSession(t, db, root, "")
		headers := http.Header{"Authorization": {"Bearer " + adminToken}}
		if status, _ := i.request(t, http.MethodGet, "/api/v1/instance/pairing-invites", headers, nil); status != http.StatusOK {
			t.Fatalf("authorized invitation listing status%d", status)
		}
		if resolutions.Load() != 0 {
			t.Fatal("listing configuration invoked TLS identity resolution")
		}
		i.service.ConfigurationError = "The public HTTPS address is not configured."
		listed, err = i.service.ListInvites(ctx, service.LocalPrincipal(root))
		if err != nil || listed.ConfigurationError != i.service.ConfigurationError {
			t.Fatal("listing did not expose the static configuration refusal")
		}
		if _, err := i.service.CreateInvite(ctx, service.LocalPrincipal(root), req); err == nil {
			t.Fatal("invalid serving configuration created invitation")
		}
		if resolutions.Load() != 0 || queryInt(t, db, "SELECT COUNT(*) FROM remote_pairing_invites") != 0 {
			t.Fatal("invalid configuration resolved TLS or created invitation state")
		}
		i.service.ConfigurationError = ""
		created, err := i.service.CreateInvite(ctx, service.LocalPrincipal(root), req)
		if err != nil || resolutions.Load() != 1 {
			t.Fatal("authorized creation did not resolve TLS identity exactly once")
		}
		if created.Invite.Origin != i.server.URL || created.Invite.SPKIPin != i.pin {
			t.Fatal("invitation did not use server-owned identity")
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(created.InviteBundle)
		if err != nil {
			t.Fatal("decode server-owned invitation")
		}
		var bundle struct {
			Origin string `json:"origin"`
			Pin    string `json:"spki_pin"`
		}
		if json.Unmarshal(raw, &bundle) != nil || bundle.Origin != i.server.URL || bundle.Pin != i.pin {
			t.Fatal("invitation bundle identity differs from server configuration")
		}
		for _, injected := range []string{"origin", "spki_pin"} {
			body := map[string]any{"phrase": req.Phrase, "label": "injected-identity", "invite_lifetime_seconds": 3600, "credential_lifetime_seconds": 86400, injected: "https://attacker.invalid"}
			if status, _ := i.request(t, http.MethodPost, "/api/v1/instance/pairing-invites", headers, body); status != http.StatusBadRequest {
				t.Fatalf("HTTP request accepted removed identity field %s: status%d", injected, status)
			}
		}
		if resolutions.Load() != 1 || queryInt(t, db, "SELECT COUNT(*) FROM remote_pairing_invites") != 1 {
			t.Fatal("rejected identity injection resolved TLS or created invitation state")
		}
		req.Phrase = newPairingCode(t)
		i.service.ResolveSPKIPin = func(context.Context) (string, error) {
			resolutions.Add(1)
			return "", errors.New("private TLS resolver diagnostic")
		}
		if _, err := i.service.CreateInvite(ctx, service.LocalPrincipal(root), req); err == nil {
			t.Fatal("failed TLS resolution created invitation")
		}
		if resolutions.Load() != 2 || queryInt(t, db, "SELECT COUNT(*) FROM remote_pairing_invites") != 1 {
			t.Fatal("failed TLS resolution persisted invitation state")
		}
		// The callback mutates authority while no service transaction is held.
		// Creation must resolve the caller again before writing the invitation.
		execRaw(t, db, `INSERT INTO grants(id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES('g_pairing_late_admin','usr_nobody','instance-config',NULL,NULL,NULL,`+ts+`)`)
		i.service.ResolveSPKIPin = func(context.Context) (string, error) {
			resolutions.Add(1)
			execRaw(t, db, `DELETE FROM grants WHERE id='g_pairing_late_admin'`)
			return i.pin, nil
		}
		if _, err := i.service.CreateInvite(ctx, service.LocalPrincipal(nobody), req); err == nil {
			t.Fatal("administrator revoked during TLS resolution created invitation")
		}
		if resolutions.Load() != 3 || queryInt(t, db, "SELECT COUNT(*) FROM remote_pairing_invites") != 1 {
			t.Fatal("creation failed to reauthorize after TLS identity resolution")
		}
	})
}

func TestRemotePairingCodeIsSingleUse(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		i := newPairingInstance(t, db, nil)
		code := newPairingCode(t)
		created := i.invite(t, code)
		// A second invitation under the same code is refused, however typed.
		if _, err := i.service.CreateInvite(t.Context(), service.LocalPrincipal(root), service.CreatePairingInvite{Phrase: strings.ToLower(code), Label: "again", InviteLifetime: time.Hour, CredentialLifetime: 24 * time.Hour}); !errors.Is(err, service.ErrPairingCodeUsed) {
			t.Fatalf("reused code: %v", err)
		}
		capability, wrong := deriveRedemption(t, newPairingCode(t), created, testBinding)
		if _, err := i.service.Redeem(t.Context(), capability, wrong.ClientMAC, testBinding); !errors.Is(err, service.ErrPairingInvalid) {
			t.Fatalf("wrong code: %v", err)
		}
		// The right code fails now: the failed attempt's consumption survived.
		_, right := deriveRedemption(t, code, created, testBinding)
		if _, err := i.service.Redeem(t.Context(), capability, right.ClientMAC, testBinding); !errors.Is(err, service.ErrPairingInvalid) {
			t.Fatalf("second guess: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM instance_connections"); n != 0 {
			t.Fatal("failed redemption minted a connection")
		}
		// A MAC for another connection is a wrong MAC.
		code = newPairingCode(t)
		capability, moved := deriveRedemption(t, code, i.invite(t, code), testBinding)
		if _, err := i.service.Redeem(t.Context(), capability, moved.ClientMAC, bytes.Repeat([]byte{7}, 32)); !errors.Is(err, service.ErrPairingInvalid) {
			t.Fatalf("exporter mismatch: %v", err)
		}
	})
}

func TestRemotePairingRedeemExpiringBehindLockSpendsNothing(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		start := time.Now().UTC()
		var armed atomic.Bool
		var reads atomic.Int64
		// Once armed, only the first reading precedes the expiry: the second is
		// the one taken after the instance lock.
		i := newPairingInstance(t, db, func() time.Time {
			if armed.Load() && reads.Add(1) > 1 {
				return start.Add(2 * time.Hour)
			}
			return start
		})
		code := newPairingCode(t)
		capability, session := deriveRedemption(t, code, i.invite(t, code), testBinding)
		armed.Store(true)
		if _, err := i.service.Redeem(t.Context(), capability, session.ClientMAC, testBinding); !errors.Is(err, service.ErrPairingInvalid) {
			t.Fatalf("redemption that expired behind the lock: %v", err)
		}
		if reads.Load() < 2 {
			t.Fatal("redemption never re-read the clock")
		}
		for _, query := range []string{"SELECT COUNT(*) FROM remote_pairing_invites WHERE consumed_at IS NOT NULL", "SELECT COUNT(*) FROM instance_connections"} {
			if n := queryInt(t, db, query); n != 0 {
				t.Fatalf("expired redemption left state: %s = %d", query, n)
			}
		}
	})
}

func TestRemotePairingRequesterCodePairsOneRemote(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		serving := newPairingInstance(t, db, nil)
		viewing := newPairingInstance(t, secondPairingDB(t, db.Engine()), nil)
		admin := service.LocalPrincipal(root)
		prepared, err := viewing.service.Prepare(t.Context(), admin, service.PreparePairingRequest{})
		if err != nil {
			t.Fatal(err)
		}
		pair := func(name, bundle string) error {
			_, err := viewing.service.Pair(t.Context(), admin, service.PairRemoteRequest{Name: name, RequesterState: prepared.RequesterState, InviteBundle: bundle})
			return err
		}
		// A second serving instance has no record of the code, so it invites.
		reinvite := func() string {
			execRaw(t, db, "DELETE FROM remote_pairing_codes")
			return serving.invite(t, prepared.Phrase).InviteBundle
		}
		if err := pair("first", serving.invite(t, prepared.Phrase).InviteBundle); err != nil {
			t.Fatalf("first pairing: %v", err)
		}
		if err := viewing.remotes.RemoveRemote(t.Context(), admin, "first"); err != nil {
			t.Fatal(err)
		}
		bundle := reinvite()
		sent := serving.requests.Load()
		if err := pair("second", bundle); !errors.Is(err, service.ErrPairingCodeRetired) {
			t.Fatalf("second pairing under one code: %v", err)
		}
		if serving.requests.Load() != sent || queryInt(t, db, "SELECT COUNT(*) FROM remote_pairing_invites WHERE consumed_at IS NULL") != 1 {
			t.Fatal("a used code reached the serving instance")
		}
		if n := queryInt(t, viewing.db, "SELECT COUNT(*) FROM remotes"); n != 0 {
			t.Fatal("used code committed a remote")
		}

		// A claim that lands while the redemption is in flight loses at commit.
		prepared, err = viewing.service.Prepare(t.Context(), admin, service.PreparePairingRequest{})
		if err != nil {
			t.Fatal(err)
		}
		code, err := pairing.ParseCode(prepared.Phrase)
		if err != nil {
			t.Fatal(err)
		}
		bundle = serving.invite(t, prepared.Phrase).InviteBundle
		var raced atomic.Bool
		inner := serving.handler
		serving.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if raced.CompareAndSwap(false, true) {
				if err := tx.Write(r.Context(), viewing.db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
					_, err := az.ClaimRemotePairingCode(ctx, crypto.ArtifactVerifier(string(code)))
					return err
				}); err != nil {
					t.Error(err)
				}
			}
			inner.ServeHTTP(w, r)
		})
		if err := pair("raced", bundle); !errors.Is(err, service.ErrPairingCodeSpent) {
			t.Fatalf("raced pairing: %v", err)
		}
		if !raced.Load() || queryInt(t, viewing.db, "SELECT COUNT(*) FROM remotes") != 0 {
			t.Fatal("a claim lost to a race committed a remote")
		}
	})
}

func TestRemotePairingPruneClearsDeadKeys(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		i := newPairingInstance(t, db, nil)
		live, expired := i.enroll(t, i.service), i.enroll(t, i.service)
		stale, indefinite := i.enroll(t, i.service), i.enroll(t, i.service)
		boundary := i.enroll(t, i.service)
		execRaw(t, db, "UPDATE instance_connections SET expires_at='2000-01-01T00:00:00Z' WHERE id='"+expired.id+"'")
		// Live for another 300 µs at the prune instant; millisecond rounding once cleared it early.
		at := time.Now().UTC().Truncate(time.Millisecond).Add(100 * time.Microsecond)
		execRaw(t, db, "UPDATE instance_connections SET expires_at='"+at.Add(300*time.Microsecond).Format("2006-01-02T15:04:05.000000Z")+"' WHERE id='"+boundary.id+"'")
		i.service.Now = func() time.Time { return at }
		execRaw(t, db, "UPDATE instance_connections SET credential_epoch=credential_epoch+1 WHERE id='"+stale.id+"'")
		execRaw(t, db, "UPDATE instance_connections SET lifetime='indefinite',expires_at=NULL WHERE id='"+indefinite.id+"'")
		// Any invitation prunes pairing state.
		i.invite(t, newPairingCode(t))
		for name, want := range map[string]struct {
			id      string
			cleared int64
		}{"live": {live.id, 0}, "expired": {expired.id, 1}, "stale epoch": {stale.id, 1}, "indefinite": {indefinite.id, 0}, "boundary": {boundary.id, 0}} {
			// The row must survive: a pruned row would also count as zero cleared.
			row := "SELECT COUNT(*) FROM remote_paired_connections WHERE connection_id='" + want.id + "'"
			if n := queryInt(t, db, row); n != 1 {
				t.Errorf("%s connection: rows=%d, want 1", name, n)
			}
			if n := queryInt(t, db, row+" AND pop_key_sealed IS NULL"); int64(n) != want.cleared {
				t.Errorf("%s connection: cleared=%d, want %d", name, n, want.cleared)
			}
		}
	})
}

func TestRemotePairingRevocationClearsSealedKey(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		i := newPairingInstance(t, db, nil)
		revoked := i.enroll(t, i.service)
		i.enroll(t, i.service)
		if err := i.workspace.RevokeConnection(t.Context(), service.LocalPrincipal(root), revoked.id); err != nil {
			t.Fatal(err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM remote_paired_connections WHERE pop_key_sealed IS NULL AND connection_id='"+revoked.id+"'"); n != 1 {
			t.Fatal("revocation kept the sealed pairing key")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM remote_paired_connections WHERE pop_key_sealed IS NOT NULL"); n != 1 {
			t.Fatal("revocation reached another connection's key")
		}
		if _, err := i.workspace.Serve(t.Context(), revoked.actor(t, i.server.URL, time.Now())); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("revoked connection authenticated: %v", err)
		}
	})
}

func TestRemotePairingConcurrentRedeemMintsOnce(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		i := newPairingInstance(t, db, nil)
		code := newPairingCode(t)
		capability, session := deriveRedemption(t, code, i.invite(t, code), testBinding)
		// Model two nodes, each loading keyring custody independently.
		peer := &service.RemotePairings{DB: db, Keyring: reloadProbeKeyring(t, db), Remotes: i.remotes}
		gate := make(chan struct{})
		results := make(chan error, 2)
		ctx := t.Context()
		for _, svc := range []*service.RemotePairings{i.service, peer} {
			go func(svc *service.RemotePairings) {
				<-gate
				_, err := svc.Redeem(ctx, capability, session.ClientMAC, testBinding)
				results <- err
			}(svc)
		}
		close(gate)
		success := 0
		var unexpected error
		for range 2 {
			err := <-results
			if err == nil {
				success++
			} else if !errors.Is(err, service.ErrPairingInvalid) {
				unexpected = err
			}
		}
		if unexpected != nil {
			t.Fatalf("concurrent redemption returned unexpected error: %v", unexpected)
		}
		if success != 1 {
			t.Fatalf("concurrent redemption successes=%d, want 1", success)
		}
		for _, table := range []string{"instance_connections", "remote_paired_connections"} {
			if n := queryInt(t, db, "SELECT COUNT(*) FROM "+table); n != 1 {
				t.Fatalf("%s count=%d, want 1", table, n)
			}
		}
	})
}

func TestRemotePairingSupportedRestoreRetiresOldInvitation(t *testing.T) {
	forDistinctEngines(t, func(t *testing.T, db *store.DB) {
		now := time.Now().UTC()
		i := newPairingInstance(t, db, func() time.Time { return now })
		code := newPairingCode(t)
		capability, session := deriveRedemption(t, code, i.invite(t, code), testBinding)
		// Freeze time across real archive restore and recovery. A refusal must
		// come from restored authority retirement, not accidental expiration.
		db = restoreIsolationFixture(t, db)
		if _, err := (&service.Restore{DB: db}).Reconcile(t.Context(), root); err != nil {
			t.Fatal(err)
		}
		restored := &service.RemotePairings{DB: db, Keyring: authService(t, db).Keyring, Now: func() time.Time { return now }, Origin: i.server.URL, ResolveSPKIPin: i.service.ResolveSPKIPin}
		if _, err := restored.Redeem(t.Context(), capability, session.ClientMAC, testBinding); !errors.Is(err, service.ErrPairingInvalid) {
			t.Fatalf("pre-restore invitation result: %v", err)
		}
		code = newPairingCode(t)
		fresh, err := restored.CreateInvite(t.Context(), service.LocalPrincipal(root), service.CreatePairingInvite{
			Phrase: code, Label: "fresh-after-restore",
			InviteLifetime: time.Hour, CredentialLifetime: 24 * time.Hour,
		})
		if err != nil {
			t.Fatalf("fresh restored invitation: %v", err)
		}
		capability, session = deriveRedemption(t, code, fresh, testBinding)
		if _, err := restored.Redeem(t.Context(), capability, session.ClientMAC, testBinding); err != nil {
			t.Fatalf("fresh restored redemption: %v", err)
		}
	})
}

func TestRemotePairingSealedStateSurvivesInstanceReencryption(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		i := newPairingInstance(t, db, nil)
		peer := i.enroll(t, i.service)
		code := newPairingCode(t)
		capability, session := deriveRedemption(t, code, i.invite(t, code), testBinding)
		rotation := &service.Rotation{DB: db, Keyring: i.service.Keyring}
		rotated, err := rotation.RotateDEK(t.Context(), service.LocalPrincipal(root), service.DEKScope{Instance: true})
		if err != nil {
			t.Fatal(err)
		}
		reencrypt := &service.Reencrypt{DB: db, Keyring: i.service.Keyring, ChunkSize: 1, ChunkPause: -1}
		if _, err := reencrypt.ReencryptInstance(t.Context(), service.LocalPrincipal(root)); err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{"SELECT pake_sealed FROM remote_pairing_invites WHERE consumed_at IS NULL", "SELECT pop_key_sealed FROM remote_paired_connections"} {
			var sealed []byte
			if db.Engine() == store.EnginePostgres {
				err = db.PG().QueryRow(t.Context(), query).Scan(&sealed)
			} else {
				err = db.SQLiteRead().QueryRowContext(t.Context(), query).Scan(&sealed)
			}
			if err != nil {
				t.Fatal("read reencrypted pairing state")
			}
			version, err := crypto.RecordKeyVersion(sealed)
			if err != nil || version != rotated.Version {
				t.Fatal("pairing secret remained under retiring instance key")
			}
		}
		keyring := reloadProbeKeyring(t, db)
		node := &service.RemotePairings{DB: db, Keyring: keyring}
		if _, err := node.Redeem(t.Context(), capability, session.ClientMAC, testBinding); err != nil {
			t.Fatalf("reencrypted cross-process invitation: %v", err)
		}
		workspace := &service.Workspace{DB: db, Keyring: keyring, Version: "pairing-reencrypt"}
		if _, err := workspace.Serve(t.Context(), peer.actor(t, i.server.URL, time.Now())); err != nil {
			t.Fatalf("reencrypted pairing key: %v", err)
		}
	})
}

func TestRemotePairingRestoreEpochExceedsArchivedPairingStamps(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		i := newPairingInstance(t, db, nil)
		i.invite(t, newPairingCode(t))
		// Archive stamps are attacker-controlled; advancing merely from the
		// live counter could activate a forged future-stamped invitation.
		execRaw(t, db, "UPDATE remote_pairing_invites SET credential_epoch=40")
		if err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
			if err := az.AdvanceRestoreEpoch(ctx, time.Now().UTC()); err != nil {
				return err
			}
			_, err := az.RestoreState(ctx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if n := queryInt(t, db, "SELECT credential_epoch FROM auth_instance_state"); n != 41 {
			t.Fatalf("restored credential epoch=%d, want 41", n)
		}
	})
}

func TestRemotePairingRestoreEpochSupportsHistoricalAbsentTables(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		for _, table := range []string{"remote_pairing_replays", "remote_paired_connections", "remote_pairing_invites", "remote_pairing_codes"} {
			execRaw(t, db, "DROP TABLE "+table)
		}
		if err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
			if err := az.AdvanceRestoreEpoch(ctx, time.Now().UTC()); err != nil {
				return err
			}
			// On PostgreSQL this proves no undefined-table query was attempted
			// and swallowed, which would leave the transaction aborted.
			_, err := az.RestoreState(ctx)
			return err
		}); err != nil {
			t.Fatalf("pre-pairing schema restore epoch: %v", err)
		}
	})
}

// The serving listener holds two chains (DEC-23) and gives Hikyo's own client
// the ML-DSA-65 one, for both the identity probe and the redemption.
func TestRemotePairingDualChainListener(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		serving := newPairingInstance(t, db, nil)
		classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA, "localhost")
		pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65, "localhost")
		peer := httptest.NewUnstartedServer(serving.handler)
		// httptest adds its own certificate, so the selector runs only with a
		// server name: the origin below must be a name, not an address.
		peer.TLS = &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello.SupportsCertificate(&pq.Pair) == nil {
				return &pq.Pair, nil
			}
			return &classical.Pair, nil
		}}
		peer.Config.ErrorLog = log.New(io.Discard, "", 0)
		peer.StartTLS()
		t.Cleanup(peer.Close)
		target, err := url.Parse(peer.URL)
		if err != nil {
			t.Fatal(err)
		}
		origin := "https://" + net.JoinHostPort("localhost", target.Port())
		serving.service.Origin = origin
		serving.service.ResolveSPKIPin = func(ctx context.Context) (string, error) {
			return serving.remotes.Fetch.PairingSPKIPin(ctx, origin, classical.Leaf, pq.Leaf)
		}
		if _, err := serving.remotes.Fetch.PairingSPKIPin(t.Context(), origin, classical.Leaf); err == nil {
			t.Fatal("probe trusting only the classical leaf verified the ML-DSA-65 chain")
		}
		viewer := newPairingInstance(t, secondPairingDB(t, db.Engine()), nil)
		prepared, err := viewer.service.Prepare(t.Context(), service.LocalPrincipal(root), service.PreparePairingRequest{})
		if err != nil {
			t.Fatal(err)
		}
		created := serving.invite(t, prepared.Phrase)
		if created.Invite.SPKIPin != remotefetch.SPKIFingerprint(pq.Leaf) {
			t.Fatal("invitation did not pin the ML-DSA-65 leaf")
		}
		if _, err := viewer.service.Pair(t.Context(), service.LocalPrincipal(root), service.PairRemoteRequest{Name: "dual-chain", RequesterState: prepared.RequesterState, InviteBundle: created.InviteBundle}); err != nil {
			t.Fatalf("redeem against the dual-chain listener: %v", err)
		}
		if n := queryInt(t, viewer.db, "SELECT COUNT(*) FROM remotes"); n != 1 {
			t.Fatal("pairing committed no remote card")
		}
	})
}

func TestRemotePairingRequesterExpiryDuringNetwork(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		// Each stage gets a fresh viewer. A successful remote redemption remains
		// consumed when later local expiry prevents storing its remote card.
		for _, stage := range []string{"during-redeem", "during-directory"} {
			t.Run(stage, func(t *testing.T) {
				// Wire without the shared constructor's one-time fixture grant.
				auth := authService(t, db)
				fetch, err := remotefetch.New(remotefetch.DefaultConfig())
				if err != nil {
					t.Fatal(err)
				}
				remoteSvc := &service.Remotes{DB: db, Keyring: auth.Keyring, Fetch: fetch}
				pairSvc := &service.RemotePairings{DB: db, Keyring: auth.Keyring, Remotes: remoteSvc}
				ws := &service.Workspace{DB: db, Keyring: auth.Keyring, Version: "pairing-expiry-e2e"}
				var clock atomic.Int64
				var reached atomic.Bool
				now := time.Now().UTC()
				clock.Store(now.UnixNano())
				handler := server.New(&server.API{Auth: auth, Remotes: remoteSvc, Workspace: ws, Pairings: pairSvc, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, nil)
				tlsPeer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if stage == "during-redeem" && r.URL.Path == "/api/v1/auth/pairing/v2/redeem" || stage == "during-directory" && r.URL.Path == "/api/v1/instance/directory" {
						reached.Store(true)
						clock.Store(now.Add(2 * time.Hour).UnixNano())
					}
					handler.ServeHTTP(w, r)
				}))
				t.Cleanup(tlsPeer.Close)
				pairSvc.Origin = tlsPeer.URL
				pairSvc.ResolveSPKIPin = func(context.Context) (string, error) {
					return remotefetch.SPKIFingerprint(tlsPeer.Certificate()), nil
				}
				viewer := newPairingInstance(t, secondPairingDB(t, db.Engine()), func() time.Time { return time.Unix(0, clock.Load()).UTC() })
				prepared, err := viewer.service.Prepare(t.Context(), service.LocalPrincipal(root), service.PreparePairingRequest{})
				if err != nil {
					t.Fatal(err)
				}
				created, err := pairSvc.CreateInvite(t.Context(), service.LocalPrincipal(root), service.CreatePairingInvite{Phrase: prepared.Phrase, Label: "expiry-" + stage, InviteLifetime: time.Hour, CredentialLifetime: 24 * time.Hour})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := viewer.service.Pair(t.Context(), service.LocalPrincipal(root), service.PairRemoteRequest{Name: "expired-request", RequesterState: prepared.RequesterState, InviteBundle: created.InviteBundle}); !errors.Is(err, service.ErrPairingInvalid) {
					t.Fatalf("expired network continuation result: %v", err)
				}
				if !reached.Load() {
					t.Fatalf("pairing failed before the %s stage", stage)
				}
				if n := queryInt(t, db, "SELECT COUNT(*) FROM remote_pairing_invites WHERE consumed_at IS NOT NULL AND label='expiry-"+stage+"'"); n != 1 {
					t.Fatal("serving instance did not consume the invitation before local expiry")
				}
				if n := queryInt(t, viewer.db, "SELECT COUNT(*) FROM remotes"); n != 0 {
					t.Fatal("expired requester continuation committed a remote card")
				}
			})
		}
	})
}

// runRemotePairingAuditLifecycle is invoked by the canonical remote lifecycle
// on that lifecycle's own database. Its TLS identity comes from the existing
// peer fixture, but authentication is performed by the real key schedule and authorizer,
// never the fake peer's nonempty-header shortcut. The two-instance test above
// separately verifies the full HTTP transport.
func runRemotePairingAuditLifecycle(t *testing.T, db *store.DB, remotes *service.Remotes, workspace *service.Workspace, origin, pin string) {
	t.Helper()
	ctx := t.Context()
	admin := service.LocalPrincipal(root)
	workspace.Keyring = remotes.Keyring
	svc := &service.RemotePairings{DB: db, Keyring: remotes.Keyring, Remotes: remotes, Origin: origin, ResolveSPKIPin: func(context.Context) (string, error) { return pin, nil }}
	if _, err := svc.Prepare(ctx, admin, service.PreparePairingRequest{}); err != nil {
		t.Fatalf("pairing audit preparation: %v", err)
	}
	create := func(label string) (string, service.PairingInviteCreated) {
		t.Helper()
		code := newPairingCode(t)
		created, err := svc.CreateInvite(ctx, admin, service.CreatePairingInvite{
			Phrase: code, Label: label,
			InviteLifetime: time.Hour, CredentialLifetime: 24 * time.Hour,
		})
		if err != nil {
			t.Fatalf("pairing audit invitation: %v", err)
		}
		return code, created
	}
	revokedCode, revocable := create("audit-revocable")
	failedCode, failing := create("audit-failure")
	code, created := create("audit-pairing")
	listed, err := svc.ListInvites(ctx, admin)
	if err != nil {
		t.Fatalf("pairing audit listing: %v", err)
	}
	seen := map[string]bool{}
	for _, invite := range listed.Items {
		seen[invite.ID] = true
	}
	if !seen[revocable.Invite.ID] || !seen[created.Invite.ID] {
		t.Fatal("pairing audit listing omitted actual invitations")
	}
	if err := svc.RevokeInvite(ctx, admin, revocable.Invite.ID); err != nil {
		t.Fatalf("pairing audit revocation: %v", err)
	}
	capability, session := deriveRedemption(t, revokedCode, revocable, testBinding)
	if _, err := svc.Redeem(ctx, capability, session.ClientMAC, testBinding); !errors.Is(err, service.ErrPairingInvalid) {
		t.Fatalf("revoked pairing audit invitation accepted: %v", err)
	}
	capability, _ = deriveRedemption(t, failedCode, failing, testBinding)
	if _, err := svc.Redeem(ctx, capability, bytes.Repeat([]byte{1}, 32), testBinding); !errors.Is(err, service.ErrPairingInvalid) {
		t.Fatalf("wrong MAC did not emit pairing failure: %v", err)
	}
	capability, session = deriveRedemption(t, code, created, testBinding)
	redeemed, err := svc.Redeem(ctx, capability, session.ClientMAC, testBinding)
	if err != nil {
		t.Fatalf("pairing audit redemption: %v", err)
	}
	token, err := crypto.ArtifactFromBody(crypto.ArtifactInstanceConn, session.TokenBody)
	if err != nil {
		t.Fatal(err)
	}
	peer := enrolledPeer{redeemed.ConnectionID, token, session.RequestKey}
	if _, err := workspace.Serve(ctx, peer.actor(t, origin, time.Now())); err != nil {
		t.Fatalf("paired audit credential did not serve metadata: %v", err)
	}
	if err := workspace.RevokeConnection(ctx, admin, redeemed.ConnectionID); err != nil {
		t.Fatalf("paired audit credential revocation: %v", err)
	}
}

func TestRemotePairingPreparationRefusesChosenSecrets(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		i := newPairingInstance(t, db, nil)
		secret, words := "abcd", 6
		for name, req := range map[string]service.PreparePairingRequest{"custom": {Phrase: &secret}, "word-count": {WordCount: &words}} {
			t.Run(name, func(t *testing.T) {
				if _, err := i.service.Prepare(t.Context(), service.LocalPrincipal(root), req); !errors.Is(err, service.ErrPairingCode) {
					t.Fatalf("chosen secret result: %v", err)
				}
			})
		}
		if _, err := i.service.CreateInvite(t.Context(), service.LocalPrincipal(root), service.CreatePairingInvite{Phrase: secret, Label: "weak", InviteLifetime: time.Hour, CredentialLifetime: 24 * time.Hour}); !errors.Is(err, service.ErrPairingCode) {
			t.Fatalf("chosen secret invitation: %v", err)
		}
	})
}
