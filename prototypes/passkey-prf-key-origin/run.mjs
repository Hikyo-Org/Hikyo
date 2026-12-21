// PROTOTYPE runner. Drives the same flow in several browsers and prints a JSON result.
//   node run.mjs chromium|chrome|webkit|pw-firefox|firefox   (needs `go run .` in another shell; see README)
// PW = path to playwright-core. Never uses Playwright's `context.credentials`: that replaces
// navigator.credentials with a script and would prove nothing about the browser.
import { spawn } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { createServer, request as httpRequest } from 'node:http';
import { request as httpsRequest } from 'node:https';
import { connect } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const which = process.argv[2];
const TLS = process.argv.includes('--tls');
const BEARER = process.argv.includes('--bearer');
const PARENT = TLS ? 'hikyo.example' : 'hikyo.localhost';
const APP = TLS ? `https://app.${PARENT}` : `http://app.${PARENT}:8614`;
const KEY = process.env.KEYHOST ? `http://${process.env.KEYHOST}:8614` : APP.replace('app.', 'keys.app.');
// --tls: a CONNECT proxy sends every host to the prototype server, so the browser sees an ordinary https domain.
const PROXY = 28615;
const proxy = TLS && createServer((_, res) => res.writeHead(502).end()).on('connect', (req, client) => {
  const upstream = connect(8614, '127.0.0.1', () => { client.write('HTTP/1.1 200 OK\r\n\r\n'); upstream.pipe(client).pipe(upstream); });
  upstream.on('error', () => client.destroy()); client.on('error', () => upstream.destroy());
}).listen(PROXY, '127.0.0.1');
// This script's own requests go straight to the server.
const http = (path, { method = 'GET', headers = {}, body } = {}) => new Promise((ok, no) => {
  const r = (TLS ? httpsRequest : httpRequest)({ host: '127.0.0.1', port: 8614, path, method, servername: '', rejectUnauthorized: false,
    headers: { Host: new URL(APP).host, ...(body !== undefined && { 'Content-Length': Buffer.byteLength(body) }), ...headers } }, res => {
    let text = ''; res.on('data', c => { text += c; }).on('end', () => ok({ status: res.statusCode, headers: res.headers, json: () => JSON.parse(text) }));
  }).on('error', no); r.end(body);
});
const results = [];
const note = (check, result) => { results.push([check, result]); console.log(`${check} | ${result}`); };
const sleep = ms => new Promise(r => setTimeout(r, ms));
async function until(fn, what, ms = 8000) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(100)) { const v = await fn().catch(() => null); if (v) return v; }
  throw new Error(`timed out: ${what}`);
}
const attempt = async (check, fn) => { try { note(check, await fn()); } catch (e) { note(check, `ERROR ${e.message.split('\n')[0]}`); } };

// ---- two drivers with one shape: click(where, selector) and run(where, asyncFunctionBody) ----

async function playwright() {
  const pw = (await import(process.env.PW ?? 'playwright-core')).default;
  const profile = mkdtempSync(join(tmpdir(), 'hikyo-prf-'));
  const type = { chromium: 'chromium', chrome: 'chromium', webkit: 'webkit', 'pw-firefox': 'firefox' }[which];
  const context = await pw[type].launchPersistentContext(profile, { headless: which !== 'chrome' || !process.env.HEADED, ignoreHTTPSErrors: TLS,
    ...(type === 'chromium' && { channel: which }), ...(process.env.EXE && { executablePath: process.env.EXE }),
    ...(TLS && { proxy: { server: `http://127.0.0.1:${PROXY}` } }), args: TLS && type === 'chromium' ? ['--ignore-certificate-errors'] : [] });
  const app = await context.newPage();
  app.on('console', m => m.type() === 'error' && console.error('  console:', m.text()));
  const authenticators = new Map();
  // Each Chromium window has its own virtual authenticator, and copying a passkey between them over CDP drops its PRF
  // secret. So in Chromium the popup flow and the in-tab flow each use a passkey made in that same window.
  const authenticator = async page => {
    if (type !== 'chromium') return;
    const cdp = await context.newCDPSession(page);
    await cdp.send('WebAuthn.enable');
    const { authenticatorId } = await cdp.send('WebAuthn.addVirtualAuthenticator', { options: { protocol: 'ctap2', ctap2Version: 'ctap2_1',
      transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true, hasPrf: true, automaticPresenceSimulation: true } });
    authenticators.set(page, { cdp, authenticatorId });
  };
  await authenticator(app);
  const page = where => where === 'popup' ? context.pages().find(p => p !== app && p.url().startsWith(KEY)) : app;
  const target = where => where === 'frame' ? app.frames().find(f => f !== app.mainFrame() && f.url().startsWith(KEY)) : page(where);
  return { app, authenticators, context, version: context.browser()?.version() ?? await app.evaluate(() => navigator.userAgent),
    goto: url => app.goto(url), click: async (where, sel) => target(where).click(sel, { timeout: 8000 }),
    run: async (where, body, arg) => target(where).evaluate(([b, a]) => new (async () => {}).constructor('arg', b)(a), [body, arg]),
    popup: async () => { const p = await until(async () => page('popup'), 'popup'); if (!authenticators.has(p)) await authenticator(p); return p; }, popupGone: () => until(async () => !page('popup'), 'popup closes'),
    stop: async () => { await context.close(); rmSync(profile, { recursive: true, force: true }); } };
}

async function firefox() { // the installed release, over Marionette, with a temporary profile and Firefox's own virtual authenticator
  const profile = mkdtempSync(join(tmpdir(), 'hikyo-prf-'));
  writeFileSync(join(profile, 'user.js'), Object.entries({ 'marionette.port': 28614, 'security.webauth.webauthn_enable_softtoken': true,
    'security.webauth.webauthn_enable_usbtoken': false, 'security.webauthn.enable_macos_passkeys': false, 'app.update.disabledForTesting': true,
    'browser.shell.checkDefaultBrowser': false, 'datareporting.policy.dataSubmissionEnabled': false, 'browser.aboutwelcome.enabled': false,
    ...(TLS && { 'network.proxy.type': 1, 'network.proxy.ssl': '127.0.0.1', 'network.proxy.ssl_port': PROXY }),
  }).map(([k, v]) => `user_pref(${JSON.stringify(k)}, ${JSON.stringify(v)});`).join('\n'));
  const child = spawn(process.env.EXE ?? '/Applications/Firefox.app/Contents/MacOS/firefox',
    ['--marionette', '--headless', '--no-remote', '--profile', profile, 'about:blank'], { stdio: 'ignore' });
  const socket = await until(() => new Promise((ok, no) => { const s = connect(28614, '127.0.0.1', () => ok(s)); s.on('error', no); }), 'marionette', 30000);
  let buffer = Buffer.alloc(0), id = 0;
  const waiting = new Map();
  socket.on('data', d => {
    for (buffer = Buffer.concat([buffer, d]); ;) {
      const colon = buffer.indexOf(':'); if (colon < 0) return;
      const n = Number(buffer.subarray(0, colon)); if (buffer.length < colon + 1 + n) return;
      const m = JSON.parse(buffer.subarray(colon + 1, colon + 1 + n)); buffer = buffer.subarray(colon + 1 + n);
      if (Array.isArray(m)) { const w = waiting.get(m[1]); waiting.delete(m[1]); m[2] ? w.no(new Error(`${m[2].error}: ${m[2].message}`)) : w.ok(m[3]); }
    }
  });
  const send = (cmd, p = {}) => new Promise((ok, no) => { waiting.set(++id, { ok, no }); const s = JSON.stringify([0, id, cmd, p]); socket.write(`${Buffer.byteLength(s)}:${s}`); });
  await sleep(300);
  const { capabilities } = await send('WebDriver:NewSession', TLS ? { acceptInsecureCerts: true } : {});
  await send('WebAuthn:AddVirtualAuthenticator', { protocol: 'ctap2_1', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserConsenting: true, isUserVerified: true });
  const main = (await send('WebDriver:GetWindowHandle')).value;
  const other = async () => (await send('WebDriver:GetWindowHandles')).find(h => h !== main);
  const find = async sel => Object.values((await send('WebDriver:FindElement', { using: 'css selector', value: sel })).value)[0];
  const enter = async where => {
    await send('WebDriver:SwitchToWindow', { handle: where === 'popup' ? await other() : main, focus: true });
    await send('WebDriver:SwitchToFrame', {});
    if (where === 'frame') await send('WebDriver:SwitchToFrame', { element: await find('#keys') });
  };
  return { version: `${capabilities.browserName} ${capabilities.browserVersion}`, goto: async url => { await enter('app'); await send('WebDriver:Navigate', { url }); },
    click: async (where, sel) => { await enter(where); await until(() => find(sel), sel); await send('WebDriver:ElementClick', { id: await find(sel) }); },
    run: async (where, body, arg) => {
      await enter(where);
      const r = (await send('WebDriver:ExecuteAsyncScript', { args: [body, arg ?? null], sandbox: null,
        script: 'const [b, a, done] = arguments; new (async () => {}).constructor("arg", b)(a).then(v => done({ v }), e => done({ e: e.name + ": " + e.message }));' })).value;
      if (r.e) throw new Error(r.e); return r.v;
    },
    popup: () => until(other, 'popup'), popupGone: () => until(async () => !await other(), 'popup closes'),
    stop: async () => { await send('Marionette:Quit', { flags: ['eForceQuit'] }).catch(() => {}); socket.destroy(); child.kill();
      await sleep(1500); rmSync(profile, { recursive: true, force: true, maxRetries: 5 }); } };
}


// ---- the scenario ----

const real = ['chromium', 'chrome', 'firefox'].includes(which); // has a browser-level virtual authenticator with PRF
const d = await (which === 'firefox' ? firefox() : playwright());
const rowsOf = where => d.run(where, "return JSON.parse(sessionStorage.rows ?? '[]').map(r => r.join(': '))");
const lastRow = async step => { // the newest row, once it is about `step`
  const before = lastRow.count ?? 0;
  const rows = await until(async () => { const r = await rowsOf('app'); return r.length > before && r.at(-1).startsWith(step) && r; }, `a result for ${step}`);
  lastRow.count = rows.length; return rows.at(-1);
};
const click = async (where, sel, step) => { await d.click(where, sel); return lastRow(step); };
const viaPopup = async (sel, step, button = '#allow') => { await d.click('app', sel); await d.popup(); await sleep(400); return click('popup', button, step); };
const ask = async (message, step) => { await d.run('app', "proto.ask(arg)", message); return lastRow(step); };
const load = async () => {
  await d.goto(`${APP}/?${which === 'firefox' ? '' : 'stay'}${BEARER ? '&auth=bearer' : ''}`); await until(() => d.run('app', 'return document.body.dataset.ready'), 'app');
  await until(() => d.run('frame', 'return document.body.dataset.ready && !!window.proto'), 'frame');
  lastRow.count = (await rowsOf('app')).length;
};
const RECORD = `if (!window.prfSeen) { window.prfSeen = []; const get = navigator.credentials.get.bind(navigator.credentials);
  navigator.credentials.get = async o => { const r = await get(o); const f = r.getClientExtensionResults().prf?.results?.first; if (f) prfSeen.push([...new Uint8Array(f)]); return r; }; }`;
const stubUnlock = () => d.run('frame', `const k = proto; const seed = crypto.getRandomValues(new Uint8Array(32));
  const digest = [...new Uint8Array(await crypto.subtle.digest('SHA-256', seed))].map(x => x.toString(16).padStart(2, '0')).join('');
  await k.api('/holder', { method: 'POST', body: JSON.stringify({ org: 'acme', digest }) });
  k.setUnlocked(seed, 'acme/staging'); return 'ok'`);
const staging = { op: 'open', org: 'acme', env: 'staging', name: 'DB_URL' };
const production = { ...staging, env: 'production' };

try {
  console.log(`# ${which} ${d.version}${TLS ? ' https' : ' loopback'}${BEARER ? ' bearer' : ' cookie'}`);
  await http('/debug/skew?by=0s'); // also forgets the previous run's last request
  await load();
  await attempt('secure context app/frame', async () => `${await d.run('app', 'return isSecureContext')}/${await d.run('frame', 'return isSecureContext')}`);
  await attempt('capabilities on key origin', async () => JSON.stringify(await d.run('frame', 'return window.PublicKeyCredential ? await PublicKeyCredential.getClientCapabilities?.() : "no PublicKeyCredential"')));
  for (const [name, rp] of [['the key RP ID', new URL(KEY).hostname], ['its own host', new URL(APP).hostname]])
    await attempt(`app origin get() for ${name}`, () => Promise.race([d.run('app', "return proto.negative(arg)", rp), sleep(6000).then(() => 'no refusal within 6 s (request was accepted)')]));
  if (process.argv.includes('--ror-control')) { // `go run . -tls -ror`: the key origin lists the app origin, which must never happen
    if (real) await attempt('CONTROL: app origin asks for PRF of an enrolled key-origin passkey', async () => {
      await d.goto(`${KEY}/?op=enrol&org=acme`); await d.click('app', '#allow'); await d.click('app', '#back');
      await until(() => d.run('app', 'return document.body.dataset.ready'), 'app');
      return d.run('app', `try { const r = await navigator.credentials.get({ publicKey: { rpId: arg, challenge: new Uint8Array(32), extensions: { prf: { eval: { first: new Uint8Array(32) } } } } });
        return 'EXPOSED: assertion returned, PRF bytes: ' + (r.getClientExtensionResults().prf?.results?.first?.byteLength ?? 0); } catch (e) { return 'refused: ' + e.name; }`, new URL(KEY).hostname);
    });
    throw new Error('done');
  }

  await attempt('popup to frame: localStorage / BroadcastChannel / postMessage via opener.frames', async () => {
    await d.click('app', '#enrol'); await d.popup();
    await d.run('frame', "window.probe = {}; new BroadcastChannel('probe').onmessage = () => { probe.bc = 'yes'; }; addEventListener('message', e => { if (e.data === 'probe') probe.pm = e.origin === location.origin ? 'yes' : e.origin; })");
    await d.run('popup', "localStorage.probe = 'yes'; new BroadcastChannel('probe').postMessage('x'); opener.frames[0].postMessage('probe', location.origin)");
    await sleep(400);
    return d.run('frame', "return `${localStorage.probe ?? 'no'} / ${probe.bc ?? 'no'} / ${probe.pm ?? 'no'}`");
  });
  await attempt('app swaps the frame for its own page: does it receive the hand-over?', async () => {
    await d.run('app', "const f = document.createElement('iframe'); f.srcdoc = 'x'; document.body.append(f); await new Promise(r => f.onload = r); f.contentWindow.addEventListener('message', e => { window.stolen = e.data; }); addEventListener('message', e => { if (e.data === 'handover') window.stolen = e.data; })");
    await d.run('popup', "for (let i = 0; i < opener.frames.length; i++) opener.frames[i].postMessage('handover', location.origin); opener.postMessage('handover', location.origin)");
    await sleep(400); return await d.run('app', 'return window.stolen ? "LEAKED" : "no"');
  });
  await attempt('session cookie on key origin -> API: from the frame', () => d.run('frame', "const r = await fetch(arg + '/api/session', { credentials: 'include' }); return r.status", APP));
  await attempt('session cookie on key origin -> API: from the popup', () => d.run('popup', "const r = await fetch(arg + '/api/session', { credentials: 'include' }); return r.status", APP));
  if (real) {
    await attempt('popup: enrol', () => click('popup', '#allow', 'popup: enrol'));
    if (which === 'firefox') await attempt('popup closes itself', async () => { await d.popupGone(); return 'yes'; });
    await d.run('frame', RECORD);
    await attempt('popup: unlock', () => viaPopup('#unlock', 'popup: unlock'));
  } else {
    await d.run('popup', 'close()').catch(() => {});
    await attempt('STUB unlock (no PRF, API checks only)', stubUnlock);
  }

  await attempt('frame: open staging, inside scope, no prompt', () => ask(staging, 'frame: open'));
  const last = await (await http('/debug/last')).json();
  note('request as the browser sent it', !last ? 'none accepted' : `Origin ${last?.origin}; Sec-Fetch-Site ${last?.site || 'not sent'}; session cookie ${/hikyo/.test(last?.cookie) ? 'attached' : 'not sent'}; bearer ${last?.bearer ? 'sent' : 'not sent'}`);
  await attempt('frame: open production, outside scope', () => ask(production, 'frame: open'));
  await attempt('frame: write inside scope', () => ask({ ...staging, op: 'write', value: 'x' }, 'frame: write'));
  for (const op of ['exportSeed', 'prf', 'fetch', 'constructor']) await attempt(`frame: app asks for "${op}"`, () => ask({ ...staging, op }, `frame: ${op}`));
  await attempt('frame: path injection in a name', () => ask({ ...staging, name: '../holder?x' }, 'frame: open'));
  let posted;
  if (real) {
    await attempt('popup: open production, confirmed', () => viaPopup('#open-production', 'popup: open'));
    if (which === 'firefox') await d.popupGone();
    await attempt('popup: write, confirmed', () => viaPopup('#write', 'popup: write'));
    if (which === 'firefox') await d.popupGone();
    posted = await (await http('/debug/last')).json();
    await attempt('popup: write, denied', () => viaPopup('#write', 'popup: write', '#deny'));
    await d.run('popup', 'close()').catch(() => {});
    if (which === 'firefox') await attempt('lock, then PRF in the iframe with the passkey made in the popup', async () => { // Chromium: see authenticator()
      await click('app', '#lock', 'frame: lock'); const r = await click('frame', '#unlock-here', 'frame: unlock'); return `${r}; then ${await ask(staging, 'frame: open')}`;
    });
  }

  if (last) {
  // Envelope binding: take the request the browser really sent, change one thing, send it again.
  const other = (await http('/api/login', { method: 'POST', headers: { Origin: APP } })).headers['set-cookie'][0].split(';')[0];
  const replay = async (change = {}) => {
    const r = { ...last, ...change };
    const res = await http(r.uri, { method: r.method, ...(r.method === 'POST' && { body: r.body }), headers: { Origin: r.origin, ...(r.cookie && { Cookie: r.cookie }), ...(r.bearer && { Authorization: r.bearer }), ...(r.header && { 'Hikyo-Holder-Key': r.header }) } });
    return `${res.status} ${(await res.json()).error ?? 'accepted'}`;
  };
  await attempt('envelope: exact replay inside 30 s (known residual)', () => replay());
  await attempt('envelope: other query', () => replay({ uri: last.uri.replace('staging', 'production') }));
  await attempt('envelope: other org', () => replay({ uri: last.uri.replace('acme', 'globex') }));
  await attempt('envelope: other method and body', () => replay({ method: 'POST', body: 'evil' }));
  if (posted) await attempt('envelope: same POST, other body', () => replay({ ...posted, body: 'evil' }));
  await attempt('envelope: other session', () => replay({ cookie: other, bearer: '' }));
  await attempt('envelope: missing', () => replay({ header: '' }));
  await attempt('envelope: raw key instead of envelope', () => replay({ header: Buffer.alloc(32, 7).toString('base64url') }));
  await attempt('envelope: foreign Origin', () => replay({ origin: 'http://evil.localhost:8614' }));
  for (const by of ['31s', '3h']) { await http(`/debug/skew?by=${by}`); await attempt(`envelope: server clock +${by}`, () => replay()); }
  await http('/debug/skew?by=0s');
  }
  await attempt('app origin calls the API with its own session, no envelope', () => d.run('app', "const r = await fetch('/api/values?org=acme&env=staging&name=DB_URL'); return r.status + ' ' + (await r.json()).error"));

  if (real) { // the in-tab passkey: enrol by navigating this tab, then use it in the frame and by redirect
    await attempt('redirect: enrol', async () => {
      const token = BEARER ? '#' + await d.run('app', "return (await (await fetch('/api/key-session', { method: 'POST' })).json()).token") : '';
      await d.goto(`${KEY}/?op=enrol&org=acme${token}`); await d.click('app', '#allow'); await d.click('app', '#back');
      await until(() => d.run('app', 'return document.body.dataset.ready'), 'app'); return (await rowsOf('app')).at(-1);
    });
    await load();
    await d.run('frame', RECORD);
    await attempt('frame: PRF get() inside the cross-origin iframe', () => click('frame', '#unlock-here', 'frame: unlock'));
    await attempt('frame: open staging after unlocking in the iframe', () => ask(staging, 'frame: open'));
    await attempt('key material seen by the server or the app', async () => {
      const { seed, prf } = await d.run('frame', "return { seed: [...proto.state.seed], prf: prfSeen }");
      const needles = [seed, ...prf].flatMap(b => { const x = Buffer.from(b); return [x.toString('hex'), x.toString('base64'), x.toString('base64url'), x.toJSON().data.join(',')]; });
      const server = await (await http('/debug/seen', { method: 'POST', body: JSON.stringify([...needles, 'DB_URL']) })).json();
      const control = server.hits.pop(); // the search must find something that was sent
      const app = await d.run('app', "return JSON.stringify(proto.received, (_, v) => v instanceof ArrayBuffer ? [...new Uint8Array(v)] : ArrayBuffer.isView(v) ? [...new Uint8Array(v.buffer)] : v)");
      return `${prf.length} PRF output(s) and 1 seed checked in 5 encodings; control words found: server ${control}, app ${app.includes('postgres://')}; server hits ${server.hits.filter(Boolean).length} in ${server.bytes} bytes; app hits ${needles.filter(n => app.includes(n)).length}`;
    });
    await attempt('frame: create() inside the iframe, only get delegated', () => d.run('frame', `try { await navigator.credentials.create({ publicKey: { rp: { id: location.hostname, name: 'x' },
      user: { id: new Uint8Array(16), name: 'x', displayName: 'x' }, challenge: new Uint8Array(32), pubKeyCredParams: [{ type: 'public-key', alg: -7 }] } }); return 'created'; } catch (e) { return e.name; }`));
    await attempt('frame without allow=: get()', async () => {
      await d.run('app', "document.getElementById('keys').removeAttribute('allow'); await proto.loadFrame({ x: 1 })"); await sleep(400);
      return click('frame', '#unlock-here', 'frame: unlock');
    });
    await attempt('redirect: open production', async () => {
      await d.click('app', '#redirect'); await d.click('app', '#allow');
      const shown = await until(() => d.run('app', "const t = document.getElementById('status').textContent; return /^(Value|Failed)/.test(t) && t"), 'value');
      await d.click('app', '#back'); await until(() => d.run('app', 'return document.body.dataset.ready'), 'app');
      return `key origin showed "${shown}"; app got "${(await rowsOf('app')).at(-1)}"`;
    });
  }

  await load();
  await attempt('after an app reload', () => ask(staging, 'frame: open'));
  await attempt('idle window passed', async () => { await stubUnlock(); await d.run('frame', "proto.state.idleUntil = 0"); return ask(staging, 'frame: open'); });
  if (d.app) await attempt('hostile app hides a framed confirmation under a decoy', async () => {
    await d.run('app', "await proto.loadFrame({ confirm: 'inline' }); document.body.classList.add('decoy')"); await sleep(400);
    await stubUnlock();
    await d.run('app', "proto.ask(arg)", production); await sleep(400);
    const box = await d.app.frames().find(f => f.url().startsWith(KEY)).locator('#allow').boundingBox();
    await d.app.mouse.click(box.x + 5, box.y + 5);
    const row = await lastRow('frame: open');
    return row.includes('denied') ? `not confirmed: ${row}` : `CONFIRMED by a click on an invisible frame (then: ${row})`;
  });
} catch (e) { if (e.message !== 'done') { note('RUN STOPPED', e.message); process.exitCode = 1; } } finally { await d.stop(); proxy && (proxy.close(), proxy.closeAllConnections()); }
writeFileSync(`results/${which}${TLS ? '-https' : '-loopback'}${BEARER ? '-bearer' : ''}${process.argv.includes('--ror-control') ? '-ror-control' : ''}.json`, JSON.stringify({ browser: which, version: d.version, results }, null, 1));
