import assert from 'node:assert/strict';
import { test } from 'node:test';
import { precacheCeilingBytes, precacheHeadroomWarnings } from './build-pwa.mjs';

test('the precache ceiling is 6 MiB', () => {
  assert.equal(precacheCeilingBytes, 6 * 1024 * 1024);
});

test('a precached file over 90% of the ceiling fails the build', () => {
  const limit = Math.floor(precacheCeilingBytes * 0.9);
  const warnings = precacheHeadroomWarnings([
    { url: 'api/search.json', size: limit + 1 },
    { url: 'index.html', size: 1024 },
  ]);
  assert.equal(warnings.length, 1);
  assert.match(warnings[0], /^api\/search\.json is \d+ bytes, over 90% /);
});

test('files at or under 90% of the ceiling pass', () => {
  const limit = Math.floor(precacheCeilingBytes * 0.9);
  assert.deepEqual(precacheHeadroomWarnings([{ url: 'api/search.json', size: limit }]), []);
});
