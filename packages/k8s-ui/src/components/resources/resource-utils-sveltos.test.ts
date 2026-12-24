import { describe, expect, it } from 'vitest'
import { hasCuratedColumns } from './ResourcesView'
import { getSveltosColumnValue } from './resource-utils-sveltos'

const apiVersion = 'config.projectsveltos.io/v1beta1'
const pause = { annotations: { 'profile.projectsveltos.io/paused': 'true' } }

describe('Sveltos list columns', () => {
  it('claims only the Sveltos group', () => {
    for (const plural of ['clusterprofiles', 'profiles', 'clustersummaries', 'ClusterProfile', 'Profile', 'ClusterSummary']) {
      expect(hasCuratedColumns(plural, 'config.projectsveltos.io')).toBe(true)
      expect(hasCuratedColumns(plural, 'kubeflow.org')).toBe(false)
      expect(hasCuratedColumns(plural)).toBe(false)
    }
    expect(getSveltosColumnValue({ apiVersion: 'kubeflow.org/v1' }, 'sveltosSyncMode')).toBeUndefined()
  })

  it.each([
    [{}, {}, 'Active'],
    [pause, {}, 'Pause requested'],
    [pause, { reconciliationSuspended: true, suspensionReason: 'ClusterProfile is paused' }, 'Paused'],
    [{}, { reconciliationSuspended: true, suspensionReason: 'Profile is paused' }, 'Resume requested'],
    [{}, { reconciliationSuspended: true, suspensionReason: 'License expired' }, 'Suspended'],
  ])('reads the pause lifecycle of %j with %j as %s', (metadata, status, want) => {
    expect(getSveltosColumnValue({ apiVersion, metadata, status }, 'sveltosReconciliation')).toBe(want)
  })

  it('tells a recorded empty cluster list from one that was not reported', () => {
    expect(getSveltosColumnValue({ apiVersion, status: { matchingClusters: [] } }, 'sveltosClusters')).toBe('0')
    expect(getSveltosColumnValue({ apiVersion, status: {} }, 'sveltosClusters')).toBe('-')
  })

  it.each([
    ['Continuous', { status: 'Provisioned' }, 'Provisioned'],
    ['Continuous', { status: 'Provisioning' }, 'Provisioning'],
    ['Continuous', { status: 'Provisioning', failureMessage: 'health check failed', consecutiveFailures: 29 }, 'Failed · retrying'],
    ['Continuous', { status: 'FailedNonRetriable', failureMessage: 'conflict' }, 'Failed'],
    ['DryRun', { status: 'Failed', failureMessage: 'mode is DryRun. Nothing is reconciled' }, 'Dry run'],
    ['DryRun', { status: 'Provisioning' }, 'Dry run'],
    ['DryRun', { status: 'Failed', failureMessage: 'chart not found' }, 'Failed'],
    ['DryRun', { status: 'Provisioning', failureMessage: 'chart not found', consecutiveFailures: 2 }, 'Failed · retrying'],
  ])('reads a %s feature %j as %s', (syncMode, feature, want) => {
    const summary = { apiVersion, spec: { clusterProfileSpec: { syncMode } }, status: { featureSummaries: [{ featureID: 'Helm', ...feature }] } }
    expect(getSveltosColumnValue(summary, 'sveltosFeatures')).toBe(`Helm: ${want}`)
  })

  it('names the owning profile and the cluster of a summary', () => {
    const summary = {
      apiVersion,
      metadata: { ownerReferences: [{ apiVersion, kind: 'ClusterProfile', name: 'podinfo' }] },
      spec: { clusterNamespace: 'fleet', clusterName: 'spoke-a' },
    }
    expect(getSveltosColumnValue(summary, 'sveltosProfile')).toBe('podinfo')
    expect(getSveltosColumnValue(summary, 'sveltosCluster')).toBe('fleet/spoke-a')
  })
})
