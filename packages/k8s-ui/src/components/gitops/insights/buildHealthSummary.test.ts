import { describe, expect, it } from 'vitest'
import type { GitOpsChange } from '../../../types/gitops-insights'
import { buildHealthSummary } from './GitOpsInsightViews'

const change = (category: string, health?: string, sync?: string) => ({ category, health, sync }) as unknown as GitOpsChange

describe('buildHealthSummary', () => {
  it('does not count a Synced resource whose health is Unknown or Suspended as healthy', () => {
    const got = buildHealthSummary([change('Synced', 'Healthy'), change('Synced', 'Unknown'), change('Synced', 'Suspended')])
    expect(got?.text).toBe('1 healthy · 1 Suspended · 1 other')
  })

  it('still counts a Synced resource with no assessed health as healthy', () => {
    expect(buildHealthSummary([change('Synced'), change('Synced', 'Healthy')])?.text).toBe('✓ 2/2 resources healthy')
  })

  it('uses amber only when something needs attention', () => {
    expect(buildHealthSummary([change('Synced', 'Healthy'), change('Synced', 'Suspended')])?.tone).toBe('text-theme-text-secondary')
    expect(buildHealthSummary([change('OutOfSync'), change('Synced', 'Suspended')])?.tone).toBe('text-amber-500')
    // The backend files a drifted suspended resource under Suspended.
    const drifted = buildHealthSummary([change('Synced', 'Healthy'), change('Suspended', 'Suspended', 'OutOfSync')])
    expect(drifted?.text).toBe('1 OutOfSync · 1 healthy')
    expect(drifted?.tone).toBe('text-amber-500')
  })
})
