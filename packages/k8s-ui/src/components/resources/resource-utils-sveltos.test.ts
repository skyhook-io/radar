import { describe, expect, it } from 'vitest'
import { hasCuratedColumns } from './ResourcesView'
import { getSveltosColumnValue } from './resource-utils-sveltos'

const apiVersion = 'config.projectsveltos.io/v1beta1'
const pause = { annotations: { 'profile.projectsveltos.io/paused': 'true' } }

describe('Sveltos list columns', () => {
  it('claims only the Sveltos group', () => {
    for (const plural of ['clusterprofiles', 'profiles', 'clustersummaries']) {
      expect(hasCuratedColumns(plural, 'config.projectsveltos.io')).toBe(true)
      expect(hasCuratedColumns(plural, 'kubeflow.org')).toBe(false)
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

  it('shows recorded feature statuses, and never a failure for a dry run', () => {
    const summary = (syncMode: string) => ({
      apiVersion,
      metadata: { ownerReferences: [{ apiVersion, kind: 'ClusterProfile', name: 'podinfo' }] },
      spec: { clusterNamespace: 'fleet', clusterName: 'spoke-a', clusterProfileSpec: { syncMode } },
      status: { featureSummaries: [{ featureID: 'Helm', status: 'FailedNonRetriable' }, { featureID: 'Resources', status: 'Provisioned' }] },
    })
    expect(getSveltosColumnValue(summary('Continuous'), 'sveltosFeatures')).toBe('Helm: Failed, Resources: Provisioned')
    expect(getSveltosColumnValue(summary('DryRun'), 'sveltosFeatures')).toBe('Dry run')
    expect(getSveltosColumnValue(summary('DryRun'), 'sveltosProfile')).toBe('podinfo')
    expect(getSveltosColumnValue(summary('DryRun'), 'sveltosCluster')).toBe('fleet/spoke-a')
  })
})
