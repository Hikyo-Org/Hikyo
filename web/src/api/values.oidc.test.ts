// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { OIDC_REAUTH_REFUSED } from './oidcChannel.ts';
import { runOIDCCeremony } from './values.ts';

class TestBroadcastChannel {
  static latest: TestBroadcastChannel | undefined;
  readonly name: string;
  onmessage: ((event: MessageEvent<unknown>) => void) | null = null;
  closed = false;

  constructor(name: string) {
    this.name = name;
    TestBroadcastChannel.latest = this;
  }

  close() {
    this.closed = true;
  }

  emit(data: unknown) {
    this.onmessage?.({ data } as MessageEvent<unknown>);
  }
}

class TestPopup {
  opener: unknown = {};
  readonly close = vi.fn();
  readonly location = { replace: vi.fn() };
}

let popup = new TestPopup();

function oidcStartResponse(): Response {
  return new Response(
    JSON.stringify({ authorization_url: 'https://idp.example/authorize?state=state-195' }),
    { status: 200, headers: { 'Content-Type': 'application/json' } },
  );
}

async function startedCeremony(): Promise<{ pending: Promise<void> }> {
  const pending = runOIDCCeremony('strict', 'env-production');
  await vi.waitFor(() => {
    expect(TestBroadcastChannel.latest?.name).toBe('hikyo-oidc:state-195');
  });
  return { pending };
}

beforeEach(() => {
  TestBroadcastChannel.latest = undefined;
  popup = new TestPopup();
  vi.stubGlobal('BroadcastChannel', TestBroadcastChannel);
  vi.stubGlobal('open', vi.fn(() => popup));
  vi.spyOn(globalThis, 'fetch').mockResolvedValue(oidcStartResponse());
  globalThis.history.replaceState({}, '', '/values');
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('runOIDCCeremony', () => {
  it('closes the consent popup and channel when its task is retired', async () => {
    const controller = new AbortController();
    const pending = runOIDCCeremony('strict', 'env-production', { requirePopup: true, signal: controller.signal });
    const rejected = expect(pending).rejects.toThrow('retired');
    await vi.waitFor(() => expect(TestBroadcastChannel.latest).toBeDefined());
    controller.abort(new Error('retired'));
    await rejected;
    expect(popup.close).toHaveBeenCalledExactlyOnceWith();
    expect(TestBroadcastChannel.latest?.closed).toBe(true);
  });
  it('refuses a blocked consent popup before starting a transaction or navigating away', async () => {
    vi.stubGlobal('open', vi.fn(() => null));
    const assign = vi.spyOn(globalThis.location, 'assign');
    await expect(runOIDCCeremony('strict', 'env-production', { requirePopup: true })).rejects.toThrow('Allow popups');
    expect(globalThis.fetch).not.toHaveBeenCalled();
    expect(assign).not.toHaveBeenCalled();
  });
  it('resolves only for the matching successful callback message', async () => {
    const { pending } = await startedCeremony();
    TestBroadcastChannel.latest?.emit({ state: 'some-other-state', ok: true });
    expect(TestBroadcastChannel.latest?.closed).toBe(false);
    TestBroadcastChannel.latest?.emit({ state: 'state-195', ok: true });

    await expect(pending).resolves.toBeUndefined();
    expect(TestBroadcastChannel.latest?.closed).toBe(true);
    expect(popup.opener).toBeNull();
    expect(popup.location.replace).toHaveBeenCalledWith(
      'https://idp.example/authorize?state=state-195',
    );
  });

  it('surfaces a callback refusal', async () => {
    const { pending } = await startedCeremony();
    TestBroadcastChannel.latest?.emit({ state: 'state-195', ok: false, error: 'unauthenticated' });

    await expect(pending).rejects.toMatchObject({ name: 'OIDCCeremonyError', message: OIDC_REAUTH_REFUSED });
    // The provider may have accepted: the text blames neither side.
    expect(OIDC_REAUTH_REFUSED).not.toMatch(/provider refused/i);
    expect(TestBroadcastChannel.latest?.closed).toBe(true);
  });

  it('times out and closes the channel after the OIDC transaction lifetime', async () => {
    vi.useFakeTimers();
    const { pending } = await startedCeremony();
    const refusal = expect(pending).rejects.toMatchObject({
      name: 'OIDCCeremonyError', message: 'The identity provider sign-in timed out. Try again.',
    });
    await vi.advanceTimersByTimeAsync(10 * 60 * 1_000);

    await refusal;
    expect(TestBroadcastChannel.latest?.closed).toBe(true);
  });

  it('says how to recover from a refused start', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(JSON.stringify({ code: 'unauthenticated', message: 'unauthenticated' }), {
        status: 401,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    await expect(runOIDCCeremony('strict', 'env-production')).rejects.toThrow(
      'The identity provider may be unreachable, or your session may have ended. Do not sign out: try again in a moment.',
    );
    expect(popup.close).toHaveBeenCalledOnce();
  });

  it('names the remedy when the provider row has no assurance policy', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(JSON.stringify({ error: { code: 'conflict', message: 'the current state of this resource refuses the request' } }), {
        status: 409,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    await expect(runOIDCCeremony('google', 'env-production')).rejects.toThrow('Use a passkey or an authenticator code instead');
    expect(popup.close).toHaveBeenCalledOnce();
  });

  it('does not offer a passkey for an incident when the provider row has no assurance policy', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(JSON.stringify({ error: { code: 'conflict', message: 'the current state of this resource refuses the request' } }), {
        status: 409,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    await expect(runOIDCCeremony('google', 'incident:inc_1')).rejects.toThrow('Set a password or add an authenticator');
    expect(popup.close).toHaveBeenCalledOnce();
  });
});
