import type { Meta, StoryObj } from '@storybook/react-vite';
import { zRetentionHealth } from '@hikyo/zod';
import { useState } from 'react';
import { expect, userEvent, waitFor } from 'storybook/test';

import { Button } from '../ui/Button.tsx';

import { ChromeDiagnostic, OpsDiagnosticBanners } from './OpsDiagnosticBanners.tsx';

const meta = {
  title: 'Shared/OpsDiagnosticBanners',
  id: 'routes-opsdiagnosticbanners',
  component: ChromeDiagnostic,
  tags: ['ai-generated'],
  args: {
    severity: 'error',
    children: 'A prune run failed and payloads may be over their retention bound.',
  },
} satisfies Meta<typeof ChromeDiagnostic>;

export default meta;
type Story = StoryObj<typeof meta>;

export const ErrorSeverity: Story = {};

export const Warn: Story = {
  args: { severity: 'warn', children: 'Storage is approaching the publish refusal threshold.' },
};

export const Unknown: Story = {
  args: { severity: 'unknown', children: 'Retention health could not be measured this cycle.' },
};

// The single project-wide CssCheck: a concrete computed style proving the shared
// preview actually loaded tokens.css + app.css. `.retention-warning` takes
// border-radius: var(--radius-container) = 6px. Theme-stable (not a colour).
export const CssCheck: Story = {
  play: async ({ canvasElement }) => {
    const el = canvasElement.querySelector('.retention-warning');
    if (el === null) {
      throw new Error('CssCheck: .retention-warning element not found — did the CSS/markup change?');
    }
    await expect(getComputedStyle(el).borderRadius).toBe('6px');
  },
};

const retentionHealth = (diagnostics: { code: string; severity: 'ok' | 'warn' | 'error' | 'unknown'; message: string }[]) => zRetentionHealth.parse({
  last_prune_success: null,
  stale: false,
  stale_after_seconds: 86400,
  peak_project_bytes: 0,
  storage_warn: false,
  backup: {
    scheduled: false, last_success_at: null, artifact_age_seconds: 0,
    rpo_seconds: 93600, rpo_exceeded: false, last_failure_at: null,
    last_failure_reason: '', last_prune_at: null, last_drill_at: null,
    last_drill_ok: false, drill_stale: true,
    last_prune_attempt_at: null, retention_breach: false,
    retention_reason: 'not_scheduled', retained_expired_archives: 0,
  },
  adapter_targets_failed: 0, adapter_targets_paused: 0,
  adapter_targets_attention: 0, adapter_jobs_queued: 0,
  diagnostics,
});

function WarningArrives() {
  const [warned, setWarned] = useState(false);
  const health = retentionHealth(warned ? [{ code: 'root-escrow', severity: 'warn', message: 'Verify root escrow.' }] : []);
  return (
    <>
      <Button type="button" onClick={() => setWarned(true)}>Warning arrives</Button>
      <OpsDiagnosticBanners health={health} />
    </>
  );
}

// Healthy at first, then a warning arrives while the viewport is short: the stack was already mounted
// (collapsed), so the warning reaches the live-region mirror instead of appearing silently.
export const WarningArrivesWhileShort: Story = {
  parameters: { viewport: { options: { zoom200: { name: 'Zoom 200% (640x400)', styles: { width: '640px', height: '400px' }, type: 'desktop' } } } },
  globals: { viewport: { value: 'zoom200', isRotated: false } },
  render: () => <WarningArrives />,
  play: async ({ canvas, canvasElement }) => {
    await expect(canvas.queryByRole('region', { name: 'Operational diagnostics' })).toBeNull();
    await userEvent.click(canvas.getByRole('button', { name: 'Warning arrives' }));
    const toggle = await canvas.findByRole('button', { name: 'Operational diagnostics (1)' });
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    const mirror = canvasElement.querySelector('[data-notice-mirror][role="status"]');
    await waitFor(() => expect(mirror).toHaveTextContent('Warning: Verify root escrow.'));
  },
};
