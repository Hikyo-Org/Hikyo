// @vitest-environment happy-dom
import type { QueryClient } from '@tanstack/react-query';
import { act } from 'react';
import { MemoryRouter, useNavigate } from 'react-router';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { renderForm, settleTask, typeInto } from '../testkit/renderForm.tsx';
import { makeQueryClient } from '../app/queryClient.ts';
import { CLILogin } from './CLILogin.tsx';

const auth = vi.hoisted(() => ({ revision: 0, anonymous: false, epoch: 'browser-one', endSession: vi.fn() }));
vi.mock('../app/AuthProvider.tsx', () => ({
  useAuth: () => ({
    state: auth.anonymous ? { status: 'anonymous' } : { status: 'authenticated', sessionEpoch: auth.epoch },
    identity: { principal: { display_name: 'Alice' } },
    captureTransition: () => ({ revision: auth.revision }),
    endSession: auth.endSession,
  }),
}));
vi.mock('./Login.tsx', () => ({
  Login: ({ returnTo, providerHint, signInOnly }: { returnTo: string; providerHint?: string; signInOnly: boolean }) =>
    <p data-return-to={returnTo} data-provider={providerHint} data-sign-in-only={String(signInOnly)}>Existing sign-in</p>,
}));
const fetcher = vi.fn<typeof fetch>();
const cleanups: Array<() => Promise<void>> = [];
const state = 'A'.repeat(43);
function response(body: object, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}
function transaction(reference = state) {
  return {
    reference,
    transport: reference === state ? 'loopback' : 'device',
    redirect_uri: reference === state ? 'http://127.0.0.1:12345/callback' : '',
    instance: 'https://instance.example',
    expires_at: new Date(Date.now() + 60_000).toISOString(),
  };
}
function NextRequest() {
  const navigate = useNavigate();
  return (
    <button onClick={() => void navigate('/login/cli?user_code=JKMNPQRS')}>Next request</button>
  );
}
function screen(query: string) {
  return (
    <MemoryRouter initialEntries={[`/login/cli?${query}`]}>
      <CLILogin />
      <NextRequest />
    </MemoryRouter>
  );
}
async function mount(query: string, client?: QueryClient) {
  const view = await renderForm(screen(query), client === undefined ? {} : { client });
  cleanups.push(view.unmount);
  await settleTask();
  return view;
}
function approve(container: HTMLElement) {
  const button = [...container.querySelectorAll('button')].find(
    (node) => node.textContent === 'Authorize sign-in',
  );
  if (button === undefined) throw new Error('missing approval');
  return button;
}
beforeEach(() => {
  auth.revision = 0;
  auth.anonymous = false;
  auth.epoch = 'browser-one';
  auth.endSession.mockReset();
  fetcher.mockReset();
  vi.stubGlobal('fetch', fetcher);
});
afterEach(async () => {
  for (const cleanup of cleanups.splice(0)) await cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it.each([`state=${state}`, 'user_code=ABCDEFGH'])('recovers assurance refusal through sign-out and explicit sign-in approval: %s', async (query) => {
  const reference = query.startsWith('state=') ? state : 'ABCDEFGH';
  const displayed = transaction(reference);
  let approvals = 0;
  fetcher.mockImplementation(async (input) => {
    if (!(input instanceof Request)) throw new Error('expected a request');
    if (input.url.endsWith('/logout')) return new Response(null, { status: 204 });
    if (input.method === 'GET') return response(displayed);
    approvals += 1;
    return approvals === 1
      ? response({ error: { code: 'cli_login_factor_required', message: 'complete an enrolled factor before authorizing the CLI', detail: 'Use your authenticator or passkey to finish signing in.' } }, 400)
      : response({ code: reference === state ? 'hik_1_hc_test' : '', state: reference, redirect_uri: displayed.redirect_uri });
  });
  auth.endSession.mockImplementation(() => { auth.anonymous = true; auth.revision += 1; });
  const navigate = vi.spyOn(globalThis.location, 'assign').mockImplementation(() => {});
  const path = `${query}&provider=oidc%3Acorp`;
  const view = await mount(path);
  await act(async () => approve(view.container).click());
  await settleTask();
  expect(view.container.textContent).toContain('needs an enrolled second factor');
  const retry = [...view.container.querySelectorAll('button')].find((node) => node.textContent === 'Sign out and sign in again');
  if (retry === undefined) throw new Error('missing sign-in recovery');
  await act(async () => retry.click());
  await settleTask();
  expect(auth.endSession).toHaveBeenCalledWith({ revision: 0 });
  await view.rerender(screen(path));
  const login = view.container.querySelector('[data-return-to]');
  expect(login?.getAttribute('data-return-to')).toBe(`/login/cli?${path}`);
  expect(login?.getAttribute('data-provider')).toBe('oidc:corp');
  expect(login?.getAttribute('data-sign-in-only')).toBe('true');
  // The existing sign-in ceremony returns a new browser epoch. It must not
  // approve the pending CLI request automatically after completing MFA.
  auth.anonymous = false;
  auth.epoch = 'browser-two';
  await view.rerender(screen(path));
  await settleTask();
  expect(approvals).toBe(1);
  await act(async () => approve(view.container).click());
  await settleTask();
  expect(approvals).toBe(2);
  if (reference === state) expect(navigate).toHaveBeenCalledOnce();
  else expect(view.container.textContent).toContain('Sign-in approved');
});

it('retains the held session and retry when recovery sign-out fails', async () => {
  const displayed = transaction();
  fetcher.mockImplementation(async (input) => {
    if (!(input instanceof Request)) throw new Error('expected a request');
    if (input.url.endsWith('/logout')) return response({ error: { code: 'service_unavailable', message: 'temporarily unavailable' } }, 503);
    return input.method === 'GET' ? response(displayed) : response({ error: { code: 'cli_login_factor_required', message: 'complete an enrolled factor before authorizing the CLI', detail: 'Sign in again to complete your enrolled factor.' } }, 400);
  });
  const { container } = await mount(`state=${state}`);
  await act(async () => approve(container).click());
  await settleTask();
  const retry = [...container.querySelectorAll('button')].find((node) => node.textContent === 'Sign out and sign in again');
  if (retry === undefined) throw new Error('missing sign-in recovery');
  await act(async () => retry.click());
  await settleTask();
  expect(auth.endSession).not.toHaveBeenCalled();
  expect(container.querySelector('[data-return-to]')).toBeNull();
  expect(container.textContent).toContain('Sign-out failed');
  expect(retry.disabled).toBe(false);
});

it('names a throttled approval as a rate limit and lets it be retried', async () => {
  let approvals = 0;
  const displayed = transaction();
  fetcher.mockImplementation(async (input) => {
    if (!(input instanceof Request)) throw new Error('expected a request');
    if (input.method === 'GET') return response(displayed);
    approvals += 1;
    return new Response(JSON.stringify({ error: { code: 'too_many_requests', message: 'too many requests' } }), {
      status: 429,
      headers: { 'Content-Type': 'application/json', 'Retry-After': '23' },
    });
  });
  const { container } = await mount(`state=${state}`);
  await act(async () => approve(container).click());
  await settleTask();
  expect(container.textContent).toContain('Too many requests. Wait 23 s, then try again.');
  expect(container.textContent).not.toContain('may have expired');
  expect(approve(container).disabled).toBe(false);
  await act(async () => approve(container).click());
  await settleTask();
  expect(approvals).toBe(2);
});

it('names the rate limit while the app query client is still retrying the page load', async () => {
  fetcher.mockImplementation(async () =>
    new Response(JSON.stringify({ error: { code: 'too_many_requests', message: 'too many requests' } }), {
      status: 429,
      headers: { 'Content-Type': 'application/json', 'Retry-After': '23' },
    }),
  );
  const { container } = await mount(`state=${state}`, makeQueryClient());
  expect(container.textContent).toContain('Too many requests. Retrying automatically in 23 s.');
  expect(container.textContent).not.toContain('Loading');
});

it('keeps the consent page when a later read of the request is throttled', async () => {
  let throttled = false;
  const displayed = transaction();
  fetcher.mockImplementation(async () =>
    throttled
      ? new Response(JSON.stringify({ error: { code: 'too_many_requests', message: 'too many requests' } }), {
          status: 429,
          headers: { 'Content-Type': 'application/json' },
        })
      : response(displayed),
  );
  const { container, client } = await mount(`state=${state}`);
  throttled = true;
  await act(async () => client.refetchQueries({ queryKey: ['cli-login'] }));
  await settleTask();
  expect(container.textContent).not.toContain('may have expired');
  expect(approve(container).disabled).toBe(false);
});

it.each([
  ['bad_request', 400],
  ['cli_login_factor_required', 403],
])('does not treat %s at %s as a recoverable approval refusal', async (code, status) => {
  fetcher.mockImplementation(async (input) => {
    if (!(input instanceof Request)) throw new Error('expected a request');
    return input.method === 'GET' ? response(transaction()) : response({ error: {
      code, message: 'refused',
      detail: 'Complete your enrolled authenticator or passkey before authorizing the CLI. Sign out and sign in again.',
    } }, status);
  });
  const { container } = await mount(`state=${state}`);
  await act(async () => approve(container).click());
  await settleTask();
  expect(container.textContent).toContain('This request may have expired, already been used');
  expect(container.textContent).not.toContain('Sign out and sign in again');
  expect(auth.endSession).not.toHaveBeenCalled();
});

it('shows server consent metadata and ignores callback/instance URL fields', async () => {
  fetcher.mockResolvedValue(response(transaction()));
  const { container } = await mount(
    `state=${state}&instance=attacker&redirect_uri=https://attacker.example`,
  );
  expect(container.textContent).toContain('https://instance.example');
  expect(container.textContent).toContain('Separate session for that client');
  expect(container.textContent).not.toContain('attacker');
  expect(approve(container).disabled).toBe(false);
});
it('rejects malformed state before reading a transaction', async () => {
  const { container } = await mount('state=short');
  expect(container.textContent).toContain('Nothing to authorize');
  expect(fetcher).not.toHaveBeenCalled();
});
it('enters and names the human device code without showing a device secret', async () => {
  fetcher.mockResolvedValue(response(transaction('ABCDEFGH')));
  const { container } = await mount('device=1&provider=oidc:corp');
  const input = container.querySelector('input');
  if (input === null) throw new Error('missing code input');
  await act(async () => typeInto(input, 'abcd-efgh'));
  await act(async () =>
    container
      .querySelector('form')
      ?.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })),
  );
  await settleTask();
  expect(container.textContent).toContain('ABCDEFGH');
  expect(container.textContent).not.toContain('device_code');
});
it('re-reads consent and refuses a changed callback before approval', async () => {
  const displayed = transaction();
  fetcher
    .mockResolvedValueOnce(response(displayed))
    .mockResolvedValueOnce(
      response({ ...displayed, redirect_uri: 'http://127.0.0.1:45678/other' }),
    );
  const { container } = await mount(`state=${state}`);
  await act(async () => approve(container).click());
  await settleTask();
  expect(container.textContent).toContain('could not be completed');
  expect(
    fetcher.mock.calls.every(([input]) => input instanceof Request && input.method === 'GET'),
  ).toBe(true);
});
it('finishes device approval without caching the approval response', async () => {
  const displayed = transaction('ABCDEFGH');
  fetcher
    .mockResolvedValueOnce(response(displayed))
    .mockResolvedValueOnce(response(displayed))
    .mockResolvedValueOnce(response({ code: '', state: 'ABCDEFGH', redirect_uri: '' }));
  const { container, client } = await mount('user_code=ABCDEFGH');
  await act(async () => approve(container).click());
  await settleTask();
  expect(container.textContent).toContain('Sign-in approved');
  expect(client.getMutationCache().getAll()).toHaveLength(0);
});
it('does not approve after the browser session changed during the metadata refresh', async () => {
  const displayed = transaction();
  fetcher.mockResolvedValueOnce(response(displayed)).mockImplementationOnce(async () => {
    auth.revision += 1;
    return response(displayed);
  });
  const { container } = await mount(`state=${state}`);
  await act(async () => approve(container).click());
  await settleTask();
  expect(fetcher).toHaveBeenCalledTimes(2);
  expect(container.textContent).toContain('could not be completed');
});

it('cancels in an ordinary browser tab without sending approval', async () => {
  fetcher.mockResolvedValue(response(transaction()));
  const { container } = await mount(`state=${state}`);
  const cancel = [...container.querySelectorAll('button')].find(
    (node) => node.textContent === 'Cancel',
  );
  if (cancel === undefined) throw new Error('missing cancel');
  await act(async () => cancel.click());
  expect(container.textContent).toContain('Sign-in cancelled');
  expect(
    fetcher.mock.calls.every(([input]) => input instanceof Request && input.method === 'GET'),
  ).toBe(true);
});
it('requires a separate approval after the route changes to another device request', async () => {
  const first = transaction('ABCDEFGH');
  fetcher
    .mockResolvedValueOnce(response(first))
    .mockResolvedValueOnce(response(first))
    .mockResolvedValueOnce(response({ code: '', state: 'ABCDEFGH', redirect_uri: '' }))
    .mockResolvedValue(response(transaction('JKMNPQRS')));
  const { container } = await mount('user_code=ABCDEFGH');
  await act(async () => approve(container).click());
  await settleTask();
  expect(container.textContent).toContain('Sign-in approved');
  const next = [...container.querySelectorAll('button')].find(
    (node) => node.textContent === 'Next request',
  );
  if (next === undefined) throw new Error('missing next request');
  await act(async () => next.click());
  await settleTask();
  expect(container.textContent).not.toContain('Sign-in approved');
  expect(container.textContent).toContain('JKMNPQRS');
  expect(approve(container).disabled).toBe(false);
});

it('refuses mismatched transaction metadata without consent', async () => {
  fetcher.mockResolvedValue(response({ ...transaction(), reference: 'B'.repeat(43) }));
  const { container } = await mount(`state=${state}`);
  expect(container.textContent).toContain('Sign-in could not be completed');
  expect(
    [...container.querySelectorAll('button')].some(
      (node) => node.textContent === 'Authorize sign-in',
    ),
  ).toBe(false);
});

it('refuses malformed expiry metadata without consent', async () => {
  fetcher.mockResolvedValue(response({ ...transaction(), expires_at: 'invalid' }));
  const { container } = await mount(`state=${state}`);
  expect(container.textContent).toContain('Sign-in could not be completed');
  expect(
    [...container.querySelectorAll('button')].some(
      (node) => node.textContent === 'Authorize sign-in',
    ),
  ).toBe(false);
});

it('refuses a transaction the server reports expired before showing consent', async () => {
  fetcher.mockResolvedValue(response({ error: 'forbidden' }, 403));
  const { container } = await mount(`state=${state}`);
  expect(container.textContent).toContain('Sign-in could not be completed');
  expect(
    [...container.querySelectorAll('button')].some(
      (node) => node.textContent === 'Authorize sign-in',
    ),
  ).toBe(false);
});

it.each(['refresh', 'approval'])(
  'keeps the server expiry refusal at %s authoritative',
  async (leg) => {
    const displayed = transaction('ABCDEFGH');
    fetcher.mockResolvedValueOnce(response(displayed));
    if (leg === 'approval') fetcher.mockResolvedValueOnce(response(displayed));
    fetcher.mockResolvedValueOnce(response({ error: 'forbidden' }, 403));
    const { container } = await mount('user_code=ABCDEFGH');
    await act(async () => approve(container).click());
    await settleTask();
    expect(container.textContent).toContain('Sign-in could not be completed');
    expect(container.textContent).not.toContain('Sign-in approved');
    expect(
      fetcher.mock.calls.map(([input]) => (input instanceof Request ? input.method : 'invalid')),
    ).toEqual(leg === 'approval' ? ['GET', 'GET', 'POST'] : ['GET', 'GET']);
  },
);

it('does not carry a failed approval into the next request', async () => {
  const displayed = transaction();
  fetcher.mockResolvedValueOnce(response(displayed))
    .mockResolvedValueOnce(response({ ...displayed, redirect_uri: 'http://127.0.0.1:45678/other' }))
    .mockResolvedValue(response(transaction('JKMNPQRS')));
  const { container } = await mount(`state=${state}`);
  await act(async () => approve(container).click());
  await settleTask();
  expect(container.textContent).toContain('could not be completed');
  const next = [...container.querySelectorAll('button')].find((node) => node.textContent === 'Next request');
  if (next === undefined) throw new Error('missing next request');
  await act(async () => next.click());
  await settleTask();
  expect(container.textContent).toContain('JKMNPQRS');
  expect(approve(container).disabled).toBe(false);
});

it('retires an in-flight approval when the route changes to a new request', async () => {
  const displayed = transaction();
  let release: (value: Response) => void = () => { throw new Error('no pending request'); };
  const pending = new Promise<Response>((resolve) => { release = resolve; });
  fetcher.mockResolvedValueOnce(response(displayed)).mockReturnValueOnce(pending)
    .mockResolvedValue(response(transaction('JKMNPQRS')));
  const { container } = await mount(`state=${state}`);
  await act(async () => approve(container).click());
  const next = [...container.querySelectorAll('button')].find((node) => node.textContent === 'Next request');
  if (next === undefined) throw new Error('missing next request');
  await act(async () => next.click());
  await settleTask();
  expect(container.textContent).toContain('JKMNPQRS');
  expect(approve(container).disabled).toBe(false);
  await act(async () => release(response(displayed)));
  await settleTask();
  expect(container.textContent).not.toContain('could not be completed');
  expect(approve(container).disabled).toBe(false);
  expect(fetcher.mock.calls.every(([input]) => input instanceof Request && input.method === 'GET')).toBe(true);
});

it('approves a server-live request even when the browser clock is a day ahead', async () => {
  const displayed = transaction('ABCDEFGH');
  const clock = vi.spyOn(Date, 'now').mockReturnValue(Date.now() + 24 * 60 * 60 * 1000);
  try {
    fetcher
      .mockResolvedValueOnce(response(displayed))
      .mockResolvedValueOnce(response(displayed))
      .mockResolvedValueOnce(response({ code: '', state: 'ABCDEFGH', redirect_uri: '' }));
    const { container } = await mount('user_code=ABCDEFGH');
    await act(async () => approve(container).click());
    await settleTask();
    expect(container.textContent).toContain('Sign-in approved');
  } finally {
    clock.mockRestore();
  }
});
