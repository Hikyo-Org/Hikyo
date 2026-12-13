import { randomBytes } from 'node:crypto';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { z } from 'zod';

import { fixtureApiCall, zFixtureStaged } from '../fixtures/api.ts';
import type { EnrolledAccount } from '../fixtures/accounts.ts';

const zId = z.object({ id: z.string() });
const zAny = z.object({}).passthrough();

/** A project with one published config value, built through the API as `admin` (a stepped-up org admin). */
export type Project = { org: string; project: string; env: string; path: string };

export async function publishedProject(admin: EnrolledAccount, org: string, key = 'LOG_LEVEL', value = 'info'): Promise<Project> {
  const call = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
    fixtureApiCall(admin.bearer, method, path, schema, body);
  const tag = randomBytes(3).toString('hex');
  const { id: project } = await call('POST', `/api/v1/orgs/${org}/projects`, zId, { name: `story-${tag}` });
  const path = `/api/v1/orgs/${org}/projects/${project}`;
  const { id: env } = await call('POST', `${path}/environments`, zId, { name: 'staging' });
  await call('POST', `${path}/keys`, zId, { name: key, classification: 'config', folder_path: 'app', declaration: { rule: { type: 'string' } } });
  const staged = await call('PUT', `${path}/environments/${env}/values/${key}`, zFixtureStaged, { value });
  await call('POST', `${path}/environments/${env}/publish`, zAny, { version_ids: [staged.version_id] });
  return { org, project, env, path };
}

/** Directories `secretFile` created in this worker, removed by `removeSecretFiles`. */
const secretDirs: string[] = [];

/** Write a secret to a 0600 file: credentials never travel in argv. Call `removeSecretFiles` from `afterAll`. */
export function secretFile(content: string): string {
  const dir = mkdtempSync(join(tmpdir(), 'hikyo-story-secret-'));
  secretDirs.push(dir);
  const file = join(dir, 'token');
  writeFileSync(file, content, { mode: 0o600 });
  return file;
}

/** Remove every directory `secretFile` created. */
export function removeSecretFiles(): void {
  for (const dir of secretDirs.splice(0)) rmSync(dir, { recursive: true, force: true });
}
