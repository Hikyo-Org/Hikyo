import {
  createContext,
  Fragment,
  lazy,
  Suspense,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import {
  generatePath,
  Link,
  matchPath,
  NavLink,
  Outlet,
  useLocation,
  useNavigate,
} from 'react-router';

import { useLogout, useOrgs, type WhoAmI } from '../api/session.ts';
import { useSystemScope } from '../api/selfConfig.ts';
import { useProjects } from '../api/settings.ts';
import { retentionBanner, storageBanner, useRetentionHealth } from '../api/retention.ts';
import {
  useRemoteUpdateStatuses,
  useServerVersion,
  useUpdateStatus,
  type UpdateStatus,
} from '../api/updates.ts';
import { withRemote } from '../api/transport.tsx';
import { useWorkspaces } from '../api/workspace.ts';
import { effectiveTheme, prefersDark, useThemeChoice, type Theme } from '../app/theme.ts';
import { useResetOnChange } from '../app/useResetOnChange.ts';
import { needsOrg, SURFACES, surfaceById, type Surface } from '../app/navigation.ts';
import { notifyUpdate } from '../app/notifications.tsx';
import { Alert } from '../ui/Alert.tsx';
import { Button } from '../ui/Button.tsx';
import { Glyph } from '../ui/Glyph.tsx';
import { Sep } from '../ui/Sep.tsx';
import {
  CHROME_IDENTITY_EVENT,
  chromeIdentityMark,
  chromeIdentityStyle,
  chromeIdentityFromApi,
  chromeMonogram,
  chromeRailIdentityStyle,
  orgIdentityImageUrl,
  projectIdentityImageUrl,
  readChromeIdentity,
  type ApiChromeIdentity,
  type ChromeIdentity,
} from './chrome-identity.ts';
import { isLinkActive, sidebarModel, type SidebarBlock, type SidebarLink } from './sidebar-model.ts';
import { isDemo } from '../demo/config.ts';
import { demoSurfaceAvailable } from '../demo/surfaces.ts';

import { StepUpBanner } from './StepUpBanner.tsx';
import { ProjectQueryFeedback } from './ProjectQueryFeedback.tsx';
import { ChromeDiagnostic, OpsDiagnosticBanners } from './OpsDiagnosticBanners.tsx';

const DemoToolbar = import.meta.env.MODE === 'demo'
  ? lazy(() => import('../demo/DemoToolbar.tsx').then((module) => ({ default: module.DemoToolbar })))
  : null;

type ProjectSidebarGroup = {
  readonly id: string;
  readonly name: string;
  readonly keyCount: number;
  readonly problemCount: number;
  readonly hidden: boolean;
};

export type ProjectSidebarState = {
  readonly groups: readonly ProjectSidebarGroup[];
  readonly problemCount: number;
  readonly problemsActive: boolean;
  readonly onSelectGroup: (groupId: string) => void;
  readonly onToggleProblems: () => void;
};

const ProjectSidebarPublisher = createContext<
  ((state: ProjectSidebarState | null) => void) | null
>(null);

/** Lets a project surface fill the shell-owned project navigation without duplicating chrome. */
export function useProjectSidebar(state: ProjectSidebarState): void {
  const publish = useContext(ProjectSidebarPublisher);
  useEffect(() => {
    publish?.(state);
    return () => publish?.(null);
  }, [publish, state]);
}

/**
 * The project last opened in each organisation, for this browser tab: the
 * sidebar keeps it on organisation pages. sessionStorage so a reload keeps it;
 * any storage failure only means the project list shows instead.
 */
const LAST_PROJECTS_KEY = 'hikyo.lastProject';

function readLastProjects(): Record<string, string> {
  try {
    const parsed: unknown = JSON.parse(sessionStorage.getItem(LAST_PROJECTS_KEY) ?? '{}');
    return typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed)
      ? Object.fromEntries(Object.entries(parsed).filter((entry): entry is [string, string] => typeof entry[1] === 'string'))
      : {};
  } catch {
    return {};
  }
}

function writeLastProjects(last: Record<string, string>): void {
  try {
    sessionStorage.setItem(LAST_PROJECTS_KEY, JSON.stringify(last));
  } catch {
    // Storage refused: the choice lives for this page only.
  }
}

// The organisation last used in this browser, so signing in returns to it. An
// id only, honoured only while the signed-in account still lists it. A leading
// `?` marks an id stored unchecked against the instance's system organisation:
// it is honoured only once that organisation has been read.
const LAST_ORG_KEY = 'hikyo.lastOrg';

function readLastOrg(): string {
  try {
    return localStorage.getItem(LAST_ORG_KEY) ?? '';
  } catch {
    return '';
  }
}

function writeLastOrg(org: string): void {
  try {
    if (org !== '') localStorage.setItem(LAST_ORG_KEY, org);
  } catch {
    // Storage refused: the choice lives for this page only.
  }
}

/** Human-readable GiB for the storage high-water banner. */
function formatGiB(bytes: number): string {
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GiB`;
}

/** The API's id form (api/openapi.yaml ID). */
const idForm = /^[a-z]{2,8}_[0-9a-fA-F-]{36}$/;

/**
 * The item an address names. An id wins over a name, and a reference in the form
 * of an id never matches a name: stored names may copy another item's id.
 */
export function addressed<Item extends { id: string; name: string }>(
  items: readonly Item[],
  reference: string,
): Item | undefined {
  const byId = items.find((item) => item.id === reference);
  if (byId !== undefined || idForm.test(reference)) return byId;
  return items.find((item) => item.name === reference);
}

/**
 * Persists a route-confirmed id into rail state. The guard is load-bearing: an
 * unscoped route (`routedId === undefined`) must keep the last persisted choice
 * rather than clear it, so an unscoped destination stays on the same tenant.
 *
 * Unlike `useResetOnChange`, the baseline seeds empty rather than the current
 * signature, so a scoped route latches its org on the first render too: mounting
 * a deep link with the org listing already warm in cache must still record the
 * choice, or a later unscoped destination would fall back to the first tenant.
 */
export function useRoutedChoice(
  routedId: string | undefined,
  setChosen: (id: string) => void,
): void {
  const [previous, setPrevious] = useState('');
  const signature = routedId ?? '';
  if (previous !== signature) {
    setPrevious(signature);
    if (routedId !== undefined) {
      setChosen(routedId);
    }
  }
}

/**
 * The application chrome skeleton (prototype/app-chrome iteration 15, sidebar
 * treatment e from iteration 18).
 *
 * Skeleton means: the structure and the navigation are real, the content
 * wells are placeholders. The deep surfaces, environment matrix, reveal and
 * editing, version history, machine access, are their own tickets and arrive
 * as routes into the well, not as changes to this file.
 *
 * Three things here are load-bearing rather than decorative and must survive
 * later edits: the org rail owns organisation switching (iteration 4), the
 * account entry sits at the rail's foot, and the whole thing collapses to a
 * single column with a nav disclosure at 700px.
 */
export function Shell({ session }: { session: WhoAmI }) {
  const orgs = useOrgs(true);
  // whoami tells us whether this caller holds instance-config authority, so the
  // operator-only chrome polls never fire for an ordinary member (each would
  // only be refused with a 403). The reads still swallow a 403 as belt-and-
  // suspenders; this just stops us provoking it.
  const isInstanceOperator = session.capabilities.instance_operator;
  const canReadInstanceAudit = session.capabilities.instance_audit_read === true;
  const canReadInstanceDirectory = session.capabilities.instance_directory === true;
  const retentionHealth = useRetentionHealth(isInstanceOperator);
  const updateStatus = useUpdateStatus(isInstanceOperator);
  const serverVersion = useServerVersion();
  const workspaces = useWorkspaces();
  const remoteUpdateStatuses = useRemoteUpdateStatuses(workspaces);
  const location = useLocation();
  const navigate = useNavigate();
  const [navOpen, setNavOpen] = useState(false);
  const [chosenOrgId, setChosenOrgId] = useState('');
  const [restoredOrgId] = useState(readLastOrg);
  const [chosenProjectId, setChosenProjectId] = useState('');
  const [projectSidebar, setProjectSidebar] = useState<ProjectSidebarState | null>(null);
  const [, setIdentityRevision] = useState(0);
  const navToggleRef = useRef<HTMLButtonElement>(null);
  const sidebarRef = useRef<HTMLElement>(null);

  // A navigation on a phone must close the sheet it was chosen from.
  useResetOnChange(location.pathname, () => setNavOpen(false));
  useEffect(() => {
    const refreshIdentity = () => setIdentityRevision((revision) => revision + 1);
    window.addEventListener(CHROME_IDENTITY_EVENT, refreshIdentity);
    return () => window.removeEventListener(CHROME_IDENTITY_EVENT, refreshIdentity);
  }, []);

  const items = orgs.data === undefined ? [] : orgs.data.items;
  const here = matchedSurface(location.pathname);
  const routeOrgId = here?.params.org === undefined ? '' : here.params.org;
  const search = new URLSearchParams(location.search);
  const pathProjectId = here?.params.project === undefined ? '' : here.params.project;
  const membersProjectId = here?.surface.id === 'members' ? search.get('project') ?? '' : '';
  const routeProjectId = pathProjectId === '' ? membersProjectId : pathProjectId;
  const remote = search.get('remote') ?? '';
  // The system scope is this instance's; a remote workspace's config read
  // would be an audited denial on the remote, and its project links are
  // disabled here anyway.
  const { scope: systemScope, pending: systemScopePending, known: systemScopeKnown } = useSystemScope(isInstanceOperator && remote === '');

  // A member is never listed the system organisation, so only an operator has to check.
  const unchecked = isInstanceOperator && !systemScopeKnown;
  // An operator's choice is stored once the system organisation has been read. A remote page
  // never reads it, so the choice is marked unchecked there.
  const rememberable = chosenOrgId !== '' && chosenOrgId !== systemScope?.org &&
    (!isInstanceOperator || systemScopeKnown || remote !== '');
  useEffect(() => {
    // An id already stored checked stays checked.
    if (rememberable && !(unchecked && readLastOrg() === chosenOrgId)) {
      writeLastOrg(unchecked ? `?${chosenOrgId}` : chosenOrgId);
    }
  }, [rememberable, unchecked, chosenOrgId]);

  /**
   * The active organisation is the ROUTE's when the route names one, and the
   * rail's choice otherwise.
   *
   * The route wins for a reason worth keeping: an org-scoped surface is
   * addressed by its path, so a deep link, a reload and a shared URL all land
   * on the same organisation, and a breadcrumb that named the rail's last
   * choice while the page below administered a different organisation would be
   * a lie in the one place a human checks for it.
   */
  const chosenOrg = items.find((org) => org.id === chosenOrgId);
  // With nothing chosen, prefer the person's own organisation over the
  // instance's system one; wait to learn which is which before landing.
  const defaultOrg = systemScopePending && items.length > 1
    ? undefined
    : items.find((org) => org.id !== systemScope?.org &&
        (org.id === restoredOrgId || (!unchecked && `?${org.id}` === restoredOrgId))) ??
      items.find((org) => org.id !== systemScope?.org) ??
      items[0];
  const fallbackOrg = chosenOrg ?? defaultOrg;
  const routedOrg = addressed(items, routeOrgId);
  // A deep link is a selection too. Persist it only after the organisation
  // listing confirms the id, then unscoped destinations keep the same tenant.
  const routedOrgId = routedOrg?.id;
  useRoutedChoice(routedOrgId, setChosenOrgId);
  const activeOrgId =
    routeOrgId !== '' ? routedOrg?.id ?? routeOrgId : fallbackOrg === undefined ? '' : fallbackOrg.id;
  const activeOrgName = items.find((org) => org.id === activeOrgId)?.name ?? activeOrgId;
  // Shell sits outside WorkspaceScope, so a remote project name is not fetched
  // from this instance. Its route id remains the honest label until the remote
  // workspace can publish chrome identity through the same explicit seam.
  const projects = useProjects(remote === '' ? activeOrgId : '');
  const projectItems = projects.isSuccess && projects.data !== null ? projects.data.items : [];
  const chosenProject = projectItems.find((project) => project.id === chosenProjectId);
  const fallbackProject = chosenProject === undefined ? projectItems[0] : chosenProject;
  const routedProject = addressed(projectItems, routeProjectId);
  const routedProjectId = routedProject?.id;
  useRoutedChoice(routedProjectId, setChosenProjectId);
  const [lastProjects, setLastProjects] = useState(readLastProjects);
  // A routed project is remembered for its organisation, the same render-time
  // choice the rail makes (idempotent, so a repeated render writes nothing new).
  useRoutedChoice(
    routedProjectId === undefined || activeOrgId === '' ? undefined : routedProjectId,
    (project) => {
      if (lastProjects[activeOrgId] === project) return;
      setLastProjects({ ...lastProjects, [activeOrgId]: project });
    },
  );
  useEffect(() => writeLastProjects(lastProjects), [lastProjects]);
  // The project block on an organisation page: the project last opened in
  // this organisation, while it still exists; none opened yet means the
  // project list takes its place.
  const onOrgPage = here?.surface.section === 'organisation' && routeProjectId === '';
  const rememberedProject = onOrgPage
    ? projectItems.find((project) => project.id === lastProjects[activeOrgId])
    : undefined;
  const activeProjectId =
    routeProjectId !== ''
      ? routedProject?.id ?? routeProjectId
      : fallbackProject === undefined
        ? ''
        : fallbackProject.id;
  const activeProjectName =
    projectItems.find((project) => project.id === activeProjectId)?.name ?? activeProjectId;
  const accountName = principalName(session);
  const isPrototype = import.meta.env.MODE === 'prototype';
  // Outside prototype mode identity comes from the API. The rail's orgs are always
  // this server's; a remote workspace's projects are not, so they keep mark plus hue.
  const orgIdentityOf = (org: { id: string; identity?: ApiChromeIdentity }): ChromeIdentity =>
    isPrototype
      ? readChromeIdentity('org', org.id, true)
      : chromeIdentityFromApi(org.identity, (version) => orgIdentityImageUrl(org.id, version));
  const projectIdentityOf = (project: { id: string; identity?: ApiChromeIdentity }): ChromeIdentity =>
    isPrototype
      ? readChromeIdentity('project', project.id, true)
      : chromeIdentityFromApi(
          project.identity,
          remote === '' ? (version) => projectIdentityImageUrl(activeOrgId, project.id, version) : null,
        );
  const visibleRetentionHealth = retentionHealth.data?.health;
  const pruneWarning = retentionBanner(visibleRetentionHealth, retentionHealth.isError);
  const storageWarning = storageBanner(visibleRetentionHealth);
  const availableUpdate = updateStatus.data?.available === true ? updateStatus.data : null;
  const availableRemoteUpdates = remoteUpdateStatuses.flatMap(({ origin, status }) =>
    status?.available === true ? [{ origin, status }] : [],
  );
  const remoteUpdateFailures = remoteUpdateStatuses.filter(({ error }) => error !== null);
  const badgeVersions = [
    ...(availableUpdate?.latest_version === undefined ? [] : [availableUpdate.latest_version]),
    ...availableRemoteUpdates.flatMap(({ origin, status }) =>
      status.latest_version === undefined ? [] : [`${origin}: ${status.latest_version}`],
    ),
  ];

  /**
   * chooseOrg is what a rail circle does. Setting the state is only half of
   * it: while the current surface is addressed BY organisation, switching has
   * to move the address too, or the rail would mark one organisation while the
   * page kept administering another. A deeper org-scoped route (a project's
   * settings, the matrix) carries parameters the new organisation has no
   * values for, so switching lands on its project list, the surface a human
   * arriving in an organisation actually wants.
   */
  const chooseOrg = (org: string) => {
    setChosenOrgId(org);
    if (here === undefined || !needsOrg(here.surface)) {
      return;
    }
    const extra = Object.keys(here.params).filter((key) => key !== 'org' && key !== '*');
    void navigate(
      extra.length === 0
        ? generatePath(here.surface.path, { ...here.params, org })
        : surfaceById('projects').path,
    );
  };

  const chooseProject = (project: string) => {
    setChosenProjectId(project);
    void navigate(
      generatePath(surfaceById('matrix').path, { org: activeOrgId, project }),
    );
  };

  const dismissNavigation = useCallback(() => {
    setNavOpen(false);
    window.requestAnimationFrame(() => navToggleRef.current?.focus());
  }, []);

  useEffect(() => {
    if (!navOpen) {
      return;
    }
    const drawer = sidebarRef.current;
    const destination =
      drawer?.querySelector<HTMLElement>('[aria-current="page"]') ??
      drawer?.querySelector<HTMLElement>('a[href], button:not(:disabled)');
    destination?.focus();
    const handleDrawerKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        dismissNavigation();
        return;
      }
      if (event.key !== 'Tab' || drawer === null) {
        return;
      }
      const controls = Array.from(
        drawer.querySelectorAll<HTMLElement>('a[href], button:not(:disabled)'),
      ).filter((control) => control.getClientRects().length > 0);
      const first = controls[0];
      const last = controls.at(-1);
      if (event.shiftKey && document.activeElement === first && last !== undefined) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && document.activeElement === last && first !== undefined) {
        event.preventDefault();
        first.focus();
      }
    };
    document.addEventListener('keydown', handleDrawerKey);
    return () => document.removeEventListener('keydown', handleDrawerKey);
  }, [dismissNavigation, navOpen]);

  useEffect(() => {
    if (!navOpen) {
      return;
    }
    const mobile = window.matchMedia('(max-width: 700px)');
    const releaseDrawerOnDesktop = () => {
      if (mobile.matches) {
        return;
      }
      setNavOpen(false);
      window.requestAnimationFrame(() => {
        document.querySelector<HTMLButtonElement>('.chrome__account button')?.focus();
      });
    };
    releaseDrawerOnDesktop();
    mobile.addEventListener('change', releaseDrawerOnDesktop);
    return () => mobile.removeEventListener('change', releaseDrawerOnDesktop);
  }, [navOpen]);

  const crumbs = useMemo(
    () =>
      breadcrumbs({
        surface: here?.surface,
        activeOrgId,
        activeOrgName,
        routeProjectId,
        activeProjectName,
        remote,
      }),
    [activeOrgId, activeOrgName, activeProjectName, here?.surface, remote, routeProjectId],
  );
  const onSidebarNavigate = navOpen ? dismissNavigation : () => setNavOpen(false);
  const model = sidebarModel({
    surface: here?.surface,
    activeOrgId,
    // The route's project, resolved to its id where the listing knows it, or
    // on an organisation page the one last opened there.
    projectId: routeProjectId !== '' ? activeProjectId : rememberedProject?.id ?? '',
    remote,
    isInstanceOperator,
    canReadInstanceAudit,
    canReadInstanceDirectory,
    activeOrgName,
    projectName: rememberedProject?.name ?? activeProjectName,
    systemScope,
    projects: projects.isSuccess && projects.data !== null ? projectItems : null,
    onOrgPage,
    lastProjectId: lastProjects[activeOrgId] ?? '',
  });

  return (
    <div className="chrome sand" data-nav={navOpen ? 'open' : 'closed'}>
      <a className="skip" href="#content" tabIndex={navOpen ? -1 : undefined}
        onClick={isDemo ? (event) => {
          event.preventDefault();
          document.getElementById('content')?.focus();
        } : undefined}
      >
        Skip to content
      </a>

      <nav className="rail" aria-label="Organisations" inert={navOpen ? true : undefined}>
        {/* "Unauthorized is nonexistent" (permission ADR #15) applied to the
            chrome: a principal who holds one organisation is not being shown a
            switcher with one option, they are shown no switcher. There is
            nothing to switch to, and an affordance that cannot do anything is a
            question the reader has to answer before dismissing it. */}
        {items.length < 2 ? null : (
          <ul className="rail__orgs">
            {items.map((org) => {
              const identity = orgIdentityOf(org);
              return <li key={org.id}>
                <button
                  type="button"
                  className="avatar"
                  style={chromeRailIdentityStyle(identity, org.id === activeOrgId)}
                  aria-current={org.id === activeOrgId}
                  aria-label={`Organisation ${org.name}`}
                  title={org.name}
                  onClick={() => chooseOrg(org.id)}
                >
                  {chromeIdentityMark(identity, org.name)}
                </button>
              </li>;
            })}
          </ul>
        )}
        {projectItems.length === 0 ? null : (
          <>
            {items.length < 2 ? null : <span className="rail__divider" aria-hidden="true" />}
            <ul className="rail__projects" aria-label="Projects">
              {projectItems.map((project) => {
                const identity = projectIdentityOf(project);
                return <li key={project.id}>
                  <button
                    type="button"
                    className="project-avatar"
                    style={chromeRailIdentityStyle(identity, project.id === activeProjectId)}
                    aria-current={project.id === activeProjectId}
                    aria-label={`Project ${project.name}`}
                    title={project.name}
                    onClick={() => chooseProject(project.id)}
                  >
                    {chromeIdentityMark(identity, project.name)}
                  </button>
                </li>;
              })}
            </ul>
          </>
        )}
        <span className="rail__spacer" />
        <FleetUpdateNotice
          local={availableUpdate}
          remotes={availableRemoteUpdates}
          principalId={session.principal.id}
        />
        <span className="rail__account-space" aria-hidden="true" />
      </nav>

      <nav
        id="sidebar"
        className="sidebar"
        aria-label="Sections"
        data-open={navOpen}
        ref={sidebarRef}
      >
        <Button
          type="button"
          icon
          className="sidebar__close sidebar__mobile-only"
          aria-label="Close navigation"
          onClick={dismissNavigation}
        >
          <Glyph name="cross" />
        </Button>
        {items.length < 2 ? null : (
          <section
            className="sidebar__section sidebar__mobile-only sidebar__mobile-organisations"
            aria-labelledby="mobile-organisations-title"
          >
            <h2 id="mobile-organisations-title">Organisations</h2>
            <ul className="sidebar__items">
              {items.map((org) => {
                const identity = orgIdentityOf(org);
                return <li key={org.id}>
                  <button
                    type="button"
                    className="sidebar__link sidebar__switcher"
                    aria-current={org.id === activeOrgId ? 'page' : undefined}
                    onClick={() => {
                      chooseOrg(org.id);
                      dismissNavigation();
                    }}
                  >
                    <span
                      className="avatar sidebar__switcher-avatar"
                      style={chromeIdentityStyle(identity)}
                    >
                      {chromeIdentityMark(identity, org.name)}
                    </span>
                    <span>{org.name}</span>
                    {org.id === activeOrgId ? (
                      <span className="sidebar__switcher-check"><Glyph name="check" /></span>
                    ) : null}
                  </button>
                </li>;
              })}
            </ul>
          </section>
        )}
        {orgs.isSuccess && items.length === 0 ? (
          // The zero-org state (prototype iteration 14). It is a real state,
          // not an error: a principal whose grants name no organisation has
          // nowhere to navigate yet, and saying so is the whole of it. An
          // instance operator is in exactly this state until someone grants
          // them membership, their enumeration surface is elsewhere and
          // behind its own second factor.
          <p className="sidebar__empty" role="status">
            No organisations yet. An instance administrator creates one under Instance
            settings or with <code>hikyo org create</code>; you will see it here once you
            are granted access to it.
          </p>
        ) : null}
        {orgs.isError ? (
          <Alert>Your organisations could not be loaded. Reload to try again.</Alert>
        ) : null}
        {/* Neither the project block below nor the org-page project list after
            it renders here (account settings, instance pages):
            `model.backToProject` is the one link back, so the menu never
            strands the reader with no way back to a project. */}
        {model.backToProject === null ? null : (
          <Link className="sidebar__link sidebar__back" to={model.backToProject.to} onClick={onSidebarNavigate}>
            <Glyph name="arrow-left" />
            {model.backToProject.label}
          </Link>
        )}
        {/* The project block stacks ABOVE the organisation block, which is
            never hidden: every destination stays reachable in every mode, and
            the blocks render from the same table (#567). The instance tier
            sits BELOW them, at the foot. The
            project block keys on `routeProjectId`, not `activeProjectId`: the
            latter falls back to the org's first project so the rail always has
            a tile to mark, and keying on it made the org block vanish
            everywhere. */}
        {model.context?.kind === 'project' ? (
          <ProjectContext
            block={model.context}
            state={projectSidebar}
            onNavigate={onSidebarNavigate}
          />
        ) : null}
        {model.orgProjectList ? (
          <section className="sidebar__section sidebar__section--projects" aria-labelledby="sidebar-projects-title">
            <h2 id="sidebar-projects-title">Projects</h2>
            <ProjectQueryFeedback
              query={projects}
              className="sidebar__empty"
              empty="No projects yet. Create one under Projects."
            />
            {projectItems.length === 0 ? null : (
              <ul className="sidebar__items">
                {projectItems.map((project) => (
                  <li key={project.id}>
                    <SidebarLinkItem
                      link={{
                        id: 'matrix',
                        label: project.name,
                        to: generatePath(surfaceById('matrix').path, { org: activeOrgId, project: project.id }),
                        disabledReason: null,
                      }}
                      onNavigate={onSidebarNavigate}
                    />
                  </li>
                ))}
              </ul>
            )}
          </section>
        ) : null}
        {model.organisation === null ? null : (
          <SidebarSection block={model.organisation} onNavigate={onSidebarNavigate} />
        )}
        {activeOrgId === '' || remote !== '' || model.orgProjectList ? null : (
          <section
            className="sidebar__section sidebar__mobile-only sidebar__mobile-projects"
            aria-labelledby="mobile-projects-title"
          >
            <h2 id="mobile-projects-title">Projects</h2>
            <ProjectQueryFeedback
              query={projects}
              className="sidebar__empty"
              empty="No projects yet. Create one under Projects."
            />
            <ul className="sidebar__items">
              {projectItems.map((project) => {
                const identity = projectIdentityOf(project);
                return <li key={project.id}>
                  <button
                    type="button"
                    className="sidebar__link sidebar__switcher"
                    aria-current={project.id === routeProjectId ? 'page' : undefined}
                    onClick={() => {
                      chooseProject(project.id);
                      dismissNavigation();
                    }}
                  >
                    <span
                      className="sidebar__switcher-avatar sidebar__switcher-avatar--project"
                      style={chromeIdentityStyle(identity)}
                    >
                      {chromeIdentityMark(identity, project.name)}
                    </span>
                    <span>{project.name}</span>
                  </button>
                </li>;
              })}
            </ul>
          </section>
        )}
        {/* One foot group so the tier and version stay in view: it replaced the
            rail cog, so a long project block must not scroll it away. The drawer
            reads project, organisation, instance, You (account is mobile only:
            the rail-foot menu is canonical on desktop). */}
        <span className="sidebar__spacer" aria-hidden="true" />
        <div className="sidebar__foot">
          {model.instance === null ? null : (
            <SidebarSection block={model.instance} onNavigate={onSidebarNavigate} />
          )}
          <SidebarSection block={model.account} mobileOnly onNavigate={dismissNavigation} />
          <SidebarVersion version={serverVersion.data} />
        </div>
      </nav>

      <div className="chrome__account" inert={navOpen ? true : undefined}>
        <AccountEntry session={session} updateVersions={badgeVersions} />
      </div>

      <div
        className="nav-scrim"
        aria-hidden="true"
        onClick={dismissNavigation}
      />

      <div className="main" inert={navOpen ? true : undefined}>
        <header className="header">
          <Button
            type="button"
            icon
            className="nav-toggle"
            ref={navToggleRef}
            aria-label="Menu"
            aria-expanded={navOpen}
            aria-controls="sidebar"
            onClick={() => setNavOpen((open) => !open)}
          >
            <Glyph name="menu" />
          </Button>
          <ol className="header__crumbs" aria-label="Breadcrumb">
            {crumbs.map((crumb, index) => (
              <li
                key={`${crumb.label}-${String(index)}`}
                data-crumb={index === 0 ? 'root' : index === crumbs.length - 1 ? 'surface' : 'scope'}
              >
                {index === 0 ? null : (
                  <span className="header__crumb-separator" aria-hidden="true">
                    /
                  </span>
                )}
                {crumb.to === undefined ? (
                  <span title={crumb.label}>{crumb.label}</span>
                ) : (
                  <Link className="header__crumb-link" to={crumb.to} title={crumb.label}>{crumb.label}</Link>
                )}
              </li>
            ))}
          </ol>
          <span className="header__spacer" />
          {isPrototype ? (
            /* The prototype's persona switcher had three principals and drove
               the whole chrome from them. There is one here and the mock serves
               one, so this states it rather than offering a choice: a select
               with a single option and no handler is a control that cannot do
               the one thing its shape promises. */
            <span className="header__identity">
              <span className="header__identity-label">acting as</span>
              <span className="mono">alex<Sep />2 orgs<Sep />org+instance admin</span>
            </span>
          ) : (
            <span className="header__identity">
              <span className="header__identity-label">Signed in as</span>
              <NavLink to={surfaceById('settings').path}>{accountName}</NavLink>
            </span>
          )}
          <ThemeToggle />
        </header>
        {DemoToolbar === null ? null : <Suspense fallback={null}><DemoToolbar /></Suspense>}
        {pruneWarning?.kind === 'error' ? (
          <ChromeDiagnostic severity="error">
            Retention health could not be checked. Reload to try again.
          </ChromeDiagnostic>
        ) : null}
        {updateStatus.isError || remoteUpdateFailures.length > 0 ? (
          <ChromeDiagnostic severity="error">
            Update checks failed for{' '}
            {updateStatus.isError ? 'this instance' : `${remoteUpdateFailures.length} remote instance${remoteUpdateFailures.length === 1 ? '' : 's'}`}
            {updateStatus.isError && remoteUpdateFailures.length > 0
              ? ` and ${remoteUpdateFailures.length} remote instance${remoteUpdateFailures.length === 1 ? '' : 's'}`
              : ''}
            . Reload to retry.
          </ChromeDiagnostic>
        ) : null}
        {pruneWarning?.kind === 'stale' ? (
          <ChromeDiagnostic severity="warn">
            {pruneWarning.lastPruneSuccess === null ? (
              <>Payload pruning has never succeeded. Retention bounds are not being enforced.</>
            ) : (
              <>
                Payload pruning has not succeeded since{' '}
                <time dateTime={pruneWarning.lastPruneSuccess}>
                  {new Date(pruneWarning.lastPruneSuccess).toLocaleString()}
                </time>
                . Retention bounds are not being enforced.
              </>
            )}
          </ChromeDiagnostic>
        ) : null}
        <OpsDiagnosticBanners health={isInstanceOperator ? visibleRetentionHealth : undefined} />
        {storageWarning !== null ? (
          <ChromeDiagnostic severity="warn">
            A project has reached {formatGiB(storageWarning.peakProjectBytes)} of stored payload.
            New publishes are refused at 4 GiB. Lower the project&apos;s retention window or
            release pinned revisions to reclaim space.
          </ChromeDiagnostic>
        ) : null}
        {/* This is the app's scroll container. `tabIndex=0` both gives the skip
            link a focus target and lets keyboard users operate the region when
            its content overflows on a phone. */}
        <main className="content veil" id="content" tabIndex={0}>
          <StepUpBanner session={session} />
          <ProjectSidebarPublisher.Provider value={setProjectSidebar}>
            {/* No organisation is picked until the system one is known; `orgPending` keeps a page from saying "you have none". */}
            <Outlet context={{ activeOrgId, orgPending: activeOrgId === '' && items.length > 1 }} />
          </ProjectSidebarPublisher.Provider>
        </main>
      </div>
    </div>
  );
}

export function SidebarLinkItem({
  link,
  onNavigate,
}: {
  link: SidebarLink;
  onNavigate: () => void;
}) {
  const location = useLocation();
  if (isDemo && !demoSurfaceAvailable(link.id)) {
    return <span className="sidebar__link sidebar__link--disabled" aria-disabled="true" title="Not available in the demo">{link.label}<Sep />unavailable</span>;
  }
  if (link.disabledReason !== null) {
    return (
      <span
        className="sidebar__link sidebar__link--disabled"
        aria-disabled="true"
        title={link.disabledReason}
      >
        {link.label}<Sep />{link.disabledNote ?? 'local only'}
      </span>
    );
  }
  // Members and its `?project=` projection share a pathname, and a local row
  // shares one with the remote page it does not open (`/instance/config?remote=`),
  // so NavLink's own matching would mark both; the model decides which is current.
  const localRowOnRemotePage =
    (new URLSearchParams(location.search).get('remote') ?? '') !== '' && !link.to.includes('remote=');
  if (link.id === 'members' || link.id === 'project-members' || localRowOnRemotePage) {
    return (
      <Link
        className="sidebar__link"
        to={link.to}
        aria-current={isLinkActive(link, location.pathname, location.search) ? 'page' : undefined}
        onClick={onNavigate}
      >
        {link.label}
      </Link>
    );
  }
  // Always exact: `/instance` must not light up under `/instance/members`,
  // and `/` must not light up under everything.
  return (
    <NavLink className="sidebar__link" to={link.to} end onClick={onNavigate}>
      {link.label}
    </NavLink>
  );
}

/** The block's heading text, `Title · qualifier · qualifier`, as inline content. */
function BlockHeading({ block }: { block: SidebarBlock }) {
  return (
    <>
      {block.title}
      {block.qualifiers.map((qualifier, index) => (
        <Fragment key={index}>
          <Sep />
          {qualifier}
        </Fragment>
      ))}
    </>
  );
}

function SidebarSection({
  block,
  mobileOnly = false,
  onNavigate,
}: {
  block: SidebarBlock;
  mobileOnly?: boolean;
  onNavigate: () => void;
}) {
  const id = `sidebar-${block.kind}-title`;
  return (
    <section
      className={`sidebar__section${mobileOnly ? ' sidebar__mobile-only' : ''} sidebar__section--${block.kind}`}
      // The Remotes page has its own "This instance" card; a region name repeated
      // on one page is a landmark no screen reader can tell apart.
      {...(block.kind === 'instance' ? { 'aria-label': 'Instance pages' } : { 'aria-labelledby': id })}
    >
      <h2 id={id} title={[block.title, ...block.qualifiers].join(' · ')}>
        <span className="sidebar__heading-text"><BlockHeading block={block} /></span>
      </h2>
      <ul className="sidebar__items">
        {block.links.map((link) => (
          <li key={link.id}>
            <SidebarLinkItem link={link} onNavigate={onNavigate} />
          </li>
        ))}
      </ul>
    </section>
  );
}

export function ProjectContext({
  block,
  state,
  onNavigate,
}: {
  block: SidebarBlock;
  state: ProjectSidebarState | null;
  onNavigate: () => void;
}) {
  const matrix = block.links.find((link) => link.id === 'matrix');
  const rest = block.links.filter((link) => link.id !== 'matrix');
  return (
    <section className="context-sidebar" aria-labelledby="context-sidebar-title">
      <h2 id="context-sidebar-title" title={[block.title, ...block.qualifiers].join(' · ')}>
        <BlockHeading block={block} />
      </h2>
      <nav aria-label="Project">
        {matrix === undefined ? null : <SidebarLinkItem link={matrix} onNavigate={onNavigate} />}
        {state === null ? null : (
            <div className="context-sidebar__groups">
              {state.groups.map((group) => (
                <button
                  type="button"
                  className="matrix__group-link context-sidebar__group"
                  key={group.id}
                  disabled={group.hidden}
                  title={group.hidden ? 'hidden by the problems filter' : undefined}
                  aria-label={`${group.name}/ · ${String(group.keyCount)} ${group.keyCount === 1 ? 'key' : 'keys'}${group.problemCount === 0 ? '' : ` · ${String(group.problemCount)} problems`}`}
                  onClick={() => {
                    state.onSelectGroup(group.id);
                    onNavigate();
                  }}
                >
                  {/* The trailing slash is what says "folder", not "key", the
                      matrix's own jump index carried it before this list moved
                      into the sidebar, and the flow reads groups by it. */}
                  <span className="mono">{`${group.name}/`}</span>
                  {group.problemCount === 0 ? (
                    <span className="context-sidebar__group-count">{String(group.keyCount)}</span>
                  ) : (
                    <span className="matrix__count count">
                      <Glyph name="warn" className="count__glyph" />
                      {String(group.problemCount)}
                    </span>
                  )}
                </button>
              ))}
              <button
                type="button"
                className="matrix__group-link context-sidebar__group"
                aria-pressed={state.problemsActive}
                title={state.problemsActive ? 'back to all keys' : 'show only keys with problems'}
                onClick={() => {
                  state.onToggleProblems();
                  onNavigate();
                }}
              >
                <span>
                  <Glyph name="warn" /> Problems
                </span>
                <span className="matrix__count count">{String(state.problemCount)}</span>
              </button>
            </div>
          )}
        {rest.map((link) => (
          <SidebarLinkItem key={link.id} link={link} onNavigate={onNavigate} />
        ))}
      </nav>
    </section>
  );
}

/**
 * The running build's version, pinned to the foot of the sidebar. It reads the
 * contract's own `server_version` (`dev` for an unreleased build) and renders
 * nothing until it resolves, a footer that flashed a placeholder would be
 * noisier than one that simply arrives.
 */
export function SidebarVersion({ version }: { version: string | undefined }) {
  if (version === undefined) {
    return null;
  }
  return (
    <p className="sidebar__version">
      <span className="sidebar__version-label">Version</span>
      <span className="mono">{version}</span>
    </p>
  );
}

export function AccountEntry({
  session,
  updateVersions,
}: {
  session: WhoAmI;
  updateVersions: readonly string[];
}) {
  const [open, setOpen] = useState(false);
  const entryRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuItemRef = useRef<HTMLAnchorElement>(null);
  const logout = useLogout();
  const location = useLocation();
  const name = principalName(session);

  useResetOnChange(location.pathname, () => setOpen(false));

  useEffect(() => {
    if (!open) {
      return;
    }

    menuItemRef.current?.focus();
    const dismissOutside = (event: PointerEvent) => {
      const entry = entryRef.current;
      if (entry !== null && !event.composedPath().includes(entry)) {
        setOpen(false);
      }
    };
    // On the document too: WebKit can leave focus on the body while the menu is
    // open. A press inside the entry is handled there and never reaches here.
    const dismissEscape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return;
      event.preventDefault();
      setOpen(false);
      triggerRef.current?.focus();
    };
    document.addEventListener('pointerdown', dismissOutside);
    document.addEventListener('keydown', dismissEscape);
    return () => {
      document.removeEventListener('pointerdown', dismissOutside);
      document.removeEventListener('keydown', dismissEscape);
    };
  }, [open]);

  return (
    <div
      className="account-entry"
      ref={entryRef}
      onKeyDown={(event) => {
        if (event.key !== 'Escape' || !open) {
          return;
        }
        // Stopped here, or a panel behind the menu also takes the same press.
        event.preventDefault();
        event.stopPropagation();
        setOpen(false);
        triggerRef.current?.focus();
      }}
      onBlur={(event) => {
        const next = event.relatedTarget;
        // No target: WebKit blurs a button it disables or clicks. Outside presses
        // close by pointerdown, and closing here would hide a failed sign-out.
        if (next instanceof Node && !event.currentTarget.contains(next)) {
          setOpen(false);
        }
      }}
    >
      <button
        type="button"
        className="avatar"
        ref={triggerRef}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={`Account: ${name}${updateVersions.length === 0 ? '' : `; ${updateVersions.length} update${updateVersions.length === 1 ? '' : 's'} available`}`}
        onClick={() => setOpen((v) => !v)}
      >
        {chromeMonogram(name)}
        {updateVersions.length === 0 ? null : (
          <ProfileUpdateBadge version={updateVersions.join(', ')} />
        )}
      </button>
      {open ? (
        <div className="menu" role="menu" aria-label="Account">
          <p className="menu__label" role="none">
            Signed in as <span className="mono">{name}</span>
          </p>
          <NavLink
            role="menuitem"
            className="menu__item"
            ref={menuItemRef}
            to={surfaceById('settings').path}
          >
            Account &amp; security
          </NavLink>
          <button
            type="button"
            role="menuitem"
            className="menu__item"
            // A failure reopens the menu, which may have been closed meanwhile.
            onClick={() => logout.mutate(undefined, { onError: () => setOpen(true) })}
            disabled={isDemo || logout.isPending}
          >
            Sign out
          </button>
          {logout.isError ? <Alert>Sign-out failed. You may still be signed in; try again.</Alert> : null}
        </div>
      ) : null}
    </div>
  );
}

const dismissedUpdatePrefix = 'hikyo:update-dismissed:';

function fleetDismissalKey(
  local: UpdateStatus | null,
  remotes: Array<{ origin: string; status: UpdateStatus }>,
  principalId: string,
): string | null {
  const versions = remotes.flatMap(({ origin, status }) =>
    status.latest_version === undefined
      ? []
      : [`${origin}:${status.channel}:${status.latest_version}`],
  );
  if (local?.latest_version !== undefined) {
    versions.push(`local:${local.channel}:${local.latest_version}`);
  }
  return versions.length === 0
    ? null
    : `${dismissedUpdatePrefix}${principalId}:fleet:${versions.sort().join('|')}`;
}

function wasDismissed(key: string): boolean {
  try {
    return window.localStorage.getItem(key) === 'true';
  } catch {
    return false;
  }
}

function rememberDismissal(key: string): void {
  try {
    window.localStorage.setItem(key, 'true');
  } catch {
    // Storage can be unavailable in hardened browsers. Dismissal still lasts
    // for the current page because the toast store itself is cleared.
  }
}

const UPGRADE_GUIDE = { href: 'https://hikyo.app/docs/upgrades/', label: 'Upgrade guide' };

export function FleetUpdateNotice({
  local,
  remotes,
  principalId,
}: {
  local: UpdateStatus | null;
  remotes: Array<{ origin: string; status: UpdateStatus }>;
  principalId: string;
}) {
  const availableRemotes = remotes.filter(({ status }) => status.latest_version !== undefined);
  const availableLocal = local?.latest_version === undefined ? null : local;
  const count = availableRemotes.length + (availableLocal === null ? 0 : 1);
  const key = fleetDismissalKey(availableLocal, availableRemotes, principalId);
  const message =
    count === 1 && availableLocal !== null
      ? `Hikyo ${availableLocal.latest_version} is available on the ${availableLocal.channel} channel.${
          // Bare `sudo hikyo upgrade` installs a nightly, so it is named only when a nightly is on
          // offer. The nightly channel also offers stables; only nightlies are prereleases.
          availableLocal.prerelease ? ' On a Linux systemd host with SQLite, run sudo hikyo upgrade.' : ''
        }`
      : count === 1
        ? `Hikyo ${availableRemotes[0]?.status.latest_version} is available for ${availableRemotes[0]?.origin}.`
        : `${count} Hikyo environments have updates available.`;
  const href =
    availableRemotes.length === 0 && availableLocal?.release_url !== undefined
      ? availableLocal.release_url
      : surfaceById('remotes').path;
  const label = availableRemotes.length === 0 ? 'View release' : 'Review updates';
  const guide = count === 1 && availableLocal !== null ? UPGRADE_GUIDE : undefined;
  useEffect(() => {
    if (key === null || wasDismissed(key)) {
      return;
    }
    notifyUpdate(message, href, () => rememberDismissal(key), label, guide);
  }, [guide, href, key, label, message]);
  return null;
}

export function ProfileUpdateBadge({ version }: { version: string }) {
  return (
    <span
      className="account-update-badge"
      role="img"
      aria-label={`Update ${version} available`}
      title={`Update ${version} available`}
    />
  );
}

/**
 * The header theme toggle: a binary sun/moon that flips light↔dark. Choosing
 * `system` is left to the account's Preferences panel; the quick control in the
 * chrome is a two-state switch, which is what the polymorphing icon expresses.
 *
 * The icon shows the theme actually painted, so while the choice is `system` it
 * tracks the OS preference live, otherwise a mid-session OS flip would leave a
 * sun over a dark page.
 */
export function ThemeToggle() {
  const [choice, setChoice] = useThemeChoice();
  const [systemDark, setSystemDark] = useState(() => prefersDark());

  useEffect(() => {
    const query = globalThis.matchMedia?.('(prefers-color-scheme: dark)');
    if (query === undefined) {
      return;
    }
    const sync = () => setSystemDark(query.matches);
    query.addEventListener('change', sync);
    return () => query.removeEventListener('change', sync);
  }, []);

  const current = effectiveTheme(choice, systemDark);
  const next: Theme = current === 'dark' ? 'light' : 'dark';

  return (
    <Button
      type="button"
      icon
      onClick={() => setChoice(next)}
      // The label states the ACTION, and the icon the current theme by shape, 
      // so the state survives forced-colors, where the fills are repainted.
      aria-label={`Switch to ${next} theme`}
    >
      <Glyph name={current === 'dark' ? 'moon' : 'sun'} />
    </Button>
  );
}

/**
 * matchedSurface resolves the current path against the CLOSED surface list,
 * the same table the router is generated from, so the breadcrumb and the
 * organisation the chrome believes it is in can never drift from the route
 * that is actually rendered.
 */
function matchedSurface(
  pathname: string,
): { surface: Surface; params: Record<string, string | undefined> } | undefined {
  for (const surface of SURFACES) {
    const match = matchPath({ path: surface.path, end: true }, pathname);
    if (match !== null) {
      return { surface, params: match.params };
    }
  }
  return undefined;
}

type Crumb = {
  readonly label: string;
  /** Omitted for the root and the current page: neither is a navigation target. */
  readonly to?: string;
};

/**
 * breadcrumbs is the header trail as data: root, then the scope names the
 * route carries, then the surface's own label from the navigation table so
 * every trail ends in the same casing the sidebar uses. Every scope crumb
 * (org, project) links to its level, the same targets the rail and sidebar
 * use to get there; the root and the current page never link anywhere.
 */
export function breadcrumbs(input: {
  readonly surface: Surface | undefined;
  readonly activeOrgId: string;
  readonly activeOrgName: string;
  readonly routeProjectId: string;
  readonly activeProjectName: string;
  /** The `?remote` of the page: the project crumb must not leave the workspace. */
  readonly remote: string;
}): Crumb[] {
  const { surface, activeOrgId, activeOrgName, routeProjectId, activeProjectName, remote } = input;
  const label = surface?.label ?? 'Not found';
  if (surface?.section === 'instance') {
    return [{ label: 'Hikyo' }, { label: 'Instance' }, { label }];
  }
  const result: Crumb[] = [{ label: 'Hikyo' }];
  // The organisation's own overview: the same global projects list its rail
  // switcher falls back to.
  if (activeOrgId !== '') result.push({ label: activeOrgName, to: surfaceById('projects').path });
  if (routeProjectId !== '') {
    result.push({
      label: activeProjectName,
      to: withRemote(generatePath(surfaceById('matrix').path, { org: activeOrgId, project: routeProjectId }), remote),
    });
  }
  result.push({ label });
  return result;
}

/**
 * Keep the account entry readable even before a profile name is set.
 */
function principalName(session: WhoAmI): string {
  const display = session.principal.display_name?.trim() ?? '';
  return display === '' ? 'Your account' : display;
}
