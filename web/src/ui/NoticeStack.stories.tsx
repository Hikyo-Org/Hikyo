import type { Meta, StoryObj } from '@storybook/react-vite';
import { useEffect, useRef, useState } from 'react';
import { expect, userEvent, waitFor } from 'storybook/test';

import { Alert } from './Alert.tsx';
import { Button } from './Button.tsx';
import { NoticeStack } from './NoticeStack.tsx';

const meta = {
  title: 'Design system/NoticeStack',
  id: 'ui-notice-stack',
  component: NoticeStack,
  tags: ['ai-generated'],
  args: {
    label: 'Notices',
    count: 2,
    children: (
      <>
        <Alert tone="info">Definitions come from Git.</Alert>
        <Alert tone="warn">Live refresh failed; retrying.</Alert>
      </>
    ),
  },
} satisfies Meta<typeof NoticeStack>;

export default meta;
type Story = StoryObj<typeof meta>;

// A desktop window keeps the notices in flow, no toggle.
export const InFlowOnDesktop: Story = {
  globals: { viewport: { value: 'desktop1024', isRotated: false } },
  play: async ({ canvas }) => {
    await expect(canvas.queryByRole('button', { name: /^Notices/ })).toBeNull();
    await expect(canvas.getByText('Definitions come from Git.')).toBeVisible();
  },
};

// A short viewport (200% zoom, landscape) collapses them; the toggle's name carries the count and
// aria-expanded carries the state.
export const CollapsedWhenShort: Story = {
  parameters: { viewport: { options: { zoom200: { name: 'Zoom 200% (640x400)', styles: { width: '640px', height: '400px' }, type: 'desktop' } } } },
  globals: { viewport: { value: 'zoom200', isRotated: false } },
  play: async ({ canvas }) => {
    const toggle = canvas.getByRole('button', { name: 'Notices (2)' });
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await expect(canvas.getByText('Definitions come from Git.')).not.toBeVisible();
    await userEvent.click(toggle);
    await expect(toggle).toHaveAttribute('aria-expanded', 'true');
    await expect(canvas.getByText('Definitions come from Git.')).toBeVisible();
  },
};

const mirror = (canvasElement: HTMLElement, role: 'status' | 'alert') =>
  canvasElement.querySelector<HTMLElement>(`[data-notice-mirror="${role === 'status' ? 'polite' : 'assertive'}"]`);


function RaiseNotices() {
  const [raised, setRaised] = useState<readonly { id: number; tone: 'warn' | 'danger' }[]>([]);
  const nextId = useRef(0);
  return (
    <>
      <Button type="button" onClick={() => {
        nextId.current += 1;
        setRaised([...raised, { id: nextId.current, tone: raised.length === 0 ? 'warn' : 'danger' }]);
      }}>Raise notice</Button>
      <NoticeStack label="Notices" count={1 + raised.length}>
        <Alert tone="info">Definitions come from Git.</Alert>
        {raised.map(({ id, tone }) => (tone === 'warn' ? <Alert key={id} tone="warn">Live refresh failed.</Alert> : <Alert key={id} tone="danger">Publish refused.</Alert>))}
      </NoticeStack>
    </>
  );
}

// A notice raised while the stack is collapsed is hidden from assistive tech, so it is mirrored into
// a visually hidden live region; once the stack is open the notice announces itself and the mirror is empty.
export const RaisedWhileCollapsed: Story = {
  parameters: { viewport: { options: { zoom200: { name: 'Zoom 200% (640x400)', styles: { width: '640px', height: '400px' }, type: 'desktop' } } } },
  globals: { viewport: { value: 'zoom200', isRotated: false } },
  render: () => <RaiseNotices />,
  play: async ({ canvas, canvasElement }) => {
    const toggle = canvas.getByRole('button', { name: 'Notices (1)' });
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    // Present at mount and never shown: announced once (PresentAtMountWhileCollapsedIsAnnounced).
    await waitFor(() => expect(mirror(canvasElement, 'status')).toHaveTextContent('Definitions come from Git.'));
    await userEvent.click(canvas.getByRole('button', { name: 'Raise notice' }));
    await waitFor(() => expect(mirror(canvasElement, 'status')).toHaveTextContent('Live refresh failed.'));
    // Only the new notice, not the ones already there.
    await expect(mirror(canvasElement, 'status')).not.toHaveTextContent('Definitions come from Git.');
    await userEvent.click(canvas.getByRole('button', { name: 'Raise notice' }));
    await waitFor(() => expect(mirror(canvasElement, 'alert')).toHaveTextContent('Publish refused.'));
    // Open: the notices announce themselves, so the mirror goes quiet (no double announcement).
    await userEvent.click(canvas.getByRole('button', { name: 'Notices (3)' }));
    await waitFor(() => expect(mirror(canvasElement, 'status')).toHaveTextContent(''));
    await expect(mirror(canvasElement, 'alert')).toHaveTextContent('');
    await expect(canvas.getByText('Publish refused.')).toBeVisible();
  },
};

function ToggledNotice({ baseline }: { baseline: boolean }) {
  const [refreshFailed, setRefreshFailed] = useState(false);
  return (
    <>
      <Button type="button" onClick={() => setRefreshFailed(!refreshFailed)}>Toggle refresh notice</Button>
      <NoticeStack label="Notices" count={(baseline ? 1 : 0) + (refreshFailed ? 1 : 0)}>
        {baseline ? <Alert tone="info">Definitions come from Git.</Alert> : null}
        {refreshFailed ? <Alert tone="warn">Live refresh failed.</Alert> : null}
      </NoticeStack>
    </>
  );
}

// A notice that leaves and comes back with the same text is news again: the mirror clears when it
// goes and announces it once more when it returns.
export const ReappearingNoticeIsAnnouncedAgain: Story = {
  parameters: { viewport: { options: { zoom200: { name: 'Zoom 200% (640x400)', styles: { width: '640px', height: '400px' }, type: 'desktop' } } } },
  globals: { viewport: { value: 'zoom200', isRotated: false } },
  render: () => <ToggledNotice baseline />,
  play: async ({ canvas, canvasElement }) => {
    const toggle = canvas.getByRole('button', { name: 'Toggle refresh notice' });
    await userEvent.click(toggle);
    await waitFor(() => expect(mirror(canvasElement, 'status')).toHaveTextContent('Live refresh failed.'));
    await userEvent.click(toggle);
    await waitFor(() => expect(mirror(canvasElement, 'status')).toHaveTextContent(''));
    await userEvent.click(toggle);
    await waitFor(() => expect(mirror(canvasElement, 'status')).toHaveTextContent('Live refresh failed.'));
  },
};

// Started empty and open (a tall phone), a notice appears and the stack is then collapsed: what was
// already shown while open is not announced again.
export const CollapsingAfterEmptyStartDoesNotReannounce: Story = {
  globals: { viewport: { value: 'phone', isRotated: false } },
  render: () => <ToggledNotice baseline={false} />,
  play: async ({ canvas, canvasElement }) => {
    await userEvent.click(canvas.getByRole('button', { name: 'Toggle refresh notice' }));
    const toggle = await canvas.findByRole('button', { name: 'Notices (1)' });
    await expect(toggle).toHaveAttribute('aria-expanded', 'true');
    await expect(mirror(canvasElement, 'status')).toHaveTextContent('');
    await userEvent.click(toggle);
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await expect(mirror(canvasElement, 'status')).toHaveTextContent('');
    await expect(mirror(canvasElement, 'alert')).toHaveTextContent('');
  },
};

// The viewport can shrink after mount (browser zoom to 200%): the default follows it until the user
// opens or closes the stack, and then their choice stays. The story drives a fake height query.
const heightQuery = { short: false, lists: new Map<string, MediaQueryList>() };
const setShort = (short: boolean) => {
  heightQuery.short = short;
  for (const list of heightQuery.lists.values()) list.dispatchEvent(new Event('change'));
};

const installHeightQuery = () => {
  const real = window.matchMedia.bind(window);
  heightQuery.short = false;
  heightQuery.lists.clear();
  window.matchMedia = (query: string) => {
    if (!query.includes('max-height')) return real(query);
    const cached = heightQuery.lists.get(query);
    if (cached !== undefined) return cached;
    const list = Object.defineProperty(real(query), 'matches', { get: () => heightQuery.short });
    heightQuery.lists.set(query, list);
    return list;
  };
  return () => {
    window.matchMedia = real;
  };
};

export const FollowsViewportUntilChosen: Story = {
  beforeEach: installHeightQuery,
  globals: { viewport: { value: 'desktop1024', isRotated: false } },
  render: () => <ToggledNotice baseline />,
  play: async ({ canvas }) => {
    // Tall: in flow, no toggle.
    await expect(canvas.queryByRole('button', { name: /^Notices/ })).toBeNull();
    await expect(canvas.getByText('Definitions come from Git.')).toBeVisible();
    // Zoomed to 200% after mount: it collapses by itself.
    setShort(true);
    const toggle = await canvas.findByRole('button', { name: 'Notices (1)' });
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    // The user opens it: the choice holds across later viewport changes.
    await userEvent.click(toggle);
    await expect(toggle).toHaveAttribute('aria-expanded', 'true');
    setShort(false);
    setShort(true);
    await waitFor(() => expect(canvas.getByRole('button', { name: 'Notices (1)' })).toHaveAttribute('aria-expanded', 'true'));
  },
};

const mounts = { count: 0 };
function CountedNotice() {
  const [taps, setTaps] = useState(0);
  useEffect(() => {
    mounts.count += 1;
  }, []);
  return <Alert tone="warn"><Button type="button" onClick={() => setTaps(taps + 1)}>Taps: {taps}</Button></Alert>;
}

// Crossing the height breakpoint keeps the tree shape, so a notice stays mounted: its state survives and
// the mirror does not announce it again.
export const NoticeSurvivesBreakpointChange: Story = {
  beforeEach: () => {
    mounts.count = 0;
    return installHeightQuery();
  },
  globals: { viewport: { value: 'desktop1024', isRotated: false } },
  render: () => (
    <NoticeStack label="Notices" count={1}>
      <CountedNotice />
    </NoticeStack>
  ),
  play: async ({ canvas, canvasElement }) => {
    await userEvent.click(canvas.getByRole('button', { name: /^Taps:/ }));
    await expect(canvas.getByRole('button', { name: 'Taps: 1' })).toBeVisible();
    setShort(true);
    await canvas.findByRole('button', { name: 'Notices (1)' });
    await userEvent.click(canvas.getByRole('button', { name: 'Notices (1)' }));
    await expect(canvas.getByRole('button', { name: 'Taps: 1' })).toBeVisible();
    setShort(false);
    await waitFor(() => expect(canvas.queryByRole('button', { name: 'Notices (1)' })).toBeNull());
    await expect(canvas.getByRole('button', { name: 'Taps: 1' })).toBeVisible();
    await expect(mounts.count).toBe(1);
    await expect(canvasElement.querySelector('[data-notice-mirror]')).toBeNull();
  },
};

// A warning already present on load, with the stack starting collapsed (a short viewport), was never
// shown: the live region announces it instead of leaving only the count in the toggle's name.
export const PresentAtMountWhileCollapsedIsAnnounced: Story = {
  parameters: { viewport: { options: { zoom200: { name: 'Zoom 200% (640x400)', styles: { width: '640px', height: '400px' }, type: 'desktop' } } } },
  globals: { viewport: { value: 'zoom200', isRotated: false } },
  render: () => (
    <NoticeStack label="Notices" count={1}>
      <Alert tone="warn">Verify root escrow.</Alert>
    </NoticeStack>
  ),
  play: async ({ canvas, canvasElement }) => {
    await expect(canvas.getByRole('button', { name: 'Notices (1)' })).toHaveAttribute('aria-expanded', 'false');
    await waitFor(() => expect(mirror(canvasElement, 'status')).toHaveTextContent('Verify root escrow.'));
  },
};

// The mirror is a live region without a role, so it adds no status or alert element to the page:
// anything counting roles (the shell's diagnostics region, a lone alert) sees only the notices.
export const MirrorAddsNoRole: Story = {
  parameters: { viewport: { options: { zoom200: { name: 'Zoom 200% (640x400)', styles: { width: '640px', height: '400px' }, type: 'desktop' } } } },
  globals: { viewport: { value: 'zoom200', isRotated: false } },
  render: () => (
    <NoticeStack label="Notices" count={2}>
      <Alert tone="info">Definitions come from Git.</Alert>
      <Alert tone="warn">Verify root escrow.</Alert>
    </NoticeStack>
  ),
  play: async ({ canvas, canvasElement }) => {
    await waitFor(() => expect(mirror(canvasElement, 'status')).toHaveTextContent('Verify root escrow.'));
    await userEvent.click(canvas.getByRole('button', { name: 'Notices (2)' }));
    // Two notices, so exactly two status elements, and no alert at all.
    await expect(canvas.getAllByRole('status')).toHaveLength(2);
    await expect(canvas.queryAllByRole('alert')).toHaveLength(0);
    await expect(canvasElement.querySelectorAll('[data-notice-mirror][role]')).toHaveLength(0);
  },
};
