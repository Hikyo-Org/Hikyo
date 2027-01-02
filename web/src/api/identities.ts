import {
  createEnvGrantOp,
  createFederatedBindingOp,
  createServiceAccountOp,
  deleteServiceAccountOp,
  listKeysOp,
  listMachineCredentialsOp,
  listProjectGrantsOp,
  listServiceAccountsOp,
  mintMachineCredentialOp,
  revokeMachineCredentialOp,
  setServiceAccountAllowedNetworksOp,
} from '@hikyo/operations';
import type { FederatedClaimPin } from '@hikyo/client';
import { zGrantList, zKeyList, zMachineCredentialList, zServiceAccountList } from '@hikyo/zod';
import { useMutation, useQueries, useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query';
import type { z } from 'zod';

import { commonRefusalText, statusText } from './statusText.ts';
import { ApiError, ok, parsed, parsedPick } from './client.ts';
import { WideningReauthFailure, withWideningReauth } from './rules.ts';
import { useTransport } from './transport.tsx';

/**
 * The machine-access surface, as the SPA sees it (#67, locked prototype #31
 * iteration 3).
 *
 * Everything here crosses its generated schema before a component sees it, and
 * two of this file's rules exist because the ADRs put them here rather than in
 * the component:
 *
 *  - **A credential value exists in exactly one response.** `MachineCredential`
 *    has no value member and no route returns one after the mint, so the only
 *    place plaintext can enter the SPA is `useMintCredential`'s result, which
 *    is why the mint dialog is the only component that ever holds one.
 *  - **The post-state reach is what the mint's formula ranges over**, not what
 *    the mint adds. A mint adds no grants, so the post-state IS the current
 *    state: the environments the service account can already decrypt. That set
 *    decides whether the human must reauthenticate, and it is computed from the
 *    server's grant rows rather than guessed.
 */

export type ServiceAccount = z.infer<typeof zServiceAccountList>['items'][number];
export type MachineCredential = z.infer<typeof zMachineCredentialList>['items'][number];
export type Grant = z.infer<typeof zGrantList>['items'][number];
/**
 * ClaimPin is the READ shape, the parsed one, whose `number_value` is a bigint
 * because an int64 repository id does not survive a float. The REQUEST shape is
 * the generated `FederatedClaimPin`, which carries a plain number: they are two
 * different types on purpose and neither is re-declared here.
 */
export type ClaimPin = NonNullable<MachineCredential['required_claims']>[number];

export type ProjectRef = { org: string; project: string };

const accountsKey = (p: ProjectRef) => ['service-accounts', p.org, p.project] as const;
const credentialsKey = (p: ProjectRef, sa: string) =>
  ['machine-credentials', p.org, p.project, sa] as const;
const projectGrantsKey = (p: ProjectRef) => ['project-grants', p.org, p.project] as const;

/** useServiceAccounts lists the project's machine principals. Metadata only. */
export function useServiceAccounts(
  p: ProjectRef,
): UseQueryResult<z.infer<typeof zServiceAccountList>> {
  // Threaded so the history drawer's pin flow lists the REMOTE's workload
  // principals inside a workspace (#71), a pin binds a revision to a service
  // account, and it is the remote's accounts the pin lives among.
  const transport = useTransport();
  return useQuery({
    queryKey: accountsKey(p),
    queryFn: () =>
      parsed(listServiceAccountsOp, { path: { org: p.org, project: p.project }, ...transport }),
  });
}

/**
 * useProjectGrants is how the surface learns each service account's SCOPE.
 *
 * It is a separate query from the account listing because it is a separate
 * authority: listing accounts is `manage-identities`, and the membership
 * surface is `manage-members`. A principal who administers identities but not
 * members gets the accounts and an honest "scope unavailable" rather than a
 * blank column that reads like "no grants".
 */
export function useProjectGrants(p: ProjectRef): UseQueryResult<z.infer<typeof zGrantList>> {
  return useQuery({
    queryKey: projectGrantsKey(p),
    queryFn: () =>
      parsed(listProjectGrantsOp, { path: { org: p.org, project: p.project } }),
  });
}

/**
 * useKeyCatalogue is the grant warning's blast-radius source: every key's name
 * and classification, and NOTHING with a value member.
 *
 * Deliberately `listKeys`, not `listValues`: a value listing is authorized for
 * the HUMAN reading it, so it carries config plaintext this surface never
 * renders, and a fetch is a copy, cached by the query client where any
 * same-page script can read it. The catalogue endpoint answers the only
 * question the warning asks (what exists, of which classification) without
 * ever holding a value of any kind.
 */
export function useKeyCatalogue(p: ProjectRef, enabled = true): UseQueryResult<z.infer<typeof zKeyList>> {
  return useQuery({
    queryKey: ['key-catalogue', p.org, p.project] as const,
    queryFn: () => parsed(listKeysOp, { path: { org: p.org, project: p.project } }),
    enabled: enabled && p.org !== '' && p.project !== '',
  });
}

type CredentialsByAccount = {
  readonly byAccount: ReadonlyMap<string, readonly MachineCredential[]>;
  readonly isPending: boolean;
  readonly isError: boolean;
};

/**
 * useCredentials fetches every account's credential rows.
 *
 * All of them, not just the expanded row: the Federation tab is the same rows
 * filtered by kind, and the tab counts are the sizes of those sets, so a
 * fetch-on-expand would leave the tabs unable to say how much they hold.
 */
export function useCredentials(
  p: ProjectRef,
  accounts: readonly ServiceAccount[],
): CredentialsByAccount {
  return useQueries({
    queries: accounts.map((sa) => ({
      queryKey: credentialsKey(p, sa.id),
      queryFn: () =>
        parsed(listMachineCredentialsOp, {
            path: { org: p.org, project: p.project, serviceAccount: sa.id },
          }),
    })),
    combine: (results) => ({
      byAccount: new Map(
        accounts.map((sa, index) => [sa.id, results[index]?.data?.items ?? []] as const),
      ),
      isPending: results.some((r) => r.isPending),
      isError: results.some((r) => r.isError),
    }),
  });
}

/**
 * zMinted is the mint result NARROWED to what a caller may keep.
 *
 * Deliberately not the whole `MintCredentialResult`: the nested credential
 * metadata is re-read from the listing a moment later anyway, and parsing it
 * here would let a drift in an unrelated member throw away the one member
 * nothing in the system can ever return again. `clamped` stays because the
 * operator has to be told the ceiling shortened what they asked for rather than
 * discover it when the credential dies early.
 */
const zMinted = mintMachineCredentialOp.response.pick({ value: true, clamped: true, expires_at: true });

/**
 * mintCredential is the display-once mint, and it is deliberately NOT a
 * `useMutation`.
 *
 * TanStack keeps a mutation's result in a global cache until garbage
 * collection, so a mint run through it would leave the plaintext credential
 * reachable from the query client long after the dialog that showed it closed,
 * a second copy of a value whose whole contract is that there is one. A plain
 * async call leaves the value in exactly one place: the ephemeral
 * `MachineAccess` lifecycle that renders it once.
 */
export async function mintCredential(
  p: ProjectRef,
  serviceAccount: string,
  lifetimeSeconds?: number,
): Promise<z.infer<typeof zMinted>> {
  return parsedPick(
    mintMachineCredentialOp,
    {
      path: { org: p.org, project: p.project, serviceAccount },
      // Absent means the server's default; the server clamps to the instance ceiling.
      body: lifetimeSeconds === undefined ? {} : { lifetime_seconds: lifetimeSeconds },
    },
    { value: true, clamped: true, expires_at: true },
  );
}

/**
 * useRefreshAccount re-reads what a mint changed.
 *
 * It exists because the mint above is not a mutation and therefore has no
 * `onSuccess`, and because a mint whose response never arrived may still have
 * COMMITTED, so the caller has to be able to refresh on the failure path too.
 */
export function useRefreshAccount(p: ProjectRef): (serviceAccount: string) => void {
  const queries = useQueryClient();
  return (serviceAccount: string) => {
    void queries.invalidateQueries({ queryKey: credentialsKey(p, serviceAccount) });
    void queries.invalidateQueries({ queryKey: accountsKey(p) });
  };
}

/**
 * useRefreshServiceAccounts re-reads the account listing.
 *
 * It exists for the create and delete failure paths: an issued mutation whose
 * response never arrived may still have COMMITTED, and a committed create or
 * delete must show in the inventory even when the dialog reports a failure. It
 * deliberately does not touch any credential listing, invalidating a deleted
 * account's rows would race the account refetch into a 404.
 */
export function useRefreshServiceAccounts(p: ProjectRef): () => void {
  const queries = useQueryClient();
  return () => {
    void queries.invalidateQueries({ queryKey: accountsKey(p) });
  };
}

/**
 * useRefreshGrants re-reads the scope surface, for the same reason
 * useRefreshAccount exists: a grant whose response never arrived may still
 * have COMMITTED, and a committed widening must show in the scope column even
 * when the dialog reports a failure.
 */
export function useRefreshGrants(p: ProjectRef): () => void {
  const queries = useQueryClient();
  return () => {
    void queries.invalidateQueries({ queryKey: projectGrantsKey(p) });
  };
}

/**
 * useRevokeCredential retires one credential. It is NOT deprovisioning: grants
 * are untouched and siblings keep working, which is what makes rotation
 * (mint, distribute, then revoke) a sequence of two deliberate acts.
 */
export function useRevokeCredential(p: ProjectRef) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: async (input: { serviceAccount: string; credential: string }) => {
      await ok(revokeMachineCredentialOp, {
          path: {
            org: p.org,
            project: p.project,
            serviceAccount: input.serviceAccount,
            credential: input.credential,
          },
        });
    },
    onSuccess: (_void, input) => {
      void queries.invalidateQueries({ queryKey: credentialsKey(p, input.serviceAccount) });
      void queries.invalidateQueries({ queryKey: accountsKey(p) });
    },
  });
}

/**
 * useCreateServiceAccount seeds a project's machine inventory from the browser.
 *
 * The body is exactly `{ name, kind }`, the locked create contract has no
 * description, and `kind` (workload | automation) is immutable at creation, so
 * it is a form field, never an edit. It invalidates the account listing on
 * success; failure is handled at the call site, where a create that was issued
 * but whose response was lost may still have committed.
 */
export function useCreateServiceAccount(p: ProjectRef) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (input: { name: string; kind: ServiceAccount['kind'] }) =>
      parsed(createServiceAccountOp, {
          path: { org: p.org, project: p.project },
          body: { name: input.name, kind: input.kind },
        }),
    onSuccess: () => {
      void queries.invalidateQueries({ queryKey: accountsKey(p) });
    },
  });
}

/**
 * useDeleteServiceAccount deprovisions a machine principal. The server deletes
 * atomically, every credential revoked and every grant released in ONE
 * transaction (#15). It refuses with 409 while records such as certificates or
 * dynamic leases still name the account.
 *
 * The deleted account's credential listing is REMOVED, not invalidated: a
 * refetch of a now-absent account 404s, which would flip the surface's
 * credential state to error and hold back every other act behind an alert. The
 * account listing is invalidated (its rows and live counts moved) and the grant
 * listing too (the released grants are gone from the scope column).
 */
export function useDeleteServiceAccount(p: ProjectRef) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (serviceAccount: string) =>
      ok(deleteServiceAccountOp, {
          path: { org: p.org, project: p.project, serviceAccount },
        }),
    onSuccess: (_void, serviceAccount) => {
      // ORDER IS LOAD-BEARING. Drop the account from the cached inventory FIRST,
      // so the credentials `useQueries` stops observing it in the same render;
      // only then remove its now-unobserved credential query. Removing the query
      // before the account leaves the list would let the still-present account
      // re-create and refetch it, and the delete's own 404 would flip the whole
      // surface into credential-error state.
      queries.setQueryData(accountsKey(p), dropServiceAccount(serviceAccount));
      queries.removeQueries({ queryKey: credentialsKey(p, serviceAccount) });
      void queries.invalidateQueries({ queryKey: accountsKey(p) });
      void queries.invalidateQueries({ queryKey: projectGrantsKey(p) });
    },
  });
}

/** dropServiceAccount removes one account from a cached listing, count and all. */
function dropServiceAccount(id: string) {
  return (
    current: z.infer<typeof zServiceAccountList> | undefined,
  ): z.infer<typeof zServiceAccountList> | undefined => {
    if (current === undefined) {
      return current;
    }
    const items = current.items.filter((sa) => sa.id !== id);
    return { ...current, items, count: items.length };
  };
}

/** useCreateBinding mints a federated `(issuer, subject)` binding. */
export function useCreateBinding(p: ProjectRef) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (input: {
      serviceAccount: string;
      issuer: string;
      subject: string;
      audience: string;
      requiredClaims: readonly FederatedClaimPin[];
      lifetimeSeconds?: number;
      // The predecessor this mint supersedes. Bindings are IMMUTABLE, so a
      // change is a replacement mint naming `replaces`: the server revokes the
      // predecessor and inserts the successor in ONE transaction, so there is
      // never a gap with no binding nor an overlap with two. It is not a
      // client-side revoke-then-create, that would be exactly the reviewed gap
      // the atomic replacement exists to prevent.
      replaces?: string;
    }) =>
      parsed(createFederatedBindingOp, {
          path: { org: p.org, project: p.project, serviceAccount: input.serviceAccount },
          body: {
            issuer: input.issuer,
            subject: input.subject,
            audience: input.audience,
            required_claims: input.requiredClaims.map((pin) => ({ ...pin })),
            ...(input.lifetimeSeconds === undefined
              ? {}
              : { lifetime_seconds: input.lifetimeSeconds }),
            ...(input.replaces === undefined ? {} : { replaces: input.replaces }),
          },
        }),
    onSuccess: async (_result, input) => {
      // Keep the dialog pending until the successor replaces the cached row.
      // Otherwise its success notice exposes a still-clickable predecessor,
      // so an immediate revoke targets the credential just retired by the server.
      await Promise.all([
        queries.invalidateQueries({ queryKey: credentialsKey(p, input.serviceAccount) }),
        // A binding changes the live count used by the grant warning too.
        queries.invalidateQueries({ queryKey: accountsKey(p) }),
      ]);
    },
  });
}

/**
 * useGrantEnvironment adds one capability to a machine principal on one
 * environment. The warning the caller shows first is not decoration: the grant
 * attaches to the SERVICE ACCOUNT, so every credential already in circulation
 * is re-scoped the moment it lands.
 */
export function useGrantEnvironment(p: ProjectRef) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (input: { environment: string; principal: string; capability: string }) =>
      parsed(createEnvGrantOp, {
          path: { org: p.org, project: p.project, environment: input.environment },
          body: { principal: input.principal, capability: input.capability },
        }),
    onSuccess: () => queries.invalidateQueries({ queryKey: projectGrantsKey(p) }),
  });
}

// --- derivation, all of it pure --------------------------------------------

export type EnvironmentRef = { readonly id: string; readonly name: string };

/** One origin holding a grant row alive: `{kind}: {subject}` on the chip. */
export type GrantOriginRef = { readonly kind: string; readonly subject: string };

/** MachineEnvScope is what one service account reaches in one environment. */
export type MachineEnvScope = {
  readonly id: string;
  readonly name: string;
  /** `read` delivers configuration values and secret PRESENCE, never secret plaintext. */
  readonly read: boolean;
  /** `reveal` is the standing decryption capability, the ◆ in the prototype. */
  readonly reveal: boolean;
  /** Historical plaintext is a separate standing capability, requiring read as well. */
  readonly revealHistory: boolean;
  /** `report-delivery-status`: the controller may send value-free status reports (#790). */
  readonly report: boolean;
  /** Every origin behind the grant rows that reach this environment, deduplicated. */
  readonly origins: readonly GrantOriginRef[];
};

/**
 * scopeOf resolves a principal's grant rows into per-environment reach.
 *
 * A row with no `environment_id` is PROJECT-scoped and reaches every
 * environment beneath it, the ordinary downward inheritance. The listing this
 * reads is already confined to one project, so there is no wider row to
 * mistake for a narrow one.
 */
export function scopeOf(
  grants: readonly Grant[],
  principalId: string,
  environments: readonly EnvironmentRef[],
): MachineEnvScope[] {
  const mine = grants.filter((g) => g.principal_id === principalId);
  const reaching = (capability: string, environment: string) =>
    mine.filter(
      (g) =>
        g.capability === capability &&
        (g.scope.environment_id === undefined || g.scope.environment_id === environment),
    );
  return environments.map((env) => {
    const rows = [
      ...reaching('read', env.id),
      ...reaching('reveal', env.id),
      ...reaching('reveal-history', env.id),
      ...reaching('report-delivery-status', env.id),
    ];
    const origins = new Map(
      rows.flatMap((g) => g.origins.map((origin) => [`${origin.kind}:${origin.subject}`, origin])),
    );
    return {
      id: env.id,
      name: env.name,
      read: reaching('read', env.id).length > 0,
      reveal: reaching('reveal', env.id).length > 0,
      revealHistory: reaching('reveal-history', env.id).length > 0,
      report: reaching('report-delivery-status', env.id).length > 0,
      origins: [...origins.values()].map(({ kind, subject }) => ({ kind, subject })),
    };
  });
}

/**
 * postStateReach is the environments a credential of this account can decrypt:
 * the set the mint's disclosure conjunct ranges over.
 *
 * `read` is required as well as `reveal` or `reveal-history`, mirroring the server: no read means
 * no delivery at all, so neither disclosure capability reaches plaintext
 * however it is granted.
 */
export type MachineDisclosureReach = {
  readonly id: string;
  readonly name: string;
  readonly current: boolean;
  readonly historical: boolean;
};

export function disclosureReachText(reach: readonly MachineDisclosureReach[]): string {
  return reach.map((environment) => {
    const classes = environment.current && environment.historical
      ? 'current and historical plaintext'
      : environment.historical ? 'historical plaintext' : environment.current ? 'current plaintext' : 'configuration values';
    return `${environment.name} (${classes})`;
  }).join(', ');
}

export function postStateReach(scope: readonly MachineEnvScope[]): MachineDisclosureReach[] {
  return scope.flatMap((environment) => {
    const current = environment.read && environment.reveal;
    const historical = environment.read && environment.revealHistory;
    return current || historical ? [{ id: environment.id, name: environment.name, current, historical }] : [];
  });
}

/**
 * grantWideningReach is the mint's conjunct for a GRANT: the environments the
 * account would newly read or decrypt, not the whole post-state.
 *
 * The difference is the ADR's, not a nuance: a mint adds no grants, so its
 * formula ranges over everything the account already reaches; a grant adds one,
 * so its formula ranges over the DELTA. `checkMachineWidening` computes exactly
 * this server-side, and a client that asked for a ceremony over the whole
 * post-state would prompt for authority the server never consumes.
 *
 * A `read` grant newly delivers the environment's config values (#1630), so it
 * is listed even with neither secret class, and it can newly activate either
 * disclosure capability. Current and historical deltas are separate even when
 * they share an environment. `ruleReads` names the environments the account
 * already reads through an access rule: the server counts those as reached too.
 */
export function grantWideningReach(
  scope: readonly MachineEnvScope[],
  environmentId: string,
  capability: MachineGrantCapability,
  ruleReads: readonly string[] = [],
): MachineDisclosureReach[] {
  return scope.flatMap((environment) => {
    const selected = environment.id === environmentId;
    const reads = environment.read || ruleReads.includes(environment.id);
    const read = reads || (selected && capability === 'read');
    const reveal = environment.reveal || (selected && capability === 'reveal');
    // Diff the classes independently. Existing historical reach does not make
    // a newly added current-plaintext path (or vice versa) vacuous.
    const current = read && reveal && !(reads && environment.reveal);
    const historical = read && environment.revealHistory && !(reads && environment.revealHistory);
    const config = read && !reads;
    return config || current || historical ? [{ id: environment.id, name: environment.name, current, historical }] : [];
  });
}

/** The capabilities the machine-access grant dialog hands out. */
export type MachineGrantCapability = 'read' | 'reveal' | 'report-delivery-status';

/**
 * grantableFor lists the environments a grant of `capability` would still
 * widen: `read` where the account has none, `reveal` where it reads but does
 * not yet decrypt, `report-delivery-status` where it is not yet held. Reveal is
 * refused by the grant API until the project's machine-reveal opt-in is on, so
 * it is empty until then. Whether the caller may grant the report atom at all
 * is the dialog's question, not this one's.
 */
export function grantableFor(
  scope: readonly MachineEnvScope[],
  capability: MachineGrantCapability,
  machineReveal: boolean,
): MachineEnvScope[] {
  switch (capability) {
    case 'read':
      return scope.filter((s) => !s.read);
    case 'reveal':
      return machineReveal ? scope.filter((s) => s.read && !s.reveal) : [];
    case 'report-delivery-status':
      return scope.filter((s) => !s.report);
  }
}

/**
 * grantSubmittable is the dialog's submit gate: the chosen environment must
 * still be grantable for the chosen capability under the CURRENT opt-in. The
 * opt-in can be withdrawn while the dialog is open, and a stale `reveal`
 * choice must not stay one click from landing.
 */
export function grantSubmittable(
  scope: readonly MachineEnvScope[],
  environment: string,
  capability: MachineGrantCapability,
  machineReveal: boolean,
): boolean {
  return grantableFor(scope, capability, machineReveal).some((s) => s.id === environment);
}

/** isoDay renders an instant as the calendar day, which is all these surfaces show. */
export function isoDay(timestamp: string): string {
  return timestamp.slice(0, 10);
}

/** isoMinute is the UTC minute, for telling one use from another on the same day. */
function isoMinute(timestamp: string): string {
  return `${new Date(timestamp).toISOString().slice(0, 16).replace('T', ' ')} UTC`;
}

type JourneyState = 'done' | 'next' | 'blocked';

/** The act a `next` step offers on the rail itself. */
export type JourneyAction = 'grant-read' | 'enable-opt-in' | 'grant-reveal';

export type JourneyStep = {
  readonly title: string;
  readonly note: string;
  readonly state: JourneyState;
  readonly action?: JourneyAction;
};

/**
 * setupJourney is the five-step workload-integration journey (#18, the locked
 * prototype's rail), told against what this build can actually do.
 *
 * The journey describes permission readiness, not observed delivery health.
 * A read grant permits configuration and secret-presence delivery, but does not
 * prove that a workload fetched successfully. Reveal remains blocked until the
 * project's machine-reveal opt-in is enabled; this is an available capability
 * with an unmet prerequisite, not an unimplemented feature.
 *
 * `null` for an automation principal: automation never delivers to a workload,
 * so it has no setup journey at all.
 */
export function setupJourney(
  kind: 'workload' | 'automation',
  scope: readonly MachineEnvScope[],
  machineReveal: boolean,
): JourneyStep[] | null {
  if (kind === 'automation') {
    return null;
  }
  const read = scope.filter((s) => s.read);
  const revealed = scope.filter((s) => s.read && s.reveal);
  const named = read.map((s) => s.name).join(', ');
  return [
    {
      title: 'Service account minted',
      note: 'kind: workload, immutable at creation',
      state: 'done',
    },
    {
      title:
        read.length === 0
          ? 'Grant read on an environment'
          : `read granted: ${named}`,
      note: 'delivers configuration and secret presence only',
      state: read.length === 0 ? 'next' : 'done',
      ...(read.length === 0 ? { action: 'grant-read' } : {}),
    },
    {
      title:
        read.length === 0
          ? 'Allow configuration delivery'
          : 'Read grant permits configuration delivery',
      note: 'Permission state only; a successful fetch has not been verified here. Each fetch is audited.',
      state: read.length === 0 ? 'next' : 'done',
    },
    {
      title: machineReveal
        ? 'Project machine-reveal opt-in is on'
        : 'Enable the project machine-reveal opt-in',
      note: machineReveal
        ? 'workload and automation principals in this project may hold reveal; withdrawing the opt-in makes every such grant inert on the next fetch'
        : 'a deliberate per-project act (project-settings ∧ reveal, second factor): it admits a standing decryption capability onto machine principals',
      state: machineReveal ? 'done' : 'next',
      ...(machineReveal ? {} : { action: 'enable-opt-in' }),
    },
    {
      title:
        revealed.length === 0
          ? 'Grant reveal on the environments the workload needs'
          : `reveal granted: ${revealed.map((s) => s.name).join(', ')}`,
      note: machineReveal
        ? 'secret plaintext is delivered on the next fetch; the widening ceremony names the environments it reaches'
        : 'refused by the grant API until the opt-in above is on',
      state: !machineReveal ? 'blocked' : revealed.length > 0 ? 'done' : 'next',
      ...(machineReveal && revealed.length === 0 ? { action: 'grant-reveal' } : {}),
    },
  ];
}

export type ExpiryTier = 'danger' | 'warn' | 'none';

export type ExpiryLabel = {
  readonly text: string;
  /** Colour only echoes the words: expired or within 7 days is danger, within 30 is warn. */
  readonly tier: ExpiryTier;
};

/**
 * expiryLabel is the in-product-first expiry signal (#17): the product says so
 * before any email does, and it says it in words rather than in a colour.
 */
export function expiryLabel(credential: MachineCredential, now: Date): ExpiryLabel {
  if (credential.revoked_at !== undefined) {
    return { text: 'revoked', tier: 'none' };
  }
  if (credential.lifetime === 'indefinite') {
    return { text: 'no expiry', tier: 'none' };
  }
  if (credential.expires_at === undefined) {
    return { text: 'expiry unknown', tier: 'none' };
  }
  const days = Math.ceil((new Date(credential.expires_at).getTime() - now.getTime()) / 86_400_000);
  if (days <= 0) {
    return { text: 'expired', tier: 'danger' };
  }
  return {
    text: `expires in ${String(days)} ${days === 1 ? 'day' : 'days'}`,
    tier: days <= 7 ? 'danger' : days <= 30 ? 'warn' : 'none',
  };
}

/** lastUsedLabel keeps "never used" and "used at the epoch" different facts. */
export function lastUsedLabel(credential: MachineCredential): string {
  if (credential.last_used_at === undefined) return 'never used';
  const from = credential.last_used_address === undefined ? '' : ` from ${credential.last_used_address}`;
  return `last used ${isoMinute(credential.last_used_at)}${from}`;
}

/** The last presentation the account's allowed networks refused, or null if none. */
export function lastRefusedLabel(credential: MachineCredential): string | null {
  if (credential.last_refused_at === undefined) return null;
  const from = credential.last_refused_address ?? 'an unknown address';
  // Not "outside the list": a trusted proxy's own address is refused inside it.
  return `refused by the allowed networks ${isoMinute(credential.last_refused_at)} from ${from}`;
}

/** One network per line; commas and spaces separate too. */
export function parseNetworks(text: string): string[] {
  return text.split(/[\s,]+/).filter((entry) => entry !== '');
}

const LOCKOUT_OPENING = 'confirm this change: ';

/**
 * The server's lockout warning (which live credentials the list may stop), or
 * null for any other outcome. Sending the same list with `confirm` applies it.
 */
export function lockoutWarning(error: unknown): string | null {
  if (!(error instanceof ApiError) || error.status !== 409) return null;
  return error.detail?.startsWith(LOCKOUT_OPENING) === true
    ? error.detail.slice(LOCKOUT_OPENING.length)
    : null;
}

export function allowedNetworksFailureText(error: unknown): string {
  if (error instanceof WideningReauthFailure) {
    return 'The passkey reauthentication did not complete. The list is unchanged.';
  }
  if (!(error instanceof ApiError)) {
    return 'The list could not be saved. It may still have changed: reload before retrying.';
  }
  return statusText(
    error,
    {
      400: `The server refused the list${error.detail === undefined ? '' : `: ${error.detail}`}. Nothing changed.`,
      403: 'Changing allowed networks needs manage-identities on this project. Nothing changed.',
      404: 'That service account is no longer here.',
      409: (error) => error.detail === undefined ? 'The server refused this change. Widening a list needs a disclosure capability over every environment the account reaches, plus a fresh reauthentication. Nothing changed.' : `${error.detail}. Nothing changed.`,
      429: commonRefusalText.requests,
    },
    `The list could not be saved (server error ${String(error.status)}). It may still have changed: reload before retrying.`,
  );
}

export function useSetAllowedNetworks(p: ProjectRef) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (input: { serviceAccount: string; networks: string[]; confirm: boolean }) =>
      withWideningReauth(setServiceAccountAllowedNetworksOp, () =>
        parsed(setServiceAccountAllowedNetworksOp, {
          path: { org: p.org, project: p.project, serviceAccount: input.serviceAccount },
          body: { networks: input.networks, confirm: input.confirm },
        }),
      ),
    // On failure too: a lost response may still have committed.
    onSettled: () => {
      void queries.invalidateQueries({ queryKey: accountsKey(p) });
    },
  });
}

type IssuerPlatform = 'kubernetes' | 'forgejo' | 'github-actions';

type ClaimField = {
  readonly claim: string;
  readonly label: string;
  /** `id` is a decimal id (digits only) that the issuer emits, and the binding pins, as a string. */
  readonly kind: 'string' | 'id' | 'event';
  /** Prefilled in a new binding; the operator may change it. */
  readonly defaultValue?: string;
};

export type FederationPreset = {
  readonly id: IssuerPlatform;
  readonly label: string;
  readonly issuer: string;
  /** Seeded into the subject field; empty when the subject must come from a real token. */
  readonly subject: string;
  /** Placeholder shown in the subject field when `subject` is empty. */
  readonly subjectHint?: string;
  readonly audience: string;
  /**
   * The claims this platform's bindings MUST pin, which the server refuses a
   * binding without. They are fields rather than fixed values because the
   * immutable identifiers are per-repository and per-cluster.
   */
  readonly claims: readonly ClaimField[];
};

/**
 * FEDERATION_PRESETS carry the per-platform pin rules the server enforces at
 * binding creation, so the form asks for them rather than letting the operator
 * discover them as a 400.
 *
 * Kubernetes pins the ServiceAccount UID through its JSON Pointer, a
 * recreated ServiceAccount with the same name has a different UID, which is
 * precisely what the pin closes. The two CI platforms must pin `event_name`,
 * and GitHub Actions additionally pins the repository ids, because a
 * renamed-and-reused repository path would otherwise inherit the binding, plus
 * `ref_protected`, `runner_environment` and `job_workflow_ref`, which narrow
 * which runs are given the binding's credentials. GitHub emits every one of
 * these as a JSON string ("74", "true"), and the server refuses a required pin
 * of any other kind, so every field here is pinned as a string.
 */
export const KUBERNETES_PRESET: FederationPreset = {
  id: 'kubernetes',
  label: 'Kubernetes ServiceAccount token',
  issuer: 'https://kubernetes.default.svc.cluster.local',
  subject: 'system:serviceaccount:hikyo-system:hikyo-fetch',
  audience: '',
  claims: [
    { claim: '/kubernetes.io/serviceaccount/uid', label: 'ServiceAccount UID', kind: 'string' },
  ],
};

const FORGEJO_PRESET: FederationPreset = {
  id: 'forgejo',
  label: 'Forgejo Actions',
  issuer: 'https://git.example.org',
  subject: 'repo:owner/repository:ref:refs/heads/main',
  audience: '',
  claims: [
    { claim: 'repository', label: 'Repository', kind: 'string' },
    { claim: 'event_name', label: 'Event name', kind: 'event', defaultValue: 'push' },
  ],
};

const GITHUB_ACTIONS_PRESET: FederationPreset = {
  id: 'github-actions',
  label: 'GitHub Actions',
  issuer: 'https://token.actions.githubusercontent.com',
  // GitHub's subject format varies (repositories created, renamed or transferred
  // after 2026-07-15 use the immutable form), so the operator copies it from a
  // real token rather than editing a guess.
  subject: '',
  subjectHint: 'copy sub from a real token, e.g. repo:owner/repository:ref:refs/heads/main',
  audience: '',
  claims: [
    { claim: 'repository_id', label: 'Repository id', kind: 'id' },
    { claim: 'repository_owner_id', label: 'Repository owner id', kind: 'id' },
    { claim: 'event_name', label: 'Event name', kind: 'event', defaultValue: 'push' },
    { claim: 'ref_protected', label: 'Ref protected', kind: 'string', defaultValue: 'true' },
    { claim: 'runner_environment', label: 'Runner environment', kind: 'string', defaultValue: 'github-hosted' },
    { claim: 'job_workflow_ref', label: 'Job workflow ref', kind: 'string' },
  ],
};

export const FEDERATION_PRESETS: readonly FederationPreset[] = [
  KUBERNETES_PRESET,
  FORGEJO_PRESET,
  GITHUB_ACTIONS_PRESET,
];

/** presetFieldId keeps a JSON-Pointer claim usable as an element id. */
export function presetFieldId(claim: string): string {
  return `binding-${claim.replace(/[^a-z0-9]+/gi, '-').replace(/^-|-$/g, '')}`;
}

/** The server's DefaultCredentialLifetime (internal/service/identities.go), in seconds. */
export const DEFAULT_CREDENTIAL_LIFETIME_SECONDS = 30 * 24 * 60 * 60;

/**
 * CREDENTIAL_LIFETIMES is the lifetime choice shared by the bearer mint and
 * the federation binding, which is #17's rule rather than a convenience: a
 * binding is a standing permission to present tokens and expires on the same
 * terms as a bearer credential, renewal is a mint, never an edit, because
 * bindings are immutable.
 *
 * The instance ceiling is not readable by an ordinary identity manager, so the
 * presets are not trimmed to it: the server clamps and says so (`clamped`).
 *
 * `indefinite` is present and DISABLED with its reason, exactly as the frozen
 * prototype has it: the instance opt-in that admits it is off by default, and a
 * missing option would leave an operator wondering whether the product has the
 * concept at all.
 */
export const CREDENTIAL_LIFETIMES: ReadonlyArray<{
  readonly id: string;
  readonly label: string;
  readonly seconds?: number;
  readonly disabled?: boolean;
}> = [
  { id: 'default', label: 'Instance default (30 days)' },
  { id: '30d', label: '30 days', seconds: 30 * 24 * 60 * 60 },
  { id: '90d', label: '90 days', seconds: 90 * 24 * 60 * 60 },
  { id: '180d', label: '180 days', seconds: 180 * 24 * 60 * 60 },
  { id: '1y', label: '1 year', seconds: 365 * 24 * 60 * 60 },
  {
    id: 'indefinite',
    label: 'Indefinite: requires the instance allow_indefinite opt-in',
    disabled: true,
  },
];

/** The seconds a preset asks for; undefined for the instance default. */
export function lifetimeSecondsFor(id: string): number | undefined {
  return CREDENTIAL_LIFETIMES.find((entry) => entry.id === id)?.seconds;
}

/** The events a CI binding can pin. The last two are the refused pair. */
export const CI_EVENTS = ['push', 'workflow_dispatch', 'pull_request', 'pull_request_target'] as const;

/**
 * pullRequestRefusal names why a pull-request binding is refused.
 *
 * The protection comes from the PINNED EVENT, never from the subject's shape:
 * a `pull_request_target` token carries the ordinary ref-form subject, the
 * default branch's, the one a production binding names, so a binding that
 * pinned only the subject would already be reachable from a pull request.
 * Returning the sentence rather than a boolean keeps what is shown and what is
 * refused as one thing.
 */
export function pullRequestRefusal(eventName: string): string | null {
  if (eventName !== 'pull_request' && eventName !== 'pull_request_target') {
    return null;
  }
  return (
    `Refused: this binding pins event_name ${eventName}. A pull-request workflow runs ` +
    `third-party code, so binding it hands every pull-request author this service ` +
    `account's fetch authority.`
  );
}

/**
 * serviceAccountNameRefusal is the create form's client-side name gate, refused
 * HERE rather than as a 400 so an operator meets it as a form.
 *
 * It mirrors the server's `name == "" || len(name) > 64` (ErrServiceAccountName)
 * BYTE-FOR-BYTE: the name is sent untrimmed, so what is validated is what the
 * server stores, and the limit is 64 BYTES, Go's `len` on a UTF-8 string, not
 * 64 UTF-16 code units, so 22 three-byte characters already exceed it. Trimming
 * would silently change the contract: " prod " sent as "prod" could collide
 * with a different, byte-distinct account the server would have accepted.
 */
export function serviceAccountNameRefusal(name: string): string | null {
  if (name === '') {
    return 'A service account needs a name. Nothing was created.';
  }
  if (new TextEncoder().encode(name).length > 64) {
    return 'The name is too long: 64 bytes at most. Nothing was created.';
  }
  return null;
}

/**
 * createServiceAccountRefusalText names a create refusal in the create verb's
 * OWN vocabulary, every status, never delegating to `identityRefusalText`.
 *
 * The shared mapper is wrong here in three places: its 409 is the MINT's
 * conflict ("the live-credential ceiling, or an identical binding") rather than
 * a duplicate name; its 403 demands a disclosure capability and reauthentication
 * that a create never needs (create is `manage-identities`, no disclosure); and
 * its 404 says "that service account is no longer here" when a create 404 is the
 * PROJECT (or the authorization mask). Each wrong sentence sends the operator to
 * the wrong place.
 */
export function createServiceAccountRefusalText(error: unknown): string {
  return statusText(error, {
    400: 'The server refused that name: it must be 1–64 bytes. Nothing was created.',
    401: 'The session could not be authenticated. Reload and sign in before creating a service account.',
    403: 'Creating a service account needs manage-identities on this project. Nothing was created.',
    404: 'This project is no longer here, or you may not administer its identities. Nothing was created.',
    409: 'That name is already used by a live service account here, or this project has reached a service-account limit. Choose another name. Nothing was created.',
    429: commonRefusalText.requests,
  }, 'The service account could not be created.', (error) => `The service account could not be created (server error ${String(error.status)}).`);
}

/**
 * deleteServiceAccountRefusalText names a delete refusal in the delete verb's
 * own vocabulary. It deliberately says nothing about disclosure capabilities or
 * reauthentication, deprovisioning runs under the plain capability with no
 * disclosure gate, so the shared 403 sentence would directly contradict the
 * contract. A 404 is the concurrent-deletion case: already gone.
 */
export function deleteServiceAccountRefusalText(error: unknown): string {
  return statusText(error, {
    401: 'The session could not be authenticated. Reload and sign in before deleting a service account.',
    403: 'Deleting a service account needs manage-identities on this project.',
    404: 'That service account is no longer here; someone may have deleted it already.',
    409: 'This account cannot be deleted while a certificate, dynamic lease, draft, definition plan or approval request still names it, or a policy lists it as a bypasser. Revoke its credentials instead: that stops its access to Hikyo. Revoke active leases separately. Nothing changed.',
    429: commonRefusalText.requests,
  }, 'The service account could not be deleted.', (error) => `The service account could not be deleted (server error ${String(error.status)}).`);
}

/**
 * createServiceAccountFailureText adds the issued-but-unconfirmed honesty: a
 * create whose response was lost, or returned a 500 or an unparseable body, may
 * still have COMMITTED, and a blind retry then reads the duplicate-name 409 as
 * a fresh failure. The refusals DECIDED before any commit (a malformed name,
 * authorization, a duplicate/limit, the budget) carry no such ambiguity, so
 * they stay the plain sentence.
 */
export function createServiceAccountFailureText(error: unknown): string {
  const base = createServiceAccountRefusalText(error);
  if (error instanceof ApiError && [400, 401, 403, 404, 409, 429].includes(error.status)) {
    return base;
  }
  return `${base} A service account may still have been created: check the inventory before retrying, since a retry can be refused as a duplicate name.`;
}

/**
 * deleteServiceAccountFailureText is the same honesty for a delete: a lost
 * response may still have removed the account and released its grants. The
 * pre-commit refusals (401/403/409/429, and 404 which means it was already gone)
 * stay plain.
 */
export function deleteServiceAccountFailureText(error: unknown): string {
  const base = deleteServiceAccountRefusalText(error);
  if (error instanceof ApiError && [401, 403, 404, 409, 429].includes(error.status)) {
    return base;
  }
  return `${base} The account may still have been deleted: check the inventory before retrying.`;
}

/**
 * identityRefusalText names what actually happened, in the vocabulary of the
 * act that failed. A machine-identity refusal is never "your access may have
 * changed", the caller holds `manage-identities` or they never saw the page.
 */
export function identityRefusalText(error: unknown): string {
  if (error instanceof ApiError) {
    return statusText(
      error,
      {
        400: 'The server refused that as malformed. Check the issuer, subject, audience and the pinned claims; every one of them is matched byte-for-byte.',
        403: 'The server refused this act. Minting or binding needs a disclosure capability over every environment the account reaches in the resulting state, plus a fresh reauthentication.',
        404: 'That service account is no longer here.',
        409: (error) => error.detail ?? 'The server refused this as a conflict: the live-credential ceiling, or an identical binding that already exists.',
        429: commonRefusalText.requests,
      },
      `The act could not be completed (server error ${String(error.status)}).`,
    );
  }
  if (error instanceof Error && error.name === 'NotAllowedError') {
    return 'The passkey prompt was dismissed or timed out. Nothing was minted.';
  }
  return 'The act could not be completed.';
}

/**
 * mintFailureText is the refusal for a mint request that WAS ISSUED.
 *
 * It is a different sentence from `identityRefusalText` because the honest
 * answer is different: once the request left, a failure carries no information
 * about whether the server committed, a transport that dropped the response,
 * or a body this build could not parse, both leave a credential that may exist
 * and whose value is gone forever. Saying "the mint failed" there would be a
 * guess, and the wrong one leaves a live credential nobody is looking for.
 */
export function mintFailureText(error: unknown): string {
  return `${identityRefusalText(error)} A credential may still have been minted: its value is not recoverable, so check the rows below and revoke anything you did not expect.`;
}

/**
 * bindingFailureText is the same issued-not-confirmed honesty for a binding: a
 * lost response may still have created a live external login path, and the row
 * list is the only place it would show.
 */
export function bindingFailureText(error: unknown): string {
  return `${identityRefusalText(error)} The binding may still have been created: check the account's rows and revoke anything you did not expect.`;
}
