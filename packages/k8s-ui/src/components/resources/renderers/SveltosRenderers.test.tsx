// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  type SveltosClusterDrawerFacts,
  type SveltosProfileDeliverySummary,
  type SveltosProfileDrawerFacts,
  type SveltosSummaryDrawerFacts,
} from '../../gitops/sveltos-display'
import { SveltosProfileConfigView } from '../../gitops/SveltosProfileConfigView'
import { SveltosTargetDiagnostics, type SveltosTargetDiagnosticsData } from '../../gitops/SveltosTargetDiagnostics'
import { ResourceRendererDispatch, diagnoseHealthHint, getResourceStatus } from '../../shared/ResourceRendererDispatch'
import {
  SveltosClusterRenderer,
  SveltosClusterSummaryRenderer,
  SveltosProfileFacts,
  SveltosProfileRenderer,
} from './SveltosRenderers'
import {
  SveltosClassifierRenderer,
  SveltosClusterConfigurationRenderer,
  SveltosClusterReportRenderer,
  SveltosClusterSetRenderer,
} from './SveltosExtraRenderers'
import { SveltosTile, SveltosTileGrid } from './SveltosRendererLayout'

const failedInstallFacts: SveltosTargetDiagnosticsData = {
  paused: false,
  features: [
    {
      featureID: 'Helm',
      status: 'Failed',
      failing: true,
      failureMessage: 'chart=podinfo/podinfo, releaseNamespace=podinfo, releaseName=podinfo: no chart version found for podinfo-99.0.0',
      consecutiveFailures: 3,
    },
  ],
  helmReleases: [
    {
      releaseNamespace: 'podinfo',
      releaseName: 'podinfo',
      status: 'Install failed',
      rawStatus: 'Managing',
      failureMessage: 'no chart version found for podinfo-99.0.0',
      repeatsFeatureFailure: true,
    },
  ],
}

describe('SveltosRenderers', () => {
  it('suppresses repeated release failure when repeatsFeatureFailure is true and shows derived status', () => {
    const html = renderToStaticMarkup(<SveltosTargetDiagnostics facts={failedInstallFacts} />)

    expect(html).toContain('Install failed')
    expect(html).not.toContain('Managing')
    expect(html.match(/no chart version found for podinfo-99\.0\.0/g)).toHaveLength(1)
    expect(html).toContain('chart=podinfo/podinfo, releaseNamespace=podinfo, releaseName=podinfo:')
    expect(html).toContain('3 attempts failed in a row')
  })

  it('keeps distinct release failures when repeatsFeatureFailure is false', () => {
    const facts: SveltosTargetDiagnosticsData = {
      ...failedInstallFacts,
      helmReleases: [
        {
          releaseNamespace: 'podinfo',
          releaseName: 'podinfo',
          status: 'Reconciliation failed',
          rawStatus: 'Managing',
          chartVersion: '6.17.0',
          failureMessage: 'no chart version found for podinfo-99.0.0',
          repeatsFeatureFailure: true,
        },
        {
          releaseNamespace: 'podinfo',
          releaseName: 'another-release',
          status: 'Reconciliation failed',
          rawStatus: 'Managing',
          failureMessage: 'A separate Helm error',
          repeatsFeatureFailure: false,
        },
      ],
    }
    const html = renderToStaticMarkup(<SveltosTargetDiagnostics facts={facts} />)

    expect(html).toContain('Reconciliation failed')
    expect(html).toContain('A separate Helm error')
    expect(html).not.toContain('Install failed')
  })

  it('renders server-derived retrying feature status and dependency blockers', () => {
    const facts: SveltosTargetDiagnosticsData = {
      dependencies: 'ClusterProfile podinfo is a dependency and it is not fully deployed yet.',
      dependencyBlockers: ['podinfo'],
      features: [
        {
          featureID: 'Resources',
          status: 'Failed · retrying',
          failing: true,
          retrying: true,
          failureMessage: 'namespace "canary-missing-ns" not found',
          consecutiveFailures: 2,
        },
      ],
    }
    const html = renderToStaticMarkup(<SveltosTargetDiagnostics facts={facts} onOpenDependency={() => {}} />)

    expect(html).toContain('Failed · retrying')
    expect(html).toContain('namespace &quot;canary-missing-ns&quot; not found')
    expect(html).toContain('Dependencies')
    expect(html).toContain('Open podinfo on this cluster')
  })

  it('omits Dependencies section when Go omitted routine dependency strings', () => {
    const html = renderToStaticMarkup(<SveltosTargetDiagnostics facts={failedInstallFacts} />)
    expect(html).not.toContain('Dependencies')
  })

  it('renders drawer facts from resourceReadResponse.sveltos for profile, summary, and cluster', () => {
    const profileFacts: SveltosProfileDrawerFacts = {
      matchingCount: 2,
      syncMode: 'DryRun',
      modeNote: 'Dry run · nothing applied',
      paused: true,
      pauseAnnotationPresent: true,
      pauseState: 'pause-requested',
      reconciliationLabel: 'Pause requested',
      maxUpdate: '1',
      tier: 100,
      dependsOn: ['platform-guardrails'],
      specSummary: {
        clusterSelector: { matchLabels: { env: 'prod' } },
        clusterRefs: [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }],
        setRefs: ['prod-set'],
        suspensionReason: 'ClusterProfile is paused',
      },
    }
    const profileHtml = renderToStaticMarkup(<SveltosProfileRenderer data={{ kind: 'ClusterProfile' }} facts={profileFacts} />)
    expect(profileHtml).toContain('Matching clusters')
    expect(profileHtml).toContain('Dry run')
    expect(profileHtml).toContain('Nothing applied')
    expect(profileHtml).not.toContain('Dry run · nothing applied')
    expect(profileHtml).toContain('Pause requested')
    expect(profileHtml).toContain('ClusterProfile is paused')
    expect(profileHtml).toContain('fleet/spoke-a')

    const summaryFacts: SveltosSummaryDrawerFacts = {
      target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      paused: false,
      features: [{ featureID: 'Resources', status: 'Provisioned', lastAppliedTime: '2026-12-05T21:04:21Z' }],
    }
    const summaryHtml = renderToStaticMarkup(<SveltosClusterSummaryRenderer facts={summaryFacts} />)
    expect(summaryHtml).toContain('fleet/spoke-a')
    expect(summaryHtml).toContain('Provisioned')

    const clusterFacts: SveltosClusterDrawerFacts = {
      ready: false,
      disconnected: true,
      connectionStatus: 'Down',
      failureMessage: 'connection refused',
      kubernetesVersion: 'v1.35.9',
      paused: false,
      pullMode: true,
      agentLastReportTime: '2026-12-05T21:04:21Z',
    }
    const clusterHtml = renderToStaticMarkup(<SveltosClusterRenderer facts={clusterFacts} />)
    expect(clusterHtml).toContain('connection refused')
    expect(clusterHtml).toContain('Disconnected')
    expect(clusterHtml).toContain('Pull')
    expect(clusterHtml).toContain('v1.35.9')
  })

  it('shows a quiet shortened note instead of none configured when envelopeTruncated names cut sections', () => {
    const html = renderToStaticMarkup(
      <SveltosProfileFacts
        facts={{
          kind: 'ClusterProfile',
          specSummary: {
            clusterRefs: [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }],
            clusterRefsTotal: 80,
          },
          envelopeTruncated: ['specSummary.clusterSelector.matchLabels', 'specSummary.clusterRefs', 'dependsOn'],
        }}
      />,
    )
    expect(html).not.toContain('No label selector specified')
    expect(html).toContain('List shortened (showing 1 of 80)')
    expect(html).toContain('List shortened')
  })

  it('dispatches ResourceRendererDispatch to Sveltos renderers using resourceReadResponse.sveltos facts', () => {
    const profileHtml = renderToStaticMarkup(
      <ResourceRendererDispatch
        resource={{ kind: 'clusterprofiles', namespace: '', name: 'canary-config', group: SVELTOS_CONFIG_GROUP }}
        data={{ apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`, kind: 'ClusterProfile', metadata: { name: 'canary-config' } }}
        sveltos={{
          profile: {
            matchingCount: 2,
            syncMode: 'Continuous',
            paused: false,
            pauseAnnotationPresent: false,
            pauseState: 'active',
            specSummary: {},
          },
        }}
        onCopy={() => {}}
        copied={null}
        showCommonSections={false}
      />,
    )
    expect(profileHtml).toContain('Targeting and sources')
    expect(profileHtml).toContain('Matching clusters')

    const summaryHtml = renderToStaticMarkup(
      <ResourceRendererDispatch
        resource={{ kind: 'clustersummaries', namespace: 'fleet', name: 'canary-config-spoke-a', group: SVELTOS_CONFIG_GROUP }}
        data={{ apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`, kind: 'ClusterSummary', metadata: { name: 'canary-config-spoke-a', namespace: 'fleet' } }}
        sveltos={{
          summary: {
            target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
            paused: false,
            features: [{ featureID: 'Resources', status: 'Failed · retrying', failing: true, retrying: true }],
          },
        }}
        onCopy={() => {}}
        copied={null}
        showCommonSections={false}
      />,
    )
    expect(summaryHtml).toContain('Sveltos delivery')
    expect(summaryHtml).toContain('Failed · retrying')

    const clusterHtml = renderToStaticMarkup(
      <ResourceRendererDispatch
        resource={{ kind: 'sveltosclusters', namespace: 'fleet', name: 'spoke-a', group: SVELTOS_CLUSTER_GROUP }}
        data={{ apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`, kind: 'SveltosCluster', metadata: { name: 'spoke-a', namespace: 'fleet' } }}
        sveltos={{
          cluster: {
            ready: true,
            disconnected: false,
            connectionStatus: 'Healthy',
            kubernetesVersion: 'v1.35.9',
            paused: false,
            pullMode: false,
            kubeconfigSecret: 'spoke-a-sveltos-kubeconfig',
          },
        }}
        onCopy={() => {}}
        copied={null}
        showCommonSections={false}
      />,
    )
    expect(clusterHtml).toContain('Configuration')
    expect(clusterHtml).toContain('Connected')
    expect(clusterHtml).toContain('spoke-a-sveltos-kubeconfig')
  })

  it('derives SveltosCluster header status strictly from Go cluster facts, never raw status', () => {
    const rawHealthy = {
      apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
      kind: 'SveltosCluster',
      metadata: { name: 'spoke-a', namespace: 'fleet' },
      status: { connectionStatus: 'Healthy', ready: false },
    }
    // Without Go facts, TS does not classify raw status.
    expect(getResourceStatus('sveltosclusters', rawHealthy)).toBeNull()
    expect(diagnoseHealthHint('sveltosclusters', rawHealthy)).toBe('unknown')

    // Go says ready=false / disconnected=true even though raw connectionStatus is Healthy.
    const disconnectedFacts = {
      cluster: {
        ready: false,
        disconnected: true,
        connectionStatus: 'Healthy',
        paused: false,
        pullMode: false,
      },
    }
    expect(getResourceStatus('sveltosclusters', rawHealthy, disconnectedFacts)).toMatchObject({
      text: 'Not ready',
      level: 'unhealthy',
    })
    expect(diagnoseHealthHint('sveltosclusters', rawHealthy, disconnectedFacts)).toBe('problem')

    expect(getResourceStatus('sveltosclusters', rawHealthy, {
      cluster: { ready: false, disconnected: true, connectionStatus: 'Down', paused: false, pullMode: false },
    })).toMatchObject({ text: 'Disconnected', level: 'unhealthy' })

    expect(getResourceStatus('sveltosclusters', rawHealthy, {
      cluster: { ready: true, disconnected: false, connectionStatus: 'Healthy', paused: false, pullMode: false },
    })).toMatchObject({ text: 'Connected', level: 'healthy' })
  })

  it('renders inline feature drift summary with earlier detections and unreconciled status', () => {
    const html = renderToStaticMarkup(
      <SveltosTargetDiagnostics
        facts={{
          features: [
            {
              featureID: 'Resources',
              status: 'Provisioned',
              drift: {
                lastDetected: '2026-12-06T12:05:00Z',
                reconciled: false,
                truncated: true,
                latest: [{ kind: 'ConfigMap', namespace: 'app', name: 'cfg', detectedTime: '2026-12-06T12:05:00Z' }],
                other: [{ kind: 'Deployment', namespace: 'app', name: 'web', detectedTime: '2026-12-06T11:00:00Z' }],
                otherLabel: 'Earlier',
              },
            },
          ],
        }}
      />,
    )
    expect(html).toContain('Drift last detected')
    expect(html).toContain('on ConfigMap app/cfg and more')
    expect(html).toContain('Earlier:')
    expect(html).toContain('Deployment app/web')
    expect(html).toContain('not reapplied yet')
  })

  it.each([
    ['ClusterProfile' as const, 'ClusterProfile is paused'],
    ['Profile' as const, 'Profile is paused'],
  ])('renders Go pause suspension on a %s as Paused', (kind, suspensionReason) => {
    const html = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind }}
        facts={{
          matchingCount: 0,
          syncMode: 'Continuous',
          paused: true,
          pauseAnnotationPresent: true,
          pauseState: 'paused',
          reconciliationLabel: 'Paused',
          specSummary: { suspensionReason },
        }}
      />,
    )
    expect(html).toContain('Paused')
    expect(html).toContain(suspensionReason)
    expect(html).not.toContain('Suspended')
  })

  it('renders Go pauseState labels for Profile Paused, ClusterProfile Pause requested, Resume requested, and Suspended', () => {
    const profileHtml = renderToStaticMarkup(
      <SveltosProfileFacts
        facts={{
          kind: 'Profile',
          pauseState: 'paused',
          reconciliationLabel: 'Paused',
          specSummary: {},
        }}
      />,
    )
    expect(profileHtml).toContain('Paused')
    expect(profileHtml).not.toContain('Pause requested')

    const requestedHtml = renderToStaticMarkup(
      <SveltosProfileFacts
        facts={{
          kind: 'ClusterProfile',
          pauseState: 'pause-requested',
          reconciliationLabel: 'Pause requested',
          specSummary: {},
        }}
      />,
    )
    expect(requestedHtml).toContain('Pause requested')

    const resumeHtml = renderToStaticMarkup(
      <SveltosProfileFacts
        facts={{
          kind: 'ClusterProfile',
          pauseState: 'resume-requested',
          reconciliationLabel: 'Resume requested',
          specSummary: { suspensionReason: 'ClusterProfile is paused' },
        }}
      />,
    )
    expect(resumeHtml).toContain('Resume requested')

    const suspendedHtml = renderToStaticMarkup(
      <SveltosProfileFacts
        facts={{
          kind: 'ClusterProfile',
          pauseState: 'suspended',
          reconciliationLabel: 'Suspended',
          specSummary: { suspensionReason: 'Waiting for operator review' },
        }}
      />,
    )
    expect(suspendedHtml).toContain('Suspended')
    expect(suspendedHtml).toContain('Waiting for operator review')
  })

  it('derives header status for ClusterSummary and ClusterProfile/Profile from Go/delivery facts', () => {
    const summaryObj = {
      apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
      kind: 'ClusterSummary',
      metadata: { namespace: 'fleet', name: 'canary-spoke-a' },
    }
    expect(getResourceStatus('clustersummaries', summaryObj)).toBeNull()
    expect(getResourceStatus('clustersummaries', summaryObj, {
      summary: { state: 'failed', stateLabel: 'Failed', paused: false, features: [] },
    })).toMatchObject({ text: 'Failed', level: 'unhealthy' })
    expect(getResourceStatus('clustersummaries', summaryObj, {
      summary: { state: 'delivered', stateLabel: 'Delivered', paused: false, features: [] },
    })).toMatchObject({ text: 'Delivered', level: 'healthy' })

    const profileObj = {
      apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
      kind: 'ClusterProfile',
      metadata: { name: 'canary-config' },
    }
    // While delivery is loading/unavailable for an active profile, return null (no fake zeros).
    expect(getResourceStatus('clusterprofiles', profileObj, {
      profile: {
        matchingCount: 2,
        syncMode: 'Continuous',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        specSummary: {},
      },
    })).toBeNull()

    const haltedDelivery: SveltosProfileDeliverySummary = {
      counts: { total: 2, failed: 1, waiting: 1 },
      worst: 'failed',
      boardState: 'failed',
      rolloutHalted: true,
      targetsTotal: 2,
      targets: [],
    }
    expect(getResourceStatus('clusterprofiles', profileObj, { delivery: haltedDelivery })).toMatchObject({
      text: 'Failed',
      level: 'unhealthy',
    })
    expect(diagnoseHealthHint('clusterprofiles', profileObj, { delivery: haltedDelivery })).toBe('problem')
  })

  it('renders ClusterProfile delivery tiles, worst targets, payload sources, humanized sync mode, and DryRun actions', () => {
    const delivery: SveltosProfileDeliverySummary = {
      counts: { total: 6, delivered: 4, failed: 1, waiting: 1 },
      worst: 'failed',
      boardState: 'failed',
      rolloutHalted: true,
      rolloutHaltedBy: [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }],
      targetsTotal: 6,
      targets: Array.from({ length: 6 }, (_, i) => ({
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: `spoke-${i + 1}` },
        state: i === 0 ? 'failed' : i === 1 ? 'waiting' : 'delivered',
        reason: i === 0 ? 'chart podinfo-99.0.0 not found' : undefined,
      })),
    }
    const facts: SveltosProfileDrawerFacts = {
      matchingCount: 6,
      syncMode: 'ContinuousWithDriftDetection',
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      maxUpdate: '1',
      tier: 50,
      dependsOn: ['baseline'],
      specSummary: {
        clusterSelector: { matchLabels: { env: 'prod' } },
        helmCharts: [{ chartName: 'podinfo/podinfo', chartVersion: '6.17.0', releaseNamespace: 'podinfo', releaseName: 'podinfo' }],
        policyRefs: [{ kind: 'ConfigMap', namespace: 'fleet', name: 'guardrails' }],
        kustomizationRefs: [{ kind: 'GitRepository', namespace: 'flux-system', name: 'infra', path: './base' }],
      },
    }

    const drawerHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'canary-config' } }}
        facts={facts}
        delivery={delivery}
        onNavigate={() => {}}
        onNavigateGitOpsPath={() => {}}
      />,
    )
    expect(drawerHtml).toContain('4/6 delivered')
    expect(drawerHtml).toContain('Continuous, with drift detection')
    expect(drawerHtml).not.toContain('ContinuousWithDriftDetection')
    expect(drawerHtml).toContain('Rollout halted')
    expect(drawerHtml).toContain('status-alert')
    expect(drawerHtml).not.toContain('bg-amber-50')
    expect(drawerHtml).not.toContain('bg-red-50')
    expect(drawerHtml).toContain('Open in GitOps')
    expect(drawerHtml).toContain('All 6 clusters in GitOps')
    expect(drawerHtml).toContain('fleet/spoke-1')
    expect(drawerHtml).toContain('fleet/spoke-5')
    expect(drawerHtml).not.toContain('fleet/spoke-6')
    expect(drawerHtml).toContain('podinfo/podinfo')
    expect(drawerHtml).toContain('fleet/guardrails')
    expect(drawerHtml).toContain('./base')

    // When the host header already has an "Open in GitOps" chip, suppress the duplicate button
    const dedupedDrawerHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'canary-config' } }}
        facts={facts}
        delivery={delivery}
        onNavigate={() => {}}
        onNavigateGitOpsPath={() => {}}
        headerHasGitOpsLink
      />,
    )
    expect(dedupedDrawerHtml).not.toContain('Open in GitOps')
    expect(dedupedDrawerHtml).toContain('All 6 clusters in GitOps')

    // Fullscreen shows up to 20 targets
    const fullHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'canary-config' } }}
        facts={facts}
        delivery={delivery}
        expanded
        onNavigate={() => {}}
        onNavigateGitOpsPath={() => {}}
        headerHasGitOpsLink
      />,
    )
    expect(fullHtml).toContain('fleet/spoke-6')
    expect(fullHtml).not.toContain('Open in GitOps')

    // The drawer header carries the dry-run plan link, so the body adds no button
    const dryRunHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'team-quotas' } }}
        facts={{ ...facts, syncMode: 'DryRun', modeNote: 'Dry run · nothing applied' }}
        onNavigateGitOpsPath={() => {}}
        headerHasGitOpsLink
      />,
    )
    expect(dryRunHtml).not.toContain('Open dry-run plan')
    expect(dryRunHtml).not.toContain('Open in GitOps')
    const dryRunNoHeaderHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'team-quotas' } }}
        facts={{ ...facts, syncMode: 'DryRun', modeNote: 'Dry run · nothing applied' }}
        onNavigateGitOpsPath={() => {}}
      />,
    )
    expect(dryRunNoHeaderHtml).toContain('Open dry-run plan')
    expect(dryRunHtml).not.toContain('Needs attention')
  })

  it('drops an optimistic-concurrency conflict beside another failure on a ClusterSummary', () => {
    const conflictMsg = 'Operation cannot be fulfilled on clustersummaries.config.projectsveltos.io "podinfo": the object has been modified; please apply your changes to the latest version and try again'
    const htmlWithFeatureFailure = renderToStaticMarkup(
      <SveltosTargetDiagnostics
        facts={{
          profileFailure: conflictMsg,
          features: [
            {
              featureID: 'Helm',
              status: 'Failed',
              failing: true,
              failureMessage: 'chart podinfo-99.0.0 not found',
              consecutiveFailures: 5,
            },
          ],
        }}
      />,
    )
    expect(htmlWithFeatureFailure).toContain('chart podinfo-99.0.0 not found')
    expect(htmlWithFeatureFailure).not.toContain('the object has been modified')
    expect(htmlWithFeatureFailure).not.toContain('Profile reconciliation failed for this cluster')

    // When it is the only failure, it stays prominent.
    const htmlOnlyConflict = renderToStaticMarkup(
      <SveltosTargetDiagnostics
        facts={{
          profileFailure: conflictMsg,
          features: [{ featureID: 'Helm', status: 'Provisioned' }],
        }}
      />,
    )
    expect(htmlOnlyConflict).toContain('Profile reconciliation failed for this cluster')

    // The drawer header carries the profile link, so the body adds no button
    const summaryHtml = renderToStaticMarkup(
      <SveltosClusterSummaryRenderer
        data={{
          metadata: {
            namespace: 'fleet',
            name: 'podinfo-sveltos-spoke-a',
            ownerReferences: [{ apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`, kind: 'ClusterProfile', name: 'podinfo' }],
          },
        }}
        facts={{
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          state: 'failed',
          stateLabel: 'Failed',
          paused: false,
          features: [{ featureID: 'Helm', status: 'Failed', failing: true, lastAppliedTime: '2026-12-05T21:04:21Z' }],
        }}
        onNavigate={() => {}}
        onNavigateGitOpsPath={() => {}}
      />,
    )
    expect(summaryHtml).not.toContain('Open profile on this cluster')
    // Tiles name the cluster and the profile, like the ClusterReport drawer; the state lives in the header.
    expect(summaryHtml).not.toContain('Delivery state')
    expect(summaryHtml).toContain('Profile')
    expect(summaryHtml.match(/Last reconciled/g)).toHaveLength(1)
    expect(summaryHtml).not.toContain('Last activity')

    const healthySummaryHtml = renderToStaticMarkup(
      <SveltosClusterSummaryRenderer
        facts={{
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          state: 'delivered',
          stateLabel: 'Delivered',
          paused: false,
          features: [{ featureID: 'Resources', status: 'Provisioned', lastAppliedTime: '2026-12-05T21:04:21Z' }],
        }}
      />,
    )
    expect(healthySummaryHtml).not.toContain('Delivery state')
    expect(healthySummaryHtml).toContain('spoke-a')
  })

  it('renders SveltosCluster with a clickable kubeconfig Secret link and no body navigation button', () => {
    const html = renderToStaticMarkup(
      <SveltosClusterRenderer
        data={{ metadata: { namespace: 'fleet', name: 'spoke-b' } }}
        facts={{
          ready: true,
          disconnected: false,
          connectionStatus: 'Healthy',
          kubernetesVersion: 'v1.35.9',
          paused: false,
          pullMode: false,
          kubeconfigSecret: 'spoke-b-sveltos-kubeconfig',
        }}
        onNavigate={() => {}}
        onNavigateGitOpsPath={() => {}}
      />,
    )
    expect(html).toContain('Connected')
    expect(html).not.toContain('>Ready<')
    expect(html).not.toContain('Sveltos reports Ready')
    expect(html).not.toContain('View managed cluster')
    expect(html).toContain('Configuration')
    expect(html).toContain('spoke-b-sveltos-kubeconfig')
    expect(html).toContain('<button')

    // When Sveltos ready disagrees with connectionStatus, show a muted note under Connection
    const readyTrueDownHtml = renderToStaticMarkup(
      <SveltosClusterRenderer
        data={{ metadata: { namespace: 'fleet', name: 'spoke-c' } }}
        facts={{
          ready: true,
          disconnected: true,
          connectionStatus: 'Down',
          paused: false,
          pullMode: false,
        }}
      />,
    )
    expect(readyTrueDownHtml).toContain('Disconnected')
    expect(readyTrueDownHtml).toContain('Sveltos reports Ready: Yes')

    const readyFalseHealthyHtml = renderToStaticMarkup(
      <SveltosClusterRenderer
        data={{ metadata: { namespace: 'fleet', name: 'spoke-d' } }}
        facts={{
          ready: false,
          disconnected: true,
          connectionStatus: 'Healthy',
          paused: false,
          pullMode: false,
        }}
      />,
    )
    expect(readyFalseHealthyHtml).toContain('Not ready')
    expect(readyFalseHealthyHtml).toContain('Sveltos reports Ready: No')

    // When ready=false and connectionStatus=Down agree, show nothing extra
    const readyFalseDownHtml = renderToStaticMarkup(
      <SveltosClusterRenderer
        data={{ metadata: { namespace: 'fleet', name: 'spoke-e' } }}
        facts={{
          ready: false,
          disconnected: true,
          connectionStatus: 'Down',
          paused: false,
          pullMode: false,
        }}
      />,
    )
    expect(readyFalseDownHtml).toContain('Disconnected')
    expect(readyFalseDownHtml).not.toContain('Sveltos reports Ready')
  })

  it('renders ClusterConfiguration inventory grouped by profile and explicit empty state', () => {
    const populatedHtml = renderToStaticMarkup(
      <SveltosClusterConfigurationRenderer
        data={{
          apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
          kind: 'ClusterConfiguration',
          metadata: {
            namespace: 'fleet',
            name: 'sveltos--spoke-a',
            labels: { 'projectsveltos.io/cluster-name': 'spoke-a', 'projectsveltos.io/cluster-type': 'Sveltos' },
          },
          status: {
            clusterProfileResources: [
              {
                clusterProfileName: 'podinfo',
                Features: [
                  {
                    featureID: 'Helm',
                    charts: [{ releaseName: 'podinfo', namespace: 'podinfo', chartVersion: '6.17.0' }],
                  },
                ],
              },
            ],
            profileResources: [
              {
                profileName: 'team-a',
                Features: [
                  {
                    featureID: 'Resources',
                    resources: [{ group: '', kind: 'ConfigMap', namespace: 'app', name: 'cfg' }],
                  },
                ],
              },
            ],
          },
        }}
        onNavigate={() => {}}
        onNavigateGitOpsPath={() => {}}
      />,
    )
    expect(populatedHtml).toContain('fleet/spoke-a')
    expect(populatedHtml).toContain('Recorded by Sveltos')
    expect(populatedHtml).toContain('podinfo')
    expect(populatedHtml).toContain('6.17.0')
    expect(populatedHtml).toContain('fleet/team-a')
    expect(populatedHtml).toContain('ConfigMap')
    expect(populatedHtml).toContain('app/cfg')

    const emptyHtml = renderToStaticMarkup(
      <SveltosClusterConfigurationRenderer
        data={{
          apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
          kind: 'ClusterConfiguration',
          metadata: { namespace: 'fleet', name: 'sveltos--empty' },
        }}
      />,
    )
    expect(emptyHtml).toContain('Sveltos recorded nothing here yet')
  })

  it('renders Sveltos ClusterReport entries, keeps Secret diffs withheld, and ignores openreports.io ClusterReport', () => {
    const sveltosReport = {
      apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
      kind: 'ClusterReport',
      metadata: {
        namespace: 'fleet',
        name: 'team-quotas--sveltos--spoke-a',
        labels: { 'projectsveltos.io/cluster-type': 'Sveltos' },
        ownerReferences: [{ apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`, kind: 'ClusterProfile', name: 'team-quotas' }],
      },
      spec: { clusterNamespace: 'fleet', clusterName: 'spoke-a' },
      status: {
        releaseReports: [
          {
            action: 'Upgrade',
            releaseNamespace: 'podinfo',
            releaseName: 'podinfo',
            chartVersion: '6.18.0',
            message: '--- old\n+++ new\n-secretToken: leaked',
          },
        ],
        resourceReports: [
          {
            action: 'Update',
            message: '--- deployed\n+++ proposed\n-cpu: 40\n+cpu: 60',
            resource: { group: '', kind: 'ConfigMap', namespace: 'platform', name: 'team-quotas' },
          },
          {
            action: 'Update',
            message: '--- deployed\n+++ proposed\n-apiKey: topsecret',
            resource: { group: '', kind: 'Secret', namespace: 'platform', name: 'quota-api-key' },
          },
        ],
      },
    }

    const html = renderToStaticMarkup(
      <SveltosClusterReportRenderer
        data={sveltosReport}
        onNavigate={() => {}}
        onNavigateGitOpsPath={() => {}}
      />,
    )
    expect(html).toContain('fleet/spoke-a')
    expect(html).toContain('team-quotas')
    expect(html).not.toContain('View plan in GitOps')
    expect(html).toContain('ConfigMap')
    expect(html).toContain('platform/team-quotas')
    expect(html).toContain('Radar withholds this diff: it holds the contents of a Secret.')
    expect(html).toContain('Radar withholds this values diff: rendered Helm values can include data read from Secrets.')
    expect(html).not.toContain('topsecret')
    expect(html).not.toContain('leaked')
    expect(html).not.toContain('<details')
    expect(getResourceStatus('clusterreports', sveltosReport)).toMatchObject({ text: '3 changes', level: 'neutral' })

    // Structure-only ClusterReport shows the same withheld-access note as the Plan tab
    const structureOnlyReport = {
      apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
      kind: 'ClusterReport',
      metadata: {
        namespace: 'fleet',
        name: 'team-quotas--sveltos--spoke-a',
        labels: { 'projectsveltos.io/cluster-type': 'Sveltos' },
        ownerReferences: [{ apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`, kind: 'ClusterProfile', name: 'team-quotas' }],
      },
      spec: { clusterNamespace: 'fleet', clusterName: 'spoke-a' },
      status: {
        resourceReports: [
          { action: 'Update', resource: { group: '', kind: 'ConfigMap', namespace: 'platform', name: 'team-quotas' } },
        ],
      },
    }
    const structureOnlyHtml = renderToStaticMarkup(
      <SveltosClusterReportRenderer data={structureOnlyReport} facts={{ detail: 'structure' }} />,
    )
    expect(structureOnlyHtml).toContain('Structure only')
    expect(structureOnlyHtml).toContain("Radar couldn&#x27;t verify whether this profile reads from a Secret, so diffs need access to ClusterReports.")
    expect(structureOnlyHtml).toContain('platform/team-quotas')

    const secretSourceReport = {
      ...structureOnlyReport,
      status: {
        resourceReports: [
          {
            action: 'Update',
            message: "Radar withheld this diff: this profile deploys content read from a Secret, and you can't read its ClusterReports.",
            resource: { group: '', kind: 'ConfigMap', namespace: 'platform', name: 'team-quotas' },
          },
        ],
      },
    }
    const secretSourceHtml = renderToStaticMarkup(
      <SveltosClusterReportRenderer data={secretSourceReport} facts={{ detail: 'full' }} />,
    )
    expect(secretSourceHtml).not.toContain('Structure only')
    expect(secretSourceHtml).toContain("Radar withholds this diff: this profile deploys content read from a Secret, and you can&#x27;t read its ClusterReports.")

    // openreports.io ClusterReport must NOT match Sveltos renderer or status
    const openReport = {
      apiVersion: 'openreports.io/v1alpha1',
      kind: 'ClusterReport',
      metadata: { name: 'polr-1' },
      summary: { pass: 5 },
    }
    expect(getResourceStatus('clusterreports', openReport)).toBeNull()
    const openReportHtml = renderToStaticMarkup(
      <ResourceRendererDispatch
        resource={{ kind: 'clusterreports', namespace: '', name: 'polr-1', group: 'openreports.io' }}
        data={openReport}
        onCopy={() => {}}
        copied={null}
        showCommonSections={false}
      />,
    )
    expect(openReportHtml).not.toContain('View plan in GitOps')
    expect(openReportHtml).not.toContain('Reported changes')
  })

  it('renders ClusterSet/Set membership honestly distinguishing absent status from zero', () => {
    const populatedSet = {
      apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
      kind: 'ClusterSet',
      metadata: { name: 'tier-1' },
      spec: {
        clusterSelector: { matchLabels: { tier: '1' } },
        clusterRefs: [{ apiVersion: `${SVELTOS_CAPI_GROUP}/v1beta1`, kind: 'Cluster', namespace: 'prod', name: 'capi-1' }],
        maxReplicas: 1,
      },
      status: {
        selectedClusterRefs: [{ apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }],
        matchingClusterRefs: [
          { apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          { apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        ],
      },
    }
    const html = renderToStaticMarkup(<SveltosClusterSetRenderer data={populatedSet} onNavigate={() => {}} />)
    expect(html).toContain('Selected members')
    expect(html).toContain('Max 1')
    expect(html).not.toContain('Selection limit')
    expect(html).not.toContain('maxReplicas')
    expect(html).toContain('fleet/spoke-a')
    expect(html).toContain('Matching, not selected (1)')
    expect(html).toContain('fleet/spoke-b')
    expect(html).toContain('prod/capi-1')
    expect(html).toContain('tier=1')
    expect(getResourceStatus('clustersets', populatedSet)).toMatchObject({ text: '1/1 selected', level: 'healthy' })

    const noStatusSet = {
      apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
      kind: 'Set',
      metadata: { namespace: 'fleet', name: 'team-set' },
      spec: { clusterSelector: { matchLabels: { team: 'a' } } },
    }
    const noStatusHtml = renderToStaticMarkup(<SveltosClusterSetRenderer data={noStatusSet} />)
    expect(noStatusHtml).toContain('Not reported yet')
    expect(noStatusHtml).toContain('No limit')
    expect(noStatusHtml).not.toContain('Selection limit')
    expect(getResourceStatus('sets', noStatusSet)).toBeNull()
  })

  it('renders Classifier labels first, v1beta1 deployedResourceConstraint selectors/Lua, and merges machingClusterStatuses with clusterInfo failures', () => {
    const classifier = {
      apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
      kind: 'Classifier',
      metadata: { name: 'default-classifier' },
      spec: {
        classifierLabels: [{ key: 'env', value: 'demo' }, { key: 'tier', value: '1' }],
        kubernetesVersionConstraints: [{ version: '1.30.0', comparison: 'GreaterThanOrEqualTo' }],
        deployedResourceConstraint: {
          minMatches: 1,
          resourceSelectors: [
            {
              group: 'apps',
              version: 'v1',
              kind: 'Deployment',
              namespace: 'kube-system',
              labelFilters: [{ key: 'app', operation: 'Equal', value: 'coredns' }],
              evaluate: 'function evaluate() return { matching = true } end',
            },
            {
              group: '',
              version: 'v1',
              kind: 'Service',
              namespace: 'default',
            },
          ],
          aggregatedClassification: 'function evaluate() return { matching = true } end',
        },
      },
      status: {
        machingClusterStatuses: [
          {
            clusterRef: { apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
            managedLabels: ['env', 'tier'],
          },
        ],
        clusterInfo: [
          {
            cluster: { apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
            status: 'Provisioned',
          },
          {
            cluster: { apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
            status: 'Failed',
            failureMessage: 'failed to deploy classifier agent: context deadline exceeded',
          },
        ],
      },
    }
    const html = renderToStaticMarkup(<SveltosClassifierRenderer data={classifier} />)
    expect(html).toContain('Labels assigned on match')
    expect(html).toContain('env=demo')
    expect(html).toContain('tier=1')
    expect(html).toContain('≥ 1.30.0')
    expect(html).toContain('Deployment')
    expect(html).toContain('Service')
    expect(html).toContain('Lua script')
    expect(html).toContain('Aggregated classification Lua')
    expect(html).toContain('Match rules</span></div><div class="min-w-0 text-sm font-semibold text-theme-text-primary break-words">3</div>')
    expect(html).toContain('1 version rule · 2 resource rules')
    const emptyClassifierHtml = renderToStaticMarkup(<SveltosClassifierRenderer data={{ metadata: { name: 'empty' }, spec: {} }} />)
    expect(emptyClassifierHtml).toContain('Match rules</span></div><div class="min-w-0 text-sm font-semibold text-theme-text-primary break-words">None</div>')
    expect(emptyClassifierHtml).not.toContain('version rule')
    expect(emptyClassifierHtml).not.toContain('resource rule')
    expect(emptyClassifierHtml).not.toContain('Kubernetes')
    // Both matched spoke-a and failed spoke-b from clusterInfo are shown, with failure surfaced first.
    expect(html).toContain('fleet/spoke-a')
    expect(html).toContain('fleet/spoke-b')
    expect(html).toContain('failed to deploy classifier agent: context deadline exceeded')
    expect(html).toContain('Matched')
    expect(html).toContain('Provisioned')
    expect(html).toContain('Failed')
    expect(html.indexOf('fleet/spoke-b')).toBeLessThan(html.indexOf('fleet/spoke-a'))
    expect(html.indexOf('Labels assigned on match')).toBeLessThan(html.indexOf('Match criteria'))
    expect(html).not.toContain('<details')
  })

  it('renders Classifier selector, labelFilters, and evaluateCEL expressions together', async () => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const classifier = {
      apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
      kind: 'Classifier',
      metadata: { name: 'cel-classifier' },
      spec: {
        classifierLabels: [{ key: 'env', value: 'prod' }],
        deployedResourceConstraint: {
          resourceSelectors: [
            {
              group: '',
              version: 'v1',
              kind: 'Service',
              namespace: 'default',
              selector: {
                matchLabels: { environment: 'production' },
                matchExpressions: [{ key: 'tier', operator: 'In', values: ['frontend', 'api'] }],
              },
              labelFilters: [{ key: 'app', operation: 'Equal', value: 'web' }],
              evaluateCEL: [
                {
                  name: 'check_ports',
                  rule: 'resource.spec.ports.exists(p, p.port == 443)',
                },
              ],
            },
            {
              group: 'apps',
              version: 'v1',
              kind: 'Deployment',
              evaluateCEL: 'resource.status.readyReplicas > 0',
            },
          ],
        },
      },
    }

    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    try {
      await act(async () => root.render(<SveltosClassifierRenderer data={classifier} />))
      expect(host.textContent).toContain('Selector:')
      expect(host.textContent).toContain('environment=production')
      expect(host.textContent).toContain('tier In frontend, api')
      expect(host.textContent).toContain('Labels:')
      expect(host.textContent).toContain('app = web')

      const namedCelBtn = [...host.querySelectorAll('button')].find(b => b.textContent?.includes('CEL: check_ports'))!
      expect(namedCelBtn).toBeDefined()
      expect(host.textContent).not.toContain('resource.spec.ports.exists')
      await act(async () => namedCelBtn.click())
      expect(host.textContent).toContain('resource.spec.ports.exists(p, p.port == 443)')

      const exprCelBtn = [...host.querySelectorAll('button')].find(b => b.textContent?.includes('CEL expression'))!
      expect(exprCelBtn).toBeDefined()
      await act(async () => exprCelBtn.click())
      expect(host.textContent).toContain('resource.status.readyReplicas > 0')
    } finally {
      await act(async () => root.unmount())
      host.remove()
      vi.unstubAllGlobals()
    }
  })

  it('keeps connected SveltosCluster with old failureMessage as Connected with a muted note instead of a red banner', () => {
    const html = renderToStaticMarkup(
      <SveltosClusterRenderer
        data={{ metadata: { namespace: 'fleet', name: 'spoke-a' } }}
        facts={{
          ready: true,
          disconnected: false,
          connectionStatus: 'Healthy',
          failureMessage: 'Previous timeout',
          kubernetesVersion: 'v1.35.9',
          paused: false,
          pullMode: false,
        }}
      />,
    )
    expect(html).toContain('Connected')
    expect(html).not.toContain('Failure reported')
    expect(html).not.toContain('Sveltos reported a cluster failure')
    expect(html).toContain('Last reported failure: Previous timeout')
    expect(getResourceStatus('sveltosclusters', {
      apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
      kind: 'SveltosCluster',
      metadata: { name: 'spoke-a', namespace: 'fleet' },
    }, {
      cluster: {
        ready: true,
        disconnected: false,
        connectionStatus: 'Healthy',
        failureMessage: 'Previous timeout',
        paused: false,
        pullMode: false,
      },
    })).toMatchObject({ text: 'Connected', level: 'healthy' })
  })

  it('renders honest unknown/lower-bound delivery and refresh-failure note in SveltosProfileRenderer', () => {
    const facts: SveltosProfileDrawerFacts = {
      matchingCount: 2,
      syncMode: 'Continuous',
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      specSummary: {},
    }

    const unknownHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'unreadable' } }}
        facts={facts}
        delivery={{
          counts: { total: 2, unknown: 2 },
          worst: 'unknown',
          boardState: 'unknown',
          partial: true,
          targetsTotal: 2,
          targets: [],
        }}
      />,
    )
    expect(unknownHtml).toContain('Delivery unknown')
    expect(unknownHtml).not.toContain('≥0/2')
    expect(unknownHtml).not.toContain('0/2 delivered')
    expect(unknownHtml).toContain('Unknown')

    const partialFailedHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'partial-fail' } }}
        facts={facts}
        delivery={{
          counts: { total: 2, failed: 1, unknown: 1 },
          worst: 'failed',
          boardState: 'failed',
          partial: true,
          targetsTotal: 2,
          targets: [],
          refreshError: 'network error',
        }}
      />,
    )
    expect(partialFailedHtml).toContain('Delivery unknown')
    expect(partialFailedHtml).toContain('≥1 cluster')
    expect(partialFailedHtml).toContain('≥1 failed')
    expect(partialFailedHtml).toContain("Couldn&#x27;t refresh delivery")

    // Envelope-wide partial flag does not force Delivery unknown or ≥ when every target was read
    const scopedCompleteHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'scoped-complete' } }}
        facts={facts}
        delivery={{
          counts: { total: 2, failed: 1, provisioning: 1 },
          worst: 'failed',
          boardState: 'failed',
          deliveryLabel: '0/2 delivered · 1 failed · 1 in progress',
          partial: true,
          targetsTotal: 2,
          targets: [],
        }}
      />,
    )
    expect(scopedCompleteHtml).toContain('0/2 delivered')
    expect(scopedCompleteHtml).toContain('1 cluster')
    expect(scopedCompleteHtml).toContain('1 failed')
    expect(scopedCompleteHtml).not.toContain('Delivery unknown')
    expect(scopedCompleteHtml).not.toContain('≥')
    expect(scopedCompleteHtml).not.toContain('Partial cluster coverage')

    // Rollout halted banner uses orange alert severity (status-alert), matching the GitOps profile page
    const haltedHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'halted-prof' } }}
        facts={facts}
        delivery={{
          counts: { total: 2, failed: 1, waiting: 1 },
          worst: 'failed',
          boardState: 'failed',
          rolloutHalted: true,
          rolloutHaltedBy: [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }],
          targetsTotal: 2,
          targets: [],
        }}
      />,
    )
    expect(haltedHtml).toContain('Rollout halted')
    expect(haltedHtml).toContain('status-alert')
    expect(haltedHtml).not.toContain('bg-amber-50')

    // First delivery fetch failure shows muted error line instead of silently falling back
    const firstErrorHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'err-prof' } }}
        facts={facts}
        deliveryError="500 internal error"
      />,
    )
    expect(firstErrorHtml).toContain("Couldn&#x27;t load delivery for this profile")

    const noDeliveryNoErrorHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'ok-prof' } }}
        facts={facts}
      />,
    )
    expect(noDeliveryNoErrorHtml).not.toContain("Couldn&#x27;t load delivery for this profile")
  })

  it('spans the last tile across both columns in 2-column drawer grids when the tile count is odd', () => {
    const drawerGridHtml = renderToStaticMarkup(
      <SveltosTileGrid columns={3}>
        <SveltosTile label="One" value="1" />
        <SveltosTile label="Two" value="2" />
        <SveltosTile label="Three" value="3" />
      </SveltosTileGrid>,
    )
    expect(drawerGridHtml).toContain('[&amp;&gt;*:last-child:nth-child(odd)]:col-span-2')

    // Fullscreen 3-column grid stays evenly distributed without odd-span override
    const fsThreeColHtml = renderToStaticMarkup(
      <SveltosTileGrid fullscreen columns={3}>
        <SveltosTile fullscreen label="One" value="1" />
        <SveltosTile fullscreen label="Two" value="2" />
        <SveltosTile fullscreen label="Three" value="3" />
      </SveltosTileGrid>,
    )
    expect(fsThreeColHtml).not.toContain('col-span-2')
  })

  it('sorts populated ClusterConfiguration profiles first and expands folded empty profiles in place so every link is reachable', async () => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const navigated: Array<{ kind: string; name: string }> = []
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    try {
      await act(async () =>
        root.render(
          <SveltosClusterConfigurationRenderer
            data={{
              apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
              kind: 'ClusterConfiguration',
              metadata: {
                namespace: 'fleet',
                name: 'sveltos--spoke-a',
                labels: { 'projectsveltos.io/cluster-name': 'spoke-a', 'projectsveltos.io/cluster-type': 'Sveltos' },
              },
              status: {
                clusterProfileResources: [
                  { clusterProfileName: 'empty-1', Features: [] },
                  {
                    clusterProfileName: 'real-helm',
                    Features: [{ featureID: 'Helm', charts: [{ releaseName: 'web', namespace: 'apps', chartVersion: '1.0.0' }] }],
                  },
                  { clusterProfileName: 'empty-2', Features: [] },
                  { clusterProfileName: 'empty-3', Features: [] },
                  { clusterProfileName: 'empty-4', Features: [] },
                  { clusterProfileName: 'empty-5', Features: [] },
                  { clusterProfileName: 'empty-6', Features: [] },
                  {
                    clusterProfileName: 'real-res',
                    Features: [{ featureID: 'Resources', resources: [{ group: '', kind: 'ConfigMap', namespace: 'apps', name: 'cfg' }] }],
                  },
                  { clusterProfileName: 'empty-7', Features: [] },
                ],
              },
            }}
            onNavigate={ref => navigated.push({ kind: ref.kind, name: ref.name })}
          />,
        ),
      )

      const initialText = host.textContent ?? ''
      expect(initialText.indexOf('real-helm')).toBeLessThan(initialText.indexOf('7 profiles recorded nothing on this cluster:'))
      expect(initialText.indexOf('real-res')).toBeLessThan(initialText.indexOf('7 profiles recorded nothing on this cluster:'))
      expect(initialText).not.toContain('No objects or Helm releases recorded for this profile.')
      expect(initialText).toContain('empty-1')
      expect(initialText).toContain('empty-5')
      expect(initialText).not.toContain('empty-6')
      expect(initialText).not.toContain('empty-7')

      const moreBtn = [...host.querySelectorAll('button')].find(b => b.textContent?.trim() === '+2 more')!
      expect(moreBtn).toBeDefined()
      expect(moreBtn.getAttribute('aria-expanded')).toBe('false')
      await act(async () => moreBtn.click())

      expect(moreBtn.getAttribute('aria-expanded')).toBe('true')
      expect(host.textContent).toContain('empty-6')
      expect(host.textContent).toContain('empty-7')

      const empty6Btn = [...host.querySelectorAll('button')].find(b => b.textContent?.trim() === 'empty-6')!
      expect(empty6Btn).toBeDefined()
      await act(async () => empty6Btn.click())
      expect(navigated).toContainEqual({ kind: 'ClusterProfile', name: 'empty-6' })
    } finally {
      await act(async () => root.unmount())
      host.remove()
      vi.unstubAllGlobals()
    }
  })

  it('shows "version set per cluster" instead of raw Go templates in drawer and Config tab Helm charts', () => {
    const templateVersion = '{{ if eq .Cluster.metadata.labels.tier "1" }}6.17.0{{ else }}6.16.0{{ end }}'
    const drawerHtml = renderToStaticMarkup(
      <SveltosProfileFacts
        facts={{
          kind: 'ClusterProfile',
          specSummary: {
            helmCharts: [
              {
                repositoryName: 'podinfo',
                chartName: 'podinfo/podinfo',
                chartVersion: templateVersion,
                releaseNamespace: 'podinfo',
                releaseName: 'podinfo',
              },
            ],
          },
        }}
      />,
    )
    expect(drawerHtml).toContain('version set per cluster')
    expect(drawerHtml).not.toContain('{{')

    const configHtml = renderToStaticMarkup(
      <SveltosProfileConfigView
        profile={{
          kind: 'ClusterProfile',
          namespace: '',
          syncMode: 'Continuous',
          pauseState: 'active',
          specSummary: {
            helmCharts: [
              {
                repositoryName: 'podinfo',
                chartName: 'podinfo/podinfo',
                chartVersion: templateVersion,
                releaseNamespace: 'podinfo',
                releaseName: 'podinfo',
              },
            ],
          },
        }}
      />,
    )
    expect(configHtml).toContain('version set per cluster')
    expect(configHtml).not.toContain('{{')
  })

  it('top-aligns SveltosTile values, uses even tile counts on Sveltos drawers, and avoids repeating dry-run and Sveltos notes', () => {
    const tileHtml = renderToStaticMarkup(<SveltosTile label="Sync mode" value="Continuous" />)
    expect(tileHtml).not.toContain('justify-between gap-1')
    expect(tileHtml).toContain('flex min-w-0 flex-col gap-1')

    const dryRunDrawer = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'guardrails-next' } }}
        facts={{
          matchingCount: 2,
          syncMode: 'DryRun',
          modeNote: 'Dry run · nothing applied',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          tier: 100,
          specSummary: { clusterSelector: { matchLabels: { env: 'demo' } } },
        }}
        delivery={{
          counts: { total: 2, dryRun: 2 },
          worst: 'dry-run',
          boardState: 'dry-run',
          targetsTotal: 2,
          targets: [
            { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'dry-run' },
          ],
        }}
        onNavigateGitOpsPath={() => {}}
        headerHasGitOpsLink
      />,
    )
    expect(dryRunDrawer).toContain('2 clusters')
    expect(dryRunDrawer).not.toContain('Dry run · nothing applied')
    expect(dryRunDrawer.match(/Nothing applied/g)).toHaveLength(1)
    expect(dryRunDrawer.match(/>Sync mode</g)).toHaveLength(1)
    // "None" in Needs attention is neutral text, never success green.
    expect(dryRunDrawer).toContain('text-theme-text-secondary">None</span>')
    expect(dryRunDrawer).not.toContain('text-emerald-700 dark:text-emerald-400">None</span>')
    // Rollout tile already shows Tier, so Targeting and sources drops the duplicate Tier row.
    expect(dryRunDrawer).toContain('Tier 100')
    expect(dryRunDrawer).not.toContain('>Tier<')

    const withRolloutAndMaxUpdate = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'canary-config' } }}
        facts={{
          matchingCount: 2,
          syncMode: 'Continuous',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          maxUpdate: '1',
          tier: 100,
          specSummary: { clusterSelector: { matchLabels: { env: 'demo' } } },
        }}
        delivery={{
          counts: { total: 2, failed: 1, waiting: 1 },
          worst: 'failed',
          boardState: 'failed',
          targetsTotal: 2,
          targets: [],
        }}
      />,
    )
    expect(withRolloutAndMaxUpdate).toContain('Max update 1')
    expect(withRolloutAndMaxUpdate).toContain('Tier 100')
    expect(withRolloutAndMaxUpdate).not.toContain('>Max update<')
    expect(withRolloutAndMaxUpdate).not.toContain('>Tier<')

    const ccfgHtml = renderToStaticMarkup(
      <SveltosClusterConfigurationRenderer
        data={{
          apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
          kind: 'ClusterConfiguration',
          metadata: {
            namespace: 'fleet',
            name: 'sveltos--spoke-a',
            labels: { 'projectsveltos.io/cluster-name': 'spoke-a', 'projectsveltos.io/cluster-type': 'Sveltos' },
          },
          status: {
            clusterProfileResources: [
              { clusterProfileName: 'p1', Features: [{ featureID: 'Resources', resources: [{ group: '', kind: 'ConfigMap', namespace: 'app', name: 'c1' }] }] },
              { clusterProfileName: 'p2', Features: [] },
            ],
          },
        }}
      />,
    )
    expect(ccfgHtml).toContain('From 2 profiles')
    expect(ccfgHtml).not.toContain('Profiles recorded')
    expect(ccfgHtml.match(/Recorded by Sveltos/g)).toHaveLength(1)

    const scHtml = renderToStaticMarkup(
      <SveltosClusterRenderer
        data={{ metadata: { namespace: 'fleet', name: 'spoke-b' } }}
        facts={{ ready: true, disconnected: false, connectionStatus: 'Healthy', kubernetesVersion: 'v1.35.9', paused: false, pullMode: false }}
      />,
    )
    expect(scHtml).toContain('text-emerald-700 dark:text-emerald-400">Connected</span>')
    expect(scHtml).not.toContain('badge-sm">Connected<')
    expect(scHtml).toContain('Push mode')
    expect(scHtml).not.toContain('>Mode<')
    expect(scHtml).toContain('<span class="font-mono">v1.35.9</span>')
    expect(scHtml).toContain('grid-cols-2')
    expect(scHtml).not.toContain('grid-cols-4')

    const scFullHtml = renderToStaticMarkup(
      <SveltosClusterRenderer
        expanded
        sidebar={<aside data-testid="sc-sidebar">sidebar</aside>}
        data={{ metadata: { namespace: 'fleet', name: 'spoke-b' } }}
        facts={{ ready: true, disconnected: false, connectionStatus: 'Healthy', kubernetesVersion: 'v1.35.9', paused: false, pullMode: false }}
      />,
    )
    expect(scFullHtml).toContain('<span class="font-mono">v1.35.9</span>')
    // Fullscreen SveltosCluster renders its 2-column glance tiles inside the main column above Configuration.
    expect(scFullHtml).toContain('grid-cols-2 gap-3')
    expect(scFullHtml).not.toContain('grid-cols-4')
    const scFullDoc = new DOMParser().parseFromString(scFullHtml, 'text/html')
    const scSidebar = scFullDoc.querySelector('[data-testid="sc-sidebar"]')!
    const scMainCol = scSidebar.previousElementSibling!
    expect(scMainCol.textContent).toContain('Connection')
    expect(scMainCol.textContent).toContain('Kubernetes version')
    expect(scMainCol.textContent).toContain('Configuration')
    expect(scMainCol.textContent!.indexOf('Connection')).toBeLessThan(scMainCol.textContent!.indexOf('Configuration'))

    const csFullHtml = renderToStaticMarkup(
      <SveltosClusterSummaryRenderer
        expanded
        sidebar={<aside data-testid="cs-sidebar">sidebar</aside>}
        data={{ metadata: { namespace: 'fleet', name: 'p-sveltos-spoke-a' }, spec: { clusterProfileSpec: { syncMode: 'Continuous' } } }}
        facts={{
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          paused: false,
          features: [{ featureID: 'Resources', status: 'Provisioned', lastAppliedTime: '2026-12-05T21:04:21Z' }],
        }}
      />,
    )
    const csFullDoc = new DOMParser().parseFromString(csFullHtml, 'text/html')
    const csSidebar = csFullDoc.querySelector('[data-testid="cs-sidebar"]')!
    const csMainCol = csSidebar.previousElementSibling!
    expect(csMainCol.textContent).not.toContain('Not reported')
    expect(csFullHtml).toContain('Not reported')

    // Dry-run profile labels the first KPI tile "Targets" (keeping "2 clusters"); Continuous keeps "Delivery".
    const dryRunConflictHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'guardrails-next' } }}
        facts={{
          matchingCount: 2,
          syncMode: 'DryRun',
          modeNote: 'Dry run · nothing applied',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          specSummary: {},
        }}
        delivery={{
          counts: { total: 2, wouldConflict: 2, attention: 2 },
          worst: 'wouldConflict',
          boardState: 'wouldConflict',
          targetsTotal: 2,
          targets: [],
        }}
      />,
    )
    expect(dryRunConflictHtml).toContain('>Targets<')
    expect(dryRunConflictHtml).not.toContain('>Delivery<')
    expect(dryRunConflictHtml).toContain('2 clusters')

    const longReason = 'Resources: health check failed for ConfigMap canary/kube-root-ca.crt: ready=nil\nsecond line'
    const profileClusterListHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'canary-config' } }}
        facts={{
          matchingCount: 3,
          syncMode: 'Continuous',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          specSummary: {},
        }}
        delivery={{
          counts: { total: 3, failed: 1, wouldConflict: 1, waiting: 1 },
          worst: 'failed',
          boardState: 'failed',
          targetsTotal: 3,
          targets: [
            { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'failed', reason: longReason },
            { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-c' }, state: 'wouldConflict', reason: 'ConfigMap platform-guardrails/guardrails would conflict with another profile' },
            { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }, state: 'waiting', reason: 'Waiting for a rollout slot' },
          ],
        }}
      />,
    )
    // Problem states (failed, conflict, wouldConflict, blocked) render unclamped; other states stay line-clamp-2 + title.
    expect(profileClusterListHtml).toContain('<p class="break-words text-xs text-theme-text-secondary">Resources: health check failed for ConfigMap canary/kube-root-ca.crt: ready=nil</p>')
    expect(profileClusterListHtml).toContain('<p class="break-words text-xs text-theme-text-secondary">ConfigMap platform-guardrails/guardrails would conflict with another profile</p>')
    expect(profileClusterListHtml).toContain('<p class="line-clamp-2 break-words text-xs text-theme-text-secondary" title="Waiting for a rollout slot">Waiting for a rollout slot</p>')
    expect(profileClusterListHtml).toContain('bg-sky-100')
  })

  it('shows profile current stopMatchingBehavior in facts/config while using per-target summary policy on cleanup rows and summary drawers', () => {
    // Profile currently says LeavePolicies, but the cleaning target's ClusterSummary recorded WithdrawPolicies (e.g. OneTime).
    const divergedDrawerHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'podinfo' } }}
        facts={{
          matchingCount: 2,
          syncMode: 'OneTime',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          specSummary: { stopMatchingBehavior: 'LeavePolicies' },
        }}
        delivery={{
          counts: { total: 2, cleanup: 2 },
          targetsTotal: 2,
          targets: [
            {
              ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
              state: 'cleanup',
              cleaning: true,
              stopMatchingBehavior: 'WithdrawPolicies',
            },
            {
              ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
              state: 'cleanup',
              cleaning: true,
            },
          ],
        }}
      />,
    )
    expect(divergedDrawerHtml).toContain('When a cluster stops matching')
    expect(divergedDrawerHtml).toContain('Leave deployed objects in place')
    expect(divergedDrawerHtml).toContain('Removing what this profile deployed')
    expect(divergedDrawerHtml).not.toContain('Leaving deployed objects in place (LeavePolicies)')

    const leaveTargetDrawerHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'Profile', metadata: { namespace: 'apps', name: 'podinfo' } }}
        facts={{
          matchingCount: 1,
          syncMode: 'Continuous',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          specSummary: { stopMatchingBehavior: 'LeavePolicies' },
        }}
        delivery={{
          counts: { total: 1, cleanup: 1 },
          targetsTotal: 1,
          targets: [
            {
              ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'apps', name: 'spoke-a' },
              state: 'cleanup',
              cleaning: true,
              stopMatchingBehavior: 'LeavePolicies',
            },
          ],
        }}
      />,
    )
    expect(leaveTargetDrawerHtml).toContain('Leaving deployed objects in place (LeavePolicies)')
    expect(leaveTargetDrawerHtml).not.toContain('Removing what this profile deployed')

    const summaryCleanupHtml = renderToStaticMarkup(
      <SveltosClusterSummaryRenderer
        facts={{
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          state: 'cleanup',
          stateLabel: 'Cleaning up',
          cleaning: true,
          paused: false,
          stopMatchingBehavior: 'WithdrawPolicies',
          features: [],
        }}
      />,
    )
    expect(summaryCleanupHtml).toContain('Removing what this profile deployed')

    const summaryAbsentHtml = renderToStaticMarkup(
      <SveltosClusterSummaryRenderer
        facts={{
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          state: 'cleanup',
          stateLabel: 'Cleaning up',
          cleaning: true,
          paused: false,
          features: [],
        }}
      />,
    )
    expect(summaryAbsentHtml).not.toContain('Removing what this profile deployed')
    expect(summaryAbsentHtml).not.toContain('Leaving deployed objects in place')

    const defaultConfigHtml = renderToStaticMarkup(
      <SveltosProfileConfigView
        profile={{
          kind: 'ClusterProfile',
          namespace: '',
          syncMode: 'Continuous',
          pauseState: 'active',
          specSummary: {},
        }}
      />,
    )
    expect(defaultConfigHtml).toContain('When a cluster stops matching')
    expect(defaultConfigHtml).toContain('Remove deployed objects (default)')

    const leaveConfigHtml = renderToStaticMarkup(
      <SveltosProfileConfigView
        profile={{
          kind: 'Profile',
          namespace: 'apps',
          syncMode: 'Continuous',
          pauseState: 'active',
          specSummary: { stopMatchingBehavior: 'LeavePolicies' },
        }}
      />,
    )
    expect(leaveConfigHtml).toContain('When a cluster stops matching')
    expect(leaveConfigHtml).toContain('Leave deployed objects in place')
  })
})
