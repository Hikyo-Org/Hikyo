import type { SurfaceId } from '../app/navigation.ts';

export type DemoSurfacePolicy =
  | { readonly mode: 'interactive' }
  | { readonly mode: 'read-only'; readonly audit?: true }
  | { readonly mode: 'excluded'; readonly reason: string; readonly redirect?: 'matrix' };

/** Every application route needs an explicit demo decision when the registry grows. */
export const DEMO_SURFACE_POLICIES = {
  login: { mode: 'excluded', reason: 'Demo accounts are selected in the toolbar.', redirect: 'matrix' },
  signup: { mode: 'excluded', reason: 'Demo accounts are selected in the toolbar.', redirect: 'matrix' },
  'signup-verify': { mode: 'excluded', reason: 'Email verification requires a real Hikyo instance.' },
  'establish-credential': { mode: 'excluded', reason: 'Creating real account credentials requires a real Hikyo instance.' },
  'invitation-accept': { mode: 'excluded', reason: 'Accepting an invitation requires a real Hikyo instance.' },
  overview: { mode: 'excluded', reason: 'The demo opens directly in the sample matrix.', redirect: 'matrix' },
  projects: { mode: 'interactive' },
  remotes: { mode: 'read-only' },
  members: { mode: 'read-only' },
  'org-settings': { mode: 'read-only' },
  scim: { mode: 'read-only' },
  audit: { mode: 'read-only', audit: true },
  'instance-admin': { mode: 'excluded', reason: 'Instance administration requires a real Hikyo instance.' },
  'instance-audit': { mode: 'excluded', reason: 'Instance security events require a real Hikyo instance.' },
  'instance-config': { mode: 'excluded', reason: 'Server configuration requires a real Hikyo instance.' },
  'instance-members': { mode: 'excluded', reason: 'Instance membership administration requires a real Hikyo instance.' },
  settings: { mode: 'read-only' },
  matrix: { mode: 'interactive' },
  history: { mode: 'interactive' },
  'key-detail': { mode: 'interactive' },
  values: { mode: 'interactive' },
  'personal-values': { mode: 'excluded', reason: 'Personal values need your own passkey or authenticator app on a real Hikyo instance.' },
  'offboarding-report': { mode: 'excluded', reason: 'The offboarding report reads audit evidence from a real Hikyo instance.' },
  'machine-access': { mode: 'read-only' },
  'transit-keys': { mode: 'excluded', reason: 'Managed cryptographic keys require a real Hikyo instance.' },
  'change-approvals': { mode: 'read-only' },
  'temporary-access': { mode: 'read-only' },
  incidents: { mode: 'excluded', reason: 'Incident containment requires a full Hikyo installation.' },
  adapters: { mode: 'read-only' },
  'project-audit': { mode: 'read-only', audit: true },
  'project-settings': { mode: 'read-only' },
  'cli-login': { mode: 'excluded', reason: 'Authenticating a CLI requires a real Hikyo instance.' },
  'cli-reauth': { mode: 'excluded', reason: 'Authenticating a CLI requires a real Hikyo instance.' },
  'workspace-approve': { mode: 'excluded', reason: 'Connecting remote instances requires a real Hikyo instance.' },
  'workspace-callback': { mode: 'excluded', reason: 'Connecting remote instances requires a real Hikyo instance.' },
  'oidc-done': { mode: 'excluded', reason: 'Signing in with an identity provider requires a real Hikyo instance.' },
  'saml-done': { mode: 'excluded', reason: 'Signing in with an identity provider requires a real Hikyo instance.' },
} satisfies Record<SurfaceId, DemoSurfacePolicy>;

export function demoSurfacePolicy(id: SurfaceId): DemoSurfacePolicy {
  return DEMO_SURFACE_POLICIES[id];
}

export function demoSurfaceAvailable(id: string): boolean {
  // The sidebar's project-members row is a filtered projection of members,
  // not a separate application route or a second policy decision.
  const surfaceId = id === 'project-members' ? 'members' : id;
  return Object.entries(DEMO_SURFACE_POLICIES).some(([candidate, value]) => {
    const policy: DemoSurfacePolicy = value;
    return candidate === surfaceId && (policy.mode !== 'excluded' || policy.redirect === 'matrix');
  });
}
