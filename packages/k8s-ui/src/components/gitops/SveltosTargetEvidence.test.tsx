import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  type SveltosAppliedEvidence,
  type SveltosRef,
  type SveltosPlan,
  type SveltosPlanGroup,
} from './sveltos-display'
import { SveltosTargetDiagnostics } from './SveltosTargetDiagnostics'
import { SveltosAppliedList, SveltosPlanEntryRow, SveltosPlanOverview, SveltosTargetEvidence } from './SveltosTargetEvidence'

const spoke = (name: string): SveltosRef => ({
  group: SVELTOS_CLUSTER_GROUP,
  kind: 'SveltosCluster',
  namespace: 'fleet',
  name,
})

const quotasPlan: SveltosPlan = {
  state: 'reported',
  previewState: 'changes',
  summary: '2 updates',
  actionCounts: { create: 0, update: 2, delete: 0, conflict: 0, error: 0, noAction: 0, other: 0 },
  withheldReasons: ['secret_object'],
  entries: { items: [
    {
      source: 'resources',
      action: 'Update',
      ref: { group: '', kind: 'ConfigMap', namespace: 'platform-baseline', name: 'team-quotas' },
      diff: '--- deployed\n+++ proposed\n-  cpu: "4"\n+  cpu: "8"\n',
    },
    {
      source: 'resources',
      action: 'Update',
      ref: { group: '', kind: 'Secret', namespace: 'platform-baseline', name: 'quota-api-key' },
      withheldReason: 'secret_object',
    },
  ], total: 2 },
}

describe('SveltosTargetEvidence', () => {
  it('shows a dry run plan with the ConfigMap change and withholds the Secret diff', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence target={spoke('spoke-a')} dryRun plan={quotasPlan} />,
    )
    expect(html).toContain('Dry-run plan: 2 updates')
    expect(html).toContain('ConfigMap')
    expect(html).toContain('platform-baseline/team-quotas')
    expect(html).toContain('Secret')
    expect(html).toContain('platform-baseline/quota-api-key')
    expect(html).toContain('Radar withholds this diff: it holds the contents of a Secret.')
  })

  it('says why a plan is missing rather than showing none', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence
        target={spoke('spoke-a')}
        dryRun
        plan={{ state: 'unavailable', summary: '', unavailable: "Radar couldn't read ClusterReports in fleet." }}
      />,
    )
    expect(html).toContain("Dry-run plan unavailable: Radar couldn&#x27;t read ClusterReports in fleet.")
  })

  it('shows previous-spec rollout note and lists applied objects collapsed to a count', () => {
    const applied: SveltosAppliedEvidence = {
      appliedState: 'recorded',
      charts: { items: [
        { storageNamespace: 'podinfo', releaseName: 'podinfo',  chartVersion: '6.17.0', repoURL: 'https://stefanprodan.github.io/podinfo' },
      ], total: 1 },
      resources: { items: [
        { ref: { group: '', kind: 'ConfigMap', namespace: 'fleet', name: 'local-cfg' },     deploymentType: 'Local' },
      ], total: 1 },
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
    expect(html).toContain('Applied (recorded by Sveltos): 1 Helm release · 1 object')
    expect(html).toContain('aria-expanded="false"')
  })

  it('supports custom Hub host renderers and marks local management-cluster objects', () => {
    const html = renderToStaticMarkup(
      <SveltosAppliedList
        target={spoke('spoke-a')}
        charts={[{ releaseName: 'web', storageNamespace: 'apps', chartVersion: '1.0.0' }]}
        resources={[
          { ref: { group: '', kind: 'ConfigMap', namespace: 'fleet', name: 'local-cm' }, deploymentType: 'Local' },
          { ref: { group: 'apps', kind: 'Deployment', namespace: 'apps', name: 'remote-dep' }, deploymentType: 'Remote' },
        ]}
        renderAppliedChart={chart => <a href={`#chart/${chart.releaseName}`}>{chart.storageNamespace}/{chart.releaseName}</a>}
        renderAppliedResource={resource =>
          resource.deploymentType === 'Local'
            ? <a href={`#res/${resource.ref.name}`}>{resource.ref.namespace}/{resource.ref.name}</a>
            : undefined}
      />,
    )
    expect(html).toContain('href="#chart/web"')
    expect(html).toContain('href="#res/local-cm"')
    expect(html).toContain('on the management cluster')
    expect(html).toContain('apps/remote-dep')
    expect(html).not.toContain('href="#res/remote-dep"')
  })

  it('names a failed Helm release once, inside the Helm failure', () => {
    const message = 'chart "podinfo" matching 99.0.0 not found in podinfo index'
    const html = renderToStaticMarkup(
      <SveltosTargetDiagnostics
        facts={{
          features: [{ featureID: 'Helm', status: 'Failed', failing: true, failureMessage: message, consecutiveFailures: 3 }],
          helmReleases: [{
            releaseNamespace: 'podinfo',
            releaseName: 'podinfo',
            status: 'Install failed',
            failureMessage: message,
            repeatsFeatureFailure: true,
          }],
        }}
        paused={false}
      />,
    )
    expect(html).toContain('Helm release')
    expect(html.match(/podinfo\/podinfo/g)).toHaveLength(1)
    expect(html).toContain('Install failed')
    expect(html).not.toContain('Helm releases')
    expect(html.match(/matching 99\.0\.0/g)).toHaveLength(1)
  })

  it('says when drift was last corrected in the target diagnostics', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetDiagnostics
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
    expect(html).toContain('Reapplied since detection')
    expect(html).toContain('Drift last detected')
    expect(html).toContain('ConfigMap platform-guardrails/guardrails')
    expect(html).toContain('Sveltos has reapplied the profile since')
  })

  it('renders action-outline plan groups with outline entries, selectable member clusters, targetsTotal cap, and no full diffs or equivalence claims', () => {
    const groups: SveltosPlanGroup[] = [
      {
        ...quotasPlan,
        groupingBasis: 'action_outline',
        targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 },
      },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0} />)
    expect(html).toContain('2 updates reported on 2 clusters')
    expect(html).toContain('Grouped by action outline')
    expect(html).toContain('Some diffs withheld')
    expect(html).not.toContain('Same reported plan')
    expect(html).not.toContain('Same visible actions')
    // Action/object outline is visible, but per-target full diffs never render in overview.
    expect(html).toContain('platform-baseline/team-quotas')
    expect(html).toContain('platform-baseline/quota-api-key')
    expect(html).not.toContain('--- deployed')
    expect(html).toContain('fleet/spoke-a')
    expect(html).toContain('fleet/spoke-b')

    const linkedHtml = renderToStaticMarkup(
      <SveltosPlanOverview
        groups={[{
          ...quotasPlan,
          groupingBasis: 'action_outline',
          targets: { items: Array.from({ length: 10 }, (_, i) => spoke(`spoke-${i}`)), total: 15 },
        }]}
        unavailableCount={0}
        onSelectTarget={() => {}}
      />,
    )
    expect(linkedHtml).toContain('>fleet/spoke-0</button>')
    expect(linkedHtml).toContain('>fleet/spoke-7</button>')
    expect(linkedHtml).not.toContain('>fleet/spoke-8</button>')
    expect(linkedHtml).toContain('+7 more (15 total)')
  })

  it('summarizes clean multi-cluster outline groups without equivalence claims or full diffs', () => {
    const groups: SveltosPlanGroup[] = [
      {
        state: 'reported',
        previewState: 'changes',
        groupingBasis: 'action_outline',
        summary: '1 update · 1 delete',
        actionCounts: { create: 0, update: 1, delete: 1, conflict: 0, error: 0, noAction: 0, other: 0 },
        entries: { items: [
          { source: 'resources', action: 'Update', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'cfg' }, diff: '--- a\n+++ b\n' },
          { source: 'resources', action: 'Delete', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'obsolete' } },
        ], total: 2 },
        targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 },
      },
      {
        groupingBasis: 'action_outline',
        state: 'reported',
        summary: '1 conflict · 2 creates',
        entries: { items: [{ source: 'resources', action: 'Conflict', ref: { group: '', kind: 'ConfigMap', namespace: 'platform-guardrails', name: 'guardrails' } }], total: 1 },
        targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 },
      },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0} />)
    expect(html).toContain('1 update · 1 delete reported on 2 clusters')
    expect(html).toContain('1 conflict · 2 creates reported on 2 clusters')
    expect(html).toContain('platform-guardrails/guardrails')
    expect(html).toContain('Grouped by action outline')
    expect(html).not.toContain('Same reported plan')
    expect(html).not.toContain('Diffs withheld')
    expect(html).toContain('apps/cfg')
    expect(html).toContain('apps/obsolete')
    expect(html).not.toContain('--- a')
  })

  it('groups unchanged reports without inferring that the dry run found no changes', () => {
    const groups: SveltosPlanGroup[] = [
      {
        groupingBasis: 'action_outline',
        state: 'reported',
        summary: 'No changes reported',
        entries: { items: [], total: 0 },
        targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 },
      },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0} />)
    expect(html).toContain('No changes reported on 2 clusters')
    expect(html).not.toContain('No changes reported reported')
  })

  it('marks groups with withheld Helm values diffs using the Some diffs withheld badge', () => {
    const groups: SveltosPlanGroup[] = [
      {
        state: 'reported',
        previewState: 'changes',
        groupingBasis: 'action_outline',
        summary: '1 values update',
        actionCounts: { create: 0, update: 1, delete: 0, conflict: 0, error: 0, noAction: 0, other: 0 },
        withheldReasons: ['helm_values'],
        entries: { items: [{ source: 'helm', action: 'Update Values', ref: { group: '', kind: 'Helm release', namespace: 'apps', name: 'podinfo' } }], total: 1 },
        targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 },
      },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0} />)
    expect(html).toContain('1 values update reported on 2 clusters')
    expect(html).toContain('Some diffs withheld')
  })

  it('reports unavailable and pending clusters separately', () => {
    const groups: SveltosPlanGroup[] = [
      { ...quotasPlan, groupingBasis: 'action_outline', targets: { items: [spoke('spoke-a')], total: 1 } },
      { groupingBasis: 'action_outline', state: 'pending', summary: 'Plan pending', pending: ['Resources'], entries: { items: [], total: 0 }, targets: { items: [spoke('spoke-c')], total: 1 } },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={2} />)
    expect(html).toContain('Plan unavailable for 2 clusters')
    expect(html).toContain('Plan pending on 1 cluster')
    expect(html).toContain('2 updates reported on 1 cluster')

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
          appliedState: 'recorded',
          resources: { items: [], total: 12 },
          charts: { items: [], total: 2 },
        }}
      />,
    )
    expect(html).toContain('Applied (recorded by Sveltos): 2 Helm releases · 12 objects')
    expect(html).toContain('Applied object list was shortened to fit the response size limit.')
  })

  it('shows the previous-spec note once per target and group, owner-unresolved copy, and omitted groups', () => {
    const targetHtml = renderToStaticMarkup(
      <SveltosTargetEvidence
        target={spoke('spoke-a')}
        dryRun
        plan={{
          state: 'reported',
          detail: 'structure',
          structureReason: 'owner_unresolved',
          previewState: 'changes',
          summary: '1 update',
          freshness: { status: 'previousSpec', basis: 'spec_copy_diff' },
          entries: { items: [{ source: 'resources', action: 'Update', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'cfg' } }], total: 1 },
        }}
      />,
    )
    expect(targetHtml).toContain('Dry-run plan: 1 update')
    expect(targetHtml).toContain("Structure only: Radar couldn&#x27;t verify whether this profile reads from a Secret, so diffs need access to ClusterReports.")
    expect(targetHtml.match(/ClusterSummary still has the previous profile spec; this report may reflect it\./g)).toHaveLength(1)

    const overviewHtml = renderToStaticMarkup(
      <SveltosPlanOverview
        groups={[{
          state: 'reported',
          detail: 'structure',
          structureReason: 'owner_unresolved',
          previewState: 'changes',
          groupingBasis: 'action_outline',
          summary: '1 update',
          freshness: { status: 'previousSpec', basis: 'spec_copy_diff' },
          entries: { items: [], total: 1 },
          targets: { items: [], total: 5 },
        }]}
        omittedGroups={3}
        truncated
      />,
    )
    expect(overviewHtml).toContain('1 update reported on 5 clusters')
    expect(overviewHtml.match(/ClusterSummary still has the previous profile spec; this report may reflect it\./g)).toHaveLength(1)
    expect(overviewHtml).toContain("Radar couldn&#x27;t verify whether this profile reads from a Secret, so diffs need access to ClusterReports.")
    expect(overviewHtml).toContain('3 additional plan groups omitted to fit the response size limit.')
  })

  it('renders secret_source_profile withheld entries using typed withheldContent without a Structure only badge', () => {
    const plan: SveltosPlan = {
      state: 'reported',
      detail: 'full',
      previewState: 'error',
      summary: '1 update · 1 error',
      withheldReasons: ['secret_source_profile'],
      entries: { items: [
        { source: 'resources', action: 'Update', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'cfg' }, withheldReason: 'secret_source_profile', withheldContent: 'diff' },
        { source: 'resources', action: 'Error', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'bad' }, withheldReason: 'secret_source_profile', withheldContent: 'message' },
      ], total: 2 },
    }
    const targetHtml = renderToStaticMarkup(
      <SveltosTargetEvidence target={spoke('spoke-a')} dryRun plan={plan} />,
    )
    expect(targetHtml).not.toContain('Structure only')
    expect(targetHtml).toContain("Radar withholds this diff: this profile deploys content read from a Secret, and you can&#x27;t read its ClusterReports.")
    expect(targetHtml).toContain("Radar withholds this message: this profile deploys content read from a Secret, and you can&#x27;t read its ClusterReports.")

    const overviewHtml = renderToStaticMarkup(
      <SveltosPlanOverview
        groups={[{ ...plan, targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 } }]}
      />,
    )
    expect(overviewHtml).not.toContain('Structure only')
    expect(overviewHtml).toContain('Some diffs withheld')
  })

  it('truncates long Helm repo URLs with title, reserves chevron indent on card-inner withheld rows, and aligns action badges', () => {
    const repoURL = 'https://stefanprodan.github.io/podinfo'
    const appliedHtml = renderToStaticMarkup(
      <SveltosAppliedList
        target={spoke('spoke-a')}
        charts={[{ storageNamespace: 'podinfo', releaseName: 'podinfo', chartVersion: '6.17.0', repoURL, lastAppliedTime: '2026-12-06T12:00:00Z' }]}
      />,
    )
    expect(appliedHtml).toContain(`title="${repoURL}"`)
    expect(appliedHtml).toContain('min-w-0 flex-1 truncate')

    const withheldCardHtml = renderToStaticMarkup(
      <ul>
        <SveltosPlanEntryRow
          entry={{ source: 'resources', action: 'Update', ref: { group: '', kind: 'Secret', namespace: 'platform', name: 'api-key' }, withheldReason: 'secret_object' }}
          showSource
          className="card-inner text-xs"
        />
      </ul>,
    )
    expect(withheldCardHtml).toContain('class="card-inner text-xs"><div class="space-y-0.5 pl-5">')

    const targetHtml = renderToStaticMarkup(
      <SveltosTargetEvidence
        target={spoke('spoke-a')}
        dryRun
        plan={{
          state: 'reported',
          previewState: 'wouldConflict',
          summary: '1 conflict · 1 create',
          entries: { items: [
            { source: 'resources', action: 'Conflict', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'a' } },
            { source: 'resources', action: 'Create', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'b' } },
          ], total: 2 },
        }}
      />,
    )
    expect(targetHtml.match(/min-w-\[4\.5rem\]/g)).toHaveLength(2)
  })

  it('qualifies historical applied inventory and omits live resource links', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence
        target={spoke('spoke-a')}
        dryRun={false}
        applied={{
          appliedState: 'recorded',
          historical: true,
          resources: { items: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'default', name: 'web' },     deploymentType: 'Local' }], total: 1 },
        }}
        renderAppliedResource={(r) => <a href="#live">{r.ref.name}</a>}
      />,
    )
    expect(html).toContain('Applied (recorded by Sveltos): 1 object')
    expect(html).not.toContain('href="#live"')
  })
})
