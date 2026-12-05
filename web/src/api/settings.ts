import {
  cloneEnvironmentOp,
  createEnvironmentOp,
  createOrgOp,
  createProjectOp,
  deleteEnvironmentOp,
  deleteOrgOp,
  deleteProjectOp,
  getEnvironmentSettingsOp,
  getOrgOp,
  getOrgRetentionOp,
  getProjectOp,
  listOrgsOp,
  listProjectsOp,
  renameEnvironmentOp,
  reencryptInstanceOp,
  reencryptProjectOp,
  renameOrgOp,
  renameProjectOp,
  reorderEnvironmentsOp,
  rotateDekOp,
  rotateMasterKeyOp,
  clearOrgIdentityImageOp,
  clearProjectIdentityImageOp,
  rotateRootKeyOp,
  rotateScanningKeyOp,
  rotateTokenKeyOp,
  setEnvironmentSettingsOp,
  setOrgIdentityImageOp,
  setOrgIdentityOp,
  setProjectIdentityImageOp,
  setProjectIdentityOp,
  setOrgRetentionOp,
  setProjectRetentionOp,
} from '@hikyo/operations';
import { withWideningReauth } from './rules.ts';
import {
  zEnvironmentList,
  zEnvironmentSettings,
  zOrg,
  zOrgList,
  zProject,
  zProjectList,
  zProjectRetentionPolicy,
  zRetentionPolicy,
} from '@hikyo/zod';
import {
  useMutation,
  useQueries,
  useQuery,
  useQueryClient,
  type QueryClient,
  type UseQueryResult,
} from '@tanstack/react-query';
import type { IdentityRequest } from '@hikyo/client';
import type { Client } from '@hikyo/runtime-core';
import type { z } from 'zod';
import { useEffect } from 'react';

import { commonRefusalText, statusText } from './statusText.ts';
import { useAuth } from '../app/AuthProvider.tsx';
import { ApiError, ok, parsed } from './client.ts';
import { environmentOwnedQueryPrefixes, environmentTopologyQueryPrefixes, environmentsKey } from './keys.ts';
import { environmentListQueryOptions, projectRetentionQueryOptions } from './hierarchyQueries.ts';
import { useMetadataQuery } from './metadataQuery.ts';
import type { EnvironmentNode, ProjectNode } from './access.ts';
import { useTransport } from './transport.tsx';

/**
 * The organisation, project and instance settings surfaces (#60), riding the
 * hierarchy and retention APIs (#48, #53) exactly as they are.
 *
 * Pure formatting and validation live here so both retention editors preserve
 * the wire's exact seconds and refuse malformed human input the same way.
 */

type Org = z.infer<typeof zOrg>;
type OrgList = z.infer<typeof zOrgList>;
type Project = z.infer<typeof zProject>;
export type RetentionPolicy = z.infer<typeof zRetentionPolicy>;
export type ProjectRetentionPolicy = z.infer<typeof zProjectRetentionPolicy>;
type EnvironmentSettings = z.infer<typeof zEnvironmentSettings>;

const orgKey = (org: string) => ['org', org] as const;
const orgsListKey = ['orgs-instance'] as const;
const projectsKey = (org: string) => ['projects', org] as const;
const projectKey = (org: string, project: string) => ['project', org, project] as const;
/** Every environment's settings in one project: the prefix a project-wide refresh invalidates. */
export const environmentSettingsPrefix = (org: string, project: string) =>
  ['environment-settings', org, project] as const;
const environmentSettingsKey = (org: string, project: string, environment: string) =>
  [...environmentSettingsPrefix(org, project), environment] as const;
const orgRetentionKey = (org: string) => ['org-retention', org] as const;

// --- reads ------------------------------------------------------------------

export function useOrg(org: string): UseQueryResult<Org> {
  return useQuery({
    queryKey: orgKey(org),
    queryFn: () => parsed(getOrgOp, { path: { org } }),
    enabled: org !== '',
  });
}

export function useProject(org: string, project: string): UseQueryResult<Project> {
  return useQuery({
    queryKey: projectKey(org, project),
    queryFn: () => parsed(getProjectOp, { path: { org, project } }),
    enabled: org !== '' && project !== '',
  });
}

export function useEnvironments(
  org: string,
  project: string,
  refetchInterval: number | false = false,
): UseQueryResult<z.infer<typeof zEnvironmentList> | null> {
  const transport = useTransport();
  const queries = useQueryClient();
  const listing = useQuery({
    ...environmentListQueryOptions({ org, project }, transport.client),
    refetchInterval,
  });
  useEffect(() => {
    // Only an authoritative successful list can retire data. A failed refresh
    // keeps the last usable topology and must not erase another workspace's cache.
    // A null metadata tombstone means unavailable, never an empty topology.
    if (!listing.isSuccess || listing.data === null) return;
    const present = new Set(listing.data.items.map((environment) => environment.id));
    for (const queryKey of environmentOwnedQueryPrefixes({ org, project })) {
      queries.removeQueries({
        queryKey,
        predicate: (query) => {
          const environment = query.queryKey[queryKey.length];
          return typeof environment === 'string' && !present.has(environment);
        },
      });
    }
    // removeQueries destroys pending queries too, so late responses cannot
    // repopulate a removed environment after its observers have detached.
  }, [listing.data, listing.isSuccess, org, project, queries]);
  return listing;
}

/** One canonical project-list hook and query key for every chrome surface. */
export function useProjects(org: string): UseQueryResult<z.infer<typeof zProjectList> | null> {
  const transport = useTransport();
  return useMetadataQuery(projectsKey(org),
    (signal) => parsed(listProjectsOp, { path: { org }, ...transport, signal }), org !== '');
}

export function useOrgRetention(org: string): UseQueryResult<RetentionPolicy> {
  return useQuery({
    queryKey: orgRetentionKey(org),
    queryFn: () => parsed(getOrgRetentionOp, { path: { org } }),
    enabled: org !== '',
  });
}

export function useProjectRetention(
  org: string,
  project: string,
): UseQueryResult<ProjectRetentionPolicy> {
  return useQuery(projectRetentionQueryOptions({ org, project }));
}

type ProjectRetentionReadState =
  | { readonly status: 'pending' }
  | { readonly status: 'error'; readonly error: unknown }
  | { readonly status: 'ready'; readonly policy: ProjectRetentionPolicy };

/** Read every project's effective retention policy for the org-policy summary. */
export function useProjectRetentions(
  org: string,
  projects: readonly { readonly id: string }[],
): ReadonlyMap<string, ProjectRetentionReadState> {
  const results = useQueries({
    queries: projects.map((project) => ({
      ...projectRetentionQueryOptions({ org, project: project.id }),
      enabled: org !== '',
    })),
  });

  const states = new Map<string, ProjectRetentionReadState>();
  projects.forEach((project, index) => {
    const result = results[index];
    if (result === undefined || result.isPending) {
      states.set(project.id, { status: 'pending' });
    } else if (result.isError) {
      states.set(project.id, { status: 'error', error: result.error });
    } else if (result.data === undefined) {
      states.set(project.id, {
        status: 'error',
        error: new Error('project retention query settled without a parsed policy'),
      });
    } else {
      states.set(project.id, { status: 'ready', policy: result.data });
    }
  });
  return states;
}

export type EnvironmentSettingsReadState =
  | { readonly status: 'pending' }
  | { readonly status: 'unreadable' }
  | { readonly status: 'forbidden' }
  | { readonly status: 'error'; readonly error: unknown }
  | {
      readonly status: 'ready';
      readonly protected: boolean;
      readonly reauth_window_seconds: number | null | undefined;
    };

type EnvironmentSettingsQueryResult = {
  readonly isPending: boolean;
  readonly isError: boolean;
  readonly data: EnvironmentSettings | undefined;
  readonly error: unknown;
};

/** Map one query result without collapsing pending or refusals into policy. */
export function environmentSettingsReadState(
  result: EnvironmentSettingsQueryResult | undefined,
): EnvironmentSettingsReadState {
  if (result === undefined || result.isPending) {
    return { status: 'pending' };
  }
  if (result.isError) {
    if (result.error instanceof ApiError && result.error.status === 404) {
      return { status: 'unreadable' };
    }
    if (result.error instanceof ApiError && result.error.status === 403) {
      return { status: 'forbidden' };
    }
    return { status: 'error', error: result.error };
  }
  if (result.data === undefined) {
    return {
      status: 'error',
      error: new Error('environment settings query settled without parsed settings'),
    };
  }
  return {
    status: 'ready',
    protected: result.data.protected,
    reauth_window_seconds: result.data.reauth_window_seconds,
  };
}

/** Shared query options: one resource, one key, one parsed boundary. */
export function environmentSettingsQueryOptions(
  org: string,
  project: string,
  environment: string,
  // Threaded so the matrix's per-environment settings fan-out reaches the
  // REMOTE inside a workspace (#71). Undefined is this instance's own server.
  client?: Client,
) {
  return {
    queryKey: environmentSettingsKey(org, project, environment),
    queryFn: () =>
      parsed(getEnvironmentSettingsOp, { path: { org, project, environment }, client }),
    enabled: org !== '' && project !== '' && environment !== '',
  } as const;
}

/**
 * useEnvironmentSettings reads the per-environment policy for a whole project.
 *
 * One query per environment because that is what the API offers, and each is
 * its own authorization: `environment.settings-read` is `read@environment`, so
 * a member manager who holds no `read` gets a uniform 404 per environment.
 * Only that 404 is unreadable; pending, forbidden and faults stay distinct.
 */
export function useEnvironmentSettings(
  org: string,
  project: string,
  environments: readonly { id: string }[],
): ReadonlyMap<string, EnvironmentSettingsReadState> {
  const results = useQueries({
    queries: environments.map((env) => environmentSettingsQueryOptions(org, project, env.id)),
  });
  const map = new Map<string, EnvironmentSettingsReadState>();
  environments.forEach((env, index) => {
    map.set(env.id, environmentSettingsReadState(results[index]));
  });
  return map;
}

type QueryReadStatus = { readonly isPending: boolean; readonly isError: boolean };

/** Compute the one action gate from every hierarchy and settings dependency. */
export function orgTopologyReadiness(
  org: string,
  projects: QueryReadStatus,
  environments: readonly QueryReadStatus[],
  settings: readonly EnvironmentSettingsReadState[],
): { readonly isPending: boolean; readonly isError: boolean; readonly ready: boolean } {
  const isPending =
    projects.isPending ||
    environments.some((query) => query.isPending) ||
    settings.some((state) => state.status === 'pending');
  const isError =
    projects.isError ||
    environments.some((query) => query.isError) ||
    settings.some((state) => state.status === 'forbidden' || state.status === 'error');
  return { isPending, isError, ready: org !== '' && !isPending && !isError };
}

/**
 * useOrgTopology is the org's projects, their environments and each
 * environment's protection, the one shape the grant modal's scope select and
 * the org-scope blast enumeration both need. `ready` is the action gate: it is
 * true only after every hierarchy and settings read settled without a
 * forbidden or unexpected failure. Consumers must not open actions before it.
 *
 * It is deliberately the whole org rather than the active project: an
 * org-scoped grant reaches every project, and a warning that enumerated only
 * the project the human happened to be looking at would understate exactly the
 * thing it exists to state.
 */
export function useOrgTopology(org: string): {
  readonly projects: readonly ProjectNode[];
  readonly isPending: boolean;
  readonly isError: boolean;
  readonly ready: boolean;
} {
  const projects = useProjects(org);
  const items = projects.isSuccess && projects.data !== null ? projects.data.items : [];

  const environments = useQueries({
    queries: items.map((project) => environmentListQueryOptions({ org, project: project.id })),
  });

  const flat = items.flatMap((project, index) => {
    const result = environments[index];
    return result?.data == null
      ? []
      : result.data.items.map((env) => ({ project: project.id, env }));
  });

  const settings = useQueries({
    queries: flat.map(({ project, env }) =>
      environmentSettingsQueryOptions(org, project, env.id),
    ),
  });

  const protection = new Map<string, EnvironmentSettingsReadState>();
  flat.forEach(({ env }, index) => {
    protection.set(env.id, environmentSettingsReadState(settings[index]));
  });

  const readiness = orgTopologyReadiness(
    org,
    projects,
    environments,
    [...protection.values()],
  );
  const isPending = readiness.isPending;
  const isError = readiness.isError || projects.data === null || environments.some((query) => query.data === null);
  const ready = readiness.ready && !isError;

  const nodes: ProjectNode[] = ready
    ? items.map((project, index) => {
        const environmentResult = environments[index];
        if (environmentResult?.data == null) {
          throw new Error(`project ${project.id} settled without parsed environments`);
        }
        return {
          id: project.id,
          name: project.name,
          environments: environmentResult.data.items.map((env): EnvironmentNode => {
            const state = protection.get(env.id);
            if (state === undefined || state.status === 'pending') {
              throw new Error(`environment ${env.id} settled without settings state`);
            }
            return {
              id: env.id,
              name: env.name,
              isProtected: state.status === 'ready' ? state.protected : null,
            };
          }),
        };
      })
    : [];

  return {
    projects: nodes,
    isPending,
    isError,
    ready,
  };
}

// --- instance administration ------------------------------------------------

/**
 * useInstanceOrgs is the OPERATOR's enumeration of every organisation on the
 * instance, `instance-config`, which is MFA-mandatory.
 *
 * A password-only session is refused 403 here, and that refusal is rendered as
 * its own honest state rather than as an empty list: the answer is not "there
 * are no organisations", it is "this session has not presented a second
 * factor". The navigation rail asks a different question entirely
 * (`listMyOrgs`, #56) and needs no factor at all.
 * `origin` filters the operator list to manually created or self-served orgs;
 * omitted means all origins. `enabled` controls whether the query runs.
 */
export function useInstanceOrgs(enabled = true, origin?: OrgOrigin): UseQueryResult<OrgList> {
  return useQuery({
    queryKey: [...orgsListKey, origin ?? 'all'],
    // `?origin=` is the operator's filter for self-served orgs (#585 d9):
    // pruning them is the ordinary delete.
    queryFn: () => parsed(listOrgsOp, origin === undefined ? {} : { query: { origin } }),
    enabled,
  });
}

/** How an org came to exist (#585 d8): an operator's create or a sign-up. */
export type OrgOrigin = Org['origin'];

/** The operator-facing word for an origin: a sign-up's org is self-served. */
export function orgOriginLabel(origin: OrgOrigin): string {
  return origin === 'registration' ? 'self-serve' : 'manual';
}

export function useCreateOrg(onCreated?: (org: Org) => void) {
  const auth = useAuth();
	return useMutation({
		mutationFn: (input: { name: string }) =>
			parsed(createOrgOp, { body: { name: input.name } }),
		// A successful create invalidates the creator's session. Hook-level
		// success runs before query invalidation unmounts the caller; a per-call
		// mutate callback is not guaranteed to run after that unmount.
		onSuccess: onCreated,
		onSettled: () => auth.refreshSession(),
  });
}

export function useDeleteOrg(onDeleted?: () => void) {
  const auth = useAuth();
  return useMutation({
    mutationFn: (input: { org: string }) => ok(deleteOrgOp, { path: { org: input.org } }),
    onSuccess: onDeleted,
    onSettled: () => auth.refreshSession(),
  });
}

export function useRenameOrg() {
  const auth = useAuth();
  return useMutation({
    mutationFn: (input: { org: string; name: string }) =>
      parsed(renameOrgOp, { path: { org: input.org }, body: { name: input.name } }),
    onSettled: () => auth.refreshSession(),
  });
}

export function useRenameProject(org: string) {
  const auth = useAuth();
  return useMutation({
    mutationFn: (input: { project: string; name: string }) =>
      parsed(renameProjectOp, { path: { org, project: input.project }, body: { name: input.name } }),
    onSettled: () => auth.refreshSession(),
  });
}

/** Refresh every read that carries an identity: my-orgs, the org, and the project reads and lists. */
async function invalidateIdentity(queries: QueryClient): Promise<void> {
  await Promise.all(
    ['orgs', 'org', 'projects', 'project'].map((head) => queries.invalidateQueries({ queryKey: [head] })),
  );
}

type IdentityImageInput = { readonly blob: Blob; readonly contentType: string };

/**
 * The three identity writes for an organisation (manage-members). The page stays
 * mounted across an org switch and a mutation's function follows the latest
 * render, so the target travels in the variables: a save queued on one org can
 * never land on the next.
 */
export function useOrgIdentityMutations(org: string) {
  const queries = useQueryClient();
  const settled = { onSettled: () => invalidateIdentity(queries) };
  const set = useMutation({
    mutationFn: (input: { org: string; body: IdentityRequest }) =>
      parsed(setOrgIdentityOp, { path: { org: input.org }, body: input.body }),
    ...settled,
  });
  const setImage = useMutation({
    mutationFn: (input: { org: string; image: IdentityImageInput }) =>
      parsed(setOrgIdentityImageOp, {
        path: { org: input.org },
        body: input.image.blob,
        headers: { 'Content-Type': input.image.contentType },
      }),
    ...settled,
  });
  const clearImage = useMutation({
    mutationFn: (input: { org: string }) => parsed(clearOrgIdentityImageOp, { path: { org: input.org } }),
    ...settled,
  });
  return {
    set: { mutateAsync: (body: IdentityRequest) => set.mutateAsync({ org, body }) },
    setImage: { mutateAsync: (image: IdentityImageInput) => setImage.mutateAsync({ org, image }) },
    clearImage: { mutateAsync: () => clearImage.mutateAsync({ org }) },
  };
}

/** The three identity writes for a project (manage-projects); the target travels as for an org. */
export function useProjectIdentityMutations(org: string, project: string) {
  const queries = useQueryClient();
  const settled = { onSettled: () => invalidateIdentity(queries) };
  const set = useMutation({
    mutationFn: (input: { path: { org: string; project: string }; body: IdentityRequest }) =>
      parsed(setProjectIdentityOp, input),
    ...settled,
  });
  const setImage = useMutation({
    mutationFn: (input: { path: { org: string; project: string }; image: IdentityImageInput }) =>
      parsed(setProjectIdentityImageOp, {
        path: input.path,
        body: input.image.blob,
        headers: { 'Content-Type': input.image.contentType },
      }),
    ...settled,
  });
  const clearImage = useMutation({
    mutationFn: (input: { path: { org: string; project: string } }) =>
      parsed(clearProjectIdentityImageOp, input),
    ...settled,
  });
  const path = { org, project };
  return {
    set: { mutateAsync: (body: IdentityRequest) => set.mutateAsync({ path, body }) },
    setImage: { mutateAsync: (image: IdentityImageInput) => setImage.mutateAsync({ path, image }) },
    clearImage: { mutateAsync: () => clearImage.mutateAsync({ path }) },
  };
}

export function useDeleteProject(org: string, onDeleted?: () => void) {
  const auth = useAuth();
  return useMutation({
    mutationFn: (input: { project: string }) =>
      ok(deleteProjectOp, { path: { org, project: input.project } }),
    onSuccess: onDeleted,
    onSettled: () => auth.refreshSession(),
  });
}

// --- authoring --------------------------------------------------------------

/**
 * useCreateProject writes one project into an organisation.
 *
 * On success it invalidates only the project list for this org, the exact key
 * every chrome surface reads through `useProjects`, so the new row appears
 * without a reload and nothing else refetches.
 */
export function useCreateProject(org: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (input: { name: string }) =>
      parsed(createProjectOp, { path: { org }, body: { name: input.name } }),
    onSuccess: () => queries.invalidateQueries({ queryKey: projectsKey(org) }),
  });
}

/**
 * useCreateEnvironment writes one environment into a project.
 *
 * It invalidates the whole environment topology, exactly like rename, delete,
 * reorder and clone: `['environments', org, project]` is the key this page's
 * `useEnvironments` and the matrix's own read share, and the rest of the
 * topology prefixes are just as stale after a create as after any other write.
 * Returning the promise keeps the mutation in flight until the refetch lands,
 * so the panel's shared busy gate still holds and a creation is never
 * announced beside a list that does not hold it.
 */
/**
 * The shared key every environment-topology mutation (create, rename, delete,
 * reorder, clone) carries, so `useIsMutating` can gate the whole Environments
 * panel on any one of them being in flight. Reorder replaces the complete
 * ordered set, so two topology writes racing on the same stale snapshot would
 * let the later response silently undo part of the earlier one; serialising
 * them behind this key is what prevents that.
 */
export function environmentTopologyMutationKey(org: string, project: string) {
  return ['environment-topology', org, project] as const;
}

/**
 * `confirm_widening` for an environment create, rename or clone that gives
 * principals access through rules selecting environments by name (#1447),
 * omitted when nothing is confirmed.
 */
const confirming = (principals: readonly string[] | undefined) =>
  principals === undefined || principals.length === 0 ? {} : { confirm_widening: [...principals] };

export function useCreateEnvironment(org: string, project: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationKey: environmentTopologyMutationKey(org, project),
    mutationFn: (input: { name: string; confirmWidening?: readonly string[] }) =>
      parsed(createEnvironmentOp, { path: { org, project }, body: { name: input.name, ...confirming(input.confirmWidening) } }),
    onSuccess: () => invalidateEnvironmentTopology(queries, org, project),
  });
}

function invalidateEnvironmentTopology(
  queries: QueryClient,
  org: string,
  project: string,
) {
  const queryKeys = [
    environmentsKey({ org, project }),
    environmentSettingsPrefix(org, project),
    ...environmentTopologyQueryPrefixes({ org, project }),
  ];
  return Promise.all(
    queryKeys.map((queryKey) => queries.invalidateQueries({ queryKey })),
  );
}

/**
 * A rename the server refused until the caller reauthenticates, whose passkey
 * ceremony over `environment` did not complete. The rename was not resent, so
 * nothing was renamed.
 */
export class RenameReauthFailure extends Error {
  override readonly cause: unknown;

  constructor(
    readonly environment: string,
    cause: unknown,
  ) {
    super(`reauthentication over ${environment} did not complete`, { cause });
    this.name = 'RenameReauthFailure';
    this.cause = cause;
  }
}

/**
 * Send a rename, running one passkey ceremony per environment the server
 * asks to reauthenticate over. A ceremony that does not complete throws
 * RenameReauthFailure, so its error is never read as the rename's own.
 */
export function renameWithReauth<T>(send: () => Promise<T>): Promise<T> {
  return withWideningReauth(renameEnvironmentOp, send, (environment, error) => new RenameReauthFailure(environment, error));
}

/**
 * Rename one environment and refresh every project view keyed by its
 * topology. A confirmed rename that gives a machine plaintext access through
 * its rules is refused once per such environment until the caller
 * reauthenticates over it (#1447); each takes one passkey ceremony and the
 * same rename is sent again. A second refusal over the same environment is
 * thrown as the server's own 409.
 */
export function useRenameEnvironment(org: string, project: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationKey: environmentTopologyMutationKey(org, project),
    mutationFn: (input: { environment: string; name: string; confirmWidening?: readonly string[] }) =>
      renameWithReauth(() =>
        parsed(renameEnvironmentOp, {
          path: { org, project, environment: input.environment },
          body: { name: input.name, ...confirming(input.confirmWidening) },
        }),
      ),
    onSuccess: () => invalidateEnvironmentTopology(queries, org, project),
  });
}

/**
 * Delete one environment and refresh every cache for the topology it removes.
 * Deleting the last environment an `all` rule excepts widens that rule to the
 * project (#1447), so the server refuses it until the gainers are confirmed. A delete reveals no
 * plaintext that was hidden before, so it needs no reauthentication.
 */
export function useDeleteEnvironment(
  org: string,
  project: string,
  onDeleted?: () => void,
) {
  const queries = useQueryClient();
  return useMutation({
    mutationKey: environmentTopologyMutationKey(org, project),
    mutationFn: ({ environment, confirmWidening = [] }: { environment: string; confirmWidening?: readonly string[] }) =>
      ok(deleteEnvironmentOp, {
        path: { org, project, environment },
        ...(confirmWidening.length === 0 ? {} : { query: { confirm_widening: [...confirmWidening] } }),
      }),
    // Announce only once the list no longer holds the deleted environment:
    // "Environment X deleted." must not be readable beside a row still naming
    // X, and a reader acting on that notice would be acting on a stale list.
    // This is the order the other three topology writes already get for free
    // (their per-call callbacks run after this hook-level promise resolves).
    // The callback is hook-level exactly so it survives the unmount the
    // invalidation causes; a per-call one would not.
    onSuccess: async () => {
      await invalidateEnvironmentTopology(queries, org, project);
      onDeleted?.();
    },
  });
}

/** Replace display order with the complete environment id set in one transaction. */
export function useReorderEnvironments(org: string, project: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationKey: environmentTopologyMutationKey(org, project),
    mutationFn: (input: { environmentIds: readonly string[] }) =>
      parsed(reorderEnvironmentsOp, {
        path: { org, project },
        body: { environment_ids: [...input.environmentIds] },
      }),
    onSuccess: () => invalidateEnvironmentTopology(queries, org, project),
  });
}

/** Clone an environment and expose the server's copied/omitted value accounting. */
export function useCloneEnvironment(org: string, project: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationKey: environmentTopologyMutationKey(org, project),
    mutationFn: (input: { sourceEnvironment: string; name: string; confirmWidening?: readonly string[] }) =>
      parsed(cloneEnvironmentOp, {
        path: { org, project },
        body: { source_environment_id: input.sourceEnvironment, name: input.name, ...confirming(input.confirmWidening) },
      }),
    onSuccess: () => invalidateEnvironmentTopology(queries, org, project),
  });
}

/**
 * createProjectRefusalText names the capability the act needs.
 *
 * A 403 and a 404 are deliberately the same sentence: whether the organisation
 * is unreachable or merely does not exist is a distinction the server refuses
 * to draw, and either way creating a project needs `manage-projects` at the
 * organisation scope.
 */
export function createProjectRefusalText(error: unknown): string {
  return statusText(error, {
    400: (error) => error.detail ?? 'The project name is invalid.',
    401: commonRefusalText.sessionEnded,
    403: 'You are not permitted to create a project here: that needs manage-projects at the organisation scope.',
    404: 'You are not permitted to create a project here: that needs manage-projects at the organisation scope.',
    409: (error) => error.detail ?? 'This project name is already in use.',
    429: commonRefusalText.attempts,
  }, 'The server failed; whether the project was created is unknown: reload to check.');
}

/**
 * Every environment lifecycle refusal (create, rename, delete, reorder, clone)
 * needs `definitions-edit` on the project and keeps the same uniform 403/404,
 * so the status mapping lives once here. Each caller supplies only the four
 * sentences the shared status codes cannot know: the capability act it names,
 * and the invalid/conflict/uncertain fallbacks for when the server sends no
 * caller-safe detail of its own.
 */
function environmentLifecyclePermission(action: string): string {
  return `You are not permitted to ${action}: that needs definitions-edit on the project.`;
}

type EnvironmentLifecycleRefusal = {
  readonly action: string;
  readonly invalid: string;
  readonly conflict: string;
  readonly uncertain: string;
  /**
   * A create or clone whose new environment a machine's rules make
   * plaintext-reachable (#1447): the reauthentication it needs is over an
   * environment that does not exist yet, so no ceremony can satisfy it.
   */
  readonly reauth?: { readonly operation: object; readonly text: string };
};

// The opening every machine reauthentication refusal shares. A create or
// clone names the environment it would mint instead of an id to retry over,
// and the 409's code is the generic conflict, so this is the stable marker.
const REAUTH_REFUSAL = 'reauthenticate over the environments this operation makes reachable';

const NEW_ENVIRONMENT_REAUTH =
  'A machine gains access to secrets in the new environment through its access rules, which needs you to confirm it is you over that environment, and it does not exist yet. Create it under a name that no access rule lists in its only list, then rename it to this one.';

function environmentLifecycleRefusalText(
  error: unknown,
  refusal: EnvironmentLifecycleRefusal,
): string {
  return statusText(
    error,
    {
      400: (error) => error.detail ?? refusal.invalid,
      401: commonRefusalText.sessionEnded,
      403: environmentLifecyclePermission(refusal.action),
      404: environmentLifecyclePermission(refusal.action),
      409: (error) =>
        refusal.reauth !== undefined && error.operation === refusal.reauth.operation && (error.detail ?? '').startsWith(REAUTH_REFUSAL)
          ? refusal.reauth.text
          : (error.detail ?? refusal.conflict),
      429: commonRefusalText.attempts,
    },
    refusal.uncertain,
  );
}

/**
 * createEnvironmentRefusalText is the project counterpart of the create-project
 * mapper: the same uniform 403/404, naming `definitions-edit` on the project.
 */
export function createEnvironmentRefusalText(error: unknown): string {
  return environmentLifecycleRefusalText(error, {
    action: 'create an environment here',
    invalid: 'The environment name is invalid.',
    conflict: 'This environment name is already in use.',
    reauth: { operation: createEnvironmentOp, text: NEW_ENVIRONMENT_REAUTH },
    uncertain:
      'The server failed; whether the environment was created is unknown: reload to check.',
  });
}

/**
 * Refusal text for environment rename, including uncertain network outcomes.
 * A reauthentication that did not complete is certain: the server refused the
 * rename before the ceremony, and it was not resent.
 */
export function renameEnvironmentRefusalText(error: unknown): string {
  if (error instanceof RenameReauthFailure) {
    return error.cause instanceof Error && error.cause.name === 'NotAllowedError'
      ? 'The passkey prompt was dismissed or timed out. The environment was not renamed.'
      : 'The passkey reauthentication could not be completed. The environment was not renamed.';
  }
  return environmentLifecycleRefusalText(error, {
    action: 'rename this environment',
    invalid: 'The environment name is invalid.',
    conflict: 'This environment name is already in use.',
    uncertain:
      'The server failed; whether the environment was renamed is unknown: reload to check.',
  });
}

/** Refusal text for environment deletion, including uncertain network outcomes. */
export function deleteEnvironmentRefusalText(error: unknown): string {
  return environmentLifecycleRefusalText(error, {
    action: 'delete this environment',
    invalid: 'The environment cannot be deleted from this request.',
    conflict: 'The current environment state refused deletion. Reload before retrying.',
    uncertain:
      'The server failed; whether the environment was deleted is unknown: reload to check.',
  });
}

/** Refusal text for whole-set reorder, including uncertain network outcomes. */
export function reorderEnvironmentsRefusalText(error: unknown): string {
  return environmentLifecycleRefusalText(error, {
    action: 'reorder these environments',
    invalid: 'The complete environment order is invalid. Reload before retrying.',
    conflict: 'The current environment state refused reordering. Reload before retrying.',
    uncertain: 'The server failed; whether the order changed is unknown: reload to check.',
  });
}

/** Refusal text for clone-at-creation, including uncertain network outcomes. */
export function cloneEnvironmentRefusalText(error: unknown): string {
  return environmentLifecycleRefusalText(error, {
    action: 'clone this environment',
    invalid: 'The cloned environment name or source is invalid.',
    conflict: 'The clone conflicts with the current environment state.',
    reauth: { operation: cloneEnvironmentOp, text: NEW_ENVIRONMENT_REAUTH },
    uncertain:
      'The server failed; whether the environment was cloned is unknown: reload to check.',
  });
}

/**
 * Remotely operable cryptographic maintenance (#503).
 *
 * Every rotation and re-encryption job below is a grant-evaluated network
 * operation carrying the `human-session` artifact: it runs from the CLI *or*
 * the WebUI, guarded by capability plus session second-factor assurance, never
 * bound to a purpose-specific passkey ceremony. No key material crosses the
 * wire on any of them.
 *
 * The genuinely host-only set, `init`, `migrate`, restore reconciliation,
 * break-glass, host-file custody, and startup-only key material, has no
 * network surface at all, by the system-proof ADR. The "Keys & crypto" card
 * names that set as absent rather than drawing controls that could not exist.
 */
export function useRotateTokenKey() {
  return useMutation({ mutationFn: () => parsed(rotateTokenKeyOp, {}) });
}

export function useRotateScanningKey() {
  return useMutation({ mutationFn: () => parsed(rotateScanningKeyOp, {}) });
}

export function useRotateMasterKey() {
  return useMutation({ mutationFn: () => parsed(rotateMasterKeyOp, {}) });
}

/** Run one phase of the crash-safe three-phase root-key rotation. */
export function useRotateRootKey() {
  return useMutation({
    mutationFn: (phase: 'prepare' | 'verify' | 'finalize') =>
      parsed(rotateRootKeyOp, { body: { phase } }),
  });
}

/** Append a new DEK version for one project or the instance scope. */
export function useRotateDek() {
  return useMutation({
    mutationFn: (input: { scope: 'instance' } | { scope: 'project'; org: string; project: string }) =>
      parsed(rotateDekOp, {
        body: input.scope === 'project'
          ? { scope: 'project', org: input.org, project: input.project }
          : { scope: 'instance' },
      }),
  });
}

/** Walk the instance credential ciphertext onto the active DEK version. Resumable, re-run until it moves no rows. */
export function useReencryptInstance() {
  return useMutation({ mutationFn: () => parsed(reencryptInstanceOp, {}) });
}

/** Walk a project's ciphertext onto the active DEK version. Resumable, re-run until it moves no rows. */
export function useReencryptProject(org: string, project: string) {
  return useMutation({
    mutationFn: () => parsed(reencryptProjectOp, { path: { org, project } }),
  });
}

// --- environment policy -----------------------------------------------------

export function useSetEnvironmentSettings(org: string, project: string) {
  const auth = useAuth();
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (input: {
      environment: string;
      protectedFlag: boolean;
      expectedProtected: boolean;
      reauthWindowSeconds: number | null;
    }) =>
      parsed(setEnvironmentSettingsOp, {
          path: { org, project, environment: input.environment },
          body: {
            protected: input.protectedFlag,
            expected_protected: input.expectedProtected,
            reauth_window_seconds: input.reauthWindowSeconds,
          },
        }),
    onSettled: async () => {
      await Promise.all([
        auth.refreshSession(),
        queries.invalidateQueries({ queryKey: environmentSettingsPrefix(org, project) }),
      ]);
    },
  });
}

// --- retention --------------------------------------------------------------

export function useSetOrgRetention(org: string) {
  const auth = useAuth();
  return useMutation({
    mutationFn: (policy: RetentionPolicy) =>
      parsed(setOrgRetentionOp, { path: { org }, body: policy }),
    onSettled: () => auth.refreshSession(),
  });
}

export function useSetProjectRetention(org: string, project: string) {
  const auth = useAuth();
  return useMutation({
    mutationFn: (input: {
      inherited: boolean;
      maxAgeSeconds: number | null;
      lastRevisions: number | null;
    }) =>
      parsed(setProjectRetentionOp, {
          path: { org, project },
          body: {
            inherited: input.inherited,
            max_age_seconds: input.maxAgeSeconds,
            last_revisions: input.lastRevisions,
          },
        }),
    onSettled: () => auth.refreshSession(),
  });
}

export const DAY_SECONDS = 86_400;

/** Format persisted seconds without rounding away policy. */
export function formatRetentionAge(seconds: number): string {
  if (seconds % DAY_SECONDS === 0) {
    const days = seconds / DAY_SECONDS;
    return `${days} ${days === 1 ? 'day' : 'days'}`;
  }
  if (seconds % 60 === 0) {
    const minutes = seconds / 60;
    return `${minutes} ${minutes === 1 ? 'minute' : 'minutes'}`;
  }
  return `${seconds} ${seconds === 1 ? 'second' : 'seconds'}`;
}

export type RetentionDayState =
  | { readonly kind: 'days'; readonly days: string }
  | { readonly kind: 'exact'; readonly seconds: number }
  | { readonly kind: 'absent' };

/** retentionSentence is the effective policy in one readable line. */
export function retentionSentence(policy: RetentionPolicy): string {
  if (policy.mode === 'unlimited') {
    return 'Unlimited: payloads are never collected.';
  }
  const age = policy.max_age_seconds ?? null;
  const count = policy.last_revisions ?? null;
  if (age === null || count === null) {
    return 'Bounded, but this instance reported no bounds: that is a server fault, not a policy.';
  }
  return `Keep a payload while it is younger than ${formatRetentionAge(age)} OR among the last ${count} revisions of its environment.`;
}

export type SettingsOperation =
  | 'list-instance-orgs'
  | 'create-org'
  | 'get-credential-policy'
  | 'set-credential-policy'
  | 'get-retention-health'
  | 'rename-org'
  | 'delete-org'
  | 'rename-project'
  | 'delete-project'
  | 'set-org-identity'
  | 'set-project-identity'
  | 'set-org-identity-image'
  | 'set-project-identity-image'
  | 'set-org-retention'
  | 'set-project-retention'
  | 'set-environment-settings'
  | 'set-definitions-settings'
  | 'rotate-token-key'
  | 'rotate-scanning-key'
  | 'rotate-master-key'
  | 'rotate-root-key'
  | 'rotate-dek'
  | 'reencrypt-instance'
  | 'reencrypt-project';

class SettingsOperationFailure extends Error {
  readonly operation: SettingsOperation;
  readonly reason: unknown;

  constructor(operation: SettingsOperation, reason: unknown) {
    super(`settings operation ${operation} failed`);
    this.name = 'SettingsOperationFailure';
    this.operation = operation;
    this.reason = reason;
  }
}

/** Bind an asynchronous refusal to the operation that produced it. */
export function settingsOperationFailure(
  operation: SettingsOperation,
  error: unknown,
): Error {
  return new SettingsOperationFailure(operation, error);
}

/**
 * Failure text for the remotely operable cryptographic-maintenance jobs (#503).
 *
 * These are MFA-mandatory instance and tenant operations, so a 403 carries the
 * same reading every other instance-admin surface gives it: the session is
 * short of second-factor assurance, not permanently forbidden. It points at the
 * step-up banner, which the shell keeps visible above the content whenever the
 * session is password-only, rather than claiming an authorization failure that
 * signing in again could not fix. Every other status defers to
 * settingsFailureText.
 */
export function cryptoFailureText(error: unknown, operation: SettingsOperation): string {
  const failure = error instanceof SettingsOperationFailure ? error.reason : error;
  if (failure instanceof ApiError && failure.status === 403) {
    return 'This operation needs a second factor. This session does not have sufficient second-factor assurance; present your authenticator code or passkey in the banner above.';
  }
  return settingsFailureText(error, operation);
}

/** Map each refusal using the operation that declared the status. */
export function settingsFailureText(
  error: unknown,
  operation?: SettingsOperation,
): string {
  const failure = error instanceof SettingsOperationFailure ? error.reason : error;
  const failedOperation =
    error instanceof SettingsOperationFailure ? error.operation : operation;
  if (failure instanceof ApiError) {
    switch (failure.status) {
      case 400:
        return failure.detail ?? invalidSettingsText(failedOperation);
      case 401:
        return commonRefusalText.sessionEnded;
      case 403:
        return `You are not permitted to ${settingsAction(failedOperation)}.`;
      case 404:
        return unavailableSettingsText(failedOperation);
      case 409:
        return failure.detail ?? conflictingSettingsText(failedOperation);
      case 429:
        return commonRefusalText.attempts;
      default:
        return 'The server failed; whether the change applied is unknown: reload to check.';
    }
  }
  return 'The server failed; whether the change applied is unknown: reload to check.';
}

function settingsAction(operation: SettingsOperation | undefined): string {
  switch (operation) {
    case 'list-instance-orgs':
      return 'list every organisation on this instance';
    case 'create-org':
      return 'create an organisation';
    case 'get-credential-policy':
      return 'read the machine-credential policy';
    case 'set-credential-policy':
      return 'change the machine-credential policy';
    case 'get-retention-health':
      return 'read retention health';
    case 'rename-org':
      return 'rename this organisation';
    case 'delete-org':
      return 'delete this organisation';
    case 'rename-project':
      return 'rename this project';
    case 'delete-project':
      return 'delete this project';
    case 'set-org-identity':
    case 'set-org-identity-image':
      return 'change this organisation identity';
    case 'set-project-identity':
    case 'set-project-identity-image':
      return 'change this project identity';
    case 'set-org-retention':
      return 'change this organisation retention policy';
    case 'set-project-retention':
      return 'change this project retention policy';
    case 'set-environment-settings':
      return 'change this environment policy';
    case 'set-definitions-settings':
      return 'change this project definitions source';
    case 'rotate-token-key':
      return 'rotate the change-token key';
    case 'rotate-scanning-key':
      return 'rotate the secret-scanning key';
    case 'rotate-master-key':
      return 'rotate the master key';
    case 'rotate-root-key':
      return 'rotate the root key';
    case 'rotate-dek':
      return 'rotate the data-encryption key';
    case 'reencrypt-instance':
      return 're-encrypt the instance ciphertext';
    case 'reencrypt-project':
      return 're-encrypt this project';
    default:
      return 'perform this settings operation';
  }
}

function invalidSettingsText(operation: SettingsOperation | undefined): string {
  switch (operation) {
    case 'create-org':
      return 'The organisation name is invalid.';
    case 'rename-org':
      return 'The organisation name is invalid.';
    case 'rename-project':
      return 'The project name is invalid.';
    case 'set-org-identity':
    case 'set-project-identity':
      return 'The content must be at most two characters, with no control characters or surrounding spaces.';
    case 'set-org-identity-image':
    case 'set-project-identity-image':
      return 'The server refused this image. Use a PNG, JPEG or WebP of at most 256 KiB and 1024 by 1024 pixels.';
    case 'set-org-retention':
      return 'The organisation retention policy is invalid; both bounded values must be positive.';
    case 'set-project-retention':
      return 'The project retention policy is invalid.';
    case 'set-environment-settings':
      return 'The environment policy is invalid.';
    case 'set-definitions-settings':
      return 'The definitions source is invalid.';
    case 'set-credential-policy':
      return 'The machine-credential policy is invalid.';
    case 'rotate-dek':
      return 'The DEK rotation request is invalid; a project scope needs its organisation and project.';
    case 'rotate-root-key':
      return 'The root-key rotation phase is invalid; run prepare, then verify, then finalize.';
    default:
      return 'The server refused this request as invalid.';
  }
}

function unavailableSettingsText(operation: SettingsOperation | undefined): string {
  switch (operation) {
    case 'rename-org':
      return 'This organisation is unavailable or does not exist. Renaming requires organisation membership administration.';
    case 'delete-org':
      return 'This organisation is unavailable or does not exist. Deleting requires instance administration.';
    case 'set-org-identity':
    case 'set-org-identity-image':
      return 'This organisation is unavailable or does not exist. Changing its identity requires organisation membership administration.';
    case 'set-project-identity':
    case 'set-project-identity-image':
      return 'This project is unavailable or does not exist. Changing its identity requires project administration.';
    case 'rename-project':
    case 'delete-project':
      return 'This project is unavailable or does not exist.';
    case 'set-org-retention':
      return 'This organisation retention policy is unavailable or does not exist.';
    case 'set-project-retention':
      return 'This project retention policy is unavailable or does not exist.';
    case 'set-environment-settings':
      return 'This environment policy is unavailable or does not exist.';
    case 'set-definitions-settings':
      return 'This project definitions policy is unavailable or does not exist.';
    case 'list-instance-orgs':
      return 'The instance organisation listing is unavailable.';
    case 'get-credential-policy':
    case 'set-credential-policy':
      return 'The machine-credential policy is unavailable.';
    case 'get-retention-health':
      return 'Retention health is unavailable.';
    case 'rotate-token-key':
      return 'The change-token key rotation is unavailable.';
    case 'rotate-scanning-key':
      return 'The secret-scanning key rotation is unavailable.';
    case 'rotate-master-key':
      return 'The master-key rotation is unavailable.';
    case 'rotate-root-key':
      return 'The root-key rotation is unavailable.';
    case 'rotate-dek':
      return 'The DEK rotation is unavailable, or its project does not exist.';
    case 'reencrypt-instance':
      return 'Instance re-encryption is unavailable.';
    case 'reencrypt-project':
      return 'This project re-encryption is unavailable, or the project does not exist.';
    default:
      return 'This settings resource is unavailable or does not exist.';
  }
}

function conflictingSettingsText(operation: SettingsOperation | undefined): string {
  switch (operation) {
    case 'create-org':
      return 'This organisation name is already in use.';
    case 'rename-org':
      return 'This organisation name is already in use.';
    case 'rename-project':
      return 'This project name is already in use.';
    case 'delete-org':
      return 'Deletion never cascades: this organisation still holds projects or grants.';
    case 'delete-project':
      return 'Deletion never cascades: this project still holds environments or folders.';
    case 'set-environment-settings':
      return 'The current environment state refused this policy change. Reload before retrying.';
    case 'rotate-master-key':
      return 'The root key is still dual-wrapped. Finalize the root-key rotation before rotating the master key.';
    case 'rotate-root-key':
      return 'The root-key rotation cannot run this phase from the current state. Reload before retrying.';
    default:
      return 'The current resource state refused this settings change. Reload before retrying.';
  }
}
