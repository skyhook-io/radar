import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  type SveltosAppliedEvidence,
  type SveltosClusterRef,
  type SveltosPlanEvidence,
  type SveltosPlanGroup,
} from './sveltos-display'
import { SveltosSummaryFacts } from '../resources/renderers/SveltosRenderers'
import { SveltosAppliedList, SveltosPlanOverview, SveltosTargetEvidence } from './SveltosTargetEvidence'

const spoke = (name: string): SveltosClusterRef => ({
  group: SVELTOS_CLUSTER_GROUP,
  kind: 'SveltosCluster',
  namespace: 'fleet',
  name,
})

const quotasPlan: SveltosPlanEvidence = {
  hash: 'h-quotas',
  summary: '2 updates',
  changes: 2,
  hasWithheld: true,
  entries: [
    {
      source: 'Resources',
      action: 'Update',
      kind: 'ConfigMap',
      namespace: 'platform-baseline',
      name: 'team-quotas',
      diff: '--- deployed\n+++ proposed\n-  cpu: "4"\n+  cpu: "8"\n',
    },
    {
      source: 'Resources',
      action: 'Update',
      kind: 'Secret',
      namespace: 'platform-baseline',
      name: 'quota-api-key',
      withheld: 'secret',
    },
  ],
}

describe('SveltosTargetEvidence', () => {
  it('shows a dry run plan with the ConfigMap change and withholds the Secret diff', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence target={spoke('spoke-a')} dryRun plan={quotasPlan} />,
    )
    expect(html).toContain('Dry-run plan: 2 updates')
    expect(html).toContain('ConfigMap platform-baseline/team-quotas')
    expect(html).toContain('Secret platform-baseline/quota-api-key')
    expect(html).toContain('Radar withholds this diff: it holds the contents of a Secret.')
  })

  it('says why a plan is missing rather than showing none', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence
        target={spoke('spoke-a')}
        dryRun
        plan={{ summary: '', unavailable: "Radar couldn't read ClusterReports in fleet." }}
      />,
    )
    expect(html).toContain("Dry-run plan unavailable: Radar couldn&#x27;t read ClusterReports in fleet.")
  })

  it('shows previous-spec rollout note and lists applied objects collapsed to a count', () => {
    const applied: SveltosAppliedEvidence = {
      state: 'recorded',
      charts: [
        { releaseName: 'podinfo', releaseNamespace: 'podinfo', chartVersion: '6.17.0', repoURL: 'https://stefanprodan.github.io/podinfo' },
      ],
      resources: [
        { group: '', kind: 'ConfigMap', namespace: 'fleet', name: 'local-cfg', deploymentType: 'Local' },
      ],
    }
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence
        target={spoke('spoke-a')}
        dryRun={false}
        rolloutPosition="previous"
        applied={applied}
      />,
    )
    expect(html).toContain('Sveltos still has the previous profile spec for this cluster.')
    expect(html).toContain('Applied: 1 Helm release · 1 object')
    expect(html).toContain('aria-expanded="false"')
  })

  it('supports custom Hub host renderers and marks local management-cluster objects', () => {
    const html = renderToStaticMarkup(
      <SveltosAppliedList
        target={spoke('spoke-a')}
        charts={[{ releaseName: 'web', releaseNamespace: 'apps', chartVersion: '1.0.0' }]}
        resources={[
          { group: '', kind: 'ConfigMap', namespace: 'fleet', name: 'local-cm', deploymentType: 'Local' },
          { group: 'apps', kind: 'Deployment', namespace: 'apps', name: 'remote-dep', deploymentType: 'Remote' },
        ]}
        renderAppliedChart={chart => <a href={`#chart/${chart.releaseName}`}>{chart.releaseNamespace}/{chart.releaseName}</a>}
        renderAppliedResource={resource =>
          resource.deploymentType === 'Local'
            ? <a href={`#res/${resource.name}`}>{resource.namespace}/{resource.name}</a>
            : undefined}
      />,
    )
    expect(html).toContain('href="#chart/web"')
    expect(html).toContain('href="#res/local-cm"')
    expect(html).toContain('on the management cluster')
    expect(html).toContain('apps/remote-dep')
    expect(html).not.toContain('href="#res/remote-dep"')
  })

  it('says when drift was last corrected in the target facts', () => {
    const html = renderToStaticMarkup(
      <SveltosSummaryFacts
        facts={{
          features: [
            {
              featureID: 'Resources',
              status: 'Provisioned',
              lastAppliedTime: '2026-12-06T12:10:00Z',
              drift: {
                lastDetected: '2026-12-06T12:00:00Z',
                reconciled: true,
                latest: [{ kind: 'ConfigMap', namespace: 'platform-guardrails', name: 'guardrails', detectedTime: '2026-12-06T12:00:00Z' }],
              },
            },
          ],
        }}
        paused={false}
      />,
    )
    expect(html).toContain('Drift last detected')
    expect(html).toContain('ConfigMap platform-guardrails/guardrails')
    expect(html).toContain('Sveltos has reapplied the profile since')
  })

  it('groups matching report entries and flags withheld Secret diffs', () => {
    const groups: SveltosPlanGroup[] = [
      { ...quotasPlan, targets: [spoke('spoke-a'), spoke('spoke-b')] },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0} />)
    expect(html).toContain('Same reported plan on all 2 clusters')
    expect(html).toContain('2 updates</span> on 2 clusters: spoke-a, spoke-b')
    expect(html).toContain('Radar skipped withheld diffs in this comparison. Plans may differ across these clusters.')
  })

  it('groups unchanged reports without inferring that the dry run found no changes', () => {
    const groups: SveltosPlanGroup[] = [
      {
        hash: 'h-noop',
        summary: 'No changes reported',
        entries: [],
        targets: [spoke('spoke-a'), spoke('spoke-b')],
      },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0} />)
    expect(html).toContain('No changes reported</span> on 2 clusters')
  })

  it('flags withheld Helm values diffs in a group as well', () => {
    const groups: SveltosPlanGroup[] = [
      {
        hash: 'h-values',
        summary: '1 values update',
        hasWithheld: true,
        entries: [{ source: 'Helm', action: 'Update Values', kind: 'Helm release', namespace: 'apps', name: 'podinfo', withheld: 'values' }],
        targets: [spoke('spoke-a'), spoke('spoke-b')],
      },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0} />)
    expect(html).toContain('2 clusters: spoke-a, spoke-b')
    expect(html).toContain('Radar skipped withheld diffs in this comparison. Plans may differ across these clusters.')
  })

  it('reports unavailable and pending clusters separately', () => {
    const groups: SveltosPlanGroup[] = [
      { ...quotasPlan, targets: [spoke('spoke-a')] },
      { hash: 'h-pending', summary: 'Plan pending', pending: ['Resources'], entries: [], targets: [spoke('spoke-c')] },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={2} />)
    expect(html).toContain('Plan unavailable for 2 clusters')
    expect(html).toContain('Plan pending</span> on 1 cluster: spoke-c')
    expect(html).toContain('2 updates</span> on 1 cluster: spoke-a')

    const allFailed = renderToStaticMarkup(<SveltosPlanOverview groups={[]} unavailableCount={4} />)
    expect(allFailed).toContain('Plan unavailable for 4 clusters')
    expect(allFailed).not.toContain('Plan pending')
  })

  it('shows applied truncation notice even when every row was removed', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence
        target={spoke('spoke-a')}
        dryRun={false}
        applied={{
          state: 'recorded',
          resources: [],
          charts: [],
          resourcesTotal: 12,
          chartsTotal: 2,
          truncated: true,
        }}
      />,
    )
    expect(html).toContain('Applied: 2 Helm releases · 12 objects')
    expect(html).toContain('Applied object list was shortened to fit the response size limit.')
  })

  it('shows structure-only wording, stale-plan warning, and omitted plan groups', () => {
    const targetHtml = renderToStaticMarkup(
      <SveltosTargetEvidence
        target={spoke('spoke-a')}
        dryRun
        plan={{
          detail: 'structure',
          summary: '1 update · Plan may predate the latest profile change',
          mayPredateProfile: true,
          entries: [{ source: 'Resources', action: 'Update', kind: 'ConfigMap', namespace: 'apps', name: 'cfg' }],
          entriesTotal: 1,
        }}
      />,
    )
    expect(targetHtml).toContain('Diffs need access to ClusterReports.')
    expect(targetHtml).toContain('Plan may predate the latest profile change.')

    const overviewHtml = renderToStaticMarkup(
      <SveltosPlanOverview
        groups={[{
          detail: 'structure',
          hash: 'h-struct',
          summary: '1 update',
          entries: [],
          entriesTotal: 1,
          targets: [],
          targetsTotal: 5,
        }]}
        omittedGroups={3}
        truncated
      />,
    )
    expect(overviewHtml).toContain('1 update</span> on 5 clusters')
    expect(overviewHtml).toContain('Diffs need access to ClusterReports.')
    expect(overviewHtml).toContain('3 additional plan groups omitted to fit the response size limit.')
  })
})
