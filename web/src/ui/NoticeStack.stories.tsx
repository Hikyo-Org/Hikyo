import type { Meta, StoryObj } from '@storybook/react-vite';
import { useState } from 'react';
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
  canvasElement.querySelector<HTMLElement>(`[data-notice-mirror][role="${role}"]`);


function RaiseNotices() {
  const [raised, setRaised] = useState<readonly ('warn' | 'danger')[]>([]);
  return (
    <>
      <Button type="button" onClick={() => setRaised([...raised, raised.length === 0 ? 'warn' : 'danger'])}>Raise notice</Button>
      <NoticeStack label="Notices" count={1 + raised.length}>
        <Alert tone="info">Definitions come from Git.</Alert>
        {raised.map((tone) => (tone === 'warn' ? <Alert key={tone} tone="warn">Live refresh failed.</Alert> : <Alert key={tone} tone="danger">Publish refused.</Alert>))}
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
    await expect(mirror(canvasElement, 'status')).toHaveTextContent('');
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
