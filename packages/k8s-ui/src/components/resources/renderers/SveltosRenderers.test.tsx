import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { SveltosResourceFacts } from '../../../types/sveltos'
import { getResourceStatus, ResourceRendererDispatch } from '../../shared/ResourceRendererDispatch'
import { hasCuratedColumns } from '../ResourcesView'
import { getCellFilterValue } from '../resource-utils'

const config = 'config.projectsveltos.io'
const lib = 'lib.projectsveltos.io'
const metadata = { name: 'demo', namespace: 'fleet' }

function render(kind: string, data: any, sveltos?: SveltosResourceFacts, expanded = false) {
  return renderToStaticMarkup(<ResourceRendererDispatch resource={{ kind, namespace: 'fleet', name: 'demo' }}
    data={data} sveltos={sveltos} expanded={expanded} onCopy={() => {}} copied={null} showCommonSections={false} />)
}

describe('Sveltos resource details', () => {
  const vectors = JSON.parse(readFileSync(fileURLToPath(new URL('../../../../../../pkg/sveltos/testdata/features.json', import.meta.url)), 'utf8'))
  for (const { feature, dryRun, want, summary: partial } of vectors) {
    if (partial) {
      it('lists configured features missing from status', () => {
        expect(getCellFilterValue(partial, 'sveltosFeatures', 'clustersummaries')).toBe(`Resources: Provisioned, Helm: ${want}`)
      })
      continue
    }
    it(`lists ${JSON.stringify(feature)} in dry run=${dryRun} as ${want}`, () => {
      const summary = {
        apiVersion: config + '/v1beta1', kind: 'ClusterSummary',
        spec: { clusterProfileSpec: { syncMode: dryRun ? 'DryRun' : 'Continuous' } },
        status: { featureSummaries: [{ ...feature, featureID: 'Helm' }] },
      }
      expect(getCellFilterValue(summary, 'sveltosFeatures', 'clustersummaries')).toBe(`Helm: ${want}`)
    })
  }

  it('shows a pause alongside the recorded failure in both layouts', () => {
    const data = {
      kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata,
      status: { reconciliationSuspended: true, featureSummaries: [{ featureID: 'Helm', status: 'Failed', failureMessage: 'missing chart' }] },
    }
    for (const expanded of [true, false]) {
      const html = render('clustersummaries', data, { state: 'Failed', paused: true, features: { Helm: 'Failed' } }, expanded)
      expect(html).toContain('Paused · showing recorded results')
      expect(html).toContain('missing chart')
    }
  })

  it('identifies the template input and distinguishes chart from release', () => {
    const data = {
      kind: 'Profile', apiVersion: config + '/v1beta1', metadata,
      spec: {
        templateResourceRefs: [{ identifier: 'Cfg', resource: { kind: 'ConfigMap', namespace: 'prod', name: 'cfg' } }],
        helmCharts: [{ chartName: 'repo/app', chartVersion: '1.2', releaseNamespace: 'apps', releaseName: 'store' }],
      },
    }
    const html = render('profiles', data, { state: 'Active' })
    expect(html).toContain('ConfigMap prod/cfg')
    expect(html).toContain('repo/app 1.2 → release apps/store')
  })

  it('shows the release holder, the dependency and the per-feature message in both layouts', () => {
    const data = {
      kind: 'ClusterSummary', apiVersion: config + '/v1beta1',
      metadata: { ...metadata, ownerReferences: [{ kind: 'Profile', name: 'owner', apiVersion: config + '/v1beta1' }] },
      spec: { clusterName: 'east', clusterNamespace: 'fleet', clusterType: 'Sveltos' },
      status: {
        featureSummaries: [{ featureID: 'Helm', status: 'Failed', failureMessage: 'cannot manage chart' }],
        helmReleaseSummaries: [{ releaseNamespace: 'apps', releaseName: 'shop', status: 'Conflict', conflictMessage: 'ClusterSummary blue managing it' }],
        dependencies: 'Waiting on database',
      },
    }
    const facts = { state: 'In conflict', dependencies: data.status.dependencies, features: { Helm: 'Failed' } }
    for (const expanded of [true, false]) {
      const html = render('clustersummaries', data, facts, expanded)
      for (const text of ['apps/shop', 'ClusterSummary blue managing it', 'cannot manage chart', 'Waiting on database', 'Profile owner', 'fleet/east']) expect(html).toContain(text)
    }
    expect(getResourceStatus('clustersummaries', data, facts)?.text).toBe('In conflict')
    expect(getCellFilterValue(data, 'sveltosFeatures', 'clustersummaries')).toBe('Helm: Failed')
    expect(render('clustersummaries', data)).not.toContain('Delivery')
    expect(getResourceStatus('clustersummaries', data)?.text).not.toBe('In conflict')
    const foreign = { ...data, apiVersion: 'foreign.' + data.apiVersion, spec: { marker: 'generic-probe' } }
    expect(render('clustersummaries', foreign, facts)).toContain('generic-probe')
    expect(getResourceStatus('clustersummaries', foreign, facts)?.text).not.toBe('In conflict')
  })

  it.each(['Blocked', 'Provisioning', 'Dry run', 'Removing'])('hides stale Helm diagnostics during %s', state => {
    const data = {
      kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata,
      status: {
        featureSummaries: [{ featureID: 'Helm', status: state, failureMessage: 'feature error' }],
        helmReleaseSummaries: [{ failureMessage: 'old version' }, { status: 'Conflict', conflictMessage: 'old holder' }, { releaseName: 'healthy-release', status: 'Managing' }],
      },
    }
    const html = render('clustersummaries', data, { state, features: { Helm: state }, dependencies: state === 'Blocked' ? 'Waiting on database' : undefined })
    expect(html).toContain(state === 'Blocked' ? 'Waiting on database' : state)
    expect(html).toContain('healthy-release')
    expect(html.includes('feature error')).toBe(state === 'Removing')
    expect(html).not.toMatch(/old version|old holder/)
  })

  it('distinguishes a missing match list from an evaluated empty list', () => {
    const data = {
      kind: 'Profile', apiVersion: config + '/v1beta1', metadata,
      status: { reconciliationSuspended: true, suspensionReason: 'Profile is paused' },
    }
    const html = render('profiles', data, { state: 'Paused' })
    expect(html).toContain('Not evaluated')
    expect(getCellFilterValue(data, 'sveltosClusters', 'profiles')).toBe('Not evaluated')
    expect(html).not.toContain('Matching clusters (0)')
    expect(render('profiles', { ...data, status: { matchingClusters: [] } }, { state: 'Active' })).toContain('Matching clusters (0)')
    expect(hasCuratedColumns('profiles', config)).toBe(true)
    expect(hasCuratedColumns('clusterprofiles', config)).toBe(true)
    expect(hasCuratedColumns('clustersummaries', config)).toBe(true)
    expect(hasCuratedColumns('profiles', 'other.io')).toBe(false)
  })

  it('keeps foreign Sets generic even with selectedClusterRefs', () => {
    const data = {
      kind: 'Set', apiVersion: lib + '/v1beta1', metadata,
      spec: { clusterSelector: { matchLabels: { region: 'east' } } },
      status: { selectedClusterRefs: [{ name: 'east-1' }] },
    }
    expect(getResourceStatus('sets', data)?.text).toBe('1 selected')
    const html = render('sets', data)
    expect(html).toContain('Selected clusters')
    expect(html).toContain('east-1')
    expect(html).toContain('region')
    const foreign = { ...data, apiVersion: 'other.' + data.apiVersion }
    expect(getResourceStatus('sets', foreign)?.text).not.toBe('1 selected')
    expect(render('sets', foreign)).not.toContain('Selected clusters')
  })

  it('treats the benign dry run as a preview while retaining real failures', () => {
    const data = {
      kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata,
      spec: { clusterProfileSpec: { syncMode: 'DryRun' } },
      status: {
        featureSummaries: [
          { featureID: 'Helm', status: 'Failed', failureMessage: vectors[0].feature.failureMessage },
          { featureID: 'Resources', status: 'Failed', failureMessage: 'missing source' },
        ],
      },
    }
    const html = render('clustersummaries', data, { state: 'Failed', features: { Helm: 'Dry run', Resources: 'Failed' } })
    expect(html).toContain('Dry run')
    expect(html).not.toContain(vectors[0].feature.failureMessage)
    expect(html).toContain('missing source')
    expect(getCellFilterValue(data, 'sveltosFeatures', 'clustersummaries')).toBe('Resources: Failed, Helm: Dry run')
  })

  it('hides recorded pending changes after reconciliation resumes', () => {
    const data = {
      kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata,
      status: {
        reconciliationSuspended: true,
        featureSummaries: [{ featureID: 'Helm', status: 'Provisioned' }],
        pendingFeatures: [{ featureID: 'Helm', message: 'Awaiting approval' }],
      },
    }
    const features = { Helm: 'Provisioned' }
    expect(render('clustersummaries', data, { state: 'Paused', paused: true, features })).toContain('Awaiting approval')
    data.status.reconciliationSuspended = false
    const resumed = render('clustersummaries', data, { state: 'Delivered', features })
    expect(resumed).not.toContain('Pending changes')
    expect(resumed).not.toContain('Awaiting approval')
  })

  it('shows connection failures alongside paused pull mode', () => {
    const data = { kind: 'SveltosCluster', apiVersion: lib + '/v1beta1', metadata, spec: { paused: true, pullMode: true }, status: { failureMessage: 'agent timeout' } }
    const html = render('sveltosclusters', data, { state: 'Down' })
    for (const text of ['agent timeout', 'Pull', 'Paused', 'Not reported']) expect(html).toContain(text)
    expect(html).not.toContain('Kubeconfig Secret')
  })
})
