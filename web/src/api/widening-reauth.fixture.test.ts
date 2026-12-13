import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';
import { z } from 'zod';
import { WIDENING_REAUTH_OPENING } from './rules.ts';

// The server's refusal details, pinned to its constants by
// internal/service/widening_reauth_fixture_test.go.
const fixture = z
  .object({ widening: z.string(), new_environment: z.string() })
  .parse(JSON.parse(readFileSync(new URL('../../../internal/service/testdata/widening_reauth.json', import.meta.url), 'utf8')));

it('opens every machine widening refusal the server sends the way the web matches it (#1447)', () => {
  expect(fixture.widening).toBe(`${WIDENING_REAUTH_OPENING}, then retry (%s)`);
  expect(fixture.new_environment.startsWith(`${WIDENING_REAUTH_OPENING}:`)).toBe(true);
});
