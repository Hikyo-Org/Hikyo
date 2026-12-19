// @vitest-environment happy-dom
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';

import { zRetentionHealth } from '@hikyo/zod';
import { OpsDiagnosticBanners } from './OpsDiagnosticBanners.tsx';

describe('OpsDiagnosticBanners', () => {
  it('renders escaped actionable alerts and explicitly labels unmeasured findings', () => {
    const health = zRetentionHealth.parse({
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
      diagnostics: [
        { code: 'data-volume', severity: 'unknown', message: 'Check storage on the remote database host.' },
        { code: 'root-escrow', severity: 'warn', message: 'Verify <current> root escrow.' },
        { code: 'reencrypt', severity: 'error', message: 'Re-encryption needs attention.' },
        { code: 'data-volume-critical', severity: 'error', message: 'Unrelated 38777499648 bytes available.' },
        { code: 'pin-expiry', severity: 'ok', message: 'Hidden healthy finding.' },
      ],
    });
    const container = document.createElement('div');
    container.innerHTML = renderToStaticMarkup(<OpsDiagnosticBanners health={health} />);
    const region = container.querySelector('section[aria-label="Operational diagnostics"]');
    expect(region?.getAttribute('tabindex')).toBe('0');
    // Persistent diagnostics are status, never alert: they stay for the whole
    // session rather than interrupting one.
    expect(container.querySelector('[role="alert"]')).toBeNull();
    const alerts = [...container.querySelectorAll('[role="status"]')];
    expect(alerts).toHaveLength(4);
    expect(alerts.map((alert) => alert.getAttribute('data-severity'))).toEqual([
      'unknown',
      'warn',
      'error',
      'error',
    ]);
    expect(alerts.map((alert) => alert.querySelector('.alert__glyph')?.getAttribute('data-glyph'))).toEqual([
      'question',
      'warn',
      'warn',
      'warn',
    ]);
    expect(alerts[0]?.textContent).toContain('Unmeasured: Check storage on the remote database host.');
    expect(alerts[1]?.textContent).toContain('Warning: Verify <current> root escrow.');
    expect(alerts[1]?.querySelector('current')).toBeNull();
    expect(alerts[2]?.textContent).toContain('Error: Re-encryption needs attention.');
    expect(alerts[3]?.textContent).toContain('Unrelated 38777499648 bytes available.');
    health.diagnostics = [{
      code: 'data-volume', severity: 'error',
      message: 'Datastore volume 96.1% used; 38777499648 bytes available; at or above the 90% critical storage threshold',
    }];
    expect(renderToStaticMarkup(<OpsDiagnosticBanners health={health} />)).toContain(
      'Datastore volume 96.1% used; 36.11 GiB available; at or above the 90% critical storage threshold',
    );
    expect(container.textContent).not.toContain('Hidden healthy finding.');
    // No health: no named region and no notice, only the empty wrapper that keeps the stack mounted.
    const none = renderToStaticMarkup(<OpsDiagnosticBanners health={null} />);
    expect(none).not.toContain('aria-label');
    expect(none).not.toContain('role="status"');
    expect(none).not.toContain('tabindex');
  });
});
