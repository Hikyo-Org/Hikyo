import { expect, test, type Browser, type BrowserContext } from '@playwright/test';
import { zAuthMethods } from '@hikyo/zod';
import { z } from 'zod';

import { enrolledAccount, signInAs, type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { BASE_URL, passEnrolmentGate, readStorySeed, STORIES_STORAGE_STATE, type StorySeed } from '../fixtures/instance.ts';
import { publishedProject, type Project } from './tenant.ts';
import { story } from './story.ts';

const s = story('US-ORG-01');
const DISPLAY_NAME = 'Dana Developer';
const PASSWORD = 'a password long enough for dana';

let seed: StorySeed;
let admin: EnrolledAccount;
let project: Project;
let invitee = { username: '', principal: '' };
let inviteeState: State;
/** What the invitee's browser showed for an invitation token the server does not know: AC5's own setup. */
let refusedInvitation = '';

const MEMBERS = () => `/orgs/${seed.org}/members`;

type State = Awaited<ReturnType<BrowserContext['storageState']>>;
let adminState: State;

/** A fresh browser context holding the administrator's session: one sign-in costs up to a TOTP step, so beforeAll does it once. */
function adminContext(browser: Browser): Promise<BrowserContext> {
  return browser.newContext({ storageState: adminState });
}

test.beforeAll(async ({ browser }) => {
  // Enrolling two accounts and signing both in can wait for the next TOTP step.
  test.setTimeout(180_000);
  seed = readStorySeed();
  admin = await enrolledAccount(browser, 'inviter', 'org-admin', true, { org: seed.org, storageState: STORIES_STORAGE_STATE });
  project = await publishedProject(admin, seed.org);
  const own = await browser.newContext();
  try {
    await signInAs(await own.newPage(), admin);
    adminState = await own.storageState();
  } finally {
    await own.close();
  }

  // The hand-over journey, as the administrator and then the invitee do it: invite with a role,
  // establish the password with the authority, pass the enrolment gate, land in the project.
  const username = `dana-${Date.now().toString(36)}`;
  const issued = await fixtureApiCall(admin.bearer, 'POST', `/api/v1/orgs/${seed.org}/invitations`,
    z.object({ authority: z.string(), principal_id: z.string() }),
    { username, display_name: DISPLAY_NAME, template: 'editor' });
  invitee = { username, principal: issued.principal_id };
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await page.goto('/establish');
    await page.getByLabel('Setup authority').fill(issued.authority);
    await page.getByLabel('New password').fill(PASSWORD);
    await page.getByLabel('Repeat the password').fill(PASSWORD);
    await page.getByRole('button', { name: 'Establish password' }).click();
    await expect(page.getByRole('heading', { name: 'Credential established' })).toBeVisible();
    await page.getByRole('link', { name: 'Sign in' }).click();
    await page.getByRole('button', { name: /^Password\b/ }).click();
    await page.getByLabel('Username').fill(username);
    await page.getByLabel('Password').fill(PASSWORD);
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await passEnrolmentGate(page, PASSWORD);
    await page.goto(`/orgs/${seed.org}/projects`);
    await expect(page.getByRole('list', { name: 'Breadcrumb' })).toBeVisible();
    // A uniform refusal: an unknown token reads exactly like a revoked one (docs identity-and-access).
    await page.goto('/invitations/accept#token=ivt_never-issued-to-anyone');
    const refusal = page.getByRole('alert').filter({ hasText: /invitation/i });
    await expect(refusal, 'setup: the accept page shows a refusal').toBeVisible();
    refusedInvitation = (await refusal.textContent()) ?? '';
    inviteeState = await context.storageState();
  } finally {
    await context.close();
  }
});

s.criterion('AC1', async ({ browser }) => {
  const context = await adminContext(browser);
  try {
    const page = await context.newPage();
    await page.goto(MEMBERS());
    await page.getByRole('button', { name: 'Invite by email', exact: true }).click();
    // The prerequisite is stated before anything is typed.
    await expect(page.getByRole('dialog')).toContainText('Only accounts that signed up with a verified email can be reached');
  } finally {
    await context.close();
  }
});

s.criterion('AC2', async ({ browser }) => {
  const context = await adminContext(browser);
  try {
    const page = await context.newPage();
    await page.goto(MEMBERS());
    await page.getByRole('button', { name: 'Invite by email', exact: true }).click();
    const email = page.getByRole('dialog');
    await email.getByLabel('Email address').fill(`newhire-${Date.now().toString(36)}@stories.hikyo.test`);
    await email.getByLabel('Role template').selectOption('editor');
    await email.getByRole('button', { name: 'Invite by email', exact: true }).click();
    await expect(email.getByRole('alert')).toContainText('need a configured mail server on this instance, and it has none');
    await expect(email.getByRole('alert')).toContainText('Use Invite to create a new account');
    await email.getByRole('button', { name: 'Cancel' }).click();

    await page.getByRole('button', { name: 'Invite', exact: true }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog).toContainText('no email is sent');
    await dialog.getByLabel('Username').fill(`nomail-${Date.now().toString(36)}`);
    await dialog.getByLabel('Role template').selectOption('viewer');
    await dialog.getByRole('button', { name: 'Invite', exact: true }).click();
    await expect(dialog.getByTestId('issued-authority')).not.toBeEmpty();
    await expect(dialog.getByRole('button', { name: 'Copy' })).toBeVisible();
    await expect(dialog.getByRole('link', { name: 'Open the establish page' })).toHaveAttribute('href', '/establish');
    await expect(dialog).toContainText('hikyo account establish-credential');
  } finally {
    await context.close();
  }
});

s.criterion('AC3', async ({ browser }) => {
  // Registration is closed unless an administrator opens it, and the invitee in beforeAll joined anyway.
  const response = await fetch(`${BASE_URL}/api/v1/auth/methods?org=${seed.org}`);
  expect(response.status).toBe(200);
  const methods = zAuthMethods.parse(await response.json());
  expect(methods.signup_open).toBe(false);
  expect(methods.signup_methods).toEqual([]);
  const context = await browser.newContext({ storageState: inviteeState });
  try {
    const page = await context.newPage();
    const read = await page.request.get(`${BASE_URL}${project.path}/environments/${project.env}/values`);
    expect(read.status()).toBe(200);
  } finally {
    await context.close();
  }
});

s.criterion('AC4', async ({ browser }) => {
  const context = await adminContext(browser);
  try {
    const page = await context.newPage();
    await page.goto(MEMBERS());
    const row = page.locator('.access-person').filter({ has: page.locator(`.member-name[title="${invitee.principal}"]`) });
    await expect(row.locator('.member-name')).toHaveText(DISPLAY_NAME);
    await expect(row).toContainText('edit');
    // No raw identifier is visible text on the page; ids live only in tooltips.
    expect(await page.locator('#members-list').innerText()).not.toMatch(/\b(?:usr|prn|mch|sa)_[0-9a-f-]{8,}/);
    // The administrator holds manage-members, so no "you hold no manage-members" banner.
    await expect(page.getByText('You hold no manage-members here')).toHaveCount(0);
  } finally {
    await context.close();
  }
  // The editor holds no manage-members: the page says exactly that.
  const own = await browser.newContext({ storageState: inviteeState });
  try {
    const page = await own.newPage();
    await page.goto(MEMBERS());
    await expect(page.getByText('You hold no manage-members here')).toBeVisible();
  } finally {
    await own.close();
  }
});

s.criterion('AC5', async () => {
  // Revoked, replaced and expired all read alike today; the invitee should be told which causes are possible.
  expect(refusedInvitation, 'issue #1829').toMatch(/revoked/i);
});

s.criterion('AC6', async ({ browser }) => {
  const context = await browser.newContext({ storageState: inviteeState });
  try {
    const page = await context.newPage();
    await page.goto(`/orgs/${seed.org}/projects/${project.project}/environments/${project.env}/values`);
    await expect(page.getByRole('list', { name: 'Breadcrumb' })).toBeVisible();
    await expect(page.locator('main')).toContainText('LOG_LEVEL');
  } finally {
    await context.close();
  }
});
