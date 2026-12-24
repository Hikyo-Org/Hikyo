import { listKeyGroupsOp } from '@hikyo/operations';
import { createClient, createConfig } from '@hikyo/runtime-core';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { makeQueryClient, retireQueryClient } from '../app/queryClient.ts';
import { ApiError, parsed } from './client.ts';
import { revalidatingFetch } from './revalidatingFetch.ts';

const key = ['groups'];
const group = {
  id: 'kgr_01989abc-def0-7123-8123-123456789abc',
  org_id: 'org_01989abc-def0-7123-8123-123456789abc',
  project_id: 'prj_01989abc-def0-7123-8123-123456789abc',
  members: [],
  inert: true,
  created_at: '2026-08-22T08:00:00Z',
};
const list = (name: string) => JSON.stringify({ items: [{ ...group, name }], count: 1 });

/** The If-None-Match each request carried, and what the server answers next. */
let sent: (string | null)[];
let answers: (() => Response)[];
let queries: ReturnType<typeof makeQueryClient>;

const ok = (name: string, etag?: string) => () => new Response(list(name), {
  headers: { 'Content-Type': 'application/json', ...(etag === undefined ? {} : { ETag: etag }) },
});
// `Content-Length: 0` is what the workspace transport puts on its copy.
const notModified = () => new Response(null, { status: 304, headers: { 'Content-Length': '0' } });
const refused = () => new Response('{}', { status: 404, headers: { 'Content-Type': 'application/json' } });
const preflightRefused = () => { throw new TypeError('Failed to fetch'); };

const client = createClient(createConfig({
  baseUrl: 'https://remote.test',
  fetch: (input, init) => {
    sent.push(new Request(input, init).headers.get('If-None-Match'));
    const answer = answers.shift();
    if (answer === undefined) throw new Error('unexpected request');
    return Promise.resolve().then(answer);
  },
}));

async function poll(): Promise<string | undefined> {
  const data = await queries.fetchQuery({
    queryKey: key,
    staleTime: 0,
    queryFn: () => parsed(listKeyGroupsOp, {
      path: { org: group.org_id, project: group.project_id }, client, fetch: revalidatingFetch(queries, key, client),
    }),
  });
  return data.items[0]?.name;
}

beforeEach(() => {
  sent = [];
  answers = [];
  queries = makeQueryClient();
});
afterEach(() => {
  queries.clear();
  vi.unstubAllGlobals();
});

it('answers an unchanged poll from the body it holds, and takes a changed one', async () => {
  answers = [ok('before', 'W/"1"'), notModified, notModified, ok('after', 'W/"2"'), notModified];
  expect([await poll(), await poll(), await poll(), await poll(), await poll()])
    .toEqual(['before', 'before', 'before', 'after', 'after']);
  expect(sent).toEqual([null, 'W/"1"', 'W/"1"', 'W/"1"', 'W/"2"']);
});

it('drops the held body on a refusal', async () => {
  answers = [ok('before', 'W/"1"'), refused, ok('again', 'W/"1"')];
  await poll();
  await expect(poll()).rejects.toMatchObject({ status: 404 } satisfies Partial<ApiError>);
  expect(await poll()).toBe('again');
  expect(sent).toEqual([null, 'W/"1"', null]);
});

it.each([429, 503])('keeps the held body through a %i', async (status) => {
  answers = [ok('before', 'W/"1"'), () => new Response('{}', { status }), notModified];
  queries.setQueryData(key, null);
  const send = revalidatingFetch(queries, key, client);
  const read = async () => (await send('https://remote.test/listing')).status;
  expect([await read(), await read(), await read()]).toEqual([200, status, 200]);
  expect(sent).toEqual([null, 'W/"1"', 'W/"1"']);
});

it('does not repeat a failed request to this instance, which has no preflight', async () => {
  const fetch = vi.fn().mockImplementationOnce(ok('before', 'W/"1"')).mockRejectedValue(new TypeError('Failed to fetch'));
  vi.stubGlobal('fetch', fetch);
  queries.setQueryData(key, null);
  const send = revalidatingFetch(queries, key);
  await send('https://home.test/listing');
  await expect(send('https://home.test/listing')).rejects.toThrow('Failed to fetch');
  expect(fetch).toHaveBeenCalledTimes(2);
});

it('drops the held body when its session or workspace ends', async () => {
  answers = [ok('before', 'W/"1"'), ok('next owner', 'W/"1"')];
  await poll();
  retireQueryClient(queries);
  expect(await poll()).toBe('next owner');
  expect(sent).toEqual([null, null]);
});

it('never sends the header to a remote that shows no ETag', async () => {
  answers = [ok('one'), ok('two')];
  expect([await poll(), await poll()]).toEqual(['one', 'two']);
  expect(sent).toEqual([null, null]);
});

it('asks again without the header when a rolled-back remote refuses the preflight', async () => {
  answers = [ok('before', 'W/"1"'), preflightRefused, ok('after'), ok('later')];
  expect([await poll(), await poll(), await poll()]).toEqual(['before', 'after', 'later']);
  expect(sent).toEqual([null, 'W/"1"', null, null]);
});

it('reports an unreachable server', async () => {
  answers = [ok('before', 'W/"1"'), preflightRefused, preflightRefused];
  await poll();
  await expect(poll()).rejects.toThrow('SDK call completed without an HTTP response');
  expect(sent).toEqual([null, 'W/"1"', null]);
});
