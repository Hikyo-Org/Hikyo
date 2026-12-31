import { WorkspaceSettingsLink } from './WorkspaceSettingsLink.tsx';
import { useSelfConfig } from '../api/selfConfig.ts';
import { SystemProjectNotice } from './InstanceConfig.tsx';
import { useVirtualizer } from '@tanstack/react-virtual';
import { type CSSProperties, type MouseEvent, type PointerEvent, type RefObject, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import { generatePath, Link, useParams } from 'react-router';

import { isDemo } from '../demo/config.ts';
import { GIT_DEFINITIONS_NOTICE, useDefinitionsSettings } from '../api/definitions.ts';
import { historyHref } from '../api/history.ts';
import { notifyFailure, notifyUpdate } from '../app/notifications.tsx';
import { useWorkspaceContext, withRemote } from '../api/transport.tsx';
import { surfaceById } from '../app/navigation.ts';
import {
  assembleKeyImpact,
  matrixImpactReady,
  matrixPublishValidation,
  publishCoveredRefusal,
  matrixMutationError,
  pendingConfigPreview,
  restorePreviewFor,
  restorePreviewWasAttached,
  useClearMatrixValue,
  useCopyMatrixConfig,
  useCurrentDraftVersion,
  useCreateKey,
  useMatrixProject,
  usePublishMatrix,
  useReclassifyKey,
  useStageMatrixValue,
  useDiscardMatrixDraft,
  TIGHTEN_ADVISORY,
  useInitializeMatrixValue,
  type MatrixKeyList,
  type MatrixEnvironmentRow,
  type MatrixPendingDraft,
  type MatrixSignalCell,
} from '../api/matrix.ts';
import type { MatrixRef } from '../api/keys.ts';
import { usePersonalMarks, type PersonalMark } from '../api/personal.ts';
import {
  type EnvironmentList,
  type ValueCell,
} from '../api/values.ts';
import { HistoryDrawer } from './HistoryDrawer.tsx';
import { CatalogueManageDialog } from './CatalogueManageDialog.tsx';
import { FolderCleanupDialog } from './FolderCleanupDialog.tsx';
import { proposeFolders } from './folder-cleanup.ts';
import { useFolders, useMoveKeysToFolders } from '../api/catalogue.ts';
import { KeyDeclarationDetail } from './KeyDeclarationDetail.tsx';
import type { HistoryCurrentCell } from './history-state.ts';
import {
  MatrixPublishSheet,
  type MatrixPendingEntry,
} from './MatrixPublishSheet.tsx';
import { useApprovalPolicies } from '../api/approvals.ts';
import { ApiError, type RefusalFinding } from '../api/client.ts';
import { describeCopyOutcome, useCopyOutcomes, type CopyOutcome } from '../api/copyOutcomes.ts';
import { Alert } from '../ui/Alert.tsx';
import { Badge } from '../ui/Badge.tsx';
import { Button } from '../ui/Button.tsx';
import { usePageCovered } from '../ui/usePageCovered.ts';
import { useMediaQuery } from '../ui/useMediaQuery.ts';
import { Glyph, type GlyphName } from '../ui/Glyph.tsx';
import { NoticeStack } from '../ui/NoticeStack.tsx';
import { BREAKPOINTS } from '../ui/tokens.ts';
import { monoCommands } from '../app/monoCommands.tsx';
import { ImportWizard } from './ImportWizard.tsx';
import { MatrixKeyCreate, type MatrixKeyCreatePayload } from './MatrixKeyCreate.tsx';
import { MatrixRowEditor } from './MatrixRowEditor.tsx';
import { ScanBlockDialog } from './ScanBlockDialog.tsx';
import { ChangedValueError, ScanWarnDialog, type ScanWarnItem } from './ScanWarnDialog.tsx';
import { useProjectSidebar } from './Shell.tsx';
import {
  computeIndexedMatrixProblems,
  groupProblemCounts,
  indexMatrixProblems,
  filedDrafts,
  linkedKeyHeldByOthers,
  isSecret,
  keysForMatrixFilter,
  normalizeMatrixDraftValue,
  publishBatches,
  sendPublishBatches,
  underReview,
  requiredInEnvironment,
  toggleVisibleEnvironment,
  type MatrixFilter,
  type MatrixPresence,
  type MatrixStateKey,
  type MatrixValidationError,
} from './matrix-state.ts';
import { dotted } from './dotted.tsx';

type MatrixKey = MatrixKeyList['items'][number];
type Environment = EnvironmentList['items'][number];

/** A catalogue query that failed with a 403, the caller may not read the whole
 *  project, so the grid renders a permission page rather than "reload" (#451). */
function isForbidden(query: { readonly isError: boolean; readonly error: unknown }): boolean {
  return query.isError && query.error instanceof ApiError && query.error.status === 403;
}
const NO_DEGRADED_ENVIRONMENTS: ReadonlyMap<string, 'forbidden' | 'error'> = new Map();

type Selection = { readonly keyId: string; readonly environmentId?: string };

type DisplayGroup = {
  readonly id: string;
  readonly name: string;
  readonly keys: readonly MatrixKey[];
};

type DisplayRow =
  | { readonly kind: 'group'; readonly group: DisplayGroup }
  /**
   * `alt` is the zebra stripe, decided here rather than in CSS.
   *
   * `nth-child` cannot express it: the striping restarts at every group so a
   * group always opens unshaded, and it counts only the rows the problems
   * filter left standing. The virtualiser's two spacer rows would shift the
   * parity of every `nth-child` calculation anyway.
   */
  | { readonly kind: 'key'; readonly key: MatrixKey; readonly alt: boolean };

/** A warned row, with the draft version its save produced. */
type WarningItem = ScanWarnItem & { readonly version: string };

type ScanWarning = {
  readonly id: number;
  readonly kind: 'initial' | 'edit';
  readonly keyId: string;
  readonly keyName: string;
  readonly items: readonly WarningItem[];
};

/**
 * Whole-project environment matrix (#57, frozen prototype iteration 31).
 *
 * The prototype supplies the table geometry and density valves. The flat
 * model supplies the semantics: every cell is set or absent in exactly one
 * environment. No inheritance labels, masks, provenance chains, or ambient
 * cross-environment comparison survive here. Lineage is one gesture away in
 * the cell modal as the API's actor, timestamp, and revision facts.
 */
export function Matrix(props: MatrixProps) {
  const params = useParams();
  // One mount per project: no dialog, editor or pending write of one project
  // can act on another. A write still running is abandoned with its mount.
  return <ProjectMatrix key={`${params['org'] ?? ''}/${params['project'] ?? ''}`} {...props} />;
}

type MatrixProps = { historyOpen?: boolean; keyDetailOpen?: boolean };

function ProjectMatrix({ historyOpen = false, keyDetailOpen = false }: MatrixProps) {
  const params = useParams();
  // Inside a workspace, every link to another of the workspace's own surfaces
  // must carry the `?remote=` marker or it silently drops back to this
  // instance's data. `remote` is '' at home, and `historyLink` is then a no-op.
  const workspace = useWorkspaceContext();
  const remote = workspace?.remote ?? '';
  const historyLink = (input: Parameters<typeof historyHref>[0]) =>
    withRemote(historyHref(input), remote);
  const ref: MatrixRef = { org: params['org'] ?? '', project: params['project'] ?? '' };
  // The catalogue detail is addressed by the key's immutable id (#491): a
  // rename must not break a bookmarked link. `remote` rides along for the same
  // workspace reason `historyLink` carries it.
  const keyDetailLink = (keyId: string) =>
    withRemote(generatePath(surfaceById('key-detail').path, { ...ref, key: keyId }), remote);
  // The key the detail surface is open on, read from the route only when this
  // component is mounted as the key-detail element. `undefined` at every other
  // matrix mount, so the panel never appears there.
  const keyDetailId = keyDetailOpen ? params['key'] ?? '' : undefined;
  const matrix = useMatrixProject(ref);
  const stage = useStageMatrixValue(ref);
  const currentDraftVersion = useCurrentDraftVersion(ref);
  const initialize = useInitializeMatrixValue(ref);
  const clear = useClearMatrixValue(ref);
  const publish = usePublishMatrix(ref);
  const discard = useDiscardMatrixDraft(ref);
  // A refusal naming a draft since discarded (by version id or key name) is out
  // of date; one about any other draft stays. Derived, not reset: a reset could
  // land on a publish that started while the discard was in flight.
  const [discardedMarks, setDiscardedMarks] = useState<readonly string[]>([]);
  const publishRefusal = publish.isError
    ? matrixMutationError(publish.error, 'publish', restorePreviewWasAttached(publish.error))
    : null;
  const publishRefusalIsStale = discardedMarks.some((mark) => publishRefusal?.includes(mark) === true);
  const copy = useCopyMatrixConfig(ref);
  const copyOutcomes = useCopyOutcomes(ref);
  const pageCovered = usePageCovered();
  const reclassify = useReclassifyKey(ref);
  const createKey = useCreateKey(ref);
  // Leaving the matrix abandons a running write, so its findings never arrive
  // (§6.2). Say so, with a way back and nothing that writes.
  const saving = useRef(false);
  // The batches of a running publish not yet sent: leaving stops them (#2364).
  const unsentBatches = useRef(0);
  // Held for a whole run of opening values: between two of them nothing is pending.
  const [writingOpening, setWritingOpening] = useState(false);
  saving.current =
    writingOpening || stage.isPending || initialize.isPending || createKey.isPending || clear.isPending;
  const matrixPath = withRemote(generatePath(surfaceById('matrix').path, ref), remote);
  useEffect(
    () => () => {
      // One notification holds one message, so both facts share it.
      const left = [
        unsentBatches.current > 0 ? 'You left while publishing. Part of it was not sent.' : null,
        saving.current
          ? 'You left while values were being saved. Some may not be saved, and no secret warning will be shown for them.'
          : null,
      ].filter((fact) => fact !== null);
      if (left.length === 0) return;
      const message = left.join(' ');
      // The notification's link opens a new window, where a remote
      // workspace's session does not exist: no link there.
      if (remote === '') {
        notifyUpdate(message, matrixPath, () => undefined, saving.current ? 'Check the drafts' : 'Check what is left');
      } else notifyFailure(`${message} Check the drafts in that project on the remote instance.`);
    },
    [matrixPath, remote],
  );
  // Git-managed projects declare keys only through `definitions apply`; the SPA
  // keeps every value action but explains why declaration is unavailable (#492
  // AC4). A failed/absent settings read never fabricates 'git', so the Git
  // notice is never shown on a guess. Permission is the opposite default: the
  // declare actions are offered only when the server said the caller may
  // declare, because a refused declaration is an unexplained 404.
  const definitionsSettings = useDefinitionsSettings(ref.org, ref.project);
  const gitManaged = definitionsSettings.data?.definitions_source === 'git';
  const selfConfig = useSelfConfig();
  const systemManaged = selfConfig.data?.binding?.org_id === ref.org && selfConfig.data.binding.project_id === ref.project;
  const canDeclareKeys = definitionsSettings.data?.can_declare_keys === true;
  // The demo adapter grants declaration through can_declare_keys like a real server.
  const declarationsLocked = gitManaged || systemManaged || !canDeclareKeys;
  // Cleanup only moves keys between folders, which republishes nothing and so
  // needs `definitions-edit` alone.
  const foldersLocked =
    isDemo || gitManaged || systemManaged || definitionsSettings.data?.can_edit_definitions !== true;

  const environmentRows = matrix.environmentRows;
  const environments = matrix.environmentItems;
  const environmentIds = useMemo(() => environments.map((environment) => environment.id), [environments]);
  // Personal marks ride their own queries: a failed read means no mark, never a degraded column.
  const personalMarks = usePersonalMarks(ref, environmentIds);
  // Per-environment degradation (#451): a column whose reads failed or were
  // denied. The catalogue loaded, so the grid renders; these columns show a
  // header banner and non-interactive cells instead of blanking the whole grid.
  // Declared here (above the problems memo) because they must be excluded from
  // every derivation that reads per-cell values, an absent value in a column we
  // cannot read is not "unset", so it must not fabricate a required-value problem.
  const degradedByEnvironment = useMemo<ReadonlyMap<string, 'forbidden' | 'error'>>(() => {
    const degraded = new Map<string, 'forbidden' | 'error'>();
    for (const row of environmentRows) {
      if (row.readiness === 'forbidden') {
        degraded.set(row.environmentId, 'forbidden');
      } else if (row.readiness === 'error') {
        degraded.set(row.environmentId, 'error');
      }
    }
    return degraded.size === 0 ? NO_DEGRADED_ENVIRONMENTS : degraded;
  }, [environmentRows]);
  // The environments whose per-cell state can be trusted. A degraded column's
  // reads failed or were denied, so it must be excluded from every derivation
  // that reads a value/signal/settings cell, problem detection, publish
  // selection, and the history drawer's "current state" all fabricate a wrong
  // answer (a false "absent", a lost protected marker) if they consume it (#451).
  const readableEnvironments = useMemo(
    () => environments.filter((environment) => !degradedByEnvironment.has(environment.id)),
    [degradedByEnvironment, environments],
  );
  const keys = useMemo(() => matrix.keys.data?.items ?? [], [matrix.keys.data]);
  const keyGroups = useMemo(() => matrix.groups.data?.items ?? [], [matrix.groups.data]);
  const [visibleEnvironmentIds, setVisibleEnvironmentIds] = useState<readonly string[]>([]);
  const [collapsedGroups, setCollapsedGroups] = useState<ReadonlySet<string>>(() => new Set());
  const [filter, setFilter] = useState<MatrixFilter>('all');
  const [selection, setSelection] = useState<Selection | null>(null);
  // env-matrix 31 `+ key`: the create modal, opened with a folder prefilled from
  // a group header or `null` from the empty state / a new group.
  const [create, setCreate] = useState<{ readonly folder: string | null } | null>(null);
  const [createError, setCreateError] = useState<string | null>(null);
  // #495: the browser dotenv import wizard, opened from the matrix toolbar. Value
  // import is not git-gated (only declaration is), so it stays available on a
  // git-managed project, the wizard itself skips new keys there.
  const [importOpen, setImportOpen] = useState(false);
  // #493: the folder & key-group lifecycle dialog.
  const [manageOpen, setManageOpen] = useState(false);
  // Cleanup: the dry run that proposes folders for root-level keys from their
  // names. Imports never set a folder, so this is how a flat import gets its
  // structure back. Metadata-only, so it follows the declaration lock.
  const [cleanupOpen, setCleanupOpen] = useState(false);
  const folderRows = useFolders(ref);
  // A failed catalogue refetch can retain old data. Only trust its paths for
  // suggestions and cleanup creation decisions while the read is successful.
  const catalogueFolderPaths = useMemo(
    () => (folderRows.isSuccess ? folderRows.data?.items.map((folder) => folder.path) : undefined) ?? [],
    [folderRows.data, folderRows.isSuccess],
  );
  const folderOptions = useMemo(() => [...new Set([
    ...keys.map((key) => key.folder_path),
    ...catalogueFolderPaths,
  ])].filter((path) => path !== '').sort(), [keys, catalogueFolderPaths]);
  const moveKeys = useMoveKeysToFolders(ref);
  // Surface-2 scanner block (#183): the redacted findings a refused write
  // carried, plus the override that retries it with their acknowledgements.
  const [scanBlock, setScanBlock] = useState<{
    readonly title: string;
    readonly intro: string;
    readonly findings: readonly RefusalFinding[];
    readonly onOverride: ((tokens: readonly string[]) => Promise<void>) | null;
  } | null>(null);
  // Surface-1 warnings, first raised first shown. An open one is never
  // replaced: its rows hold one key's values.
  const [warnings, setWarnings] = useState<readonly ScanWarning[]>([]);
  const nextWarning = useRef(0);
  const raiseWarning = (raised: Omit<ScanWarning, 'id'>) => {
    nextWarning.current += 1;
    const id = nextWarning.current;
    setWarnings((open) => [...open, { ...raised, id }]);
  };
  const warn = warnings[0];
  const [validationErrors, setValidationErrors] = useState<readonly MatrixValidationError[]>([]);
  const [publishOpen, setPublishOpen] = useState(false);
  // Draft versions already sent for approval from this page.
  // Leaving the matrix, or its workspace session ending, stops the batches not yet sent.
  const gone = useRef(false);
  useEffect(() => {
    gone.current = false;
    return () => {
      gone.current = true;
    };
  }, []);
  const submittedVersionIds = useSyncExternalStore(filedDrafts.subscribe, filedDrafts.versionIds);
  // Draft versions this page has published: spent, even if a failed signals
  // refetch still lists them.
  const [publishedVersionIds, setPublishedVersionIds] = useState<readonly string[]>([]);
  // Environments a refused publish named as covered by an approval policy.
  const [refusedAsCovered, setRefusedAsCovered] = useState<readonly string[]>([]);
  const [notice, setNotice] = useState<string | null>(null);
  const [tightened, setTightened] = useState<string | null>(null);
  const [mutationError, setMutationError] = useState<{
    readonly owner: Selection;
    readonly message: string;
  } | null>(null);
  // If the settings read confirms git-managed while the declare modal is open,
  // withdraw it: declaration is unavailable, and the header/empty-state entry
  // points have already vanished. The declareKey guard is the write-time
  // backstop; this closes the surface the operator can see.
  useEffect(() => {
    if (declarationsLocked && create !== null) {
      setCreate(null);
      setCreateError(null);
    }
  }, [declarationsLocked, create]);

  const matrixScroll = useRef<HTMLDivElement>(null);
  const matrixTable = useRef<HTMLTableElement>(null);
  // A state ref, not a `useRef`: the table only exists in one of this
  // component's four bodies, so the effect below has to run when the node
  // ARRIVES, and a ref object mutating does not re-run anything.
  const [matrixHead, setMatrixHead] = useState<HTMLTableSectionElement | null>(null);
  const historyOpener = useRef<HTMLAnchorElement>(null);
  const keyDetailOpener = useRef<HTMLAnchorElement>(null);
  const draftsButton = useRef<HTMLButtonElement>(null);
  const title = useRef<HTMLHeadingElement>(null);

  /**
   * The group rows stick UNDER the column header, so they need its height.
   *
   * Measured rather than assumed: the header is a 44px minimum, not a 44px
   * box, and it grows when the webfont lands or a long environment name wraps.
   * `getBoundingClientRect` and not `offsetHeight` because the fractional part
   * is the difference between the two rows meeting and a one-pixel seam of
   * scrolling content between them.
   */
  useEffect(() => {
    const table = matrixTable.current;
    if (matrixHead === null || table === null) return;
    const sync = () => {
      table.style.setProperty('--gh', `${String(matrixHead.getBoundingClientRect().height)}px`);
    };
    sync();
    const observer = new ResizeObserver(sync);
    observer.observe(matrixHead);
    return () => {
      observer.disconnect();
    };
  }, [matrixHead]);

  // At the phone breakpoint the sticky key column drops to icon-only, which
  // also moves the envs picker out of that column (it has no room) and
  // into the head row above the table.
  const phone = useMediaQuery(`(max-width: ${String(BREAKPOINTS.phone)}px)`);

  // Column widths the user dragged (ColumnResizer), or 'fit' after a tap: the
  // column's content width (app.css). A phone shows key names by default (ellipsised);
  // narrowing the key column below KEY_NAME_WIDTH drops them to icon-only.
  // `floor` is the dragged width a fit started from: the fit never goes under it (see `widenKey`).
  const [keyColumn, setKeyColumn] = useState<{ width: number | 'fit'; floor?: number }>();
  const keyWidth = keyColumn?.width;
  const keyFitFloor = keyColumn?.floor;
  const applyKeyWidth = (width: number | 'fit' | undefined, floor?: number) => {
    setKeyColumn(width === undefined ? undefined : { width, floor });
  };
  const [environmentWidths, setEnvironmentWidths] = useState<ReadonlyMap<string, number | 'fit'>>(new Map());
  const keyNamesShown = !phone || keyWidth === undefined || keyWidth === 'fit' || keyWidth >= KEY_NAME_WIDTH;
  // From the default, or icon-only, a tap fits the column to its names; from any other width it restores the default.
  const toggleKeyFit = () => applyKeyWidth(keyWidth === undefined || !keyNamesShown ? 'fit' : undefined);
  // The labelled button only ever widens: it fits the column to its names, or from a dragged width
  // at least that wide keeps the dragged width as a floor. Pressed again it restores the default.
  const widenKey = () =>
    keyWidth === 'fit'
      ? applyKeyWidth(undefined)
      : applyKeyWidth('fit', typeof keyWidth === 'number' && keyWidth >= KEY_NAME_WIDTH ? keyWidth : undefined);

  // The legend and environment-picker are native <details> popovers. Native
  // <details> only close by re-clicking their summary, so, like the prototype's
  // popovers, close them on an outside pointer-down or Escape. Opening one this
  // way also closes the other (its summary click lands outside the first).
  useEffect(() => {
    const selector =
      'details.matrix__legend[open], details.matrix__environment-picker[open]';
    const closeOutside = (event: Event) => {
      const target = event.target instanceof Node ? event.target : null;
      for (const open of document.querySelectorAll(selector)) {
        if (event.type === 'keydown' || target === null || !open.contains(target)) {
          open.removeAttribute('open');
        }
      }
    };
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') closeOutside(event);
    };
    document.addEventListener('pointerdown', closeOutside);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('pointerdown', closeOutside);
      document.removeEventListener('keydown', onKey);
    };
  }, []);

  const environmentSignature = environments.map((environment) => environment.id).join('/');
  useEffect(() => {
    setVisibleEnvironmentIds(environmentSignature === '' ? [] : environmentSignature.split('/'));
    setCollapsedGroups(new Set());
    setFilter('all');
    setSelection(null);
    setMutationError(null);
  }, [ref.org, ref.project, environmentSignature]);

  // #451: the row editor opens from a cell, and a degraded cell is not
  // interactive, but a column can degrade WHILE its editor is open (a refetch
  // turns the read into a 403/error). Close it rather than leave a writable
  // editor addressed to a column whose reads no longer succeed.
  useEffect(() => {
    if (selection?.environmentId !== undefined && degradedByEnvironment.has(selection.environmentId)) {
      setSelection(null);
      setMutationError(null);
    }
  }, [degradedByEnvironment, selection]);

  const valuesByCell = useMemo(() => {
    const cells = new Map<string, ValueCell>();
    for (const row of matrix.environmentQueries.values) {
      for (const cell of row.query.data?.items ?? []) {
        cells.set(cellID(cell.key_id, row.environmentId), cell);
      }
    }
    return cells;
  }, [matrix.environmentQueries.values]);

  const signalsByCell = useMemo(() => {
    const cells = new Map<string, MatrixSignalCell>();
    for (const row of matrix.environmentQueries.signals) {
      for (const signal of row.query.data?.cells ?? []) {
        cells.set(cellID(signal.key_id, row.environmentId), signal);
      }
    }
    return cells;
  }, [matrix.environmentQueries.signals]);

  // The caller's own drafts, keyed by immutable version id. Server truth: the
  // publish sheet and the editors preview from this map, never from anything
  // cached client-side, so a reload or a second browser shows the same review.
  const draftsByVersion = useMemo(() => {
    const drafts = new Map<string, MatrixPendingDraft>();
    for (const row of matrix.environmentQueries.pendingDrafts) {
      for (const draft of row.query.data?.items ?? []) {
        drafts.set(draft.version_id, draft);
      }
    }
    return drafts;
  }, [matrix.environmentQueries.pendingDrafts]);

  // The open key's cross-environment lifecycle impact (#494), assembled here
  // from cells the matrix already holds and handed to the detail surface as
  // value-free id lists, a config value cell can carry material the detail
  // must never receive, so only the booleans (set / pending) cross. It stays
  // "not ready" until the environment list and every row's values+signals have
  // loaded, so the delete/reclassify previews never understate what an action
  // touches (fail-closed, the surface's own idiom).
  const keyDetailImpact = useMemo(() => {
    if (keyDetailId === undefined || keyDetailId === '') {
      return { setEnvironmentIds: [], pendingEnvironmentIds: [] };
    }
    return assembleKeyImpact(
      environmentRows.map((row) => ({
        environmentId: row.environmentId,
        set: valuesByCell.get(cellID(keyDetailId, row.environmentId))?.set === true,
        pending: signalsByCell.get(cellID(keyDetailId, row.environmentId))?.pending !== undefined,
      })),
    );
  }, [environmentRows, keyDetailId, signalsByCell, valuesByCell]);
  const keyDetailImpactReady = matrixImpactReady(matrix.environments.isSuccess && matrix.environments.data !== null, environmentRows);

  const stateKeys = useMemo<readonly MatrixStateKey[]>(
    () =>
      keys.map((key) => ({
        id: key.id,
        name: key.name,
        groupId: displayGroupID(key),
        requiredIn: matrixPresence(key),
      })),
    [keys],
  );
  // #451: a degraded column has no trustworthy value data, so it is excluded from
  // problem detection entirely. Including it would read every key as unset and
  // fabricate a "required value missing" problem for a column we simply cannot
  // read, inflating the sidebar counts, group badges and the problems filter.
  const problems = useMemo(
    () =>
      computeIndexedMatrixProblems({
        keys: stateKeys,
        environments: readableEnvironments,
        values: valuesByCell,
        signals: signalsByCell,
        validationErrors,
      }),
    [readableEnvironments, signalsByCell, stateKeys, validationErrors, valuesByCell],
  );
  const problemCounts = useMemo(() => groupProblemCounts(problems), [problems]);
  const problemsByCell = useMemo(() => indexMatrixProblems(problems), [problems]);
  const filteredKeyIDs = useMemo(
    () => new Set(keysForMatrixFilter(stateKeys, problems, filter).map((key) => key.id)),
    [filter, problems, stateKeys],
  );
  const displayGroupList = useMemo(() => displayGroups(keys), [keys]);
  const groups = useMemo(
    () => displayGroupList.map((group) => ({
      ...group,
      keys: group.keys.filter((key) => filteredKeyIDs.has(key.id)),
    })),
    [displayGroupList, filteredKeyIDs],
  );
  const displayRows = useMemo<readonly DisplayRow[]>(
    () =>
      groups.flatMap<DisplayRow>((group) =>
        group.keys.length === 0
          ? []
          : [
              { kind: 'group', group },
              ...(collapsedGroups.has(group.id)
                ? []
                : group.keys.map((key, index): DisplayRow => ({
                    kind: 'key',
                    key,
                    alt: index % 2 === 1,
                  }))),
            ],
      ),
    [collapsedGroups, groups],
  );
  const groupRowIndexes = useMemo(
    () =>
      new Map(
        displayRows.flatMap((row, index) =>
          row.kind === 'group' ? [[row.group.id, index] as const] : [],
        ),
      ),
    [displayRows],
  );
  const rowVirtualizer = useVirtualizer({
    count: displayRows.length,
    getScrollElement: () => matrixScroll.current,
    estimateSize: (index) => (displayRows[index]?.kind === 'group' ? 44 : 58),
    overscan: 8,
  });
  const selectProjectGroup = useCallback((groupId: string) => {
    const index = groupRowIndexes.get(groupId);
    if (index !== undefined) rowVirtualizer.scrollToIndex(index, { align: 'start' });
  }, [groupRowIndexes, rowVirtualizer]);
  const toggleProblems = useCallback(() => {
    setFilter((current) => current === 'all' ? 'problems' : 'all');
  }, []);
  const projectSidebarState = useMemo(() => ({
    groups: displayGroupList.map((group) => ({
      id: group.id,
      name: group.name,
      keyCount: group.keys.length,
      problemCount: problemCounts.get(group.id) ?? 0,
      hidden: filter === 'problems' && group.keys.every((key) => !filteredKeyIDs.has(key.id)),
    })),
    problemCount: problems.length,
    problemsActive: filter === 'problems',
    onSelectGroup: selectProjectGroup,
    onToggleProblems: toggleProblems,
  }), [
    displayGroupList,
    filter,
    filteredKeyIDs,
    problemCounts,
    problems.length,
    selectProjectGroup,
    toggleProblems,
  ]);
  useProjectSidebar(projectSidebarState);
  const visibleEnvironments = environments.filter((environment) =>
    visibleEnvironmentIds.includes(environment.id),
  );
  // The widest key row, in characters, sizes a key column fitted by a tap (app.css,
  // `--matrix-key-fit`): the name, then the linked-keys glyph and required label beside it.
  const keyRowChars = useMemo(
    () => groups.reduce((most, group) => group.keys.reduce((widest, key) => {
      const required = requiredLabel(key, environments);
      return Math.max(widest, key.name.length + (key.deprecated ? (phone ? LINKED_MARK_CHARS : DEPRECATED_MARK_CHARS) : 0) + (key.group_id === '' ? 0 : LINKED_MARK_CHARS) + (required === '' ? 0 : required.length + 1));
    }, most), 0),
    [groups, environments, phone],
  );
  // Each environment's longest cell text, from the data rather than the DOM:
  // the table is virtualised, so the longest value may not be rendered. Its
  // length sizes the column header (app.css, `--chars`).
  const longestByEnvironment = useMemo(() => {
    const keys = groups.flatMap((group) => group.keys);
    return new Map(environments.map((environment) => {
      if (degradedByEnvironment.has(environment.id)) return [environment.id, '· unreadable'];
      let longest = '';
      for (const key of keys) {
        const id = cellID(key.id, environment.id);
        const { state, stateGlyph } = cellState(valuesByCell.get(id), key, problemsByCell.get(id) ?? []);
        // A state glyph and its space take about two mono characters.
        const mark = personalMarks.get(id)?.text;
        // The personal mark follows the state in the same cell, so the column holds both.
        const text = `${stateGlyph === null ? state : `${state}--`}${mark === undefined ? '' : ` ${mark}`}`;
        if (text.length > longest.length) longest = text;
      }
      return [environment.id, longest];
    }));
  }, [degradedByEnvironment, environments, groups, personalMarks, problemsByCell, valuesByCell]);
  const pendingByEnvironment = useMemo(() => {
    const pending = new Map<string, readonly MatrixPendingEntry[]>();
    for (const row of environmentRows) {
      // #451: a degraded column is not publishable, even if its signals read
      // succeeded, another family (values/settings) failed, so its protected
      // marker and ceremony cannot be trusted. Offer no drafts to publish.
      if (degradedByEnvironment.has(row.environmentId)) {
        pending.set(row.environmentId, []);
        continue;
      }
      const rows: MatrixPendingEntry[] = [];
      for (const signal of row.signals.data?.cells ?? []) {
        if (signal.pending !== undefined && !publishedVersionIds.includes(signal.pending.versionId)) {
          const groupId = keys.find((key) => key.id === signal.key_id)?.group_id ?? '';
          const group = groupId === '' ? undefined : keyGroups.find((candidate) => candidate.id === groupId);
          // The server refuses to split a linked group between two owners.
          const theirs = group === undefined ? undefined : linkedKeyHeldByOthers(row.signals.data?.cells ?? [], keys, group.id);
          rows.push({
            ...(theirs === undefined ? {} : { blockedByLinkedKey: theirs.name }),
            versionId: signal.pending.versionId,
            // Discard needs the same right as editing the cell (#1803).
            readOnly: valuesByCell.get(cellID(signal.key_id, row.environmentId))?.can_edit === false,
            keyId: signal.key_id,
            name: signal.name,
            classification: signal.classification,
            operation: signal.pending.operation,
            configPreview: pendingConfigPreview(signal, draftsByVersion),
            validationDeferred: draftsByVersion.get(signal.pending.versionId)?.advisory?.validation_deferred === true,
            invalid: draftsByVersion.get(signal.pending.versionId)?.advisory?.valid === false,
            ...(group === undefined ? {} : { group: { id: group.id, name: group.name } }),
          });
        }
      }
      pending.set(row.environmentId, rows);
    }
    return pending;
  }, [degradedByEnvironment, draftsByVersion, environmentRows, keyGroups, keys, publishedVersionIds, valuesByCell]);
  // Read only when there is something to split: the read needs project settings,
  // so for anyone else it is a refusal on the audit record.
  const severalPendingEnvironments =
    [...pendingByEnvironment.values()].filter((entries) => entries.length > 0).length > 1;
  const approvalPolicies = useApprovalPolicies(ref, publishOpen && severalPendingEnvironments);
  const pendingCount = [...pendingByEnvironment.values()].reduce(
    (total, entries) => total + entries.length,
    0,
  );
  const revisionsByEnvironment = useMemo<ReadonlyMap<string, bigint>>(() => {
    const revisions = new Map<string, bigint>();
    for (const row of environmentRows) {
      const revision = row.signals.data?.revision;
      if (revision !== undefined) {
        revisions.set(row.environmentId, revision);
      }
    }
    return revisions;
  }, [environmentRows]);
  // #451: a degraded column is never offered for publish (see pendingByEnvironment),
  // so it must not appear here either, a settings-unreadable column must not be
  // presented as "not protected", which would drop its confirmation ceremony.
  const protectedEnvironmentIds = environmentRows.flatMap((row) =>
    !degradedByEnvironment.has(row.environmentId) && row.settings.data?.protected === true
      ? [row.environmentId]
      : [],
  );
  const pendingCountByEnvironment = useMemo<ReadonlyMap<string, number>>(
    () =>
      new Map(
        [...pendingByEnvironment.entries()].map(([environmentId, entries]) => [
          environmentId,
          entries.length,
        ]),
      ),
    [pendingByEnvironment],
  );
  const pendingByOthersByEnvironment = useMemo<ReadonlyMap<string, number>>(() => {
    const counts = new Map<string, number>();
    for (const row of environmentRows) {
      // #451: a degraded column's signal counts are not trustworthy, omit it.
      if (degradedByEnvironment.has(row.environmentId)) {
        continue;
      }
      counts.set(
        row.environmentId,
        (row.signals.data?.cells ?? []).filter((cell) => cell.pending_by_others).length,
      );
    }
    return counts;
  }, [degradedByEnvironment, environmentRows]);
  // The history drawer needs the CURRENT cell state to enumerate the ceremony
  // unit a restore will need: the comparison opens current secret plaintext only
  // where a set secret is being replaced.
  const cellsByEnvironment = useMemo<ReadonlyMap<string, readonly HistoryCurrentCell[]>>(() => {
    const cells = new Map<string, readonly HistoryCurrentCell[]>();
    // #451: a degraded column has no readable values, so it is omitted rather
    // than reported as all-absent, a fabricated "absent" would understate the
    // secret-replacement comparison a restore needs.
    for (const environment of readableEnvironments) {
      cells.set(
        environment.id,
        keys.map((key) => ({
          keyId: key.id,
          classification: key.classification,
          set: valuesByCell.get(cellID(key.id, environment.id))?.set === true,
        })),
      );
    }
    return cells;
  }, [keys, readableEnvironments, valuesByCell]);
  const currentValuesByEnvironment = useMemo<
    ReadonlyMap<string, readonly ValueCell[]>
  >(() => {
    const values = new Map<string, readonly ValueCell[]>();
    for (const row of environmentRows) {
      // #451: omit a degraded column entirely rather than defaulting its
      // unreadable values to an empty (all-absent) list.
      if (degradedByEnvironment.has(row.environmentId)) {
        continue;
      }
      values.set(row.environmentId, row.values.data?.items ?? []);
    }
    return values;
  }, [degradedByEnvironment, environmentRows]);
  const loading =
    matrix.environments.isPending ||
    matrix.keys.isPending ||
    matrix.groups.isPending ||
    environmentRows.some((row) => row.readiness === 'pending');
  // The whole-grid gate is the project CATALOGUE only (environments/keys/groups).
  // A single environment column failing no longer blanks the grid, that column
  // degrades in place (#451), so its 'error'/'forbidden' readiness is handled per
  // column below, not here.
  const catalogueForbidden =
    isForbidden(matrix.environments) || isForbidden(matrix.keys) || isForbidden(matrix.groups);
  const loadError =
    !catalogueForbidden &&
    ((matrix.environments.isError && matrix.environments.data == null) ||
      (matrix.keys.isError && matrix.keys.data == null) ||
      (matrix.groups.isError && matrix.groups.data == null));
  const backgroundRefreshError =
    (matrix.environments.isError && matrix.environments.data != null) ||
    (matrix.keys.isError && matrix.keys.data != null) ||
    (matrix.groups.isError && matrix.groups.data != null) ||
    environmentRows.some((row) => row.readiness === 'stale');
  const virtualRows = rowVirtualizer.getVirtualItems();
  const virtualPaddingTop = virtualRows[0]?.start ?? 0;
  const virtualPaddingBottom =
    rowVirtualizer.getTotalSize() - (virtualRows[virtualRows.length - 1]?.end ?? 0);

  const clearValidation = (keyId: string, environmentId: string) =>
    setValidationErrors((current) =>
      current.filter(
        (error) => error.keyId !== keyId || error.environmentId !== environmentId,
      ),
    );
  const recordValidation = (keyId: string, environmentId: string, message: string) =>
    setValidationErrors((current) => [
      ...current.filter(
        (error) => error.keyId !== keyId || error.environmentId !== environmentId,
      ),
      { keyId, environmentId, message },
    ]);

  const approvalEnvironmentIds = environments.flatMap((environment) =>
    refusedAsCovered.includes(environment.id) ||
    // A cached list survives the read being switched off, so gate on both.
    (severalPendingEnvironments &&
    !approvalPolicies.isError &&
    approvalPolicies.data?.items.some(
      (policy) => policy.enabled && (policy.environment_id === environment.id || policy.environment_id === ''),
    ) === true)
      ? [environment.id]
      : [],
  );

  const publishSelected = (
    selectedEnvironmentIds: readonly string[],
    acknowledge: (landed: readonly string[]) => void,
  ) => {
    // #451: defence in depth, a degraded environment is already excluded from
    // pendingByEnvironment, so it cannot reach here with drafts, but reject it
    // explicitly rather than address a publish at a column we cannot read.
    const degradedSelection = selectedEnvironmentIds.find((id) => degradedByEnvironment.has(id));
    if (degradedSelection !== undefined) {
      throw new Error(`cannot publish the degraded environment ${degradedSelection}`);
    }
    if (selectedEnvironmentIds.length === 0) {
      throw new Error('publish action has no selected environment');
    }
    const versionIdsOf = (ids: readonly string[]) =>
      ids.flatMap((id) => (pendingByEnvironment.get(id) ?? []).map((entry) => entry.versionId));
    if (versionIdsOf(selectedEnvironmentIds).length === 0) {
      throw new Error('publish action has no selected draft versions');
    }
    // A new attempt's refusal is about the drafts as they are now.
    setDiscardedMarks([]);
    // A restore selection that no longer matches its preview is refused before
    // the request leaves.
    const batches = publishBatches(selectedEnvironmentIds, approvalEnvironmentIds, (batch) => {
      const preview = restorePreviewFor(ref, versionIdsOf(batch));
      return preview !== null && 'conflict' in preview;
    });
    void runPublish(batches, versionIdsOf, acknowledge);
  };

  const runPublish = async (
    batches: readonly (readonly string[])[],
    versionIdsOf: (ids: readonly string[]) => readonly string[],
    acknowledge: (landed: readonly string[]) => void,
  ) => {
    const nameOf = (id: string) => environments.find((candidate) => candidate.id === id)?.name ?? id;
    let started = 0;
    const { sent, failure } = await sendPublishBatches(batches, async (batch) => {
      started += 1;
      unsentBatches.current = batches.length - started;
      const result = await publish.mutateAsync({
        addressedEnvironment: batch[0] ?? '',
        environmentIds: batch,
        versionIds: versionIdsOf(batch),
      });
      // Held as each request is filed: a later batch may still be in flight
      // when the reader leaves the matrix.
      if (!('environments' in result)) {
        filedDrafts.add(versionIdsOf(batch));
      }
      return result;
    }, () => gone.current);
    // A refusal stops the rest too, and the sheet says so itself.
    unsentBatches.current = 0;
    // Secret-change approvals (#151): a covered environment stages a request
    // instead of publishing. Say so in plain language and point at the review
    // queue rather than reporting a revision that did not move.
    const notice = sent
      .map(({ result }) =>
        'environments' in result
          ? `Published atomically: ${result.environments
              .map((published) => `${nameOf(published.environment_id)} r${String(published.revision)}`)
              .join(', ')}. Signals updated.`
          : `Submitted for approval in ${nameOf(result.environment_id)}. Track it under Change approvals.`,
      )
      .join(' ');
    const landed = sent.flatMap(({ batch }) => batch);
    acknowledge(landed);
    // What published directly is no longer covered.
    const direct = sent.flatMap(({ batch, result }) => ('environments' in result ? batch : []));
    setRefusedAsCovered((current) => current.filter((id) => !direct.includes(id)));
    setValidationErrors((current) => current.filter((error) => !landed.includes(error.environmentId)));
    if (notice !== '') {
      setNotice(notice);
    }
    // Published versions are spent; filed ones were recorded as they landed.
    setPublishedVersionIds((current) => [
      ...current,
      ...sent.flatMap(({ batch, result }) => ('environments' in result ? versionIdsOf(batch) : [])),
    ]);
    if (failure === null) {
      setPublishOpen(false);
      return;
    }
    // The sheet stays open with the refusal.
    const validation =
      failure.error instanceof Error ? matrixPublishValidation(failure.error, keys, environments.filter(({ id }) => failure.batch.includes(id))) : null;
    if (validation !== null) {
      recordValidation(validation.keyId, validation.environmentId, validation.message);
    }
    const covered =
      failure.error instanceof Error ? publishCoveredRefusal(failure.error, failure.batch) : null;
    if (covered !== null) {
      setRefusedAsCovered((current) => [...current, covered]);
    }
  };

  // A newly declared key has no draft until this writes one, so a draft already
  // there was saved by hand meanwhile and is newer: leave it (#2361). Returns
  // nothing when it was left. The read and the write are two requests.
  const writeOpeningValue = async (input: Parameters<typeof initialize.mutateAsync>[0]) =>
    (await currentDraftVersion(input.environment, input.key)) === undefined
      ? initialize.mutateAsync(input)
      : undefined;
  const keptNote = (names: readonly string[]) =>
    names.length === 0 ? '' : ` ${names.join(', ')} already held a newer draft, so the opening value was not written there.`;

  /**
   * declareKey runs the two-phase create journey (#492): the declaration, then
   * its optional opening values. It is reused verbatim by the Surface-2 override
   * (#183), a blocked declaration retries through the SAME path with the
   * findings' acknowledgement tokens, so the override cannot drift from the
   * first attempt.
   */
  const declareKey = async (
    payload: MatrixKeyCreatePayload,
    acknowledgements: readonly string[] = [],
  ): Promise<void> => {
    // Fail closed: if the settings read resolved to git-managed after the modal
    // opened (the entry buttons vanish, but an open form could still submit),
    // refuse before any write rather than trust a stale gate.
    if (declarationsLocked) {
      setCreate(null);
      return;
    }
    setCreateError(null);
    // Phase 1, declaration. A failure keeps the modal open with its fields
    // intact (rethrow), because nothing was created yet.
    let created: Awaited<ReturnType<typeof createKey.mutateAsync>>;
    try {
      created = await createKey.mutateAsync({
        name: payload.name,
        classification: payload.classification,
        rule: payload.rule,
        folderPath: payload.folderPath,
        description: payload.description,
        required: payload.required,
        forbidden: payload.forbidden,
        ...(acknowledgements.length === 0 ? {} : { acknowledgements }),
      });
    } catch (error) {
      // Surface-2 scanner block (#183): route to the block dialog, which shows
      // ONLY the redacted findings and offers an audited override. The value the
      // operator typed is never passed there. The modal closes so the two
      // dialogs never stack, a blocked declaration is a review moment.
      if (error instanceof ApiError && error.findings.length > 0) {
        const findings = error.findings;
        // A declaration block is a phase-1 failure: nothing was created, so the
        // create modal STAYS OPEN behind the block dialog. Closing the block
        // without overriding returns the operator to their intact form to edit
        // the flagged material, never a rebuild from scratch.
        setCreateError(null);
        setScanBlock({
          title: 'Declaration blocked by secret scanning',
          intro: `Declaring ${payload.name} was refused: it looks like it carries secret material.`,
          findings,
          onOverride: findings.every((finding) => finding.acknowledgement !== undefined)
            ? (tokens) => declareKey(payload, tokens)
            : null,
        });
        throw error;
      }
      setCreateError(
        matrixMutationError(
          error instanceof Error ? error : new Error('key declaration failed'),
          'create',
        ),
      );
      throw error;
    }
    // Phase 2, opening values. The key now exists, so both dialogs close; a
    // value that fails to stage is reported against the declared key rather than
    // implying the declaration itself failed.
    setCreate(null);
    setScanBlock(null);
    let stagedCount = 0;
    const failedEnvironments: string[] = [];
    const keptEnvironments: string[] = [];
    const warnItems: WarningItem[] = [];
    const blocked: {
      readonly environmentId: string;
      readonly environmentName: string;
      readonly findings: readonly RefusalFinding[];
    }[] = [];
    const normalizedValue =
      payload.firstValue === null ? '' : normalizeMatrixDraftValue(payload.firstValue.value);
    if (payload.firstValue !== null) {
      setWritingOpening(true);
      for (const environmentId of payload.firstValue.environmentIds) {
        const environmentName =
          environments.find((candidate) => candidate.id === environmentId)?.name ?? environmentId;
        try {
          const result = await writeOpeningValue({
            environment: environmentId,
            key: payload.name,
            value: normalizedValue,
          });
          if (result === undefined) {
            keptEnvironments.push(environmentName);
            continue;
          }
          stagedCount += 1;
          // Surface-1 warn (#74) is a CONFIG-only affordance: it holds the
          // value's canonical bytes for the keep-as-config re-stage. A secret
          // never enters that path, so if a secret write ever returns findings
          // we fail closed, the plaintext is not retained or shown, and the
          // finding is left to the server's own secret handling.
          if (payload.classification === 'config') {
            for (const finding of result.findings ?? []) {
              warnItems.push({ environmentId, environmentName, value: normalizedValue, finding, version: result.version_id });
            }
          }
        } catch (error) {
          // Surface-2 block (#183): findings ride the refusal. Route them to the
          // block dialog, which shows only the redacted findings, never the
          // value, rather than the vague "could not be staged" line.
          if (error instanceof ApiError && error.findings.length > 0) {
            blocked.push({ environmentId, environmentName, findings: error.findings });
          } else {
            failedEnvironments.push(environmentName);
          }
        }
      }
      setWritingOpening(false);
    }
    const staged =
      stagedCount === 0
        ? ''
        : ` with a draft value in ${String(stagedCount)} environment${stagedCount === 1 ? '' : 's'}`;
    const failedNote =
      failedEnvironments.length === 0
        ? ''
        : ` Its opening value could not be staged in ${failedEnvironments.join(', ')}: set it from the cell.`;
    const blockedNote =
      blocked.length === 0
        ? ''
        : ` Its opening value was blocked by secret scanning in ${blocked.map((entry) => entry.environmentName).join(', ')}: review below.`;
    setNotice(`Declared ${payload.name}${staged}.${keptNote(keptEnvironments)}${failedNote}${blockedNote}`);
    // A Surface-2 block takes the dialog; a Surface-1 warn (which needs a
    // succeeded save) only shows when nothing was blocked, so the two modals
    // never stack. The warned value is still reachable from its cell.
    if (blocked.length > 0) {
      const allFindings = blocked.flatMap((entry) => entry.findings);
      const overridable = allFindings.every((finding) => finding.acknowledgement !== undefined);
      setScanBlock({
        title: 'Opening value blocked by secret scanning',
        intro: `${payload.name} was declared, but its opening value looks like it carries secret material.`,
        findings: allFindings,
        onOverride: overridable
          ? async () => {
              const stillFailed: string[] = [];
              const kept: string[] = [];
              let stagedAfterReview = 0;
              setWritingOpening(true);
              for (const entry of blocked) {
                try {
                  const written = await writeOpeningValue({
                    environment: entry.environmentId,
                    key: payload.name,
                    value: normalizedValue,
                    acknowledgements: entry.findings
                      .map((finding) => finding.acknowledgement)
                      .filter((token): token is string => token !== undefined),
                  });
                  if (written === undefined) kept.push(entry.environmentName);
                  else stagedAfterReview += 1;
                } catch {
                  stillFailed.push(entry.environmentName);
                }
              }
              setWritingOpening(false);
              const done = stagedAfterReview === 0 ? '' : `Staged the opening value for ${payload.name} after review.`;
              setNotice(
                stillFailed.length === 0
                  ? `${done}${keptNote(kept)}`.trim()
                  : `Some opening values for ${payload.name} still could not be staged: ${stillFailed.join(', ')}.${keptNote(kept)}`,
              );
            }
          : null,
      });
    } else if (warnItems.length > 0) {
      raiseWarning({ kind: 'initial', keyId: created.id, keyName: payload.name, items: warnItems });
    }
  };

  if (loading) {
    return <p role="status">Loading environment matrix…</p>;
  }
  if (catalogueForbidden) {
    return (
      <Alert>You do not have permission to view this project's environment matrix.</Alert>
    );
  }
  if (loadError) {
    return (
      <Alert>The environment matrix could not be loaded. Reload to try again.</Alert>
    );
  }

  const selectedKey = selection === null ? undefined : keys.find((key) => key.id === selection.keyId);
  const selectedEnvironment =
    selection === null
      ? undefined
      : selection.environmentId === undefined
        ? environments[0]
        : environments.find((environment) => environment.id === selection.environmentId);
  // One instance, placed in the table's key header on a wider viewport
  // and in the head row above the table on a phone, where the icon-only key
  // column has no room left for it.
  const environmentPicker = (
    <details className="matrix__environment-picker">
      <summary className="btn btn--compact">
        <Glyph name="chevron" />{`envs ${String(visibleEnvironments.length)}/${String(environments.length)}`}
      </summary>
      <fieldset>
        <legend>Visible environments</legend>
        {environments.map((environment) => {
          const checked = visibleEnvironmentIds.includes(environment.id);
          return (
            /* markup-check: rich label (the PROTECTED
               marker is its own span, pushed right by the
               picker's rule), so this row cannot pass
               ui/Checkbox's `label: string`. */
            <label key={environment.id}>
              <input
                type="checkbox"
                checked={checked}
                disabled={checked && visibleEnvironmentIds.length === 1}
                onChange={() =>
                  setVisibleEnvironmentIds((current) =>
                    toggleVisibleEnvironment(
                      current,
                      environment.id,
                      environments.map((candidate) => candidate.id),
                    ),
                  )
                }
              />
              <span>{environment.name}</span>
              {protectedEnvironmentIds.includes(environment.id) ? (
                <span className="matrix__protected">PROTECTED</span>
              ) : null}
            </label>
          );
        })}
      </fieldset>
    </details>
  );
  return (
    <>
    <section className="matrix" aria-labelledby="matrix-title">
      {/* env-matrix 31 trims the head to the essentials: the legend is a `?`
          icon and drafts surface as a pill only once there is something to
          publish. The level-1 heading stays, every surface carries one (see
          shell.spec), but its restated key/env count is gone; the matrix says
          that itself. */}
      <SystemProjectNotice org={ref.org} project={ref.project} />
      <div className="matrix__head">
        <h1 id="matrix-title" ref={title} tabIndex={-1}>Environment matrix</h1>
        <span className="matrix__head-spacer" />
        {phone ? environmentPicker : null}
        {phone ? (
          // The labelled way to widen the key column, kept in the head row so it stays reachable
          // when the column is narrowed to icon-only (the header has no room for it then).
          <Button
            type="button"
            variant="quiet"
            icon
            className="matrix__key-widen"
            aria-label="Widen key column"
            title="Widen key column"
            aria-pressed={keyWidth === 'fit'}
            readOnlySafe
            onClick={widenKey}
          >
            <Glyph name={keyWidth === 'fit' ? 'arrow-left' : 'arrow-right'} />
          </Button>
        ) : null}
        <MatrixLegend />
        {pendingCount === 0 ? null : (
          <button
            type="button"
            className="matrix__drafts"
            ref={draftsButton}
            aria-expanded={publishOpen}
            // Only while the controlled section exists: a dangling id reference
            // is an accessibility error, not a promise.
            aria-controls={publishOpen ? 'matrix-publish' : undefined}
            onClick={() => {
              // Resetting a running discard would drop its success handler.
              if (!discard.isPending) discard.reset();
              setPublishOpen((open) => !open);
            }}
          >
            <Glyph name="own-draft" />{' '}
            {`${String(pendingCount)} unpublished edit${pendingCount === 1 ? '' : 's'} · Publish drafts`}
          </button>
        )}
        {/* #495: import a .env file. Value import is not git-gated, so the entry
            stays available on a git-managed project; the wizard skips new keys
            there. Needs at least one environment to target. */}
        {environments.length > 0 && !systemManaged && !isDemo ? (
          <Button
            type="button"
            className="matrix__import"
            onClick={() => setImportOpen(true)}
          >
            Import
          </Button>
        ) : null}
        {/* #493: folder & key-group lifecycle. Project-scoped organisation in its
            own dialog, reachable here and from the empty state. */}
        {systemManaged || isDemo ? null : <Button type="button" className="matrix__manage" onClick={() => setManageOpen(true)}>
          Folders &amp; linked keys
        </Button>}
        {foldersLocked || keys.every((key) => key.folder_path !== '') ? null : (
          <Button type="button" className="matrix__cleanup" onClick={() => setCleanupOpen(true)}>
            Cleanup
          </Button>
        )}
        {/* env-matrix 31 / #492: the header's primary declare action. Git-managed
            projects disable it and say why, value actions still work. */}
        {environments.length > 0 && !declarationsLocked ? (
          <Button
            type="button"
            variant="primary"
            className="matrix__new-key"
            onClick={() => {
              setCreateError(null);
              setCreate({ folder: null });
            }}
          >
            <Glyph name="plus" /> New key
          </Button>
        ) : null}
      </div>

      {copyOutcomes.dropped === 0 ? null : (
        <Alert tone="warn" quiet>{`Older copy reports were dropped: ${String(copyOutcomes.dropped)}. The audit log has every copy.`}</Alert>
      )}
      {/* A new report waits for any dialog or panel to close, so that it is announced. */}
      {copyOutcomes.items
        .filter(
          // The DOM check sees the last commit only, so what this one opens is named too.
          (outcome) =>
            outcome.announced ||
            // The history panel renders only with a readable environment.
            (!pageCovered && warn === undefined && !(historyOpen && readableEnvironments.length > 0) && keyDetailId === undefined),
        )
        .map((outcome) => (
          <CopyReport
            key={outcome.id}
            outcome={outcome}
            text={describeCopyOutcome(outcome, (id) => environments.find((environment) => environment.id === id)?.name ?? id)}
            onShown={() => copyOutcomes.markAnnounced(outcome.id)}
            onDismiss={() => copyOutcomes.dismiss(outcome.id)}
          />
        ))}
      <NoticeStack label="Notices" count={[gitManaged, notice !== null, tightened !== null, backgroundRefreshError].filter(Boolean).length}>
        {gitManaged ? (
          <Alert tone="info">{monoCommands(GIT_DEFINITIONS_NOTICE)}</Alert>
        ) : null}

        {notice === null ? null : (
          <Alert tone="done">{notice}</Alert>
        )}

        {tightened === null ? null : (
          <Alert tone="warn">{tightened}</Alert>
        )}

        {backgroundRefreshError ? (
          <Alert tone="warn">Live matrix refresh failed. Your loaded data and open edits are preserved; retrying automatically.</Alert>
        ) : null}
      </NoticeStack>

      {publishOpen ? (
        <MatrixPublishSheet
          refData={ref}
          environments={environments}
          revisions={revisionsByEnvironment}
          pendingByEnvironment={pendingByEnvironment}
          problems={problems}
          protectedEnvironmentIds={protectedEnvironmentIds}
          approvalEnvironmentIds={approvalEnvironmentIds}
          submittedEnvironmentIds={underReview(pendingByEnvironment, submittedVersionIds)}
          checkingApprovals={severalPendingEnvironments && approvalPolicies.isFetching}
          busy={publish.isPending || discard.isPending}
          onDiscard={(environmentId, entry) => {
            discard.mutate({ environment: environmentId, versionId: entry.versionId }, {
              // Also on failure: the draft may be gone with its response lost.
              // A draft that survives is refused, and recorded, again at publish.
              onSettled: () => clearValidation(entry.keyId, environmentId),
              onSuccess: () => {
                setDiscardedMarks((current) => [...current, entry.versionId, `"${entry.name}"`]);
                setNotice(`Draft discarded for ${entry.name}.`);
              },
            });
          }}
          // Both, never one hiding the other: neither mutation is reset to show the next.
          mutationError={
            [
              publishRefusalIsStale || publishRefusal === null
                ? null
                : // The server names environments by id; the reader knows names.
                  environments.reduce(
                    (text, environment) => text.replaceAll(environment.id, environment.name),
                    publishRefusal,
                  ),
              discard.isError ? matrixMutationError(discard.error, 'discard') : null,
            ].filter((message) => message !== null).join(' ') || null
          }
          onPublish={publishSelected}
          onClose={() => {
            setPublishOpen(false);
            // With the last draft discarded the drafts button is gone too.
            (draftsButton.current ?? title.current)?.focus();
          }}
        />
      ) : null}

      <div className="matrix__layout">
        <div className="matrix__surface">
          {filter === 'problems' ? (
            <div className="matrix__filter" role="status">
              <span><Glyph name="warn" />{` filter active: problems, showing ${String(filteredKeyIDs.size)} of ${String(keys.length)} keys`}</span>
              <Button type="button" onClick={() => setFilter('all')}>
                <Glyph name="cross" /> Show all keys
              </Button>
            </div>
          ) : null}

          {environments.length === 0 ? (
            <div className="matrix__empty" role="status">
              <h2>No environments yet</h2>
              <p>
                A matrix needs at least one environment before any key can hold a value. Add one
                under{' '}
                <WorkspaceSettingsLink
                  path={generatePath(surfaceById('project-settings').path, {
                    org: ref.org,
                    project: ref.project,
                  })}
                >
                  Project settings › New environment
                </WorkspaceSettingsLink>
                .
              </p>
            </div>
          ) : keys.length === 0 ? (
            <div className="matrix__empty" role="status">
              <h2>No keys yet</h2>
              <p>
                Declare a key once, give each environment its own explicit value: the matrix shows
                the whole configuration surface at a glance.
              </p>
              {gitManaged ? (
                <p role="status">{monoCommands(GIT_DEFINITIONS_NOTICE)}</p>
              ) : (
                <div className="actions">
                  {declarationsLocked ? null : (
                    <Button
                      type="button"
                      variant="primary"
                      onClick={() => {
                        setCreateError(null);
                        setCreate({ folder: null });
                      }}
                    >
                      Declare first key
                    </Button>
                  )}
                  <Button type="button" disabled={isDemo} onClick={() => setManageOpen(true)}>
                    Folders &amp; linked keys
                  </Button>
                </div>
              )}
              <p>
                {gitManaged
                  ? 'Keys are declared in Git. Scaffold from an existing file, then apply:'
                  : 'Or use Import above to bring in a .env file from this browser. The CLI is the alternative:'}
              </p>
              <pre className="matrix__cli">
                <code>{'hikyo definitions scaffold --from .env --output-file hikyo.json\n# review hikyo.json: set each classification, remove TODO: classify\nhikyo definitions plan --file hikyo.json\nhikyo definitions apply --plan <id>'}</code>
              </pre>
            </div>
          ) : filter === 'problems' && filteredKeyIDs.size === 0 ? (
            <div className="matrix__empty" role="status">
              <h2>No problems</h2>
              <p>Every readable environment satisfies its required values.</p>
              <Button type="button" variant="primary" onClick={() => setFilter('all')}>
                Show all keys
              </Button>
            </div>
          ) : (
            <div className="matrix__scroll" ref={matrixScroll}>
              <table
                className={phone && keyNamesShown ? 'matrix__table matrix__table--key-names' : 'matrix__table'}
                ref={matrixTable}
                // The key column compacts when the environments' nominal widths
                // leave it less than its full width (app.css, .matrix__table).
                style={{
                  '--env-count': visibleEnvironments.length,
                  '--key-chars': keyRowChars,
                  // Clamped in CSS, so a rotation or narrower window re-fits it: never under
                  // the column's floor, and always a touch target of values beside it.
                  ...(keyWidth === undefined
                    ? {}
                    : { '--matrix-key': `clamp(var(--matrix-key-min), ${keyWidth === 'fit' ? (keyFitFloor === undefined ? 'var(--matrix-key-fit)' : `max(${String(keyFitFloor)}px, var(--matrix-key-fit))`) : `${String(keyWidth)}px`}, 100cqi - var(--touch))` }),
                } as CSSProperties}
              >
                <thead ref={setMatrixHead}>
                  <tr>
                    {/* Named "Key" outright, or the resize handle inside joins the name. */}
                    <th scope="col" aria-label="Key">
                      <div className="matrix__key-heading">
                        {/* The icon stays visible once the phone breakpoint
                            hides the word (app.css): the header must never
                            go blank. Desktop keeps both, same as a key row's
                            own icon-then-name order, and so does a phone key
                            column widened to show names; the accessible name
                            is still "Key" either way. */}
                        <Glyph name="key" />
                        <span className={keyNamesShown ? undefined : 'visually-hidden'}>Key</span>
                        {phone ? null : environmentPicker}
                      </div>
                      <ColumnResizer
                        label="Key"
                        onResize={(width) => applyKeyWidth(width)}
                        // A tap fits the column to its names (even after a narrowing to icon-only on a
                        // phone); a second restores the default. The labelled button above does the same.
                        onTap={toggleKeyFit}
                      />
                    </th>
                    {visibleEnvironments.map((environment) => {
                      const width = environmentWidths.get(environment.id);
                      const revision = revisionsByEnvironment.get(environment.id);
                      const degraded = degradedByEnvironment.get(environment.id);
                      return (
                        <th
                          scope="col"
                          key={environment.id}
                          className={width === 'fit' ? 'matrix__column--fit' : undefined}
                          style={{
                            '--chars': longestByEnvironment.get(environment.id)?.length ?? 0,
                            // min-width too: an overflowing table otherwise shrinks it back toward the header.
                            width: width === 'fit' ? undefined : width,
                            minWidth: width === 'fit' ? undefined : width,
                          } as CSSProperties}
                        >
                          <span>{environment.name}</span>
                          {/* DESIGN.md: the protected state is named in text, in
                              the header, a column you cannot reveal from should
                              say so before you try, not after the refusal. */}
                          {protectedEnvironmentIds.includes(environment.id) ? (
                            <span className="matrix__env-protected">
                              <span className="matrix__protected">PROTECTED</span>
                            </span>
                          ) : null}
                          {/* #451: this column's reads failed or were denied. Name
                              which, a denial and a load failure need different
                              words, instead of blanking the whole grid. */}
                          {degraded === undefined ? null : (
                            <span className="matrix__degraded" role="status">
                              {degraded === 'forbidden'
                                ? 'No access to this environment'
                                : 'Values could not be loaded'}
                            </span>
                          )}
                          {degraded !== undefined || revision === undefined ? null : (
                            // Anchor, not Button: the class is what HistoryDrawer uses to find the opener.
                            // Icon-only on a phone (btn--icon-phone, Button.css): the
                            // label stays in the accessibility tree and in `title`,
                            // only visually hidden, so the accessible name never
                            // changes with width.
                            <Link
                              className="btn btn--quiet btn--compact btn--icon-phone matrix__history-link"
                              data-history-environment={environment.id}
                              to={historyLink({ ...ref, env: environment.id })}
                              title={`rev ${String(revision)} · history`}
                              onClick={(event: MouseEvent<HTMLAnchorElement>) => {
                                historyOpener.current = event.currentTarget;
                              }}
                            >
                              <Glyph name="history" />
                              <span className="btn__label">{`rev ${String(revision)} · history`}</span>
                            </Link>
                          )}
                          <ColumnResizer
                            label={environment.name}
                            onResize={(width) => {
                              setEnvironmentWidths((current) => new Map(current).set(environment.id, width));
                            }}
                            // A tap fits the column to its longest value; a second restores the default.
                            onTap={() => {
                              setEnvironmentWidths((current) => {
                                const next = new Map(current);
                                if (!next.delete(environment.id)) next.set(environment.id, 'fit');
                                return next;
                              });
                            }}
                          />
                        </th>
                      );
                    })}
                    {/* Takes the spare width so the environment columns keep their content width. */}
                    <th className="matrix__filler" aria-hidden="true" />
                  </tr>
                </thead>
                <tbody>
                  {virtualPaddingTop > 0 ? (
                    <tr aria-hidden="true" className="matrix__virtual-spacer">
                      <td
                        colSpan={visibleEnvironments.length + 2}
                        style={{ height: virtualPaddingTop }}
                      />
                    </tr>
                  ) : null}
                  {virtualRows.map((virtualRow) => {
                    const row = displayRows[virtualRow.index];
                    if (row === undefined) return null;
                    if (row.kind === 'group') {
                      const { group } = row;
                      const collapsed = collapsedGroups.has(group.id);
                      const count = problemCounts.get(group.id) ?? 0;
                      return (
                        <tr
                          className="matrix__group-row"
                          key={`group-${group.id}`}
                          data-index={virtualRow.index}
                          ref={rowVirtualizer.measureElement}
                        >
                          {/* Not colSpan-ed onto one cell (env-matrix sticky
                              follow-up): a spanned `th` cannot itself use
                              `position: sticky` in any browser under test, so
                              the label would scroll out of view with the
                              table. A plain, single-column `th` sticks the
                              same way the key column already does, with a
                              trailing filler `td` carrying the row's
                              background the rest of the way so it still
                              reads as one continuous row. */}
                          <th scope="row">
                            <div className="matrix__group-row-inner">
                              <button
                                type="button"
                                className="matrix__group-toggle"
                                id={groupDOMID(group.id)}
                                aria-expanded={!collapsed}
                                onClick={() =>
                                  setCollapsedGroups((current) => {
                                    const next = new Set(current);
                                    if (next.has(group.id)) next.delete(group.id);
                                    else next.add(group.id);
                                    return next;
                                  })
                                }
                              >
                                <Glyph name="chevron-down" className="matrix__group-chevron" />
                                <span className="matrix__group-name">{group.name}</span>
                                <span className="matrix__group-count">{String(group.keys.length)}</span>
                                {count === 0 ? null : (
                                  <Badge tone="danger">
                                    {`${String(count)} problem${count === 1 ? '' : 's'}`}
                                  </Badge>
                                )}
                                {collapsed ? (
                                  <span className="matrix__group-summary mono">
                                    {group.keys.map((key) => key.name).join(', ')}
                                  </span>
                                ) : null}
                              </button>
                              {/* env-matrix 31: declare a key straight into this
                                  group, from the row's visible right end. Hidden
                                  while collapsed to match the prototype, you
                                  open a group, then add to it. */}
                              {collapsed || declarationsLocked ? null : (
                                <Button
                                  type="button"
                                  variant="quiet"
                                  className="btn--compact matrix__add-key"
                                  aria-label={`Add key to ${group.name}`}
                                  onClick={() => {
                                    setCreateError(null);
                                    // New keys inherit this section's folder.
                                    setCreate({ folder: group.keys[0]?.folder_path || null });
                                  }}
                                >
                                  <Glyph name="plus" /> Key
                                </Button>
                              )}
                            </div>
                          </th>
                          <td className="matrix__group-row-fill" colSpan={visibleEnvironments.length + 1} />
                        </tr>
                      );
                    }
                    const { key } = row;
                    const linkedGroupName =
                      key.group_id === ''
                        ? null
                        : keyGroups.find((group) => group.id === key.group_id)?.name ?? key.group_id;
                    return (
                      <tr
                        className={`matrix__key-row${row.alt ? ' matrix__key-row--alt' : ''}`}
                        key={key.id}
                        data-index={virtualRow.index}
                        ref={rowVirtualizer.measureElement}
                      >
                        <th scope="row" title={key.name}>
                          <span className="matrix__key-cell">
                          {/* The key NAME opens its declaration detail (#491):
                              the routable, reload-safe catalogue surface that
                              inspects every declaration field and hosts the
                              shared editor foundation. Per-key revision history
                              stays one gesture deeper, from inside the detail.
                              Any CELL still opens the row editor. */}
                          <MatrixKeyLink
                            keyRecord={key}
                            to={keyDetailLink(key.id)}
                            iconOnly={!keyNamesShown}
                            onOpen={(anchor) => {
                              keyDetailOpener.current = anchor;
                            }}
                          />
                          {key.deprecated ? (
                            <Badge className="matrix__deprecated" icon="history">
                              <span className="matrix__deprecated-word">Deprecated</span>
                            </Badge>
                          ) : null}
                          {linkedGroupName === null ? null : (
                            <span
                              className="matrix__linked-keys"
                              title={`Linked keys: ${linkedGroupName}. Pending changes publish together; all linked keys must be set together in each environment.`}
                            >
                              <Glyph name="link" />
                              <span className="visually-hidden">{`Linked keys: ${linkedGroupName}`}</span>
                            </span>
                          )}
                          <span className="matrix__required">{dotted(requiredLabel(key, environments))}</span>
                          </span>
                        </th>
                        {visibleEnvironments.map((environment) => {
                          const id = cellID(key.id, environment.id);
                          // #451: a degraded column has no trustworthy cell data, 
                          // render a non-interactive placeholder, not an editable
                          // cell that would open the row editor on a column the
                          // caller cannot read.
                          if (degradedByEnvironment.has(environment.id)) {
                            return (
                              <td key={environment.id} className="matrix__cell--degraded">
                                <span
                                  className="matrix-cell__absent"
                                  aria-label={`${environment.name} unreadable: ${degradedByEnvironment.get(environment.id) === 'forbidden' ? 'no access' : 'values could not be loaded'}`}
                                >
                                  · unreadable
                                </span>
                              </td>
                            );
                          }
                          return (
                            <td key={environment.id}>
                              <MatrixCell
                                cell={valuesByCell.get(id)}
                                keyRecord={key}
                                environment={environment}
                                signal={signalsByCell.get(id)}
                                draft={draftsByVersion.get(signalsByCell.get(id)?.pending?.versionId ?? "")}
                                problems={problemsByCell.get(id) ?? []}
                                personal={personalMarks.get(id)}
                                onOpen={() =>
                                  setSelection({ keyId: key.id, environmentId: environment.id })
                                }
                              />
                            </td>
                          );
                        })}
                        <td className="matrix__filler" aria-hidden="true" />
                      </tr>
                    );
                  })}
                  {virtualPaddingBottom > 0 ? (
                    <tr aria-hidden="true" className="matrix__virtual-spacer">
                      <td
                        colSpan={visibleEnvironments.length + 2}
                        style={{ height: virtualPaddingBottom }}
                      />
                    </tr>
                  ) : null}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </div>

      {selection === null || selectedKey === undefined || selectedEnvironment === undefined ? null : (
        <MatrixRowEditor
          // Remount per cell and per degraded-column set: a fresh editor resets
          // the sensitive disclosure (re-masks) on a cell change, and drops any
          // copy destination or bulk edit for a column that has since degraded
          // (#451), so no stale target can reach the copy or apply call.
          key={`${selectedKey.id}\u0000${selectedEnvironment.id}\u0000${[...degradedByEnvironment.keys()].sort().join(',')}`}
          refData={ref}
          keyRecord={selectedKey}
          environmentId={selectedEnvironment.id}
          rows={environmentRows.map((row: MatrixEnvironmentRow) => {
            const signal = signalsByCell.get(cellID(selectedKey.id, row.environmentId));
            return {
              environmentId: row.environmentId,
              environment: row.environment,
              protected: row.settings.data?.protected === true,
              // #451: a degraded column's value/signal reads failed or were
              // denied, so the editor must not offer it as a copy destination
              // or a bulk-edit target.
              degraded: degradedByEnvironment.has(row.environmentId),
              cell: valuesByCell.get(cellID(selectedKey.id, row.environmentId)),
              signal,
              draftPreview: pendingConfigPreview(signal, draftsByVersion),
              problems:
                problemsByCell.get(cellID(selectedKey.id, row.environmentId)) ?? [],
            };
          })}
          busy={stage.isPending || clear.isPending || copy.isPending || discard.isPending}
          onDiscard={async (discardEnvironmentId, versionId) => {
            setMutationError(null);
            try {
              await discard.mutateAsync({ environment: discardEnvironmentId, versionId });
            } catch (error) {
              setMutationError({
                owner: selection,
                message: matrixMutationError(error instanceof Error ? error : new Error('discard failed'), 'discard'),
              });
              throw error;
            } finally {
              // The editor shows its own message; the sheet must not repeat it.
              discard.reset();
              clearValidation(selectedKey.id, discardEnvironmentId);
            }
            setDiscardedMarks((current) => [...current, versionId, `"${selectedKey.name}"`]);
            setNotice(`Draft discarded for ${selectedKey.name}.`);
          }}
          mutationError={mutationError?.owner === selection ? mutationError.message : null}
          onClose={() => {
            setMutationError(null);
            setSelection(null);
          }}
          onApply={async (changes) => {
            setMutationError(null);
            // #451: preflight, never apply a change to a column that degraded
            // after it was queued. Reject the whole batch before any mutation so
            // a since-denied environment is never written blind.
            const degradedChange = changes.find((change) =>
              degradedByEnvironment.has(change.environmentId),
            );
            if (degradedChange !== undefined) {
              throw new Error(
                `cannot apply a change to the degraded environment ${environments.find((candidate) => candidate.id === degradedChange.environmentId)?.name ?? degradedChange.environmentId}`,
              );
            }
            let normalizedCount = 0;
            const warnItems: WarningItem[] = [];
            for (const change of changes) {
              try {
                if (change.operation === 'set') {
                  // schema-model.md trims every value on every write path; no key is exempt (#1492).
                  const normalizedValue = normalizeMatrixDraftValue(change.value);
                  if (normalizedValue !== change.value) normalizedCount += 1;
                  const staged = await stage.mutateAsync({
                    environment: change.environmentId,
                    key: selectedKey.name,
                    value: normalizedValue,
                  });
                  // Surface-1 warn (#74): the save succeeded; any findings ride
                  // the response bound to the value that produced them (the
                  // canonical, post-normalization bytes the token dismisses).
                  const environmentName =
                    environments.find((candidate) => candidate.id === change.environmentId)?.name ??
                    change.environmentId;
                  // A cell that is a secret is no config to keep: its value never
                  // rides into this config-only warning.
                  const secretCell = isSecret(valuesByCell.get(cellID(selectedKey.id, change.environmentId)), selectedKey);
                  for (const finding of secretCell ? [] : staged.findings ?? []) {
                    warnItems.push({
                      environmentId: change.environmentId,
                      environmentName,
                      value: normalizedValue,
                      finding,
                      version: staged.version_id,
                    });
                  }
                } else {
                  await clear.mutateAsync({
                    environment: change.environmentId,
                    key: selectedKey.name,
                  });
                }
                clearValidation(selectedKey.id, change.environmentId);
              } catch (error) {
                // The values already saved keep their warnings (#2362).
                if (warnItems.length > 0) {
                  raiseWarning({ kind: 'edit', keyId: selectedKey.id, keyName: selectedKey.name, items: warnItems });
                }
                setMutationError({
                  owner: selection,
                  message: matrixMutationError(
                    error instanceof Error ? error : new Error('matrix mutation failed'),
                    change.operation === 'set' ? 'stage' : 'clear',
                  ),
                });
                throw error;
              }
            }
            setNotice(
              `${String(changes.length)} draft${changes.length === 1 ? '' : 's'} updated for ${selectedKey.name}.${normalizedCount === 0 ? '' : ` Leading and trailing whitespace was removed from ${String(normalizedCount)} value${normalizedCount === 1 ? '' : 's'}.`}`,
            );
            setSelection(null);
            if (warnItems.length > 0) {
              raiseWarning({ kind: 'edit', keyId: selectedKey.id, keyName: selectedKey.name, items: warnItems });
            }
          }}
          onCopy={(destinations, confirmProtected) => {
            setMutationError(null);
            const environmentName = (id: string) =>
              environments.find((environment) => environment.id === id)?.name ?? id;
            // Copy findings carry no keep-as-config token and no environment:
            // the same value landed in every listed destination.
            const warnCopied = (result: NonNullable<ApiError['partialCopy']>) => {
              const landed = [...new Set(result.copied.map((copied) => copied.destination_environment_id))];
              const items = [...new Map((result.findings ?? []).map((finding) => [finding.rule_id, finding])).values()]
                .map((finding) => ({
                  environmentId: '',
                  environmentName: landed.map(environmentName).join(', '),
                  value: '',
                  finding,
                  // Never read: without a token there is nothing to keep.
                  version: '',
                }));
              if (items.length > 0) {
                raiseWarning({ kind: 'edit', keyId: selectedKey.id, keyName: selectedKey.name, items });
              }
              return landed;
            };
            copy.mutate(
              {
                sourceEnvironment: selectedEnvironment.id,
                key: selectedKey.name,
                destinationEnvironments: destinations,
                confirmProtected,
              },
              {
                onSuccess: (result) => {
                  setMutationError(null);
                  setNotice(
                    `${selectedKey.name} copied to ${String(destinations.length)} environment${destinations.length === 1 ? '' : 's'}.`,
                  );
                  setSelection(null);
                  warnCopied(result);
                },
                onError: (error) => {
                  const partial = error instanceof ApiError ? error.partialCopy : undefined;
                  if (partial !== undefined && warnCopied(partial).length > 0) {
                    // Reported on the matrix, so this editor gets out of its way.
                    setSelection((current) => (current === selection ? null : current));
                    return;
                  }
                  setMutationError({ owner: selection, message: matrixMutationError(error, 'copy') });
                },
              },
            );
          }}
        />
      )}

      {create === null ? null : (
        <MatrixKeyCreate
          folders={folderOptions}
          environments={environments}
          protectedEnvironmentIds={protectedEnvironmentIds}
          initialFolder={create.folder}
          existingKeyNames={keys.map((key) => key.name)}
          gitManaged={gitManaged}
          busy={createKey.isPending || initialize.isPending || writingOpening}
          mutationError={createError}
          onClose={() => {
            setCreateError(null);
            setCreate(null);
          }}
          onCreate={declareKey}
        />
      )}

      {!importOpen ? null : (
        <ImportWizard
          matrixRef={ref}
          // #451: a degraded column cannot be an import target, its reads are
          // denied or failed, so it never appears in the selectable set.
          environments={environments
            .filter((environment) => !degradedByEnvironment.has(environment.id))
            .map((environment) => ({
              id: environment.id,
              name: environment.name,
            }))}
          gitManaged={gitManaged}
          canDeclareKeys={!declarationsLocked}
          onClose={() => setImportOpen(false)}
        />
      )}

      {!manageOpen ? null : (
        <CatalogueManageDialog refData={ref} onClose={() => setManageOpen(false)} />
      )}

      {!cleanupOpen || foldersLocked ? null : (
        <FolderCleanupDialog
          proposals={proposeFolders(keys)}
          existingFolders={folderOptions}
          busy={moveKeys.isPending}
          envName={(id) => environments.find((environment) => environment.id === id)?.name ?? id}
          onApply={(moves) =>
            moveKeys.mutateAsync({
              moves,
              existingFolders: catalogueFolderPaths,
            })
          }
          onClose={() => setCleanupOpen(false)}
        />
      )}

      {scanBlock === null ? null : (
        <ScanBlockDialog
          title={scanBlock.title}
          intro={scanBlock.intro}
          findings={scanBlock.findings}
          onOverride={scanBlock.onOverride}
          // Only this block: an override that raised another must leave it up.
          onClose={() => setScanBlock((open) => (open === scanBlock ? null : open))}
        />
      )}

      {warn === undefined ? null : (
        <ScanWarnDialog
          key={warn.id}
          keyName={warn.keyName}
          items={warn.items}
          // By id: a late dismissal must not close the warning queued behind.
          onClose={() => setWarnings((open) => open.filter((other) => other.id !== warn.id))}
          onReclassify={
            declarationsLocked
              ? undefined
              : async () => {
                  await reclassify.mutateAsync({ key: warn.keyId, classification: 'secret' });
                  setWarnings((open) => open.filter((other) => other.keyId !== warn.keyId));
                  setTightened(`Reclassified ${warn.keyName} as secret. ${TIGHTEN_ADVISORY}`);
                }
          }
          onDismiss={async (item) => {
            const write = warn.kind === 'initial' ? initialize : stage;
            // Keeping writes the value again, so only while the cell still
            // holds the draft this warning was raised for.
            const held = warn.items.find((other) => other.environmentId === item.environmentId && other.value === item.value);
            if (held === undefined || (await currentDraftVersion(item.environmentId, warn.keyName)) !== held.version) {
              throw new ChangedValueError();
            }
            const staged = await write.mutateAsync({
              environment: item.environmentId,
              key: warn.keyName,
              value: item.value,
              acknowledgements:
                item.finding.acknowledgement === undefined
                  ? undefined
                  : [item.finding.acknowledgement],
            });
            // A re-fired finding belongs to the version just written.
            setWarnings((open) => open.map((other) => other.id !== warn.id ? other : {
              ...other,
              items: other.items.map((row) => row.environmentId === item.environmentId && row.value === item.value
                ? { ...row, version: staged.version_id }
                : row),
            }));
            return (staged.findings ?? []).map((finding) => ({
              environmentId: item.environmentId,
              environmentName: item.environmentName,
              value: item.value,
              finding,
            }));
          }}
        />
      )}

    </section>

      {historyOpen ? (
        <HistoryDrawer
          refData={ref}
          // #451: a degraded column is not selectable for history, its current
          // state is unreadable, so it never enters the drawer's environment set.
          environments={readableEnvironments}
          keys={keys}
          currentRevisions={revisionsByEnvironment}
          protectedEnvironmentIds={protectedEnvironmentIds}
          cellsByEnvironment={cellsByEnvironment}
          pendingByEnvironment={pendingCountByEnvironment}
          pendingByOthersByEnvironment={pendingByOthersByEnvironment}
          currentValuesByEnvironment={currentValuesByEnvironment}
          openerRef={historyOpener}
        />
      ) : null}

      {keyDetailId === undefined ? null : (
        <KeyDeclarationDetail
          refData={ref}
          keyId={keyDetailId}
          folders={folderOptions}
          environments={environments}
          impact={keyDetailImpact}
          impactReady={keyDetailImpactReady}
          openerRef={keyDetailOpener}
          // Only a read cell that says so refuses; while loading, offer nothing yet.
          // A failed read or an older server leaves the server to decide.
          canEditDeclaration={environmentRows.every(
            (row) =>
              row.readiness !== 'pending' &&
              row.values.data?.items.find((cell) => cell.key_id === keyDetailId)?.can_edit_declaration !== false,
          )}
        />
      )}
    </>
  );
}


/** The one tip on screen: opening a tip hides whichever other one is open. */
let shownTip: { readonly id: string; readonly hide: () => void } | null = null;
/** The tip whose anchor has keyboard focus: it returns when what replaced it closes. */
let focusedTip: { readonly id: string; readonly reopen: () => void; readonly dismiss: () => void } | null = null;
/** After Escape, hover opens nothing until the pointer really moves, so one resting under the closed tip does not open its neighbour's. */
let hoverSuppressed = false;
/**
 * A pointer passing over cells on its way elsewhere opens no tips. A fixed
 * delay, not `--dur`: that token is a transition length and is 0 under reduced
 * motion, which is when this is needed most.
 */
const TIP_HOVER_DELAY_MS = 300;

/**
 * A manual popover (`.matrix__key-tip`) anchored under an element: the key
 * column's name preview and a cell's full value share it. A manual popover,
 * because an auto one light-dismisses on a tap's own pointer events, before the
 * click. Outside press and Escape (from anywhere, so a hover-opened tip closes
 * too) close it. It is fixed, so any scroll or resize re-places it against the
 * anchor (focus scrolling a cell into view must not leave it behind) and it
 * closes once the anchor is no longer what is visible at its centre (scrolled
 * out, or under the sticky header or key column). Only one is open at a time;
 * it flips above the anchor and is clamped into the viewport. Leaving for the
 * tip itself keeps it open, so its text can be pointed at (WCAG 1.4.13): the
 * tip touches its anchor for that. A tip opened by keyboard focus comes back
 * when something that replaced it closes, or the anchor scrolls back into view,
 * for as long as the anchor keeps focus (Escape ends that).
 */
function useAnchoredTip(anchor: RefObject<HTMLElement | null>, eligible: () => boolean = () => true) {
  const tip = useRef<HTMLSpanElement>(null);
  const listeners = useRef<AbortController | null>(null);
  const watching = useRef<AbortController | null>(null);
  const dismissed = useRef(false);
  const timer = useRef<number | undefined>(undefined);
  const id = useId();
  // Read through a ref so a new closure each render does not re-bind everything.
  const eligibleRef = useRef(eligible);
  // Layout phase: a focus restored inside a commit must read this render's value.
  useLayoutEffect(() => {
    eligibleRef.current = eligible;
  });
  const isOpen = useCallback(() => tip.current?.matches(':popover-open') === true, []);
  const hide = useCallback(() => {
    listeners.current?.abort();
    listeners.current = null;
    window.clearTimeout(timer.current);
    if (shownTip?.id === id) shownTip = null;
    if (tip.current?.matches(':popover-open') === true) tip.current.hidePopover();
  }, [id]);
  // The part of the anchor the reader sees (null when none), checked at its middle.
  const visibleBox = useCallback(() => {
    const el = anchor.current;
    if (el === null) return null;
    const rect = el.getBoundingClientRect();
    // The client box: a classic scrollbar inside the well hides what it covers.
    const scroller = el.closest('.matrix__scroll');
    const outer = scroller?.getBoundingClientRect();
    const well =
      scroller === null || scroller === undefined || outer === undefined
        ? undefined
        : {
            left: outer.left + scroller.clientLeft,
            top: outer.top + scroller.clientTop,
            right: outer.left + scroller.clientLeft + scroller.clientWidth,
            bottom: outer.top + scroller.clientTop + scroller.clientHeight,
          };
    // The sticky key column and header cover the well's edge: only what is
    // clear of them counts as visible.
    const keyColumn = el.closest('tr')?.querySelector(':scope > th');
    const clearLeft = keyColumn === null || keyColumn === undefined || keyColumn.contains(el) ? 0 : keyColumn.getBoundingClientRect().right;
    // Only the header's cells are sticky (the thead box scrolls away), and so is
    // a group row's label once it has reached the header. The label's bar
    // overruns its key-column cell to the visible width, opaque, so it is the
    // bar's box that covers value cells, not the cell's.
    let clearTop = 0;
    if (el.closest('thead') === null) {
      const table = el.closest('table');
      clearTop = table?.querySelector('thead th')?.getBoundingClientRect().bottom ?? 0;
      const headerBottom = clearTop;
      for (const label of table?.querySelectorAll('tbody > tr.matrix__group-row > th') ?? []) {
        // Stuck is read off the cell, which pins a pixel into the header; the bar's top only meets it.
        const stuck = label.getBoundingClientRect().top <= headerBottom;
        const box = (label.querySelector('.matrix__group-row-inner') ?? label).getBoundingClientRect();
        if (!label.contains(el) && stuck && box.left < rect.right && box.right > Math.max(rect.left, clearLeft)) clearTop = Math.max(clearTop, box.bottom);
      }
    }
    const left = Math.max(rect.left, 0, well?.left ?? 0, clearLeft);
    const right = Math.min(rect.right, window.innerWidth, well?.right ?? window.innerWidth);
    const top = Math.max(rect.top, 0, well?.top ?? 0, clearTop);
    const bottom = Math.min(rect.bottom, window.innerHeight, well?.bottom ?? window.innerHeight);
    if (left >= right || top >= bottom) return null;
    const hit = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
    return hit !== null && (el.contains(hit) || tip.current?.contains(hit) === true) ? { left } : null;
  }, [anchor]);
  const place = useCallback(() => {
    const el = anchor.current;
    const popover = tip.current;
    const seen = visibleBox();
    // Resize and scroll re-place it: a link whose name now shows needs no tip.
    if (el === null || popover === null || seen === null || !eligibleRef.current()) return false;
    const rect = el.getBoundingClientRect();
    // Measured at the left edge, where the viewport cannot narrow it.
    popover.style.setProperty('--tip-x', '0px');
    popover.style.setProperty('--tip-y', `${rect.bottom}px`);
    popover.removeAttribute('data-cut');
    if (popover.scrollHeight > popover.clientHeight) popover.setAttribute('data-cut', '');
    const box = popover.getBoundingClientRect();
    // Beside the part that shows, not the part under the sticky column.
    popover.style.setProperty('--tip-x', `${Math.max(0, Math.min(seen.left, window.innerWidth - box.width))}px`);
    // Not enough room below: sit above, touching the anchor as it does below.
    if (rect.bottom + box.height > window.innerHeight && rect.top >= box.height) {
      popover.style.setProperty('--tip-y', `${rect.top - box.height}px`);
    }
    return true;
  }, [anchor, visibleBox]);
  const close = useCallback(() => {
    hide();
    if (focusedTip !== null && focusedTip.id !== id) focusedTip.reopen();
  }, [hide, id]);
  const open = useCallback(() => {
    const popover = tip.current;
    if (popover === null || popover.matches(':popover-open') || !eligibleRef.current() || visibleBox() === null) return;
    shownTip?.hide();
    shownTip = { id, hide };
    popover.showPopover();
    if (!place()) {
      hide();
      return;
    }
    listeners.current = new AbortController();
    const { signal } = listeners.current;
    const inside = (target: EventTarget | null) =>
      target instanceof Node && (anchor.current?.contains(target) === true || popover.contains(target));
    document.addEventListener('pointerdown', (event) => {
      if (!inside(event.target)) {
        dismissed.current = true;
        hide();
      }
    }, { signal });
    document.addEventListener('keydown', (event) => {
      if (event.key !== 'Escape') return;
      dismissed.current = true;
      focusedTip?.dismiss();
      if (!hoverSuppressed) {
        hoverSuppressed = true;
        document.addEventListener('pointermove', () => { hoverSuppressed = false; }, { once: true });
      }
      hide();
    }, { signal });
    const replace = () => {
      if (!place()) close();
    };
    document.addEventListener('scroll', replace, { signal, capture: true });
    window.addEventListener('resize', replace, { signal });
  }, [anchor, close, hide, id, place, visibleBox]);
  const reopen = useCallback(() => {
    if (!dismissed.current && shownTip === null && anchor.current?.matches(':focus-visible') === true) open();
  }, [anchor, open]);
  const focusOpen = useCallback(() => {
    dismissed.current = false;
    focusedTip = { id, reopen, dismiss: () => { dismissed.current = true; } };
    watching.current?.abort();
    watching.current = new AbortController();
    const { signal } = watching.current;
    document.addEventListener('scroll', reopen, { signal, capture: true });
    window.addEventListener('resize', reopen, { signal });
    open();
    // Focus a closing modal hands back lands before the modal is gone from
    // under the anchor, so the visibility check can fail once: try again.
    requestAnimationFrame(reopen);
  }, [id, open, reopen]);
  // A native listener, not React's onFocus: focus the platform restores when a
  // modal closes lands inside React's commit, where the synthetic event is lost.
  useEffect(() => {
    const el = anchor.current;
    if (el === null) return;
    const onFocus = () => {
      if (el.matches(':focus-visible')) focusOpen();
    };
    el.addEventListener('focus', onFocus);
    return () => el.removeEventListener('focus', onFocus);
  }, [anchor, focusOpen]);
  const blur = () => {
    watching.current?.abort();
    watching.current = null;
    if (focusedTip?.id === id) focusedTip = null;
    close();
  };
  // A tip clicked away is not coming back by itself.
  const dismiss = () => {
    dismissed.current = true;
    close();
  };
  const openOnHover = () => {
    if (hoverSuppressed) return;
    window.clearTimeout(timer.current);
    // Escape on another tip may land while this waits: it holds every hover off.
    timer.current = window.setTimeout(() => { if (!hoverSuppressed) open(); }, TIP_HOVER_DELAY_MS);
  };
  useEffect(() => () => {
    watching.current?.abort();
    if (focusedTip?.id === id) focusedTip = null;
    hide();
  }, [hide, id]);
  // Keyboard focus still asks for the tip, so a pointer passing off it keeps it.
  const focusHolds = () => anchor.current?.matches(':focus-visible') === true;
  const anchorLeave = (event: { relatedTarget: EventTarget | null }) => {
    if (focusHolds()) return;
    if (!(event.relatedTarget instanceof Node && tip.current?.contains(event.relatedTarget) === true)) close();
  };
  const tipLeave = (event: { relatedTarget: EventTarget | null }) => {
    if (focusHolds()) return;
    if (!(event.relatedTarget instanceof Node && anchor.current?.contains(event.relatedTarget) === true)) close();
  };
  // A render can make the anchor ineligible (a key column widened to show names).
  useLayoutEffect(() => {
    if (isOpen() && !eligibleRef.current()) close();
  });
  const cancelHover = () => window.clearTimeout(timer.current);
  return { tip, isOpen, open, openOnHover, cancelHover, blur, close, dismiss, anchorLeave, tipLeave };
}

/**
 * The key cell's link, plus the name preview for the icon-only phone
 * column: a popover anchored to the icon, shown on mouse or pen hover (after a short
 * delay), on keyboard focus, or by a first tap on a touch or pen pointer (a second tap, now
 * that it is open, proceeds to the declaration detail as any other click
 * would). Screen readers and keyboard users never see this detour: the
 * link's accessible name is unchanged, and `event.detail` is 0 for a
 * keyboard-triggered click, so Enter always activates it directly.
 *
 * With the name shown (above the phone breakpoint, or a key column widened
 * past icon-only) the popover never opens and a click navigates.
 */
function MatrixKeyLink({
  keyRecord,
  to,
  iconOnly,
  onOpen,
}: {
  keyRecord: MatrixKey;
  to: string;
  iconOnly: boolean;
  onOpen: (anchor: HTMLAnchorElement) => void;
}) {
  const link = useRef<HTMLAnchorElement>(null);
  // The pointer that started the click: not every engine delivers click as a PointerEvent.
  const pressedBy = useRef('');
  const { tip, isOpen: tipOpen, open: openTip, openOnHover, cancelHover, blur, close: closeTip, anchorLeave, tipLeave } = useAnchoredTip(link, () => iconOnly);

  return (
    <>
      <Link
        ref={link}
        className="matrix__key mono"
        aria-label={`Declaration of ${keyRecord.name}${keyRecord.classification === 'secret' ? ', secret' : ''}`}
        to={to}
        // A mouse or pen can hover; a tap's compatibility mouse events are not a
        // hover, which would open the preview that the first tap opens itself.
        onPointerEnter={(event: PointerEvent<HTMLAnchorElement>) => {
          pressedBy.current = '';
          if (event.pointerType !== 'touch') openOnHover();
        }}
        onPointerDown={(event: PointerEvent<HTMLAnchorElement>) => {
          pressedBy.current = event.pointerType;
          // A pen enters before it presses: a press held past the hover delay
          // must not open the name, or this tap's click would navigate.
          cancelHover();
        }}
        onPointerLeave={(event: PointerEvent<HTMLAnchorElement>) => {
          // Touch can synthesize mouseleave after opening the first-tap
          // preview, and a pen that cannot hover leaves before its tap's click:
          // only a hover's exit dismisses it here.
          if (event.pointerType !== 'touch' && pressedBy.current !== 'pen') anchorLeave(event);
        }}
        onBlur={blur}
        onClick={(event: MouseEvent<HTMLAnchorElement>) => {
          // Only a touch's first tap opens the preview; a mouse click navigates.
          const mouse = pressedBy.current === 'mouse';
          pressedBy.current = '';
          if (iconOnly && event.detail > 0 && !mouse && !tipOpen()) {
            event.preventDefault();
            openTip();
            return;
          }
          closeTip();
          onOpen(event.currentTarget);
        }}
      >
        {keyRecord.classification === 'secret' ? (
          <><Glyph name="lock" /> </>
        ) : (
          <><Glyph name="config" className="matrix__key-glyph--config" /> </>
        )}
        <span className={iconOnly ? 'matrix__key-name visually-hidden' : 'matrix__key-name'}>{keyRecord.name}</span>
      </Link>
      <span ref={tip} popover="manual" className="matrix__key-tip" aria-hidden="true" onPointerLeave={tipLeave}>
        {keyRecord.name}
      </span>
    </>
  );
}

/** The linked-keys glyph and its gap in a key row, in mono characters (`--matrix-icon` plus a gap). */
const LINKED_MARK_CHARS = 3;
/** The deprecation badge (word and padding) in a key row, in mono characters. */
const DEPRECATED_MARK_CHARS = 11;
/** A phone key column at least this wide shows key names: twice `--touch` (44px, tokens.css), the icon-only width. */
const KEY_NAME_WIDTH = 88;
/** Pointer travel under this many pixels is a tap on the handle, not a drag (a finger wobbles more). */
const TAP_SLOP = { touch: 10, other: 4 };
/** One arrow-key press on a focused handle, in pixels. */
const KEY_STEP = 16;

/**
 * A column's resize handle on its header cell's trailing edge: drag it
 * (mouse, pen or touch), or focus it and press the arrow keys; a tap or Enter
 * is the column's `onTap`, the single-pointer way to widen it (WCAG 2.5.7). Matrix-only (DESIGN.md, Column resize).
 * Its range is 0 to the matrix well's width, the most a column can usefully take.
 * Reports the header cell's new width or the tap; the matrix decides how
 * either applies to its column.
 */
function ColumnResizer({ label, onResize, onTap }: { label: string; onResize: (width: number) => void; onTap: () => void }) {
  const handle = useRef<HTMLSpanElement>(null);
  const drag = useRef<{ x: number; width: number; slop: number; moved: boolean } | null>(null);
  const [now, setNow] = useState(0);
  const [max, setMax] = useState(0);
  const cellWidth = () => handle.current?.parentElement?.getBoundingClientRect().width ?? 0;
  // Every reported width stays in the separator's range, 0 to the well's width.
  const resize = (width: number) => {
    onResize(Math.max(0, Math.min(width, handle.current?.closest('.matrix__scroll')?.clientWidth ?? width)));
  };
  // The separator's value is the column's rendered width, whatever set it.
  useEffect(() => {
    const cell = handle.current?.parentElement;
    if (cell === null || cell === undefined) return;
    const well = cell.closest('.matrix__scroll');
    const observer = new ResizeObserver(() => {
      setNow(Math.round(cell.getBoundingClientRect().width));
      setMax(well?.clientWidth ?? 0);
    });
    observer.observe(cell);
    if (well !== null) observer.observe(well);
    return () => observer.disconnect();
  }, []);
  const end = () => {
    drag.current = null;
  };
  return (
    <span
      ref={handle}
      role="separator"
      aria-orientation="vertical"
      aria-label={`Resize ${label} column`}
      aria-valuenow={now}
      aria-valuemin={0}
      aria-valuemax={Math.max(now, max)}
      tabIndex={0}
      className="matrix__resizer"
      onPointerDown={(event: PointerEvent<HTMLSpanElement>) => {
        if (!event.isPrimary || event.button !== 0) return;
        event.preventDefault();
        event.currentTarget.setPointerCapture(event.pointerId);
        drag.current = { x: event.clientX, width: cellWidth(), slop: event.pointerType === 'touch' ? TAP_SLOP.touch : TAP_SLOP.other, moved: false };
      }}
      onPointerMove={(event: PointerEvent<HTMLSpanElement>) => {
        const start = drag.current;
        if (start === null) return;
        const dx = event.clientX - start.x;
        if (!start.moved && Math.abs(dx) < start.slop) return;
        start.moved = true;
        resize(start.width + dx);
      }}
      onPointerUp={() => {
        if (drag.current?.moved === false) onTap();
        end();
      }}
      onPointerCancel={end}
      onLostPointerCapture={end}
      onKeyDown={(event) => {
        if (event.key === 'Enter') {
          event.preventDefault();
          onTap();
          return;
        }
        const step = event.key === 'ArrowRight' ? KEY_STEP : event.key === 'ArrowLeft' ? -KEY_STEP : 0;
        if (step === 0) return;
        event.preventDefault();
        resize(cellWidth() + step);
      }}
    />
  );
}

/** What a matrix cell shows, shared by the cell and the column sizer. */
function cellState(
  cell: ValueCell | undefined,
  keyRecord: MatrixKey,
  problems: readonly { readonly kind: string }[],
): { state: string; stateGlyph: GlyphName | null; stateClass: string; full?: string } {
  // A live value plus a staged clear is also "required-absent" (the problem is
  // what publish would leave), but the cell still HOLDS its value today: show
  // it, keep the problem mark, and let the draft dot say a clear is staged.
  const requiredAbsent = problems.some((problem) => problem.kind === 'required-absent');
  if (requiredAbsent && cell?.set !== true) {
    return { state: 'required · absent', stateGlyph: 'alert', stateClass: 'matrix-cell--problem' };
  }
  // A live value under a staged clear keeps its presentation (below) even when
  // a validation problem rides the same cell.
  if (!(requiredAbsent && cell?.set === true) && problems.some((problem) => problem.kind === 'validation')) {
    // Name the offending value, not just the fact of one. Reading a column of
    // "value problem" tells you where to click; reading `cross ten` tells you
    // what happened. `offendingValue` is absent for anything the caller may not
    // read, so a secret stays a secret in its own failure.
    const flat = flatValue(cell, keyRecord);
    return {
      state: offendingValue(cell, keyRecord) ?? 'value problem',
      stateGlyph: 'cross',
      stateClass: 'matrix-cell--problem',
      ...(flat === null ? {} : { full: flat }),
    };
  }
  // One decision for the mask and the tip: secret if the key or the cell says so.
  if (cell?.set === true && isSecret(cell, keyRecord)) {
    return requiredAbsent
      ? { state: '••••••••', stateGlyph: 'alert', stateClass: 'matrix-cell--problem' }
      : { state: '••••••••', stateGlyph: null, stateClass: 'matrix-cell--secret' };
  }
  if (cell?.set === true) {
    const shown = { state: cell.value ?? 'set', ...(cell.value === undefined ? {} : { full: cell.value }) };
    return requiredAbsent
      ? { ...shown, stateGlyph: 'alert', stateClass: 'matrix-cell--problem' }
      : { ...shown, stateGlyph: null, stateClass: 'matrix-cell--set' };
  }
  return { state: '· absent', stateGlyph: null, stateClass: 'matrix-cell--absent' };
}

function MatrixCell({
  cell,
  keyRecord,
  environment,
  signal,
  draft,
  problems,
  personal,
  onOpen,
}: {
  cell: ValueCell | undefined;
  keyRecord: MatrixKey;
  environment: Environment;
  signal: MatrixSignalCell | undefined;
  draft: MatrixPendingDraft | undefined;
  problems: readonly { readonly kind: string; readonly message: string }[];
  /** Personal values for this cell: counts for a `manage-members` holder, otherwise the caller's own state. */
  personal?: PersonalMark | undefined;
  onOpen: () => void;
}) {
  const invalidDraft = draft?.advisory?.valid === false;
  const validationDeferred = draft?.advisory?.validation_deferred === true;
  const validationProblem = problems.find((problem) => problem.kind === 'validation');
  const { state, stateGlyph, stateClass, full } = cellState(cell, keyRecord, problems);
  // env-matrix 31 fixes the changed/draft vocabulary to bare marks, not
  // sentences: a set cell carries a delta mark when it changed since publish
  // and a draft dot when it holds an unpublished edit. The revision and the
  // set/clear sense move to the mark's tooltip and the accessible label, off
  // the row.
  const draftSense =
    signal?.pending === undefined
      ? null
      : signal.pending.operation === 'unset'
        ? 'clear'
        : 'set';
  // r1 is the first publish: "changed in r1" only says the value exists, so
  // it carries no mark and no words.
  const changedRevision = signal?.changed_in_revision === 1n ? undefined : signal?.changed_in_revision;
  const otherDraft = signal?.pending_by_others === true;
  const signalWords = [
    draftSense === null ? null : `unpublished draft ${draftSense}`,
    changedRevision === undefined ? null : `changed in r${String(changedRevision)}`,
    otherDraft ? 'another editor has a draft here' : null,
    invalidDraft ? 'your draft is invalid' : null,
    validationDeferred ? 'template schema validated at fetch' : null,
    personal?.words ?? null,
  ].filter((word): word is string => word !== null);
  const label = `${keyRecord.name} in ${environment.name}: ${stateGlyph === null ? '' : 'problem, '}${full ?? state}${signalWords.length === 0 ? '' : `, ${signalWords.join(', ')}`}`;

  const button = useRef<HTMLButtonElement>(null);
  const valueEl = useRef<HTMLSpanElement>(null);
  // The tip is for what the cell does not show in full: text cut in code (a
  // long offending value) or clipped by the column.
  const clipped = () => {
    const value = valueEl.current;
    return full !== undefined && value !== null && (full !== state || value.scrollWidth > value.clientWidth);
  };
  // Keyboard focus shows it, including focus returned by closing the editor
  // with the keyboard (the reader is back on the cell and sees its value, as on
  // Tab). Focus restored by a key press counts as keyboard focus (Escape
  // closes the editor either way). See the hook's native listener.
  const { tip, openOnHover, blur, close, dismiss, anchorLeave, tipLeave } = useAnchoredTip(button, clipped);

  return (
    <>
      <button
        ref={button}
        type="button"
        className={`matrix-cell ${stateClass}`}
        aria-label={label}
        // A tap fires compatibility mouse events too, so only a mouse or pen hovers.
        onPointerEnter={(event) => { if (event.pointerType !== 'touch') openOnHover(); }}
        onPointerLeave={anchorLeave}
        onClick={() => {
          close();
          onOpen();
        }}
        onBlur={blur}
      >
        <span className="matrix-cell__value" ref={valueEl}>
          {stateGlyph === null ? null : <><Glyph name={stateGlyph} /> </>}
          {state}
        </span>
        {personal === undefined ? null : <span className="matrix-cell__personal" aria-hidden="true">{personal.text}</span>}
        {draftSense === null ? null : <span className="visually-hidden">draft</span>}
        {changedRevision === undefined ? null : (
          <span
            className="matrix-cell__delta"
            aria-hidden="true"
            title={`changed in r${String(changedRevision)}`}
          >
            <Glyph name="history" />
          </span>
        )}
        {draftSense === null ? null : (
          <span
            className="matrix-cell__draft"
            aria-hidden="true"
            title={`unpublished draft, ${draftSense}`}
          >
            <Glyph name="own-draft" />
          </span>
        )}
        {invalidDraft ? <span className="matrix-cell__error" title="Your draft is invalid" aria-hidden="true"><Glyph name="alert" /></span> : null}
        {otherDraft ? (
          <span
            className="matrix-cell__other"
            aria-hidden="true"
            title="another editor has a draft here"
          >
            <Glyph name="draft" />
          </span>
        ) : null}
        {stateClass === 'matrix-cell--problem' || cell?.can_edit === false ? null : <Glyph name="edit" className="matrix-cell__edit" />}
      </button>
      {full === undefined ? null : (
        <span ref={tip} popover="manual" className="matrix__key-tip matrix__key-tip--value" aria-hidden="true" onPointerLeave={tipLeave} onClick={dismiss}>
          {full}
        </span>
      )}
      {validationProblem === undefined ? null : (
        <span className="matrix-cell__error">{validationProblem.message}</span>
      )}
      {validationDeferred ? <span>Validated at fetch</span> : null}
    </>
  );
}

/**
 * MatrixLegend says what the cell vocabulary means.
 *
 * The matrix is dense on purpose, and density is bought with abbreviation: `·`,
 * `••••••••`, the delta and the cross are all shorter than the sentences they
 * replace. That trade is only honest if the expansion is one gesture away on
 * the surface itself, a reader who has to leave to find out what a glyph means
 * has been handed a puzzle, not a table.
 *
 * A `<details>`, like the environment chooser beside it: the platform already
 * owns the disclosure, the escape key and the accessible name.
 */
function MatrixLegend() {
  return (
    <details className="matrix__legend">
      <summary
        className="btn btn--icon matrix__legend-toggle"
        aria-label="what the cells mean"
        title="what the cells mean"
      >
        <Glyph name="question" />
      </summary>
      <div className="matrix__legend-body">
        <dl>
          <dt className="mono">value</dt>
          <dd>set in that environment: nothing inherits</dd>
          <dt className="mono">••••••••</dt>
          <dd>a secret is set; <Glyph name="lock" label="lock" /> marks the key. Open the cell to reveal it, if permitted</dd>
          <dt className="mono">· absent</dt>
          <dd>not set here, so nothing is delivered</dd>
          <dt className="mono"><Glyph name="alert" label="alert" /> required ·&nbsp;absent</dt>
          <dd>required in this environment and absent: publish is blocked</dd>
          <dt className="mono"><Glyph name="cross" label="cross" /> value</dt>
          <dd>the value is set but fails its declaration</dd>
          <dt className="mono"><Glyph name="history" label="changed" /></dt>
          <dd>changed since the last publish</dd>
          <dt className="mono"><Glyph name="own-draft" label="draft dot" /></dt>
          <dd>an unpublished draft of your own</dd>
          <dt className="mono"><Glyph name="draft" label="another editor's draft" /></dt>
          <dd>another editor has a draft here</dd>
          <dt className="mono">personal</dt>
          <dd>your own value replaces the shared one when you run a program; <span className="mono">· missing</span>, <span className="mono">· removed</span> or <span className="mono">· suspended</span> say why it does not</dd>
          <dt className="mono">3 personal</dt>
          <dd>for whoever manages members: how many members have their own value here</dd>
          <dt className="mono">personal · 11/14</dt>
          <dd>a personal value is required: how many of the people who can read and reveal here hold one</dd>
        </dl>
        <p>Choose any cell to inspect or edit it.</p>
      </div>
    </details>
  );
}

/** How much of a rejected value a cell shows before the CSS ellipsis takes over. */
const OFFENDING_VALUE_CHARS = 42;

function flatValue(cell: ValueCell | undefined, keyRecord: MatrixKey): string | null {
  if (isSecret(cell, keyRecord)) return null;
  const value = cell?.value;
  if (value === undefined || value === '') return null;
  const flat = value.replace(/\s+/g, ' ').trim();
  return flat === '' ? null : flat;
}

/**
 * offendingValue is the rejected value as a cell may print it, or null when the
 * cell must not print one.
 *
 * A secret never qualifies, whatever the wire happens to be carrying: the
 * matrix is not a disclosure surface, and a validation failure is not a reason
 * to become one. JSON is collapsed onto one line first, because a pretty-printed
 * object in a table row is a column of whitespace.
 */
function offendingValue(cell: ValueCell | undefined, keyRecord: MatrixKey): string | null {
  const flat = flatValue(cell, keyRecord);
  if (flat === null) return null;
  return flat.length > OFFENDING_VALUE_CHARS
    ? `${flat.slice(0, OFFENDING_VALUE_CHARS)}…`
    : flat;
}

function cellID(keyId: string, environmentId: string): string {
  return `${keyId}/${environmentId}`;
}

function matrixPresence(key: MatrixKey): MatrixPresence {
  const presence = key.presence.required_in;
  if (presence.mode === 'all') return { mode: 'all' };
  if (presence.mode === 'none') return { mode: 'none' };
  return { mode: 'explicit', environmentIds: presence.environment_ids ?? [] };
}

function displayGroupID(key: MatrixKey): string {
  return `folder:${key.folder_path}`;
}

function displayGroups(keys: readonly MatrixKey[]): readonly DisplayGroup[] {
  const result = new Map<string, MatrixKey[]>();
  for (const key of keys) {
    const id = displayGroupID(key);
    const entries = result.get(id) ?? [];
    entries.push(key);
    result.set(id, entries);
  }
  return [...result].map(([id, members]) => ({
    id,
    name: members[0]?.folder_path || 'No folder',
    keys: members,
  }));
}

function groupDOMID(groupId: string): string {
  return `matrix-group-${groupId.replace(/[^A-Za-z0-9_-]/g, '-')}`;
}

function requiredLabel(key: MatrixKey, environments: readonly Environment[]): string {
  const required = environments.filter((environment) =>
    requiredInEnvironment(matrixPresence(key), environment.id),
  );
  // env-matrix 31 keeps the required marker terse and inline beside the key, 
  // `req` when it is required everywhere, `req · <envs>` when only in some.
  if (required.length === 0) return '';
  if (required.length === environments.length) return 'req';
  return `req · ${required.map((environment) => environment.name).join(', ')}`;
}

function CopyReport({ outcome, text, onShown, onDismiss }: {
  readonly outcome: CopyOutcome;
  readonly text: string;
  readonly onShown: () => void;
  readonly onDismiss: () => void;
}) {
  // Read at mount: marking it announced must not strip the role just added.
  const [quiet] = useState(outcome.announced);
  const shown = useRef(onShown);
  useEffect(() => {
    if (!quiet) shown.current();
  }, [quiet]);
  return (
    <Alert
      tone={outcome.failed ? 'danger' : 'warn'}
      quiet={quiet}
      action={
        <Button type="button" variant="quiet" onClick={onDismiss}>
          Dismiss<span className="visually-hidden"> copy report for {outcome.key}</span>
        </Button>
      }
    >
      {text}
    </Alert>
  );
}
