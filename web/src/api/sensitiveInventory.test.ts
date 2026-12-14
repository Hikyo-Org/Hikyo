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
// Each exemption holds only for the digest reviewed then. Frozen: never add or
// update an entry; a new or changed pin needs a `notes` entry.
const legacyReviewed = new Map([
  ['api/access.ts', '7d472e5b60d55819ff405fec2614eceaf819064cf7280865754f6beac34a7519'],
  ['api/account.ts', '80443dba05e7cfce6b277089ee69bcc717053dc6812c1a68baeec129c9b6fdf8'],
  ['api/adapters.ts', 'c6595b8e343a2c442fc2b32c33e7c7ef29d064df13f4931bbf1b727d37ac81c0'],
  ['api/identities.ts', '91d3ca6ecc9bb7b311da5d1a8346dc5907c9de77a8323768f2e8e8045a9e3111'],
  ['api/incidents.ts', '96092aa6f2a7c18d1c3086b0957646fa7f2614a9c27963df917ea215682c758b'],
  ['api/matrix.ts', 'd7c5f22566044a4f6e82de661de1a92ee74e10bb7e969d71b12c3d13f9ee7994'],
  ['api/personal.ts', '23fb64950519fe8d0755df3ffe976e974ba154fb1e762132b155f496968e1c23'],
  ['api/projectCapacity.ts', '8f0a71d3895948d7320870ea9abb7efacb1b65cc04c589863c8f993cb7a5569f'],
  ['api/remotePairing.ts', '565e72b3f2bffd689992b3c5116092f8802930206c9a944132443204e95b805d'],
  ['api/remotes.ts', '6df038cf67f02b874cbf6df3c28b12bc2550358629633c40fedfe56560e7e711'],
  ['api/rotations.ts', '7e2cf7a07b7c7cbaf7dab566a67332b785b91b7393b31f76c3ab39f157377fbf'],
  ['api/rules.ts', '44853e58330c95675af62beace9f19f7e25372cca4ed873225889c2b2bbc580a'],
  ['api/selfConfig.ts', '08e62f7a2dbd5ce79ce5c10cf7730f014934803adf78706d907992a08de92baa'],
  ['api/session.ts', '1306e41807eec75f4fad31fdb060edbb877435b9a5ac0931b20a8e54196b7742'],
  ['api/settings.ts', '37cd16c42e4129ffa0042f1ded3363fdc4edd1d15b998f1256adf324ec58e279'],
  ['api/stepup.ts', '23e4f2e581e96c72161c28e5051c6c94e7ec1cf2fe9c82436882842c39dce515'],
  ['api/transit.ts', 'c9dadff6732635f0c2b28b9c125108a2d1f3e67f0308b9385ce00da47e3fac98'],
  ['api/values.ts', 'cc7e96f22c9784bef1cd6ed7d7c34d7a797348c5f4aa08e89e462817f406b52c'],
  ['routes/AccountSecurity.tsx', '79ce6cc77c46755c22628bb3e02f5641a330b3258f652f9a250cecf4146f4b86'],
  ['routes/Adapters.tsx', 'f8ec866c24ef9266ca9f4d99681974c4b933becfae39bf1bb1d07eb8896902fd'],
  ['routes/CLILogin.tsx', '2846460e1385d8a717ac3dffbbd25cafdfc3737b67b1a999822bf9e1da53f95a'],
  ['routes/CLIReauth.tsx', '044db7bb5378203a59f89584780a04479b786e836eb8c76ffb2b9dea31842d08'],
  ['routes/Ceremony.tsx', 'c3db0048343e72c23907d8db7e1a98e33504fd16e8d7230e02da768882528366'],
  ['routes/CertificatesTab.tsx', 'f9207fe69d45a8449b51cac107158563205fbab12b54a074b58f86f0965f3c11'],
  ['routes/HistoryDrawer.tsx', '78feade13e0625945852a7448b9857f5c431d88f2e420a5e4fc0ea81a5696565'],
  ['routes/Incidents.tsx', 'c2c20f2593ee803fe44082ecfb566945eb2b56639ee59970ffb1512e9d8e6bb9'],
  ['routes/InstanceAdmin.tsx', '23e2482230fda2217003a825986687b6e628dce6eee3e21707ee6ef7a220ff2f'],
  ['routes/InstanceConfig.tsx', 'da5bb4f46a76132cb377d85c2d498295971b51b971b1fb41aa94e760c92ca0dc'],
  ['routes/InstanceMailPanel.tsx', 'd975101b242e3f4048c958004ce250e87340942eac65663eed92744d264dabf8'],
  ['routes/InvitationAccept.tsx', '21c0f7bdd667c447ca92c5d1f00da8dee239d436811f0860975d8fb52a87f8c1'],
  ['routes/Members.tsx', 'af2b00713cdd73ff4557bb3a2a97c38f9da5ea06af8d92e768764df502192f64'],
  ['routes/OAuth2ProvidersPanel.tsx', '892dc6538a8d65fe1aacfa1363e6704c73ea84711d436c67655a84886254e54f'],
  ['routes/OidcProvidersPanel.tsx', '4d5aafedba548675c82d798508c88c8bbdd414e3d9e7159de1e1311631b26e44'],
  ['routes/PersonalValues.tsx', '79b713c66de6cb8741a88a62e305ede2ad856be22b40da1d9617b1b4c1d0d294'],
  ['routes/Remotes.tsx', 'b19a01ce11cbad02f1332fcc877b5882732cac147e91b77e29773fded3cef859'],
  ['routes/RevisionDiff.tsx', 'ee87acbece3b4605604c06add20829948b9c5eb3a0845197d6bcaa85b474c6db'],
  ['routes/ScimProvisioning.tsx', 'abd33e3c3ac12009700de1bf32f3f6b2a5d43eec71e38ddd37e00a83f418aff5'],
  ['routes/TransitOperations.tsx', '2e399f3ebd296b195ab7155cf798f37bd85d17cd3703c9d344aaaf8fdf71513d'],
  ['routes/Values.tsx', 'b9390fdbcb7a7baac6cc65bd776fb20281ff1d394249177e65b85fcbcc124f61'],
  ['routes/WorkspaceApprove.tsx', 'afc2b39e5685ef65ee55ba33c3e4e01a8dc4653c9073d3f41258feb21cb418c1'],
  ['ui/auth/LocalSignupForm.tsx', '207fb1f42eef2d1edea6ff0b944a77cd0c96f0a7119c97a4697c9dc0bfb8898d'],
  ['ui/auth/LoginForm.tsx', '348c271a2c9ca1dfbb136b7d924bd64215567872d663182b2326b0c4f6754d60'],
]);

function unnoted(sources: Record<string, string>, notes: Record<string, string>, review: string, legacy: Map<string, string>): string[] {
  return Object.keys(sources).filter((file) =>
    (notes[file] ?? (legacy.get(file) === sources[file] && review.includes(file) ? review : '')).trim() === '');
}

it('requires a review note for every pinned source', () => {
  expect(unnoted(reviewed.sources, reviewed.notes, reviewed.review, legacyReviewed)).toEqual([]);
});
it('keeps no note or legacy entry for an unpinned source', () => {
  const pinned = new Set(Object.keys(reviewed.sources));
  expect([...Object.keys(reviewed.notes), ...legacyReviewed.keys()].filter((file) => !pinned.has(file))).toEqual([]);
});
it('refuses a pin whose review note is missing or empty', () => {
  const sources = { 'a.ts': 'h', 'b.ts': 'h', 'c.ts': 'h', 'd.ts': 'h', 'e.ts': 'h', 'f.ts': 'changed' };
  // c.ts is a legacy pin; e.ts is new and f.ts changed since its review, so
  // their mention in the history is no note.
  expect(unnoted(sources, { 'a.ts': 'Reads metadata.', 'b.ts': ' ' }, 'b.ts, c.ts, e.ts and f.ts were reviewed.',
    new Map(['b.ts', 'c.ts', 'd.ts', 'f.ts'].map((file) => [file, 'h'])))).toEqual(['b.ts', 'd.ts', 'e.ts', 'f.ts']);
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
