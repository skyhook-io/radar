import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  type SveltosClusterDrawerFacts,
  type SveltosProfileDrawerFacts,
  type SveltosSummaryDrawerFacts,
} from '../../gitops/sveltos-display'
import { ResourceRendererDispatch, diagnoseHealthHint, getResourceStatus } from '../../shared/ResourceRendererDispatch'
import {
  SveltosClusterRenderer,
  SveltosClusterSummaryRenderer,
  SveltosProfileFacts,
  SveltosProfileRenderer,
  SveltosSummaryFacts,
  type SveltosSummaryFactsData,
} from './SveltosRenderers'

const failedInstallFacts: SveltosSummaryFactsData = {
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
    const html = renderToStaticMarkup(<SveltosSummaryFacts facts={failedInstallFacts} />)

    expect(html).toContain('Install failed')
    expect(html).not.toContain('Managing')
    expect(html.match(/no chart version found for podinfo-99\.0\.0/g)).toHaveLength(1)
    expect(html).toContain('chart=podinfo/podinfo, releaseNamespace=podinfo, releaseName=podinfo:')
    expect(html).toContain('3 attempts failed in a row')
  })

  it('keeps distinct release failures when repeatsFeatureFailure is false', () => {
    const facts: SveltosSummaryFactsData = {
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
    const html = renderToStaticMarkup(<SveltosSummaryFacts facts={facts} />)

    expect(html).toContain('Reconciliation failed')
    expect(html).toContain('A separate Helm error')
    expect(html).not.toContain('Install failed')
  })

  it('renders server-derived retrying feature status and dependency blockers', () => {
    const facts: SveltosSummaryFactsData = {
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
    const html = renderToStaticMarkup(<SveltosSummaryFacts facts={facts} onOpenDependency={() => {}} />)

    expect(html).toContain('Failed · retrying')
    expect(html).toContain('namespace &quot;canary-missing-ns&quot; not found')
    expect(html).toContain('Dependencies')
    expect(html).toContain('Open podinfo on this cluster')
  })

  it('omits Dependencies section when Go omitted routine dependency strings', () => {
    const html = renderToStaticMarkup(<SveltosSummaryFacts facts={failedInstallFacts} />)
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
    expect(profileHtml).toContain('Dry run · nothing applied')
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
    expect(clusterHtml).toContain('Down')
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
    expect(profileHtml).toContain('Sveltos profile')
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
    expect(clusterHtml).toContain('Cluster registration')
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
    })).toMatchObject({ text: 'Connection down', level: 'unhealthy' })

    expect(getResourceStatus('sveltosclusters', rawHealthy, {
      cluster: { ready: true, disconnected: false, connectionStatus: 'Healthy', paused: false, pullMode: false },
    })).toMatchObject({ text: 'Connection healthy', level: 'healthy' })
  })

  it('renders inline feature drift summary with earlier detections and unreconciled status', () => {
    const html = renderToStaticMarkup(
      <SveltosSummaryFacts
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
})
