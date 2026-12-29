import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { ResourceRef } from '../../../types/core'
import type { SveltosResourceFacts } from '../../../types/sveltos'
import { getResourceStatus, ResourceRendererDispatch } from '../../shared/ResourceRendererDispatch'
import { hasCuratedColumns } from '../ResourcesView'
import { getCellFilterValue } from '../resource-utils'
import { installations } from './SveltosInstalled'
import { RegisteredClusterContext } from '../../shared/RegisteredCluster'
import { SveltosRenderer } from './SveltosRenderers'
import { configurationName, reportName } from '../resource-utils-sveltos'
import { classifierColumns } from './sveltos-cells'
import { secretDiff } from './SveltosReport'

const config = 'config.projectsveltos.io'
const lib = 'lib.projectsveltos.io'
const metadata = { name: 'demo', namespace: 'fleet' }

function render(kind: string, data: any, sveltos?: SveltosResourceFacts, expanded = false) {
  return renderToStaticMarkup(<ResourceRendererDispatch resource={{ kind, namespace: 'fleet', name: 'demo' }}
    data={data} sveltos={sveltos} expanded={expanded} onCopy={() => {}} copied={null} showCommonSections={false} />)
}

describe('Sveltos resource details', () => {
  it('shows the next update window transition only while it is ahead', () => {
    const future = new Date(Date.now() + 3600000).toISOString()
    const registration = (paused: boolean, next: string) => render('sveltosclusters', {
      kind: 'SveltosCluster', apiVersion: lib + '/v1beta1', metadata, spec: { paused, activeWindow: {} },
      status: { nextUnpause: next, nextPause: next },
    }, { state: 'Ready' })
    expect(registration(true, future)).toMatch(/Opens [^<]*\d/)
    expect(registration(false, future)).toMatch(/Closes [^<]*\d/)
    expect(registration(true, '2020-01-01T00:00:00Z')).toContain('Scheduled')
  })

  it('passes only cluster registrations to the host across delivery and registration pages', () => {
    const spoke = { group: lib, kind: 'SveltosCluster', namespace: 'fleet', name: 'demo' }
    const capi = { ...spoke, group: 'cluster.x-k8s.io', kind: 'Cluster' }
    const profile = { group: config, kind: 'Profile', namespace: 'fleet', name: 'base' }
    const spec = { clusterNamespace: 'fleet', clusterName: 'demo', clusterType: 'Capi' }
    const seen: ResourceRef[] = []
    function Slot({ registration }: { registration: ResourceRef }) {
      seen.push(registration)
      return <span>Enrolled</span>
    }
    const html = renderToStaticMarkup(<RegisteredClusterContext.Provider value={Slot}>
      <SveltosRenderer data={{ kind: 'Profile', metadata }} facts={{ state: 'Active', results: { rows: [{ target: spoke, state: 'Delivered' }], notMatching: [{ target: { ...spoke, name: 'other' } }] } }} />
      <SveltosRenderer data={{ kind: 'ClusterSummary', metadata, spec }} facts={{ state: 'Delivered' }} />
      <SveltosRenderer data={{ kind: 'ClusterReport', metadata: { ...metadata, labels: { 'projectsveltos.io/cluster-type': 'Sveltos' } }, spec }} />
      <SveltosRenderer data={{ kind: 'SveltosCluster', metadata }} facts={{ state: 'Ready', results: { rows: [{ target: profile, state: 'Delivered' }] } }} />
    </RegisteredClusterContext.Provider>)
    expect(seen).toEqual([spoke, capi, spoke, spoke])
    expect(html).toContain('Managed cluster')
    expect(render('sveltosclusters', { kind: 'SveltosCluster', metadata, apiVersion: lib + '/v1beta1' }, { state: 'Ready' })).not.toContain('Managed cluster')
    expect(html.match(/Enrolled/g)).toHaveLength(4)
  })

  it('keeps partial totals numeric and groups label values by the exact API group', () => {
    const page = { kind: 'Classifier', apiVersion: lib + '/v1beta1', metadata: { uid: 'a' },
      spec: { classifierLabels: [{ key: 'disk', value: 'fast' }] } }
    expect(hasCuratedColumns('classifiers', lib)).toBe(true)
    expect(hasCuratedColumns('classifiers', 'foreign.io')).toBe(false)
    expect(getCellFilterValue(page, 'sveltosLabels', 'classifiers')).toBe('disk=fast')
    const [matches, problems] = classifierColumns({ a: { matched: 12, problems: 2, incomplete: true } })
    expect(matches.getSortValue?.(page)).toBe(12)
    expect(problems.getSortValue?.(page)).toBe(2)
    expect(matches.getSortValue?.({ metadata: { uid: 'b' } })).toBe(-1)
  })

  it('shows the current cluster label with the requested value and source', () => {
    const data = { apiVersion: lib + '/v1beta1', kind: 'SveltosCluster', metadata, status: {} }
    const html = render('sveltosclusters', data, { state: 'Connected', classification: { labels: [{
      key: 'disk', current: 'slow', expected: 'fast', owner: { kind: 'Classifier', namespace: '', name: 'storage', group: lib },
      requests: [{ classifier: { kind: 'Classifier', namespace: '', name: 'other', group: lib }, value: 'medium' }],
    }] } })
    expect(html.match(/disk=/g)).toHaveLength(1)
    expect(html).toContain('other')
    expect(html).toContain('medium')
    expect(html).toContain('disk=slow')
    expect(html).toContain('storage')
    expect(html).toContain('fast')
  })

  it('flags a silent script result without claiming the rule excluded the cluster', () => {
    const data = { apiVersion: lib + '/v1beta1', kind: 'Classifier', metadata,
      spec: { deployedResourceConstraint: { resourceSelectors: [{ kind: 'Namespace', version: 'v1', evaluate: 'return missing.field' }] } } }
    const html = render('classifiers', data, { state: '', classification: { clusters: [{
      cluster: { kind: 'SveltosCluster', namespace: 'fleet', name: 'edge' }, state: 'No match reported',
    }] } })
    expect(html).toContain('No match reported')
    expect(html).toContain('Sveltos agent logs')
  })

  it('links a disputed label and folds the management script only for Sveltos', () => {
    const data = { apiVersion: lib + '/v1beta1', kind: 'ManagementClusterClassifier', metadata,
      spec: { matchResources: [{ kind: 'Pod', namespace: 'fleet', version: 'v1' }], classificationLua: 'function evaluate() end', classifierLabels: [{ key: 'tier', value: 'blue' }, { key: 'zone', value: 'east' }] } }
    const html = render('managementclusterclassifiers', data, { state: '', classification: { reportsIncomplete: true, omittedClusters: 1, clusters: [{
      cluster: { kind: 'Cluster', namespace: 'fleet', name: 'edge' }, state: 'Label held', verifiedLabels: 1,
      labels: [{ key: 'tier', current: 'manual', requested: 'blue', state: 'Blocked', holder: { kind: 'Classifier', namespace: '', name: 'base' } }],
    }] } })
    expect(html).toContain('tier=blue')
    expect(html.indexOf('tier=blue')).toBeLessThan(html.indexOf('edge'))
    expect(html).toContain('1 of 2 labels set')
    expect(html).toContain('Pod in namespace fleet')
    expect(html).toContain('Current value: <code>manual</code>')
    expect(html).toContain('is managed by')
    expect(html).toContain('base')
    expect(html).toContain('aria-expanded="false"')
    expect(html).toContain('function evaluate')
    expect(html).not.toContain('Sveltos agent logs')
    expect(render('managementclusterclassifiers', { ...data, apiVersion: 'other.' + data.apiVersion })).not.toContain('tier=blue')
  })

  it('adds profiles after the Cluster API details only when results are present', () => {
    const data = { metadata, kind: 'Cluster', apiVersion: 'cluster.x-k8s.io/v1beta2', spec: { topology: { version: 'v1.32.4' } } }
    const base = render('clusters', data)
    expect(base).toContain('v1.32.4')
    expect(base).not.toContain('Sveltos profiles on this cluster')
    const html = render('clusters', data, { state: '', results: { rows: [{ target: { kind: 'ClusterProfile', name: 'baseline', namespace: '', group: config }, state: 'Paused' }] } })
    expect(html.indexOf('Sveltos profiles on this cluster')).toBeGreaterThan(html.indexOf('v1.32.4'))
    expect(html).toContain('baseline')

    const target = { kind: 'ClusterProfile', name: 'unmatched', namespace: '', group: config }
    const notMatching = [{ target, reason: 'Label region is missing.' }]
    const former = render('clusters', data, { state: '', results: { rows: [{ target, state: 'Delivered', outsideMatch: true }] } })
    expect(former).toContain('Sveltos profiles that no longer match this cluster')
    const empty = render('clusters', data, { state: '', results: { rows: [], notMatching } })
    expect(empty).toContain('Sveltos profiles not on this cluster (1)')
    expect(empty).not.toContain('Label region is missing.')
  })

  it.each([
    ['ClusterProfile', 'clusterprofiles', 'SveltosCluster', 'Clusters not matched (1)'],
    ['SveltosCluster', 'sveltosclusters', 'ClusterProfile', 'Profiles not on this cluster (1)'],
  ])('explains what matches and what doesn’t on a %s', (kind, resource, other, title) => {
    const data = { metadata, kind, apiVersion: (kind === 'ClusterProfile' ? config : lib) + '/v1beta1' }
    const target = { kind: other, name: 'east', namespace: 'fleet', group: other === 'ClusterProfile' ? config : lib }
    const notMatching = [{ target, reason: 'Label region is missing, needs north.' }]
    const row = { target: { ...target, name: 'west' }, state: 'Delivered', matchReason: 'Matched by name.' }
    const html = render(resource, data, { state: 'Active', results: { rows: [row], notMatching, matchNotes: ['Limited scope.'] } })
    for (const text of [title, 'Matched by name.', 'Limited scope.']) expect(html).toContain(text)
    expect(html).not.toContain('Label region')
    const open = render(resource, data, { state: 'Active', results: { rows: [], notMatching } })
    for (const text of ['No matches recorded.', 'fleet/east', 'Label region']) expect(open).toContain(text)
  })

  it('keeps rollout advice next to the failure and explains profile rules', () => {
    const data = { metadata, kind: 'Profile', apiVersion: config + '/v1beta1',
      spec: { maxUpdate: '50%', policyRefs: [{ kind: 'ConfigMap', name: 'rules' }], tier: 40, dependsOn: ['base'], stopMatchingBehavior: 'LeavePolicies' } }
    const rows = [{ target: { namespace: 'fleet', kind: 'SveltosCluster', name: 'east' },
      state: 'Failed', reason: 'Missing chart', rolloutNote: 'Holding a rollout slot.' }]
    const rollout = { limit: 2, updated: 1, updating: 2, waiting: 1, unreadable: 1, message: 'The rollout is stuck on fleet/east.' }
    const detail = (spec: object, state = 'Active', progress?: typeof rollout) => renderToStaticMarkup(<SveltosRenderer data={{ ...data, spec }} facts={{ state, results: { rows, rollout: progress } }} />)
    const html = detail(data.spec, 'Active', rollout)
    for (const text of ['50%', 'Rollout: 2 at a time · 1 updated · 2 updating · 1 waiting · 1 with unknown position', 'Holding a rollout slot.', 'Missing chart',
      'Cleanup', 'Clusters that haven’t received the latest version follow the rule they got.', 'Leaves what it installed', 'at once', 'base', '40 · Lower numbers win']) expect(html).toContain(text)
    expect(html.indexOf(rollout.message)).toBeLessThan(html.indexOf('Missing chart'))
    expect(html).toContain(rollout.message)
    expect(detail({ tier: 100 })).toContain('Removes what it installed')
    expect(detail({ tier: 100 })).not.toMatch(/Priority|Update limit|rule they got/)
    expect(detail({ maxUpdate: 2 })).toContain('2 at a time')
    expect(detail({ maxUpdate: '2' })).toContain('2% at a time')
    expect(detail({}, 'Paused')).toContain('Clusters that haven’t received the latest version follow the rule they got.')
    expect(detail({ syncMode: 'OneTime' })).toContain('Clusters that already have this profile keep the rule they got.')
    expect(detail({ ...data.spec, syncMode: 'DryRun' })).toContain('can wait until it leaves dry run')
    expect(detail({ ...data.spec, syncMode: 'DryRun' })).not.toContain('at once')
    expect(detail({ maxUpdate: 1, patchesFrom: [{ kind: 'Secret', name: 'patch' }] })).toContain('at once')
    expect(detail({ maxUpdate: 1, helmCharts: [{ repositoryURL: 'gitrepository://fleet/source/chart' }] })).toContain('at once')
    expect(detail({ maxUpdate: 1, helmCharts: [{ repositoryURL: 'https://example.org' }] })).not.toContain('at once')
  })

  it('puts failed delivery in the header and keeps reconciliation visible', () => {
    const data = { metadata, kind: 'Profile', apiVersion: config + '/v1beta1', status: { matchingClusters: [{ name: 'east' }] } }
    const summary = { group: config, kind: 'ClusterSummary', namespace: 'fleet' }
    const delivered = { target: { namespace: 'fleet', kind: 'SveltosCluster', name: 'east' }, state: 'Delivered', clusterSummary: { ...summary, name: 'ok' } }
    const failure = { ...delivered, target: { ...delivered.target, name: 'west' }, state: 'Failed', reason: 'Missing chart', clusterSummary: { ...summary, name: 'bad' } }
    const facts = { state: 'Active', results: { rows: [failure, delivered, { ...delivered, target: { ...delivered.target, name: 'old' }, clusterSummary: { ...summary, name: 'gone' }, outsideMatch: true }] } }
    expect(getResourceStatus('profiles', data, facts)?.text).toBe('Failed')
    expect(getResourceStatus('profiles', data, { ...facts, state: 'Paused' })?.text).toBe('Paused')
    for (const expanded of [true, false]) {
      const html = render('profiles', data, facts, expanded)
      expect(html).toContain('1 failed · 1 delivered')
      expect(html).toContain('Active')
      expect(html).toContain('Missing chart')
      expect(html).toContain('ClusterSummary')
      expect(html).toContain('Clusters that no longer match')
    }
    expect(render('profiles', data, { state: 'Active' })).not.toContain('delivered')
    expect(render('profiles', data, { state: 'Active', results: { rows: [] } })).not.toContain('fleet/east')
    const cluster = { metadata, apiVersion: lib + '/v1beta1', kind: 'SveltosCluster', status: { connectionStatus: 'Down' } }
    const down = { state: 'Down', results: { rows: [{ ...failure, target: { name: 'base', kind: 'ClusterProfile', namespace: '' } }] } }
    expect(getResourceStatus('sveltosclusters', cluster, down)?.text).toBe('Down')
    const html = render('sveltosclusters', cluster, down)
    expect(html).toContain('1 failed')
    expect(html).toContain('cluster is down')
    expect(render('sveltosclusters', { ...cluster, status: {} }, { ...down, state: 'Not reported' })).toContain('confirm cluster readiness')
    expect(html).toContain('ClusterProfile')
    expect(html).toContain('base')
    const preview = { ...down.results.rows[0], state: 'Dry run failed' }
    expect(render('sveltosclusters', cluster, { state: 'Down', results: { rows: [...down.results.rows, preview] } })).toContain('1 failed · 1 dry run failed')
    const none = render('sveltosclusters', cluster, { state: 'Down', results: { rows: [] } })
    expect(none).toContain('No matches recorded.')
    expect(none).not.toContain('last report')
  })

  it.each(['Failed', 'Dry run failed', 'Would conflict'])('shows the preview outcome for %s', state => {
    const data = { metadata, kind: 'ClusterProfile', apiVersion: config + '/v1beta1', spec: { syncMode: 'DryRun' } }
    const rows = [state, 'Dry run'].map((state, i) => ({ target: { namespace: 'fleet', kind: 'SveltosCluster', name: String(i) }, state }))
    const facts = { state: 'Active', results: { rows } }
    expect(getResourceStatus('clusterprofiles', data, facts)?.text).toBe(state === 'Would conflict' ? 'Dry run' : state)
    const html = render('clusterprofiles', data, facts)
    expect(html).toContain(`1 ${state.toLowerCase()} · 1 dry run`)
    expect(html).toContain(state)
  })

  it('pages even failures after 25 and excludes former matches from cluster counts', () => {
    const data = { metadata, apiVersion: lib + '/v1beta1', kind: 'SveltosCluster' }
    const rows = Array.from({ length: 28 }, (_, i) => ({
      target: { name: 'base-' + i, kind: 'ClusterProfile', namespace: '' }, state: 'Failed', outsideMatch: i === 27,
    }))
    const html = render('sveltosclusters', data, { state: 'Connected', results: { rows } })
    expect(html).toContain('Failed</span>')
    expect(html).toContain('1–25 of 27')
    expect(html).not.toContain('base-25')
    expect(html).toContain('Profiles that no longer match this cluster')
  })

  it('counts every state and only promotes matching problems', () => {
    const data = { metadata, kind: 'ClusterProfile', apiVersion: config + '/v1beta1' }
    const rows = ['In progress', 'No access', 'No access', 'Paused', 'Unavailable', 'Pending', 'Failed'].map((state, i) => ({
      target: { namespace: 'fleet', kind: 'SveltosCluster', name: String(i) }, state, outsideMatch: state === 'Failed',
    }))
    const facts = { state: 'Active', results: { rows } }
    expect(getResourceStatus('clusterprofiles', data, facts)?.text).toBe('Active')
    const html = render('clusterprofiles', data, facts)
    expect(html).toContain('1 in progress · 2 inaccessible · 1 paused · 1 unavailable · 1 pending')
    expect(html).not.toContain('delivered')
    expect(render('clusterprofiles', data, { state: 'Paused', results: { rows: [] } })).toContain('No matches recorded.')
  })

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

  it('shows the detection time without names and warns about resuming a paused summary', () => {
    const data = {
      kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata: { ...metadata, annotations: { 'cluster.x-k8s.io/paused': '' } },
      status: { featureSummaries: [{ featureID: 'Resources', status: 'Provisioning', driftHistory: { lastDetectedTime: '2026-01-01T10:00:00Z' } }] },
    }
    const html = render('clustersummaries', data, { state: 'Paused', paused: true, features: { Resources: 'Provisioning' } })
    expect(html).toContain('record which object changed')
    expect(html).toContain('Redeploy pending. Resuming can overwrite')
  })

  it('keeps a managed Helm release pending after feature success', () => {
    const data = {
      kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata,
      status: {
        featureSummaries: [{ featureID: 'Helm', status: 'Provisioned', driftHistory: { lastDetectedTime: '2026-01-01T10:00:00Z' } }],
        helmReleaseSummaries: [{ status: 'Managing', needsRedeploy: true }],
      },
    }
    const html = render('clustersummaries', data, { state: 'Delivered', features: { Helm: 'Provisioned' } })
    expect(html).toContain('Redeploy pending.')
    expect(html).not.toContain('Sveltos has redeployed')
    expect(render('clustersummaries', data, { state: 'Cleaning up', features: { Helm: 'Removing' } })).not.toContain('Redeploy pending.')
  })

  it('shows profile failures with unavailable summaries', () => {
    const data = { kind: 'SveltosCluster', apiVersion: lib + '/v1beta1', metadata }
    const target = { kind: 'ClusterProfile', name: 'base', namespace: '', group: config }
    const html = render('sveltosclusters', data, { state: 'Connected', results: { unavailable: true, rows: [{ target, state: 'Failed', reason: 'Admission denied' }] } })
    expect(html).toContain('Admission denied')
    expect(html).toContain('Only failures reported by profiles are shown.')
    const empty = render('sveltosclusters', data, { state: 'Connected', results: { unavailable: true, rows: [] } })
    expect(empty).toContain('Radar couldn’t load delivery results for this cluster.')
  })

  const driftCases = JSON.parse(readFileSync(fileURLToPath(new URL('../../../../../../pkg/sveltos/testdata/drift.json', import.meta.url)), 'utf8'))
  for (const { feature, queued, redeployed, dryRun } of driftCases) {
    it(`shows drift for ${JSON.stringify(feature)}${dryRun ? ' in a dry run' : ''}`, () => {
      const resources = ['web', 'api', 'worker', 'jobs'].map((name, i) => ({
        kind: 'Deployment', namespace: 'shop', name, detectedTime: `2026-01-01T10:00:0${4-i}Z`,
        helmReleaseName: 'store', helmReleaseNamespace: 'releases',
      }))
      const driftHistory = { lastDetectedTime: resources[0].detectedTime, resources, truncated: true }
      const data = {
        kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata,
        spec: { clusterProfileSpec: { syncMode: dryRun ? 'DryRun' : 'ContinuousWithDriftDetection' } },
        status: { featureSummaries: [{ featureID: 'Helm', ...feature, driftHistory }], suspensionReason: 'Owning Profile/ClusterProfile is paused' },
      }
      for (const paused of [true, false]) {
        const html = render('clustersummaries', data, { state: 'Paused', paused, features: { Helm: feature.status } }, true)
        expect(html).toContain('Deployment shop/web')
        expect(html).toContain('Helm release releases/store')
        expect(html).toContain('1 more object')
        expect(html).toContain('Sveltos omitted')
        expect(html.includes('Sveltos has redeployed')).toBe(!!redeployed)
        expect(html.includes('Resuming can overwrite')).toBe(!!queued && paused)
        expect(html.includes('Redeploy pending')).toBe(!!queued)
      }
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

  it('shows the effective namespace, values and sanitized sources without printing inputs', () => {
    const chart = {
      chartName: 'repo/app', chartVersion: '{{ .Version }}', releaseName: 'web', releaseNamespace: 'shop',
      repositoryURL: 'https://demo:password@charts.example.com/stable?token=private',
      values: 'hidden-value', valuesFrom: [{ kind: 'Secret', name: 'values', namespace: 'other', optional: true }],
    }
    const spec = {
      helmCharts: [chart, { ...chart, repositoryURL: 'gitrepository://other/repo/charts/app', chartName: 'ignored', chartVersion: 'ignored' }],
      policyRefs: [{ kind: 'ConfigMap', name: 'policy', deploymentType: 'Local' },
        { remoteURL: { url: 'https://host/{{ .Name }}/app' } }],
      kustomizationRefs: [{ kind: 'Bucket', name: 'base', path: 'overlays/prod', components: ['logging'],
        targetNamespace: 'apps', values: { key: 'hidden-value' }, valuesFrom: [{ kind: 'ConfigMap', name: '{{ .Name }}' }] }],
      templateResourceRefs: [{ identifier: 'Region', resource: { kind: 'ConfigMap', name: 'input', namespace: 'elsewhere' } }],
      patches: [{ patch: 'hidden-value' }], validateHealths: [{ name: 'ready' }], transitionFrom: ['baseline'],
      preDeployChecks: [{ name: 'quota' }], preDeleteChecks: [{ name: 'backups' }], postDeleteChecks: [{ name: 'removed' }],
      patchesFrom: [{ kind: 'ConfigMap', name: 'rules' }], driftExclusions: [{ paths: ['/spec/replicas'] }],
      healthMonitoring: { enabled: true, healthChecks: ['availability'] },
      continueOnError: true, continueOnConflict: true, maxConsecutiveFailures: 4,
    }
    const page = (kind: string) => renderToStaticMarkup(<SveltosRenderer data={{ kind, metadata, spec }} facts={{ state: 'Active' }} onNavigate={() => {}} />)
    const html = page('Profile')
    for (const text of ['https://charts.example.com/stable', 'Set per cluster', 'aria-label="{{ .Version }}"', 'GitRepository fleet/repo',
      'charts/app', 'Secret fleet/values', 'Optional', 'ConfigMap fleet/policy', 'Management cluster', 'https://host/{{ .Name }}/app',
      'Bucket fleet/base', 'overlays/prod', 'logging', 'apps', 'Inline values', 'Region', 'ConfigMap fleet/input', 'ready', 'baseline']) {
      expect(html).toContain(text)
    }
    for (const text of ['password', 'private', 'ignored', 'hidden-value', 'other/', 'elsewhere/', 'Name not reported']) expect(html).not.toContain(text)
    const global = page('ClusterProfile')
    expect(global).toContain('In each matching cluster’s namespace')
    expect(global).toContain('GitRepository other/repo')
    for (const value of ['quota', 'backups', 'removed', 'availability', 'Inline patches', 'Drift exclusions',
      'ConfigMap rules', 'Stop after 4 consecutive failures per feature', 'On conflict', 'On error']) expect(global).toContain(value)
    expect(html).not.toContain('availability')
    expect(global).toContain('Secret other/values')
    expect(global).toContain('ConfigMap elsewhere/input')
    expect(global).not.toMatch(/<button[^>]*>ConfigMap policy<\/button>/)
    expect(global).toMatch(/<button[^>]*>GitRepository other\/repo<\/button>/)
  })

  it('shows only applicable reconciliation overrides and checks', () => {
    const page = (spec: object) => render('profiles', { kind: 'Profile', metadata, apiVersion: config + '/v1beta1', spec }, { state: 'Active' })
    expect(page({ continueOnError: false, continueOnConflict: false })).not.toMatch(/On error|On conflict/)
    expect(page({ syncMode: 'DryRun', continueOnError: true, continueOnConflict: true })).not.toMatch(/On error|On conflict/)
    const html = page({ healthMonitoring: { enabled: true, defaultChecks: false, healthChecks: ['custom'] } })
    expect(html).toContain('No checks configured')
    expect(html).toContain('Only ClusterProfiles')
    expect(html).not.toContain('Template inputs')
  })

  it('does not infer namespace scope for arbitrary template resources', () => {
    const spec = { templateResourceRefs: [{ identifier: 'NS', resource: { apiVersion: 'v1', kind: 'Namespace', name: 'prod' } }] }
    const html = render('clusterprofiles', { kind: 'ClusterProfile', metadata, apiVersion: config + '/v1beta1', spec }, { state: 'Active' })
    expect(html).toContain('Namespace prod')
    expect(html.match(/Template inputs/g)).toHaveLength(1)
    expect(html).toContain('Template inputs (1)')
    expect(html).not.toContain('matching cluster’s namespace')
  })

  it('protects expressions, failed targets and pending changes in both layouts', () => {
    const url = 'https://demo:private@host/app?token=private'
    const message = 'failed to fetch ' + url
    const failedTemplate = 'failed to instantiate URL https://{{ .Cluster.metadata.labels.missing }}:private@host/app?sig=private: error executing template'
    const spec = { helmCharts: [{ repositoryURL: '{{ printf "' + url + '/%s" .Cluster.name }}', chartVersion: '{{ .Version }}' },
      { repositoryURL: '{{ if .Cluster.spec.paused }}https://a.example{{ else }}https://u:private@b.example{{ end }}' },
      { repositoryURL: 'gitrepository://fleet/repo/charts/app', releaseName: 'web', values: '  ' }] }
    const profile = render('profiles', { kind: 'Profile', metadata, apiVersion: config + '/v1beta1', spec }, {
      state: 'Paused', results: { rows: [
        { target: { kind: 'SveltosCluster', namespace: 'fleet', name: 'east' }, state: 'Failed', reason: message },
        { target: { kind: 'SveltosCluster', namespace: 'fleet', name: 'west' }, state: 'Failed', reason: failedTemplate },
      ],
        resume: { pending: [{ featureID: 'Resources', reason: 'EvaluationFailed', message, clusters: 1 }] } },
    })
    expect(profile).not.toContain('private')
    expect(profile.match(/failed to fetch/g)).toHaveLength(2)
    for (const button of profile.match(/<button[^>]*>.*?<\/button>/gs) ?? []) {
      expect(button).not.toContain('tabindex="0"')
    }
    expect(profile).not.toContain('Values (1)')
    expect(profile).toContain('Release web · charts/app')
    const summary = render('clustersummaries', { kind: 'ClusterSummary', metadata, apiVersion: config + '/v1beta1',
      status: { featureSummaries: [{ featureID: 'Resources', status: 'Failed', failureMessage: failedTemplate }],
        pendingFeatures: [{ featureID: 'Resources', reason: 'EvaluationFailed', message,
        items: [{ kind: 'ConfigMap', name: 'source', change: 'Changed', detail: message }] }] },
    }, { state: 'Paused', paused: true, features: { Resources: 'Failed', Helm: 'Provisioned' } })
    expect(summary.match(/failed to fetch/g)).toHaveLength(2)
    expect(summary).not.toContain('private')
    for (const html of [profile, summary]) expect(html).toContain('Message hidden because it may contain credentials.')
  })

  it('keeps slashes inside a Flux name expression and leaves the dynamic source unlinked', () => {
    const repositoryURL = 'gitrepository://other/{{ index .Cluster.metadata.labels "example.org/repository" }}/charts/web'
    const spec = { helmCharts: [{ repositoryURL, releaseName: 'web' }] }
    const html = renderToStaticMarkup(<SveltosRenderer data={{ kind: 'Profile', metadata, spec }} facts={{ state: 'Active' }} onNavigate={() => {}} />)
    expect(html).toContain('Release web · charts/web')
    expect(html).toContain('aria-label="{{ index .Cluster.metadata.labels &quot;example.org/repository&quot; }}"')
    expect(html).not.toMatch(/<button[^>]*>GitRepository/)
  })

  it('keeps a single chart open and makes values and templates visible on demand', () => {
    const chart = {
      chartName: 'demo/app', chartVersion: '1.2', releaseNamespace: 'apps', releaseName: 'web',
      repositoryURL: 'https://charts.example.com/stable', valuesFrom: [{ kind: 'Secret', name: 'config' }],
    }
    const data = { kind: 'Profile', apiVersion: config + '/v1beta1', metadata, spec: { helmCharts: [chart] } }
    const html = render('profiles', data, { state: 'Active' })
    expect(html).toContain('Repository https://charts.example.com/stable')
    expect(html).toMatch(/Values from <span[^>]*>Secret fleet\/config</)
    expect(html).not.toContain('Values (1)')
    expect(html).not.toContain('Template inputs, patches and checks')
    const many = render('profiles', { ...data, spec: { helmCharts: [chart, { ...chart, helmChartAction: 'Uninstall' }] } }, { state: 'Active' })
    expect(many).toContain('Values (1)')
    expect(many).toContain('Uninstall release apps/web')
    expect(many.split('charts.example.com')).toHaveLength(2)
  })

  it('reports consecutive failures only while failing and chart updates only on managed releases', () => {
    const summary = (state: string, count: number) => render('clustersummaries', {
      kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata, spec: {},
      status: {
        featureSummaries: [{ featureID: 'Helm', status: 'FailedNonRetriable', failureMessage: 'fetch https://u:private@host/index.yaml?token=private-token', consecutiveFailures: count }],
        helmReleaseSummaries: [{ status: 'Managing', latestVersion: '3.0', latestPatchVersion: '2.1.2' },
          { status: 'Conflict', latestVersion: 'stale' }],
      },
    }, { state: 'Failed', features: { Helm: state } })
    const html = summary('Failed · non-retriable', 2)
    expect(html).toContain('Failed 2 times in a row')
    expect(html).toContain('retries stopped')
    expect(html).toContain('Newer chart available · 3.0 · Patch 2.1.2')
    expect(html).not.toContain('stale')
    expect(html).not.toContain('private')
    expect(html).not.toContain('token=')
    expect(summary('Failed', 49874)).toContain((49874).toLocaleString())
    expect(summary('Failed', 1)).not.toContain('times in a row')
    expect(summary('Provisioned', 3)).not.toContain('times in a row')
  })

  it('identifies the template input and distinguishes chart from release', () => {
    const data = {
      kind: 'Profile', apiVersion: config + '/v1beta1', metadata: { ...metadata, namespace: 'prod' },
      spec: {
        templateResourceRefs: [{ identifier: 'Cfg', resource: { kind: 'ConfigMap', namespace: 'prod', name: 'cfg' } }],
        helmCharts: [{ chartName: 'repo/app', chartVersion: '1.2', releaseNamespace: 'apps', releaseName: 'store' },
          { chartName: 'repo/old', chartVersion: '1', releaseNamespace: 'apps', releaseName: 'old', helmChartAction: 'Uninstall' }],
      },
    }
    const html = render('profiles', data, { state: 'Active' })
    expect(html).toContain('ConfigMap prod/cfg')
    const pinned = render('profiles', { ...data, metadata }, { state: 'Active' })
    expect(pinned).toContain('ConfigMap fleet/cfg')
    expect(pinned).not.toContain('ConfigMap prod/cfg')
    expect(html).toContain('repo/app 1.2 → release apps/store')
    expect(html).toContain('Uninstall release apps/old')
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
    const preview = { ...data, spec: { ...data.spec, clusterProfileSpec: { syncMode: 'DryRun' } } }
    const failed = render('clustersummaries', preview, { ...facts, state: 'Dry run failed' })
    expect(failed).toContain('cannot manage chart')
    expect(failed).not.toContain('ClusterSummary blue managing it')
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

  it('keeps the recorded selection when the cluster cannot be inspected', () => {
    const data = { apiVersion: lib + '/v1beta1', kind: 'ClusterSet', metadata, spec: { maxReplicas: 1 }, status: { selectedClusterRefs: [{ kind: 'Cluster', namespace: 'hidden', name: 'blue' }] } }
    const facts = { state: '', selection: { clustersIncomplete: true, profiles: [], clusters: [
      { cluster: { namespace: 'hidden', kind: 'Cluster', name: 'blue', group: 'cluster.x-k8s.io' }, state: 'Selected', reason: '' },
    ] } }
    const html = render('clustersets', data, facts)
    expect(getResourceStatus('clustersets', data, facts)?.text).toBe('1/1 selected')
    expect(html).toContain('hidden/blue')
  })

  it('retains status references without derived selection on an older Radar', () => {
    const data = { apiVersion: lib + '/v1beta1', kind: 'Set', metadata, status: {
      matchingClusterRefs: [{ name: 'east' }, { name: 'south' }], selectedClusterRefs: [{ name: 'east' }],
    } }
    const html = render('sets', data)
    expect(html).toContain('fleet/south')
    expect(html.match(/fleet\/east/g)?.length).toBeGreaterThanOrEqual(2)
  })

  it('keeps foreign Sets generic even with selectedClusterRefs', () => {
    const data = {
      kind: 'Set', apiVersion: lib + '/v1beta1', metadata,
      spec: { clusterSelector: { matchLabels: { region: 'east' } } },
      status: { selectedClusterRefs: [{ name: 'east-1' }] },
    }
    expect(getResourceStatus('sets', data)?.text).toBe('Limit now zero')
    const html = render('sets', data, { state: '', selection: {
      clusters: [{ cluster: { kind: 'SveltosCluster', name: 'east-1', namespace: 'fleet', group: lib }, state: 'Selected', reason: 'Listed by name.' }],
      profiles: [{ kind: 'Profile', name: 'apps', group: config, namespace: 'fleet' }],
    } })
    expect(html).toContain('Listed by name.')
    expect(html).toContain('apps')
    expect(html).toContain('1/0 selected')
    expect(render('sets', data)).toContain('east-1')
    expect(html).toContain('east-1')
    expect(html).toContain('region')
    const foreign = { ...data, apiVersion: 'other.' + data.apiVersion }
    expect(getResourceStatus('sets', foreign)?.text).not.toBe('Limit now zero')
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

  it('warns about unreadable results without claiming there are no edits', () => {
    const html = render('profiles', { kind: 'Profile', metadata, apiVersion: config + '/v1beta1', spec: {} }, {
      state: 'Paused', results: { rows: [], resume: { unreadable: 1 } },
    })
    expect(html).toContain('Radar couldn’t read results for 1 cluster.')
    expect(html).not.toContain('No source changes recorded here.')
  })

  it('puts withdrawals before pending changes and counts omitted entries on the profile', () => {
    const html = render('profiles', { kind: 'Profile', metadata, apiVersion: config + '/v1beta1', spec: {} }, {
      state: 'Paused', results: { rows: [], resume: {
        leaving: [{ kind: 'SveltosCluster', group: lib, name: 'south', namespace: 'fleet' }],
        unreadable: 2, matchesIncomplete: true, truncated: true,
        removals: [{ kind: 'HelmChart', namespace: 'apps', name: 'shop', clusters: 12,
          targets: [{ kind: 'SveltosCluster', group: lib, name: 'north', namespace: 'fleet' }] }],
        omittedRemovals: 3, omittedChanges: 2,
        pending: Array.from({ length: 7 }, (_, i) => ({ featureID: 'Resources', reason: 'ConfigurationChanged', clusters: 2,
          kind: 'ConfigMap', namespace: 'fleet', name: 'source-' + i, change: 'Changed' })),
      } },
    })
    expect(html).toContain('fleet/south')
    expect(html.indexOf('fleet/south')).toBeLessThan(html.indexOf('ConfigMap fleet/source-0 changed · 2 clusters'))
    expect(html).toContain('Helm release apps/shop may be uninstalled from fleet/north, 11 more.')
    expect(html).toContain('3 more at risk')
    expect(html).toContain('2 more changes')
    expect(html).toContain('Sveltos can miss changes')
    expect(html).toContain('source-5')
    const once = render('profiles', { kind: 'Profile', metadata, apiVersion: config + '/v1beta1',
      spec: { syncMode: 'OneTime', stopMatchingBehavior: 'LeavePolicies' } }, {
      state: 'Paused', results: { rows: [], resume: {
        leaving: [{ kind: 'Cluster', group: 'cluster.x-k8s.io', namespace: 'fleet', name: 'south' },
          { kind: 'Cluster', group: 'cluster.x-k8s.io', namespace: 'fleet', name: 'west', keepsResources: true }],
        pending: [{ featureID: 'Resources', reason: 'ConfigurationChanged', kind: 'ConfigMap',
          namespace: 'fleet', name: 'rules', change: 'Removed', required: true, clusters: 1 }],
      } },
    })
    expect(once).toContain('fleet/south no longer matches and may lose deployed resources.')
    expect(once).toContain('fleet/west no longer matches and will keep deployed resources.')
    expect(once).toContain('required ConfigMap fleet/rules')
    expect(once).toContain('deployment can fail')
    expect(html).toContain('couldn’t read results for 2 clusters')
  })

  it('hides recorded pending changes after reconciliation resumes', () => {
    const data = {
      kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata,
      status: {
        reconciliationSuspended: true,
        featureSummaries: [{ featureID: 'Helm', status: 'Provisioned' }],
        pendingFeatures: [{ featureID: 'Helm', reason: 'ConfigurationChanged', message: 'Awaiting approval',
          items: [{ kind: 'HelmChart', name: 'portal', namespace: 'apps', change: 'Changed', detail: 'values changed' }] }],
      },
    }
    const features = { Helm: 'Provisioned' }
    const paused = render('clustersummaries', data, { state: 'Paused', paused: true, features })
    expect(paused).toContain('Configuration changed · Awaiting approval')
    expect(paused).toContain('Helm release apps/portal changed (values changed)')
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

describe('Sveltos dry runs', () => {
  const report = {
    kind: 'ClusterReport', apiVersion: config + '/v1beta1',
    metadata: { ...metadata, name: 'p--demo--capi--east', ownerReferences: [{ apiVersion: config + '/v1beta1', kind: 'Profile', name: 'demo' }] },
    spec: { clusterNamespace: 'fleet', clusterName: 'east' },
  }

  it('keeps partial, empty and failed reports out of unchanged groups', () => {
    const data = { metadata, kind: 'Profile', apiVersion: config + '/v1beta1', spec: { syncMode: 'DryRun' } }
    const rows = ['Partial', 'Empty', 'Failed'].map((state, i) => ({
      target: { namespace: 'fleet', kind: 'Cluster', name: 'cluster-' + i }, state: 'Dry run',
      preview: { state, plan: i === 1 ? undefined : 'retained' },
    }))
    const plans = { retained: { counts: { 'No Action': 1 } } }
    const html = render('profiles', data, { state: 'Active', results: { rows, plans } })
    for (const label of ['Preview failed', 'Empty report', 'Some features have no entries', 'cluster-1']) expect(html).toContain(label)
    expect(html).not.toContain('No changes')
  })

  it('groups only equal outlines, prioritizes risk and names gaps separately', () => {
    const data = { metadata, kind: 'ClusterProfile', apiVersion: config + '/v1beta1', spec: { syncMode: 'DryRun' } }
    const rows = Array.from({ length: 40 }, (_, i) => ({
      target: { namespace: 'fleet', kind: 'SveltosCluster', name: String(i) }, state: 'Dry run',
      preview: { plan: i < 38 ? 'normal' : 'removal', report: 'demo--sveltos--' + i },
    }))
    const plans = { normal: { counts: { Update: 2 } }, removal: { counts: { Delete: 1, Conflict: 1 } } }
    const page = (items: SveltosResourceFacts['results']) => render('clusterprofiles', data, { state: 'Active', results: items })
    const html = page({ rows, plans })
    expect(html).toContain('2 clusters · 1 conflict · 1 delete')
    expect(html.indexOf('1 delete')).toBeLessThan(html.indexOf('38 clusters · 2 updates'))
    expect(page({ rows: rows.slice(0, 2), plans })).not.toContain('Groups share')
    expect(page({ rows: rows.slice(0, 1), plans })).toContain('2 updates')
    const denied = page({ rows: [{ ...rows[0], preview: { state: 'Unreadable' } }] })
    expect(denied).toContain('Can’t read ClusterReports')
    expect(denied).not.toContain('View dry run')
    expect(page({ rows: [rows[1]], plans: undefined })).not.toContain('2 updates')
    const former = page({ rows: [{ ...rows[39], outsideMatch: true }], plans })
    expect(former).toContain('View dry run')
    expect(former).toContain('1 delete')
    expect(denied).not.toContain('Before deleting')
    expect(page({ rows: [] })).toContain('can wait until it leaves dry run')
    expect(page({ rows: [], partialSummaries: true })).toContain('Former matches and removals may be missing')
  })

  it.each(['Unreadable', 'Unavailable'])('separates failures and previous modes when reports are %s', state => {
    const data = { metadata, kind: 'ClusterProfile', apiVersion: config + '/v1beta1', spec: { syncMode: 'DryRun' } }
    const rows = Array.from({ length: 40 }, (_, i) => ({
      target: { namespace: 'fleet', kind: 'SveltosCluster', name: 'edge-' + i },
      state: i === 11 ? 'Dry run failed' : 'Dry run', preview: { state, previousMode: i === 23 },
    }))
    const html = render('clusterprofiles', data, { state: 'Active', results: { rows } })
    const issue = state === 'Unreadable' ? 'Can’t read ClusterReports' : 'Report data unavailable'
    expect(html).toContain('edge-11 · Preview failed · ' + issue)
    expect(html).toContain('edge-23 · Previous mode still recorded · changes may go live · ' + issue)
    expect(html).toContain('38 clusters · ' + issue)
    expect(html).not.toContain('Groups share')
    expect(html).not.toContain('View dry run')
  })

  it('shows both the failed preview and stale removal evidence', () => {
    const data = { metadata, kind: 'ClusterProfile', apiVersion: config + '/v1beta1', spec: { syncMode: 'DryRun', stopMatchingBehavior: 'LeavePolicies' } }
    const rows = Array.from({ length: 3 }, (_, i) => ({
      target: { namespace: 'fleet', kind: 'SveltosCluster', name: 'edge-' + i },
      state: i ? 'Dry run' : 'Dry run failed', outsideMatch: true,
      preview: { state: 'Removal unconfirmed', plan: 'mixed', report: 'report-' + i },
    }))
    const plans = { mixed: { counts: { Delete: 1, Create: 1 } } }
    const html = render('clusterprofiles', data, { state: 'Active', results: { rows, plans } })
    expect(html).toContain('No longer matched · Keeps resources still in the profile · Preview failed · No clear removal preview · 1 delete · 1 create')
    expect(html).toContain('2 clusters · No longer matched')
    const conflict = render('clusterprofiles', data, { state: 'Active', results: {
      rows: rows.map(row => ({ ...row, state: 'Dry run', outsideMatch: false,
        preview: { state: 'Different settings', plan: 'conflict' } })),
      plans: { conflict: { counts: { Conflict: 1, Create: 2 } } },
    } })
    expect(conflict).toContain('ClusterSummary differs from this profile · 1 conflict · 2 creates')
  })

  it('shows missing former matches, Helm ambiguity and the cleanup rule on a short preview', () => {
    const data = { metadata, kind: 'ClusterProfile', apiVersion: config + '/v1beta1',
      spec: { syncMode: 'DryRun', stopMatchingBehavior: 'LeavePolicies' } }
    const rows = [{ target: { namespace: 'fleet', kind: 'SveltosCluster', name: 'removed' }, outsideMatch: true,
      state: 'Dry run', preview: { report: 'report', plan: 'combined', pullUpgrade: true },
      reason: 'LeavePolicies keeps resources still in the profile.' }]
    const plans = { combined: { counts: { Upgrade: 1, Create: 3 }, releases: { Upgrade: 1 } } }
    const html = render('clusterprofiles', data, { state: 'Active', results: { rows, plans, partialSummaries: true } })
    for (const text of ['Reported releases: 1 upgrade', 'Objects: 3 creates', 'first install', 'Former matches', 'LeavePolicies keeps']) expect(html).toContain(text)
    const push = render('clusterprofiles', data, { state: 'Active', results: { rows: [{ ...rows[0], preview: { plan: 'combined' } }], plans } })
    expect(push).not.toContain('In pull mode')
    const deleting = render('clusterprofiles', { ...data, metadata: { ...metadata, deletionTimestamp: '2026-01-22T00:00:00Z' } }, { state: 'Active' })
    expect(deleting).toContain('To finish deletion')
    expect(deleting).not.toContain('deploy pending')
  })

  it('keeps only plain Secret keys on changed lines', () => {
    expect(secretDiff(`--- deployed
+++ proposed
 data:
-  api.token: old
+  api.token: new
+  tls-key: |
+    nested: hidden
+    plaintext
+    kubectl.kubernetes.io/last-applied-configuration: {"data":{"key":"value"}}
+  "quoted": value
+  key_with_digits2: value
   context: private`)).toEqual(['-  api.token: …', '+  api.token: …', '+  tls-key: …', '+  key_with_digits2: …'])
  })

  it('orders results, renders messages and hides Secret values in both layouts', () => {
    const resource = { kind: 'Secret', group: '', namespace: 'apps', name: 'db' }
    const data = { ...report, status: {
      releaseReports: [{ action: 'Upgrade', chartName: 'shop', releaseNamespace: 'web', chartVersion: '2' }],
      resourceReports: [
        { action: 'No Action', resource, message: 'fixed boilerplate' },
        { action: 'Update', resource, message: '-  password: private' },
        { action: 'Delete', resource: { kind: 'Service', name: 'gone' } },
        { action: 'Conflict', resource: { kind: 'Service', name: 'busy' }, message: 'held by team' },
        { action: 'Error', resource, message: 'invalid key' },
      ],
    } }
    expect(getCellFilterValue(data, 'sveltosResult', 'clusterreports')).toMatch(/^1 error · 1 conflict · 1 delete/)
    expect(getResourceStatus('clusterreports', data)).toMatchObject({ text: '1 error', level: 'unhealthy' })
    for (const expanded of [false, true]) {
      const html = render('clusterreports', data, undefined, expanded)
      for (const text of ['Helm release web/shop', '1 upgrade', 'Secret details hidden', 'held by team', 'password:', '1 unchanged', 'fleet/east']) expect(html).toContain(text)
      expect(html).not.toMatch(/private|invalid key|fixed boilerplate/)
      expect(html.indexOf('held by team')).toBeLessThan(html.indexOf('gone'))
    }
  })

  it('keeps the generic ClusterReport separate and leaves empty plans uncertain', () => {
    expect(hasCuratedColumns('clusterreports', config)).toBe(true)
    expect(render('clusterreports', report)).toContain('nothing to report')
    expect(getResourceStatus('clusterreports', report)?.text).toBe('Not reported')
    const other = { ...report, apiVersion: 'openreports.io/v1alpha1' }
    expect(hasCuratedColumns('clusterreports', 'openreports.io')).toBe(false)
    expect(getResourceStatus('clusterreports', other)).toBeNull()
    expect(render('clusterreports', other)).not.toContain('Dry run')
  })

  it('links only recorded dry-run matches and summaries', () => {
    const facts = { state: 'Active' }
    const profile = { ...report, kind: 'Profile', spec: { syncMode: 'DryRun' },
      status: { matchingClusters: [{ kind: 'Cluster', namespace: 'fleet', name: 'east' }] } }
    expect(render('profiles', profile, facts)).toContain('View dry run')
    expect(render('profiles', { ...profile, spec: {} }, facts)).not.toContain('View dry run')
    const summary = { ...report, kind: 'ClusterSummary',
      spec: { ...report.spec, clusterType: 'Capi', clusterProfileSpec: profile.spec } }
    expect(render('clustersummaries', summary, facts)).toContain('View dry run')
    expect(render('clustersummaries', { ...summary, metadata }, facts)).not.toContain('View dry run')
  })

  it('shows Helm ownership reasons without versions and handles partial status', () => {
    const status = { resourceReports: null, releaseReports: [
      { chartName: 'shop', releaseNamespace: 'web', action: 'Delete' },
      { chartName: 'db', action: 'No Action', message: 'Currently managed by another ClusterProfile' },
    ] }
    const html = render('clusterreports', { ...report, status })
    expect(html).toContain('Helm release web/shop')
    expect(html).not.toContain('undefined')
    expect(html).toContain('1 unchanged')
    expect(getCellFilterValue({ ...report, status: { resourceReports: [{ action: 'Preview' }] } }, 'sveltosResult', 'clusterreports')).toBe('1 preview')
  })

  it('uses the profile scope and target type in the report name', () => {
    expect(reportName({ kind: 'Profile', name: 'demo' }, 'Capi', 'east')).toBe('p--demo--capi--east')
    expect(reportName({ kind: 'ClusterProfile', name: 'demo' }, 'Sveltos', 'east')).toBe('demo--sveltos--east')
  })
})


describe('Sveltos installation records', () => {
  const apiVersion = config + '/v1beta1'
  const local = { kind: 'ConfigMap', name: 'settings', namespace: 'ops', deploymentType: 'Local' }
  const status = {
    clusterProfileResources: [{ clusterProfileName: 'base', Features: [{ resources: [local] }] }, { clusterProfileName: 'gone' }],
    profileResources: [{ profileName: 'base', Features: [
      { resources: [{ kind: 'Service', name: 'remote' }, { ...local, name: 'other', deploymentType: 'Remote' }, local] },
      { charts: [{ namespace: 'apps', releaseName: 'demo', chartVersion: '1.2', repoURL: 'https://secret@example.com' }] },
    ] }, { profileName: 'empty', Features: [] }],
  }
  const data = { metadata: { ...metadata, ownerReferences: [{ kind: 'Profile', apiVersion, name: 'base' }] }, kind: 'ClusterSummary', spec: {} }
  const detail = (state: string, spec = {}, record = status) => renderToStaticMarkup(<SveltosRenderer data={{ ...data, spec }}
    facts={{ state }} inventory={{ entries: installations(record).filter(e => e.kind === 'Profile') }} onNavigate={() => {}} />)

  it('shows applied times only for installed items that report one', () => {
    const lastAppliedTime = '2026-01-01T00:00:00Z'
    const Features = [
      { resources: [local, { ...local, name: 'timed', lastAppliedTime }] },
      { charts: [{ namespace: 'apps', releaseName: 'demo', chartVersion: '1', repoURL: '', lastAppliedTime }] },
    ]
    const html = detail('Delivered', {}, { ...status, profileResources: [{ profileName: 'base', Features }] })
    expect(html.match(/ Applied /g)).toHaveLength(2)
  })

  it('orders Helm first, and links only local objects', () => {
    expect(configurationName('Capi', 'east')).toBe('capi--east')
    expect(configurationName('Sveltos', 'spoke-a')).toBe('sveltos--spoke-a')
    const html = detail('Failed')
    expect(html).toContain('1 Helm release · 3 objects')
    expect(html).toContain('apps/demo · chart 1.2')
    expect(html.indexOf('apps/demo')).toBeLessThan(html.indexOf('Service remote'))
    expect(html).not.toContain('secret@example.com')
    expect(html).toContain('Management cluster')
    expect(html).toContain('Service remote · Target cluster')
    expect(html).toMatch(/<button[^>]*>ops\/settings<\/button>/)
    expect(html).not.toMatch(/<button[^>]*>(remote|ops\/other)<\/button>/)
    expect(html).toContain('may omit items still on the cluster')
    expect(detail('Dry run', { clusterProfileSpec: { syncMode: 'DryRun' } })).toContain('Sveltos recorded these items earlier')
  })

  it('warns after an empty failed attempt and omits an absent chart version', () => {
    for (const state of ['Failed', 'In conflict']) {
      const empty = { ...status, profileResources: [] }
      expect(detail(state, {}, empty)).toContain('Nothing recorded. The last attempt failed')
      const preview = detail(state, { clusterProfileSpec: { syncMode: 'DryRun' } }, empty)
      expect(preview).toContain('Nothing recorded yet.')
      expect(preview).not.toContain('still on the cluster')
    }
    const html = detail('Delivered', {}, { ...status, profileResources: [{ profileName: 'base', Features: [{ charts: [{ namespace: 'apps', releaseName: 'demo', chartVersion: '', repoURL: '' }] }] }] })
    expect(html).toContain('apps/demo</li>')
  })

  it('bounds the first page and skips empty owners', () => {
    const many = Array.from({ length: 500 }, (_, i) => ({ ...local, name: 'obj-' + i }))
    const html = detail('Delivered', {}, { ...status, profileResources: [{ profileName: 'base', Features: [{ resources: many }] }] })
    expect(html).toContain('1–25 of 500')
    expect(html.match(/<li[ >]/g)).toHaveLength(25)
    expect(html).toContain('obj-24<')
    expect(html).not.toContain('obj-25<')
    expect(html).not.toContain('obj-499')
    const page = render('clusterconfigurations', { kind: 'ClusterConfiguration', metadata, apiVersion, status })
    expect(getResourceStatus('clusterconfigurations', { kind: 'ClusterConfiguration', apiVersion, status })).toBeNull()
    expect(page).toMatch(/ClusterProfile base[^]*?1 object[^]*?Profile base[^]*?1 Helm release/)
    expect(page).not.toMatch(/gone|Profile empty/)
  })

  it('starts collapsed and leaves unrecorded rows alone', () => {
    const rows = ['ClusterProfile', 'Profile', 'Profile'].map((kind, i) => ({
      state: ['Failed', 'Dry run', 'Paused'][i], target: { kind, name: i === 2 ? 'other' : 'base', namespace: kind === 'Profile' ? 'fleet' : '' },
    }))
    const html = renderToStaticMarkup(<SveltosRenderer data={{ kind: 'SveltosCluster', metadata }}
      facts={{ state: 'Connected', results: { rows } }} inventory={{ entries: installations(status) }} />)
    expect(html).toContain('1 object recorded · list may be incomplete')
    expect(html).toContain('1 Helm release · 3 objects recorded · check the cluster')
    expect(html.match(/recorded · list may be incomplete/g)).toHaveLength(1)
    expect(html).not.toContain('ops/settings')
  })
})

it('shows remaining cleanup and the recorded delay without claiming a release is still installed', () => {
  const data = { kind: 'ClusterSummary', apiVersion: config + '/v1beta1', metadata: { ...metadata, deletionTimestamp: '2026-03-12T01:00:00Z' },
    spec: { clusterProfileSpec: { stopMatchingBehavior: 'WithdrawPolicies' } },
    status: { featureSummaries: [{ featureID: 'Helm', status: 'Removing', failureMessage: 'hook timed out' }, { featureID: 'Resources', status: 'Removed' }],
      helmReleaseSummaries: ['Managing', 'Conflict'].map((status, i) => ({ status, releaseNamespace: 'store', releaseName: i ? 'other' : 'api' })) } }
  const html = render('clustersummaries', data, { state: 'Cleaning up', features: { Resources: 'Removed', Helm: 'Removing' },
    dependencies: 'web still depends on this profile and has not been removed yet' })
  expect(html).toContain('Waiting for cleanup · Helm')
  expect(html).not.toContain('Waiting for cleanup · Resources')
  expect(html).toContain('store/api')
  expect(html).not.toContain('store/other')
  expect(html).toContain('hook timed out')
  for (const state of ['Blocked', 'Failed', 'Provisioned']) {
    const stale = { ...data, status: { ...data.status, helmReleaseSummaries: [{ status: 'Managing', releaseNamespace: 'store', releaseName: 'api', failureMessage: 'old upgrade error' }] } }
    const cleanup = render('clustersummaries', stale, { state: 'Cleaning up', features: { Helm: state } })
    expect(cleanup).toContain('store/api')
    expect(cleanup).not.toContain('old upgrade error')
    expect(cleanup).not.toContain('Reconciliation failed')
  }
  expect(html).toContain('web still depends')
  const removed = { ...data, status: { ...data.status, featureSummaries: [{ featureID: 'Helm', status: 'Removed' }] } }
  expect(render('clustersummaries', removed, { state: 'Cleaning up', features: { Helm: 'Removed' } })).not.toContain('store/api')
  const retained = { ...data, spec: { clusterProfileSpec: { stopMatchingBehavior: 'LeavePolicies' } } }
  expect(render('clustersummaries', retained, { state: 'Cleaning up', paused: true, features: { Helm: 'Removing' } })).toContain('keep resources that are still in the profile')
  expect(render('clustersummaries', { ...data, metadata }, { state: 'Delivered' })).not.toContain('Waiting for cleanup')
})
