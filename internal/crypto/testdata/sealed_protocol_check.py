#!/usr/bin/env python3
"""Second check of sealed_protocol_vectors.json.

Shares no code with the Go generator. Record layouts are read from the tables of
docs/spec/sealed-protocol.md, and then compared with the ones that the generator
declares, so a field that is missing, misplaced or mistyped fails here. ML-KEM-768 and ML-DSA-65 come from OpenSSL,
Ed25519, X25519 and ChaCha20-Poly1305 from the `cryptography` package, and the
hybrid KEM, HPKE, HKDF and HChaCha20 are written out below.

Test-only, run by hand. Needs OpenSSL 3.5 or later and `cryptography`:

    python3 internal/crypto/testdata/sealed_protocol_check.py
"""

import base64
import copy
import hashlib
import hmac
import json
import pathlib
import re
import struct
import subprocess
import sys
import tempfile
import zlib
from functools import cache

from cryptography.exceptions import InvalidSignature, InvalidTag
from cryptography.hazmat.primitives.asymmetric import ed25519, x25519
from cryptography.hazmat.primitives.ciphers.aead import ChaCha20Poly1305
from cryptography.hazmat.primitives.serialization import Encoding, PublicFormat

HERE = pathlib.Path(__file__).resolve().parent
GENERATOR = HERE.parent / "sealed_protocol_vectors_test.go"
SPEC = HERE.parents[2] / "docs" / "spec" / "sealed-protocol.md"
KEM, SIG, MAC = "hpke-647a-0001-0003", "ed25519+mldsa65", "hmac-sha256"
CONTEXT = "hikyo/sealed/signature/v1"
B62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"


class Refused(Exception):
    pass


def need(condition, why="refused"):
    if not condition:
        raise Refused(why)


# --- Layouts, from the specification ---


def read_layouts(text):
    layouts, current = {}, None
    for line in text.splitlines():
        cells = [c.strip() for c in re.split(r"(?<!\\)\|", line)[1:-1]] if line.startswith("|") else []
        if len(cells) == 3 and cells[1] == "Type":
            current = layouts.setdefault(cells[0].strip("`"), [])
        elif not cells:
            current = None
        elif current is not None and not cells[0].startswith("---"):
            names, types = re.findall(r"`([^`]+)`", cells[0]), re.findall(r"`([^`]+)`", cells[1])
            if len(types) == 1:
                types *= len(names)
            assert len(names) == len(types), line
            for name, kind in zip(names, types):
                current.append((name, list_type(cells[2]) if kind == "list" else kind))
        if len(cells) == 3 and cells[1].startswith("`") and re.search(r"^`\w+` \(`", cells[2]):  # leaf tables
            layouts[cells[1].strip("`")] = re.findall(r"`(\w+)` \(`([\w?]+)`", cells[2])
    for name, fields in layouts.items():
        for _, kind in fields:
            item = kind[2] if isinstance(kind, tuple) else kind
            for simple in [item] if isinstance(item, str) else [k for _, k in item]:
                assert simple.removesuffix("?") in {*WIDTH, "id", "text", "bytes", "b32"}, f"{name}: unknown type {simple}"
    return layouts


def list_type(content):
    item = re.match(r"Items `(?:TUPLE\((.*?)\)|(\w+))`", content)
    assert item, content
    order = "given" if "in the order given" in content else "sorted"
    if item[2]:
        return ("list", order, item[2], [])
    fields = [tuple(f.split(" ")) for f in item[1].split(", ")]
    unique = [i for i, (name, _) in enumerate(fields) if any("unique" in s and f"`{name}`" in s for s in content[item.end():].split(". "))]
    return ("list", order, fields, unique)


def go_layouts(source):
    """The generator's own declarations, only to compare them with the tables."""
    block = re.search(r"var sealedRecords = map\[string\]string\{\n(.*?)\n\}", source, re.S)[1]
    entries = re.findall(r'^\t"([\w-]+)":\s*(.*?),$', block, re.M | re.S)
    return {name: "".join(re.findall(r'"([^"]*)"', text)) for name, text in entries}


def go_spelling(fields):
    def spell(kind):
        if isinstance(kind, str):
            return kind
        _, order, item, unique = kind
        items = item if isinstance(item, str) else "(" + ",".join(f"{name} {k}" for name, k in item) + ")"
        return ("rawlist" if order == "given" else "list") + ("/" + ",".join(map(str, unique)) if unique else "") + ":" + items

    return "; ".join(f"{name} {spell(kind)}" for name, kind in fields)


# --- Encoding ---

LIMIT = 2**63 - 1
WIDTH = {"u8": 1, "bool": 1, "u32": 4, "u64": 8, "time": 8, "time_ms": 8}


def lp(*fields):
    return b"".join(struct.pack(">I", len(f)) + f for f in fields)


def rec(name, *fields):
    return lp(f"hikyo/sealed/{name}/v1".encode(), *fields)


def items_of(*items):
    return struct.pack(">I", len(items)) + lp(*items)


def fields_of(data):
    out, at = [], 0
    while at < len(data):
        need(at + 4 <= len(data))
        end = at + 4 + int.from_bytes(data[at : at + 4], "big")
        need(end <= len(data))
        out.append(data[at + 4 : end])
        at = end
    return out


def open_rec(name, count, data):
    head, *rest = fields_of(data) or [b""]
    need(head == f"hikyo/sealed/{name}/v1".encode() and len(rest) == count)
    return rest


def encode(kind, value):
    if isinstance(kind, tuple):
        _, order, item, _ = kind
        parts = [encode(item, v) if isinstance(item, str) else lp(*(encode(t, x) for (_, t), x in zip(item, v, strict=True))) for v in value]
        return items_of(*(parts if order == "given" else sorted(parts)))
    if kind.endswith("?"):
        return b"" if value is None else encode(kind[:-1], value)
    if kind in WIDTH:
        return value.to_bytes(WIDTH[kind], "big")
    return value.encode() if kind in ("id", "text") else bytes.fromhex(value)


def decode(kind, data):
    if isinstance(kind, tuple):
        _, order, item, unique = kind
        need(len(data) >= 4)
        parts = fields_of(data[4:])
        need(len(parts) == int.from_bytes(data[:4], "big"))
        need(order == "given" or all(a < b for a, b in zip(parts, parts[1:])))
        if isinstance(item, str):
            return [decode(item, p) for p in parts]
        out = []
        for p in parts:
            inner = fields_of(p)
            need(len(inner) == len(item))
            out.append([decode(t, x) for (_, t), x in zip(item, inner)])
        need(all(len({row[i] for row in out}) == len(out) for i in unique))
        return out
    if kind.endswith("?"):
        return decode(kind[:-1], data) if data else None
    if kind in WIDTH:
        need(len(data) == WIDTH[kind])
        n = int.from_bytes(data, "big")
        need(n <= (1 if kind == "bool" else LIMIT))
        return n
    if kind == "id":
        need(re.fullmatch(rb"[A-Za-z0-9._:-]{1,128}", data))
        return data.decode()
    if kind == "text":
        need(len(data) <= 1024 and not any(c < 32 or c == 127 for c in data))
        try:
            return data.decode()
        except UnicodeDecodeError:
            raise Refused("refused") from None
    need(kind == "bytes" or len(data) == 32)
    return data.hex()


def encode_record(name, value):
    layout = LAYOUTS[name]
    assert set(value) == {n for n, _ in layout}, name
    return rec(name, *(encode(t, value[n]) for n, t in layout))


def parse_record(name, data):
    layout = LAYOUTS[name]
    return {n: decode(t, f) for (n, t), f in zip(layout, open_rec(name, len(layout), data))}


def sha(data):
    return hashlib.sha256(data).digest()


def tree(leaves):
    if len(leaves) < 2:
        return sha(b"\0" + leaves[0]) if leaves else sha(b"")
    split = 1 << ((len(leaves) - 1).bit_length() - 1)
    return sha(b"\1" + tree(leaves[:split]) + tree(leaves[split:]))


# --- Primitives ---


def openssl(*args, data=None, files=()):
    """Runs openssl. "@0" in args is the path of files[0], "@out" of the output."""
    with tempfile.TemporaryDirectory() as d:
        root = pathlib.Path(d)
        for i, f in enumerate(files):
            (root / str(i)).write_bytes(f)
        args = [str(root / a[1:]) if a.startswith("@") else a for a in args]
        done = subprocess.run(["openssl", *args], input=data, capture_output=True, check=False)
        extra = {p.name: p.read_bytes() for p in root.iterdir() if not p.name.isdigit()}
        return done, extra


def ran(result):
    done, extra = result
    assert done.returncode == 0, done.stderr.decode()
    return done.stdout, extra


@cache
def pq_key(algorithm, seed):
    private, _ = ran(openssl("genpkey", "-algorithm", algorithm, "-pkeyopt", "hexseed:" + seed.hex(), "-outform", "DER"))
    public, _ = ran(openssl("pkey", "-inform", "DER", "-pubout", "-outform", "DER", data=private))
    return private, public


def spki(algorithm, raw):
    size = {"ML-KEM-768": 1184, "ML-DSA-65": 1952}[algorithm]
    need(len(raw) == size)
    return pq_key(algorithm, bytes(64 if algorithm == "ML-KEM-768" else 32))[1][:-size] + raw


def raw_public(key):
    return key.public_key().public_bytes(Encoding.Raw, PublicFormat.Raw)


def hkdf_extract(salt, ikm):
    return hmac.digest(salt or bytes(32), ikm, "sha256")


def hkdf_expand(prk, info, size):
    out = block = b""
    while len(out) < size:
        block = hmac.digest(prk, block + info + bytes([len(out) // 32 + 1]), "sha256")
        out += block
    return out[:size]


def hkdf(key, info):
    need(len(key) == 32)
    return hkdf_expand(hkdf_extract(b"", key), info, 32)


def hybrid_key(seed):
    expanded = hashlib.shake_256(seed).digest(96)
    private, public = pq_key("ML-KEM-768", expanded[:64])
    classical = x25519.X25519PrivateKey.from_private_bytes(expanded[64:])
    return private, classical, public[-1184:] + raw_public(classical)


def combine(ss_pq, ss_dh, ct_dh, pk_dh):
    return hashlib.sha3_256(ss_pq + ss_dh + ct_dh + pk_dh + bytes.fromhex("5c2e2f2f5e5c")).digest()


def hpke_schedule(shared, info):
    suite = b"HPKE" + bytes.fromhex("647a00010003")

    def extract(salt, label, ikm):
        return hkdf_extract(salt, b"HPKE-v1" + suite + label + ikm)

    context = b"\0" + extract(b"", b"psk_id_hash", b"") + extract(b"", b"info_hash", info)
    secret = extract(shared, b"secret", b"")

    def expand(label, size):
        return hkdf_expand(secret, struct.pack(">H", size) + b"HPKE-v1" + suite + label + context, size)

    return ChaCha20Poly1305(expand(b"key", 32)), expand(b"base_nonce", 12)


def hpke_seal(public, random, info, aad, plaintext):
    pem = spki("ML-KEM-768", public[:1184])
    _, out = ran(openssl("pkeyutl", "-encap", "-pubin", "-keyform", "DER", "-inkey", "@0", "-pkeyopt", "hexikme:" + random[:32].hex(), "-secret", "@secret", "-out", "@ct", files=[pem]))
    ephemeral = x25519.X25519PrivateKey.from_private_bytes(random[32:64])
    dh = ephemeral.exchange(x25519.X25519PublicKey.from_public_bytes(public[1184:]))
    enc_dh = raw_public(ephemeral)
    aead, nonce = hpke_schedule(combine(out["secret"], dh, enc_dh, public[1184:]), info)
    return out["ct"] + enc_dh, aead.encrypt(nonce, plaintext, aad)


def hpke_open(seed, enc, info, aad, ciphertext):
    need(len(enc) == 1120 and len(seed) == 32)
    private, classical, public = hybrid_key(seed)
    _, out = ran(openssl("pkeyutl", "-decap", "-keyform", "DER", "-inkey", "@0", "-in", "@1", "-secret", "@secret", files=[private, enc[:1088]]))
    try:
        dh = classical.exchange(x25519.X25519PublicKey.from_public_bytes(enc[1088:]))
    except ValueError:  # all-zero result
        raise Refused("refused") from None
    aead, nonce = hpke_schedule(combine(out["secret"], dh, enc[1088:], public[1184:]), info)
    return aead_open(aead, nonce, ciphertext, aad)


def aead_open(aead, nonce, ciphertext, aad):
    need(len(ciphertext) >= 16)
    try:
        return aead.decrypt(nonce, ciphertext, aad)
    except InvalidTag:
        raise Refused("refused") from None


def xchacha(key, nonce):
    """The ChaCha20-Poly1305 key and nonce of XChaCha20-Poly1305 (HChaCha20)."""
    need(len(key) == 32 and len(nonce) == 24)
    s = list(struct.unpack("<16I", b"expand 32-byte k" + key + nonce[:16]))

    def quarter(a, b, c, d):
        for x, y, z, turn in ((a, b, d, 16), (c, d, b, 12), (a, b, d, 8), (c, d, b, 7)):
            s[x] = (s[x] + s[y]) & 0xFFFFFFFF
            v = s[z] ^ s[x]
            s[z] = ((v << turn) | (v >> (32 - turn))) & 0xFFFFFFFF

    for _ in range(10):
        for i in range(4):
            quarter(i, 4 + i, 8 + i, 12 + i)
        for i in range(4):
            quarter(i, 4 + (i + 1) % 4, 8 + (i + 2) % 4, 12 + (i + 3) % 4)
    return ChaCha20Poly1305(struct.pack("<8I", *s[:4], *s[12:])), bytes(4) + nonce[16:]


def seal(kind, key, key_id, version, nonce, plaintext, aad):
    header = bytes([1, kind, 1]) + lp(key_id.encode()) + struct.pack(">I", version) + lp(nonce)
    aead, short = xchacha(key, nonce)
    return header + aead.encrypt(short, plaintext, header + lp(*aad))


def unseal(kind, key, key_id, version, stored, aad):
    start = bytes([1, kind, 1]) + lp(key_id.encode()) + struct.pack(">II", version, 24)
    need(stored.startswith(start) and len(stored) >= len(start) + 24)
    header, body = stored[: len(start) + 24], stored[len(start) + 24 :]
    aead, short = xchacha(key, header[-24:])
    return aead_open(aead, short, body, header + lp(*aad))


# --- Signatures and MACs ---


def message(ids, payload):
    return rec("signature", SIG.encode(), items_of(*sorted(i.encode() for i in ids)), payload)


def sign(payload, signers):
    text = message([s["key_id"] for s in signers], payload)
    entries = []
    for s in signers:
        private, _ = pq_key("ML-DSA-65", bytes.fromhex(s["mldsa65_seed"]))
        pq, _ = ran(openssl("pkeyutl", "-sign", "-rawin", "-keyform", "DER", "-inkey", "@0", "-in", "@1", "-pkeyopt", "deterministic:1", "-pkeyopt", "context-string:" + CONTEXT, files=[private, text]))
        classical = ed25519.Ed25519PrivateKey.from_private_bytes(bytes.fromhex(s["ed25519_seed"])).sign(text)
        entries.append(lp(s["key_id"].encode(), SIG.encode(), classical, pq))
    return rec("signed", payload, items_of(*sorted(entries)))


def verify(signed, required):
    payload, raw = open_rec("signed", 2, signed)
    entries = decode(("list", "sorted", [("key_id", "id"), ("suite", "text"), ("a", "bytes"), ("b", "bytes")], [0]), raw)
    keys = {r["key_id"]: r for r in required}
    need(entries and [e[0] for e in entries] == sorted(keys))
    text = message(list(keys), payload)
    for key_id, suite, classical, pq in entries:
        need(suite == SIG and len(classical) == 128 and len(pq) == 6618)
        try:
            ed25519.Ed25519PublicKey.from_public_bytes(bytes.fromhex(keys[key_id]["ed25519_public_key"])).verify(bytes.fromhex(classical), text)
        except InvalidSignature:
            raise Refused("refused") from None
        public = spki("ML-DSA-65", bytes.fromhex(keys[key_id]["mldsa65_public_key"]))
        done, _ = openssl("pkeyutl", "-verify", "-rawin", "-pubin", "-keyform", "DER", "-inkey", "@0", "-in", "@1", "-sigfile", "@2", "-pkeyopt", "context-string:" + CONTEXT, files=[public, text, bytes.fromhex(pq)])
        if done.returncode:
            assert b"Signature Verification Failure" in done.stdout + done.stderr, done.stderr
            raise Refused("refused")
    return payload


def approvers_of(payload):
    v = parse_record("approver-list", payload)
    for purpose, key_id, classical, pq in v["approvers"]:
        digest = sha(rec("signing-key", purpose.encode(), SIG.encode(), bytes.fromhex(classical), bytes.fromhex(pq)))
        need(len(pq) == 2 * 1952 and key_id == "sk_" + digest.hex() and classical != v["log_key"])
    purposes = [a[0] for a in v["approvers"]]
    need(set(purposes) - {"reserve"} == {"owner", "co-approver"} and all(purposes.count(p) <= most for p, most in [("owner", 2), ("co-approver", 2), ("reserve", 1)]))
    return v


def approver_walk(v):
    need(len(v["steps"]) <= 64)
    lists = [bytes.fromhex(v["known"])]
    for step in map(bytes.fromhex, v["steps"]):
        old, payload = approvers_of(lists[-1]), open_rec("signed", 2, step)[0]
        new = approvers_of(payload)
        need((new["sequence"], new["previous_hash"]) == (old["sequence"] + 1, sha(lists[-1]).hex()))
        for purpose, key_id, classical, pq in old["approvers"]:
            if purpose in ("co-approver", "reserve"):
                try:
                    verify(step, [{"key_id": key_id, "ed25519_public_key": classical, "mldsa65_public_key": pq}])
                    break
                except Refused:
                    pass
        else:
            raise Refused("refused")
        lists.append(payload)
    return sha(lists[-1]).hex()


def org_subkey(v, purpose):
    return hkdf(bytes.fromhex(v["org_key"]), rec("org-subkey", purpose.encode(), v["org_id"].encode(), v["org_key_id"].encode(), struct.pack(">I", v["org_key_version"])))


def authenticate(v, purpose, payload):
    who = [MAC.encode(), v["org_key_id"].encode(), struct.pack(">I", v["org_key_version"])]
    return rec("authenticated", payload, *who, hmac.digest(org_subkey(v, purpose), rec("mac-input", *who, payload), "sha256"))


def check_mac(v, purpose, record):
    payload = open_rec("authenticated", 5, record)[0]
    need(hmac.compare_digest(record, authenticate(v, purpose, payload)))
    return payload


# --- Slots ---

SLOT = [("org_id", "id"), ("project_id", "id"), ("env_id", "id"), ("env_key_id", "id"), ("env_key_version", "u32"), ("slot_id", "id"), ("slot_type", "u8"), ("holder_id", "id"), ("holder_key_id", "id?")]
PERSONAL = ["org_id", "project_id", "env_id", "key_id", "row_id", "owner_principal_id", "holder_key_id"]


def to_holder(public, random, info, plaintext):
    return rec("hpke", KEM.encode(), *hpke_seal(public, random, info, b"", plaintext))


def from_holder(seed, info, record):
    suite, enc, ciphertext = open_rec("hpke", 3, record)
    need(suite == KEM.encode())
    return hpke_open(seed, enc, info, b"", ciphertext)


def slot_seal(v):
    c = v["context"]
    fields, key, h = [encode(t, c[n]) for n, t in SLOT], bytes.fromhex(v["env_key"]), bytes.fromhex
    inner = key
    if c["slot_type"] in (1, 2):
        inner = to_holder(h(v["holder_kem_public_key"]), h(v["encapsulation_random"]), rec("slot-info", KEM.encode(), *fields), key)
    if c["slot_type"] == 3:
        inner = seal(14, hkdf(h(v["token_body"]), rec("token-slot-key", *fields)), c["slot_id"], 1, h(v["inner_nonce"]), key, fields)
    return seal(13, org_subkey(v, "slot"), v["org_key_id"], v["org_key_version"], h(v["outer_nonce"]), inner, fields).hex()


def slot_open(v):
    c, h = v["context"], bytes.fromhex
    fields = [encode(t, c[n]) for n, t in SLOT]
    key = unseal(13, org_subkey(v, "slot"), v["org_key_id"], v["org_key_version"], h(v["stored"]), fields)
    if c["slot_type"] in (1, 2):
        key = from_holder(h(v["kem_seed"]), rec("slot-info", KEM.encode(), *fields), key)
    if c["slot_type"] == 3:
        key = unseal(14, hkdf(h(v["token_body"]), rec("token-slot-key", *fields)), c["slot_id"], 1, key, fields)
    need(len(key) == 32 and hkdf(key, rec("env-subkey", b"commitment", *fields[:5])).hex() == v["commitment"])
    return key.hex()


def personal_seal(v):
    fields, h = [v[n].encode() for n in PERSONAL], bytes.fromhex
    inner = to_holder(h(v["holder_kem_public_key"]), h(v["encapsulation_random"]), rec("personal-info", KEM.encode(), *fields), h(v["value"]))
    return seal(15, org_subkey(v, "personal-slot"), v["org_key_id"], v["org_key_version"], h(v["outer_nonce"]), inner, fields).hex()


def personal_open(v):
    fields = [v[n].encode() for n in PERSONAL]
    inner = unseal(15, org_subkey(v, "personal-slot"), v["org_key_id"], v["org_key_version"], bytes.fromhex(v["stored"]), fields)
    return from_holder(bytes.fromhex(v["kem_seed"]), rec("personal-info", KEM.encode(), *fields), inner).hex()


def holder_key(v):
    def part(purpose):
        return hkdf(bytes.fromhex(v["seed"]), rec("holder-subkey", purpose, bytes([v["role"]]), v["org_id"].encode()))

    kem, classical, pq = part(b"kem"), part(b"ed25519"), part(b"mldsa65")
    record = encode_record("holder-key", {
        "org_id": v["org_id"], "role": v["role"], "kem_suite": KEM, "kem_public_key": hybrid_key(kem)[2].hex(), "signature_suite": SIG,
        "ed25519_public_key": raw_public(ed25519.Ed25519PrivateKey.from_private_bytes(classical)).hex(),
        "mldsa65_public_key": pq_key("ML-DSA-65", pq)[1][-1952:].hex(),
    })
    shown = base64.b32encode(sha(record)[:20]).decode()
    return {"kem_seed": kem.hex(), "ed25519_seed": classical.hex(), "mldsa65_seed": pq.hex(), "holder_key": record.hex(),
            "holder_key_id": "hk_" + sha(record).hex(), "fingerprint": " ".join(shown[i : i + 4] for i in range(0, 32, 4))}


# --- Policy, checkpoint, statements ---


def roster_of(policy):
    out = {}
    # By the names in the specification, so that swapping two fields of one type there is noticed here.
    names = [name for name, _ in dict(LAYOUTS["org-policy"])["roster"][2]]
    for item in policy["roster"]:
        entry = dict(zip(names, item, strict=True))
        key_id, role, principal, may_sign, compared = (entry[n] for n in ("holder_key_id", "role", "principal_id", "may_sign", "fingerprint_compared"))
        need(role in (1, 2))
        need(principal is not None if role == 1 else principal is None and may_sign)
        out[key_id] = {"role": role, "principal": principal, "sign": may_sign, "compared": compared}
    people = [e["principal"] for e in out.values() if e["role"] == 1]
    need(len(people) == len(set(people)) and any(e["sign"] for e in out.values()))
    need(not (policy["consumers"] or policy["destinations"] or policy["issuer_bindings"]))
    return out


def key_index(records):
    out = {}
    for r in records:
        key_id = "hk_" + sha(bytes.fromhex(r)).hex()
        out[key_id] = {"key_id": key_id, **parse_record("holder-key", bytes.fromhex(r))}
    return out


def effective(v, key_id, e):
    """Section 9.2."""
    return [key_id, e["role"], e["principal"]] in v["entries"] and key_id not in v["removed"]


def policy_accept(v):
    signed = bytes.fromhex(v["next"])
    payload = open_rec("signed", 2, signed)[0]
    new = parse_record("org-policy", payload)
    now, keys, registered = roster_of(new), key_index(v["holder_keys"]), dict(map(tuple, v["registered"]))
    signer = new["signer_key_id"]
    need(new["org_id"] == v["org_id"] and new["protection_mode"] == "sealed" and signer in keys)

    def newcomer(key_id, e):
        need(key_id in keys and key_id in registered and registered[key_id] == e["principal"])

    if v["previous"] is None:
        need((new["policy_version"], new["previous_policy_hash"]) == (1, None))
        need(signer in now and now[signer]["role"] == 2)
        members = [e for e in now.values() if e["role"] == 1]
        need(len(members) == 1 and members[0]["sign"] and not any(e["compared"] for e in now.values()))
        for key_id, e in now.items():
            newcomer(key_id, e)
    else:
        raw = bytes.fromhex(v["previous"])
        old_policy = parse_record("org-policy", raw)
        old = roster_of(old_policy)
        need(new["policy_version"] == old_policy["policy_version"] + 1 and new["previous_policy_hash"] == sha(raw).hex())
        need(signer in old and effective(v, signer, old[signer]))
        me = old[signer]
        fixed = [n for n, _ in LAYOUTS["org-policy"] if n not in ("policy_version", "previous_policy_hash", "roster", "issued_at", "signer_key_id")]
        gone, came = old.keys() - now.keys(), now.keys() - old.keys()
        swap = (me["role"] == 1 and all(new[n] == old_policy[n] for n in fixed) and gone == {signer} and len(came) == 1
                and all(now[k] == old[k] for k in old.keys() & now.keys()) and now[next(iter(came))] == {**me, "compared": 0})
        need(me["role"] == 2 or (me["sign"] and me["principal"] in v["admins"]) or swap)
        need(not came & set(v["removed"]) and (swap or not now.keys() & set(v["removed"])))
        for key_id, e in now.items():
            if key_id in old:
                need(old[key_id]["principal"] == e["principal"])
            else:
                need(e["compared"] or (swap and e["principal"] == me["principal"]))
                newcomer(key_id, e)
    verify(signed, [keys[signer]])
    return sha(payload).hex()


def checkpoint_accept(v):
    record = bytes.fromhex(v["record"])
    outer = fields_of(record)
    need(len(outer) > 1)
    c, digest = parse_record("org-checkpoint", outer[1]), sha(outer[1]).hex()
    need(c["instance_id"] == v["instance_id"] and c["org_id"] == v["org_id"])
    if c["key_state"] == "open":
        need((c["base_sequence"], c["base_checkpoint_hash"], c["previous_checkpoint_hash"]) == (0, None, None))
        need((c["org_key_id"], c["org_key_version"]) == (v["org_key_id"], v["org_key_version"]))
        check_mac(v, "checkpoint-mac", record)
    else:
        need(c["key_state"] in ("cut-off", "shred-pending", "shredded"))
        verify(record, v["node_store"])
        raw = bytes.fromhex(v["base"])
        base = parse_record("org-checkpoint", raw)
        need(base["key_state"] == "open" and c["base_checkpoint_hash"] == sha(raw).hex() and c["base_sequence"] == base["sequence"])
        before = parse_record("org-checkpoint", bytes.fromhex(v["previous"]))
        need(c["previous_checkpoint_hash"] == sha(bytes.fromhex(v["previous"])).hex() and c["sequence"] == before["sequence"] + 1)
        need(v["previous"] == v["base"] or before["key_state"] != "open" and all(before[n] == c[n] for n in ("base_sequence", "base_checkpoint_hash")))
        need(all(c[n] == base[n] for n in ("policy_version", "policy_hash", "environment_set", "org_key_id", "org_key_version")))
        if v["last_open_floor"] and v["last_open_floor"][0] == c["restore_epoch"]:
            _, sequence, known = v["last_open_floor"]
            need(sequence < base["sequence"] or (sequence == base["sequence"] and known == c["base_checkpoint_hash"]))
    need((c["restore_epoch"], c["restore_epoch_hash"]) == (v["restore_epoch"], v["restore_epoch_hash"]))
    epoch, sequence, known = v["floor"]
    mine = (c["restore_epoch"], c["sequence"])
    need(mine > (epoch, sequence) or (mine == (epoch, sequence) and known == digest))
    return digest


def committed(checkpoint, step):
    """The key holder list and the rows by id, after checking that the checkpoint commits to them."""
    need(sha(bytes.fromhex(step["holders"])).hex() == checkpoint["key_holder_list_hash"])
    rows = {}
    for raw in step["rows"]:
        row = parse_record("security-row", bytes.fromhex(raw))
        rows[row["row_id"]] = {**row, "hash": sha(bytes.fromhex(raw)).hex()}
    leaves = sorted(encode_record("security-entry", {"row_id": i, "row_kind": r["row_kind"], "row_hash": r["hash"]}).hex() for i, r in rows.items())
    need(len(rows) == len(step["rows"]) and set_digest({"set": "security", "leaves": leaves}) == checkpoint["security_set"])
    states = [bytes.fromhex(r["fields"][2]).decode() for r in rows.values() if r["row_kind"] == "org-state"]
    need(states == [checkpoint["key_state"]])
    return parse_record("key-holder-list", bytes.fromhex(step["holders"])), rows


STEPS = {("open", "cut-off"), ("open", "shred-pending"), ("cut-off", "cut-off"), ("cut-off", "shred-pending"), ("shred-pending", "shred-pending"), ("shred-pending", "cut-off"), ("shred-pending", "shredded"), ("shredded", "shredded")}


def org_state_step(old, new, before, c):
    """Section 11.2: when the fields of the org-state row may change. A restore is not covered."""
    word = lambda raw: bytes.fromhex(raw).decode()
    was, end = old[6:9], new[6:9]
    need(all(end) or not any(end))
    if all(end) and any(was):
        need(end == was)
    elif all(end):
        need(c["key_state"] == "cut-off" and before["key_state"] in ("open", "cut-off"))
        need([int(x, 16) for x in end[1:]] == [c["restore_epoch"], c["sequence"]])
    by = word(new[9])
    need(by in (("org", "contract") if c["key_state"] in ("shred-pending", "shredded") else ("",)))
    need(bool(new[4]) == bool(by))
    need(by != "contract" or (any(was) and any(end)))
    need(word(old[9]) in ("", by) or by == "")
    need(by or word(old[9]) != "contract" or not any(end))
    if new[2] == old[2] and new[6:] == old[6:]:
        need(new[3:6] == old[3:6])


def cut_off_walk(v):
    """Sections 11.1 and 11.2: every step since the base, then every entry of the store."""
    known, base, last = [], None, None
    for step in v["steps"]:
        raw = bytes.fromhex(step["checkpoint"])
        payload = raw if base is None else verify(raw, v["node_store"])
        c = parse_record("org-checkpoint", payload)
        holders, rows = committed(c, step)
        if base is None:
            need(c["key_state"] == "open")
            base = c
        else:
            before, old_holders, old_rows = last
            free = {"sequence", "key_holder_list_hash", "security_set", "key_state", "base_sequence", "base_checkpoint_hash", "previous_checkpoint_hash", "written_at"}
            need(all(c[n] == base[n] for n in c.keys() - free))
            need((c["sequence"], c["base_sequence"], c["base_checkpoint_hash"], c["previous_checkpoint_hash"]) == (before["sequence"] + 1, base["sequence"], known[0], known[-1]))
            need((before["key_state"], c["key_state"]) in STEPS)
            need(rows.keys() <= old_rows.keys() and all(old_rows[i]["row_kind"] == "admin-role" or old_rows[i]["row_kind"].startswith("support-") for i in old_rows.keys() - rows.keys()))
            kinds = [r["row_kind"] for r in rows.values()]
            need("admin-role" in kinds and not {"support-grant", "support-approval"} & set(kinds))
            for i, r in rows.items():
                if r["hash"] != old_rows[i]["hash"]:
                    need(r["row_kind"] == old_rows[i]["row_kind"] == "org-state" and r["row_version"] == old_rows[i]["row_version"] + 1)
                if r["row_kind"] == "org-state":
                    org_state_step(old_rows[i]["fields"], r["fields"], before, c)
            gone = [e for e in old_holders["entries"] if e not in holders["entries"]]
            need(all(e in old_holders["entries"] for e in holders["entries"]) and holders["org_id"] == old_holders["org_id"])
            need(set(holders["removed"]) == set(old_holders["removed"]) | {e[0] for e in gone} and holders["list_version"] == old_holders["list_version"] + bool(gone))
        known.append(sha(payload).hex())
        last = c, holders, rows
    need(len(known) > 1)
    chain = {base["sequence"] + i: h for i, h in enumerate(known)}
    seen = {sequence: digest for epoch, sequence, digest in v["store_entries"] if sequence >= base["sequence"]}
    need(all(epoch == base["restore_epoch"] and (sequence < base["sequence"] or chain.get(sequence) == digest) for epoch, sequence, digest in v["store_entries"]))
    return [known[-1], last[0]["sequence"] in seen]


def statements_accept(v):
    now, keys = roster_of(parse_record("org-policy", bytes.fromhex(v["policy"]))), key_index(v["holder_keys"])
    admins, recovery = set(), 0
    for s in v["statements"]:
        signed = bytes.fromhex(s)
        a = parse_record("org-action", open_rec("signed", 2, signed)[0])
        need(all(a[n] == v[n] for n in ("org_id", "action", "subject", "restore_epoch", "state_version", "subject_hash")))
        need(a["issued_at"] - 300 <= v["now"] <= a["expires_at"] and 0 <= a["expires_at"] - a["issued_at"] <= 604800)
        key_id = a["signer_key_id"]
        need(key_id in now and key_id in keys and effective(v, key_id, now[key_id]) and (now[key_id]["sign"] or v["action"] == "cut-off"))
        verify(signed, [keys[key_id]])
        if now[key_id]["role"] == 2:
            recovery += 1
        else:
            need(now[key_id]["principal"] in v["admins"])
            admins.add(now[key_id]["principal"])
    if v["action"] in ("cut-off", "approve-support"):
        need(admins and (v["action"] == "cut-off" or v["key_state"] == "open"))
    else:
        need(v["action"] in ("undo-cut-off", "start-shred", "cancel-shred"))
        need(len(admins) >= 2 or (admins and recovery))
    return True


# --- Transit envelope ---

BAD = "envelope_invalid"
ESCAPE = "%(?:[0-9A-F]{2})"


def request_target(path, query):
    need(re.fullmatch(rf"/|(?:/(?:[A-Za-z0-9._~!$&'()*+,;=:@-]|{ESCAPE})+)+", path), BAD)
    need(not {".", ".."} & set(path.split("/")), BAD)
    need(not re.search("%(?:2F|5C|00)", path), BAD)
    spelled = [(path, b"!$&'()*+,;=:@")]
    if query is not None:
        part = rf"(?:[A-Za-z0-9._~-]|{ESCAPE})"
        need(re.fullmatch(rf"{part}+={part}*(?:&{part}+={part}*)*", query), BAD)
        spelled.append((query, b""))
    for text, extra in spelled:
        plain = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~" + extra
        need(not any(int(e, 16) in plain for e in re.findall("%(..)", text)), BAD)
    return True


def transit_parts(v, epoch, key_id, nonce, at):
    r = v["request"]
    info = rec("transit-info", KEM.encode(), r["instance_origin"].encode(), struct.pack(">Q", epoch), key_id.encode())
    aad = encode_record("transit-aad", {
        "instance_origin": r["instance_origin"], "method": r["method"], "path": r["path"].encode().hex(), "query": (r["query"] or "").encode().hex(), "content_type": r["content_type"],
        "body_digest": sha(bytes.fromhex(r["body"])).hex(), "org_id": r["org_id"], "presenter_kind": r["presenter_kind"], "presenter_id": r["presenter_id"],
        "epoch": epoch, "epoch_key_id": key_id, "client_nonce": nonce, "timestamp": at})
    return info, aad


def transit_seal(v):
    info, aad = transit_parts(v, v["epoch"], v["epoch_key_id"], v["client_nonce"], v["timestamp"])
    enc, ciphertext = hpke_seal(bytes.fromhex(v["epoch_public_key"]), bytes.fromhex(v["encapsulation_random"]), info, aad, encode_record("transit-payload", {"credentials": v["credentials"]}))
    record = encode_record("transit-envelope", {"kem_suite": KEM, "epoch": v["epoch"], "epoch_key_id": v["epoch_key_id"], "client_nonce": v["client_nonce"], "timestamp": v["timestamp"], "enc": enc.hex(), "ciphertext": ciphertext.hex()})
    return "v1." + base64.urlsafe_b64encode(record).decode().rstrip("=")


def transit_open(v):
    version, dot, body = v["header"].partition(".")
    need(dot and len(v["header"]) <= 16384, BAD)
    need(version == "v1", BAD)
    need(re.fullmatch(r"[A-Za-z0-9_-]+\Z", body) and len(body) % 4 != 1, BAD)
    raw = base64.urlsafe_b64decode(body + "=" * (-len(body) % 4))
    need(base64.urlsafe_b64encode(raw).decode().rstrip("=") == body, BAD)
    try:
        e = parse_record("transit-envelope", raw)
    except Refused:
        raise Refused(BAD) from None
    need(e["kem_suite"] == KEM and len(e["client_nonce"]) == 32, BAD)
    need(-5000 <= v["now"] - e["timestamp"] <= 25000, "clock_skew")
    need((e["epoch"], e["epoch_key_id"]) == (v["epoch"], v["epoch_key_id"]) and v["now"] < (v["epoch"] + 2) * 3600000, "epoch_unknown")
    request_target(v["request"]["path"], v["request"]["query"])
    info, aad = transit_parts(v, e["epoch"], e["epoch_key_id"], e["client_nonce"], e["timestamp"])
    try:
        found = parse_record("transit-payload", hpke_open(bytes.fromhex(v["epoch_seed"]), bytes.fromhex(e["enc"]), info, aad, bytes.fromhex(e["ciphertext"])))["credentials"]
    except Refused:
        raise Refused(BAD) from None
    kinds, presenter = {k for k, _ in found}, v["request"]["presenter_kind"]
    need(kinds and (presenter in ("session", "credential") and kinds <= {1, 2} or presenter == "enveloped" and kinds in ({3}, {4})), BAD)
    need(all(len(s) == 64 if k < 3 else 0 < len(s) <= 16384 for k, s in found), BAD)
    return found


# --- Operations ---


def recovery_string(v):
    def digits(n, width=0):
        out = ""
        while n:
            n, r = divmod(n, 62)
            out = B62[r] + out
        return out.rjust(width, B62[0])

    seed = bytes.fromhex(v["seed"])
    body = B62[0] * (len(seed) - len(seed.lstrip(b"\0"))) + digits(int.from_bytes(seed, "big"))  # a "0" for each leading zero byte
    return "hik_1_rk_" + body + digits(zlib.crc32(body.encode()), 6)


def recovery_parse(v):
    match = re.fullmatch(r"hik_1_rk_([0-9A-Za-z]+)([0-9A-Za-z]{6})", v["string"])
    need(match)
    n = 0
    for c in match[1]:
        n = n * 62 + B62.index(c)
    seed = bytes(len(match[1]) - len(match[1].lstrip(B62[0]))) + n.to_bytes((n.bit_length() + 7) // 8, "big")
    need(len(seed) == 32 and recovery_string({"seed": seed.hex()}) == v["string"])
    return True


def set_digest(v):
    leaves = [bytes.fromhex(x) for x in v["leaves"]]
    need(all(a < b for a, b in zip(leaves, leaves[1:])))
    need(len({fields_of(x)[1] for x in leaves}) == len(leaves))
    return sha(rec("set", v["set"].encode(), struct.pack(">Q", len(leaves)), tree(leaves))).hex()


def check_code(v):
    public, nonce = bytes.fromhex(v["public_key"]), bytes.fromhex(v["nonce_new"])
    commit = sha(rec("pair-commit", v["pairing_id"].encode(), public, nonce))
    need(v["commit"] in (None, commit.hex()))
    t = sha(rec("pair-transcript", v["instance_origin"].encode(), v["account_id"].encode(), v["pairing_id"].encode(), commit, public, nonce, bytes.fromhex(v["nonce_enrolled"])))
    return {"commit": commit.hex(), "transcript_hash": t.hex(), "code": f"{int.from_bytes(t[:8], 'big') % 10**8:08d}"}


def browser_seal(v):
    ids = [v[n].encode() for n in ("key_origin", "account_id", "org_id", "credential_id")]
    nonce = bytes.fromhex(v["nonce"])
    aead, short = xchacha(hkdf(bytes.fromhex(v["prf_output"]), rec("browser-wrap", *ids)), nonce)
    stored = rec("browser-seed", *ids, nonce, aead.encrypt(short, bytes.fromhex(v["seed"]), rec("browser-aad", *ids)))
    return {"prf_input": sha(rec("browser-prf", ids[0], bytes.fromhex(v["local_salt"]))).hex(), "stored": stored.hex()}


def hosted_origin(v):
    label = r"(?!xn--)[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?"
    need(re.fullmatch(rf"https://{label}(?:\.{label})*", v["origin"]) and len(v["origin"]) <= 8 + 253)
    return True


def b(v, *names):
    return [bytes.fromhex(v[n]) for n in names]


def hpke_seal_op(v):
    enc, ciphertext = hpke_seal(*b(v, "public_key", "encapsulation_random", "info", "aad", "plaintext"))
    return {"enc": enc.hex(), "ciphertext": ciphertext.hex()}


def record_encode(v):
    raw = encode_record(v["record"], v["value"])
    parse_record(v["record"], raw)
    return raw.hex()


OPS = {
    "record-encode": record_encode,
    "record-parse": lambda v: parse_record(v["record"], bytes.fromhex(v["bytes"])),
    "set-digest": set_digest,
    "sha256": lambda v: sha(bytes.fromhex(v["bytes"])).hex(),
    "subkey": lambda v: hkdf(bytes.fromhex(v["key"]), rec(v["family"] + "-subkey", v["purpose"].encode(), *(i.encode() for i in v["ids"]), struct.pack(">I", v["version"]))).hex(),
    "holder-key": holder_key,
    "signing-key-id": lambda v: "sk_" + sha(rec("signing-key", v["purpose"].encode(), SIG.encode(), *b(v, "ed25519_public_key", "mldsa65_public_key"))).hex(),
    "epoch-key-id": lambda v: "ek_" + sha(rec("epoch-key-id", struct.pack(">Q", v["epoch"]), KEM.encode(), hybrid_key(bytes.fromhex(v["seed"]))[2])).hex(),
    "custody-aad": lambda v: sha(rec("custody-aad", v["org_id"].encode(), v["purpose"].encode(), v["key_id"].encode(), struct.pack(">I", v["key_version"]), v["provider"].encode())).hex(),
    "envelope-seal": lambda v: seal(v["kind"], *b(v, "key"), v["key_id"], v["key_version"], *b(v, "nonce", "plaintext"), [bytes.fromhex(x) for x in v["aad"]]).hex(),
    "envelope-open": lambda v: unseal(v["kind"], *b(v, "key"), v["key_id"], v["key_version"], *b(v, "stored"), [bytes.fromhex(x) for x in v["aad"]]).hex(),
    "hpke-seal": hpke_seal_op,
    "hpke-open": lambda v: hpke_open(*b(v, "seed", "enc", "info", "aad", "ciphertext")).hex(),
    "slot-seal": slot_seal,
    "slot-open": slot_open,
    "personal-seal": personal_seal,
    "personal-open": personal_open,
    "sign": lambda v: sign(bytes.fromhex(v["payload"]), v["signers"]).hex(),
    "verify": lambda v: verify(bytes.fromhex(v["signed"]), v["required"]).hex(),
    "mac": lambda v: authenticate(v, v["purpose"], bytes.fromhex(v["payload"])).hex(),
    "mac-verify": lambda v: check_mac(v, v["purpose"], bytes.fromhex(v["record"])).hex(),
    "policy-accept": policy_accept,
    "checkpoint-accept": checkpoint_accept,
    "cut-off-walk": cut_off_walk,
    "statements-accept": statements_accept,
    "approver-walk": approver_walk,
    "request-target": lambda v: request_target(v["path"], v["query"]),
    "hosted-origin": hosted_origin,
    "transit-seal": transit_seal,
    "transit-open": transit_open,
    "recovery-string": recovery_string,
    "recovery-parse": recovery_parse,
    "check-code": check_code,
    "browser-seal": browser_seal,
}


def edited(value, edits):
    value = copy.deepcopy(value)
    for e in edits:
        *steps, last = [int(s) if s.isdigit() else s for s in e["path"].split(".")]
        at = value
        for s in steps:
            at = at[s]
        if "set" in e:
            at[last] = e["set"]
        elif "flip" in e:
            raw = bytearray.fromhex(at[last])
            raw[e["flip"]] ^= 1
            at[last] = raw.hex()
        elif "append" in e:
            at[last] += e["append"]
        else:
            at[last] = at[last][: -2 * e["cut"]]
    return value


def main():
    cases = json.loads((HERE / "sealed_protocol_vectors.json").read_text())["cases"]
    accepted = {c["name"]: c for c in cases if "reject" not in c}
    failures, refusals = [], 0
    for c in cases:
        value = edited(accepted[c["base"]]["in"], c["edit"]) if "base" in c else c["in"]
        try:
            result, why = OPS[c["op"]](value), None
        except Refused as r:
            result, why = None, str(r)
        if "reject" in c:
            refusals += 1
            if why is None or c["reject"] != why:
                failures.append(f"{c['name']}: want {c['reject']}, got {why or 'accepted'}")
        elif why or result != c["out"]:
            failures.append(f"{c['name']}: {why or 'another result'}")
    declared, written = go_layouts(GENERATOR.read_text()), {name: go_spelling(fields) for name, fields in LAYOUTS.items()}
    declared.pop("signing-key")  # section 8.1 gives it as a formula, not as a table
    for name in sorted(declared.keys() | written.keys()):
        if declared.get(name) != written.get(name):
            failures.append(f"layout {name}: the specification has {written.get(name)}, the generator has {declared.get(name)}")
    used = {c["in"]["record"] for c in accepted.values() if c["op"] == "record-encode"}
    for f in failures:
        print("FAIL", f)
    print(f"{len(cases) - refusals} accepted and {refusals} refused cases, {len(failures)} failures")
    print("layouts in the specification without a vector of their own:", ", ".join(sorted(set(LAYOUTS) - used)) or "none")
    sys.exit(bool(failures))


LAYOUTS = read_layouts(SPEC.read_text())

if __name__ == "__main__":
    main()
