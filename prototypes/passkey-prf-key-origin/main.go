// PROTOTYPE, throwaway. One loopback process that plays three parts, chosen by
// Host: the app origin, the key origin, and the mock API on the app origin.
//
//	go run .            http, for people and browsers
//	go run . -tls       https://app.hikyo.example with an in-memory self-signed certificate.
//	                    Only run.mjs can reach it, through its own proxy: nothing is resolved or trusted system-wide.
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"hikyo.invalid/prototype/passkey-prf-key-origin/envelope"
)

const window = 30 // seconds, decision 12

var appHost, keyHost = "app.hikyo.localhost", "keys.app.hikyo.localhost" // IR4: keys.<instance host>

//go:embed web
var web embed.FS

type server struct {
	app, key, cookie string
	secure, ror      bool
	wasm, wasmExec   []byte

	mu       sync.Mutex
	epochs   map[int64]hpke.PrivateKey
	sessions map[string]string // cookie token -> public binding id
	bearers  map[string]string // key-origin bearer -> its own binding id
	holders  map[string]string // org -> sha256(holder key)
	values   map[string]string // org/env/name -> value
	skew     time.Duration
	seen     bytes.Buffer // every inbound byte, so run.mjs can look for leaked key material
	last     map[string]string
}

func main() {
	useTLS := flag.Bool("tls", false, "https with a throwaway self-signed certificate")
	port := flag.String("port", "8614", "loopback port")
	flag.StringVar(&keyHost, "key-host", keyHost, "key origin host; try localhost if a browser refuses passkeys on *.localhost")
	ror := flag.Bool("ror", false, "DANGEROUS CONTROL: key origin lists the app origin as a related origin")
	flag.Parse()

	app, key, cookie := "http://"+appHost+":"+*port, "http://"+keyHost+":"+*port, "hikyo-proto"
	if *useTLS {
		appHost, keyHost, cookie = "app.hikyo.example", "keys.app.hikyo.example", "__Host-hikyo"
		app, key = "https://"+appHost, "https://"+keyHost
	}
	s := &server{
		app: app, key: key, cookie: cookie, secure: *useTLS, ror: *ror,
		epochs: map[int64]hpke.PrivateKey{}, sessions: map[string]string{}, bearers: map[string]string{}, holders: map[string]string{},
		values: freshValues(),
	}
	if err := s.buildWASM(); err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+*port)
	if err != nil {
		log.Fatal(err)
	}
	if *useTLS {
		cert, err := selfSigned()
		if err != nil {
			log.Fatal(err)
		}
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}})
	}
	fmt.Printf("ready\n  open   %s/\n  stop   Ctrl-C\n", s.app)
	log.Fatal(http.Serve(ln, s))
}

func (s *server) buildWASM() error {
	dir, err := os.MkdirTemp("", "hikyo-prf-proto")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "k.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", out, "./wasm")
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build wasm (run this from the prototype directory): %w", err)
	}
	if s.wasm, err = os.ReadFile(out); err != nil {
		return err
	}
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return err
	}
	s.wasmExec, err = os.ReadFile(filepath.Join(strings.TrimSpace(string(root)), "lib/wasm/wasm_exec.js"))
	return err
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	host, _, _ := strings.Cut(r.Host, ":")
	if !strings.HasPrefix(r.URL.Path, "/debug/") {
		if dump, err := httputil.DumpRequest(r, true); err == nil {
			s.seen.Write(dump)
		}
	}
	switch {
	case host == keyHost:
		s.serveKey(w, r)
	case host == appHost && strings.HasPrefix(r.URL.Path, "/api/"):
		s.serveAPI(w, r)
	case host == appHost && strings.HasPrefix(r.URL.Path, "/debug/"):
		s.serveDebug(w, r)
	case host == appHost:
		// Hikyo's shipped CSP and COOP (internal/server/spa.go), plus frame-src for the key origin.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; base-uri 'none'; "+
			"object-src 'none'; form-action 'self'; frame-ancestors 'none'; frame-src "+s.key)
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
		s.file(w, r, "app.html")
	default:
		http.Error(w, "unknown host", http.StatusMisdirectedRequest)
	}
}

func (s *server) serveKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self'; "+
		"connect-src 'self' "+s.app+"; frame-ancestors "+s.app+"; base-uri 'none'; form-action 'none'")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	switch r.URL.Path {
	case "/k.wasm":
		w.Header().Set("Content-Type", "application/wasm")
		w.Write(s.wasm)
	case "/wasm_exec.js":
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(s.wasmExec)
	case "/.well-known/webauthn":
		if !s.ror { // the production posture: never list the app origin
			http.NotFound(w, r)
			return
		}
		writeJSON(w, map[string]any{"origins": []string{s.app}})
	default:
		s.file(w, r, "keys.html")
	}
}

func (s *server) file(w http.ResponseWriter, r *http.Request, index string) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = index
	}
	b, err := web.ReadFile("web/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	types := map[string]string{".html": "text/html; charset=utf-8", ".js": "text/javascript", ".css": "text/css"}
	w.Header().Set("Content-Type", types[filepath.Ext(name)])
	io.WriteString(w, strings.NewReplacer("{{APP}}", s.app, "{{KEY}}", s.key).Replace(string(b)))
}

// ---- mock API ----

var ident = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (s *server) serveAPI(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	w.Header().Set("Vary", "Origin")
	switch origin {
	case "", s.app:
	case s.key: // exactly one extra origin, with credentials
		w.Header().Set("Access-Control-Allow-Origin", s.key)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Hikyo-Holder-Key, Authorization")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	default:
		fail(w, 403, "origin refused")
		return
	}
	if r.URL.Path == "/api/login" && r.Method == http.MethodPost && origin == s.app {
		token := rand.Text()
		s.sessions[token] = rand.Text()
		http.SetCookie(w, &http.Cookie{Name: s.cookie, Value: token, Path: "/", HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode})
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	binding := ""
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		if origin == s.key { // variant B: the bearer works only from the key origin
			binding = s.bearers[token]
		}
	} else if c, err := r.Cookie(s.cookie); err == nil {
		binding = s.sessions[c.Value]
	}
	if binding == "" {
		fail(w, 401, "no session")
		return
	}
	switch r.URL.Path {
	case "/api/session": // the cookie is HttpOnly on the app host, so the key origin needs a public id to bind to
		epoch := s.epoch()
		writeJSON(w, map[string]any{"binding": binding, "epoch": epoch, "transitKey": s.transit(epoch).PublicKey().Bytes()})
	case "/api/key-session": // variant B, after Hikyo's workspace session: a header bearer bound to one origin
		if r.Method != http.MethodPost || origin != s.app {
			fail(w, 403, "origin refused")
			return
		}
		// shortcut: the token itself is handed over; a real design hands over a one-time code
		token := rand.Text()
		s.bearers[token] = rand.Text()
		writeJSON(w, map[string]any{"token": token})
	case "/api/holder": // stands in for registering the member's public key
		var in struct{ Org, Digest string }
		if origin != s.key || json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil || !ident.MatchString(in.Org) {
			fail(w, 400, "bad holder")
			return
		}
		s.holders[in.Org] = in.Digest
		s.values = freshValues() // each browser in the owner script starts from the same values
		writeJSON(w, map[string]any{"ok": true})
	case "/api/values":
		s.serveValue(w, r, binding)
	default:
		http.NotFound(w, r)
	}
}

func freshValues() map[string]string {
	return map[string]string{
		"acme/staging/DB_URL": "postgres://staging", "acme/production/DB_URL": "postgres://production",
		"globex/production/DB_URL": "postgres://globex",
	}
}

func (s *server) serveValue(w http.ResponseWriter, r *http.Request, binding string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if err != nil {
		fail(w, 400, "body")
		return
	}
	q := r.URL.Query()
	org := q.Get("org")
	if err := s.openEnvelope(r, body, org, binding); err != nil {
		fail(w, 403, err.Error())
		return
	}
	key := org + "/" + q.Get("env") + "/" + q.Get("name")
	if r.Method == http.MethodPost {
		s.values[key] = string(body)
	}
	s.last = map[string]string{"method": r.Method, "uri": r.URL.RequestURI(), "header": r.Header.Get("Hikyo-Holder-Key"),
		"cookie": r.Header.Get("Cookie"), "bearer": r.Header.Get("Authorization"), "origin": r.Header.Get("Origin"), "body": string(body), "site": r.Header.Get("Sec-Fetch-Site")}
	writeJSON(w, map[string]any{"value": s.values[key]})
}

func (s *server) openEnvelope(r *http.Request, body []byte, org, binding string) error {
	raw := r.Header.Get("Hikyo-Holder-Key")
	if raw == "" {
		return errors.New("key required")
	}
	var e envelope.Wire
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(b, &e) != nil {
		return errors.New("not an envelope")
	}
	now := s.now()
	if cur := s.epoch(); e.Epoch < cur-1 || e.Epoch > cur || s.epochs[e.Epoch] == nil {
		return errors.New("epoch expired")
	}
	if d := now.Unix() - e.Unix; d > window || d < -window {
		return errors.New("timestamp outside window")
	}
	aad, err := envelope.Binding{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Org: org,
		Session: binding, Epoch: e.Epoch, Unix: e.Unix, Nonce: e.Nonce}.AAD(body)
	if err != nil {
		return err
	}
	_, kdf, aead := envelope.Suite()
	rec, err := hpke.NewRecipient(e.Enc, s.epochs[e.Epoch], kdf, aead, envelope.Info)
	if err != nil {
		return errors.New("envelope does not open")
	}
	holder, err := rec.Open(aad, e.CT)
	if err != nil {
		return errors.New("envelope is not bound to this request")
	}
	if sum := sha256.Sum256(holder); s.holders[org] != hex.EncodeToString(sum[:]) {
		return errors.New("not a holder of this org")
	}
	return nil
}

func (s *server) now() time.Time { return time.Now().Add(s.skew) }
func (s *server) epoch() int64   { return s.now().Unix() / 3600 }

func (s *server) transit(epoch int64) hpke.PrivateKey {
	if s.epochs[epoch] == nil {
		kem, _, _ := envelope.Suite()
		k, err := kem.GenerateKey()
		if err != nil {
			panic(err)
		}
		s.epochs[epoch] = k
	}
	return s.epochs[epoch]
}

// ---- hooks for run.mjs; harmless on loopback, meaningless anywhere else ----

func (s *server) serveDebug(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/debug/last":
		writeJSON(w, s.last)
	case "/debug/skew":
		d, err := time.ParseDuration(r.URL.Query().Get("by"))
		if err != nil {
			fail(w, 400, "duration")
			return
		}
		s.skew, s.last = d, nil
		writeJSON(w, map[string]any{"ok": true})
	case "/debug/seen": // body: JSON list of strings; answer: which ones ever arrived
		var needles []string
		if json.NewDecoder(r.Body).Decode(&needles) != nil {
			fail(w, 400, "needles")
			return
		}
		hits := []bool{}
		for _, n := range needles {
			raw, _ := hex.DecodeString(n) // the hex form also searches for the raw bytes
			hits = append(hits, n != "" && bytes.Contains(s.seen.Bytes(), []byte(n)) || len(raw) == 32 && bytes.Contains(s.seen.Bytes(), raw))
		}
		writeJSON(w, map[string]any{"hits": hits, "bytes": s.seen.Len()})
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func selfSigned() (tls.Certificate, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	t := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{appHost, keyHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &k.PublicKey, k)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, err
}
