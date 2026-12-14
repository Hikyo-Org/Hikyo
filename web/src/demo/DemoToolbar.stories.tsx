import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect } from 'storybook/test';

import { DemoToolbar } from './DemoToolbar.tsx';

const meta = {
  title: 'Features/Demo/DemoToolbar',
  id: 'demo-demotoolbar',
  component: DemoToolbar,
  tags: ['ai-generated'],
} satisfies Meta<typeof DemoToolbar>;

export default meta;
type Story = StoryObj<typeof meta>;

// The install link is a control-shaped link, so it keeps the touch floor.
export const InstallLink: Story = {
  play: async ({ canvas }) => {
    const link = canvas.getByRole('link', { name: 'Install Hikyo (opens in a new tab)' });
    await expect(link).toHaveAttribute('href', 'https://hikyo.app/docs/installation/');
    await expect(link).toHaveClass('btn');
  },
};
