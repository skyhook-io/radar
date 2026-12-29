import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { ApiError } from '../../api/client'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import { UPGRADE_IMPACT_DOCS_URL, UpgradePlansNotice, CoverageNotices, buildCoverageNotices, distributionUpgradePlans, planCountIsLowerBound, UpgradeReadinessError, groupFindings, incompleteUpgradeCheckCount, issueSpecificReferences, summaryMeta, upgradeEvaluationSummary, upgradeEvidenceCoverageLabel, upgradeUnavailableKindsMessage } from './UpgradeReadinessView'

describe('UpgradeReadinessError', () => {
  it('maps an unsupported-feature error to the v1.9 upgrade message', () => {
    const html = renderToStaticMarkup(UpgradeReadinessError({ error: new RadarFeatureUnsupportedError('upgradeReadiness', {}) }))

    expect(html).toContain('Upgrade impact needs a newer Radar on this cluster')
    expect(html).toContain('Available from Radar v1.9.')
    expect(html).not.toContain('Unable to analyze upgrade impact')
  })

  it('keeps a non-JSON 404 that is not the router signature on the generic error state', () => {
    // e.g. Radar Hub's plain-text "not found" for a cluster it can't resolve.
    const html = renderToStaticMarkup(UpgradeReadinessError({ error: new ApiError('HTTP 404 (Not Found)', 404) }))

    expect(html).toContain('Unable to analyze upgrade impact')
    expect(html).not.toContain('needs a newer Radar')
  })

  it('keeps a real resource 404 on the generic error state', () => {
    const html = renderToStaticMarkup(UpgradeReadinessError({ error: new ApiError('Cluster not found', 404) }))

    expect(html).toContain('Unable to analyze upgrade impact')
    expect(html).toContain('Cluster not found')
    expect(html).not.toContain('needs a newer Radar')
  })

  it('keeps ordinary failures on the generic error state', () => {
    const html = renderToStaticMarkup(UpgradeReadinessError({ error: new ApiError('boom', 500) }))

    expect(html).toContain('Unable to analyze upgrade impact')
    expect(html).toContain('boom')
    expect(html).not.toContain('needs a newer Radar')
  })
})

describe('upgradeEvaluationSummary', () => {
  it('distinguishes applicable, incomplete, and not-applicable checks', () => {
    expect(upgradeEvaluationSummary(18, {
      blocked: 1,
      warnings: 0,
      reviews: 0,
      passed: 14,
      unknown: 1,
      notApplicable: 2,
      findings: 1,
    })).toBe('18 evaluated · 16 applicable · 1 with incomplete evidence · 2 not applicable')
  })

  it('does not imply incomplete coverage when every applicable check completed', () => {
    expect(upgradeEvaluationSummary(10, {
      blocked: 0,
      warnings: 0,
      reviews: 0,
      passed: 10,
      unknown: 0,
      notApplicable: 0,
      findings: 0,
    })).toBe('10 evaluated · 10 applicable · 0 not applicable')
  })

  it('links to the documented catalog rather than inventing a second catalog in the UI', () => {
    expect(UPGRADE_IMPACT_DOCS_URL).toContain('/features/upgrade-impact')
  })

  it('counts incomplete evidence even when a blocker takes status precedence', () => {
    expect(incompleteUpgradeCheckCount([
      { status: 'blocked', caveat: 'one PDB has stale status' },
      { status: 'unknown' },
      { status: 'passed' },
    ])).toBe(2)
  })
})

describe('upgradeUnavailableKindsMessage', () => {
  it('does not guess why webhook evidence is unavailable', () => {
    const message = upgradeUnavailableKindsMessage(['mutatingwebhookconfigurations', 'validatingwebhookconfigurations'])

    expect(message).toContain('Affected checks are marked incomplete')
    expect(message).not.toContain('rbac.viewWebhooks')
    expect(message).not.toContain('grant')
  })

  it('does not suggest webhook access for unrelated evidence gaps', () => {
    expect(upgradeUnavailableKindsMessage(['apiservices'])).not.toContain('rbac.viewWebhooks')
  })
})

describe('upgradeEvidenceCoverageLabel', () => {
  it('distinguishes absent evidence from partial evidence', () => {
    expect(upgradeEvidenceCoverageLabel({ status: 'unknown', caveat: 'unavailable' })).toBe('No evidence')
    expect(upgradeEvidenceCoverageLabel({ status: 'unknown', inspected: 0, caveat: 'unavailable' })).toBe('No evidence')
    expect(upgradeEvidenceCoverageLabel({ status: 'unknown', inspected: 1, caveat: 'one object malformed' })).toBe('Partial evidence')
    expect(upgradeEvidenceCoverageLabel({ status: 'blocked', inspected: 1, caveat: 'some nodes unavailable' })).toBe('Partial evidence')
    expect(upgradeEvidenceCoverageLabel({ status: 'passed', inspected: 1 })).toBe('')
  })
})

describe('groupFindings', () => {
  it('groups repeated remediation inside a check without merging distinct action levels', () => {
    const base = {
      ruleID: 'admission-webhook-readiness',
      title: 'Backend unavailable',
      resource: { kind: 'ValidatingWebhookConfiguration', namespace: '', name: 'policy' },
      evidence: { source: 'live', path: 'webhooks[0].clientConfig.service' },
      impact: 'Admission is unavailable.',
      remediation: 'Restore the backend.',
      references: [],
    }
    const groups = groupFindings([
      { ...base, level: 'blocker', evidence: { ...base.evidence, detail: 'default/a' } },
      { ...base, level: 'blocker', evidence: { ...base.evidence, detail: 'default/b' } },
      { ...base, level: 'warning', evidence: { ...base.evidence, detail: 'default/c' } },
    ])
    expect(groups.map((group) => group.total)).toEqual([2, 1])
  })

  it('counts findings even when multiple findings do not map one-to-one to resources', () => {
    const base = {
      ruleID: 'renamed-control-plane-metrics',
      title: 'Metric renamed',
      level: 'review' as const,
      evidence: { source: 'PrometheusRule', path: 'spec.groups' },
      impact: 'A query stops matching.',
      remediation: 'Update the query.',
      references: [],
    }
    const groups = groupFindings([
      { ...base, evidence: { ...base.evidence, detail: 'old_a' } },
      { ...base, evidence: { ...base.evidence, detail: 'old_b' } },
    ])
    expect(groups[0].total).toBe(2)
  })
})

describe('summaryMeta', () => {
  it('keeps partial coverage explicit even when a confirmed blocker takes precedence', () => {
    const meta = summaryMeta('blocked', '1.36', '1.36', {
      blocked: 1,
      warnings: 0,
      reviews: 0,
      unknown: 2,
    }, 'partial')
    expect(meta.body).toContain('Evidence coverage is also incomplete')
  })
})

describe('issueSpecificReferences', () => {
  it('keeps check-wide sources at the parent while preserving issue-specific sources', () => {
    const checkReferences = [{ title: 'Admission webhook good practices', url: 'https://example.com/admission' }]
    const findingReferences = [
      ...checkReferences,
      { title: 'Matching requests: matchPolicy', url: 'https://example.com/admission#match-policy' },
    ]

    expect(issueSpecificReferences(checkReferences, findingReferences)).toEqual([findingReferences[1]])
  })
})

describe('upgrade Plans notice', () => {
  const plan = (name: string, image: string, conditions: any[] = []) => ({
    apiVersion: 'upgrade.cattle.io/v1', kind: 'Plan', metadata: { name, namespace: 'system-upgrade' },
    spec: { version: 'v1.32.1+k3s1', upgrade: { image } }, status: { conditions },
  })
  it('lists only k3s and rke2 upgrade Plans', () => {
    expect(distributionUpgradePlans([
      plan('k3s-server', 'rancher/k3s-upgrade', [{ type: 'Complete', status: 'True' }]),
      plan('system-agent-upgrader', 'rancher/system-agent:v0.3.13-suc'),
    ])).toEqual([{ namespace: 'system-upgrade', name: 'k3s-server', version: 'v1.32.1+k3s1', state: 'Complete' }])
  })
  it('returns nothing for no Plans or an unread list', () => {
    expect(distributionUpgradePlans(undefined)).toEqual([])
    expect(distributionUpgradePlans([])).toEqual([])
  })
  it('renders the notice with a link per Plan', () => {
    const html = renderToStaticMarkup(UpgradePlansNotice({ plans: [{ namespace: 'system-upgrade', name: 'k3s-server', version: 'v1.32.1+k3s1', state: 'Complete' }], onNavigateToResource: () => {} }))
    expect(html).toContain('1 upgrade Plan is defined for this cluster')
    expect(html).toContain('k3s-server')
    expect(html).toContain('v1.32.1+k3s1')
  })
  it('says at least N when the caller could list only some Plans', () => {
    const html = renderToStaticMarkup(UpgradePlansNotice({ partial: true, plans: [{ namespace: 'system-upgrade', name: 'k3s-server', version: 'v1', state: 'Complete' }], onNavigateToResource: () => {} }))
    expect(html).toContain('At least 1 upgrade Plan is defined for this cluster')
  })
  it('counts Plans exactly only when the list covers the cluster', () => {
    expect(planCountIsLowerBound({ status: 'complete' } as any)).toBe(false)
    expect(planCountIsLowerBound({ status: 'partial' } as any)).toBe(true)
    expect(planCountIsLowerBound({ status: 'complete', narrowedBy: ['namespace_collection'] } as any)).toBe(true)
    expect(planCountIsLowerBound({ status: 'unknown' } as any)).toBe(true)
    expect(planCountIsLowerBound(undefined)).toBe(true)
  })
})

describe('CoverageNotices consolidation', () => {
  it('keeps every material coverage gap visible in the collapsed strip and puts full details behind disclosure', () => {
    const items = buildCoverageNotices(
      {
        targetVersion: '1.39',
        reviewedThrough: '1.38',
        coverage: {
          source: 'live',
          state: 'partial',
          scopedNamespaces: ['app'],
          unavailableKinds: ['apiservices'],
          scopedKinds: { pods: ['app'] },
        },
      },
      [],
      true,
      [['pods', ['app']]],
    )
    expect(items).toHaveLength(4)
    expect(items[0].headline).toBe('Some live resources were unavailable')
    const html = renderToStaticMarkup(CoverageNotices({ items }))
    const summaryMatch = html.match(/data-testid="coverage-notices-summary"[^>]*>(.*?)<\/div>/)
    expect(summaryMatch).not.toBeNull()
    const visibleSummary = summaryMatch![1]
    expect(visibleSummary).toContain('Partial coverage:')
    expect(visibleSummary).toContain('Some live resources were unavailable')
    expect(visibleSummary).toContain('Workload checks limited to 1 namespace')
    expect(visibleSummary).toContain('Partial namespace coverage for 1 resource type')
    expect(visibleSummary).toContain('Coverage ends at Kubernetes 1.38')
    expect(html).toContain('Coverage details (4)')
    expect(html).not.toContain('Informer evidence')
  })

  it('prioritizes real coverage gaps ahead of the informational cluster-wide namespace filter note', () => {
    const items = buildCoverageNotices(
      {
        targetVersion: '1.36',
        reviewedThrough: '1.38',
        coverage: {
          source: 'live',
          state: 'partial',
          unavailableKinds: ['apiservices'],
        },
      },
      ['team-a'],
      false,
      [],
    )
    expect(items.map((item) => item.headline)).toEqual([
      'Some live resources were unavailable',
      'Cluster-wide upgrade scan',
    ])
    const html = renderToStaticMarkup(CoverageNotices({ items }))
    const summaryMatch = html.match(/data-testid="coverage-notices-summary"[^>]*>(.*?)<\/div>/)
    expect(summaryMatch?.[1]).toContain('Some live resources were unavailable')
    expect(summaryMatch?.[1]).not.toContain('Cluster-wide upgrade scan')
  })
})
