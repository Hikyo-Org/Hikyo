import { randomBytes } from 'node:crypto';
import type { Browser } from '@playwright/test';
import { zInvitationResult } from '@hikyo/zod';

import { withSharedAdmin } from '../fixtures/accounts.ts';
import { browserApi } from '../fixtures/api.ts';
import { BASE_URL, STORIES_STORAGE_STATE } from '../fixtures/instance.ts';

/** An instance administrator with a password and no second factor: what a fresh install's first account is. */
export async function plainOperator(browser: Browser): Promise<{ username: string; displayName: string; password: string }> {
  const name = `first-${Date.now().toString(36)}-${randomBytes(3).toString('hex')}`;
  const password = randomBytes(24).toString('base64url');
  const invitation = await withSharedAdmin(browser, (page) =>
    browserApi(page, 'POST', '/api/v1/instance/invitations', zInvitationResult, { display_name: name, template: 'operator' }),
    STORIES_STORAGE_STATE);
  const { username } = invitation;
  const established = await fetch(`${BASE_URL}/api/v1/auth/credential/establish`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ authority: invitation.authority, password }),
  });
  if (established.status !== 204) throw new Error(`establishing ${username} answered ${String(established.status)}`);
  return { username, displayName: name, password };
}
