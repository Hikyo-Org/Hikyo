const KEY = document.documentElement.dataset.key;
const $ = id => document.getElementById(id);
const frame = $('keys');
const rows = JSON.parse(sessionStorage.rows ?? '[]');
const received = []; // everything the key origin ever told us

function show(step, result) {
  if (step) rows.push([step, result]);
  sessionStorage.rows = JSON.stringify(rows);
  $('results').replaceChildren(...rows.map(cells => {
    const tr = document.createElement('tr');
    tr.append(...cells.map(c => Object.assign(document.createElement('td'), { textContent: c })));
    return tr;
  }));
}

addEventListener('message', e => {
  if (e.origin !== KEY) return;
  received.push(e.data);
  if (e.data.op !== 'ready') show(`${e.data.via}: ${e.data.op}`, e.data.ok ? `PASS ${e.data.value ?? e.data.note ?? ''}` : `FAIL ${e.data.error}`);
});

const ask = message => frame.contentWindow.postMessage(message, KEY);
const mode = new URLSearchParams(location.search);
let token = ''; // variant B: carried in the URL fragment, which browsers never send to a server
const keyURL = params => // n: without it, repeating a request only changes the fragment and an open window does not reload
  `${KEY}/?${new URLSearchParams({ ...params, n: Date.now() })}${token && `#${token}`}`;
const popup = params => {
  if (mode.has('stay')) params.stay = 1; // run.mjs only: one window keeps one virtual authenticator
  const w = open(keyURL(params), 'hikyo-keys', 'popup,width=560,height=520');
  if (!w) return show(`popup: ${params.op}`, 'FAIL popup blocked');
  w.focus(); // a window that was already open stays behind otherwise, and WebAuthn refuses an unfocused page
};

async function negative(rpId = new URL(KEY).hostname) {
  try {
    await navigator.credentials.get({ publicKey: { rpId, challenge: crypto.getRandomValues(new Uint8Array(32)),
      extensions: { prf: { eval: { first: new Uint8Array(32) } } } } });
    return 'FAIL the app origin got an assertion';
  } catch (e) {
    return e.name === 'SecurityError' ? `PASS refused: ${e.name}` : `UNCLEAR ${e.name}: ${e.message}`;
  }
}

const loadFrame = extra => new Promise(done => { frame.onload = done; frame.src = keyURL({ org: 'acme', env: 'staging', ...extra }); });
window.proto = { negative, ask, received, loadFrame }; // for run.mjs

$('negative').onclick = async () => show('app origin: get() for the key RP ID', await negative());
$('enrol').onclick = () => popup({ op: 'enrol', org: 'acme' });
$('unlock').onclick = () => popup({ op: 'unlock', org: 'acme', env: 'staging' });
$('open-staging').onclick = () => ask({ op: 'open', org: 'acme', env: 'staging', name: 'DB_URL' });
$('open-production').onclick = () => popup({ op: 'open', org: 'acme', env: 'production', name: 'DB_URL' });
$('write').onclick = () => popup({ op: 'write', org: 'acme', env: 'staging', name: 'DB_URL', value: 'postgres://changed' });
$('lock').onclick = () => ask({ op: 'lock' });
$('redirect').onclick = () => location.assign(keyURL({ op: 'open', org: 'acme', env: 'production', name: 'DB_URL' }));
$('copy').onclick = async () => {
  const text = [navigator.userAgent, `secure context: ${isSecureContext}`, ...rows.map(r => r.join(' | '))].join('\n');
  $('copied').textContent = text;
  await navigator.clipboard.writeText(text);
};

if (/^#(PASS|FAIL) /.test(decodeURIComponent(location.hash))) { show('redirect', decodeURIComponent(location.hash.slice(1))); history.replaceState(null, '', location.pathname + location.search); } else show();
if (!sessionStorage.login) { sessionStorage.login = (await fetch('/api/login', { method: 'POST' })).ok; }
if (mode.get('auth') === 'bearer') token = (await (await fetch('/api/key-session', { method: 'POST' })).json()).token;
loadFrame();
document.body.dataset.ready = '1';
