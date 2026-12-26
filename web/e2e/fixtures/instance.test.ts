import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { describe, expect, it, vi } from 'vitest';

import {
  fixtureEnvironment,
  idpIssuerMatchesRequestedPort,
  persistSharedPasskey,
  refreshSharedSessionFromProbe,
  type VirtualCredential,
  waitForHealthz,
} from './instance.ts';

describe('security fixture child environment', () => {
  const ambient = {
    PATH: '/fixture/toolchain/bin', HOME: '/fixture/host-home', TMPDIR: '/fixture/host-temp',
    GH_TOKEN: 'hostile-github-fixture-token', AWS_SECRET_ACCESS_KEY: 'hostile-provider-fixture-token',
    HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE: '500', HIKYO_DEV_SERVICE_BUDGETS_DISABLED: 'true',
    HIKYO_DEV_ADAPTER_FAKE_PROVIDER: 'true', HIKYO_SECOND_FACTOR: 'optional',
    HIKYO_ROOT_KEY: 'hostile-root-key-fixture', HIKYO_DB: 'hostile-datastore-fixture',
  };

  it('drops ambient credentials and policy overrides, and owns HOME and temporary storage', () => {
    expect(fixtureEnvironment('security', '/fixture/owned', 'http://localhost:28789', ambient)).toEqual({
      PATH: '/fixture/toolchain/bin', HOME: '/fixture/owned', TMPDIR: '/fixture/owned',
      XDG_CACHE_HOME: '/fixture/owned/cache', HIKYO_EXTERNAL_ORIGIN: 'http://localhost:28789',
    });
  });

  it('preserves existing flow defaults and ambient inheritance only for the flow profile', () => {
    expect(fixtureEnvironment('flows', '/fixture/owned', 'http://localhost:28789', ambient)).toEqual({
      ...ambient, HIKYO_EXTERNAL_ORIGIN: 'http://localhost:28789',
      HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE: '2000',
    });
  });

  it('does not inherit the flow source allowance into the real-limit security profile', () => {
    const flows = fixtureEnvironment('flows', '/fixture/flow', 'http://localhost:28789', ambient);
    expect(fixtureEnvironment('security', '/fixture/security', 'http://localhost:28789', flows))
      .not.toHaveProperty('HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE');
  });
});

describe('stories fixture child environment', () => {
  const dsn = 'postgres://hikyo:hikyo@127.0.0.1:5432/hikyo_test?sslmode=disable';

  it('serves from the supplied PostgreSQL datastore with its own state directory and CLI socket', () => {
    const environment = fixtureEnvironment('stories', '/fixture/owned', 'http://localhost:28789', {
      PATH: '/fixture/toolchain/bin', HIKYO_DB: 'sqlite:hostile.db', HIKYO_STORIES_POSTGRES_DSN: dsn,
      HOME: '/hostile/home', HIKYO_DEV_ADAPTER_FAKE_PROVIDER: 'true',
    });
    expect(environment).toEqual({
      PATH: '/fixture/toolchain/bin', HOME: '/fixture/owned', TMPDIR: '/fixture/owned',
      XDG_CACHE_HOME: '/fixture/owned/cache', HIKYO_EXTERNAL_ORIGIN: 'http://localhost:28789',
      HIKYO_DEV_ADMISSION_PER_IP_PER_MINUTE: '2000',
      HIKYO_DB: dsn, HIKYO_UPGRADE_STATE_DIR: '/fixture/owned', HIKYO_CLI_SOCKET: '/fixture/owned/cli.sock',
    });
  });

  it('refuses to start without a datastore', () => {
    expect(() => fixtureEnvironment('stories', '/fixture/owned', 'http://localhost:28789', {}))
      .toThrow('HIKYO_STORIES_POSTGRES_DSN is required');
  });
});

describe('fake IdP issuer binding', () => {
  it('accepts the actual loopback port when the OS assigns it', () => {
    expect(idpIssuerMatchesRequestedPort('http://127.0.0.1:54321', 0)).toBe(true);
  });

  it('requires an explicitly requested port to match', () => {
    expect(idpIssuerMatchesRequestedPort('http://127.0.0.1:45792', 45792)).toBe(true);
    expect(idpIssuerMatchesRequestedPort('http://127.0.0.1:45793', 45792)).toBe(false);
  });

  it('rejects malformed, non-loopback, and unbound issuers', () => {
    expect(idpIssuerMatchesRequestedPort('not a URL', 0)).toBe(false);
    expect(idpIssuerMatchesRequestedPort('http://localhost:54321', 0)).toBe(false);
    expect(idpIssuerMatchesRequestedPort('http://127.0.0.1:0', 0)).toBe(false);
  });
});

const credential: VirtualCredential = {
  credentialId: 'shared-passkey',
  isResidentCredential: true,
  privateKey: 'private-key',
  rpId: 'localhost',
  signCount: 1,
  userHandle: 'user',
};

describe('shared passkey persistence', () => {
  it('throws when the authenticator no longer holds the shared credential', () => {
    expect(() => persistSharedPasskey([], credential)).toThrow(
      'the shared virtual authenticator lost its passkey credential',
    );
  });
});

describe('shared session refresh decision', () => {
  it('does not re-mint a live file-backed session', async () => {
    const remint = vi.fn();

    await refreshSharedSessionFromProbe(async () => 200, remint);

    expect(remint).not.toHaveBeenCalled();
  });

  it('re-mints only when the file-backed session is unauthenticated', async () => {
    const remint = vi.fn();

    await refreshSharedSessionFromProbe(async () => 401, remint);

    expect(remint).toHaveBeenCalledOnce();
  });

  it('fails loud when the probe itself fails', async () => {
    const remint = vi.fn();

    await expect(refreshSharedSessionFromProbe(async () => 500, remint)).rejects.toThrow(
      'shared session probe answered 500',
    );
    expect(remint).not.toHaveBeenCalled();
  });
});

describe('instance boot wait', () => {
  /** Serves /healthz at once and /readyz only from the second request, calling `booted` just before that. */
  async function bootAgainst(booted: (dir: string) => void): Promise<void> {
    const dir = mkdtempSync(join(tmpdir(), 'hikyo-boot-wait-'));
    let readyRequests = 0;
    const server = createServer((request, response) => {
      if (request.url === '/readyz') {
        readyRequests += 1;
        if (readyRequests === 1) {
          response.writeHead(503).end('migrating');
          return;
        }
        booted(dir);
      }
      response.end('ok');
    });
    try {
      await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
      const address = server.address();
      if (address === null || typeof address === 'string') throw new Error('the test server has no port');
      const base = `http://127.0.0.1:${String(address.port)}`;
      await waitForHealthz({ dir, base, operationalBase: base, proc: { exitCode: null, signalCode: null } }, 5_000);
    } finally {
      server.closeAllConnections();
      await new Promise((resolve) => server.close(resolve));
      rmSync(dir, { recursive: true, force: true });
    }
  }

  it('accepts a server that answers healthz before it creates its root key', async () => {
    await expect(bootAgainst((dir) => writeFileSync(join(dir, 'hikyo-dev.rootkey'), 'key'))).resolves.toBeUndefined();
  });

  it('refuses a ready server that wrote no root key into this instance directory', async () => {
    await expect(bootAgainst(() => undefined)).rejects.toThrow('something else is already serving');
  });
});
