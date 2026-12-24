package crypto_test

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/hpke"
	"crypto/mldsa"
	"crypto/mlkem"
	"crypto/mlkem/mlkemtest"
	"crypto/sha256"
	"crypto/sha3"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// Test vectors for docs/spec/sealed-protocol.md, a DRAFT that no outside
// cryptographer has reviewed. This is not product code: Go never links _test.go
// files into a program, and the hosted-service ADR forbids product Sealed code
// before that review. Every key here is a public test value.
//
// A vector is an operation with an input, and either its output or a refusal.
// testdata/sealed_protocol_check.py runs the same file through a separately
// written implementation that takes the record layouts from the specification.

const sealedVectorFile = "testdata/sealed_protocol_vectors.json"

var updateSealedVectors = flag.Bool("update-sealed-vectors", false, "rewrite the Sealed protocol draft vectors")

type obj = map[string]any

type sealedCase struct {
	Name string `json:"name"`
	Op   string `json:"op"`
	In   obj    `json:"in,omitzero"`
	Out  any    `json:"out,omitzero"`
	// A refusal case may take the input of an accepted case and change it, so
	// that the change is the only possible reason for the refusal.
	Base   string       `json:"base,omitzero"`
	Edit   []sealedEdit `json:"edit,omitzero"`
	Reject string       `json:"reject,omitzero"`
}

// sealedEdit changes one input. Flip changes the lowest bit of the byte at that
// offset, counted from the end when negative. Cut removes bytes from the end.
type sealedEdit struct {
	Path   string `json:"path"`
	Set    any    `json:"set,omitzero"`
	Flip   *int   `json:"flip,omitzero"`
	Append string `json:"append,omitzero"`
	Cut    int    `json:"cut,omitzero"`
}

type sealedFile struct {
	Notice string       `json:"notice"`
	Cases  []sealedCase `json:"cases"`
}

// --- Refusals -------------------------------------------------------------

type refused string

func need(ok bool, reason string) {
	if !ok {
		panic(refused(reason))
	}
}

func must1[T any](v T, err error) T {
	need(err == nil, "refused")
	return v
}

func runSealed(op string, in obj) (out any, reason string) {
	defer func() {
		if r := recover(); r != nil {
			why, ok := r.(refused)
			if !ok {
				panic(r)
			}
			out, reason = nil, string(why)
		}
	}()
	f, ok := sealedOps[op]
	if !ok {
		panic("unknown operation " + op)
	}
	return normalise(f(in)), ""
}

func normalise(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out, wholeNumbers); err != nil {
		panic(err)
	}
	return out
}

// wholeNumbers decodes every number as uint64, so that none is rounded.
var wholeNumbers = json.WithUnmarshalers(json.UnmarshalFromFunc(func(d *jsontext.Decoder, v *any) error {
	if d.PeekKind() != '0' {
		return errors.ErrUnsupported
	}
	var n uint64
	err := json.UnmarshalDecode(d, &n)
	*v = n
	return err
}))

// --- Encoding (section 4) -------------------------------------------------

func hx(b []byte) string { return hex.EncodeToString(b) }

func u32(n uint32) []byte { return binary.BigEndian.AppendUint32(nil, n) }
func u64(n uint64) []byte { return binary.BigEndian.AppendUint64(nil, n) }

func lp(fields ...[]byte) []byte {
	var out []byte
	for _, f := range fields {
		out = append(append(out, u32(uint32(len(f)))...), f...)
	}
	return out
}

func rec(name string, fields ...[]byte) []byte {
	return append(lp([]byte("hikyo/sealed/"+name+"/v1")), lp(fields...)...)
}

func rawList(items ...[]byte) []byte { return append(u32(uint32(len(items))), lp(items...)...) }

func sortedList(items ...[]byte) []byte {
	items = slices.Clone(items)
	slices.SortFunc(items, bytes.Compare)
	return rawList(items...)
}

func sum(b []byte) []byte { s := sha256.Sum256(b); return s[:] }

func splitLP(b []byte) [][]byte {
	var out [][]byte
	for len(b) > 0 {
		need(len(b) >= 4, "truncated")
		n := binary.BigEndian.Uint32(b)
		need(uint64(n) <= uint64(len(b)-4), "length past the end")
		out = append(out, b[4:4+n])
		b = b[4+n:]
	}
	return out
}

func splitRec(name string, count int, b []byte) [][]byte {
	parts := splitLP(b)
	need(len(parts) == count+1, "field count")
	need(string(parts[0]) == "hikyo/sealed/"+name+"/v1", "label")
	return parts[1:]
}

// Record layouts. "list/0:(...)" is a list whose items are unique in field 0.
var sealedRecords = map[string]string{
	"custody-wrap":            "org_id id; purpose text; key_id id; key_version u32; provider id; key_reference text; ciphertext bytes",
	"holder-key":              "org_id id; role u8; kem_suite id; kem_public_key bytes; signature_suite text; ed25519_public_key b32; mldsa65_public_key bytes",
	"holder-key-registration": "org_id id; principal_id id?; holder_key_id id; issued_at time",
	"security-row":            "org_id id; row_kind id; row_id id; row_version u64; fields rawlist:bytes",
	"org-policy": "org_id id; policy_version u64; previous_policy_hash b32?; protection_mode id; roster list/0:(holder_key_id id,role u8,principal_id id?,may_sign bool,fingerprint_compared bool); " +
		"sign_in_methods list:(method id,provider_id id?,pin b32?); consumers list:(consumer_id id,pin b32); destinations list:(destination_id id,pin b32); issuer_bindings list:(issuer_id id,pin b32); issued_at time; signer_key_id id",
	"key-holder-list": "org_id id; list_version u64; entries list/0:(holder_key_id id,role u8,principal_id id?); removed list:id",
	"environment-record": "org_id id; project_id id; env_id id; record_version u64; env_key_id id; key_versions list/0:(env_key_version u32,state u8,commitment b32); holders b32; slots b32; " +
		"current_snapshot_id id?; snapshots b32; rotation_due bool; values b32; pending b32; personal b32; key_material b32",
	"org-checkpoint": "instance_id id; org_id id; restore_epoch u64; restore_epoch_hash b32?; sequence u64; org_key_id id; org_key_version u32; policy_version u64; " +
		"policy_hash b32; key_holder_list_hash b32; security_set b32; environment_set b32; key_state id; base_sequence u64; base_checkpoint_hash b32?; previous_checkpoint_hash b32?; written_at time",
	"floor-entry":        "instance_id id; org_id id; restore_epoch u64; sequence u64; checkpoint_hash b32; key_state_open bool; written_at time",
	"pending-request":    "instance_id id; org_id id; checkpoint_hash b32; change id; subject id?; statements list:b32; cause text?; requested_by id?; received_at time",
	"genesis-entry":      "instance_id id; org_id id; restore_epoch u64; policy_hash b32; recovery_key_id id; written_at time",
	"restore-epoch":      "instance_id id; new_epoch u64; previous_statement_hash b32?; backup_reference text; restored_to time; orgs list/0:(org_id id,restore_epoch u64,sequence u64,checkpoint_hash b32); lost_orgs list:id; issued_at time",
	"store-carry-over":   "instance_id id; old_store text; new_store text; restore_epoch u64; orgs list/0:(org_id id,restore_epoch u64,sequence u64,checkpoint_hash b32,genesis_hash b32); issued_at time",
	"org-action":         "org_id id; action id; subject id?; restore_epoch u64; state_version u64; subject_hash b32; issued_at time; expires_at time; signer_key_id id",
	"shred-confirmation": "instance_id id; org_id id; step u8; cause id; restore_epoch u64; state_version u64; state_hash b32; issued_at time; expires_at time",
	"instance-record":    "instance_origin text; key_origin text; region id; signing_key_id id; ed25519_public_key b32; mldsa65_public_key bytes; sequence u64; approver_list_sequence u64; issued_at time; expires_at time",
	"approver-list":      "sequence u64; previous_hash b32?; approvers list/1,2,3:(purpose id,signing_key_id id,ed25519_public_key b32,mldsa65_public_key bytes); log_key b32; issued_at time",
	"epoch-key":          "instance_origin text; epoch u64; kem_suite id; kem_public_key bytes; epoch_key_id id; use_from time; use_until time; accept_until time",
	"transit-envelope":   "kem_suite id; epoch u64; epoch_key_id id; client_nonce bytes; timestamp time_ms; enc bytes; ciphertext bytes",
	"transit-payload":    "credentials list/0:(type u8,secret bytes)",
	"transit-aad":        "instance_origin text; method id; path bytes; query bytes; content_type text; body_digest b32; org_id id; presenter_kind id; presenter_id id?; epoch u64; epoch_key_id id; client_nonce bytes; timestamp time_ms",
	"audit-personal":     "salt b32; actor text; source_ip text; user_agent text; details list/0:(path text,value text)",
	"audit-copy":         "org_id id; event_id id; audit_key_id id; audit_key_version u32; personal_commitment b32; form u8; sealed bytes",
	"seed-file":          "instance_origin text; account_id id; seeds list/0:(org_id id,seed b32)",
	"holder":             "holder_id id; slot_type u8; holder_key_id id?",
	"slot":               "slot_id id; slot_type u8; holder_id id; holder_key_id id?; env_key_version u32; sealed_hash b32",
	"value-row":          "row_id id; key_id id; sealed_hash b32",
	"pending-row":        "row_id id; key_id id; owner_id id; operation id; staged_from_revision u64; staged_from_entry id?; source id; secret bool; material_secret bool; sealed_hash b32?",
	"snapshot":           "snapshot_id id; revision u64; schema_revision u64; payload_present bool; parameter_contract_hash b32; entries b32",
	"snapshot-entry":     "row_id id; key_id id; key_name text; classification id; value_entry_id id; sealed_hash b32",
	"personal-row":       "row_id id; key_id id; owner_principal_id id; sealed_hash b32",
	"key-material":       "row_id id; material_kind id; sealed_hash b32",
	"security-entry":     "row_id id; row_kind id; row_hash b32",
	"environment-entry":  "env_id id; record_hash b32",
	"signing-key":        "purpose id; signature_suite text; ed25519_public_key b32; mldsa65_public_key bytes",
}

func layout(name string) (names, types []string) {
	spec, ok := sealedRecords[name]
	if !ok {
		panic("no layout for " + name)
	}
	for _, f := range strings.Split(spec, "; ") {
		n, t, _ := strings.Cut(f, " ")
		names, types = append(names, n), append(types, t)
	}
	return names, types
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

func decodeField(typ string, b []byte) any {
	if base, optional := strings.CutSuffix(typ, "?"); optional {
		if len(b) == 0 {
			return nil
		}
		typ = base
	}
	number := func(width int) any {
		need(len(b) == width, "width")
		var n uint64
		for _, c := range b {
			n = n<<8 | uint64(c)
		}
		need(n <= math.MaxInt64, "above 2^63-1")
		return n
	}
	switch typ {
	case "id":
		need(idPattern.Match(b), "id")
		return string(b)
	case "text":
		need(len(b) <= 1024 && utf8.Valid(b), "text")
		for _, c := range b {
			need(c >= 0x20 && c != 0x7f, "text")
		}
		return string(b)
	case "u8":
		return number(1)
	case "bool":
		need(len(b) == 1 && b[0] <= 1, "bool")
		return number(1)
	case "u32":
		return number(4)
	case "u64", "time", "time_ms":
		return number(8)
	case "b32":
		need(len(b) == 32, "width")
		return hex.EncodeToString(b)
	case "bytes":
		return hex.EncodeToString(b)
	}
	kind, item, ok := strings.Cut(typ, ":")
	if !ok {
		panic("type " + typ)
	}
	need(len(b) >= 4, "truncated")
	items := splitLP(b[4:])
	need(uint64(binary.BigEndian.Uint32(b)) == uint64(len(items)), "item count")
	out := make([]any, 0, len(items))
	for i, it := range items {
		if kind != "rawlist" && i > 0 {
			need(bytes.Compare(items[i-1], it) < 0, "order")
		}
		if !strings.HasPrefix(item, "(") {
			out = append(out, decodeField(item, it))
			continue
		}
		types, fields := tupleTypes(item), splitLP(it)
		need(len(fields) == len(types), "field count")
		tuple := make([]any, len(types))
		for j := range types {
			tuple[j] = decodeField(types[j], fields[j])
		}
		out = append(out, tuple)
	}
	if _, unique, ok := strings.Cut(kind, "/"); ok {
		for _, column := range strings.Split(unique, ",") {
			c, _ := strconv.Atoi(column)
			seen := map[any]bool{}
			for _, it := range out {
				v := it.([]any)[c]
				need(!seen[v], "duplicate")
				seen[v] = true
			}
		}
	}
	return out
}

// tupleTypes reads "(name type,...)" or "(type,...)". The names are there for
// the second check, which compares them with the specification.
func tupleTypes(item string) []string {
	types := strings.Split(strings.Trim(item, "()"), ",")
	for i, t := range types {
		types[i] = t[strings.LastIndexByte(t, ' ')+1:]
	}
	return types
}

func encodeField(typ string, v any) []byte {
	if base, optional := strings.CutSuffix(typ, "?"); optional {
		if v == nil {
			return nil
		}
		typ = base
	}
	switch typ {
	case "id", "text":
		return []byte(v.(string))
	case "u8", "bool":
		return []byte{byte(num(v))}
	case "u32":
		return u32(uint32(num(v)))
	case "u64", "time", "time_ms":
		return u64(num(v))
	case "b32", "bytes":
		return unhexed(v)
	}
	kind, item, _ := strings.Cut(typ, ":")
	var items [][]byte
	for _, it := range v.([]any) {
		if !strings.HasPrefix(item, "(") {
			items = append(items, encodeField(item, it))
			continue
		}
		var fields [][]byte
		for j, t := range tupleTypes(item) {
			fields = append(fields, encodeField(t, it.([]any)[j]))
		}
		items = append(items, lp(fields...))
	}
	if kind == "rawlist" {
		return rawList(items...)
	}
	return sortedList(items...)
}

func num(v any) uint64 {
	return v.(uint64)
}

func unhexed(v any) []byte {
	b, err := hex.DecodeString(v.(string))
	if err != nil {
		panic(err)
	}
	return b
}

func encodeRecord(name string, value obj) []byte {
	names, types := layout(name)
	fields := make([][]byte, len(names))
	for i := range names {
		v, ok := value[names[i]]
		if !ok {
			panic(name + " misses " + names[i])
		}
		fields[i] = encodeField(types[i], v)
	}
	return rec(name, fields...)
}

func parseRecord(name string, b []byte) obj {
	names, types := layout(name)
	out := obj{}
	for i, f := range splitRec(name, len(names), b) {
		out[names[i]] = decodeField(types[i], f)
	}
	return normalise(out).(obj)
}

func merkle(leaves [][]byte) []byte {
	switch len(leaves) {
	case 0:
		return sum(nil)
	case 1:
		return sum(append([]byte{0}, leaves[0]...))
	}
	k := 1
	for k*2 < len(leaves) {
		k *= 2
	}
	return sum(slices.Concat([]byte{1}, merkle(leaves[:k]), merkle(leaves[k:])))
}

func setDigest(name string, leaves [][]byte) []byte {
	seen := map[string]bool{}
	for i, l := range leaves {
		need(i == 0 || bytes.Compare(leaves[i-1], l) < 0, "order")
		parts := splitLP(l)
		need(len(parts) > 1 && !seen[string(parts[1])], "duplicate")
		seen[string(parts[1])] = true
	}
	return sum(rec("set", []byte(name), u64(uint64(len(leaves))), merkle(leaves)))
}

// --- Primitives (section 5) -----------------------------------------------

const (
	kemSuite  = "hpke-647a-0001-0003"
	sigSuite  = "ed25519+mldsa65"
	macSuite  = "hmac-sha256"
	sigLabel  = "hikyo/sealed/signature/v1"
	mldsaSize = 3309
)

func derive(key, info []byte) []byte {
	need(len(key) == 32, "key length")
	return must1(hkdf.Key(sha256.New, key, nil, string(info), 32))
}

func envelopeHeader(kind byte, keyID string, version uint32, nonce []byte) []byte {
	return slices.Concat([]byte{1, kind, 1}, lp([]byte(keyID)), u32(version), lp(nonce))
}

func envelopeSeal(kind byte, key []byte, keyID string, version uint32, nonce, plaintext []byte, aad ...[]byte) []byte {
	header := envelopeHeader(kind, keyID, version, nonce)
	return must1(chacha20poly1305.NewX(key)).Seal(slices.Clone(header), nonce, plaintext, append(slices.Clone(header), lp(aad...)...))
}

func envelopeOpen(kind byte, key []byte, keyID string, version uint32, record []byte, aad ...[]byte) []byte {
	size := len(envelopeHeader(kind, keyID, version, make([]byte, 24)))
	need(len(record) >= size+16, "short")
	nonce := record[size-24 : size]
	header := envelopeHeader(kind, keyID, version, nonce)
	need(bytes.Equal(record[:size], header), "header")
	return must1(must1(chacha20poly1305.NewX(key)).Open(nil, nonce, record[size:], append(header, lp(aad...)...)))
}

func hpkePublic(seed []byte) []byte {
	return must1(hpke.MLKEM768X25519().NewPrivateKey(seed)).PublicKey().Bytes()
}

// hpkeSeal is HPKE with the encapsulation randomness given, which crypto/hpke
// rightly does not offer. Its output is opened with crypto/hpke below.
func hpkeSeal(pk, random, info, aad, plaintext []byte) (enc, ct []byte) {
	ek := must1(mlkem.NewEncapsulationKey768(pk[:1184]))
	ssM, ctM := must2(mlkemtest.Encapsulate768(ek, random[:32]))
	eph := must1(ecdh.X25519().NewPrivateKey(random[32:64]))
	ssX := must1(eph.ECDH(must1(ecdh.X25519().NewPublicKey(pk[1184:]))))
	ctX := eph.PublicKey().Bytes()
	shared := sha3.Sum256(slices.Concat(ssM, ssX, ctX, pk[1184:], []byte(`\.//^\`)))

	suite := []byte("HPKE\x64\x7a\x00\x01\x00\x03")
	extract := func(salt []byte, label string, ikm []byte) []byte {
		return must1(hkdf.Extract(sha256.New, slices.Concat([]byte("HPKE-v1"), suite, []byte(label), ikm), salt))
	}
	context := slices.Concat([]byte{0}, extract(nil, "psk_id_hash", nil), extract(nil, "info_hash", info))
	secret := extract(shared[:], "secret", nil)
	expand := func(label string, size int) []byte {
		full := slices.Concat(binary.BigEndian.AppendUint16(nil, uint16(size)), []byte("HPKE-v1"), suite, []byte(label), context)
		return must1(hkdf.Expand(sha256.New, secret, string(full), size))
	}
	aead := must1(chacha20poly1305.New(expand("key", 32)))
	return append(ctM, ctX...), aead.Seal(nil, expand("base_nonce", 12), plaintext, aad)
}

func must2[A, B any](a A, b B, err error) (A, B) {
	need(err == nil, "refused")
	return a, b
}

func hpkeOpen(seed, enc, info, aad, ct []byte) []byte {
	need(len(enc) == 1120, "enc length")
	sk := must1(hpke.MLKEM768X25519().NewPrivateKey(seed))
	r := must1(hpke.NewRecipient(enc, sk, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), info))
	return must1(r.Open(aad, ct))
}

func hpkeRecord(pk, random, info, plaintext []byte) []byte {
	enc, ct := hpkeSeal(pk, random, info, nil, plaintext)
	return rec("hpke", []byte(kemSuite), enc, ct)
}

func openHPKERecord(seed, info, record []byte) []byte {
	f := splitRec("hpke", 3, record)
	need(string(f[0]) == kemSuite, "suite")
	return hpkeOpen(seed, f[1], info, nil, f[2])
}

// --- Keys and slots (sections 6 and 7) --------------------------------------

type holderKeys struct {
	kem, ed, ml []byte
	record      []byte
	id          string
}

func holderFrom(seed []byte, role byte, org string) holderKeys {
	part := func(purpose string) []byte {
		return derive(seed, rec("holder-subkey", []byte(purpose), []byte{role}, []byte(org)))
	}
	h := holderKeys{kem: part("kem"), ed: part("ed25519"), ml: part("mldsa65")}
	edPub, mlPub := publicHalves(h.ed, h.ml)
	h.record = rec("holder-key", []byte(org), []byte{role}, []byte(kemSuite), hpkePublic(h.kem), []byte(sigSuite), edPub, mlPub)
	h.id = "hk_" + hex.EncodeToString(sum(h.record))
	return h
}

func publicHalves(edSeed, mlSeed []byte) (edPub, mlPub []byte) {
	return ed25519.NewKeyFromSeed(edSeed).Public().(ed25519.PublicKey), must1(mldsa.NewPrivateKey(mldsa.MLDSA65(), mlSeed)).PublicKey().Bytes()
}

func fingerprint(record []byte) string {
	s := base32.StdEncoding.EncodeToString(sum(record)[:20])
	var groups []string
	for c := range slices.Chunk([]byte(s), 4) {
		groups = append(groups, string(c))
	}
	return strings.Join(groups, " ")
}

// slotFields is the slot context of section 7.2.
func slotFields(c obj) [][]byte {
	types := []string{"id", "id", "id", "id", "u32", "id", "u8", "id", "id?"}
	var out [][]byte
	for i, n := range []string{"org_id", "project_id", "env_id", "env_key_id", "env_key_version", "slot_id", "slot_type", "holder_id", "holder_key_id"} {
		out = append(out, encodeField(types[i], c[n]))
	}
	return out
}

func orgSubkey(in obj, purpose string) []byte {
	return derive(unhexed(in["org_key"]), rec("org-subkey", []byte(purpose), []byte(in["org_id"].(string)), []byte(in["org_key_id"].(string)), u32(uint32(num(in["org_key_version"])))))
}

func envSubkey(key []byte, c obj, purpose string) []byte {
	f := slotFields(c)
	return derive(key, rec("env-subkey", append([][]byte{[]byte(purpose)}, f[:5]...)...))
}

func slotSeal(in obj) any {
	c := in["context"].(obj)
	f, key := slotFields(c), unhexed(in["env_key"])
	inner := key
	switch num(c["slot_type"]) {
	case 1, 2:
		inner = hpkeRecord(unhexed(in["holder_kem_public_key"]), unhexed(in["encapsulation_random"]), rec("slot-info", append([][]byte{[]byte(kemSuite)}, f...)...), key)
	case 3:
		inner = envelopeSeal(14, derive(unhexed(in["token_body"]), rec("token-slot-key", f...)), c["slot_id"].(string), 1, unhexed(in["inner_nonce"]), key, f...)
	}
	return hex.EncodeToString(envelopeSeal(13, orgSubkey(in, "slot"), in["org_key_id"].(string), uint32(num(in["org_key_version"])), unhexed(in["outer_nonce"]), inner, f...))
}

func slotOpen(in obj) any {
	c := in["context"].(obj)
	f := slotFields(c)
	inner := envelopeOpen(13, orgSubkey(in, "slot"), in["org_key_id"].(string), uint32(num(in["org_key_version"])), unhexed(in["stored"]), f...)
	key := inner
	switch num(c["slot_type"]) {
	case 1, 2:
		key = openHPKERecord(unhexed(in["kem_seed"]), rec("slot-info", append([][]byte{[]byte(kemSuite)}, f...)...), inner)
	case 3:
		key = envelopeOpen(14, derive(unhexed(in["token_body"]), rec("token-slot-key", f...)), c["slot_id"].(string), 1, inner, f...)
	case 4:
	default:
		need(false, "slot type")
	}
	need(len(key) == 32, "key length")
	need(hmac.Equal(envSubkey(key, c, "commitment"), unhexed(in["commitment"])), "commitment")
	return hex.EncodeToString(key)
}

func personalFields(c obj) [][]byte {
	var out [][]byte
	for _, n := range []string{"org_id", "project_id", "env_id", "key_id", "row_id", "owner_principal_id", "holder_key_id"} {
		out = append(out, []byte(c[n].(string)))
	}
	return out
}

// --- Signatures and MACs (section 8) ----------------------------------------

func signatureInput(ids []string, payload []byte) []byte {
	var raw [][]byte
	for _, id := range ids {
		raw = append(raw, []byte(id))
	}
	return rec("signature", []byte(sigSuite), sortedList(raw...), payload)
}

type sealedSigner struct {
	id     string
	ed, ml []byte
}

func signRecord(payload []byte, signers ...sealedSigner) []byte {
	var ids []string
	for _, s := range signers {
		ids = append(ids, s.id)
	}
	message := signatureInput(ids, payload)
	var entries [][]byte
	for _, s := range signers {
		ml := must1(must1(mldsa.NewPrivateKey(mldsa.MLDSA65(), s.ml)).SignDeterministic(message, &mldsa.Options{Context: sigLabel}))
		entries = append(entries, lp([]byte(s.id), []byte(sigSuite), ed25519.Sign(ed25519.NewKeyFromSeed(s.ed), message), ml))
	}
	return rec("signed", payload, sortedList(entries...))
}

type verifierKey struct {
	id     string
	ed, ml []byte
}

func verifyRecord(signed []byte, required ...verifierKey) []byte {
	f := splitRec("signed", 2, signed)
	entries := decodeField("list/0:(id,text,bytes,bytes)", f[1]).([]any)
	need(len(entries) == len(required) && len(required) > 0, "signers")
	required = slices.Clone(required)
	slices.SortFunc(required, func(a, b verifierKey) int { return strings.Compare(a.id, b.id) })
	var ids []string
	for _, r := range required {
		ids = append(ids, r.id)
	}
	message := signatureInput(ids, f[0])
	for i, r := range required {
		e := entries[i].([]any)
		ed, ml := unhexed(e[2]), unhexed(e[3])
		need(e[0] == r.id && e[1] == sigSuite && len(ed) == 64 && len(ml) == mldsaSize, "signers")
		pub := must1(mldsa.NewPublicKey(mldsa.MLDSA65(), r.ml))
		edOK := ed25519.Verify(r.ed, message, ed)
		need(mldsa.Verify(pub, message, ml, &mldsa.Options{Context: sigLabel}) == nil && edOK, "signature")
	}
	return f[0]
}

func macRecord(in obj, payload []byte) []byte {
	id, version := []byte(in["org_key_id"].(string)), u32(uint32(num(in["org_key_version"])))
	h := hmac.New(sha256.New, orgSubkey(in, in["purpose"].(string)))
	h.Write(rec("mac-input", []byte(macSuite), id, version, payload))
	return rec("authenticated", payload, []byte(macSuite), id, version, h.Sum(nil))
}

func macVerify(in obj, record []byte) []byte {
	payload := splitRec("authenticated", 5, record)[0]
	need(hmac.Equal(macRecord(in, payload), record), "tag")
	return payload
}

func signingKeyID(purpose string, ed, ml []byte) string {
	return "sk_" + hx(sum(rec("signing-key", []byte(purpose), []byte(sigSuite), ed, ml)))
}

// readApprovers checks the rules of section 12.2 and returns the keys that may sign the next list.
func readApprovers(payload []byte) (list obj, maySign map[string]verifierKey) {
	list, maySign = parseRecord("approver-list", payload), map[string]verifierKey{}
	count := map[string]int{}
	for _, a := range list["approvers"].([]any) {
		a := a.([]any)
		purpose, id, ed, ml := a[0].(string), a[1].(string), unhexed(a[2]), unhexed(a[3])
		need(len(ml) == 1952 && id == signingKeyID(purpose, ed, ml) && a[2] != list["log_key"], "approver key")
		count[purpose]++
		if purpose != "owner" {
			maySign[id] = verifierKey{id, ed, ml}
		}
	}
	owners, coApprovers, reserves := count["owner"], count["co-approver"], count["reserve"]
	need(owners >= 1 && owners <= 2 && coApprovers >= 1 && coApprovers <= 2 && reserves <= 1 && owners+coApprovers+reserves == len(list["approvers"].([]any)), "approvers")
	return list, maySign
}

func walkApprovers(in obj) any {
	held := unhexed(in["known"])
	steps := in["steps"].([]any)
	need(len(steps) <= 64, "steps")
	for _, s := range steps {
		signed := unhexed(s)
		next := splitRec("signed", 2, signed)[0]
		before, maySign := readApprovers(held)
		after, _ := readApprovers(next)
		need(num(after["sequence"]) == num(before["sequence"])+1 && after["previous_hash"] == hx(sum(held)), "order")
		signers := decodeField("list/0:(id,text,bytes,bytes)", splitRec("signed", 2, signed)[1]).([]any)
		need(len(signers) == 1, "signers")
		key, ok := maySign[signers[0].([]any)[0].(string)]
		need(ok, "signers")
		verifyRecord(signed, key)
		held = next
	}
	return hx(sum(held))
}

func requiredKeys(v any) []verifierKey {
	var out []verifierKey
	for _, r := range v.([]any) {
		r := r.(obj)
		out = append(out, verifierKey{r["key_id"].(string), unhexed(r["ed25519_public_key"]), unhexed(r["mldsa65_public_key"])})
	}
	return out
}

// --- Policy, checkpoint and statements (sections 9 to 11) ---------------------

type rosterEntry struct {
	id, principal string
	role          uint64
	maySign, fp   bool
}

func readRoster(p obj) map[string]rosterEntry {
	out, people, signers := map[string]rosterEntry{}, map[string]bool{}, 0
	for _, it := range p["roster"].([]any) {
		t := it.([]any)
		e := rosterEntry{id: t[0].(string), role: num(t[1]), maySign: num(t[3]) == 1, fp: num(t[4]) == 1}
		e.principal, _ = t[2].(string)
		switch e.role {
		case 1:
			need(e.principal != "" && !people[e.principal], "principal")
			people[e.principal] = true
		case 2:
			need(e.principal == "" && e.maySign, "recovery entry")
		default:
			need(false, "role")
		}
		if e.maySign {
			signers++
		}
		out[e.id] = e
	}
	need(signers > 0, "nobody may sign")
	for _, l := range []string{"consumers", "destinations", "issuer_bindings"} {
		need(len(p[l].([]any)) == 0, "reserved list")
	}
	return out
}

// holderVerifiers indexes key records by their recomputed id.
func holderVerifiers(records any) map[string]verifierKey {
	out := map[string]verifierKey{}
	for _, r := range records.([]any) {
		raw := unhexed(r)
		k := parseRecord("holder-key", raw)
		id := "hk_" + hex.EncodeToString(sum(raw))
		out[id] = verifierKey{id, unhexed(k["ed25519_public_key"]), unhexed(k["mldsa65_public_key"])}
	}
	return out
}

func stringSet(v any) map[string]bool {
	out := map[string]bool{}
	for _, s := range v.([]any) {
		out[s.(string)] = true
	}
	return out
}

// effectiveKeys returns the check of section 9.2 for one roster entry.
func effectiveKeys(in obj) func(rosterEntry) bool {
	removed, held := stringSet(in["removed"]), map[string][]any{}
	for _, e := range in["entries"].([]any) {
		held[e.([]any)[0].(string)] = e.([]any)
	}
	return func(e rosterEntry) bool {
		h, ok := held[e.id]
		if !ok || removed[e.id] {
			return false
		}
		principal, _ := h[2].(string)
		return num(h[1]) == e.role && principal == e.principal
	}
}

func acceptPolicy(in obj) any {
	signed := unhexed(in["next"])
	payload := splitRec("signed", 2, signed)[0]
	next := parseRecord("org-policy", payload)
	roster, keys := readRoster(next), holderVerifiers(in["holder_keys"])
	removed, admins := stringSet(in["removed"]), stringSet(in["admins"])
	signer := next["signer_key_id"].(string)
	need(next["org_id"] == in["org_id"] && next["protection_mode"] == "sealed", "org")
	registered := map[string]string{}
	for _, r := range in["registered"].([]any) {
		r := r.([]any)
		p, _ := r[1].(string)
		registered[r[0].(string)] = p
	}
	checkNew := func(e rosterEntry) {
		p, ok := registered[e.id]
		need(ok && p == e.principal && keys[e.id].id != "", "registration")
	}

	if in["previous"] == nil {
		need(num(next["policy_version"]) == 1 && next["previous_policy_hash"] == nil, "version")
		need(roster[signer].role == 2, "signer")
		members := 0
		for _, e := range roster {
			if e.role == 1 {
				members++
				need(e.maySign, "creator")
			}
			need(!e.fp, "comparison")
			checkNew(e)
		}
		need(members == 1, "creator")
	} else {
		raw := unhexed(in["previous"])
		prev := parseRecord("org-policy", raw)
		old := readRoster(prev)
		need(num(next["policy_version"]) == num(prev["policy_version"])+1, "version")
		need(next["previous_policy_hash"] == hex.EncodeToString(sum(raw)), "chain")
		by, ok := old[signer]
		need(ok && effectiveKeys(in)(by), "signer")
		admin := by.role == 2 || (by.maySign && admins[by.principal])
		replacement := selfReplacement(prev, next, by)
		need(admin || replacement, "authority")
		for id, e := range roster {
			was, kept := old[id]
			need(!removed[id] || (kept && replacement), "removed key")
			if kept {
				need(was.principal == e.principal, "principal")
				continue
			}
			need(e.fp || (replacement && e.principal == by.principal), "comparison")
			checkNew(e)
		}
	}
	need(keys[signer].id != "", "signer")
	verifyRecord(signed, keys[signer])
	return hex.EncodeToString(sum(payload))
}

// selfReplacement reports whether the only change is the signer's own entry.
func selfReplacement(prev, next obj, by rosterEntry) bool {
	if by.role != 1 {
		return false
	}
	for name, v := range prev {
		switch name {
		case "policy_version", "previous_policy_hash", "roster", "issued_at", "signer_key_id":
		default:
			if fmt.Sprint(v) != fmt.Sprint(next[name]) {
				return false
			}
		}
	}
	old, now := readRoster(prev), readRoster(next)
	if len(old) != len(now) {
		return false
	}
	if _, still := now[by.id]; still {
		return false
	}
	for id, e := range now {
		if was, kept := old[id]; kept {
			if was != e {
				return false
			}
		} else if e.role != by.role || e.principal != by.principal || e.maySign != by.maySign || e.fp {
			return false
		}
	}
	return true
}

func acceptCheckpoint(in obj) any {
	record := unhexed(in["record"])
	parts := splitLP(record)
	need(len(parts) > 1, "short")
	payload := parts[1]
	c := parseRecord("org-checkpoint", payload)
	hash := hex.EncodeToString(sum(payload))
	need(c["instance_id"] == in["instance_id"] && c["org_id"] == in["org_id"], "org")
	if c["key_state"] == "open" {
		need(c["base_checkpoint_hash"] == nil && c["previous_checkpoint_hash"] == nil && num(c["base_sequence"]) == 0, "base")
		need(c["org_key_id"] == in["org_key_id"] && num(c["org_key_version"]) == num(in["org_key_version"]), "org key")
		mac := obj{"purpose": "checkpoint-mac"}
		for _, n := range []string{"org_id", "org_key", "org_key_id", "org_key_version"} {
			mac[n] = in[n]
		}
		macVerify(mac, record)
	} else {
		need(slices.Contains([]any{"cut-off", "shred-pending", "shredded"}, c["key_state"]), "key state")
		verifyRecord(record, requiredKeys(in["node_store"])...)
		raw := unhexed(in["base"])
		base := parseRecord("org-checkpoint", raw)
		need(base["key_state"] == "open" && c["base_checkpoint_hash"] == hex.EncodeToString(sum(raw)), "base")
		for _, n := range []string{"policy_version", "policy_hash", "environment_set", "org_key_id", "org_key_version"} {
			need(c[n] == base[n], "changed "+n)
		}
		need(num(c["base_sequence"]) == num(base["sequence"]), "base")
		raw = unhexed(in["previous"])
		previous := parseRecord("org-checkpoint", raw)
		need(c["previous_checkpoint_hash"] == hex.EncodeToString(sum(raw)) && num(c["sequence"]) == num(previous["sequence"])+1, "previous")
		if previous["key_state"] == "open" {
			need(in["previous"] == in["base"], "previous")
		} else {
			need(previous["base_checkpoint_hash"] == c["base_checkpoint_hash"] && num(previous["base_sequence"]) == num(c["base_sequence"]), "previous")
		}
		if last, ok := in["last_open_floor"].([]any); ok && num(last[0]) == num(c["restore_epoch"]) {
			need(num(last[1]) < num(base["sequence"]) || (num(last[1]) == num(base["sequence"]) && last[2] == c["base_checkpoint_hash"]), "newer open checkpoint")
		}
	}
	need(num(c["restore_epoch"]) == num(in["restore_epoch"]) && c["restore_epoch_hash"] == in["restore_epoch_hash"], "epoch")
	floor := in["floor"].([]any)
	fe, fs, ce, cs := num(floor[0]), num(floor[1]), num(c["restore_epoch"]), num(c["sequence"])
	need(ce > fe || (ce == fe && (cs > fs || (cs == fs && floor[2] == hash))), "floor")
	return hash
}

// chainStep is one checkpoint with the rows and the key holder list it commits to.
type chainStep struct {
	checkpoint, holders obj
	hash                string
	rows                map[string]obj
	state               []any
}

func readStep(payload []byte, s obj) chainStep {
	step := chainStep{checkpoint: parseRecord("org-checkpoint", payload), holders: parseRecord("key-holder-list", unhexed(s["holders"])), hash: hx(sum(payload)), rows: map[string]obj{}}
	need(step.checkpoint["key_holder_list_hash"] == hx(sum(unhexed(s["holders"]))), "key holder list")
	var leaves [][]byte
	for _, raw := range s["rows"].([]any) {
		row := parseRecord("security-row", unhexed(raw))
		step.rows[row["row_id"].(string)] = row
		leaves = append(leaves, encodeRecord("security-entry", obj{"row_id": row["row_id"], "row_kind": row["row_kind"], "row_hash": hx(sum(unhexed(raw)))}))
		if row["row_kind"] == "org-state" {
			need(step.state == nil, "org state")
			step.state = row["fields"].([]any)
		}
	}
	slices.SortFunc(leaves, bytes.Compare)
	need(step.checkpoint["security_set"] == hx(setDigest("security", leaves)), "security set")
	need(len(step.state) == 10 && step.state[2] == hx([]byte(step.checkpoint["key_state"].(string))), "org state")
	return step
}

// checkOrgState checks the fields of the org-state row against the step before it. A restore is not covered.
func checkOrgState(old, now chainStep) {
	const keyState, changedAt, destroy, cause, epoch, sequence, by = 2, 3, 4, 6, 7, 8, 9
	was, is, state := old.state, now.state, now.checkpoint["key_state"]
	need((is[cause] == "") == (is[epoch] == "") && (is[cause] == "") == (is[sequence] == ""), "end of contract")
	switch {
	case is[cause] == "":
	case was[cause] == "":
		need(state == "cut-off" && old.checkpoint["key_state"] != "shred-pending", "step 1 during a shred")
		need(is[epoch] == hx(u64(num(now.checkpoint["restore_epoch"]))) && is[sequence] == hx(u64(num(now.checkpoint["sequence"]))), "step 1 names another checkpoint")
	default:
		need(slices.Equal(is[cause:by], was[cause:by]), "end of contract changed")
	}
	need((is[destroy] != "") == (state == "shred-pending" || state == "shredded"), "destroy_not_before")
	if state == "shred-pending" || state == "shredded" {
		need(is[by] == hx([]byte("org")) || (is[by] == hx([]byte("contract")) && is[cause] != "" && was[cause] != ""), "shred_by")
		need(was[by] == "" || was[by] == is[by], "shred_by changed")
	} else {
		need(is[by] == "", "shred_by")
		need(was[by] != hx([]byte("contract")) || is[cause] == "", "contract shred cancelled without a release")
	}
	if is[keyState] == was[keyState] && slices.Equal(is[cause:], was[cause:]) {
		need(slices.Equal(is[changedAt:cause], was[changedAt:cause]), "evidence or times")
	}
}

// allowedStep checks the changes of section 11.2, without the statements that
// some of them need.
func allowedStep(old, now chainStep) {
	next := map[string][]string{"open": {"cut-off", "shred-pending"}, "cut-off": {"cut-off", "shred-pending"}, "shred-pending": {"shred-pending", "cut-off", "shredded"}, "shredded": {"shredded"}}
	state := now.checkpoint["key_state"].(string)
	need(slices.Contains(next[old.checkpoint["key_state"].(string)], state), "key state")
	checkOrgState(old, now)

	admins := 0
	for id, row := range now.rows {
		was, ok := old.rows[id]
		need(ok && row["row_kind"] == was["row_kind"], "new row")
		need(row["row_kind"] != "support-grant" && row["row_kind"] != "support-approval", "support")
		if row["row_kind"] == "admin-role" {
			admins++
		}
		if fmt.Sprint(row) != fmt.Sprint(was) {
			need(row["row_kind"] == "org-state" && num(row["row_version"]) == num(was["row_version"])+1, "changed row")
		}
	}
	for id, row := range old.rows {
		if _, kept := now.rows[id]; !kept {
			need(slices.Contains([]any{"admin-role", "support-grant", "support-approval"}, row["row_kind"]), "deleted row")
		}
	}
	need(admins > 0, "last admin")

	removed := stringSet(now.holders["removed"])
	left := map[string]bool{}
	for _, e := range now.holders["entries"].([]any) {
		left[fmt.Sprint(e)] = true
	}
	want := stringSet(old.holders["removed"])
	kept := 0
	for _, e := range old.holders["entries"].([]any) {
		if left[fmt.Sprint(e)] {
			kept++
		} else {
			want[e.([]any)[0].(string)] = true
		}
	}
	need(kept == len(left) && maps.Equal(want, removed), "key holder list")
	changed := uint64(0)
	if kept < len(old.holders["entries"].([]any)) {
		changed = 1
	}
	need(num(now.holders["list_version"]) == num(old.holders["list_version"])+changed && now.holders["org_id"] == old.holders["org_id"], "key holder list")
}

// walkCutOff checks the whole chain from the base and compares it with every
// entry that the store has, as an undo does (section 11.2). It returns the
// newest hash and whether the store has it: if not, the node writes that entry
// next. The base's MAC is checked later, when the org key opens.
func walkCutOff(in obj) any {
	var chain []chainStep
	for i, s := range in["steps"].([]any) {
		s := s.(obj)
		raw := unhexed(s["checkpoint"])
		if i == 0 {
			chain = append(chain, readStep(raw, s))
			need(chain[0].checkpoint["key_state"] == "open", "base")
			continue
		}
		step, base, old := readStep(verifyRecord(raw, requiredKeys(in["node_store"])...), s), chain[0], chain[i-1]
		c := step.checkpoint
		for _, n := range []string{"instance_id", "org_id", "restore_epoch", "restore_epoch_hash", "policy_version", "policy_hash", "environment_set", "org_key_id", "org_key_version"} {
			need(c[n] == base.checkpoint[n], "changed "+n)
		}
		need(c["base_checkpoint_hash"] == base.hash && num(c["base_sequence"]) == num(base.checkpoint["sequence"]), "base")
		need(c["previous_checkpoint_hash"] == old.hash && num(c["sequence"]) == num(old.checkpoint["sequence"])+1, "previous")
		allowedStep(old, step)
		chain = append(chain, step)
	}
	need(len(chain) > 1, "short")
	first, covered := num(chain[0].checkpoint["sequence"]), false
	for _, e := range in["store_entries"].([]any) {
		e := e.([]any)
		need(num(e[0]) == num(chain[0].checkpoint["restore_epoch"]), "epoch")
		if num(e[1]) < first {
			continue
		}
		at := num(e[1]) - first
		need(at < uint64(len(chain)) && chain[at].hash == e[2], "equivocation")
		covered = covered || at == uint64(len(chain)-1)
	}
	return []any{chain[len(chain)-1].hash, covered}
}

func acceptStatements(in obj) any {
	policy := parseRecord("org-policy", unhexed(in["policy"]))
	roster, keys := readRoster(policy), holderVerifiers(in["holder_keys"])
	effective, admins, now := effectiveKeys(in), stringSet(in["admins"]), num(in["now"])
	people, recovery := map[string]bool{}, false
	for _, s := range in["statements"].([]any) {
		signed := unhexed(s)
		a := parseRecord("org-action", splitRec("signed", 2, signed)[0])
		for _, n := range []string{"org_id", "action", "subject", "restore_epoch", "state_version", "subject_hash"} {
			need(a[n] == in[n], "statement "+n)
		}
		from, until := num(a["issued_at"]), num(a["expires_at"])
		need(from <= now+300 && now <= until && until >= from && until-from <= 7*86400, "time")
		e, ok := roster[a["signer_key_id"].(string)]
		need(ok && effective(e) && (e.maySign || in["action"] == "cut-off") && keys[e.id].id != "", "signer")
		verifyRecord(signed, keys[e.id])
		if e.role == 2 {
			recovery = true
			continue
		}
		need(admins[e.principal], "admin")
		people[e.principal] = true
	}
	switch in["action"] {
	case "cut-off", "approve-support":
		need(in["action"] == "cut-off" || in["key_state"] == "open", "support while keys are off")
		need(len(people) >= 1, "quorum")
	case "undo-cut-off", "start-shred", "cancel-shred":
		need(len(people) >= 2 || (len(people) == 1 && recovery), "quorum")
	default:
		need(false, "action")
	}
	return true
}

// --- Transit envelope (section 13) --------------------------------------------

const hexUpper = "0123456789ABCDEF"

// strictEscapes accepts exactly one spelling: the plain characters unescaped
// and every other byte as an uppercase escape.
func strictEscapes(s, plain string) bool {
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(plain, s[i]) >= 0 {
			continue
		}
		if s[i] != '%' || i+2 >= len(s) {
			return false
		}
		hi, lo := strings.IndexByte(hexUpper, s[i+1]), strings.IndexByte(hexUpper, s[i+2])
		if hi < 0 || lo < 0 || strings.IndexByte(plain, byte(hi<<4|lo)) >= 0 {
			return false
		}
		i += 2
	}
	return true
}

const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"

func strictTarget(path string, query any) {
	need(strings.HasPrefix(path, "/") && strictEscapes(strings.ReplaceAll(path, "/", ""), unreserved+"!$&'()*+,;=:@"), "envelope_invalid")
	for _, banned := range []string{"%2F", "%5C", "%00"} {
		need(!strings.Contains(path, banned), "envelope_invalid")
	}
	if path != "/" {
		for _, segment := range strings.Split(path[1:], "/") {
			need(segment != "" && segment != "." && segment != "..", "envelope_invalid")
		}
	}
	if query == nil {
		return
	}
	for _, pair := range strings.Split(query.(string), "&") {
		name, value, ok := strings.Cut(pair, "=")
		need(ok && name != "" && strictEscapes(name, unreserved) && strictEscapes(value, unreserved), "envelope_invalid")
	}
}

func transitAAD(r obj, epoch uint64, keyID string, nonce []byte, at uint64) []byte {
	query, _ := r["query"].(string)
	return rec("transit-aad", []byte(r["instance_origin"].(string)), []byte(r["method"].(string)), []byte(r["path"].(string)), []byte(query),
		[]byte(r["content_type"].(string)), sum(unhexed(r["body"])), []byte(r["org_id"].(string)), []byte(r["presenter_kind"].(string)),
		encodeField("id?", r["presenter_id"]), u64(epoch), []byte(keyID), nonce, u64(at))
}

func transitInfo(origin string, epoch uint64, keyID string) []byte {
	return rec("transit-info", []byte(kemSuite), []byte(origin), u64(epoch), []byte(keyID))
}

func transitSeal(in obj) any {
	r, epoch, id := in["request"].(obj), num(in["epoch"]), in["epoch_key_id"].(string)
	nonce, at := unhexed(in["client_nonce"]), num(in["timestamp"])
	payload := encodeRecord("transit-payload", obj{"credentials": in["credentials"]})
	enc, ct := hpkeSeal(unhexed(in["epoch_public_key"]), unhexed(in["encapsulation_random"]), transitInfo(r["instance_origin"].(string), epoch, id), transitAAD(r, epoch, id, nonce, at), payload)
	return "v1." + base64.RawURLEncoding.EncodeToString(rec("transit-envelope", []byte(kemSuite), u64(epoch), []byte(id), nonce, u64(at), enc, ct))
}

func transitOpen(in obj) any {
	header := in["header"].(string)
	need(len(header) <= 16384, "envelope_invalid")
	version, body, ok := strings.Cut(header, ".")
	need(ok, "envelope_invalid")
	need(version == "v1", "envelope_invalid")
	need(!strings.ContainsAny(body, "\r\n"), "envelope_invalid")
	raw, err := base64.RawURLEncoding.Strict().DecodeString(body)
	need(err == nil, "envelope_invalid")
	e := wireParse("transit-envelope", raw)
	need(e["kem_suite"] == kemSuite && len(unhexed(e["client_nonce"])) == 16 && len(unhexed(e["enc"])) == 1120, "envelope_invalid")
	now, at := num(in["now"]), num(e["timestamp"])
	need(at+25_000 >= now && at <= now+5_000, "clock_skew")
	need(num(e["epoch"]) == num(in["epoch"]) && e["epoch_key_id"] == in["epoch_key_id"] && now < (num(in["epoch"])+2)*3_600_000, "epoch_unknown")
	r := in["request"].(obj)
	strictTarget(r["path"].(string), r["query"])
	epoch, id := num(e["epoch"]), e["epoch_key_id"].(string)
	sk := must1(hpke.MLKEM768X25519().NewPrivateKey(unhexed(in["epoch_seed"])))
	recipient, err := hpke.NewRecipient(unhexed(e["enc"]), sk, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), transitInfo(r["instance_origin"].(string), epoch, id))
	need(err == nil, "envelope_invalid")
	payload, err := recipient.Open(transitAAD(r, epoch, id, unhexed(e["client_nonce"]), at), unhexed(e["ciphertext"]))
	need(err == nil, "envelope_invalid")
	credentials := wireParse("transit-payload", payload)["credentials"].([]any)
	need(len(credentials) > 0, "envelope_invalid")
	for _, c := range credentials {
		kind, size := num(c.([]any)[0]), len(c.([]any)[1].(string))/2
		switch kind {
		case 1, 2:
			need(size == 32 && (r["presenter_kind"] == "session" || r["presenter_kind"] == "credential"), "envelope_invalid")
		case 3, 4:
			need(len(credentials) == 1 && size > 0 && size <= 8192 && r["presenter_kind"] == "enveloped", "envelope_invalid")
		default:
			need(false, "envelope_invalid")
		}
	}
	return credentials
}

// wireParse is parseRecord with the one reason that a client may see.
func wireParse(name string, b []byte) (out obj) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(refused); ok {
				panic(refused("envelope_invalid"))
			}
			panic(r)
		}
	}()
	return parseRecord(name, b)
}

// --- Operations ---------------------------------------------------------------

var sealedOps map[string]func(obj) any

func init() {
	str := func(in obj, n string) []byte { return []byte(in[n].(string)) }
	list := func(v any) (out [][]byte) {
		for _, x := range v.([]any) {
			out = append(out, unhexed(x))
		}
		return out
	}
	sealedOps = map[string]func(obj) any{
		"record-encode": func(in obj) any {
			raw := encodeRecord(in["record"].(string), in["value"].(obj))
			parseRecord(in["record"].(string), raw)
			return hx(raw)
		},
		"record-parse": func(in obj) any { return parseRecord(in["record"].(string), unhexed(in["bytes"])) },
		"set-digest":   func(in obj) any { return hx(setDigest(in["set"].(string), list(in["leaves"]))) },
		"sha256":       func(in obj) any { return hx(sum(unhexed(in["bytes"]))) },
		"subkey": func(in obj) any {
			fields := [][]byte{str(in, "purpose")}
			for _, id := range in["ids"].([]any) {
				fields = append(fields, []byte(id.(string)))
			}
			return hx(derive(unhexed(in["key"]), rec(in["family"].(string)+"-subkey", append(fields, u32(uint32(num(in["version"]))))...)))
		},
		"holder-key": func(in obj) any {
			h := holderFrom(unhexed(in["seed"]), byte(num(in["role"])), in["org_id"].(string))
			return obj{"kem_seed": hx(h.kem), "ed25519_seed": hx(h.ed), "mldsa65_seed": hx(h.ml), "holder_key": hx(h.record), "holder_key_id": h.id, "fingerprint": fingerprint(h.record)}
		},
		"signing-key-id": func(in obj) any {
			return signingKeyID(in["purpose"].(string), unhexed(in["ed25519_public_key"]), unhexed(in["mldsa65_public_key"]))
		},
		"epoch-key-id": func(in obj) any {
			return "ek_" + hx(sum(rec("epoch-key-id", u64(num(in["epoch"])), []byte(kemSuite), hpkePublic(unhexed(in["seed"])))))
		},
		"custody-aad": func(in obj) any {
			return hx(sum(rec("custody-aad", str(in, "org_id"), str(in, "purpose"), str(in, "key_id"), u32(uint32(num(in["key_version"]))), str(in, "provider"))))
		},
		"envelope-seal": func(in obj) any {
			return hx(envelopeSeal(byte(num(in["kind"])), unhexed(in["key"]), in["key_id"].(string), uint32(num(in["key_version"])), unhexed(in["nonce"]), unhexed(in["plaintext"]), list(in["aad"])...))
		},
		"envelope-open": func(in obj) any {
			return hx(envelopeOpen(byte(num(in["kind"])), unhexed(in["key"]), in["key_id"].(string), uint32(num(in["key_version"])), unhexed(in["stored"]), list(in["aad"])...))
		},
		"hpke-seal": func(in obj) any {
			enc, ct := hpkeSeal(unhexed(in["public_key"]), unhexed(in["encapsulation_random"]), unhexed(in["info"]), unhexed(in["aad"]), unhexed(in["plaintext"]))
			return obj{"enc": hx(enc), "ciphertext": hx(ct)}
		},
		"hpke-open": func(in obj) any {
			return hx(hpkeOpen(unhexed(in["seed"]), unhexed(in["enc"]), unhexed(in["info"]), unhexed(in["aad"]), unhexed(in["ciphertext"])))
		},
		"slot-seal": slotSeal,
		"slot-open": slotOpen,
		"personal-seal": func(in obj) any {
			f := personalFields(in)
			inner := hpkeRecord(unhexed(in["holder_kem_public_key"]), unhexed(in["encapsulation_random"]), rec("personal-info", append([][]byte{[]byte(kemSuite)}, f...)...), unhexed(in["value"]))
			return hx(envelopeSeal(15, orgSubkey(in, "personal-slot"), in["org_key_id"].(string), uint32(num(in["org_key_version"])), unhexed(in["outer_nonce"]), inner, f...))
		},
		"personal-open": func(in obj) any {
			f := personalFields(in)
			inner := envelopeOpen(15, orgSubkey(in, "personal-slot"), in["org_key_id"].(string), uint32(num(in["org_key_version"])), unhexed(in["stored"]), f...)
			return hx(openHPKERecord(unhexed(in["kem_seed"]), rec("personal-info", append([][]byte{[]byte(kemSuite)}, f...)...), inner))
		},
		"sign": func(in obj) any {
			var signers []sealedSigner
			for _, s := range in["signers"].([]any) {
				s := s.(obj)
				signers = append(signers, sealedSigner{s["key_id"].(string), unhexed(s["ed25519_seed"]), unhexed(s["mldsa65_seed"])})
			}
			return hx(signRecord(unhexed(in["payload"]), signers...))
		},
		"verify":            func(in obj) any { return hx(verifyRecord(unhexed(in["signed"]), requiredKeys(in["required"])...)) },
		"mac":               func(in obj) any { return hx(macRecord(in, unhexed(in["payload"]))) },
		"mac-verify":        func(in obj) any { return hx(macVerify(in, unhexed(in["record"]))) },
		"policy-accept":     acceptPolicy,
		"checkpoint-accept": acceptCheckpoint,
		"cut-off-walk":      walkCutOff,
		"statements-accept": acceptStatements,
		"approver-walk":     walkApprovers,
		"request-target": func(in obj) any {
			strictTarget(in["path"].(string), in["query"])
			return true
		},
		"hosted-origin": func(in obj) any {
			host, ok := strings.CutPrefix(in["origin"].(string), "https://")
			need(ok && len(host) <= 253, "origin")
			for _, l := range strings.Split(host, ".") {
				need(regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`).MatchString(l) && !strings.HasPrefix(l, "xn--"), "origin")
			}
			return true
		},
		"transit-seal": transitSeal,
		"transit-open": transitOpen,
		"recovery-string": func(in obj) any {
			return must1(crypto.ArtifactFromBody("rk", unhexed(in["seed"])))
		},
		"recovery-parse": func(in obj) any {
			need(crypto.ParseArtifact(in["string"].(string), "rk") == nil, "recovery string")
			return true
		},
		"check-code": func(in obj) any {
			pk, nonce := unhexed(in["public_key"]), unhexed(in["nonce_new"])
			commit := sum(rec("pair-commit", str(in, "pairing_id"), pk, nonce))
			need(in["commit"] == nil || in["commit"] == hx(commit), "commit")
			t := sum(rec("pair-transcript", str(in, "instance_origin"), str(in, "account_id"), str(in, "pairing_id"), commit, pk, nonce, unhexed(in["nonce_enrolled"])))
			return obj{"commit": hx(commit), "transcript_hash": hx(t), "code": fmt.Sprintf("%08d", binary.BigEndian.Uint64(t)%100_000_000)}
		},
		"browser-seal": func(in obj) any {
			ids := [][]byte{str(in, "key_origin"), str(in, "account_id"), str(in, "org_id"), str(in, "credential_id")}
			key, nonce := derive(unhexed(in["prf_output"]), rec("browser-wrap", ids...)), unhexed(in["nonce"])
			ct := must1(chacha20poly1305.NewX(key)).Seal(nil, nonce, unhexed(in["seed"]), rec("browser-aad", ids...))
			return obj{"prf_input": hx(sum(rec("browser-prf", ids[0], unhexed(in["local_salt"])))), "stored": hx(rec("browser-seed", append(ids, nonce, ct)...))}
		},
	}
}

// --- Vectors --------------------------------------------------------------------

type sealedBuilder struct {
	t     *testing.T
	cases []sealedCase
}

func (b *sealedBuilder) ok(name, op string, in obj) any {
	b.t.Helper()
	in = normalise(in).(obj)
	out, reason := runSealed(op, in)
	if reason != "" {
		b.t.Fatalf("%s: refused: %s", name, reason)
	}
	b.cases = append(b.cases, sealedCase{Name: name, Op: op, In: in, Out: out})
	return out
}

func (b *sealedBuilder) hex(name, op string, in obj) string { return b.ok(name, op, in).(string) }

// not adds a refusal that differs from the accepted case base only by the edits.
func (b *sealedBuilder) not(name, base, reject string, edits ...sealedEdit) {
	b.t.Helper()
	i := slices.IndexFunc(b.cases, func(c sealedCase) bool { return c.Name == base })
	if i < 0 {
		b.t.Fatalf("%s: no base %s", name, base)
	}
	for j := range edits {
		if edits[j].Set != nil {
			edits[j].Set = normalise(edits[j].Set)
		}
	}
	b.cases = append(b.cases, sealedCase{Name: name, Op: b.cases[i].Op, Base: base, Edit: edits, Reject: reject})
}

func (b *sealedBuilder) notInput(name, op, reject string, in obj) {
	b.cases = append(b.cases, sealedCase{Name: name, Op: op, In: normalise(in).(obj), Reject: reject})
}

func set(path string, v any) sealedEdit     { return sealedEdit{Path: path, Set: v} }
func flip(path string, at int) sealedEdit   { return sealedEdit{Path: path, Flip: &at} }
func appended(path, more string) sealedEdit { return sealedEdit{Path: path, Append: more} }
func cut(path string, n int) sealedEdit     { return sealedEdit{Path: path, Cut: n} }
func testBytes(name string) []byte          { return sum([]byte("hikyo sealed test vector " + name)) }
func testHex(name string) string            { return hex.EncodeToString(testBytes(name)) }
func testRandom64(name string) string       { return testHex(name+" 1") + testHex(name+" 2") }
func with(base obj, more obj) obj {
	out := obj{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range more {
		out[k] = v
	}
	return out
}

func applyEdits(t *testing.T, in obj, edits []sealedEdit) obj {
	t.Helper()
	in = normalise(in).(obj)
	for _, e := range edits {
		var at any = in
		steps := strings.Split(e.Path, ".")
		for _, s := range steps[:len(steps)-1] {
			if l, ok := at.([]any); ok {
				i, _ := strconv.Atoi(s)
				at = l[i]
			} else {
				at = at.(obj)[s]
			}
		}
		last := steps[len(steps)-1]
		get, put := func() any { return at.(obj)[last] }, func(v any) { at.(obj)[last] = v }
		if l, ok := at.([]any); ok {
			i, _ := strconv.Atoi(last)
			get, put = func() any { return l[i] }, func(v any) { l[i] = v }
		}
		switch {
		case e.Set != nil:
			put(e.Set)
		case e.Flip != nil:
			raw := unhexed(get())
			i := *e.Flip
			if i < 0 {
				i += len(raw)
			}
			raw[i] ^= 1
			put(hex.EncodeToString(raw))
		case e.Append != "":
			put(get().(string) + e.Append)
		case e.Cut > 0:
			s := get().(string)
			put(s[:len(s)-2*e.Cut])
		default:
			t.Fatalf("empty edit at %s", e.Path)
		}
	}
	return in
}

func (b *sealedBuilder) build() {
	const (
		org, otherOrg = "org_0197a000-0000-7000-8000-000000000001", "org_0197a000-0000-7000-8000-000000000002"
		project       = "prj_0197a000-0000-7000-8000-000000000003"
		env, otherEnv = "env_0197a000-0000-7000-8000-000000000004", "env_0197a000-0000-7000-8000-000000000005"
		alice, bob    = "usr_0197a000-0000-7000-8000-000000000006", "usr_0197a000-0000-7000-8000-000000000007"
		carol         = "usr_0197a000-0000-7000-8000-000000000008"
		orgKeyID      = "oky_0197a000-0000-7000-8000-000000000009"
		envKeyID      = "eky_0197a000-0000-7000-8000-00000000000a"
		instance      = "ins_0197a000-0000-7000-8000-00000000000b"
		valueKey      = "key_0197a000-0000-7000-8000-00000000000c"
		rowID         = "val_0197a000-0000-7000-8000-00000000000d"
		auditKeyID    = "aky_0197a000-0000-7000-8000-00000000000e"
		origin        = "https://eu.hikyo.example"
		start         = 1_800_000_000
		epoch         = start / 3600
	)
	orgKey, envKey, master := testHex("org key"), testHex("environment key"), testHex("master key")
	orgIn := obj{"org_id": org, "org_key": orgKey, "org_key_id": orgKeyID, "org_key_version": 1}

	// Holder keys.
	holder := func(name, seed string, role int) obj {
		return b.ok(name, "holder-key", obj{"seed": testHex(seed), "role": role, "org_id": org}).(obj)
	}
	aliceKey, bobKey := holder("holder key of Alice", "seed alice", 1), holder("holder key of Bob", "seed bob", 1)
	aliceNew, recovery := holder("second holder key of Alice", "seed alice 2", 1), holder("recovery key", "seed recovery", 2)
	recovery2, carolKey := holder("second recovery key", "seed recovery 2", 2), holder("holder key of Carol", "seed carol", 1)
	b.ok("the same seed in another org gives unrelated keys", "holder-key", obj{"seed": testHex("seed alice"), "role": 1, "org_id": otherOrg})
	b.ok("the same seed as a recovery key gives unrelated keys", "holder-key", obj{"seed": testHex("seed alice"), "role": 2, "org_id": org})
	rk := b.hex("recovery key string", "recovery-string", obj{"seed": testHex("seed recovery")})
	b.ok("recovery key string parses", "recovery-parse", obj{"string": rk})
	small := b.hex("recovery key string with leading zero bytes", "recovery-string", obj{"seed": strings.Repeat("00", 31) + "01"})
	b.ok("recovery key string with leading zero bytes parses", "recovery-parse", obj{"string": small})
	b.not("recovery key string that lost its leading zeros", "recovery key string with leading zero bytes parses", "refused", set("string", "hik_1_rk_12PiYsh"))
	b.not("recovery key string of another type", "recovery key string parses", "refused", set("string", strings.Replace(rk, "_rk_", "_wl_", 1)))
	wrong := "0"
	if strings.HasSuffix(rk, "0") {
		wrong = "1"
	}
	b.not("recovery key string with a typing error", "recovery key string parses", "refused", set("string", rk[:len(rk)-1]+wrong))
	kemPublic := func(k obj) string {
		return parseRecord("holder-key", unhexed(k["holder_key"]))["kem_public_key"].(string)
	}

	// Server keys.
	for _, purpose := range []string{"slot", "personal-slot", "field", "row-mac", "checkpoint-mac"} {
		b.ok("org subkey "+purpose, "subkey", obj{"family": "org", "key": orgKey, "purpose": purpose, "ids": []string{org, orgKeyID}, "version": 1})
	}
	envIDs := []string{org, project, env, envKeyID}
	sealKey := b.hex("environment subkey seal", "subkey", obj{"family": "env", "key": envKey, "purpose": "seal", "ids": envIDs, "version": 1})
	commitment := b.hex("environment key commitment", "subkey", obj{"family": "env", "key": envKey, "purpose": "commitment", "ids": envIDs, "version": 1})
	auditKey := testHex("audit key")
	auditFields := b.hex("audit subkey fields", "subkey", obj{"family": "audit", "key": auditKey, "purpose": "fields", "ids": []string{org, auditKeyID}, "version": 1})
	auditKEM := b.hex("audit subkey kem", "subkey", obj{"family": "audit", "key": auditKey, "purpose": "kem", "ids": []string{org, auditKeyID}, "version": 1})
	text := func(s ...string) (out []string) {
		for _, x := range s {
			out = append(out, hx([]byte(x)))
		}
		return out
	}
	envelope := func(name string, in obj) string {
		stored := b.hex(name+", sealed", "envelope-seal", in)
		open := with(in, obj{"stored": stored})
		delete(open, "nonce")
		delete(open, "plaintext")
		b.ok(name+", opened", "envelope-open", open)
		return stored
	}
	wrapped := envelope("org key under the master key", obj{"kind": 12, "key": master, "key_id": "master", "key_version": 1, "nonce": testHex("nonce org key")[:48], "plaintext": orgKey,
		"aad": append(text(org, orgKeyID), hx(u32(1)), hx(u32(1)))})
	b.not("wrapped org key read as that of another org", "org key under the master key, opened", "refused", set("aad.0", text(otherOrg)[0]))
	b.not("wrapped org key read as version 2", "org key under the master key, opened", "refused", set("aad.2", hx(u32(2))))
	aad := b.hex("custody associated data", "custody-aad", obj{"org_id": org, "purpose": "org-key", "key_id": orgKeyID, "key_version": 1, "provider": "scaleway"})
	b.ok("custody wrap row", "record-encode", obj{"record": "custody-wrap", "value": obj{"org_id": org, "purpose": "org-key", "key_id": orgKeyID, "key_version": 1, "provider": "scaleway",
		"key_reference": "test/" + aad[:8], "ciphertext": wrapped}})
	storedValue := envelope("value row", obj{"kind": 10, "key": sealKey, "key_id": envKeyID, "key_version": 1, "nonce": testHex("nonce value")[:48], "plaintext": hx([]byte("s3cret")),
		"aad": text(org, project, env, valueKey, rowID, "value_entries.ciphertext")})
	b.not("value row moved to another environment", "value row, opened", "refused", set("aad.2", text(otherEnv)[0]))
	b.not("value row moved to another row", "value row, opened", "refused", set("aad.4", text("val_other")[0]))
	b.not("pending value read as a published one", "value row, opened", "refused", set("aad.5", text("pending_changes.ciphertext")[0]))
	b.not("value row with the kind of a Standard value", "value row, opened", "refused", flip("stored", 1))
	b.not("value row with a changed tag", "value row, opened", "refused", flip("stored", -1))
	b.not("value row with a byte removed", "value row, opened", "refused", cut("stored", 1))
	b.not("value row under another key version", "value row, opened", "refused", set("key_version", 2))
	epochSeed := testHex("epoch seed")
	epochKeyID := b.hex("epoch key id", "epoch-key-id", obj{"epoch": epoch, "seed": epochSeed})
	envelope("epoch key under the master key", obj{"kind": 17, "key": master, "key_id": "master", "key_version": 1, "nonce": testHex("nonce epoch")[:48], "plaintext": epochSeed,
		"aad": []string{text(instance)[0], hx(u64(epoch)), text(epochKeyID)[0], hx(u32(1))}})

	// HPKE on its own.
	sealedHPKE := b.ok("hpke, sealed", "hpke-seal", obj{"public_key": hx(hpkePublic(testBytes("kem"))), "encapsulation_random": testRandom64("hpke"),
		"info": hx([]byte("info")), "aad": hx([]byte("aad")), "plaintext": hx([]byte("plaintext"))}).(obj)
	b.ok("hpke, opened", "hpke-open", obj{"seed": testHex("kem"), "enc": sealedHPKE["enc"], "ciphertext": sealedHPKE["ciphertext"], "info": hx([]byte("info")), "aad": hx([]byte("aad"))})
	b.not("hpke with a changed ML-KEM part", "hpke, opened", "refused", flip("enc", 0))
	b.not("hpke with a changed X25519 part", "hpke, opened", "refused", flip("enc", 1088))
	b.not("hpke with an all-zero X25519 part", "hpke, opened", "refused", set("enc", sealedHPKE["enc"].(string)[:2176]+strings.Repeat("00", 32)))
	b.not("hpke with a short encapsulated key", "hpke, opened", "refused", cut("enc", 1))
	b.not("hpke with other info", "hpke, opened", "refused", set("info", hx([]byte("other"))))
	b.not("hpke with other associated data", "hpke, opened", "refused", set("aad", hx([]byte("other"))))

	// Slots.
	slot := func(name string, kind int, holderID string, holderKeyID any, seal, open obj) string {
		context := obj{"org_id": org, "project_id": project, "env_id": env, "env_key_id": envKeyID, "env_key_version": 1, "slot_id": fmt.Sprintf("slt_%d", kind),
			"slot_type": kind, "holder_id": holderID, "holder_key_id": holderKeyID}
		in := with(orgIn, obj{"context": context})
		stored := b.hex(name+", sealed", "slot-seal", with(with(in, seal), obj{"env_key": envKey, "outer_nonce": testHex("outer " + name)[:48]}))
		b.ok(name+", opened", "slot-open", with(with(in, open), obj{"stored": stored, "commitment": commitment}))
		return stored
	}
	memberSlot := slot("member slot", 1, alice, aliceKey["holder_key_id"], obj{"holder_kem_public_key": kemPublic(aliceKey), "encapsulation_random": testRandom64("member slot")}, obj{"kem_seed": aliceKey["kem_seed"]})
	recoveryID := recovery["holder_key_id"]
	slot("recovery slot", 2, recoveryID.(string), recoveryID, obj{"holder_kem_public_key": kemPublic(recovery), "encapsulation_random": testRandom64("recovery slot")}, obj{"kem_seed": recovery["kem_seed"]})
	token := testHex("token body")
	slot("token slot", 3, "crd_1", nil, obj{"token_body": token, "inner_nonce": testHex("inner token slot")[:48]}, obj{"token_body": token})
	slot("instance slot", 4, "instance", nil, obj{}, obj{})
	for _, e := range []struct{ name, field, value string }{
		{"another org", "org_id", otherOrg}, {"another project", "project_id", "prj_other"}, {"another environment", "env_id", otherEnv},
		{"another slot", "slot_id", "slt_other"}, {"another holder", "holder_id", bob}, {"another holder key", "holder_key_id", bobKey["holder_key_id"].(string)},
	} {
		b.not("member slot moved to "+e.name, "member slot, opened", "refused", set("context."+e.field, e.value))
	}
	b.not("member slot read as another key version", "member slot, opened", "refused", set("context.env_key_version", 2))
	b.not("member slot read as an instance slot", "member slot, opened", "refused", set("context.slot_type", 4))
	b.not("member slot opened with another holder's key", "member slot, opened", "refused", set("kem_seed", bobKey["kem_seed"]))
	b.not("member slot under another org key", "member slot, opened", "refused", set("org_key", testHex("other org key")))
	b.not("slot whose key does not match the commitment", "member slot, opened", "refused", flip("commitment", 0))
	b.not("token slot opened with another token", "token slot, opened", "refused", set("token_body", testHex("other token")))
	// Someone with the org key moves Alice's inner record into another environment.
	moved := normalise(obj{"org_id": org, "project_id": project, "env_id": otherEnv, "env_key_id": envKeyID, "env_key_version": 1, "slot_id": "slt_1", "slot_type": 1, "holder_id": alice, "holder_key_id": aliceKey["holder_key_id"]}).(obj)
	original := with(moved, obj{"env_id": env})
	slotKey := orgSubkey(normalise(orgIn).(obj), "slot")
	inner := envelopeOpen(13, slotKey, orgKeyID, 1, unhexed(memberSlot), slotFields(original)...)
	b.not("inner record moved to another environment by a holder of the org key", "member slot, opened", "refused",
		set("context.env_id", otherEnv), set("stored", hx(envelopeSeal(13, slotKey, orgKeyID, 1, testBytes("moved")[:24], inner, slotFields(moved)...))),
		set("commitment", hx(envSubkey(unhexed(envKey), moved, "commitment"))))

	personal := with(orgIn, obj{"project_id": project, "env_id": env, "key_id": valueKey, "row_id": "psv_1", "owner_principal_id": alice, "holder_key_id": aliceKey["holder_key_id"]})
	storedPersonal := b.hex("personal value, sealed", "personal-seal", with(personal, obj{"holder_kem_public_key": kemPublic(aliceKey), "encapsulation_random": testRandom64("personal"), "outer_nonce": testHex("outer personal")[:48], "value": hx([]byte("mine"))}))
	b.ok("personal value, opened", "personal-open", with(personal, obj{"kem_seed": aliceKey["kem_seed"], "stored": storedPersonal}))
	b.not("personal value moved to another key", "personal value, opened", "refused", set("key_id", "key_other"))
	b.not("personal value of another person", "personal value, opened", "refused", set("owner_principal_id", bob))

	// Signatures.
	type hikyoKey struct {
		id     string
		signer obj
		pub    obj
	}
	hikyo := func(purpose string, who ...string) hikyoKey {
		name := strings.Join(append([]string{purpose}, who...), " ")
		edSeed, mlSeed := testBytes("ed "+name), testBytes("ml "+name)
		ed, ml := publicHalves(edSeed, mlSeed)
		id := b.hex("signing key id "+name, "signing-key-id", obj{"purpose": purpose, "ed25519_public_key": hx(ed), "mldsa65_public_key": hx(ml)})
		return hikyoKey{id, obj{"key_id": id, "ed25519_seed": hx(edSeed), "mldsa65_seed": hx(mlSeed)}, obj{"key_id": id, "ed25519_public_key": hx(ed), "mldsa65_public_key": hx(ml)}}
	}
	store, owner, co, inst := hikyo("node-store"), hikyo("owner"), hikyo("co-approver"), hikyo("instance")
	signedBy := func(name string, payload string, keys ...hikyoKey) string {
		var signers, required []obj
		for _, k := range keys {
			signers, required = append(signers, k.signer), append(required, k.pub)
		}
		out := b.hex(name+", signed", "sign", obj{"payload": payload, "signers": signers})
		b.ok(name+", verified", "verify", obj{"signed": out, "required": required})
		return out
	}
	personSign := func(k obj, payload string) string {
		return hx(signRecord(unhexed(payload), sealedSigner{k["holder_key_id"].(string), unhexed(k["ed25519_seed"]), unhexed(k["mldsa65_seed"])}))
	}
	encode := func(name string, value obj) string {
		return b.hex(name+" record", "record-encode", obj{"record": name, "value": value})
	}

	// Policy.
	encode("holder-key-registration", obj{"org_id": org, "principal_id": alice, "holder_key_id": aliceKey["holder_key_id"], "issued_at": start})
	entry := func(k obj, role int, who any, sign, fp int) []any {
		return []any{k["holder_key_id"], role, who, sign, fp}
	}
	policy := func(version int, previous any, signer obj, roster ...[]any) string {
		return hx(encodeRecord("org-policy", normalise(obj{"org_id": org, "policy_version": version, "previous_policy_hash": previous, "protection_mode": "sealed", "roster": roster,
			"sign_in_methods": []any{[]any{"passkey", nil, nil}}, "consumers": []any{}, "destinations": []any{}, "issuer_bindings": []any{}, "issued_at": start + version, "signer_key_id": signer["holder_key_id"]}).(obj)))
	}
	recoveryEntry := entry(recovery, 2, nil, 1, 0)
	var records []any
	var registered []any
	for _, k := range []struct {
		key obj
		who any
	}{{aliceKey, alice}, {aliceNew, alice}, {bobKey, bob}, {carolKey, carol}, {recovery, nil}, {recovery2, nil}} {
		records = append(records, k.key["holder_key"])
		registered = append(registered, []any{k.key["holder_key_id"], k.who})
	}
	heldAlice, heldBob, heldRecovery := []any{aliceKey["holder_key_id"], 1, alice}, []any{bobKey["holder_key_id"], 1, bob}, []any{recovery["holder_key_id"], 2, nil}
	policyIn := func(previous any, next string, held ...any) obj {
		return obj{"entries": append([]any{}, held...), "org_id": org, "previous": previous, "next": next, "holder_keys": records, "registered": registered, "removed": []any{}, "admins": []any{alice, bob}}
	}
	p1 := policy(1, nil, recovery, entry(aliceKey, 1, alice, 1, 0), recoveryEntry)
	h1 := b.hex("policy version 1", "policy-accept", policyIn(nil, personSign(recovery, p1)))
	b.ok("policy record parses", "record-parse", obj{"record": "org-policy", "bytes": p1})
	p2 := policy(2, h1, aliceKey, entry(aliceKey, 1, alice, 1, 0), entry(bobKey, 1, bob, 1, 1), recoveryEntry)
	h2 := b.hex("policy version 2 adds Bob, signed by Alice", "policy-accept", policyIn(p1, personSign(aliceKey, p2), heldAlice, heldRecovery))
	b.ok("policy version 2 signed by the recovery key", "policy-accept", policyIn(p1, personSign(recovery, policy(2, h1, recovery, entry(aliceKey, 1, alice, 1, 0), entry(bobKey, 1, bob, 1, 1), recoveryEntry)), heldAlice, heldRecovery))
	p3 := policy(3, h2, aliceKey, entry(aliceNew, 1, alice, 1, 0), entry(bobKey, 1, bob, 1, 1), recoveryEntry)
	replace := policyIn(p2, personSign(aliceKey, p3), heldAlice, heldBob, heldRecovery)
	replace["admins"] = []any{bob}
	b.ok("a member who is no admin replaces their own key", "policy-accept", replace)
	pending := with(replace, obj{"entries": []any{heldAlice, heldRecovery}, "removed": []any{bobKey["holder_key_id"]}, "admins": []any{alice}})
	b.ok("own key replaced while another key waits for its removal", "policy-accept", pending)
	b.not("key replacement signed by a removed key", "own key replaced while another key waits for its removal", "refused", set("removed", []any{aliceKey["holder_key_id"]}))
	b.not("policy signed by a removed recovery key", "policy version 2 signed by the recovery key", "refused", set("removed", []any{recovery["holder_key_id"]}))
	const adds = "policy version 2 adds Bob, signed by Alice"
	bad := func(name string, signer obj, version int, previous any, roster ...[]any) {
		b.not(name, adds, "refused", set("next", personSign(signer, policy(version, previous, signer, roster...))))
	}
	a, bo := entry(aliceKey, 1, alice, 1, 0), entry(bobKey, 1, bob, 1, 1)
	bad("policy signed by a key that only the new version lists", bobKey, 2, h1, a, bo, recoveryEntry)
	bad("policy that skips a version", aliceKey, 3, h1, a, bo, recoveryEntry)
	bad("policy with the hash of another predecessor", aliceKey, 2, h2, a, bo, recoveryEntry)
	bad("newcomer without a compared fingerprint", aliceKey, 2, h1, a, entry(bobKey, 1, bob, 1, 0), recoveryEntry)
	bad("two members with one principal", aliceKey, 2, h1, a, entry(bobKey, 1, alice, 1, 1), recoveryEntry)
	bad("a kept key moved to another principal", aliceKey, 2, h1, entry(aliceKey, 1, bob, 1, 0), recoveryEntry)
	bad("newcomer registered to someone else", aliceKey, 2, h1, a, entry(bobKey, 1, carol, 1, 1), recoveryEntry)
	b.not("policy signed by an admin whose role was withdrawn", adds, "refused", set("admins", []any{bob}))
	b.not("policy signed by a removed key", adds, "refused", set("removed", []any{aliceKey["holder_key_id"]}))
	b.not("policy signed by a key that is not in the key holder list", adds, "refused", set("entries", []any{heldRecovery}))
	b.not("policy signed by a key that the key holder list gives to someone else", adds, "refused", set("entries", []any{[]any{aliceKey["holder_key_id"], 1, bob}, heldRecovery}))
	b.not("policy that lists a removed key", adds, "refused", set("removed", []any{bobKey["holder_key_id"]}))
	b.not("policy with an unregistered key", adds, "refused", set("registered", []any{registered[0]}))
	b.not("policy with a changed Ed25519 signature", adds, "refused", flip("next", len(unhexed(p2))+300))
	b.not("policy with a changed ML-DSA signature", adds, "refused", flip("next", -1))
	b.not("policy of another org", adds, "refused", set("org_id", otherOrg))
	b.not("first policy signed by the creator instead of a recovery key", "policy version 1", "refused",
		set("next", personSign(aliceKey, policy(1, nil, aliceKey, a, recoveryEntry))))
	b.not("first policy with two members", "policy version 1", "refused",
		set("next", personSign(recovery, policy(1, nil, recovery, a, entry(bobKey, 1, bob, 1, 0), recoveryEntry))))
	b.not("key replacement that also adds someone", "a member who is no admin replaces their own key", "refused",
		set("next", personSign(aliceKey, policy(3, h2, aliceKey, entry(aliceNew, 1, alice, 1, 0), entry(bobKey, 1, bob, 1, 1), entry(carolKey, 1, carol, 0, 1), recoveryEntry))))
	noSign := policy(2, h1, aliceKey, a, entry(bobKey, 1, bob, 0, 1), recoveryEntry)
	gain := policyIn(noSign, personSign(bobKey, policy(3, hx(sum(unhexed(noSign))), bobKey, a, entry(aliceNew, 1, bob, 1, 0), recoveryEntry)))
	b.notInput("key replacement that takes someone else's key and gains the right to sign", "policy-accept", "refused", gain)

	// Sets, environment record, security rows, checkpoints.
	leaf := func(name string, value obj) string { return encode(name, value) }
	digest := func(name, setName string, leaves ...string) string {
		raw := make([][]byte, len(leaves))
		for i, l := range leaves {
			raw[i] = unhexed(l)
		}
		slices.SortFunc(raw, bytes.Compare)
		sorted := make([]string, len(raw))
		for i, l := range raw {
			sorted[i] = hx(l)
		}
		return b.hex(name, "set-digest", obj{"set": setName, "leaves": sorted})
	}
	holderLeaf := leaf("holder", obj{"holder_id": alice, "slot_type": 1, "holder_key_id": aliceKey["holder_key_id"]})
	slotLeaf := leaf("slot", obj{"slot_id": "slt_1", "slot_type": 1, "holder_id": alice, "holder_key_id": aliceKey["holder_key_id"], "env_key_version": 1, "sealed_hash": hx(sum(unhexed(memberSlot)))})
	var valueLeaves []string
	for i := range 5 {
		valueLeaves = append(valueLeaves, hx(encodeRecord("value-row", normalise(obj{"row_id": fmt.Sprintf("val_%d", i), "key_id": fmt.Sprintf("key_%d", i), "sealed_hash": testHex(fmt.Sprint("row ", i))}).(obj))))
	}
	valueLeaf := leaf("value-row", obj{"row_id": rowID, "key_id": valueKey, "sealed_hash": hx(sum(unhexed(storedValue)))})
	digest("set of five values", "values", valueLeaves...)
	b.not("set with two leaves in the wrong order", "set of five values", "refused", set("leaves.0", valueLeaves[1]), set("leaves.1", valueLeaves[0]))
	b.not("set with one leaf twice", "set of five values", "refused", set("leaves.1", valueLeaves[0]))
	b.notInput("set with two rows of one id", "set-digest", "refused", obj{"set": "values", "leaves": func() []string {
		one := encodeRecord("value-row", normalise(obj{"row_id": "val_0", "key_id": "key_0", "sealed_hash": strings.Repeat("00", 32)}).(obj))
		two := encodeRecord("value-row", normalise(obj{"row_id": "val_0", "key_id": "key_0", "sealed_hash": strings.Repeat("11", 32)}).(obj))
		return []string{hx(one), hx(two)}
	}()})
	entryLeaf := leaf("snapshot-entry", obj{"row_id": "sne_1", "key_id": valueKey, "key_name": "DATABASE_URL", "classification": "secret", "value_entry_id": rowID, "sealed_hash": testHex("snapshot entry")})
	snapshotLeaf := leaf("snapshot", obj{"snapshot_id": "snp_1", "revision": 7, "schema_revision": 3, "payload_present": 1, "parameter_contract_hash": testHex("contract"), "entries": digest("set of snapshot entries", "snapshot-entries", entryLeaf)})
	pendingLeaf := leaf("pending-row", obj{"row_id": "pch_1", "key_id": valueKey, "owner_id": alice, "operation": "unset", "staged_from_revision": 7, "staged_from_entry": rowID, "source": "cli", "secret": 1, "material_secret": 0, "sealed_hash": nil})
	personalLeaf := leaf("personal-row", obj{"row_id": "psv_1", "key_id": valueKey, "owner_principal_id": alice, "sealed_hash": hx(sum(unhexed(storedPersonal)))})
	materialLeaf := leaf("key-material", obj{"row_id": "dgk_1", "material_kind": "digest-key", "sealed_hash": testHex("digest key")})
	envRecord := encode("environment-record", obj{"org_id": org, "project_id": project, "env_id": env, "record_version": 12, "env_key_id": envKeyID,
		"key_versions": []any{[]any{1, 1, commitment}}, "holders": digest("set of holders", "holders", holderLeaf), "slots": digest("set of slots", "slots", slotLeaf),
		"current_snapshot_id": "snp_1", "snapshots": digest("set of snapshots", "snapshots", snapshotLeaf), "rotation_due": 0, "values": digest("set of one value", "values", valueLeaf),
		"pending": digest("set of pending rows", "pending", pendingLeaf), "personal": digest("set of personal rows", "personal", personalLeaf), "key_material": digest("set of key material", "key-material", materialLeaf)})
	environments := digest("set of environments", "environments", leaf("environment-entry", obj{"env_id": env, "record_hash": hx(sum(unhexed(envRecord)))}))
	digest("empty set", "pending")
	// destroyAt is 7 days after a start-shred, and 15 minutes after step 2 of a
	// contract end (section 11.2).
	destroyAt := func(state string, end []any) string {
		switch {
		case !strings.HasPrefix(state, "shred"):
			return ""
		case end[3] == hx([]byte("contract")):
			return hx(u64(start + 15*60))
		}
		return hx(u64(start + 7*86400))
	}
	orgState := func(version uint64, state string, end ...any) string {
		if end == nil {
			end = []any{"", "", "", ""}
		}
		return hx(encodeRecord("security-row", normalise(obj{"org_id": org, "row_kind": "org-state", "row_id": org, "row_version": version,
			"fields": append([]any{hx([]byte("active")), "", hx([]byte(state)), hx(u64(start)), destroyAt(state, end), hx(u32(0))}, end...)}).(obj)))
	}
	openState := orgState(1, "open")
	macIn := with(orgIn, obj{"purpose": "row-mac"})
	row := b.hex("org state row, authenticated", "mac", with(macIn, obj{"payload": openState}))
	b.ok("org state row after step 1 of the end-of-contract path", "record-parse", obj{"record": "security-row", "bytes": orgState(2, "cut-off", hx([]byte("customer-ended")), hx(u64(0)), hx(u64(42)), "")})
	b.ok("org state row, checked", "mac-verify", with(macIn, obj{"record": row}))
	b.not("row MAC checked as a checkpoint MAC", "org state row, checked", "refused", set("purpose", "checkpoint-mac"))
	b.not("row MAC of another org", "org state row, checked", "refused", set("org_id", otherOrg))
	b.not("row with a changed tag", "org state row, checked", "refused", flip("record", -1))
	b.not("row with a changed field", "org state row, checked", "refused", flip("record", 100))
	b.not("row with a byte after its end", "org state row, checked", "refused", appended("record", "00"))
	security := digest("set of security rows", "security", leaf("security-entry", obj{"row_id": org, "row_kind": "org-state", "row_hash": hx(sum(unhexed(openState)))}))
	holders := encode("key-holder-list", obj{"org_id": org, "list_version": 2, "entries": []any{[]any{aliceKey["holder_key_id"], 1, alice}, []any{recoveryID, 2, nil}}, "removed": []any{bobKey["holder_key_id"]}})
	checkpointValue := obj{"instance_id": instance, "org_id": org, "restore_epoch": 0, "restore_epoch_hash": nil, "sequence": 41, "org_key_id": orgKeyID, "org_key_version": 1, "policy_version": 2, "policy_hash": h2,
		"key_holder_list_hash": hx(sum(unhexed(holders))), "security_set": security, "environment_set": environments, "key_state": "open", "base_sequence": 0, "base_checkpoint_hash": nil, "previous_checkpoint_hash": nil, "written_at": start}
	base := encode("org-checkpoint", checkpointValue)
	baseHash := hx(sum(unhexed(base)))
	cpMac := normalise(with(orgIn, obj{"purpose": "checkpoint-mac"})).(obj)
	acceptIn := with(orgIn, obj{"instance_id": instance, "restore_epoch": 0, "restore_epoch_hash": nil, "node_store": []any{store.pub}, "base": nil, "previous": nil, "last_open_floor": nil, "floor": []any{0, 40, testHex("older")}})
	b.ok("checkpoint above the floor", "checkpoint-accept", with(acceptIn, obj{"record": hx(macRecord(cpMac, unhexed(base)))}))
	const above = "checkpoint above the floor"
	b.ok("checkpoint equal to the floor", "checkpoint-accept", with(acceptIn, obj{"record": hx(macRecord(cpMac, unhexed(base))), "floor": []any{0, 41, baseHash}}))
	b.not("checkpoint below the floor", above, "refused", set("floor", []any{0, 42, testHex("newer")}))
	b.not("two checkpoints with one sequence", above, "refused", set("floor", []any{0, 41, testHex("other")}))
	b.not("checkpoint from an older restore epoch", above, "refused", set("restore_epoch", 1), set("restore_epoch_hash", testHex("statement")))
	b.not("checkpoint of another org", above, "refused", set("org_id", otherOrg))
	b.not("checkpoint of another instance", above, "refused", set("instance_id", "ins_other"))
	b.not("checkpoint with keys open that carries a store signature", above, "refused", set("record", hx(signRecord(unhexed(base), sealedSigner{store.id, unhexed(store.signer["ed25519_seed"]), unhexed(store.signer["mldsa65_seed"])}))))
	cutValue := with(checkpointValue, obj{"sequence": 42, "key_state": "cut-off", "base_sequence": 41, "base_checkpoint_hash": baseHash, "previous_checkpoint_hash": baseHash, "security_set": testHex("security set while cut off"), "written_at": start + 60})
	storeSign := func(v obj) string {
		return hx(signRecord(encodeRecord("org-checkpoint", normalise(v).(obj)), sealedSigner{store.id, unhexed(store.signer["ed25519_seed"]), unhexed(store.signer["mldsa65_seed"])}))
	}
	b.ok("cut-off checkpoint", "checkpoint-accept", with(acceptIn, obj{"record": storeSign(cutValue), "base": base, "previous": base, "last_open_floor": []any{0, 41, baseHash}, "floor": []any{0, 41, baseHash}}))
	const cutOff = "cut-off checkpoint"
	b.not("cut-off checkpoint with a MAC", cutOff, "refused", set("record", hx(macRecord(cpMac, encodeRecord("org-checkpoint", normalise(cutValue).(obj))))))
	b.not("cut-off checkpoint that changes the policy", cutOff, "refused", set("record", storeSign(with(cutValue, obj{"policy_hash": testHex("other policy")}))))
	b.not("cut-off checkpoint that changes an environment", cutOff, "refused", set("record", storeSign(with(cutValue, obj{"environment_set": testHex("other environments")}))))
	b.not("cut-off checkpoint on an old base", cutOff, "refused", set("last_open_floor", []any{0, 42, testHex("newer")}))
	b.not("cut-off checkpoint that does not name the one before it", cutOff, "refused", set("record", storeSign(with(cutValue, obj{"previous_checkpoint_hash": testHex("another")}))))
	b.not("cut-off checkpoint that skips a sequence", cutOff, "refused", set("record", storeSign(with(cutValue, obj{"sequence": 43}))))
	b.not("cut-off checkpoint with an unknown key state", cutOff, "refused", set("record", storeSign(with(cutValue, obj{"key_state": "paused"}))))

	// A cut-off as a chain of checkpoints (sections 11.1 and 11.2).
	secRow := func(kind, id string, fields ...any) string {
		return hx(encodeRecord("security-row", normalise(obj{"org_id": org, "row_kind": kind, "row_id": id, "row_version": 1, "fields": fields}).(obj)))
	}
	word := func(s string) string { return hx([]byte(s)) }
	adminRow := func(who string) string {
		return secRow("admin-role", "role_"+who, word(who), word("admin"), word(alice), hx(u64(start)))
	}
	grant := secRow("support-grant", "sup_1", word("usr_support"), hx(rawList([]byte("metadata"))), hx(u64(start)), hx(u64(start+86400)))
	approval := secRow("support-approval", "sap_1", word("sup_1"), word(alice), testHex("statement"), hx(u64(start)))
	heldBy := func(version int, removed []any, held ...any) string {
		return hx(encodeRecord("key-holder-list", normalise(obj{"org_id": org, "list_version": version, "entries": held, "removed": removed}).(obj)))
	}
	allHeld := heldBy(2, []any{}, heldAlice, heldBob, heldRecovery)
	bobGone := heldBy(3, []any{bobKey["holder_key_id"]}, heldAlice, heldRecovery)
	type change struct {
		state, holders string
		rows           []any
		more           obj
	}
	hashes := func(steps []any) (out []string) {
		for i, s := range steps {
			raw := unhexed(s.(obj)["checkpoint"])
			if i > 0 {
				raw = splitRec("signed", 2, raw)[0]
			}
			out = append(out, hx(sum(raw)))
		}
		return out
	}
	extend := func(steps []any, changes ...change) []any {
		steps = slices.Clone(steps)
		for _, c := range changes {
			var leaves [][]byte
			for _, r := range c.rows {
				row := parseRecord("security-row", unhexed(r))
				leaves = append(leaves, encodeRecord("security-entry", obj{"row_id": row["row_id"], "row_kind": row["row_kind"], "row_hash": hx(sum(unhexed(r)))}))
			}
			slices.SortFunc(leaves, bytes.Compare)
			value := with(checkpointValue, obj{"sequence": 41 + len(steps), "key_state": c.state, "security_set": hx(setDigest("security", leaves)), "key_holder_list_hash": hx(sum(unhexed(c.holders))), "written_at": start + 60*len(steps)})
			if len(steps) == 0 {
				steps = append(steps, obj{"checkpoint": hx(encodeRecord("org-checkpoint", normalise(value).(obj))), "holders": c.holders, "rows": c.rows})
				continue
			}
			h := hashes(steps)
			value = with(value, obj{"base_sequence": 41, "base_checkpoint_hash": h[0], "previous_checkpoint_hash": h[len(h)-1]})
			steps = append(steps, obj{"checkpoint": storeSign(with(value, c.more)), "holders": c.holders, "rows": c.rows})
		}
		return steps
	}
	isCut := orgState(2, "cut-off")
	whole := extend(nil,
		change{"open", allHeld, []any{openState, adminRow(alice), adminRow(bob), grant, approval}, nil},
		change{"cut-off", allHeld, []any{isCut, adminRow(alice), adminRow(bob)}, nil},
		change{"cut-off", bobGone, []any{isCut, adminRow(alice)}, nil},
		change{"shred-pending", bobGone, []any{orgState(3, "shred-pending", "", "", "", word("org")), adminRow(alice)}, nil})
	wholeHash := hashes(whole)
	entries := func(h []string, at ...int) []any {
		out := []any{[]any{0, 40, testHex("older")}}
		for _, i := range at {
			out = append(out, []any{0, 41 + i, h[i]})
		}
		return out
	}
	const walk = "cut-off walked step by step, one entry covering two checkpoints"
	b.ok(walk, "cut-off-walk", obj{"node_store": []any{store.pub}, "steps": whole, "store_entries": entries(wholeHash, 0, 1, 3)})
	badWalk := func(name string, from int, changes ...change) {
		steps := extend(whole[:from], changes...)
		b.not(name, walk, "refused", set("steps", steps), set("store_entries", entries(hashes(steps), 0, len(steps)-1)))
	}
	badWalk("cut-off chain that brings back a removed key", 3, change{"cut-off", allHeld, []any{isCut, adminRow(alice)}, nil})
	badWalk("cut-off chain that brings back a removed key under a new list version", 3, change{"cut-off", heldBy(4, []any{}, heldAlice, heldBob, heldRecovery), []any{isCut, adminRow(alice)}, nil})
	badWalk("cut-off chain that brings back a deleted admin role", 3, change{"cut-off", bobGone, []any{isCut, adminRow(alice), adminRow(bob)}, nil})
	badWalk("cut-off chain that keeps a support grant", 1, change{"cut-off", allHeld, []any{isCut, adminRow(alice), adminRow(bob), grant, approval}, nil})
	badWalk("cut-off chain that brings back a support grant", 2, change{"cut-off", allHeld, []any{isCut, adminRow(alice), adminRow(bob), grant}, nil})
	badWalk("cut-off chain that removes the last admin role", 3, change{"cut-off", bobGone, []any{isCut}, nil})
	badWalk("cut-off chain that skips a sequence", 2, change{"cut-off", bobGone, []any{isCut, adminRow(alice)}, obj{"sequence": 44}})
	badWalk("cut-off chain that names another checkpoint as the one before", 2, change{"cut-off", bobGone, []any{isCut, adminRow(alice)}, obj{"previous_checkpoint_hash": testHex("another")}})
	rewritten := extend(whole[:2], change{"cut-off", allHeld, []any{isCut, adminRow(alice), adminRow(bob)}, nil}, change{"cut-off", allHeld, []any{isCut, adminRow(alice), adminRow(bob)}, nil})
	b.ok("cut-off chain without a removal", "cut-off-walk", obj{"node_store": []any{store.pub}, "steps": rewritten, "store_entries": entries(hashes(rewritten), 0, 3)})
	b.not("cut-off chain written again after the store had the removal", "cut-off chain without a removal", "refused", set("store_entries", append(entries(hashes(rewritten), 0, 3), []any{0, 43, wholeHash[2]})))
	b.ok("cut-off chain whose newest checkpoint the store does not have yet", "cut-off-walk", obj{"node_store": []any{store.pub}, "steps": whole, "store_entries": entries(wholeHash, 0, 1, 2)})
	b.not("cut-off chain that is shorter than the store", walk, "refused", set("steps", whole[:3]))

	// The end-of-contract path: step 1 at sequence 42, a suspension, then step 2.
	stateRow := func(version uint64, access, state, evidence string, end ...any) string {
		return hx(encodeRecord("security-row", normalise(obj{"org_id": org, "row_kind": "org-state", "row_id": org, "row_version": version,
			"fields": append([]any{word(access), "", word(state), hx(u64(start)), destroyAt(state, end), hx(rawList(unhexed(testHex(evidence))))}, end...)}).(obj)))
	}
	secRowOf := func(version uint64, fields ...any) string {
		return hx(encodeRecord("security-row", normalise(obj{"org_id": org, "row_kind": "org-state", "row_id": org, "row_version": version, "fields": fields}).(obj)))
	}
	ended := func(sequence uint64, by string) []any {
		return []any{word("customer-ended"), hx(u64(0)), hx(u64(sequence)), word(by)}
	}
	one := func(state, row string) change { return change{state, allHeld, []any{row, adminRow(alice)}, nil} }
	stepOne := one("cut-off", stateRow(2, "active", "cut-off", "step 1", ended(42, "")...))
	contract := extend(nil, one("open", openState), stepOne,
		one("cut-off", stateRow(3, "suspended", "cut-off", "step 1", ended(42, "")...)),
		one("shred-pending", stateRow(4, "suspended", "shred-pending", "step 2", ended(42, "contract")...)),
		one("shredded", stateRow(5, "suspended", "shredded", "step 2", ended(42, "contract")...)))
	const path = "end-of-contract path walked step by step"
	b.ok(path, "cut-off-walk", obj{"node_store": []any{store.pub}, "steps": contract, "store_entries": entries(hashes(contract), 0, 4)})
	badPath := func(name string, steps []any, changes ...change) {
		steps = extend(steps, changes...)
		b.not(name, path, "refused", set("steps", steps), set("store_entries", entries(hashes(steps), 0, len(steps)-1)))
	}
	badPath("step 1 that names an earlier checkpoint", contract[:1], one("cut-off", stateRow(2, "active", "cut-off", "step 1", ended(41, "")...)))
	badPath("end-of-contract path that is moved to an earlier checkpoint", contract[:2], one("cut-off", stateRow(3, "active", "cut-off", "step 1", ended(41, "")...)))
	badPath("end-of-contract path that changes its cause", contract[:2], one("cut-off", stateRow(3, "active", "cut-off", "step 1", word("non-payment"), hx(u64(0)), hx(u64(42)), "")))
	badPath("suspension that changes the evidence", contract[:2], one("cut-off", stateRow(3, "suspended", "cut-off", "other", ended(42, "")...)))
	badPath("step 2 without a step 1", contract[:1], one("cut-off", isCut), one("shred-pending", stateRow(3, "active", "shred-pending", "step 2", "", "", "", word("contract"))))
	badPath("steps 1 and 2 in one checkpoint", contract[:1], one("shred-pending", stateRow(2, "active", "shred-pending", "step 2", ended(42, "contract")...)))
	badPath("contract shred that goes on after a release", contract[:4], one("shred-pending", stateRow(5, "suspended", "shred-pending", "step 2", "", "", "", word("contract"))))
	badPath("contract shred cancelled without a release", contract[:4], one("cut-off", stateRow(5, "suspended", "cut-off", "step 2", ended(42, "")...)))
	badPath("shred without a time of destruction", contract[:3], one("shred-pending", secRowOf(4, word("suspended"), "", word("shred-pending"), hx(u64(start)), "", hx(rawList(testBytes("step 2"))), word("customer-ended"), hx(u64(0)), hx(u64(42)), word("contract"))))
	badPath("evidence that changes on its own", contract[:2], one("cut-off", stateRow(3, "active", "cut-off", "other", ended(42, "")...)))
	badPath("shred that changes who started it", contract[:4], one("shred-pending", stateRow(5, "suspended", "shred-pending", "step 2", ended(42, "org")...)))
	badPath("shred with an unknown starter", contract[:2], one("shred-pending", stateRow(3, "active", "shred-pending", "step 2", ended(42, "hoster")...)))
	orgShred := one("shred-pending", stateRow(2, "active", "shred-pending", "shred", "", "", "", word("org")))
	badPath("step 1 while a shred is pending", contract[:1], orgShred, one("shred-pending", stateRow(3, "active", "shred-pending", "shred", ended(43, "org")...)))

	floorEntry := encode("floor-entry", obj{"instance_id": instance, "org_id": org, "restore_epoch": 0, "sequence": 41, "checkpoint_hash": baseHash, "key_state_open": 1, "written_at": start + 5})
	signedBy("floor entry", floorEntry, store)
	signedBy("pending request", encode("pending-request", obj{"instance_id": instance, "org_id": org, "checkpoint_hash": baseHash, "change": "remove-key-holder", "subject": bobKey["holder_key_id"], "statements": []any{}, "cause": nil, "requested_by": alice, "received_at": start + 7}), store)
	encode("genesis-entry", obj{"instance_id": instance, "org_id": org, "restore_epoch": 0, "policy_hash": h1, "recovery_key_id": recoveryID, "written_at": start})
	restore := encode("restore-epoch", obj{"instance_id": instance, "new_epoch": 1, "previous_statement_hash": nil, "backup_reference": "backup-2027-01-15", "restored_to": start, "orgs": []any{[]any{org, 0, 41, baseHash}}, "lost_orgs": []any{otherOrg}, "issued_at": start + 900})
	restored := signedBy("restore epoch", restore, owner, co)
	encode("store-carry-over", obj{"instance_id": instance, "old_store": "s3://old", "new_store": "s3://new", "restore_epoch": 1, "orgs": []any{[]any{org, 1, 50, testHex("cp"), testHex("genesis")}}, "issued_at": start})
	const both = "restore epoch, verified"
	b.not("restore epoch checked against the owner alone", both, "refused", set("required", []any{owner.pub}))
	b.not("restore epoch checked against another second signer", both, "refused", set("required", []any{owner.pub, store.pub}))
	alone := func(k hikyoKey) string {
		return hx(signRecord(unhexed(restore), sealedSigner{k.id, unhexed(k.signer["ed25519_seed"]), unhexed(k.signer["mldsa65_seed"])}))
	}
	b.not("restore epoch signed by one person", both, "refused", set("signed", alone(owner)))
	b.not("two single signatures joined into one record", both, "refused", set("signed", func() string {
		one, two := splitRec("signed", 2, unhexed(alone(owner))), splitRec("signed", 2, unhexed(alone(co)))
		return hx(rec("signed", unhexed(restore), sortedList(splitLP(one[1][4:])[0], splitLP(two[1][4:])[0])))
	}()))
	b.not("one signer twice", both, "refused", set("signed", func() string {
		e := splitLP(splitRec("signed", 2, unhexed(restored))[1][4:])[0]
		return hx(rec("signed", unhexed(restore), rawList(e, e)))
	}()))
	const floorOK = "floor entry, verified"
	resign := func(change func(e [][]byte)) string {
		e := splitLP(splitLP(splitRec("signed", 2, unhexed(b.find("floor entry, signed").Out))[1][4:])[0])
		change(e)
		return hx(rec("signed", unhexed(floorEntry), rawList(lp(e...))))
	}
	b.not("signature without its ML-DSA half", floorOK, "refused", set("signed", resign(func(e [][]byte) { e[3] = nil })))
	b.not("signature without its Ed25519 half", floorOK, "refused", set("signed", resign(func(e [][]byte) { e[2] = nil })))
	b.not("signature under a weaker suite name", floorOK, "refused", set("signed", resign(func(e [][]byte) { e[1] = []byte("ed25519") })))
	b.not("ML-DSA half made without the context", floorOK, "refused", set("signed", resign(func(e [][]byte) {
		sk := must1(mldsa.NewPrivateKey(mldsa.MLDSA65(), testBytes("ml node-store")))
		e[3] = must1(sk.SignDeterministic(signatureInput([]string{store.id}, unhexed(floorEntry)), nil))
	})))
	b.not("signature over the payload without the signer list", floorOK, "refused", set("signed", resign(func(e [][]byte) {
		e[2] = ed25519.Sign(ed25519.NewKeyFromSeed(testBytes("ed node-store")), unhexed(floorEntry))
	})))

	// Statements by the org's people.
	statement := func(k obj, more obj) string {
		return personSign(k, hx(encodeRecord("org-action", normalise(with(obj{"org_id": org, "action": "undo-cut-off", "subject": nil, "restore_epoch": 0, "state_version": 2, "subject_hash": testHex("state"),
			"issued_at": start, "expires_at": start + 86400, "signer_key_id": k["holder_key_id"]}, more)).(obj))))
	}
	undo := obj{"org_id": org, "action": "undo-cut-off", "subject": nil, "restore_epoch": 0, "state_version": 2, "subject_hash": testHex("state"), "key_state": "cut-off", "now": start + 3600, "policy": p2,
		"holder_keys": records, "entries": []any{heldAlice, heldBob, heldRecovery}, "removed": []any{}, "admins": []any{alice, bob}, "statements": []any{statement(aliceKey, nil), statement(bobKey, nil)}}
	b.ok("undo by two admins", "statements-accept", undo)
	b.ok("undo by an admin and a recovery key", "statements-accept", with(undo, obj{"statements": []any{statement(aliceKey, nil), statement(recovery, nil)}}))
	b.ok("cut-off by one admin", "statements-accept", with(undo, obj{"action": "cut-off", "statements": []any{statement(aliceKey, obj{"action": "cut-off"})}}))
	const cutBy = "cut-off by one admin"
	p2New := policy(2, h1, aliceKey, a, entry(bobKey, 1, bob, 0, 1), recoveryEntry)
	b.ok("cut-off by an admin whose key may not sign the policy", "statements-accept", with(b.find(cutBy).In, obj{"policy": p2New, "statements": []any{statement(bobKey, obj{"action": "cut-off"})}}))
	approve := obj{"action": "approve-support", "subject": "sup_1"}
	b.ok("support approved by one admin", "statements-accept", with(undo, with(approve, obj{"key_state": "open", "statements": []any{statement(aliceKey, approve)}})))
	b.not("support approved while keys are off", "support approved by one admin", "refused", set("key_state", "cut-off"))
	b.not("cut-off by a member who is no admin", cutBy, "refused", set("admins", []any{bob}))
	b.not("undo with an admin whose key may not sign the policy", "undo by two admins", "refused", set("policy", p2New))
	const undone = "undo by two admins"
	b.not("undo by one admin", undone, "refused", set("statements", []any{statement(aliceKey, nil)}))
	b.not("undo by one admin twice", undone, "refused", set("statements", []any{statement(aliceKey, nil), statement(aliceKey, obj{"issued_at": start + 1})}))
	b.not("undo by a recovery key alone", undone, "refused", set("statements", []any{statement(recovery, nil), statement(recovery, obj{"issued_at": start + 1})}))
	b.not("undo of an earlier cut-off", undone, "refused", set("state_version", 4))
	b.not("undo of another state", undone, "refused", set("subject_hash", testHex("other state")))
	b.not("undo after it expired", undone, "refused", set("now", start+86401))
	b.not("undo with a statement for something else", undone, "refused", set("statements.1", statement(bobKey, obj{"action": "cancel-shred"})))
	b.not("undo by someone who is no longer an admin", undone, "refused", set("admins", []any{alice}))
	b.not("undo by a removed key", undone, "refused", set("removed", []any{bobKey["holder_key_id"]}))
	b.not("undo by a key that is not in the key holder list", undone, "refused", set("entries", []any{heldAlice, heldRecovery}))
	b.not("undo by a key with another role in the key holder list", undone, "refused", set("entries", []any{heldAlice, []any{bobKey["holder_key_id"], 2, nil}, heldRecovery}))
	b.not("undo with a removed recovery key", "undo by an admin and a recovery key", "refused", set("removed", []any{recovery["holder_key_id"]}))
	b.not("undo with a statement that lasts too long", undone, "refused", set("statements.1", statement(bobKey, obj{"expires_at": start + 8*86400})))
	encode("shred-confirmation", obj{"instance_id": instance, "org_id": org, "step": 2, "cause": "customer-ended", "restore_epoch": 0, "state_version": 5, "state_hash": testHex("state"), "issued_at": start, "expires_at": start + 86400})

	// Instance identity.
	instanceRecord := encode("instance-record", obj{"instance_origin": origin, "key_origin": "https://keys.eu.hikyo.example", "region": "eu", "signing_key_id": inst.id, "ed25519_public_key": inst.pub["ed25519_public_key"],
		"mldsa65_public_key": inst.pub["mldsa65_public_key"], "sequence": 1, "approver_list_sequence": 1, "issued_at": start, "expires_at": start + 90*86400})
	signedBy("instance record", instanceRecord, owner, co)
	encode("approver-list", obj{"sequence": 1, "previous_hash": nil, "approvers": []any{[]any{"owner", owner.id, owner.pub["ed25519_public_key"], owner.pub["mldsa65_public_key"]}, []any{"co-approver", co.id, co.pub["ed25519_public_key"], co.pub["mldsa65_public_key"]}},
		"log_key": testHex("log key"), "issued_at": start})

	// Replacing approvers: the co-approver signs the list that adds a reserve, and the reserve signs their replacement.
	reserve, newCo := hikyo("reserve"), hikyo("co-approver", "new")
	approvers := func(sequence int, previous any, logKey any, keys ...[]any) string {
		items := []any{}
		for _, k := range keys {
			items = append(items, k)
		}
		return hx(encodeRecord("approver-list", normalise(obj{"sequence": sequence, "previous_hash": previous, "approvers": items, "log_key": logKey, "issued_at": start + sequence}).(obj)))
	}
	onList := func(purpose string, k hikyoKey) []any {
		return []any{purpose, k.id, k.pub["ed25519_public_key"], k.pub["mldsa65_public_key"]}
	}
	hashOf := func(record string) string { return hx(sum(unhexed(record))) }
	hikyoSign := func(payload string, keys ...hikyoKey) string {
		var signers []sealedSigner
		for _, k := range keys {
			signers = append(signers, sealedSigner{k.id, unhexed(k.signer["ed25519_seed"]), unhexed(k.signer["mldsa65_seed"])})
		}
		return hx(signRecord(unhexed(payload), signers...))
	}
	logKey, ownerItem, coItem, reserveItem, newItem := testHex("log key"), onList("owner", owner), onList("co-approver", co), onList("reserve", reserve), onList("co-approver", newCo)
	list1 := approvers(1, nil, logKey, ownerItem, coItem)
	list2 := approvers(2, hashOf(list1), logKey, ownerItem, coItem, reserveItem)
	list3 := approvers(3, hashOf(list2), logKey, ownerItem, reserveItem, newItem)
	shortML := owner.pub["mldsa65_public_key"].(string)[:2*1951]
	shortOwner := []any{"owner", signingKeyID("owner", unhexed(owner.pub["ed25519_public_key"]), unhexed(shortML)), owner.pub["ed25519_public_key"], shortML}
	step2, step3 := hikyoSign(list2, co), hikyoSign(list3, reserve)
	b.ok("approver list, no newer one", "approver-walk", obj{"known": list1, "steps": []any{}})
	added := "approver list, a reserve added"
	b.ok(added, "approver-walk", obj{"known": list1, "steps": []any{step2}})
	replaced := "approver lists, a reserve and then a replacement"
	b.ok(replaced, "approver-walk", obj{"known": list1, "steps": []any{step2, step3}})
	b.ok("approver lists, from a stored list", "approver-walk", obj{"known": list2, "steps": []any{step3}})
	for _, c := range [][2]string{
		{"signed by the owner", hikyoSign(list2, owner)},
		{"signed by the reserve that it adds", hikyoSign(list2, reserve)},
		{"signed by the owner and the co-approver", hikyoSign(list2, owner, co)},
		{"with a signature for another list", hx(rec("signed", unhexed(list2), splitRec("signed", 2, unhexed(hikyoSign(list1, co)))[1]))},
		{"that skips a sequence", hikyoSign(approvers(3, hashOf(list1), logKey, ownerItem, coItem, reserveItem), co)},
		{"with another previous hash", hikyoSign(approvers(2, testHex("other list"), logKey, ownerItem, coItem, reserveItem), co)},
		{"with a key under another purpose", hikyoSign(approvers(2, hashOf(list1), logKey, ownerItem, coItem, onList("owner", reserve)), co)},
		{"without a co-approver", hikyoSign(approvers(2, hashOf(list1), logKey, ownerItem), co)},
		{"with an owner key one byte short", hikyoSign(approvers(2, hashOf(list1), logKey, shortOwner, coItem, reserveItem), co)},
		{"without an owner", hikyoSign(approvers(2, hashOf(list1), logKey, coItem, reserveItem), co)},
		{"with three co-approvers", hikyoSign(approvers(2, hashOf(list1), logKey, ownerItem, coItem, newItem, onList("co-approver", hikyo("co-approver", "third"))), co)},
		{"with two reserves", hikyoSign(approvers(2, hashOf(list1), logKey, ownerItem, coItem, reserveItem, onList("reserve", hikyo("reserve", "second"))), co)},
		{"with an approver's key as log key", hikyoSign(approvers(2, hashOf(list1), co.pub["ed25519_public_key"], ownerItem, coItem, reserveItem), co)},
	} {
		b.not("approver list "+c[0], added, "refused", set("steps.0", c[1]))
	}
	b.not("approver list signed by the co-approver that the list before it removed", "approver lists, from a stored list", "refused",
		set("known", list3), set("steps.0", hikyoSign(approvers(4, hashOf(list3), logKey, ownerItem, coItem, newItem), co)))
	b.not("approver lists with the first step missing", replaced, "refused", set("steps", []any{step3}))
	epochPublic := hx(hpkePublic(unhexed(epochSeed)))
	signedBy("epoch key", encode("epoch-key", obj{"instance_origin": origin, "epoch": epoch, "kem_suite": kemSuite, "kem_public_key": epochPublic, "epoch_key_id": epochKeyID, "use_from": epoch * 3600, "use_until": (epoch + 1) * 3600, "accept_until": (epoch + 2) * 3600}), inst)
	b.ok("hosted origin", "hosted-origin", obj{"origin": origin})
	b.not("hosted origin of 254 characters", "hosted origin", "refused", set("origin", "https://"+strings.Repeat("a.", 126)+"aa"))
	for _, bad := range []string{"http://eu.hikyo.example", "https://EU.hikyo.example", "https://eu.hikyo.example.", "https://eu.hikyo.example:443", "https://eu.hikyo.example/", "https://a@eu.hikyo.example", "https://xn--e-0ka.hikyo.example", "https://eu..hikyo.example"} {
		b.not("hosted origin "+bad, "hosted origin", "refused", set("origin", bad))
	}

	// Transit envelope.
	request := obj{"instance_origin": origin, "method": "POST", "path": "/api/v1/orgs/" + org + "/values/a%20b", "query": "env=prod&tag=a%2Bb", "content_type": "application/json", "body": hx([]byte(`{"a":1}`)),
		"org_id": org, "presenter_kind": "session", "presenter_id": "ses_1"}
	at := start*1000 + 500
	transit := func(name string, req obj, credentials []any) {
		header := b.hex(name+", sealed", "transit-seal", obj{"request": req, "epoch": epoch, "epoch_key_id": epochKeyID, "epoch_public_key": epochPublic, "client_nonce": testHex("client nonce " + name)[:32],
			"timestamp": at, "encapsulation_random": testRandom64("transit " + name), "credentials": credentials})
		b.ok(name+", opened", "transit-open", obj{"header": header, "request": req, "epoch": epoch, "epoch_key_id": epochKeyID, "epoch_seed": epochSeed, "now": at + 1000})
	}
	kemSeed := aliceKey["kem_seed"]
	transit("envelope with a member key", request, []any{[]any{1, kemSeed}})
	enveloped := with(request, obj{"method": "GET", "query": nil, "content_type": "", "body": "", "presenter_kind": "enveloped", "presenter_id": nil})
	transit("envelope with a service token", enveloped, []any{[]any{3, hx([]byte(must1(crypto.ArtifactFromBody("wl", unhexed(token)))))}})
	transit("envelope with a federated token", enveloped, []any{[]any{4, hx([]byte("eyJ.test.token"))}})
	const opened = "envelope with a member key, opened"
	header := b.find(opened).In["header"].(string)
	const invalid = "envelope_invalid"
	for _, e := range []struct {
		name, field string
		value       any
	}{
		{"origin", "instance_origin", "https://us.hikyo.example"}, {"method", "method", "PUT"}, {"path", "path", "/api/v1/orgs/" + org + "/values/a"}, {"query", "query", "env=dev&tag=a%2Bb"},
		{"content type", "content_type", "text/plain"}, {"body", "body", hx([]byte(`{"a":2}`))}, {"org", "org_id", otherOrg}, {"session", "presenter_id", "ses_2"}, {"presenter", "presenter_kind", "credential"},
	} {
		b.not("envelope used with another "+e.name, opened, invalid, set("request."+e.field, e.value))
	}
	b.ok("envelope at the oldest accepted time", "transit-open", with(b.find(opened).In, obj{"now": at + 25_000}))
	b.ok("envelope at the newest accepted time", "transit-open", with(b.find(opened).In, obj{"now": at - 5_000}))
	b.not("envelope that is too old", opened, "clock_skew", set("now", at+25_001))
	b.not("envelope from the future", opened, "clock_skew", set("now", at-5_001))
	late := int64((epoch+2)*3600*1000) - 1
	lateHeader := b.hex("envelope at the end of its epoch key, sealed", "transit-seal", with(b.find("envelope with a member key, sealed").In, obj{"timestamp": late, "encapsulation_random": testRandom64("late"), "client_nonce": testHex("late")[:32]}))
	b.ok("envelope at the last moment of its epoch key", "transit-open", with(b.find(opened).In, obj{"header": lateHeader, "now": late}))
	b.not("envelope after accept_until, with the epoch key still there", "envelope at the last moment of its epoch key", "epoch_unknown", set("now", late+1))
	b.not("envelope for another epoch key", opened, "epoch_unknown", set("epoch_key_id", "ek_other"))
	b.not("envelope of version 2", opened, invalid, set("header", "v2"+header[2:]))
	b.not("envelope with base64 padding", opened, invalid, set("header", header+"="))
	b.not("envelope with a line break", opened, invalid, set("header", header[:9]+"\n"+header[9:]))
	envelopeRaw := must1(base64.RawURLEncoding.DecodeString(header[3:]))
	b.not("envelope with a byte after its end", opened, invalid, set("header", "v1."+base64.RawURLEncoding.EncodeToString(append(slices.Clone(envelopeRaw), 0))))
	inside := func(req obj, payload []byte) string {
		r := normalise(req).(obj)
		nonce := testBytes("inside")[:16]
		enc, ct := hpkeSeal(unhexed(epochPublic), unhexed(testRandom64("inside")), transitInfo(origin, epoch, epochKeyID), transitAAD(r, epoch, epochKeyID, nonce, uint64(at)), payload)
		return "v1." + base64.RawURLEncoding.EncodeToString(rec("transit-envelope", []byte(kemSuite), u64(epoch), []byte(epochKeyID), nonce, u64(uint64(at)), enc, ct))
	}
	k, tok := unhexed(kemSeed), []byte("token")
	for _, e := range []struct {
		name    string
		req     obj
		payload []byte
	}{
		{"without credentials", request, rec("transit-payload", rawList())},
		{"with two keys of one type", request, rec("transit-payload", sortedList(lp([]byte{1}, k), lp([]byte{1}, unhexed(bobKey["kem_seed"]))))},
		{"with a member key and a service token", enveloped, rec("transit-payload", sortedList(lp([]byte{1}, k), lp([]byte{3}, tok)))},
		{"with a service token and a federated token", enveloped, rec("transit-payload", sortedList(lp([]byte{3}, tok), lp([]byte{4}, tok)))},
		{"with a service token beside a session", request, rec("transit-payload", rawList(lp([]byte{3}, tok)))},
		{"with an unknown credential type", request, rec("transit-payload", rawList(lp([]byte{9}, k)))},
		{"with a short member key", request, rec("transit-payload", rawList(lp([]byte{1}, k[:31])))},
	} {
		b.not("envelope "+e.name, opened, invalid, set("request", e.req), set("header", inside(e.req, e.payload)))
	}
	b.ok("strict request target", "request-target", obj{"path": "/a/b%20c/d:e@f", "query": "x=1&y=%2F&z="})
	b.ok("root path without a query", "request-target", obj{"path": "/", "query": nil})
	for _, bad := range []string{"a", "//a", "/a//b", "/a/", "/a/./b", "/a/../b", "/a%2Fb", "/a%5Cb", "/a%00", "/a%2fb", "/%41", "/a%2", "/a b", "/a%2E%2E/b", "/a\\b", "/é", "/a?b"} {
		b.not("path "+bad, "strict request target", invalid, set("path", bad))
	}
	for _, bad := range []string{"", "x", "=1", "x=1&", "&x=1", "x=1&&y=2", "x=a+b", "x=1;y=2", "x=%2f", "x=%41", "x=a=b", "x=1#f"} {
		b.not("query "+bad, "strict request target", invalid, set("query", bad))
	}

	// Audit copies.
	audit := encode("audit-personal", obj{"salt": testHex("salt"), "actor": alice, "source_ip": "192.0.2.1", "user_agent": "hikyo-cli/1.0",
		"details": []any{[]any{"/project_name", "payments"}, []any{"/changes/0/name", "DATABASE_URL"}, []any{"/reason", "rotated after the audit"}}})
	personalCommit := b.hex("audit commitment", "sha256", obj{"bytes": audit})
	b.ok("audit record parses", "record-parse", obj{"record": "audit-personal", "bytes": audit})
	auditFieldsOf := splitLP(unhexed(audit))
	withDetails := func(items ...[]byte) any {
		f := slices.Clone(auditFieldsOf)
		f[5] = sortedList(items...)
		return hx(lp(f...))
	}
	b.not("audit record with one path twice", "audit record parses", "refused", set("bytes", withDetails(lp([]byte("/name"), []byte("a")), lp([]byte("/name"), []byte("b")))))
	b.not("audit record with a line break in a name", "audit record parses", "refused", set("bytes", withDetails(lp([]byte("/name"), []byte("a\nb")))))
	auditStored := envelope("audit fields with keys open", obj{"kind": 19, "key": auditFields, "key_id": auditKeyID, "key_version": 1, "nonce": testHex("nonce audit")[:48], "plaintext": audit, "aad": text(org, "evt_1")})
	b.not("audit fields moved to another event", "audit fields with keys open, opened", "refused", set("aad.1", text("evt_2")[0]))
	encode("audit-copy", obj{"org_id": org, "event_id": "evt_1", "audit_key_id": auditKeyID, "audit_key_version": 1, "personal_commitment": personalCommit, "form": 1, "sealed": auditStored})
	info := hx(rec("audit-info", []byte(kemSuite), []byte(org), []byte(auditKeyID), u32(1), []byte("evt_1")))
	cutAudit := b.ok("audit fields while cut off, sealed", "hpke-seal", obj{"public_key": hx(hpkePublic(unhexed(auditKEM))), "encapsulation_random": testRandom64("audit"), "info": info, "aad": "", "plaintext": audit}).(obj)
	b.ok("audit fields while cut off, opened", "hpke-open", obj{"seed": auditKEM, "enc": cutAudit["enc"], "ciphertext": cutAudit["ciphertext"], "info": info, "aad": ""})

	// Seeds on devices.
	encode("seed-file", obj{"instance_origin": origin, "account_id": alice, "seeds": []any{[]any{org, testHex("seed alice")}}})
	pair := obj{"instance_origin": origin, "account_id": alice, "pairing_id": "par_1", "public_key": hx(hpkePublic(testBytes("pairing"))), "nonce_new": testHex("nonce new"), "nonce_enrolled": testHex("nonce enrolled"), "commit": nil}
	pairOut := b.ok("check code", "check-code", pair).(obj)
	b.ok("check code on the enrolled device", "check-code", with(pair, obj{"commit": pairOut["commit"]}))
	b.not("device key that does not match its commitment", "check code on the enrolled device", "refused", set("public_key", hx(hpkePublic(testBytes("attacker")))))
	b.ok("browser storage, branch A", "browser-seal", obj{"key_origin": "https://keys.eu.hikyo.example", "account_id": alice, "org_id": org, "credential_id": "AAEC", "local_salt": testHex("local salt"), "prf_output": testHex("prf output"), "nonce": testHex("nonce browser")[:48], "seed": testHex("seed alice")})

	// Parsing. Every change is to the bytes of an accepted record.
	const parsed = "policy record parses"
	b.not("record with a byte after its end", parsed, "refused", appended("bytes", "00"))
	b.not("record with an empty extra field", parsed, "refused", appended("bytes", "00000000"))
	b.not("record that ends too early", parsed, "refused", cut("bytes", 1))
	b.not("record with another label", parsed, "refused", flip("bytes", 17))
	b.not("record read as another type", parsed, "refused", set("record", "holder-key-registration"))
	b.not("record with a length past its end", parsed, "refused", set("bytes", "ffffffff"+p1[8:]))
	policyFields := splitLP(unhexed(p1))
	rebuilt := func(field int, value []byte) string {
		f := slices.Clone(policyFields)
		f[field] = value
		return hx(lp(f...))
	}
	roster := splitLP(policyFields[5][4:])
	b.not("list in the wrong order", parsed, "refused", set("bytes", rebuilt(5, rawList(roster[1], roster[0]))))
	b.not("list with one item twice", parsed, "refused", set("bytes", rebuilt(5, rawList(roster[0], roster[0]))))
	b.not("list with a wrong count", parsed, "refused", set("bytes", rebuilt(5, append(u32(3), policyFields[5][4:]...))))
	b.not("integer with a leading byte too many", parsed, "refused", set("bytes", rebuilt(2, append([]byte{0}, u64(1)...))))
	b.not("integer above 2^63-1", parsed, "refused", set("bytes", rebuilt(2, u64(1<<63))))
	b.not("hash of 31 bytes", parsed, "refused", set("bytes", rebuilt(3, make([]byte, 31))))
	b.not("id with a slash", parsed, "refused", set("bytes", rebuilt(1, []byte("org/1"))))
	b.not("id with a letter outside ASCII", parsed, "refused", set("bytes", rebuilt(1, []byte("orgé"))))
	b.not("empty id", parsed, "refused", set("bytes", rebuilt(1, nil)))
	badBool := slices.Clone(splitLP(roster[0]))
	badBool[3] = []byte{2}
	b.not("bool with the value 2", parsed, "refused", set("bytes", rebuilt(5, sortedList(lp(badBool...), roster[1]))))
}

func (b *sealedBuilder) find(name string) sealedCase {
	i := slices.IndexFunc(b.cases, func(c sealedCase) bool { return c.Name == name })
	if i < 0 {
		b.t.Fatalf("no case %s", name)
	}
	return b.cases[i]
}

// TestSealedProtocolVectors rebuilds every vector and compares it with the
// committed file, then runs the file on its own.
func TestSealedProtocolVectors(t *testing.T) {
	b := &sealedBuilder{t: t}
	b.build()
	raw, err := json.Marshal(sealedFile{
		Notice: "DRAFT vectors for docs/spec/sealed-protocol.md. Not reviewed by outside cryptographers. Every key is a public test value: never use one.",
		Cases:  b.cases,
	}, jsonwire.Stable, jsontext.WithIndent(" "))
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if *updateSealedVectors {
		if err := os.WriteFile(sealedVectorFile, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := os.ReadFile(sealedVectorFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, committed) {
		t.Fatalf("%s differs from what the generator makes. Review the change, then run with -update-sealed-vectors", sealedVectorFile)
	}

	var file sealedFile
	if err := json.Unmarshal(committed, &file, wholeNumbers); err != nil {
		t.Fatal(err)
	}
	accepted := map[string]sealedCase{}
	for _, c := range file.Cases {
		if c.Reject == "" {
			accepted[c.Name] = c
		}
	}
	seen := map[string]bool{}
	for _, c := range file.Cases {
		if seen[c.Name] {
			t.Errorf("%s: name used twice", c.Name)
		}
		seen[c.Name] = true
		in := c.In
		if c.Base != "" {
			in = applyEdits(t, accepted[c.Base].In, c.Edit)
		}
		out, reason := runSealed(c.Op, in)
		switch {
		case c.Reject == "" && reason != "":
			t.Errorf("%s: refused: %s", c.Name, reason)
		case c.Reject == "" && fmt.Sprint(out) != fmt.Sprint(c.Out):
			t.Errorf("%s: another result", c.Name)
		case c.Reject != "" && reason == "":
			t.Errorf("%s: accepted", c.Name)
		case c.Reject != "" && c.Reject != "refused" && reason != c.Reject:
			t.Errorf("%s: refused with %q, want %q", c.Name, reason, c.Reject)
		}
	}
}
