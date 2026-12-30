import type { Response } from 'undici';
import { chromium, expect, type CDPSession, type Page } from '@playwright/test';
import { z } from 'zod';

import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { createHash, X509Certificate } from 'node:crypto';
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { request as httpRequest } from 'node:http';
import { createServer as createHttpsServer, type Server } from 'node:https';
import { connect } from 'node:net';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { fileURLToPath } from 'node:url';

import { zLoginResult } from '@hikyo/zod';

// api.ts imports this module back; safe because it reads BASE_URL/ADMIN only inside functions.
import { browserApi } from './api.ts';
import { seedTenant, totpCode } from './seed.ts';
import { startMailSink } from './mail.ts';
import { prepareRotationPostgres } from './rotation-postgres.ts';
import { captureOutput, serverLogName } from './server-output.ts';
import { SECURITY_SEEDED, seedSecurityTenant, type SecuritySeed } from '../security/seed.ts';
import { instanceFetch as fetch, SERVING_HOST, trustInstanceCertificate } from './instance-fetch.ts';

/**
 * TWO real Hikyo instances for the flow suite.
 *
 * The flows run against the GO BINARY serving the embedded SPA, never against
 * a Vite dev server. That is not fussiness: the serving rules, the CSP, the
 * `__Host-` cookies, the CORS echo and the CSRF contract are all part of what
 * the flows are there to prove, and a dev server implements none of them.
 *
 * Both instances are `--dev` zero-config sqlite ones in fresh temp directories,
 * bootstrapped exactly the way an operator does it, `hikyo admin create` on the
 * host, then the credential established with the authority it minted. No seeded
 * password, no fixture user inserted behind the API's back, and no assurance
 * handed out that was not demonstrated: every instance-scope surface is
 * MFA-mandatory, so a password-only session could not open the remotes page at
 * all.
 *
 * ## Why two hosts and not two ports
 *
 * A(viewing) is `http://localhost:PORT_A` and B(serving) is
 * `http://serving.localhost:PORT_B`, and the differing HOSTNAME is load-bearing:
 * cookies are not partitioned by port, so two instances on one hostname would
 * share `__Host-hikyo` and B's login would silently destroy A's session. Two
 * loopback names are two cookie jars, two origins, and a real cross-origin arc.
 *
 * Both names are valid WebAuthn relying-party IDs. Chromium resolves .localhost
 * locally; instanceFetch maps the serving name to loopback for Node requests.
 * This keeps the cookie jars separate without external DNS or an IP origin.
 *
 * ## Why the browser leg is http (decision, #71)
 *
 * `service.CanonicalOrigin` accepts http so a loopback ORIGIN is representable
 * as an allowlist entry, while `remotefetch.ValidateRemoteURL` refuses plaintext
 * so a REMOTE URL never is. That asymmetry is deliberate in the product and the
 * harness leans on it: what the browser leg proves, popup on the remote's
 * origin, CORS, `noopener` + BroadcastChannel, header-borne bearer, the kill
 * switch, is ORIGIN-shaped, not pin-shaped, so http loopback exercises it
 * honestly and no certificate exception is needed anywhere. The pinned TLS half
 * is proven where it belongs, in `internal/isolation/two_instance_test.go`,
 * against two real routers over real TLS.
 *
 * The one seam that falls out of that decision is `repointRemoteAtB` below: an
 * entry can only be CREATED over https (correctly), so it is created through the
 * real API against a pinned TLS front that proxies B's own directory, and then
 * repointed at B's loopback http origin for the browser leg. The credential is
 * really sealed, the snapshot is really B's, and the card lands in the
 * `unreachable, last known` state, which is itself one of the states the
 * directory card owes a human.
 */

/*
 * ## Why the default ports sit below 32768
 *
 * Linux hands ephemeral (client-side and port-0) sockets out of 32768-60999.
 * The former defaults, 45789-45795, were inside that range, so on a shared CI
 * runner any transient socket (a CDP connection, the other instance's own
 * outbound request, an OS-assigned IdP listener) could own 45790 at the moment
 * the serving instance tried to bind it: "listen tcp 127.0.0.1:45790: bind:
 * address already in use", one shard in run 35090397434. Defaults below the
 * ephemeral floor cannot collide with anything the kernel assigns; the
 * HIKYO_E2E_PORT* variables still override them for local parallel sessions.
 */
const HOST = 'localhost';
const PORT = Number(process.env['HIKYO_E2E_PORT'] ?? 28789);
export const BASE_URL = `http://${HOST}:${PORT}`;

/** The serving instance: a different loopback NAME, hence a different origin. */
export const HOST_B = SERVING_HOST;
const PORT_B = Number(process.env['HIKYO_E2E_PORT_B'] ?? 28790);
export const BASE_URL_B = `http://${HOST_B}:${PORT_B}`;

/** The TLS front that exists only so `remote add` can be performed for real. */
const PORT_TLS = Number(process.env['HIKYO_E2E_PORT_TLS'] ?? 28791);

/** Browser-drivable fake provider. Let the OS avoid unrelated fixed-port collisions by default. */
const PORT_OIDC = Number(process.env['HIKYO_E2E_PORT_OIDC'] ?? 0);

/** Operational listeners stay loopback-only and isolated from both browser origins. */
const PORT_OPERATIONAL = Number(process.env['HIKYO_E2E_PORT_OPERATIONAL'] ?? 28793);
const PORT_OPERATIONAL_B = Number(process.env['HIKYO_E2E_PORT_OPERATIONAL_B'] ?? 28794);
const PORT_PEER = Number(process.env['HIKYO_E2E_PORT_PEER'] ?? 28795);
const PORT_OPERATIONAL_PEER = Number(process.env['HIKYO_E2E_PORT_OPERATIONAL_PEER'] ?? 28796);
export const OIDC_PROVIDER = { slug: 'e2e-oidc', displayName: 'E2E Identity Provider' };

/**
 * A SECOND fake IdP on its own port, and therefore its own byte-distinct
 * issuer, that the fixture starts but configures NO provider for (#499). The
 * instance-admin flow drives the WebUI itself to configure a provider against
 * it, verify it is advertised on the sign-in page, then disable and delete it.
 *
 * A second issuer is not optional: `oidc_providers_issuer_enabled` allows at
 * most one ENABLED provider per (kind, issuer), so a second enabled provider on
 * `OIDC_PROVIDER`'s issuer would collide, and the admin session is linked
 * through that provider, so this flow must not touch it.
 */
const PORT_OIDC2 = Number(process.env['HIKYO_E2E_PORT_OIDC2'] ?? 0);
const WEBUI_OIDC_STATE = fileURLToPath(new URL('../.auth/webui-oidc.json', import.meta.url));
export const WEBUI_OIDC = {
  slug: 'e2e-webui-oidc',
  displayName: 'WebUI Identity Provider',
  get issuer(): string {
    return readWebuiOIDCIssuer();
  },
};

/** The name the viewing instance knows the serving instance by. */
export const REMOTE_NAME = 'peer-b';

/** The bootstrap administrator every flow signs in as, on both instances. */
export const ADMIN = {
  username: 'e2e-admin',
  displayName: 'End To End',
  password: 'correct horse battery staple e2e',
} as const;

const repoRoot = fileURLToPath(new URL('../../..', import.meta.url));

/**
 * STORAGE_STATE is a signed-in browser context for BOTH instances, minted once
 * for the whole run.
 *
 * Signing in is the login flow's subject; every other flow starts from a
 * session, which is also how a real browser works, and it keeps the suite's
 * spend against each instance's pre-auth allowance proportional to what is
 * actually being tested rather than to how many tests there are.
 */
export const STORAGE_STATE = fileURLToPath(new URL('../.auth/state.json', import.meta.url));

/**
 * SEEDED is the fixture tenant the reveal flow addresses, written by global
 * setup and read by the flow. A file rather than a module export because
 * Playwright runs setup and the workers in separate processes.
 */
export const SEEDED = fileURLToPath(new URL('../.auth/seed.json', import.meta.url));

/**
 * PASSKEY is the virtual authenticator credential the shared session enrolled.
 *
 * It exists so that NO TEST ever enrols one. Passkey enrolment is an
 * account-security mutation: it advances the principal's session generation
 * and deletes every other session that principal holds, so a flow that
 * enrolled would silently invalidate the shared session every other flow in
 * the suite is using, and the suite has exactly one principal per instance.
 * Enrolling once, here, and handing the credential to each test's virtual
 * authenticator keeps the ceremonies real without any flow mutating the
 * account.
 */
const PASSKEY = fileURLToPath(new URL('../.auth/passkey.json', import.meta.url));

/** One authenticator contract for setup and every passkey-bearing flow page. */
const VIRTUAL_AUTHENTICATOR = Object.freeze({
  protocol: 'ctap2',
  transport: 'internal',
  hasResidentKey: true,
  hasUserVerification: true,
  isUserVerified: true,
  automaticPresenceSimulation: true,
});

async function addVirtualAuthenticator(session: CDPSession): Promise<string> {
  const { authenticatorId } = await session.send('WebAuthn.addVirtualAuthenticator', {
    options: VIRTUAL_AUTHENTICATOR,
  });
  return authenticatorId;
}

type Instance = {
  proc: ChildProcess;
  dir: string;
  binary: string;
  base: string;
  operationalBase: string;
  host: string;
  cookies: Cookie[];
  profile: InstanceProfile;
  environment: NodeJS.ProcessEnv;
  /** Set before a deliberate kill so the death-report handler stays quiet. */
  expectedExit?: boolean;
  /** Resolves once the child's stdio has drained and its server log is closed. */
  logClosed: Promise<void>;
};

/**
 * The half of an instance a raw authenticated call needs: where to send it, the
 * host its cookies belong to, and the jar itself. Narrower than `Instance` so a
 * WORKER, which never holds the setup process's child processes, can sign in
 * against a running instance by URL alone.
 */
type Jar = {
  base: string;
  host: string;
  cookies: Cookie[];
};

type Cookie = {
  name: string;
  value: string;
  domain: string;
  path: string;
  expires: number;
  httpOnly: boolean;
  secure: boolean;
  sameSite: 'Strict' | 'Lax';
};

let instances: Instance[] = [];

/** A killed child normally closes within milliseconds; a hang must not stall teardown. */
async function logsClosed(list: readonly Instance[]): Promise<void> {
  await Promise.race([
    Promise.all(list.map((instance) => instance.logClosed)),
    new Promise((resolve) => setTimeout(resolve, 10_000).unref()),
  ]);
}
let mailSink: Awaited<ReturnType<typeof startMailSink>> | null = null;
let tlsFront: Server | null = null;
let oidcProcess: ChildProcess | null = null;
let oidcProcess2: ChildProcess | null = null;
let webuiOIDCIssuerFile: string | null = null;

function run(command: string, args: string[], options: { cwd: string; env?: NodeJS.ProcessEnv; inheritEnv?: boolean }) {
  if (options.inheritEnv === false && options.env === undefined) {
    throw new Error('a non-inheriting fixture command requires an explicit environment');
  }
  const result = spawnSync(command, args, {
    cwd: options.cwd,
    env: options.inheritEnv === false ? options.env : { ...process.env, ...options.env },
    encoding: 'utf8',
  });
  if (result.status !== 0) {
    throw new Error(
      `${command} ${args.join(' ')} failed (${result.status}):\n${result.stdout}\n${result.stderr}`,
    );
  }
  return result;
}

/** Validate the issuer emitted after binding, including OS-assigned port zero. */
export function idpIssuerMatchesRequestedPort(issuer: string, requestedPort: number): boolean {
  try {
    const parsed = new URL(issuer);
    const actualPort = Number(parsed.port);
    return (
      parsed.protocol === 'http:' &&
      parsed.hostname === '127.0.0.1' &&
      parsed.username === '' &&
      parsed.password === '' &&
      parsed.pathname === '/' &&
      parsed.search === '' &&
      parsed.hash === '' &&
      Number.isInteger(actualPort) &&
      actualPort >= 1 &&
      actualPort <= 65_535 &&
      (requestedPort === 0 || actualPort === requestedPort)
    );
  } catch {
    return false;
  }
}

/** Build and start one test-only IdP on `port` and wait for its issuer line. */
async function spawnIdP(
  dir: string,
  port: number,
  redirects: readonly string[],
): Promise<{ proc: ChildProcess; issuer: string }> {
  if (port !== 0 && (await portTaken('127.0.0.1', port))) {
    throw new Error(`something is already listening on 127.0.0.1:${String(port)}`);
  }
  const prebuiltBinary = process.env.HIKYO_E2E_OIDC_BINARY;
  const binary = prebuiltBinary ?? join(dir, `oidctest-idp-${String(port)}`);
  if (prebuiltBinary !== undefined) {
    if (!existsSync(prebuiltBinary)) {
      throw new Error(`HIKYO_E2E_OIDC_BINARY does not exist: ${prebuiltBinary}`);
    }
  } else {
    run('go', ['build', '-o', binary, './internal/oidctest/cmd'], { cwd: repoRoot });
  }
  // Every token asserts a provider-verified address (#598), so a sign-up
  // through the registration door (#607) is admitted; the address is never
  // stored and never a linking key, so sign-in is unaffected.
  const args = [
    '-listen', `127.0.0.1:${String(port)}`, '-amr', 'mfa,otp',
    '-claims', JSON.stringify({ email: 'e2e-signup@hikyo.test', email_verified: true }),
  ];
  for (const redirect of redirects) {
    args.push('-redirect-uri', redirect);
  }
  const proc = spawn(binary, args, { cwd: repoRoot, stdio: ['ignore', 'pipe', 'pipe'] });
  const issuer = await new Promise<string>((resolve, reject) => {
    let stdout = '';
    let stderr = '';
    const deadline = setTimeout(() => {
      // Kill the child here: the caller assigns the process global only AFTER
      // a successful start, so a timed-out child teardown could never reach
      // would otherwise hold its port for every later run.
      proc.kill('SIGKILL');
      reject(new Error('the fake OIDC provider did not start'));
    }, 10_000);
    proc.stderr?.on('data', (chunk: Buffer) => {
      stderr += chunk.toString();
    });
    proc.stdout?.on('data', (chunk: Buffer) => {
      stdout += chunk.toString();
      const line = stdout.split('\n')[0]?.trim() ?? '';
      if (line !== '') {
        clearTimeout(deadline);
        resolve(line);
      }
    });
    proc.once('exit', (code) => {
      clearTimeout(deadline);
      reject(new Error(`the fake OIDC provider exited (${String(code)}): ${stderr}`));
    });
  });
  if (!idpIssuerMatchesRequestedPort(issuer, port)) {
    proc.kill('SIGKILL');
    const expected =
      port === 0 ? 'http://127.0.0.1:<OS-assigned port>' : `http://127.0.0.1:${String(port)}`;
    throw new Error(`fake OIDC issuer = ${issuer}, want ${expected}`);
  }
  return { proc, issuer };
}

/** Start the browser-drivable IdP the fixture configures and links through. */
async function startOIDCProvider(instance: Instance): Promise<string> {
  const callback = `${BASE_URL}/api/v1/auth/oidc/${OIDC_PROVIDER.slug}/callback`;
  const { proc, issuer } = await spawnIdP(instance.dir, PORT_OIDC, [callback]);
  oidcProcess = proc;
  return issuer;
}

/**
 * Start the second IdP the WebUI provider journey (#499) configures itself. It
 * needs only a reachable, valid OpenID configuration for discovery to succeed
 * at create time; no login is ever completed through it, so it registers no
 * redirect URI.
 */
export async function startWebuiIdP(
  instance: Pick<Instance, 'dir'>,
  issuerFile = WEBUI_OIDC_STATE,
  requestedPort = PORT_OIDC2,
): Promise<void> {
  const { proc, issuer } = await spawnIdP(instance.dir, requestedPort, []);
  try {
    // Global setup and browser workers are separate processes. Persist the
    // validated bound issuer; never reconstruct an OS-assigned port in workers.
    mkdirSync(dirname(issuerFile), { recursive: true });
    writeFileSync(issuerFile, JSON.stringify({ issuer }), { mode: 0o600 });
    chmodSync(issuerFile, 0o600);
  } catch (error) {
    proc.kill('SIGKILL');
    rmSync(issuerFile, { force: true });
    throw error;
  }
  oidcProcess2 = proc;
  webuiOIDCIssuerFile = issuerFile;
}

const zWebuiOIDCState = z.object({
  issuer: z.string().refine((issuer) => idpIssuerMatchesRequestedPort(issuer, 0), {
    message: 'expected a bound loopback OIDC issuer',
  }),
});

/** Read setup's actual bound issuer in each worker, validating the file boundary. */
export function readWebuiOIDCIssuer(issuerFile = WEBUI_OIDC_STATE): string {
  return zWebuiOIDCState.parse(JSON.parse(readFileSync(issuerFile, 'utf8'))).issuer;
}

/** Link the fixture administrator through the provider's real front channel. */
async function configureAndLinkOIDC(instance: Instance, issuer: string): Promise<void> {
  await api(instance, 'PUT', `/api/v1/instance/oidc-providers/${OIDC_PROVIDER.slug}`, {
    display_name: OIDC_PROVIDER.displayName,
    issuer,
    client_id: 'e2e-client',
    client_secret: 'e2e-secret',
    // `email` makes the provider admissible as a registration-policy entry
    // (#598: a provider that cannot assert a verified address cannot be
    // admitted). The fake IdP ignores requested scopes.
    scopes: 'openid email',
    assurance_policy: '{"amr_sets":[["mfa"]]}',
    enabled: true,
  });
  const started = z
    .object({ authorization_url: z.string().url() })
    .parse(
      await api(instance, 'POST', '/api/v1/auth/identities/link', {
        provider: OIDC_PROVIDER.slug,
        proof: ADMIN.password,
      }),
    );
  const authorized = await fetch(started.authorization_url, { redirect: 'manual' });
  const callback = authorized.headers.get('location');
  if (authorized.status !== 302 || callback === null) {
    throw new Error(`fake OIDC authorization answered ${String(authorized.status)} without a callback`);
  }
  const linked = await fetch(callback, {
    redirect: 'manual',
    headers: { Cookie: cookieHeader(instance) },
  });
  if (linked.status !== 200) {
    throw new Error(`linking the fake OIDC identity answered ${String(linked.status)}: ${await linked.text()}`);
  }
  adoptCookies(instance, linked);
}

/** The part of an instance the boot waits read. */
type BootTarget = Pick<Instance, 'dir' | 'base' | 'operationalBase'> & { proc: Pick<ChildProcess, 'exitCode' | 'signalCode'> };

/**
 * waitForHealthz waits for OUR instance, not for any instance.
 *
 * A run killed part-way can leave a server holding the port with a datastore
 * in a different temp directory. Health alone would say "ready" and every
 * later step would then address a stranger's state, which surfaces as an
 * unreadable root-key file or an authentication failure with no cause in this
 * run's code. The process's own exit is what makes the wait specific; the
 * root-key file written into THIS instance's directory is what makes the
 * answer specific. That file is checked only once /readyz is OK: /healthz
 * answers before the server creates it, so an earlier check races the boot.
 */
export async function waitForHealthz(instance: BootTarget, deadlineMs = 30_000): Promise<void> {
  const until = Date.now() + deadlineMs;
  let lastFailure = 'the operational listener has not answered';
  for (;;) {
    if (instance.proc.exitCode !== null || instance.proc.signalCode !== null) {
      throw new Error(
        `the instance exited before becoming healthy at ${instance.operationalBase} ` +
          `(code=${String(instance.proc.exitCode)} signal=${String(instance.proc.signalCode)})`,
      );
    }
    try {
      const resp = await fetch(`${instance.operationalBase}/healthz`, {
        signal: AbortSignal.timeout(Math.max(1, until - Date.now())),
      });
      if (resp.ok) {
        break;
      }
      lastFailure = `healthz answered ${String(resp.status)}`;
    } catch (error) {
      lastFailure = error instanceof Error
        ? `${error.message}${error.cause instanceof Error ? `: ${error.cause.message}` : ''}`
        : String(error);
    }
    if (Date.now() > until) {
      throw new Error(`the instance never became healthy at ${instance.operationalBase}: ${lastFailure}`);
    }
    await new Promise((resolve) => setTimeout(resolve, 150));
  }
  await waitForBootComplete(instance, until);
  if (!existsSync(join(instance.dir, 'hikyo-dev.rootkey'))) {
    throw new Error(
      `something else is already serving ${instance.base}: this run's instance wrote no root key. ` +
        'Kill the stale `hikyo server` process and re-run.',
    );
  }
}

/**
 * The operational listener binds before migrations, so /healthz answers (200)
 * while the server is still booting and /readyz answers 503 "migrating" until
 * boot finishes and serving starts. `admin create` needs the server's seed
 * attestation, which exists only after boot, so wait on /readyz here, the
 * boot-complete signal, before any admin command runs.
 */
async function waitForBootComplete(instance: BootTarget, until: number): Promise<void> {
  let lastFailure = 'readyz has not answered';
  for (;;) {
    if (instance.proc.exitCode !== null || instance.proc.signalCode !== null) {
      throw new Error(`the instance exited before boot completed at ${instance.operationalBase}; another server may hold its port`);
    }
    try {
      const resp = await fetch(`${instance.operationalBase}/readyz`, {
        signal: AbortSignal.timeout(Math.max(1, until - Date.now())),
      });
      const body = await resp.text();
      if (resp.ok) {
        return;
      }
      lastFailure = `readyz answered ${String(resp.status)} ${body.trim()}`;
    } catch (error) {
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    if (Date.now() > until) {
      throw new Error(`the instance never completed boot at ${instance.operationalBase}, or another server holds its port: ${lastFailure}`);
    }
    await new Promise((resolve) => setTimeout(resolve, 150));
  }
}

/**
 * Host admin creation commits the managed generation before the running
 * server's configuration worker installs it. Authentication remains available
 * during that gap, but tenant writes correctly return 503. Wait on the real
 * generation-aware readiness probe before beginning either instance's setup.
 * Only readiness 503 is pending; other responses and transport failures fail.
 */
async function waitForManagedRuntime(instance: Instance, deadlineMs = 30_000): Promise<void> {
  const until = Date.now() + deadlineMs;
  for (;;) {
    if (instance.proc.exitCode !== null || instance.proc.signalCode !== null) {
      throw new Error(`the instance exited before configuration became ready at ${instance.operationalBase}`);
    }
    const resp = await fetch(`${instance.operationalBase}/readyz`, {
      signal: AbortSignal.timeout(Math.max(1, until - Date.now())),
    });
    await resp.arrayBuffer();
    if (resp.status === 200) {
      return;
    }
    if (resp.status !== 503) {
      throw new Error(`configuration readiness at ${instance.operationalBase} answered ${String(resp.status)}`);
    }
    if (Date.now() >= until) {
      throw new Error(`the instance configuration never became ready at ${instance.operationalBase}`);
    }
    await new Promise((resolve) => setTimeout(resolve, 150));
  }
}

/** cookieHeader renders one instance's jar for a raw fetch. */
function cookieHeader(instance: Jar): string {
  return instance.cookies.map((c) => `${c.name}=${c.value}`).join('; ');
}

function csrfToken(instance: Jar): string {
  const token = instance.cookies.find((cookie) => cookie.name === '__Host-hikyo-csrf')?.value;
  if (token === undefined || token === '') {
    throw new Error('the fixture instance has no CSRF cookie');
  }
  return token;
}

/**
 * api is an authenticated call as the instance's administrator, with the
 * synchronizer token echoed exactly as the SPA echoes it. It is used for the
 * setup a flow is not about, minting a connection credential, adding the
 * entry, never for anything a flow claims to prove.
 */
async function api(
  instance: Instance,
  method: string,
  path: string,
  body?: unknown,
): Promise<unknown> {
  const resp = await fetch(instance.base + path, {
    method,
    headers: {
      'Content-Type': 'application/json',
      Cookie: cookieHeader(instance),
      'X-Hikyo-CSRF': csrfToken(instance),
    },
    body: body === undefined ? null : JSON.stringify(body),
  });
  if (!resp.ok) {
    throw new Error(
      `${method} ${path} on ${instance.base} answered ${resp.status}: ${await resp.text()}`,
    );
  }
  // Several account-security mutations REISSUE the session, the TOTP family
  // rotates the verifier, so the jar is refreshed from every response that
  // carries one. Holding the pre-call cookies made the very next request
  // answer `unauthenticated`, which reads exactly like a wrong code and is not.
  adoptCookies(instance, resp);
  if (process.env['HIKYO_E2E_VERBOSE'] !== undefined) {
    process.stderr.write(
      `DEBUG ${method} ${path} set-cookie=${JSON.stringify(resp.headers.getSetCookie())}\n`,
    );
  }
  return resp.status === 204 ? null : await resp.json();
}

/**
 * adoptCookies MERGES whatever a response reissued into the jar, by name.
 *
 * By name and not wholesale: a reissue may set the session cookie alone, and a
 * jar replaced with that one cookie loses the synchronizer token, which then
 * fails the NEXT mutation with a refusal that looks nothing like its cause.
 */
function adoptCookies(instance: Jar, resp: Response): void {
  const reissued = parseSetCookie(resp.headers.getSetCookie(), instance.host);
  if (reissued.length === 0) {
    return;
  }
  const jar = new Map(instance.cookies.map((c) => [c.name, c]));
  for (const cookie of reissued) {
    jar.set(cookie.name, cookie);
  }
  instance.cookies = [...jar.values()];
}

function parseSetCookie(raw: string[], host: string): Cookie[] {
  return raw.map((line) => {
    const [pair = ''] = line.split(';');
    const [name = '', ...value] = pair.split('=');
    return {
      name,
      value: value.join('='),
      domain: host,
      path: '/',
      expires: -1,
      httpOnly: /httponly/i.test(line),
      secure: /secure/i.test(line),
      sameSite: /samesite=strict/i.test(line) ? ('Strict' as const) : ('Lax' as const),
    };
  });
}

/**
 * signIn mints a browser session for the seeded administrator.
 *
 * ADMIN carries a real TOTP factor, so a browser password login answers a 202
 * login challenge and mints no session (#760): the factor is presented against
 * the challenge to mint the session, the same sequence the `/login` gate will
 * drive once it is wired (#785). `draw` is the administrator's step ledger
 * (`nextTotpCode` for A, `nextServingCode` for B), which keeps the
 * single-use-per-step bookkeeping honest across workers. The session it mints
 * records `[password, totp]`, already adequate for every MFA-mandatory surface
 * (`AdequateAssurance`), so nothing steps it up afterwards.
 */
async function signIn(instance: Jar, draw: () => Promise<string> = nextTotpCode): Promise<void> {
  const resp = await fetch(`${instance.base}/api/v1/auth/local/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      username: ADMIN.username,
      password: ADMIN.password,
      artifact: 'browser',
    }),
  });
  if (!resp.ok) {
    throw new Error(`signing in at ${instance.base} answered ${resp.status}`);
  }
  const minting = resp.status === 202 ? await mintFromLoginChallenge(instance, resp, draw) : resp;
  const cookies = parseSetCookie(minting.headers.getSetCookie(), instance.host);
  if (cookies.length !== 2) {
    throw new Error(`the login set ${cookies.length} cookies, want the session and CSRF pair`);
  }
  instance.cookies = cookies;
}

/**
 * mintFromLoginChallenge presents the TOTP factor against a 202 login challenge
 * (#760) and returns the minting response, whose Set-Cookie carries the session.
 * A wrong code leaves the challenge live, so a refused step is retried with the
 * next draw from the same ledger.
 */
async function mintFromLoginChallenge(
  instance: Jar,
  challenge: Response,
  draw: () => Promise<string>,
): Promise<Response> {
  const { challenge_id } = z.object({ challenge_id: z.string() }).parse(await challenge.json());
  const path = `${instance.base}/api/v1/auth/login/challenge/${challenge_id}/totp`;
  const finish = (code: string): Promise<Response> =>
    fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ code }),
    });
  // Each draw advances past a skew-refused (401) or replayed (409) step.
  let last = 0;
  for (let attempt = 0; attempt < 4; attempt++) {
    const resp = await finish(await draw());
    if (resp.ok) {
      return resp;
    }
    last = resp.status;
    if (resp.status !== 401 && resp.status !== 409) {
      throw new Error(`the login challenge at ${instance.base} answered ${resp.status}`);
    }
  }
  throw new Error(`the login challenge at ${instance.base} answered ${last}`);
}

/**
 * enrolTotp gives the serving instance's administrator a real second factor,
 * and opens B's step ledger in the SERVING file with it.
 *
 * Only B needs this. A's administrator is enrolled by `seedTenant`, whose
 * provisioning URI and spent-step bookkeeping travel to the workers in the
 * SEEDED file, enrolling a second time here would rotate the secret out from
 * under `nextTotpCode` and stale every flow that uses it.
 *
 * Every instance-scope capability is MFA-mandatory, so without this the setup
 * would be testing the refusal rather than the surface.
 */
async function enrolTotp(instance: Instance, ledger: string = SERVING): Promise<void> {
  const { otpauth_uri: otpauth } = z
    .object({ otpauth_uri: z.string() })
    .parse(await api(instance, 'POST', '/api/v1/auth/totp/enrol/start', { password: ADMIN.password }));
  writeFileSync(ledger, JSON.stringify({ otpauth, lastTotpStep: -1 }));
  await api(instance, 'POST', '/api/v1/auth/totp/enrol/confirm', { code: await drawTotpCode(ledger) });
}

/** The server's TOTP step, in seconds. `seed.ts`'s generator assumes the same. */
const TOTP_PERIOD = 30;

/** portTaken reports whether anything accepts a connection on host:port. */
function portTaken(host: string, port: number): Promise<boolean> {
  return new Promise((resolve) => {
    const socket = connect({ host, port });
    const done = (taken: boolean) => {
      socket.destroy();
      resolve(taken);
    };
    socket.setTimeout(1000);
    socket.once('connect', () => done(true));
    socket.once('timeout', () => done(false));
    socket.once('error', () => done(false));
  });
}

/**
 * startInstanceAt brings up one instance and establishes its bootstrap
 * credential. It stops there: what each instance needs NEXT differs (A is
 * seeded and takes a passkey, B enrols TOTP), and folding both into one
 * function would mean a flag deciding half the body.
 */
type InstanceProfile = 'flows' | 'security' | 'stories';

/** The security app and operator commands receive only this owned environment.
 * Source compilation remains a separate host operation with its normal Go cache.
 */
export function fixtureEnvironment(
  profile: InstanceProfile, directory: string, base: string,
  ambient: NodeJS.ProcessEnv = process.env,
): NodeJS.ProcessEnv {
  if (profile === 'stories') {
    // User stories run on PostgreSQL, the engine the flows do not cover. The
    // CLI socket is what lets a loopback http origin be trusted by `hikyo login`.
    const dsn = ambient['HIKYO_STORIES_POSTGRES_DSN'];
    if (dsn === undefined || dsn === '') {
      throw new Error('HIKYO_STORIES_POSTGRES_DSN is required for the stories profile');
    }
    // Hermetic like `security`: no fake adapters and no disabled budgets, so a
    // story sees product behaviour. The one override is the per-IP pre-auth
    // allowance (10/min by default): the administrator and each persona sign in
    // and enrol from this single loopback address, and with the default the
    // second persona's TOTP enrolment answers 429 (measured on the pilot story).
    return {
      ...fixtureEnvironment('security', directory, base, ambient),
      HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE: '2000',
      HIKYO_DB: dsn, HIKYO_UPGRADE_STATE_DIR: directory, HIKYO_CLI_SOCKET: join(directory, 'cli.sock'),
    };
  }
  if (profile === 'security') {
    return {
      ...(ambient['PATH'] === undefined ? {} : { PATH: ambient['PATH'] }),
      HOME: directory, TMPDIR: directory, XDG_CACHE_HOME: join(directory, 'cache'),
      HIKYO_EXTERNAL_ORIGIN: base,
    };
  }
  return {
    ...ambient,
    // Existing flow tests exercise many logins/publishes and deployment adapters.
    // These three dev-only overrides remain exclusive to that flow profile.
    // Complete case traces reached 980 browser API requests in 60 seconds,
    // excluding fixture traffic; the browser-only lifecycle alone issued 513.
    // Leave bounded room for adjoining cases, SPA refetches and fixture
    // authentication on this shared loopback source. This profile is not a
    // rate-limit oracle; the clean security profile above keeps product limits.
    HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE: '2000',
    HIKYO_DEV_SERVICE_BUDGETS_DISABLED: 'true',
    HIKYO_DEV_ADAPTER_FAKE_PROVIDER: 'true',
    HIKYO_EXTERNAL_ORIGIN: base,
  };
}

async function startInstanceAt(
  host: string,
  port: number,
  operationalPort: number,
  base: string,
  profile: InstanceProfile = 'flows',
  preparedBinary = process.env.HIKYO_E2E_BINARY,
  extraEnvironment: NodeJS.ProcessEnv = {},
): Promise<Instance> {
  // Fail loud on a squatter. A previous run killed mid-flight (a timeout, a
  // ^C) leaves a server on this port with ANOTHER datastore behind it, and the
  // health probe below cannot tell the difference, the bootstrap then writes
  // to a database nobody is serving and the first authenticated call answers
  // 401, which reads like a credential bug and is not.
  //
  // A raw TCP connect rather than a fetch: `fetch` to a closed port rejects
  // with an opaque `TypeError: fetch failed` that is easy to swallow in the
  // wrong place, and "is the port taken" is a question about the socket.
  if (await portTaken('127.0.0.1', port)) {
    throw new Error(
      `something is already listening on ${host}:${port}. A previous flow run was killed ` +
        `without teardown; stop it before running the suite again.`,
    );
  }
  if (await portTaken('127.0.0.1', operationalPort)) {
    throw new Error(
      `something is already listening on 127.0.0.1:${String(operationalPort)}. A previous flow run was killed ` +
        `without teardown; stop it before running the suite again.`,
    );
  }

  // Canonical: HIKYO_CLI_SOCKET must be a canonical path and macOS tmpdir is a symlink.
  const dir = realpathSync(mkdtempSync(join(tmpdir(), 'hikyo-e2e-')));
  const prebuiltBinary = preparedBinary;
  const binary = prebuiltBinary ?? join(dir, 'hikyo');
  // `-tags ui` is what embeds the bundle. A binary built without it serves the
  // API and answers 404 for the document, which is the correct default and the
  // wrong thing to test a UI against. CI supplies the exact app-build artifact
  // once for both isolated instances; local runs retain the self-contained
  // source-build path. `admin` selects its datastore from cwd, not binary path.
  if (prebuiltBinary === undefined) {
    run('go', ['build', '-tags', 'ui', '-o', binary, './cmd/hikyo'], { cwd: repoRoot });
  } else if (!existsSync(prebuiltBinary)) {
    throw new Error(`HIKYO_E2E_BINARY does not exist: ${prebuiltBinary}`);
  }

  const operationalBase = `http://127.0.0.1:${String(operationalPort)}`;
  const environment = { ...fixtureEnvironment(profile, dir, base), ...extraEnvironment };
  const proc = spawn(
    binary,
    [
      'server',
      '--dev',
      '--listen',
      `127.0.0.1:${port}`,
      '--operational-listen',
      `127.0.0.1:${String(operationalPort)}`,
    ],
    {
      cwd: dir,
      stdio: ['ignore', 'pipe', 'pipe'],
      env: environment,
    },
  );
  // Late-bound: the log capture below needs the child, the instance needs the promise.
  let logClosed: Promise<void> = Promise.resolve();
  const instance: Instance = {
    proc, dir, binary, base, operationalBase, host, cookies: [], profile, environment,
    get logClosed() { return logClosed; },
  };
  instances.push(instance);
  // The last 64 KiB of output is kept regardless of verbosity: when the server
  // dies unexpectedly mid-suite, the diagnosis lives in this buffer and nowhere
  // else, the suite has been killed by an undiagnosable ERR_CONNECTION_REFUSED
  // before. stdout gets the same treatment so a full pipe can never block the
  // server either.
  //
  // The whole output also goes to web/test-results/, the directory CI's failure
  // upload already carries: an HTTP 500 leaves its cause only in this log, and
  // teardown deletes the instance directory (#1902). A file problem never
  // fails the harness; the tail above keeps working.
  const { keep, lastOutput, close } = captureOutput(join(repoRoot, 'web', 'test-results', serverLogName(port, proc.pid)));
  // `close`, not `exit`: the child's stdio can still hold output after it exits.
  logClosed = new Promise<void>((resolve) => proc.once('close', () => resolve())).then(close);
  proc.stdout?.on('data', keep);
  proc.stderr?.on('data', (chunk: Buffer) => {
    keep(chunk);
    if (process.env['HIKYO_E2E_VERBOSE'] !== undefined) {
      process.stderr.write(chunk);
    }
  });
  proc.on('exit', (code, signal) => {
    if (instance.expectedExit) {
      return;
    }
    process.stderr.write(
      `\ninstance at ${base} exited unexpectedly (code=${String(code)} signal=${String(signal)}); ` +
        `last output follows\n${lastOutput()}\n`,
    );
  });

  try {
    await waitForHealthz(instance);
  } catch (err) {
    // Global setup marks cleanup exits as expected and deletes the temp
    // directory. Preserve the existing bounded process log before that happens,
    // including failures where the child remains alive but never serves healthz.
    const reason = err instanceof Error ? err.message : String(err);
    throw new Error(
      `${reason}\ninstance at ${base} failed startup ` +
        `(code=${String(proc.exitCode)} signal=${String(proc.signalCode)}); ` +
        `last output follows\n${lastOutput()}`,
      { cause: err },
    );
  }

  // `admin` reads its datastore and root key from the environment only, so the
  // dev root key the server just generated is handed to it explicitly.
  const authorityFile = join(dir, 'authority');
  run(
    binary,
    ['admin', '--dev', 'create', '--username', ADMIN.username, '--display-name', ADMIN.displayName,
      '--output-file', authorityFile],
    { cwd: dir, env: adminEnv(instance), inheritEnv: profile === 'flows' },
  );
  // The flows step up with the browser's virtual ES256 passkey, which a new
  // install's instance-admin step-up (DEC-24) does not accept.
  run(binary, ['admin', '--dev', 'instance-step-up', '--mode', 'compat'], {
    cwd: dir,
    env: adminEnv(instance),
    inheritEnv: profile === 'flows',
  });
  await waitForManagedRuntime(instance);

  return instance;
}

/** adminEnv is what the `admin` verb needs to address this instance's store. */
function adminEnv(instance: Instance): NodeJS.ProcessEnv {
  return {
    ...(instance.profile === 'flows' ? {} : instance.environment),
    HIKYO_DB: instance.profile === 'stories' ? instance.environment['HIKYO_DB'] : 'sqlite:hikyo-dev.db',
    HIKYO_ROOT_KEY: readFileSync(join(instance.dir, 'hikyo-dev.rootkey'), 'utf8').trim(),
  };
}

async function establishCredential(instance: Instance): Promise<void> {
  const establish = await fetch(`${instance.base}/api/v1/auth/credential/establish`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      authority: readFileSync(join(instance.dir, 'authority'), 'utf8').trim(),
      password: ADMIN.password,
    }),
  });
  if (establish.status !== 204) {
    throw new Error(`establishing the bootstrap credential answered ${establish.status}`);
  }
}

/**
 * seedDirectoryGrant gives the bootstrap administrator `instance-directory`
 * before anyone signs in.
 *
 * A store-level seam, and it is here for a reason that is about the fixture
 * rather than the product. `instance-directory` is deliberately NOT in the
 * operator set, reading another installation's org and project names is its
 * own grantable power, so an operator really does have to grant it. Doing that
 * through the API is a three-ceremony detour: the grant surface is
 * MFA-mandatory, and granting to oneself invalidates one's own sessions, so the
 * fixture would have to enrol, step up, grant, sign in and step up again, at one
 * 30-second TOTP step boundary per ceremony. The grant surface is #55's to prove
 * and is proven there; what these flows are about starts after it.
 *
 * Written before the first sign-in on purpose: a grant that predates every
 * session cannot invalidate one.
 */
const DIRECTORY_GRANT_ID = 'grt_00000000-0000-7000-8000-00000000e2e1';
const DIRECTORY_ORIGIN_ID = 'gor_00000000-0000-7000-8000-00000000e2e2';
export const INSTANCE_GRANT_TARGET = 'usr_00000000-0000-7000-8000-00000000e2e3';

function seedDirectoryGrant(dir: string): void {
  const db = openHarnessDb(join(dir, 'hikyo-dev.db'));
  try {
    const row = db.prepare(`SELECT id FROM principals WHERE kind = 'human' LIMIT 1`).get();
    const principal = row === undefined ? undefined : Object(row)['id'];
    if (typeof principal !== 'string') {
      throw new Error('no bootstrap principal to grant instance-directory to');
    }
    const at = new Date().toISOString().replace('Z', '000Z');
    // A non-login human target for the instance-grant flow. Machine
    // principals are intentionally invalid here: workloads require explicit
    // environment depth and automations require project depth. An account row
    // is unnecessary because this principal never authenticates; it only lets
    // the UI prove a valid create/revoke lifecycle without invalidating the
    // sole administrator's own session.
    db.prepare(
      `INSERT INTO principals (id, kind, created_at, session_generation, reconciled_epoch)
       VALUES (?, 'human', ?, 1, (SELECT restore_epoch FROM auth_instance_state WHERE id = 1))`,
    ).run(INSTANCE_GRANT_TARGET, at);
    // The ids obey the contract's ID grammar (`^[a-z]{2,8}_[0-9a-fA-F-]{36}$`),
    // and that is not cosmetics. Every listing that carries a grant row is
    // parsed against the generated schema at the SPA boundary, so a
    // hand-written id like `grn_e2e_directory` makes the whole instance-grant
    // listing fail to parse, which is the client being right and the fixture
    // being wrong. Fixed rather than accommodated (#60).
    db.prepare(
      `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at)
       VALUES (?, ?, 'instance-directory', NULL, NULL, NULL, ?)`,
    ).run(DIRECTORY_GRANT_ID, principal, at);
    // A grant row with no origin is the state the permission model forbids:
    // the membership surface INNER JOINs origins, so a grant nobody can point
    // at the reason for would simply not be seen.
    db.prepare(
      `INSERT INTO grant_origins (id, grant_id, kind, subject, created_at)
       VALUES (?, ?, 'manual', ?, ?)`,
    ).run(DIRECTORY_ORIGIN_ID, DIRECTORY_GRANT_ID, principal, at);
  } finally {
    db.close();
  }
}

/**
 * The serving instance's operable project (#71). A workspace can only be proven
 * to OPERATE a remote if the remote has something to operate, so B gets one
 * org, one project, one development environment and one CONFIG value (config is
 * delivered in plaintext, so the matrix renders it without a reveal ceremony,
 * which keeps this flow off the TOTP-in-a-popup path). Written to a file because
 * setup and the workers are separate processes.
 */
export const SERVING = fileURLToPath(new URL('../.auth/serving.json', import.meta.url));

const zServing = z.object({
  org: z.string(),
  project: z.string(),
  dev: z.string(),
  key: z.string(),
  value: z.string(),
  dbPath: z.string(),
  otpauth: z.string(),
  lastTotpStep: z.number(),
});

export type ServingSeed = z.infer<typeof zServing>;

/** readServing returns the serving instance's operable-project fixture. */
export function readServing(): ServingSeed {
  return zServing.parse(JSON.parse(readFileSync(SERVING, 'utf8')));
}

/** servingPrincipal reads the bootstrap human's id from the serving store. */
function servingPrincipal(dir: string): string {
  const db = openHarnessDb(join(dir, 'hikyo-dev.db'));
  try {
    const row = db.prepare(`SELECT id FROM principals WHERE kind = 'human' LIMIT 1`).get();
    const id = row === undefined ? undefined : Object(row)['id'];
    if (typeof id !== 'string') {
      throw new Error('no serving principal to grant capabilities to');
    }
    return id;
  } finally {
    db.close();
  }
}

/**
 * grantServingAdmin gives the serving instance's administrator the operating
 * capabilities a workspace exercises over there. Break-glass, at instance scope,
 * BEFORE the first sign-in, a grant that predates every session invalidates
 * none, which is the ordering rule the whole fixture obeys.
 */
function grantServingAdmin(serving: Instance): void {
  const principal = servingPrincipal(serving.dir);
  for (const capability of ['read', 'edit', 'publish', 'manage-projects', 'definitions-edit']) {
    run(serving.binary, ['admin', '--dev', 'grant', '--principal', principal, '--capability', capability], {
      cwd: serving.dir,
      env: adminEnv(serving),
    });
  }
}

/**
 * seedServingProject creates the one operable project on the serving instance,
 * as its stepped-up administrator. Returns the ids the workspace flow navigates
 * by and the config value it asserts renders from the remote.
 */
async function seedServingProject(
  serving: Instance,
): Promise<Omit<ServingSeed, 'dbPath' | 'otpauth' | 'lastTotpStep'>> {
  const zId = z.object({ id: z.string() });
  const created = async (path: string, body: unknown): Promise<string> =>
    zId.parse(await api(serving, 'POST', path, body)).id;

  const org = await created('/api/v1/orgs', { name: 'serving-co' });
  // The atomic creator-admin grant invalidates the creating session. A fresh
  // MFA session, minted by B's login challenge, is required before building
  // inside the organisation.
  await signIn(serving, nextServingCode);
  const project = await created(`/api/v1/orgs/${org}/projects`, { name: 'vault' });
  const dev = await created(`/api/v1/orgs/${org}/projects/${project}/environments`, {
    name: 'development',
  });
  await created(`/api/v1/orgs/${org}/projects/${project}/keys`, {
    name: 'API_URL',
    classification: 'config',
    folder_path: 'app',
    declaration: { rule: { type: 'string' } },
  });
  const value = 'https://seeded-on-b.example';
  const staged = z
    .object({ version_id: z.string() })
    .parse(
      await api(
        serving,
        'PUT',
        `/api/v1/orgs/${org}/projects/${project}/environments/${dev}/values/API_URL`,
        { value },
      ),
    );
  await api(serving, 'POST', `/api/v1/orgs/${org}/projects/${project}/environments/${dev}/publish`, {
    version_ids: [staged.version_id],
  });
  return { org, project, dev, key: 'API_URL', value };
}

/**
 * startTLSFront brings up the pinned https peer `remote add` is performed
 * against. It PROXIES B's own directory endpoint, so the snapshot the entry
 * stores is B's real listing rather than a fabricated one.
 *
 * The certificate is generated here and its SPKI fingerprint is what the entry
 * pins, the same construction the product uses, so the add ceremony is the
 * real one including pin verification. The front is bound to the loopback
 * ADDRESS regardless of which name A wears, because the certificate names it
 * and because the pin, not the name, is what the product verifies.
 */
function startTLSFront(dir: string): string {
  const key = join(dir, 'front.key');
  const cert = join(dir, 'front.crt');
  run('openssl', [
    'req', '-x509', '-newkey', 'rsa:2048', '-nodes',
    '-keyout', key, '-out', cert, '-days', '1',
    '-subj', '/CN=localhost', '-addext', 'subjectAltName=DNS:localhost,IP:127.0.0.1',
  ], { cwd: dir });

  const pem = readFileSync(cert, 'utf8');
  const spki = new X509Certificate(pem).publicKey.export({ type: 'spki', format: 'der' });
  const pin = createHash('sha256').update(spki).digest('base64');

  tlsFront = createHttpsServer(
    { key: readFileSync(key), cert: readFileSync(cert) },
    (incoming, outgoing) => {
      const proxied = httpRequest(
        {
          host: '127.0.0.1',
          port: PORT_B,
          path: incoming.url ?? '/',
          method: incoming.method ?? 'GET',
          headers: { ...incoming.headers, host: `${HOST_B}:${PORT_B}` },
        },
        (answer) => {
          outgoing.writeHead(answer.statusCode ?? 502, answer.headers);
          answer.pipe(outgoing);
        },
      );
      proxied.on('error', () => {
        outgoing.writeHead(502).end();
      });
      incoming.pipe(proxied);
    },
  );
  tlsFront.listen(PORT_TLS, TLS_FRONT_HOST);
  return pin;
}

const TLS_FRONT_HOST = '127.0.0.1';

/** Public TLS metadata for the pinned serving front. */
export function readPairingPeer(): { origin: string; spki_pin: string } {
  const certificate = readFileSync(join(dirname(readSeed().dbPath), 'front.crt'), 'utf8');
  const spki = new X509Certificate(certificate).publicKey.export({ type: 'spki', format: 'der' });
  return {
    origin: `https://localhost:${PORT_TLS}`,
    spki_pin: createHash('sha256').update(spki).digest('base64'),
  };
}

/**
 * startPairingPeer starts a serving instance that terminates strict TLS on its
 * own listener, the only shape pairing protocol v2 accepts. It belongs to the
 * one flow that pairs successfully: B stays on plain http for the workspace tier.
 * It reuses the viewing instance's binary and the front's certificate.
 */
export async function startPairingPeer(): Promise<{
  origin: string;
  spki_pin: string;
  createInvitation: (code: string) => Promise<string>;
  stop: () => Promise<void>;
}> {
  const shared = dirname(readSeed().dbPath);
  const certificate = join(shared, 'front.crt');
  const origin = `https://localhost:${PORT_PEER}`;
  trustInstanceCertificate(origin, readFileSync(certificate, 'utf8'));
  const peer = await startInstanceAt(
    'localhost', PORT_PEER, PORT_OPERATIONAL_PEER, origin, 'flows',
    process.env['HIKYO_E2E_BINARY'] ?? join(shared, 'hikyo'),
    { HIKYO_TLS_CERT_FILE: certificate, HIKYO_TLS_KEY_FILE: join(shared, 'front.key') },
  );
  const stop = async (): Promise<void> => {
    peer.expectedExit = true;
    peer.proc.kill('SIGKILL');
    rmSync(peer.dir, { recursive: true, force: true });
    instances = instances.filter((instance) => instance !== peer);
    await logsClosed([peer]);
  };
  try {
    const ledger = join(peer.dir, 'totp.json');
    const draw = (): Promise<string> => drawTotpCode(ledger);
    await establishCredential(peer);
    seedDirectoryGrant(peer.dir);
    await signIn(peer, draw);
    await enrolTotp(peer, ledger);
    await signIn(peer, draw);
    // One organisation, so the paired directory has something of the peer's own.
    // Creating it invalidates the session.
    await api(peer, 'POST', '/api/v1/orgs', { name: 'peer-co' });
    await signIn(peer, draw);
  } catch (error) {
    await stop();
    throw error;
  }
  return {
    origin,
    spki_pin: readPairingPeer().spki_pin,
    createInvitation: async (code) => z.object({ invite_bundle: z.string() }).parse(
      await api(peer, 'POST', '/api/v1/instance/pairing-invites', {
        phrase: code, label: 'Manual browser pairing',
        invite_lifetime_seconds: 600, credential_lifetime_seconds: 86_400,
      }),
    ).invite_bundle,
    stop,
  };
}

/**
 * openHarnessDb opens the instance's sqlite file for a store-level seam while
 * the server is running against it. The server holds the database and may be
 * mid-write; without a busy timeout, sqlite answers SQLITE_BUSY at once
 * ("database is locked") and the suite dies in global setup. Ten seconds is
 * headroom over any single server write, and the seams below are one
 * statement each.
 */
function openHarnessDb(path: string, options?: { readonly readOnly?: boolean }): DatabaseSync {
  const db = options?.readOnly === true ? new DatabaseSync(path, { readOnly: true }) : new DatabaseSync(path);
  db.exec('PRAGMA busy_timeout = 10000');
  return db;
}

/**
 * repointRemoteAtB rewrites the entry's URL to B's loopback http origin.
 *
 * THE ONLY OTHER store-level seam in this harness, and it is here because the
 * product is right and the harness is constrained: an entry may only be CREATED
 * over https, which it was, through the real API, against a real pin. What the
 * browser leg needs afterwards is B's real ORIGIN, and the workspace tier is
 * origin-shaped rather than pin-shaped. The card then renders the
 * `unreachable, last known` state honestly: the server genuinely cannot fetch
 * a plaintext URL, and the snapshot it shows is genuinely the last one it got.
 */
function repointRemoteAtB(instance: Instance): void {
  const db = openHarnessDb(join(instance.dir, 'hikyo-dev.db'));
  try {
    db.prepare('UPDATE remotes SET url = ? WHERE name = ?').run(BASE_URL_B, REMOTE_NAME);
  } finally {
    db.close();
  }
}

/** Start an instance and prove that it serves the embedded production SPA. */
async function startEmbeddedSpaInstance(suite: string, profile: 'security' | 'stories'): Promise<Instance> {
  if (process.env['HIKYO_E2E_BINARY'] === undefined &&
      !existsSync(join(repoRoot, 'internal', 'webui', 'dist', 'index.html'))) {
    throw new Error(`build the production SPA before running ${suite}`);
  }
  const instance = await startInstanceAt(HOST, PORT, PORT_OPERATIONAL, BASE_URL, profile);
  const document = await fetch(BASE_URL, { headers: { Accept: 'text/html' } });
  const html = await document.text();
  if (!document.ok || !document.headers.get('content-type')?.includes('text/html') ||
      !/<script\b[^>]*\btype="module"[^>]*\bsrc="\/assets\//.test(html)) {
    throw new Error('the tested binary does not serve an embedded production SPA');
  }
  return instance;
}

/** One genuine native-auth instance for the compiled SPA security campaign.
 * It uses the same operator bootstrap and issued TOTP session as the flows,
 * without remote-directory or fake external-provider setup.
 */
export async function startSecurityInstance(prepare?: (page: Page, seed: SecuritySeed) => Promise<void>): Promise<void> {
  const instance = await startEmbeddedSpaInstance('browser security', 'security');
  await establishCredential(instance);
  mkdirSync(fileURLToPath(new URL('../.auth', import.meta.url)), { recursive: true });
  const browser = await chromium.launch();
  try {
    const context = await browser.newContext();
    const page = await context.newPage();
    const seeded = await seedSecurityTenant(page, (args) => {
      run(instance.binary, ['admin', '--dev', 'grant', ...args], {
        cwd: instance.dir, env: adminEnv(instance), inheritEnv: false,
      });
    }, (draw) => establishChallengeSession(page, draw));
    await prepare?.(page, seeded);
    writeFileSync(SECURITY_SEEDED, JSON.stringify(seeded));
    await context.storageState({ path: STORAGE_STATE });
  } finally {
    await browser.close();
  }
}

/** The seeded story instance, written by global setup and read by workers. */
export const STORIES_STORAGE_STATE = fileURLToPath(new URL('../.auth/stories-state.json', import.meta.url));
/** Persona credentials a restarted worker needs to resume (0600, rewritten empty by every run's setup). */
export const STORIES_PERSONAS = fileURLToPath(new URL('../.auth/stories-personas.json', import.meta.url));
export const STORIES_SEEDED = fileURLToPath(new URL('../.auth/stories-seed.json', import.meta.url));
const zStorySeed = z.object({
  org: z.string(), otpauth: z.string(), lastTotpStep: z.number(),
  binary: z.string(), cliSocket: z.string(), origin: z.string(),
  /** The server's working directory: its dev root key and upgrade custody, which host-only operator verbs need. */
  instanceDir: z.string(),
});
export type StorySeed = z.infer<typeof zStorySeed>;

export function readStorySeed(): StorySeed {
  return zStorySeed.parse(JSON.parse(readFileSync(STORIES_SEEDED, 'utf8')));
}

/** One native-auth instance on PostgreSQL for the user-story suite: the bootstrap
 * administrator holds a TOTP factor and a stepped-up browser session (STORIES_STORAGE_STATE,
 * separate from the flows' STORAGE_STATE so both suites can run side by side)
 * and owns one organisation, which story personas are invited into.
 */
export async function startStoryInstance(): Promise<StorySeed> {
  const instance = await startEmbeddedSpaInstance('user stories', 'stories');
  const cliSocket = instance.environment['HIKYO_CLI_SOCKET'];
  if (cliSocket === undefined) throw new Error('the stories profile did not configure HIKYO_CLI_SOCKET');
  await establishCredential(instance);
  mkdirSync(fileURLToPath(new URL('../.auth', import.meta.url)), { recursive: true });
  const browser = await chromium.launch();
  try {
    const context = await browser.newContext();
    const page = await context.newPage();
    let otpauth = '';
    let lastStep = -1;
    const draw = async (): Promise<string> => {
      const step = () => Math.floor(Date.now() / 30_000);
      const want = Math.max(step(), lastStep + 1);
      // A TOTP code is single-use per step and at most one step ahead is accepted.
      while (want - step() > 1) await new Promise((resolve) => setTimeout(resolve, 250));
      lastStep = want;
      return totpCode(otpauth, new Date(want * 30_000 + 1_000));
    };
    await establishChallengeSession(page, draw);
    const started = await browserApi(page, 'POST', '/api/v1/auth/totp/enrol/start',
      z.object({ otpauth_uri: z.string() }), { password: ADMIN.password });
    otpauth = started.otpauth_uri;
    for (const path of ['/api/v1/auth/totp/enrol/confirm', '/api/v1/auth/totp/step-up']) {
      await browserApi(page, 'POST', path, zLoginResult, { code: await draw() });
    }
    const { id: org } = await browserApi(page, 'POST', '/api/v1/orgs', z.object({ id: z.string() }), { name: 'stories' });
    // Org creation grants its creator admin and ends the session; sign in again.
    await establishChallengeSession(page, draw);
    rmSync(STORIES_STORAGE_STATE, { force: true });
    writeFileSync(STORIES_STORAGE_STATE, JSON.stringify(await context.storageState()), { mode: 0o600 });
    const seed: StorySeed = {
      org, otpauth, lastTotpStep: lastStep, binary: instance.binary,
      cliSocket, origin: BASE_URL, instanceDir: instance.dir,
    };
    // Removed first: a file left by an earlier run keeps its old mode, and the seed holds the admin's TOTP secret.
    rmSync(STORIES_SEEDED, { force: true });
    writeFileSync(STORIES_SEEDED, JSON.stringify(seed), { mode: 0o600 });
    // Private resume state (stories/tenant.ts) belongs to one run: a new database sees none of it.
    const auth = fileURLToPath(new URL('../.auth/', import.meta.url));
    for (const name of readdirSync(auth)) {
      if (/^stories-(setup|session|org01)-.*\.json(\.\d+\.tmp)?$/.test(name) || /^stories-personas\.json\.\d+\.tmp$/.test(name)) rmSync(join(auth, name), { force: true });
    }
    rmSync(STORIES_PERSONAS, { force: true });
    writeFileSync(STORIES_PERSONAS, '{}', { mode: 0o600 });
    return seed;
  } finally {
    await browser.close();
  }
}

export async function startInstance(): Promise<void> {
  const dist = join(repoRoot, 'internal', 'webui', 'dist', 'index.html');
  if (!existsSync(dist)) {
    throw new Error(
      'the SPA has not been built: run `pnpm --dir web build` before the flow suite ' +
        '(the flows run against the embedded bundle, not a dev server)',
    );
  }

  // A synchronous sibling build must not consume a running health probe's
  // deadline. Start the first instance, then reuse its exact binary for B.
  mailSink = await startMailSink();
  const viewing = await startInstanceAt(HOST, PORT, PORT_OPERATIONAL, BASE_URL, 'flows', process.env.HIKYO_E2E_BINARY, {
    ...mailSink.environment,
    ...(await prepareRotationPostgres()),
  });
  // Model a TLS-terminating reverse proxy with a self-signed certificate. The
  // operator configures its public identity once, before server bootstrap;
  // invitation creation receives no URL or fingerprint from the browser.
  const pin = startTLSFront(viewing.dir);
  const serving = await startInstanceAt(HOST_B, PORT_B, PORT_OPERATIONAL_B, BASE_URL_B, 'flows', viewing.binary, {
    HIKYO_EXTERNAL_ORIGIN: `https://localhost:${PORT_TLS}`,
    HIKYO_PAIRING_SPKI_PIN: pin,
  });

  // Only the VIEWING instance needs `instance-directory`: it is the one that
  // reads a foreign directory. The serving side's work, minting a connection
  // credential, managing the origin allowlist, is `instance-config`, which the
  // bootstrap operator already holds.
  seedDirectoryGrant(viewing.dir);
  await Promise.all([establishCredential(viewing), establishCredential(serving)]);
  mkdirSync(fileURLToPath(new URL('../.auth', import.meta.url)), { recursive: true });

  // The two administrators' TOTP ceremonies are the only waits in setup: a code
  // is single-use per (account, step) and at most one step ahead of now is
  // accepted, so each chain can outrun the clock by one step only. A and B are
  // separate accounts with separate secrets and separate ledgers, so the chains
  // run concurrently and B's waits hide inside A's longer one.
  await Promise.all([
    (async () => {
      // The fixture tenant, on the VIEWING instance, the reveal flow's subject
      // and the instance every non-#71 flow addresses. Break-glass grants run
      // through the binary on the host, which is the only path that issues a
      // grant without a session, and the bootstrap administrator holds no
      // disclosure capability by design, so something has to. It also enrols
      // the administrator's TOTP factor, which is why nothing here enrols a
      // second one.
      const seeded = await seedTenant((args) => {
        run(viewing.binary, ['admin', '--dev', 'grant', ...args], {
          cwd: viewing.dir,
          env: adminEnv(viewing),
        });
      });
      writeFileSync(SEEDED, JSON.stringify({ ...seeded, dbPath: join(viewing.dir, 'hikyo-dev.db') }));
      // A's raw setup session, after seeding's grants, which would kill it.
      await signIn(viewing);
    })(),
    (async () => {
      // The serving admin's operating capabilities, break-glass BEFORE any B
      // session, so no session is invalidated (#71). This is what lets a
      // workspace read and edit B's project once the human has authenticated
      // over there.
      grantServingAdmin(serving);

      // B enrols its own factor: it has no seeded tenant and no passkey, and
      // every #71 act below it performs is instance-scope and therefore
      // MFA-mandatory. The enrolment's confirm REISSUES a password-only session,
      // so B signs in again and answers the login challenge (#760) from its own
      // ledger, not A's.
      await signIn(serving, nextServingCode);
      await enrolTotp(serving);
      await signIn(serving, nextServingCode);

      // The operable project on B. Organisation creation grants the creator
      // admin access and invalidates that session; the helper reauthenticates
      // before building the project. The resulting MFA session remains
      // suitable for the workspace's later edit and publish operations.
      const served = await seedServingProject(serving);
      const ledger = zLedger.parse(JSON.parse(readFileSync(SERVING, 'utf8')));
      writeFileSync(SERVING, JSON.stringify({ ...ledger, ...served, dbPath: join(serving.dir, 'hikyo-dev.db') }));
    })(),
  ]);

  // B mints the connection credential A will hold. Display-once: this response
  // is the only time the value exists outside a verifier.
  const minted = await api(serving, 'POST', '/api/v1/instance/connections', {
    label: 'viewing instance',
  });
  if (typeof minted !== 'object' || minted === null || !('value' in minted)) {
    throw new Error('minting a connection credential disclosed no value');
  }
  const credential = minted.value;
  if (typeof credential !== 'string') {
    throw new Error('the minted credential is not a string');
  }

  await api(viewing, 'POST', '/api/v1/instance/remotes', {
    name: REMOTE_NAME,
    url: `https://${TLS_FRONT_HOST}:${PORT_TLS}`,
    spki_pin: pin,
    credential,
  });
  repointRemoteAtB(viewing);

  // Configure and link the browser-drivable IdP last among privileged setup
  // operations. Linking reissues the browser session without carrying its
  // earlier account step-up, so putting it before remote configuration would
  // correctly make that later instance-scope mutation fail closed.
  const oidcIssuer = await startOIDCProvider(viewing);
  await configureAndLinkOIDC(viewing, oidcIssuer);

  // A second, UNCONFIGURED IdP for the WebUI provider journey (#499): the
  // instance-admin flow configures a provider against it through the browser.
  await startWebuiIdP(viewing);

  // The shared browser session is minted LAST, and that ordering is
  // load-bearing: seeding issues break-glass grants, a grant advances the
  // principal's session generation, and every session minted before it is dead
  // by design. A storage state written earlier would hand every flow a cookie
  // the server has already disowned. It also carries B's jar, which the raw
  // setup above is the only thing that ever mints.
  await mintStorageState(serving.cookies);
}

/**
 * zSeeded and zVirtualCredential are the two files this harness writes and
 * reads back. They are PARSED, not narrowed by hand: these files cross a
 * process boundary, global setup writes them, workers read them, so they are
 * exactly the untrusted-input boundary the house rule is about, and a stale
 * file from an earlier shape should say so by name rather than surface as an
 * `undefined` in the middle of a flow.
 */
const zSeeded = z.object({
  org: z.string(),
  orgName: z.string(),
  orgB: z.string(),
  orgBName: z.string(),
  project: z.string(),
  dev: z.string(),
  prod: z.string(),
  secrets: z.array(z.string()),
  rotatable: z.string(),
  config: z.string(),
  matrixRequired: z.string(),
  token: z.string(),
  principal: z.string(),
  otpauth: z.string(),
  lastTotpStep: z.number(),
  machine: z.object({
    workload: z.string(),
    automation: z.string(),
    mintable: z.string(),
    issuer: z.string(),
    subject: z.string(),
    audience: z.string(),
  }),
  history: z.object({
    project: z.string(),
    dev: z.string(),
    staging: z.string(),
    configKey: z.string(),
    configKeyId: z.string(),
    secretKey: z.string(),
    secretKeyId: z.string(),
    secretValues: z.array(z.string()),
    tightenedKey: z.string(),
    tightenedKeyId: z.string(),
    pinnedWorkload: z.string(),
    pinnedWorkloadPrincipal: z.string(),
    spareWorkload: z.string(),
    pinExpiryDays: z.number(),
    revisionCount: z.number(),
    pinnedRevision: z.number(),
    pinExpiresAt: z.string(),
  }),
  /**
   * The instance's sqlite file. Playwright runs global setup and the workers
   * in SEPARATE PROCESSES, so a worker cannot reach the setup process's
   * variables, the path travels through the same file the rest of the
   * fixture does.
   */
  dbPath: z.string(),
});

/**
 * Fixture is the seeder's output plus what the harness that owns the temp
 * directory adds. They are two shapes because they have two authors, and
 * collapsing them would make `dbPath` look like something the API returned.
 */
export type Fixture = z.infer<typeof zSeeded>;

/** readSeed returns the fixture tenant global setup created. */
export function readSeed(): Fixture {
  return zSeeded.parse(JSON.parse(readFileSync(SEEDED, 'utf8')));
}

/**
 * zStorageState is the Playwright storage state, parsed because this harness
 * READS ITS OWN FILE BACK, `mintStorageState` has to preserve the serving
 * instance's cookies across a re-mint, and a worker calling
 * `refreshSharedSession` cannot reach the setup process's variables.
 */
const zStorageState = z.object({
  cookies: z.array(
    z.object({
      name: z.string(),
      value: z.string(),
      domain: z.string(),
      path: z.string(),
      expires: z.number(),
      httpOnly: z.boolean(),
      secure: z.boolean(),
      sameSite: z.enum(['Strict', 'Lax', 'None']),
    }),
  ),
  origins: z.array(z.unknown()),
});

/**
 * mintStorageState re-mints the VIEWING instance's browser session and leaves
 * every other origin's cookies alone.
 *
 * `keepForeign` is only passed during initial setup, when the serving jar
 * exists in memory. Every later call, `refreshSharedSession`, from a WORKER
 * process where `instances` is empty, recovers it from the file instead. The
 * file is the cross-process medium here for the same reason SEEDED and PASSKEY
 * are: a re-mint that dropped B's session would kill the workspace flow
 * halfway through the suite, from a cause several tests in the past.
 */
/**
 * beginBrowserChallenge performs the PASSWORD half of a browser sign-in in Node
 * and returns the #760 login-challenge id its second factor completes against,
 * or '' when the server minted a session outright (the account holds no factor,
 * or the instance does not require one). The challenge is completed with the
 * shared passkey in-page (see sessionScript) so a per-test login spends NO
 * single-use TOTP step: TOTP is one code per account per 30s, and a serial file
 * whose tests each run in under 30s would otherwise reserve steps faster than the
 * clock frees them until a `beforeEach` login waits out the whole test budget.
 */
async function beginBrowserChallenge(page: Page): Promise<string> {
  const login = await page.request.post(`${BASE_URL}/api/v1/auth/local/login`, {
    data: { username: ADMIN.username, password: ADMIN.password, artifact: 'browser' },
  });
  if (login.status() !== 202) {
    if (!login.ok()) {
      throw new Error(`login answered ${login.status()}`);
    }
    return '';
  }
  return z.object({ challenge_id: z.string() }).parse(await login.json()).challenge_id;
}

/**
 * establishChallengeSession completes the #760 login challenge with TOTP in Node,
 * through the page's request context so the session cookie lands in the browser
 * context before any in-page ceremony runs. Used ONLY by the initial mint, where
 * the passkey the later logins present does not yet exist, so the challenge can
 * only be answered with the seeded TOTP factor: once per suite, off the hot
 * path, so its single-use step accounting stays cheap.
 *
 * It draws through `nextTotpCode`, so every step the login spends is recorded in
 * the shared `lastTotpStep` file and a later `nextTotpCode` stays in sync with
 * the server's single-use accounting. Each draw also advances the counter, so a
 * wrong-step refusal under clock skew is recovered by drawing the next one.
 */
async function establishChallengeSession(page: Page, draw: () => Promise<string> = nextTotpCode): Promise<void> {
  const challengeId = await beginBrowserChallenge(page);
  if (challengeId === '') {
    return;
  }
  let last = '';
  for (let attempt = 0; attempt < 4; attempt++) {
    const resp = await page.request.post(
      `${BASE_URL}/api/v1/auth/login/challenge/${challengeId}/totp`,
      { data: { code: await draw() } },
    );
    if (resp.ok()) {
      return;
    }
    last = String(resp.status());
    // 401 wrong-step under skew, 409 replayed step: the next `nextTotpCode`
    // advances past it. Anything else is a real fault.
    if (resp.status() !== 401 && resp.status() !== 409) {
      throw new Error(`login challenge answered ${last}`);
    }
  }
  throw new Error(`no code accepted for the login challenge; last ${last}`);
}

async function mintStorageState(keepForeign?: readonly Cookie[]): Promise<void> {
  const initialMint = keepForeign !== undefined;
  const foreign =
    keepForeign ??
    (existsSync(STORAGE_STATE)
      ? zStorageState
          .parse(JSON.parse(readFileSync(STORAGE_STATE, 'utf8')))
          .cookies.filter((c) => c.domain !== HOST && c.domain !== `.${HOST}`)
          .map((c) => ({ ...c, sameSite: c.sameSite === 'None' ? ('Lax' as const) : c.sameSite }))
      : []);

  // A real browser, because the session this mints is a PASSKEY-BEARING one:
  // a WebAuthn ceremony needs `navigator.credentials`, which needs a browsing
  // context, and the virtual authenticator is bound to one.
  const browser = await chromium.launch();
  try {
    const context = await browser.newContext();
    const page = await context.newPage();
    await page.goto(BASE_URL);

    const cdp = await context.newCDPSession(page);
    await cdp.send('WebAuthn.enable');
    const authenticatorId = await addVirtualAuthenticator(cdp);
    if (!initialMint) {
      await cdp.send('WebAuthn.addCredential', {
        authenticatorId,
        credential: readPasskey(),
      });
    }

    // Initial mint: no passkey exists yet, so complete the challenge with TOTP in
    // Node before the in-page enrol. Every later re-mint completes the challenge
    // with the now-enrolled passkey, in-page, spending no TOTP step.
    let challengeId = '';
    if (initialMint) {
      await establishChallengeSession(page);
    } else {
      challengeId = await beginBrowserChallenge(page);
    }
    const failure = await page.evaluate(sessionScript, {
      challengeId,
      // Only the initial mint enrols, and enrolment is proved by a TOTP code for
      // the shared account's confirmed factor, drawn fresh AFTER the challenge.
      code: initialMint ? await nextTotpCode() : '',
      enrol: initialMint,
      stepUp: true,
    });
    if (failure !== null) {
      throw new Error(`establishing the shared passkey session: ${failure}`);
    }

    const { credentials } = await cdp.send('WebAuthn.getCredentials', {
      authenticatorId,
    });
    const credential = credentials[0];
    if (credential === undefined) {
      throw new Error('the virtual authenticator holds no credential after the session mint');
    }

    mkdirSync(fileURLToPath(new URL('../.auth', import.meta.url)), {
      recursive: true,
    });
    const state = await context.storageState();
    writeFileSync(
      STORAGE_STATE,
      JSON.stringify({ ...state, cookies: [...state.cookies, ...foreign] }),
    );
    writePasskey(parseCredential(credential));
  } finally {
    await browser.close();
  }
}

/**
 * zVirtualCredential is the CDP credential shape, narrowed to the members
 * `WebAuthn.addCredential` requires. It is declared here rather than imported
 * because Playwright does not export its protocol types, and it is a schema
 * rather than a type so the file this harness writes and reads back is parsed
 * at that boundary like every other one.
 */
const zVirtualCredential = z.object({
  credentialId: z.string(),
  isResidentCredential: z.boolean(),
  privateKey: z.string(),
  signCount: z.number(),
  rpId: z.string().optional(),
  // `null` is what the authenticator reports for a credential with no user
  // handle; the CDP type wants the member simply absent, so the schema accepts
  // both and normalises to absent.
  userHandle: z
    .string()
    .nullable()
    .optional()
    .transform((value) => value ?? undefined),
});

export type VirtualCredential = z.infer<typeof zVirtualCredential>;

/**
 * writePasskey stores the credential back with its advanced signature counter.
 *
 * A passkey's counter is how a CLONED authenticator is detected: the server
 * refuses an assertion whose counter did not move forward. Playwright runs the
 * same flow once per viewport project, in separate browsers, so the second
 * project's authenticator has to start where the first one stopped, exactly
 * as one physical key carried between two machines would.
 */
function writePasskey(credential: VirtualCredential): void {
  writeFileSync(PASSKEY, JSON.stringify(credential));
}

/** readPasskey returns the credential every flow's authenticator is loaded with. */
function readPasskey(): VirtualCredential {
  return zVirtualCredential.parse(JSON.parse(readFileSync(PASSKEY, 'utf8')));
}

/** parseCredential checks a CDP credential rather than asserting its shape. */
function parseCredential(value: unknown): VirtualCredential {
  return zVirtualCredential.parse(value);
}

/** Persist the shared credential, refusing a silently empty authenticator. */
export function persistSharedPasskey(
  credentials: readonly unknown[],
  sharedPasskey: VirtualCredential,
): void {
  const advanced = credentials
    .map((credential) => parseCredential(credential))
    .find((credential) => credential.credentialId === sharedPasskey.credentialId);
  if (advanced === undefined) {
    throw new Error('the shared virtual authenticator lost its passkey credential');
  }
  writePasskey(advanced);
}

/** Attach a virtual authenticator and persist the shared credential when it is loaded. */
export async function installPasskeyAuthenticator(
  page: Page,
  credential: 'shared' | 'empty' = 'shared',
): Promise<() => Promise<void>> {
  const session = await page.context().newCDPSession(page);
  await session.send('WebAuthn.enable');
  const authenticatorId = await addVirtualAuthenticator(session);
  // Most flows load the already-enrolled credential instead of enrolling
  // again. The account enrolment drill deliberately uses an empty, second
  // authenticator: creating another discoverable credential for the same user
  // on one authenticator replaces its resident entry locally.
  const sharedPasskey = credential === 'shared' ? readPasskey() : null;
  if (sharedPasskey !== null) {
    await session.send('WebAuthn.addCredential', { authenticatorId, credential: sharedPasskey });
  }
  return async () => {
    if (sharedPasskey === null) {
      return;
    }
    const { credentials } = await session.send('WebAuthn.getCredentials', { authenticatorId });
    // Persist the authenticator's advanced signature counter: replaying a seen
    // counter looks like a cloned authenticator and disables the credential.
    persistSharedPasskey(credentials, sharedPasskey);
  };
}

export async function establishSession(page: Page, stepUp = true): Promise<void> {
  // No step-up means the page carries NO passkey authenticator: the read-only
  // surfaces that assert design tokens on a clean session, and the deliberately
  // single-factor session that proves the instance-config second-factor gate.
  // Its #760 challenge can only be answered with TOTP, in Node: a handful of
  // calls, off the per-test hot path, so the single-use step accounting stays
  // cheap. The session it mints carries [password, totp] and never steps up.
  if (!stepUp) {
    await establishChallengeSession(page);
    return;
  }
  // Every other login runs in a per-test `beforeEach`, so it must stay off the
  // single-use-per-30s TOTP rate limit: complete the #760 challenge in-page with
  // the shared passkey (already loaded into the authenticator), which spends no
  // TOTP step. The same passkey then answers the step-up.
  const challengeId = await beginBrowserChallenge(page);
  const failure = await page.evaluate(sessionScript, {
    challengeId,
    code: '',
    enrol: false,
    stepUp,
  });
  if (failure !== null) {
    throw new Error(`establishing a flow session: ${failure}`);
  }
}

/**
 * sessionScript signs in, optionally enrols a passkey, and steps up, all
 * inside the page, because a WebAuthn ceremony needs `navigator.credentials`.
 *
 * `enrol` is true exactly once per suite, in global setup. The only other
 * subtlety is the synchronizer token: enrolment rotates the session AND its
 * token, so the cookie is re-read on every request instead of captured once;
 * a stale token is refused, which from out here looks exactly like a failed
 * ceremony.
 */
const sessionScript = async ({
  challengeId,
  code,
  enrol,
  stepUp,
}: {
  /**
   * A live #760 login challenge to complete with the shared passkey, in-page,
   * before anything else. Empty when the session is already minted (the initial
   * mint completes its challenge with TOTP in Node, because the passkey it will
   * enrol does not yet exist). A passkey completion spends NO TOTP step, which is
   * what keeps a per-test `beforeEach` login off the single-use-per-30s TOTP rate
   * limit.
   */
  challengeId: string;
  /** The authenticator code proving possession for the passkey enrol. */
  code: string;
  enrol: boolean;
  stepUp: boolean;
}): Promise<string | null> => {
  const csrf = (): string => {
    for (const part of document.cookie.split(';')) {
      const [name, ...rest] = part.trim().split('=');
      if (name === '__Host-hikyo-csrf') {
        return rest.join('=');
      }
    }
    return '';
  };
  const post = async (path: string, body: unknown): Promise<unknown> => {
    const resp = await fetch(path, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-Hikyo-CSRF': csrf() },
      body: JSON.stringify(body),
    });
    if (!resp.ok) {
      throw new Error(`${path} answered ${String(resp.status)}`);
    }
    return resp.json();
  };
  const b64u = (buffer: ArrayBuffer): string =>
    btoa(String.fromCharCode(...new Uint8Array(buffer)))
      .replace(/\+/g, '-')
      .replace(/\//g, '_')
      .replace(/=+$/, '');
  const unb64u = (value: string): ArrayBuffer => {
    const padded = value.replace(/-/g, '+').replace(/_/g, '/');
    const binary = atob(padded + '='.repeat((4 - (padded.length % 4)) % 4));
    const buffer = new ArrayBuffer(binary.length);
    const view = new Uint8Array(buffer);
    for (let i = 0; i < binary.length; i++) {
      view[i] = binary.charCodeAt(i);
    }
    return buffer;
  };
  // No casts: the blob is unknown until it is checked, and every member the
  // ceremony needs is read through a narrowing accessor.
  const record = (value: unknown): Record<string, unknown> => {
    if (typeof value !== 'object' || value === null) {
      throw new Error('expected an object from the server');
    }
    return { ...value };
  };
  const options = (blob: unknown): Record<string, unknown> => {
    const outer = record(blob);
    const inner = outer['publicKey'];
    return typeof inner === 'object' && inner !== null ? record(inner) : outer;
  };

  try {
    // Complete the #760 login challenge with the shared passkey when one was
    // issued (every per-test login). `navigator.credentials.get` needs the
    // browsing context, so this runs in-page; the finish op mints the browser
    // session on this context's cookies, so the enrol/step-up below run
    // authenticated. The initial mint passes an empty id: it has no passkey yet
    // and completed its challenge with TOTP in Node before this script ran.
    if (challengeId !== '') {
      const assertOptions = options(
        await post(`/api/v1/auth/login/challenge/${challengeId}/webauthn/start`, {}),
      );
      const assertion = await navigator.credentials.get({
        publicKey: {
          challenge: unb64u(String(assertOptions['challenge'])),
          rpId: String(assertOptions['rpId']),
          userVerification: 'required',
        },
      });
      if (!(assertion instanceof PublicKeyCredential)) {
        return 'the login challenge produced no assertion';
      }
      const challengeResponse = assertion.response;
      if (!(challengeResponse instanceof AuthenticatorAssertionResponse)) {
        return 'the login challenge produced the wrong response type';
      }
      await post(`/api/v1/auth/login/challenge/${challengeId}/webauthn/finish`, {
        id: assertion.id,
        rawId: b64u(assertion.rawId),
        type: assertion.type,
        response: {
          clientDataJSON: b64u(challengeResponse.clientDataJSON),
          authenticatorData: b64u(challengeResponse.authenticatorData),
          signature: b64u(challengeResponse.signature),
          userHandle: challengeResponse.userHandle === null ? null : b64u(challengeResponse.userHandle),
        },
      });
    }

    // The passkey enrol and step-up run on the live session's cookies (minted
    // just above, or by the Node TOTP completion for the initial mint).
    if (enrol) {
      // The shared account carries a confirmed TOTP factor (global setup enrols
      // it), so enrolling a passkey is proved possession-first: the service
      // requires the authenticator `code` and refuses a password alone with a
      // 400. The caller mints a fresh single-use code through `nextTotpCode`.
      const create = options(await post('/api/v1/auth/webauthn/enrol/start', { code }));
      const user = record(create['user']);
      const rp = record(create['rp']);
      const credential = await navigator.credentials.create({
        publicKey: {
          challenge: unb64u(String(create['challenge'])),
          rp: { id: String(rp['id']), name: String(rp['name'] ?? 'Hikyo') },
          user: {
            id: unb64u(String(user['id'])),
            name: String(user['name']),
            displayName: String(user['displayName'] ?? user['name']),
          },
          pubKeyCredParams: [
            { type: 'public-key', alg: -7 },
            { type: 'public-key', alg: -257 },
          ],
          authenticatorSelection: {
            userVerification: 'required',
            residentKey: 'required',
          },
          // Forwarded, not asserted here: the server must ASK for credProps,
          // or the shared passkey is recorded non-discoverable and the passkey
          // sign-in flow fails, which is the point.
          extensions: { credProps: record(create['extensions'])['credProps'] === true },
        },
      });
      if (!(credential instanceof PublicKeyCredential)) {
        return 'enrolment produced no credential';
      }
      const attestation = credential.response;
      if (!(attestation instanceof AuthenticatorAttestationResponse)) {
        return 'enrolment produced the wrong response type';
      }
      await post('/api/v1/auth/webauthn/enrol/finish', {
        id: credential.id,
        rawId: b64u(credential.rawId),
        type: credential.type,
        response: {
          clientDataJSON: b64u(attestation.clientDataJSON),
          attestationObject: b64u(attestation.attestationObject),
        },
        clientExtensionResults: credential.getClientExtensionResults(),
      });
    }

    if (!stepUp) {
      return null;
    }
    // Step up, so the session carries the webauthn factor class. `reveal` is
    // MFA-mandatory at the chokepoint and a password-only session is refused
    // there, for a reason the reveal guard is not about.
    const assertOptions = options(await post('/api/v1/auth/webauthn/step-up/start', {}));
    const assertion = await navigator.credentials.get({
      publicKey: {
        challenge: unb64u(String(assertOptions['challenge'])),
        rpId: String(assertOptions['rpId']),
        userVerification: 'required',
      },
    });
    if (!(assertion instanceof PublicKeyCredential)) {
      return 'step-up produced no assertion';
    }
    const response = assertion.response;
    if (!(response instanceof AuthenticatorAssertionResponse)) {
      return 'step-up produced the wrong response type';
    }
    await post('/api/v1/auth/webauthn/step-up/finish', {
      id: assertion.id,
      rawId: b64u(assertion.rawId),
      type: assertion.type,
      response: {
        clientDataJSON: b64u(response.clientDataJSON),
        authenticatorData: b64u(response.authenticatorData),
        signature: b64u(response.signature),
        userHandle: response.userHandle === null ? null : b64u(response.userHandle),
      },
    });
    return null;
  } catch (err) {
    return err instanceof Error ? err.message : String(err);
  }
};

/**
 * countDisclosureEvents reads the SERVER's audit trail directly.
 *
 * The surface's own "recorded this session" list is client state: it proves
 * what the UI believes, not what the trail holds, and per-key cardinality is a
 * property of the TRAIL, "never one row saying revealed 40 secrets". Asserting
 * it against the client alone would let a server that aggregated pass, which is
 * exactly the divergence the criterion exists to catch.
 *
 * `node:sqlite` is stdlib on the pinned Node, so this needs no driver and no
 * system binary. Read-only, on the instance's own file, from the process that
 * created it.
 */
export function countDisclosureEvents(): number {
  const db = openHarnessDb(readSeed().dbPath, { readOnly: true });
  try {
    const row = db
      .prepare("SELECT COUNT(*) AS n FROM audit_tenant_events WHERE type = 'disclosure.value_revealed'")
      .get();
    return zCount.parse(row).n;
  } finally {
    db.close();
  }
}

const zCount = z.object({ n: z.number() });

/**
 * nextTotpCode returns a code for a step nothing has spent yet, and records
 * that it spent it.
 *
 * Every code is single-use per (account, step), so the seeding session, this
 * harness's own step-up, the desktop project and the mobile project cannot each
 * pick "one step ahead of now" and expect all of them to be accepted. The
 * newest spent step lives in the same file the rest of the fixture does, for
 * the same reason the passkey's signature counter does: these are separate
 * processes sharing one account. The serving administrator's twin is
 * `nextServingCode`, over the SERVING file.
 *
 * The server accepts a code for the step before, at, or after now, and only if
 * that step is beyond the last one it consumed (`last_step < ?`, strictly; a
 * replay is a 409, never fed to the per-account backoff). The ledger is every
 * step this account has spent, so the current step is presentable whenever the
 * ledger is behind it, and the step after it without waiting. Only a third
 * ceremony inside one 30-second step waits, for exactly one boundary.
 */
export async function nextTotpCode(): Promise<string> {
  return drawTotpCode(SEEDED);
}

/** nextServingCode is `nextTotpCode` for the serving administrator (B). */
export async function nextServingCode(): Promise<string> {
  return drawTotpCode(SERVING);
}

/** The ledger half of the SEEDED and SERVING files; the rest passes through. */
const zLedger = z.looseObject({ otpauth: z.string(), lastTotpStep: z.number() });

async function drawTotpCode(file: string): Promise<string> {
  const ledger = zLedger.parse(JSON.parse(readFileSync(file, 'utf8')));
  const step = () => Math.floor(Date.now() / 1000 / TOTP_PERIOD);
  const want = Math.max(step(), ledger.lastTotpStep + 1);
  while (want - step() > 1) {
    await new Promise((resolve) => setTimeout(resolve, 500));
  }
  writeFileSync(file, JSON.stringify({ ...ledger, lastTotpStep: want }));
  return totpCode(ledger.otpauth, new Date(want * TOTP_PERIOD * 1000));
}

/**
 * completeSecondFactor drives the SPA login challenge (#760): after a password
 * "Sign in", an account with an enrolled authenticator lands on the second-
 * factor step. It fills a code drawn from the administrator's ledger
 * (`nextTotpCode` for A, `nextServingCode` for B) and presents it, leaving the
 * page on the authenticated shell.
 */
export async function completeSecondFactor(page: Page, draw: () => Promise<string> = nextTotpCode): Promise<void> {
  const code = page.getByLabel('Authenticator code');
  await code.waitFor();
  await code.fill(await draw());
  await page.getByRole('button', { name: 'Present code' }).click();
}

/**
 * passEnrolmentGate walks the sign-in enrolment gate (#785) an unenrolled
 * account lands on after its password under the `required` policy: re-prove
 * the password, store the recovery codes, enrol an authenticator. It returns
 * the enrolled otpauth URI once the gate has handed over to the app (callers
 * assert their own settle point), so a later sign-in can answer that account's
 * challenge with `totpCode`. The confirm spends the current time step.
 */
export async function passEnrolmentGate(page: Page, password: string): Promise<string> {
  await expect(page.getByRole('heading', { name: 'Set up a second factor' })).toBeVisible();
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: 'Continue' }).click();
  await expect(page.getByRole('heading', { name: 'Store your recovery codes' })).toBeVisible();
  await page.getByRole('checkbox').check();
  await page.getByRole('button', { name: 'Continue' }).click();
  await page.getByRole('button', { name: 'Use an authenticator app' }).click();
  const secret = await page.locator('.login__secret code').textContent();
  if (secret === null || secret === '') {
    throw new Error('the enrolment gate showed no authenticator key');
  }
  const otpauth = `otpauth://totp/Hikyo?secret=${encodeURIComponent(secret)}`;
  await page.getByLabel('Authenticator code').fill(totpCode(otpauth));
  await page.getByRole('button', { name: 'Confirm and enrol' }).click();
  // The reissued session carries no gate, so `/login` hands over to the app.
  await expect(page).not.toHaveURL(/\/login(?:\?|$)/);
  return otpauth;
}

/** Decide from the file-cookie probe whether re-minting is necessary. */
export async function refreshSharedSessionFromProbe(
  probe: () => Promise<number>,
  remint: () => Promise<void>,
): Promise<void> {
  const status = await probe();
  if (status === 200) {
    return;
  }
  if (status === 401) {
    await remint();
    return;
  }
  throw new Error(`shared session probe answered ${String(status)}`);
}

function storageStateCookieHeader(host: string): string {
  const cookies = zStorageState
    .parse(JSON.parse(readFileSync(STORAGE_STATE, 'utf8')))
    .cookies.filter((cookie) => cookie.domain === host || cookie.domain === `.${host}`);
  if (!cookies.some((cookie) => cookie.name === '__Host-hikyo')) {
    throw new Error(`the shared storage state has no session cookie for ${host}`);
  }
  return cookies.map((cookie) => `${cookie.name}=${cookie.value}`).join('; ');
}

/**
 * Repair the shared session only when its file-backed cookie is stale.
 *
 * Grant and account-security mutations invalidate every session generation,
 * while ordinary passkey ceremonies do not. Probing avoids launching a whole
 * browser for the common live-session case; any non-auth failure stays loud.
 */
export async function refreshSharedSession(): Promise<void> {
  await refreshSharedSessionFromProbe(
    async () => {
      const response = await fetch(`${BASE_URL}/api/v1/me/sessions`, {
        headers: { Cookie: storageStateCookieHeader(HOST) },
      });
      return response.status;
    },
    mintStorageState,
  );
}

/** Import the freshly verified real session before loading its passkey counter. */
export async function restoreSharedSession(page: Page): Promise<void> {
  await refreshSharedSession();
  const cookies = zStorageState
    .parse(JSON.parse(readFileSync(STORAGE_STATE, 'utf8')))
    .cookies.filter((cookie) => cookie.domain === HOST || cookie.domain === `.${HOST}`);
  for (const name of ['__Host-hikyo', '__Host-hikyo-csrf']) {
    if (!cookies.some((cookie) => cookie.name === name && cookie.value !== '')) {
      throw new Error(`the shared storage state has no ${name} cookie for ${HOST}`);
    }
  }
  await page.context().clearCookies();
  await page.context().addCookies(cookies);
}

/**
 * refreshServingSession repairs the SERVING half of the shared storage state.
 *
 * `refreshSharedSession` is the viewing instance's twin of this, and B needs
 * one for the same reason A does: a step-up on B advances its session
 * generation, the page that performed it gets the reissued cookie in its own
 * jar, and the file keeps the disowned one. The next flow to open B arrives
 * signed out, several tests away from the cause. The flow that steps up on B is
 * instance-admin's independent-owner apply; the flow that pays for it is the
 * workspace one, and on CI they are in different groups, so nothing but a whole
 * local run ever sees it.
 *
 * Probing first keeps the common live-session case to one request; a non-auth
 * status stays loud, and the re-mint answers B's login challenge exactly as
 * setup did, because every instance-scope surface on B is MFA-mandatory.
 */
export async function refreshServingSession(): Promise<void> {
  await refreshSharedSessionFromProbe(
    async () => {
      const response = await fetch(`${BASE_URL_B}/api/v1/me/sessions`, {
        headers: { Cookie: storageStateCookieHeader(HOST_B) },
      });
      return response.status;
    },
    async () => {
      const jar: Jar = { base: BASE_URL_B, host: HOST_B, cookies: [] };
      // B carries its own factor: the login answers a challenge (#760) from
      // B's ledger, not A's.
      await signIn(jar, nextServingCode);
      const state = zStorageState.parse(JSON.parse(readFileSync(STORAGE_STATE, 'utf8')));
      const kept = state.cookies.filter(
        (cookie) => cookie.domain !== HOST_B && cookie.domain !== `.${HOST_B}`,
      );
      writeFileSync(STORAGE_STATE, JSON.stringify({ ...state, cookies: [...kept, ...jar.cookies] }));
    },
  );
}

export async function stopInstance(): Promise<void> {
  const sink = mailSink;
  mailSink = null;
  let instanceCleanupError: Error | undefined;
  try {
    tlsFront?.close();
    tlsFront = null;
    oidcProcess?.kill('SIGKILL');
    oidcProcess = null;
    oidcProcess2?.kill('SIGKILL');
    oidcProcess2 = null;
    if (webuiOIDCIssuerFile !== null) {
      rmSync(webuiOIDCIssuerFile, { force: true });
      webuiOIDCIssuerFile = null;
    }
    for (const instance of instances) {
      // SIGKILL, not SIGTERM: a server still inside boot may not have installed
      // its signal handler yet, and a survivor holds the port for the NEXT run,
      // where it answers /healthz from another datastore and turns every
      // authenticated call into a 401 that looks like a credential bug.
      instance.expectedExit = true;
      instance.proc.kill('SIGKILL');
      rmSync(instance.dir, { recursive: true, force: true });
    }
    // The failure artifact is uploaded after teardown: finish each log first.
    await logsClosed(instances);
    instances = [];
  } catch (error) {
    instanceCleanupError = new Error('instance cleanup failed', { cause: error });
  }
  try {
    await sink?.stop();
  } catch (error) {
    if (instanceCleanupError !== undefined) {
      throw new AggregateError([instanceCleanupError, error], 'instance and mail sink cleanup failed');
    }
    throw error;
  }
  if (instanceCleanupError !== undefined) throw instanceCleanupError;
}
