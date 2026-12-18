import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent } from 'storybook/test';

import { Alert } from './Alert.tsx';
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
