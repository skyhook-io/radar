// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
} from '../../gitops/sveltos-display'
import type {
  SveltosRegistrationRow,
  SveltosConfigurationDrawerFacts,
  SveltosProfileDrawerFacts,
  SveltosReportDrawerFacts,
  SveltosResourceFacts,
  SveltosSummaryDrawerFacts,
} from '../../../types/sveltos'
import { SveltosProfileConfigView } from '../../gitops/SveltosProfileConfigView'
import { SveltosTargetDiagnostics, type SveltosTargetDiagnosticsData } from '../../gitops/SveltosTargetDiagnostics'
import { ResourceRendererDispatch, diagnoseHealthHint, getResourceStatus } from '../../shared/ResourceRendererDispatch'
import {
  SveltosClusterRenderer,
  SveltosClusterSummaryRenderer,
  SveltosProfileRenderer,
} from './SveltosRenderers'
import {
  SveltosClassifierRenderer,
  SveltosClusterConfigurationRenderer,
  SveltosClusterReportRenderer,
  SveltosClusterSetRenderer,
} from './SveltosExtraRenderers'
import { SveltosTile } from './SveltosRendererLayout'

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
          failureMessage: 'namespace "canary-missing-ns" not found',
          consecutiveFailures: 2,
        },
      ],
    }
    const html = renderToStaticMarkup(<SveltosTargetDiagnostics facts={facts} resolveDependencyLink={() => ({ href: "/gitops/detail/clusterprofiles/_/podinfo?target=sveltos%2Ffleet%2Fspoke-a" })} />)

    expect(html).toContain('Failed · retrying')
    expect(html).toContain('namespace &quot;canary-missing-ns&quot; not found')
    expect(html).toContain('Dependencies')
    expect(html).toContain('Open podinfo on this cluster')
    expect(html).toContain('href="/gitops/detail/clusterprofiles/_/podinfo?target=sveltos%2Ffleet%2Fspoke-a"')
  })

  it('omits Dependencies section when Go omitted routine dependency strings', () => {
    const html = renderToStaticMarkup(<SveltosTargetDiagnostics facts={failedInstallFacts} />)
    expect(html).not.toContain('Dependencies')
  })

  it('renders drawer facts from resourceReadResponse.sveltos for profile, summary, and cluster', () => {
    const profileFacts: SveltosProfileDrawerFacts = {
      kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform', generation: 1,
      matchingCount: 2,
      syncMode: 'DryRun',
      modeNote: { code: 'dry_run', text: 'Dry run · no new changes' },
      paused: true,
      pauseAnnotationPresent: true,
      pauseState: 'pause_requested',
      reconciliationLabel: 'Pause requested',
      suspensionReason: 'ClusterProfile is paused',
      maxUpdate: '1',
      tier: 100,
      dependsOn: ['platform-guardrails'],
      specSummary: {
        clusterSelector: { matchLabels: { items: [{ key: "env", value: 'prod' }], total: 1 } },
        clusterRefs: { items: [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }], total: 1 },
        setRefs: { items: ['prod-set'], total: 1 },
      },
    }
    const profileHtml = renderToStaticMarkup(<SveltosProfileRenderer data={{ kind: 'ClusterProfile' }} facts={profileFacts} />)
    expect(profileHtml).toContain('Matching clusters')
    expect(profileHtml).toContain('Dry run')
    expect(profileHtml).toContain('No new changes')
    expect(profileHtml).not.toContain('Dry run · no new changes')
    expect(profileHtml).toContain('Pause requested')
    expect(profileHtml).toContain('ClusterProfile is paused')
    expect(profileHtml).toContain('Open in GitOps to inspect selectors, payloads, rollout settings, and per-cluster delivery.')

    const summaryFacts: SveltosSummaryDrawerFacts = {
      target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      paused: false,
      features: [{ featureID: 'Resources', status: 'Provisioned', lastAppliedTime: '2026-12-05T21:04:21Z' }],
    }
    const summaryHtml = renderToStaticMarkup(<SveltosClusterSummaryRenderer facts={summaryFacts} />)
    expect(summaryHtml).toContain('fleet/spoke-a')
    expect(summaryHtml).toContain('Provisioned')

    const clusterFacts: SveltosRegistrationRow = { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
      ready: false,
      connectionStatus: 'Down',
      reason: 'connection refused',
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

  it('shows a quiet shortened note instead of none configured when totals exceed shown items or envelopeTruncated names cut sections', () => {
    const html = renderToStaticMarkup(
      <SveltosProfileConfigView
        profile={{
          kind: 'ClusterProfile',
          namespace: '',
          syncMode: 'Continuous',
          specSummary: {
            clusterRefs: { items: [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }], total: 80 },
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
            kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform', generation: 1,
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
    expect(profileHtml).toContain('Profile summary')
    expect(profileHtml).toContain('Matching clusters')

    const summaryHtml = renderToStaticMarkup(
      <ResourceRendererDispatch
        resource={{ kind: 'clustersummaries', namespace: 'fleet', name: 'canary-config-spoke-a', group: SVELTOS_CONFIG_GROUP }}
        data={{ apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`, kind: 'ClusterSummary', metadata: { name: 'canary-config-spoke-a', namespace: 'fleet' } }}
        sveltos={{
          summary: {
            target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
            paused: false,
            features: [{ featureID: 'Resources', status: 'Failed · retrying', failing: true }],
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
          cluster: { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
            ready: true,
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
    const disconnectedFacts: SveltosResourceFacts = {
      cluster: { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
        ready: false,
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
      cluster: { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' }, ready: false, connectionStatus: 'Down', paused: false, pullMode: false },
    })).toMatchObject({ text: 'Disconnected', level: 'unhealthy' })

    expect(getResourceStatus('sveltosclusters', rawHealthy, {
      cluster: { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' }, ready: true, connectionStatus: 'Healthy', paused: false, pullMode: false, reason: 'Previous timeout' },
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
                latest: [{ group: '', kind: 'ConfigMap', namespace: 'app', name: 'cfg', detectedTime: '2026-12-06T12:05:00Z' }],
                other: [{ group: 'apps', kind: 'Deployment', namespace: 'app', name: 'web', detectedTime: '2026-12-06T11:00:00Z' }],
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

  it('renders Go reconciliation labels for Paused, Pause requested, and Suspended profiles', () => {
    const baseProfile: SveltosProfileDrawerFacts = {
      kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform', generation: 1,
      matchingCount: 0,
      syncMode: 'Continuous',
      paused: true,
      pauseAnnotationPresent: true,
      pauseState: 'paused',
      specSummary: {},
    }
    const profileHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'Profile' }}
        facts={{ ...baseProfile, kind: 'Profile', pauseState: 'paused', reconciliationLabel: 'Paused', suspensionReason: 'Profile is paused' }}
      />,
    )
    expect(profileHtml).toContain('Paused')
    expect(profileHtml).toContain('Profile is paused')
    expect(profileHtml).not.toContain('Suspended')
    expect(profileHtml).not.toContain('Pause requested')

    const requestedHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile' }}
        facts={{ ...baseProfile, pauseState: 'pause_requested', reconciliationLabel: 'Pause requested' }}
      />,
    )
    expect(requestedHtml).toContain('Pause requested')

    const suspendedHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile' }}
        facts={{
          ...baseProfile,
          pauseState: 'suspended',
          reconciliationLabel: 'Suspended',
          suspensionReason: 'Waiting for operator review',
        }}
      />,
    )
    expect(suspendedHtml).toContain('Suspended')
    expect(suspendedHtml).toContain('Waiting for operator review')
  })

  it('derives header status for ClusterSummary and ClusterProfile/Profile from single-object Go facts', () => {
    const summaryObj = {
      apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
      kind: 'ClusterSummary',
      metadata: { namespace: 'fleet', name: 'canary-spoke-a' },
    }
    expect(getResourceStatus('clustersummaries', summaryObj)).toBeNull()
    expect(getResourceStatus('clustersummaries', summaryObj, {
      summary: { state: 'failed', paused: false, features: [] },
    })).toMatchObject({ text: 'Failed', level: 'unhealthy' })
    expect(getResourceStatus('clustersummaries', summaryObj, {
      summary: { state: 'delivered', paused: false, features: [] },
    })).toMatchObject({ text: 'Delivered', level: 'healthy' })

    const profileObj = {
      apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
      kind: 'ClusterProfile',
      metadata: { name: 'canary-config' },
    }
    expect(getResourceStatus('clusterprofiles', profileObj, {
      profile: {
        kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform', generation: 1,
        matchingCount: 2,
        syncMode: 'Continuous',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        specSummary: {},
      },
    })).toBeNull()

    expect(getResourceStatus('clusterprofiles', profileObj, {
      profile: {
        kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform', generation: 1,
        matchingCount: 2,
        syncMode: 'DryRun',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        specSummary: {},
      },
    })).toMatchObject({ text: 'Dry run', level: 'unknown' })

    expect(getResourceStatus('clusterprofiles', profileObj, {
      profile: {
        kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform', generation: 1,
        matchingCount: 2,
        syncMode: 'Continuous',
        paused: true,
        pauseAnnotationPresent: true,
        pauseState: 'paused',
        reconciliationLabel: 'Paused',
        specSummary: {},
      },
    })).toMatchObject({ text: 'Paused', level: 'unknown' })
  })

  it('renders ClusterProfile compact inspector with mode, pause state, and source summary', () => {
    const facts: SveltosProfileDrawerFacts = {
      source: { count: 3, kinds: ['Helm', 'PolicyRef', 'Kustomization'] },
      kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform', generation: 1,
      matchingCount: 6,
      syncMode: 'ContinuousWithDriftDetection',
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      specSummary: {},
    }

    const drawerHtml = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'canary-config' } }}
        facts={facts}
        onNavigate={() => {}}
      />,
    )
    expect(drawerHtml).toContain('Matching clusters')
    expect(drawerHtml).toContain('>6<')
    expect(drawerHtml).toContain('Continuous, with drift detection')
    expect(drawerHtml).not.toContain('ContinuousWithDriftDetection')
    expect(drawerHtml).toContain('3 sources (Helm, PolicyRef, Kustomization)')
    expect(drawerHtml).toContain('Open in GitOps to inspect selectors, payloads, rollout settings, and per-cluster delivery.')
    // Full selectors/payloads/settings live in GitOps Config, not duplicated in the drawer.
    expect(drawerHtml).not.toContain('Max update')
  })

  it('renders the ClusterSummary owner and a single Last attempt without a Delivery state tile', () => {
    // Summary drawer reads Go ownerProfile and suppresses body CTA when header already links
    const summaryHtml = renderToStaticMarkup(
      <SveltosClusterSummaryRenderer
        facts={{
          ownerProfile: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', name: 'podinfo' },
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          state: 'failed',
          paused: false,
          features: [{ featureID: 'Helm', status: 'Failed', failing: true, lastAttemptTime: '2026-12-05T21:04:21Z' }],
        }}
        onNavigate={() => {}}
      />,
    )
    expect(summaryHtml).not.toContain('Open profile on this cluster')
    // Tiles name the cluster and the profile, like the ClusterReport drawer; the state lives in the header.
    expect(summaryHtml).not.toContain('Delivery state')
    expect(summaryHtml).toContain('Profile')
    expect(summaryHtml).toContain('podinfo')
    expect(summaryHtml.match(/Last attempt/g)).toHaveLength(1)
    expect(summaryHtml).not.toContain('Last activity')

    const healthySummaryHtml = renderToStaticMarkup(
      <SveltosClusterSummaryRenderer
        facts={{
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          state: 'delivered',
          paused: false,
          features: [{ featureID: 'Resources', status: 'Provisioned', lastAppliedTime: '2026-12-05T21:04:21Z' }],
        }}
      />,
    )
    expect(healthySummaryHtml).not.toContain('Delivery state')
    expect(healthySummaryHtml).toContain('spoke-a')
  })

  it('renders SveltosCluster with a clickable kubeconfig Secret link and no body navigation button', async () => {
    const onNavigate = vi.fn()
    const host = document.createElement('div')
    const root = createRoot(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    try {
      await act(async () => root.render(
        <SveltosClusterRenderer
          data={{ metadata: { namespace: 'fleet', name: 'spoke-b' } }}
          facts={{
            ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
            ready: true,
            connectionStatus: 'Healthy',
            kubernetesVersion: 'v1.35.9',
            paused: false,
            pullMode: false,
            kubeconfigSecret: 'spoke-b-sveltos-kubeconfig',
          }}
          onNavigate={onNavigate}
        />,
      ))
      expect(host.textContent).toContain('Connected')
      expect(host.innerHTML).not.toContain('>Ready<')
      expect(host.textContent).not.toContain('Sveltos reports Ready')
      expect(host.textContent).not.toContain('View managed cluster')
      expect(host.textContent).toContain('Configuration')
      const secretButton = [...host.querySelectorAll('button')].find(el => el.textContent === 'spoke-b-sveltos-kubeconfig')!
      await act(async () => secretButton.click())
      expect(onNavigate).toHaveBeenCalledWith(expect.objectContaining({ kind: 'Secret', namespace: 'fleet', name: 'spoke-b-sveltos-kubeconfig' }))
    } finally {
      await act(async () => root.unmount())
      vi.unstubAllGlobals()
    }

    // When Sveltos ready disagrees with connectionStatus, show a muted note under Connection
    const readyTrueDownHtml = renderToStaticMarkup(
      <SveltosClusterRenderer
        data={{ metadata: { namespace: 'fleet', name: 'spoke-c' } }}
        facts={{
          ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
          ready: true,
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
          ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
          ready: false,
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
          ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
          ready: false,
          connectionStatus: 'Down',
          paused: false,
          pullMode: false,
        }}
      />,
    )
    expect(readyFalseDownHtml).toContain('Disconnected')
    expect(readyFalseDownHtml).not.toContain('Sveltos reports Ready')
  })

  it('renders ClusterConfiguration inventory grouped by profile from Go facts and explicit empty state', () => {
    const configFacts: SveltosConfigurationDrawerFacts = {
      target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      hasStatus: true,


      groups: { items: [
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'podinfo' },
          appliedState: 'recorded',
          charts: { items: [{ releaseNamespace: 'podinfo', releaseName: 'podinfo',  chartVersion: '6.17.0' }], total: 1 },
        },
        {
          profile: { group: 'config.projectsveltos.io', kind: 'Profile', namespace: 'fleet', name: 'team-a' },
          appliedState: 'recorded',
          resources: { items: [{ ref: { group: '', kind: 'ConfigMap', namespace: 'app', name: 'cfg' } }], total: 1 },
        },
      ], total: 2 },
    }
    const populatedHtml = renderToStaticMarkup(
      <SveltosClusterConfigurationRenderer
        facts={configFacts}
        onNavigate={() => {}}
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
        facts={{ hasStatus: false }}
      />,
    )
    expect(emptyHtml).toContain('Sveltos recorded nothing here yet')
  })

  it('renders Sveltos ClusterReport from Go facts, uses amber for wouldConflict, keeps Secret diffs withheld, and ignores openreports.io ClusterReport', () => {
    const sveltosReport = {
      apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
      kind: 'ClusterReport',
      metadata: { namespace: 'fleet', name: 'team-quotas--sveltos--spoke-a' },
    }
    const reportFacts: SveltosReportDrawerFacts = {
      ownerProfile: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', name: 'team-quotas' },
      target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      plan: {
        detail: 'full',
        previewState: 'changes',
        summary: '1 upgrade · 2 updates',
        actionCounts: { create: 0, update: 3, delete: 0, conflict: 0, error: 0, other: 0 },
        withheldReasons: ['helm_values', 'secret_object'],
        entriesExcludedNoAction: 2,
        entries: { items: [
          {
            source: 'helm',
            category: 'helm_release',
            action: 'Upgrade',
            ref: { group: '', releaseName: 'podinfo', releaseNamespace: 'podinfo' },
            version: '6.18.0',
            withheldReason: 'helm_values',
          },
          {
            source: 'resources',
            category: 'resource',
            action: 'Update',
            ref: { group: '', kind: 'ConfigMap', namespace: 'platform', name: 'team-quotas' },
            diff: '--- deployed\n+++ proposed\n-cpu: 40\n+cpu: 60',
          },
          {
            source: 'resources',
            category: 'resource',
            action: 'Update',
            ref: { group: '', kind: 'Secret', namespace: 'platform', name: 'quota-api-key' },
            withheldReason: 'secret_object',
          },
        ], total: 3 },
      },
    }

    const html = renderToStaticMarkup(
      <SveltosClusterReportRenderer
        data={sveltosReport}
        facts={reportFacts}
        onNavigate={() => {}}
      />,
    )
    expect(html).toContain('fleet/spoke-a')
    expect(html).toContain('team-quotas')
    expect(html).not.toContain('View plan in GitOps')
    expect(html).toContain('ConfigMap')
    expect(html).toContain('platform/team-quotas')
    expect(html).toContain('Radar withholds this diff: it holds the contents of a Secret.')
    expect(html).toContain('Radar withholds this values diff: rendered Helm values can include data read from Secrets.')
    expect(html).toContain('2 unchanged entries omitted.')
    expect(html).not.toContain('<details')
    expect(getResourceStatus('clusterreports', sveltosReport, { report: reportFacts })).toMatchObject({ text: '3 changes', level: 'neutral' })
    // Typed actionCounts exclude unrecognized ("other") actions from change counts.
    expect(getResourceStatus('clusterreports', sveltosReport, {
      report: {
        ...reportFacts,
        plan: {
          entries: { items: [], total: 3 },
          ...reportFacts.plan!,
          previewState: 'changes',
          actionCounts: { create: 0, update: 1, delete: 0, conflict: 0, error: 0, other: 2 },
        },
      },
    })).toMatchObject({ text: '1 change', level: 'neutral' })
    expect(getResourceStatus('clusterreports', sveltosReport, {
      report: {
        ...reportFacts,
        plan: {
          entries: { items: [], total: 5 },
          ...reportFacts.plan!,
          previewState: 'changes',
          actionCounts: { create: 1, update: 1, delete: 2, conflict: 0, error: 0, other: 1 },
        },
      },
    })).toMatchObject({ text: '4 changes', level: 'neutral' })
    expect(getResourceStatus('clusterreports', sveltosReport, {
      report: {
        ...reportFacts,
        plan: {
          entries: { items: [], total: 3 },
          ...reportFacts.plan!,
          previewState: 'changes',
          actionCounts: undefined,
        },
      },
    })).toMatchObject({ text: 'Changes', level: 'neutral' })
    expect(getResourceStatus('clusterreports', sveltosReport, {
      report: { ...reportFacts, plan: { ...reportFacts.plan!, previewState: 'would_conflict' } },
    })).toMatchObject({ text: 'Would conflict', level: 'degraded' })
    expect(getResourceStatus('clusterreports', sveltosReport, {
      report: { ...reportFacts, plan: { ...reportFacts.plan!, previewState: 'error' } },
    })).toMatchObject({ text: 'Error', level: 'unhealthy' })
    expect(getResourceStatus('clusterreports', sveltosReport, {
      report: { ...reportFacts, plan: { ...reportFacts.plan!, previewState: 'other' } },
    })).toMatchObject({ text: 'Unrecognized action', level: 'unknown' })
    expect(getResourceStatus('clusterreports', sveltosReport, {
      report: { ...reportFacts, plan: { ...reportFacts.plan!, previewState: 'other', actionCounts: { create: 0, update: 0, delete: 0, conflict: 0, error: 0, other: 2 } } },
    })).toMatchObject({ text: '2 unrecognized actions', level: 'unknown' })

    // Structure-only ClusterReport shows the exact structureReason copy
    const structureOnlyHtml = renderToStaticMarkup(
      <SveltosClusterReportRenderer
        facts={{
          ownerProfile: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', name: 'team-quotas' },
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          plan: {
            detail: 'structure',

            previewState: 'changes',
            summary: '1 update',
            entries: { items: [{ source: 'resources', action: 'Update', ref: { group: '', kind: 'ConfigMap', namespace: 'platform', name: 'team-quotas' } }], total: 1 },
          },
        }}
      />,
    )
    expect(structureOnlyHtml).toContain('Structure only')
    expect(structureOnlyHtml).toContain("Radar couldn&#x27;t verify whether this profile reads from a Secret, so diffs need access to ClusterReports.")
    expect(structureOnlyHtml).toContain('platform/team-quotas')

    const secretSourceHtml = renderToStaticMarkup(
      <SveltosClusterReportRenderer
        facts={{
          ownerProfile: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', name: 'team-quotas' },
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          plan: {
            detail: 'full',
            previewState: 'changes',
            summary: '1 update',
            withheldReasons: ['secret_source_profile'],
            entries: { items: [{
              source: 'resources',
              action: 'Update',
              ref: { group: '', kind: 'ConfigMap', namespace: 'platform', name: 'team-quotas' },
              withheldReason: 'secret_source_profile',
            }], total: 1 },
          },
        }}
      />,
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
    const page = new DOMParser().parseFromString(html, 'text/html')
    const clusterRows = [...page.querySelectorAll('li')].filter(row => /fleet\/spoke-[ab]/.test(row.textContent ?? ''))
    expect(clusterRows).toHaveLength(2)
    expect(clusterRows[0].textContent).toContain('fleet/spoke-b')
    expect(clusterRows[0].textContent).toContain('Failed')
    expect(clusterRows[0].textContent).toContain('failed to deploy classifier agent: context deadline exceeded')
    expect(clusterRows[1].textContent).toContain('fleet/spoke-a')
    expect(clusterRows[1].textContent).toContain('Matched')
    expect(clusterRows[1].textContent).toContain('Provisioned')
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
              evaluateCEL: [{ rule: 'resource.status.readyReplicas > 0' }],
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
          ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
          ready: true,
          connectionStatus: 'Healthy',
          reason: 'Previous timeout',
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
  })

  it('renders workload identity from Go cluster facts rather than raw spec', () => {
    const html = renderToStaticMarkup(
      <SveltosClusterRenderer
        data={{ metadata: { namespace: 'fleet', name: 'spoke-wi' } }}
        facts={{
          ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
          ready: true,
          connectionStatus: 'Healthy',
          paused: false,
          pullMode: false,
          hasWorkloadIdentity: true,
        }}
      />,
    )
    expect(html).toContain('Authentication')
    expect(html).toContain('Workload identity')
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
            facts={{
              target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
              hasStatus: true,


              groups: { items: [
                { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'empty-1' }, appliedState: 'recorded' },
                {
                  profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'real-helm' },
                  appliedState: 'recorded',
                  charts: { items: [{ releaseNamespace: 'apps', releaseName: 'web',  chartVersion: '1.0.0' }], total: 1 },
                },
                { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'empty-2' }, appliedState: 'recorded' },
                { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'empty-3' }, appliedState: 'recorded' },
                { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'empty-4' }, appliedState: 'recorded' },
                { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'empty-5' }, appliedState: 'recorded' },
                { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'empty-6' }, appliedState: 'recorded' },
                {
                  profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'real-res' },
                  appliedState: 'recorded',
                  resources: { items: [{ ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'cfg' } }], total: 1 },
                },
                { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'empty-7' }, appliedState: 'recorded' },
              ], total: 9 },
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

  it('top-aligns SveltosTile values, uses even tile counts on Sveltos drawers, and avoids repeating dry-run and Sveltos notes', () => {
    const tileHtml = renderToStaticMarkup(<SveltosTile label="Sync mode" value="Continuous" />)
    expect(tileHtml).not.toContain('justify-between gap-1')
    expect(tileHtml).toContain('flex min-w-0 flex-col gap-1')

    const dryRunDrawer = renderToStaticMarkup(
      <SveltosProfileRenderer
        data={{ kind: 'ClusterProfile', metadata: { name: 'guardrails-next' } }}
        facts={{
          kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform', generation: 1,
          matchingCount: 2,
          syncMode: 'DryRun',
          modeNote: { code: 'dry_run', text: 'Dry run · no new changes' },
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          specSummary: {},
        }}
      />,
    )
    expect(dryRunDrawer).toContain('Matching clusters')
    expect(dryRunDrawer).not.toContain('Dry run · no new changes')
    expect(dryRunDrawer.match(/No new changes/g)).toHaveLength(1)
    expect(dryRunDrawer.match(/>Sync mode</g)).toHaveLength(1)

    const ccfgHtml = renderToStaticMarkup(
      <SveltosClusterConfigurationRenderer
        facts={{
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          hasStatus: true,

          groups: { items: [
            { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'p1' }, appliedState: 'recorded',   resources: { items: [{ ref: { group: '', kind: 'ConfigMap', namespace: 'app', name: 'c1' } }], total: 1 }, },
            { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'p2' }, appliedState: 'recorded' },
          ], total: 2 },
        }}
      />,
    )
    expect(ccfgHtml).toContain('From 2 profiles')
    expect(ccfgHtml).not.toContain('Profiles recorded')
    expect(ccfgHtml.match(/Recorded by Sveltos/g)).toHaveLength(1)

    const scHtml = renderToStaticMarkup(
      <SveltosClusterRenderer
        data={{ metadata: { namespace: 'fleet', name: 'spoke-b' } }}
        facts={{ ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b', uid: 'uid-spoke-b' }, ready: true, connectionStatus: 'Healthy', kubernetesVersion: 'v1.35.9', paused: false, pullMode: false }}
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
      <ResourceRendererDispatch
        expanded
        renderSidebar={() => <aside data-testid="sc-sidebar">sidebar</aside>}
        resource={{ kind: 'sveltosclusters', group: SVELTOS_CLUSTER_GROUP, namespace: 'fleet', name: 'spoke-b' }}
        data={{
          apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
          metadata: {
            namespace: 'fleet',
            name: 'spoke-b',
            labels: { 'app.kubernetes.io/name': 'fleet-app' },
            annotations: { 'a8r.io/owner': 'Fleet team' },
          },
        }}
        sveltos={{ cluster: { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b', uid: 'uid-spoke-b' }, ready: true, connectionStatus: 'Healthy', kubernetesVersion: 'v1.35.9', paused: false, pullMode: false } }}
        onCopy={() => {}}
        copied={null}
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
    expect(scMainCol.textContent).toContain('App Info')
    expect(scMainCol.textContent).toContain('fleet-app')
    expect(scMainCol.textContent).toContain('External Info')
    expect(scMainCol.textContent).toContain('Fleet team')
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
  })

  it('uses per-target summary policy on summary drawers', () => {
    const summaryCleanupHtml = renderToStaticMarkup(
      <SveltosClusterSummaryRenderer
        facts={{
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          state: 'cleanup',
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
          specSummary: { stopMatchingBehavior: 'LeavePolicies' },
        }}
      />,
    )
    expect(leaveConfigHtml).toContain('When a cluster stops matching')
    expect(leaveConfigHtml).toContain('Leave deployed objects in place')
  })
})
