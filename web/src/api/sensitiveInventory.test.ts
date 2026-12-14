import { createHash } from 'node:crypto';
import { readFileSync, readdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { expect, it } from 'vitest';

import reviewed from './sensitiveInventory.json';

// Intentionally conservative: every mutation-capable source module is reviewed
// in full, including imported aliases and hand-built cache access. A new module
// or any edit needs an explicit sensitivity review before this pin is refreshed.
// useSensitiveState is in the set because holding the plaintext is the same
// review as sending it: a presentational atom that owns a password field
// (ui/auth/LoginForm) must not drift without one.
// Focus-remasking owns plaintext lifetime even without a mutation API.
const mutationCapability = /\b(?:useMutation|useSensitiveMutation|useSensitiveState|useMutationState|MutationObserver|MutationCache|getMutationCache|useRemaskOnFocusLoss)\b/;
const sourceRoot = fileURLToPath(new URL('../', import.meta.url));
function inventory(root: string, prefix = ''): Record<string, string> {
  const result: Record<string, string> = {};
  for (const entry of readdirSync(root, { withFileTypes: true })) {
    const file = `${prefix}${entry.name}`;
    if (entry.isDirectory()) Object.assign(result, inventory(`${root}/${entry.name}`, `${file}/`));
    else if (/\.tsx?$/.test(entry.name) && !/\.(?:test|d)\.tsx?$/.test(entry.name)) {
      const source = readFileSync(`${root}/${entry.name}`, 'utf8');
      if (mutationCapability.test(source)) result[file] = createHash('sha256').update(source).digest('hex');
    }
  }
  return result;
}

it('requires reviewed sensitivity inventory for every mutation-capable source', () => {
  expect(inventory(sourceRoot)).toEqual(reviewed.sources);
});
// Pins reviewed before the `notes` map, whose review is in the `review` history.
// Frozen: never add a path; a new pin needs a `notes` entry.
const legacyReviewed = new Set([
  'api/access.ts',
  'api/account.ts',
  'api/adapters.ts',
  'api/identities.ts',
  'api/incidents.ts',
  'api/matrix.ts',
  'api/personal.ts',
  'api/projectCapacity.ts',
  'api/remotePairing.ts',
  'api/remotes.ts',
  'api/rotations.ts',
  'api/rules.ts',
  'api/selfConfig.ts',
  'api/session.ts',
  'api/settings.ts',
  'api/stepup.ts',
  'api/transit.ts',
  'api/values.ts',
  'routes/AccountSecurity.tsx',
  'routes/Adapters.tsx',
  'routes/CLILogin.tsx',
  'routes/CLIReauth.tsx',
  'routes/Ceremony.tsx',
  'routes/CertificatesTab.tsx',
  'routes/HistoryDrawer.tsx',
  'routes/ImportWizard.tsx',
  'routes/Incidents.tsx',
  'routes/InstanceAdmin.tsx',
  'routes/InstanceConfig.tsx',
  'routes/InstanceMailPanel.tsx',
  'routes/InvitationAccept.tsx',
  'routes/MatrixRowEditor.tsx',
  'routes/Members.tsx',
  'routes/OAuth2ProvidersPanel.tsx',
  'routes/OidcProvidersPanel.tsx',
  'routes/PersonalValues.tsx',
  'routes/Remotes.tsx',
  'routes/RevisionDiff.tsx',
  'routes/ScimProvisioning.tsx',
  'routes/TransitOperations.tsx',
  'routes/Values.tsx',
  'routes/WorkspaceApprove.tsx',
  'ui/auth/LocalSignupForm.tsx',
  'ui/auth/LoginForm.tsx',
]);

function unnoted(sources: Record<string, string>, notes: Record<string, string>, review: string, legacy: Set<string>): string[] {
  return Object.keys(sources).filter((file) =>
    (notes[file] ?? (legacy.has(file) && review.includes(file) ? review : '')).trim() === '');
}

it('requires a review note for every pinned source', () => {
  expect(unnoted(reviewed.sources, reviewed.notes, reviewed.review, legacyReviewed)).toEqual([]);
});
it('keeps no note or legacy entry for an unpinned source', () => {
  const pinned = new Set(Object.keys(reviewed.sources));
  expect([...Object.keys(reviewed.notes), ...legacyReviewed].filter((file) => !pinned.has(file))).toEqual([]);
});
it('refuses a pin whose review note is missing or empty', () => {
  const sources = { 'a.ts': 'h', 'b.ts': 'h', 'c.ts': 'h', 'd.ts': 'h' };
  // c.ts is a legacy pin; e.ts is new, so its mention in the history is no note.
  expect(unnoted({ ...sources, 'e.ts': 'h' }, { 'a.ts': 'Reads metadata.', 'b.ts': ' ' },
    'b.ts, c.ts and e.ts were reviewed.', new Set(['b.ts', 'c.ts', 'd.ts']))).toEqual(['b.ts', 'd.ts', 'e.ts']);
});
it('detects imported aliases and direct cache construction as requiring review', () => {
  for (const source of [
    "import { useMutation as save } from '@tanstack/react-query'",
    "const start = useSensitiveMutation({ mutationFn })",
    "const [password, setPassword] = useSensitiveState('')",
    'queries.getMutationCache().build(queries, options)',
    'new MutationObserver(queries, options)',
    'new MutationCache()',
    'export function useRemaskOnFocusLoss(remask) {}',
  ]) expect(mutationCapability.test(source)).toBe(true);
});
