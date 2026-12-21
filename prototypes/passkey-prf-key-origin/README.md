# THROWAWAY PROTOTYPE: passkey PRF on a separate key origin

Answers [Prototype: passkey PRF on a separate key origin](https://github.com/Hikyo-Org/Hikyo/issues/1614). Never merge this. Nothing here is production code.

One loopback process plays the app origin (`app.hikyo.localhost`), the key origin (`keys.app.hikyo.localhost`, its own RP ID; the `keys.<instance host>` shape decided in IR4) and a mock API. The key origin creates a passkey, wraps a random seed under its PRF output, and builds, seals and sends API requests itself. Sealing runs in a Go WASM module (standard library `crypto/hpke`, `MLKEM768-X25519`).

## Test script for the owner (about 8 minutes)

You need Go 1.27.5 and Touch ID. Nothing is installed, no certificate is needed, and the server listens on `127.0.0.1` only.

**Start**, from any Hikyo checkout:

```sh
git fetch origin prototype/passkey-prf-key-origin
git worktree add --detach ../hikyo-prf-test origin/prototype/passkey-prf-key-origin
cd ../hikyo-prf-test/prototypes/passkey-prf-key-origin
go run .
```

Expect `ready` within a minute. Leave it running.

**Open** one URL per browser:

| Browser | URL |
| --- | --- |
| Safari | `http://app.hikyo.localhost:8614/?auth=bearer` |
| Chrome | `http://app.hikyo.localhost:8614/` |
| Firefox | `http://app.hikyo.localhost:8614/` |

**Do this in each browser, and finish one browser before you start the next.** Step 2 resets the server for that browser. Results appear in the table at the bottom of the page.

| # | Click | Expect |
| --- | --- | --- |
| 1 | **1. App asks for the key origin's passkey** | No system prompt. `PASS refused: SecurityError` |
| 2 | **2. Set up this browser**, then **Allow with passkey** in the window | A system prompt to save a passkey for `keys.app.hikyo.localhost`. Possibly a second prompt. Window closes. `popup: enrol PASS` |
| 3 | **3. Unlock acme/staging**, then **Allow with passkey** | One prompt. Window closes. `popup: unlock PASS`. The green frame says "Unlocked for acme/staging" |
| 4 | **4. Open a staging value** | No prompt. `frame: open PASS postgres://staging` |
| 5 | **5. Open a production value**, then **Allow with passkey** | One prompt. `popup: open PASS postgres://production` |
| 6 | **6. Change a staging value**, then **Allow with passkey** | One prompt. `popup: write PASS postgres://changed` |
| 7 | **7. Lock**, then **Unlock here** inside the green frame, then button 4 | One prompt. `frame: unlock PASS PRF in the iframe`, then `frame: open PASS` |
| 8 | **8. Open a production value (full-page redirect)**, **Allow with passkey**, **Back to the app** | One prompt. The key page shows the value. The app shows `redirect PASS open`, without the value |
| 9 | **Copy results** | Paste into the ticket |

**Fill in:**

| | Safari | Chrome | Firefox |
| --- | --- | --- | --- |
| Browser version | | | |
| 1 refused | | | |
| 2 enrol in window; how many prompts | | | |
| 3 unlock in window | | | |
| 4 silent read | | | |
| 5 confirmed read | | | |
| 6 confirmed write | | | |
| 7 unlock in the iframe | | | |
| 8 redirect | | | |
| Where the passkey was saved (iCloud Keychain, Google Password Manager, other) | | | |
| What the system prompt said | | | |
| Were the confirmations in 5 and 6 acceptable to use? | | | |

**How to read it.** Rows 1, 2, 3 and 5 decide SC6: if one fails in any of the three browsers, SC6 falls back. A missing PRF counts against SC6 only if the passkey was saved in iCloud Keychain, Google Password Manager or the store the browser offers by default. With a phone (QR code), a security key or another password manager, write that down and repeat steps 2 and 3 with the default store. Row 7 is a bonus: the recommended design never needs PRF inside the iframe.

**If Safari fails at step 2 or 3 before showing any passkey prompt**, it may dislike `*.localhost`, which says nothing about PRF. Stop the server, run `go run . -key-host localhost`, reload the same URL and repeat steps 2, 3 and 7. Ignore step 1 in that mode: an app under `localhost` may legally use the RP ID `localhost`.

**Clean up:** Ctrl-C, then from your checkout `git worktree remove ../hikyo-prf-test`. Delete the passkeys for `keys.app.hikyo.localhost` (user name "prototype key"), and for `localhost` if you used that mode, from Passwords and from Chrome's password manager if it saved one.

## Results (agent runs, 2026-12-21 and 2026-12-22, macOS 27.2.1)

Labels: **REAL** = a person at a real authenticator. **VIRTUAL** = the browser's own WebAuthn code with a virtual authenticator, headless, temporary profile. **DOCS** = documented only.

**No REAL result exists yet, in any browser.**

### PRF `get()` on the key origin's RP ID

| Browser | Popup | Cross-origin iframe with `allow` | Top-level redirect |
| --- | --- | --- | --- |
| Chrome 159.0.8154.113 (installed release) | VIRTUAL pass | VIRTUAL pass | VIRTUAL pass |
| Chromium 160.0.8195.19 (Playwright) | VIRTUAL pass | VIRTUAL pass | VIRTUAL pass |
| Firefox 159.0.1 (installed release) | VIRTUAL pass | VIRTUAL pass | VIRTUAL pass |
| Safari 27.2 | DOCS: supported | DOCS: `get()` supported, PRF passes through the same code | DOCS: supported |

Limits of VIRTUAL here:

- Firefox ran with its built-in software token and its macOS passkey support switched off. The token returns the salt itself as the PRF output. So this proves the web-facing plumbing, not a secret per passkey and not the macOS path a real user takes.
- Chromium gives every window its own virtual authenticator, and copying a passkey between them drops its PRF secret. So using one passkey across windows (enrol in a popup, then unlock in another popup or in the iframe) was seen only in Firefox.
- Neither shows what Touch ID, iCloud Keychain or Google Password Manager does, or what the user sees.
- Popup blockers are relaxed under automation.

### Everything else

These checks need no authenticator. "WebKit" is Playwright's WebKit 27.2 build, not Safari. It has no virtual authenticator, so its seed was a stub.

| Check | Chrome 159 | Firefox 159 | WebKit 27.2 |
| --- | --- | --- | --- |
| App origin `get()` for the key RP ID | `SecurityError` | `SecurityError` (loopback) | `SecurityError` |
| Same, when the key origin lists the app as a related origin (control) | **App got 32 PRF bytes** | Not testable (see below) | Guard gone: no `SecurityError` |
| `create()` in the iframe (only `get` delegated) | `NotAllowedError` | `NotAllowedError` | Not run. Refused in the Safari 27.2 source |
| Iframe without `allow` | `NotAllowedError` | `NotAllowedError` | Not run |
| Session cookie from key origin to API, `https`, `__Host-` | Sent | Sent | Sent |
| Same on `http://*.localhost` | Sent | Sent | Sent, although WebKit labels the request `cross-site`. **Not sent** in an earlier run with sibling hosts (`app.` and `keys.`) |
| Bearer bound to the key origin | Works | Works | Works |
| Popup and iframe share `localStorage` | Yes | Yes | Yes |
| Popup reaches iframe by `BroadcastChannel` | Yes | Yes | **No**, partitioned |
| Popup reaches iframe by `opener.frames[i].postMessage` | Yes | Yes | Yes |
| Go WASM under `script-src 'self' 'wasm-unsafe-eval'` | Runs | Runs | Runs |
| Hostile app hides a framed confirmation under a decoy | **Click confirmed it** | Same in Playwright Firefox 162 | **Click confirmed it** |

Firefox refuses all WebAuthn on a page with a certificate override, so its `https` rows say nothing about passkeys, including the related-origin control. Firefox has supported related origins since 152.

**Envelope binding** (decision 12). The runner took the request the browser had really sent, changed one thing and sent it again. Same outcome for Chrome, Firefox 159 and WebKit. Firefox ran this on loopback only, because over `https` it could not enrol:

| Change | API answer |
| --- | --- |
| Other query (including another org in it), method with body, or session | 403, not bound to this request |
| Same POST, other body (Chrome and Firefox only) | 403, not bound to this request |
| No envelope, or a raw key | 403 |
| Origin other than app or key | 403 |
| Server clock +31 s; +3 h | 403, outside window; 403, epoch expired |
| Exact replay within 30 s | **200**, the residual the ADR already accepts |

**Leak check:** in Chrome and Firefox, the PRF output from the in-frame unlock and the seed were searched for in every byte the server received and every message the app received, as raw bytes and in 4 text encodings. No hits, and control words that were sent were found. PRF outputs from the popup steps were not captured, so not searched for. This does **not** mean the seed stays off the server: it travels inside the encrypted envelope, and the server opens that on every request, as decisions 4 and 12 intend for the holder key.

**Focus:** Chromium refused WebAuthn in an unfocused window. The Firefox source has a similar check, and the WebKit source has one for `get()` only. One Firefox enrolment out of several runs failed this way in a new headless popup. The product must call `focus()` and offer a retry.

## Running the automation

```sh
go run .            # in one shell; add -tls for the https runs, -tls -ror for the control
PW=<path to playwright-core/index.js> node run.mjs chrome|chromium|firefox|webkit|pw-firefox [--tls] [--bearer] [--ror-control]
```

`--tls` serves `https://app.hikyo.example` with an in-memory certificate through the runner's own proxy. Nothing is resolved or trusted system-wide. Raw output is in [results](./results).

## What differs from production

- `http` on `*.localhost` for people, instead of `https` on a real domain. Real Safari on a real `https` domain is not covered by the owner script.
- The seed itself stands in for the holder key in the envelope. The seed is random here. In production it arrives by the KC7 transfer. The wrapped blob is in `localStorage`, not IndexedDB.
- The mock API checks an exact `Origin`. Hikyo's CSRF token is not modelled.
- In bearer mode the app hands over the token itself in the URL fragment. A real design hands over a one-time code.
- The key origin sends no `Cross-Origin-Opener-Policy`. The SPA's `same-origin-allow-popups` on the key origin's popup page would be expected to cut its `opener` and break the hand-over (from the header's rules, not run).
- `/debug/*` exists only for the runner.
