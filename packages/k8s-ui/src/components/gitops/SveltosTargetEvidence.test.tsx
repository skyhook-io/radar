// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
} from './sveltos-display'
import type {
  SveltosAppliedEvidence,
  SveltosRef,
  SveltosPlan,
  SveltosPlanGroup,
} from '../../types/sveltos'
import { SveltosTargetDiagnostics } from './SveltosTargetDiagnostics'
import { SveltosAppliedList, SveltosPlanEntryRow, SveltosPlanOverview, SveltosTargetEvidence } from './SveltosTargetEvidence'

const spoke = (name: string): SveltosRef => ({
  group: SVELTOS_CLUSTER_GROUP,
  kind: 'SveltosCluster',
  namespace: 'fleet',
  name,
})

const quotasPlan: SveltosPlan = {
  previewState: 'changes',
  summary: '2 updates',
  actionCounts: { create: 0, update: 2, delete: 0, conflict: 0, error: 0, other: 0 },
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
  it('keeps action and source beside a wrappable identifier in both plan row forms', () => {
    const entry = quotasPlan.entries!.items[0]
    for (const diff of [entry.diff, undefined]) {
      const html = renderToStaticMarkup(<SveltosPlanEntryRow entry={{ ...entry, action: 'Create', diff }} showSource />)
      expect(html).toContain('flex min-w-0 items-start gap-2')
      expect(html).toContain('[overflow-wrap:anywhere]')
      expect(html).not.toContain('flex-wrap')
      expect(html).toContain('platform-baseline/team-quotas')
      expect(html).toContain('text-emerald-700')
    }
  })

  it('names the changes waiting on a paused delivery', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetDiagnostics facts={{
        paused: true,
        suspensionReason: 'Cluster is paused',
        clusterPausedReason: 'Cluster is paused',
        features: [],
        pendingFeatures: [{
          featureID: 'Helm', reason: 'ConfigurationChanged',
          items: { items: [{ kind: 'HelmChart', namespace: 'app', name: 'web', change: 'Changed', detail: 'version: 1.0.0 -> 2.0.0' }], total: 3 },
        }],
      }} />,
    )
    expect(html).toContain('Waiting to deploy')
    expect(html).toContain('Helm: configuration changed')
    expect(html).toContain('Helm release app/web changed (version: 1.0.0 -&gt; 2.0.0)')
    expect(html).toContain('2 more')
    expect(html.match(/Cluster is paused/g)).toHaveLength(1)
  })

  it('shows a dry run plan with the ConfigMap change and withholds the Secret diff', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence dryRun plan={quotasPlan} />,
    )
    expect(html).toContain('Dry-run plan: 2 updates')
    expect(html).toContain('ConfigMap')
    expect(html).toContain('platform-baseline/team-quotas')
    expect(html).toContain('Secret')
    expect(html).toContain('platform-baseline/quota-api-key')
    expect(html).toContain('Radar withholds this diff: it holds the contents of a Secret.')
  })

  it.each([true, false])('offers Retry on initial evidence errors when the host supplies it (dry run: %s)', dryRun => {
    const render = (onRetry?: () => void) =>
      renderToStaticMarkup(<SveltosTargetEvidence dryRun={dryRun} error="offline" onRetry={onRetry} />)
    expect(render(vi.fn())).toContain('Retry</button>')
    expect(render()).not.toContain('Retry</button>')
  })

  it('keeps a recorded plan and offers Retry when refreshing it fails', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence dryRun plan={quotasPlan} error="offline" onRetry={() => {}} />,
    )
    expect(html).toContain('platform-baseline/team-quotas')
    expect(html).toContain('Could not refresh. offline')
    expect(html).toContain('Retry')
  })

  it('keeps the grouped overview on error and tells apart a loaded empty answer', () => {
    const group: SveltosPlanGroup = {
      summary: '2 updates',
      targets: { items: [spoke('spoke-a')], total: 1 },
    }
    const render = (groups?: SveltosPlanGroup[]) =>
      renderToStaticMarkup(<SveltosPlanOverview groups={groups} error="offline" onRetry={() => {}} />)
    expect(render([group])).toContain('2 updates reported on 1 cluster')
    expect(render([])).toContain('Could not refresh. offline')
    expect(render()).toContain('Dry-run plan overview unavailable: offline')
    expect(render()).toContain('Retry</button>')
  })

  it('says why a plan is missing rather than showing none', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence
        dryRun
        plan={{ summary: '', unavailable: "Radar couldn't read ClusterReports in fleet." }}
      />,
    )
    expect(html).toContain("Dry-run plan unavailable: Radar couldn&#x27;t read ClusterReports in fleet.")
  })

  it('lists applied objects collapsed to a count', () => {
    const applied: SveltosAppliedEvidence = {
      appliedState: 'recorded',
      charts: { items: [
        { releaseNamespace: 'podinfo', releaseName: 'podinfo',  chartVersion: '6.17.0', repositoryURL: 'https://stefanprodan.github.io/podinfo' },
      ], total: 1 },
      resources: { items: [
        { ref: { group: '', kind: 'ConfigMap', namespace: 'fleet', name: 'local-cfg' },     deploymentType: 'Local' },
      ], total: 1 },
    }
    const html = renderToStaticMarkup(
      <SveltosTargetEvidence
        dryRun={false}
        applied={applied}
      />,
    )
    expect(html).toContain('Applied (recorded by Sveltos): 1 Helm release · 1 object')
    expect(html).toContain('aria-expanded="false"')
  })

  it('supports custom Hub host renderers and marks local management-cluster objects', () => {
    const html = renderToStaticMarkup(
      <SveltosAppliedList
        charts={[{ releaseName: 'web', releaseNamespace: 'apps', chartVersion: '1.0.0' }]}
        resources={[
          { ref: { group: '', kind: 'ConfigMap', namespace: 'fleet', name: 'local-cm' }, deploymentType: 'Local' },
          { ref: { group: 'apps', kind: 'Deployment', namespace: 'apps', name: 'remote-dep' }, deploymentType: 'Remote' },
        ]}
        renderAppliedChart={chart => <a href={`#chart/${chart.releaseName}`}>{chart.releaseNamespace}/{chart.releaseName}</a>}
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
          features: [{ featureID: 'Helm', status: 'Failed', failing: true, failureMessage: message, consecutiveFailures: 3, lastAttemptTime: '2026-12-06T12:10:00Z' }],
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
    expect(html).toContain('Chart podinfo version 99.0.0 not found')
    expect(html.match(/podinfo\/podinfo/g)).toHaveLength(1)
    expect(html).toContain('Install failed')
    expect(html).toContain('Last attempt')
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
                latest: [{ group: '', kind: 'ConfigMap', namespace: 'platform-guardrails', name: 'guardrails', detectedTime: '2026-12-06T12:00:00Z' }],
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
        targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 },
      },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0}
      targetName={ref => ref.name === 'spoke-a' ? 'Production East' : undefined} />)
    expect(html).toContain('Production East · fleet/spoke-a')
    expect(html).toContain('2 updates reported on 2 clusters')
    expect(html).toContain('Clusters with the same planned actions are grouped together.')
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
        previewState: 'changes',
        summary: '1 update · 1 delete',
        actionCounts: { create: 0, update: 1, delete: 1, conflict: 0, error: 0, other: 0 },
        entries: { items: [
          { source: 'resources', action: 'Update', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'cfg' }, diff: '--- a\n+++ b\n' },
          { source: 'resources', action: 'Delete', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'obsolete' } },
        ], total: 2 },
        targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 },
      },
      {
        summary: '1 conflict · 2 creates',
        entries: { items: [{ source: 'resources', action: 'Conflict', ref: { group: '', kind: 'ConfigMap', namespace: 'platform-guardrails', name: 'guardrails' } }], total: 1 },
        targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 },
      },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0} />)
    expect(html).toContain('1 update · 1 delete reported on 2 clusters')
    expect(html).toContain('1 conflict · 2 creates reported on 2 clusters')
    expect(html).toContain('platform-guardrails/guardrails')
    expect(html).toContain('Clusters with the same planned actions are grouped together.')
    expect(html).not.toContain('Same reported plan')
    expect(html).not.toContain('Diffs withheld')
    expect(html).toContain('apps/cfg')
    expect(html).toContain('apps/obsolete')
    expect(html).not.toContain('--- a')
  })

  it('groups unchanged reports without inferring that the dry run found no changes', () => {
    const groups: SveltosPlanGroup[] = [
      {
        previewState: 'clean',
        summary: 'No changes reported',
        entries: { items: [], total: 0 },
        targets: { items: [spoke('spoke-a'), spoke('spoke-b')], total: 2 },
      },
    ]
    const html = renderToStaticMarkup(<SveltosPlanOverview groups={groups} unavailableCount={0} />)
    expect(html).toContain('No changes reported on 2 clusters')
    expect(html).not.toContain('No changes reported reported')
  })

  it('reports unavailable and pending clusters separately', () => {
    const groups: SveltosPlanGroup[] = [
      { ...quotasPlan, targets: { items: [spoke('spoke-a')], total: 1 } },
      { summary: 'Plan pending', pending: ['Resources'], entries: { items: [], total: 0 }, targets: { items: [spoke('spoke-c')], total: 1 } },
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

  it('shows the removal-preview notice once per target and group, owner-unresolved copy, and omitted groups', () => {
    const targetHtml = renderToStaticMarkup(
      <SveltosTargetEvidence
        dryRun
        plan={{
          detail: 'structure',

          previewState: 'changes',
          summary: '1 update',
          removalPreviewPending: true,
          entries: { items: [{ source: 'resources', action: 'Update', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'cfg' } }], total: 1 },
        }}
      />,
    )
    expect(targetHtml).toContain('Dry-run plan: 1 update')
    expect(targetHtml).toContain("Structure only: Radar couldn&#x27;t verify whether this profile reads from a Secret, so diffs need access to ClusterReports.")
    expect(targetHtml.match(/Awaiting a removal preview from Sveltos\./g)).toHaveLength(1)

    const overviewHtml = renderToStaticMarkup(
      <SveltosPlanOverview
        groups={[{
          detail: 'structure',

          previewState: 'changes',
          summary: '1 update',
          removalPreviewPending: true,
          entries: { items: [], total: 1 },
          targets: { items: [], total: 5 },
        }]}
        omittedGroups={3}
        truncated
      />,
    )
    expect(overviewHtml).toContain('1 update reported on 5 clusters')
    expect(overviewHtml.match(/Awaiting a removal preview from Sveltos\./g)).toHaveLength(1)
    expect(overviewHtml).toContain("Radar couldn&#x27;t verify whether this profile reads from a Secret, so diffs need access to ClusterReports.")
    expect(overviewHtml).toContain('3 additional plan groups omitted to fit the response size limit.')
  })

  it('renders secret_source_profile withheld entries using typed withheldContent without a Structure only badge', () => {
    const plan: SveltosPlan = {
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
      <SveltosTargetEvidence dryRun plan={plan} />,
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

  it('exposes the full Helm repository URL in the applied chart title', () => {
    const repositoryURL = 'https://stefanprodan.github.io/podinfo'
    const appliedHtml = renderToStaticMarkup(
      <SveltosAppliedList
        charts={[{ releaseNamespace: 'podinfo', releaseName: 'podinfo', chartVersion: '6.17.0', repositoryURL, lastAppliedTime: '2026-12-06T12:00:00Z' }]}
      />,
    )
    expect(appliedHtml).toContain(`title="${repositoryURL}"`)
  })

  it('qualifies historical applied inventory and omits live resource links', async () => {
    const host = document.createElement('div')
    const root = createRoot(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    try {
      await act(async () => root.render(
        <SveltosTargetEvidence
          dryRun={false}
          applied={{
            appliedState: 'recorded',
            historical: true,
            resources: { items: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'default', name: 'web' }, deploymentType: 'Local' }], total: 1 },
            charts: { items: [{ releaseNamespace: 'default', releaseName: 'podinfo' }], total: 1 },
          }}
          renderAppliedResource={(r) => <a href="#live-resource">{r.ref.name}</a>}
          renderAppliedChart={(c) => <a href="#live-chart">{c.releaseName}</a>}
        />,
      ))
      const toggle = [...host.querySelectorAll('button')].find(el => el.textContent?.includes('Applied (recorded by Sveltos): 1 Helm release · 1 object'))!
      await act(async () => toggle.click())
      expect(host.textContent).toContain('Recorded before the current cluster registration; awaiting reconciliation.')
      expect(host.textContent).toContain('default/web')
      expect(host.textContent).toContain('default/podinfo')
      expect(host.querySelector('a[href="#live-resource"], a[href="#live-chart"]')).toBeNull()
    } finally {
      await act(async () => root.unmount())
      vi.unstubAllGlobals()
    }
  })
})
