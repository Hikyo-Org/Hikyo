// Key origin. No imports: nothing here comes from npm.
const APP = document.documentElement.dataset.app;
const RP = location.hostname;
const API = APP + '/api';
const SALT = new TextEncoder().encode('hikyo key origin: local wrap secret v1'); // one local salt, KC8
const ABSOLUTE = 8 * 3600e3, IDLE = 15 * 60e3; // KC11
const IDENT = /^[A-Za-z0-9_-]{1,64}$/;
const token = location.hash.slice(1); // variant B: a bearer that works only from this origin
if (token) history.replaceState(null, '', location.pathname + location.search);
const $ = id => document.getElementById(id);
const params = Object.fromEntries(new URLSearchParams(location.search));
const view = self !== top ? 'frame' : opener ? 'popup' : 'redirect';
const b64 = b => btoa(String.fromCharCode(...new Uint8Array(b)));
const unb64 = s => Uint8Array.from(atob(s), c => c.charCodeAt(0));

const state = { seed: null, scope: '', until: 0, idleUntil: 0 };
const unlocked = () => state.seed && Date.now() < Math.min(state.until, state.idleUntil);
const lock = () => Object.assign(state, { seed: null, scope: '', until: 0, idleUntil: 0 });
const setUnlocked = (seed, scope) => {
  Object.assign(state, { seed, scope, until: Date.now() + ABSOLUTE, idleUntil: Date.now() + IDLE });
  status();
};

window.proto = { state, setUnlocked, api: (...a) => api(...a) }; // for run.mjs; the app origin cannot reach it

// ---- passkey and the wrapped seed ----

const prf = { eval: { first: SALT } };
const random = n => crypto.getRandomValues(new Uint8Array(n));

async function wrapKey(output) {
  const ikm = await crypto.subtle.importKey('raw', output, 'HKDF', false, ['deriveKey']);
  return crypto.subtle.deriveKey({ name: 'HKDF', hash: 'SHA-256', salt: new Uint8Array(), info: new TextEncoder().encode('seed wrap') },
    ikm, { name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt']);
}

async function prfOutput(credential) {
  const got = await navigator.credentials.get({ publicKey: { rpId: RP, challenge: random(32), userVerification: 'required',
    allowCredentials: [{ type: 'public-key', id: credential }], extensions: { prf } } });
  const out = got.getClientExtensionResults().prf?.results?.first; // stays in this function's caller, never sent
  if (!out) throw new Error('the passkey returned no PRF output');
  return out;
}

async function enrol(org) {
  const made = await navigator.credentials.create({ publicKey: { rp: { id: RP, name: 'Hikyo keys (prototype)' },
    user: { id: random(16), name: 'prototype key', displayName: 'Hikyo prototype key' }, challenge: random(32),
    pubKeyCredParams: [{ type: 'public-key', alg: -7 }, { type: 'public-key', alg: -257 }],
    authenticatorSelection: { residentKey: 'required', userVerification: 'required' }, extensions: { prf } } });
  const ext = made.getClientExtensionResults().prf;
  if (!ext?.enabled) throw new Error('the passkey has no PRF');
  const atCreate = ext.results?.first;
  const output = atCreate ?? await prfOutput(made.rawId);
  const seed = random(32); // stands in for the seed a KC7 transfer delivers
  const iv = random(12);
  const ct = await crypto.subtle.encrypt({ name: 'AES-GCM', iv }, await wrapKey(output), seed);
  // shortcut: localStorage instead of IndexedDB; both are keyed the same way, so the origin and partition result carries over
  localStorage.wrapped = JSON.stringify({ credential: b64(made.rawId), iv: b64(iv), ct: b64(ct) });
  const digest = [...new Uint8Array(await crypto.subtle.digest('SHA-256', seed))].map(x => x.toString(16).padStart(2, '0')).join('');
  await api('/holder', { method: 'POST', body: JSON.stringify({ org, digest }) });
  return `PRF at create: ${atCreate ? 'yes' : 'no, needed a second prompt'}`;
}

async function unwrap() {
  if (!localStorage.wrapped) throw new Error('this browser is not set up');
  const w = JSON.parse(localStorage.wrapped);
  const output = await prfOutput(unb64(w.credential));
  return new Uint8Array(await crypto.subtle.decrypt({ name: 'AES-GCM', iv: unb64(w.iv) }, await wrapKey(output), unb64(w.ct)));
}

// ---- requests: this origin builds, seals and sends them ----

const go = new Go();
const wasm = WebAssembly.instantiateStreaming(fetch('/k.wasm'), go.importObject).then(({ instance }) => { go.run(instance); });

async function api(path, init) {
  const auth = token ? { credentials: 'omit' } : { credentials: 'include' };
  const r = await fetch(API + path, { ...auth, ...init, headers: { ...init?.headers, ...(token && { Authorization: `Bearer ${token}` }) } });
  const body = await r.json();
  if (!r.ok) throw new Error(`api ${r.status}: ${body.error}`);
  return body;
}

async function send(seed, method, { org, env, name }, body = '') {
  await wasm;
  const session = await api('/session');
  const query = new URLSearchParams({ org, env, name }).toString();
  const sealed = hikyoSeal(unb64(session.transitKey), seed,
    { method, path: '/api/values', query, org, session: session.binding, epoch: session.epoch }, body);
  if (sealed.error) throw new Error(sealed.error);
  return api(`/values?${query}`, { method, headers: { 'Hikyo-Holder-Key': sealed.header }, ...(method === 'POST' && { body }) });
}

// ---- what the app may ask for: a closed table, no URLs, no raw crypto, no key export ----

const OPS = {
  open: p => ({ ask: `Show ${p.org} / ${p.env} / ${p.name} to the app?`, run: seed => send(seed, 'GET', p) }),
  write: p => ({ ask: `Change ${p.org} / ${p.env} / ${p.name} to “${p.value}”?`, always: true, run: seed => send(seed, 'POST', p, p.value) }),
};

function parse(p) {
  if (!Object.hasOwn(OPS, p.op)) throw new Error('not an operation the app may ask for');
  if (![p.org, p.env, p.name].every(x => IDENT.test(x ?? ''))) throw new Error('bad name');
  if (p.op === 'write' && (typeof p.value !== 'string' || p.value.length > 4096)) throw new Error('bad value');
  return OPS[p.op](p);
}

const reply = message => {
  const to = view === 'frame' ? parent : opener;
  if (to) to.postMessage({ via: view, ...message }, APP);
};

function status(text) {
  $('status').textContent = text ?? (unlocked() ? `Unlocked for ${state.scope}.` : 'Locked.');
}

function button(label, id, act) {
  const b = Object.assign(document.createElement('button'), { textContent: label, id });
  b.onclick = act;
  return b;
}

/** Shows one request on this origin and resolves to true only on a click here. */
function confirmHere(text) {
  $('request').textContent = text;
  return new Promise(done => {
    const end = ok => { $('actions').replaceChildren(); $('request').textContent = ''; done(ok); };
    $('actions').replaceChildren(button('Allow with passkey', 'allow', () => end(true)), button('Deny', 'deny', () => end(false)));
  });
}

async function answer(op, work) {
  try {
    const r = await work();
    reply({ op, ok: true, ...r });
    return r;
  } catch (e) {
    const error = `${e.name === 'Error' ? '' : e.name + ': '}${e.message}`;
    reply({ op, ok: false, error });
    status(`Failed: ${error}`);
    return { error };
  }
}

// ---- the frame: silent only inside the unlocked scope ----

if (view === 'frame') {
  const scope = `${params.org}/${params.env}`;
  const unlockButton = () => $('actions').replaceChildren(button(`Unlock here (${scope}, 15 minutes)`, 'unlock-here',
    () => answer('unlock', async () => { setUnlocked(await unwrap(), scope); return { note: `PRF in the iframe; scope ${scope}` }; })));
  unlockButton();
  status();
  addEventListener('message', e => {
    if (e.origin === location.origin && e.data.seed) { setUnlocked(e.data.seed, e.data.scope); return; } // from our own popup
    if (e.origin !== APP || e.source !== parent) return;
    const m = e.data;
    if (m?.op === 'lock') { lock(); status(); reply({ op: 'lock', ok: true }); return; }
    answer(String(m?.op), async () => {
      const op = parse(m);
      if (!unlocked()) throw new Error('locked');
      if (op.always || `${m.org}/${m.env}` !== state.scope) {
        if (params.confirm !== 'inline') throw new Error('needs confirmation in a key-origin window');
        const ok = await confirmHere(op.ask); // only to show that a framed confirmation can be clickjacked
        unlockButton();
        if (!ok) throw new Error('denied');
      }
      state.idleUntil = Date.now() + IDLE;
      return { value: (await op.run(state.seed)).value };
    });
  });
} else {
  // ---- a top-level page: popup or redirect. One request, one passkey prompt. ----
  const text = {
    enrol: 'Set up this browser: create a passkey for Hikyo keys and store a wrapped seed.',
    unlock: `Unlock ${params.org} / ${params.env} for 15 minutes? The app can open any value there without asking again.`,
  };
  await answer(params.op, async () => {
    const op = text[params.op] ? { ask: text[params.op] } : parse(params);
    if (![params.org, params.env ?? 'x'].every(x => IDENT.test(x ?? ''))) throw new Error('bad name');
    if (!await confirmHere(op.ask)) throw new Error('denied');
    if (params.op === 'enrol') return { note: await enrol(params.org) };
    const seed = await unwrap();
    if (params.op === 'unlock') {
      const scope = `${params.org}/${params.env}`;
      // Our frame is a sibling of this window. targetOrigin makes the browser drop the message for any other origin,
      // so an app that swaps the frame gets nothing. BroadcastChannel does not work here: WebKit partitions it.
      for (let i = 0; i < (opener?.frames.length ?? 0); i++) opener.frames[i].postMessage({ seed, scope }, location.origin);
      return { note: `PRF in a key-origin window; scope ${scope} handed to the frame` };
    }
    return { value: (await op.run(seed)).value };
  }).then(r => {
    if (view === 'popup') { if (!r.error && !params.stay) close(); return; }
    // After a redirect the value is shown here. Only the outcome goes back, never the value.
    status(r.error ? `Failed: ${r.error}` : `Value: ${r.value ?? r.note}`);
    $('actions').replaceChildren(button('Back to the app', 'back', () => location.assign(`${APP}/${token && '?auth=bearer'}#${r.error ? 'FAIL' : 'PASS'} ${params.op}`)));
  });
}
document.body.dataset.ready = '1';
