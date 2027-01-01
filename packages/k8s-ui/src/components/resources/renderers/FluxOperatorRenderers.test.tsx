import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { FluxInstanceRenderer, FluxReportRenderer, ResourceSetInputProviderRenderer, ResourceSetRenderer } from './FluxOperatorRenderers'

const text = (html: string) => html.replace(/<!-- -->/g, '')
const ready = { conditions: [{ type: 'Ready', status: 'True', reason: 'ReconciliationSucceeded', message: 'ok' }] }

describe('Flux Operator drawers', () => {
  it('FluxInstance: distribution, components, cluster, storage, history, inventory', () => {
    const html = text(renderToString(<FluxInstanceRenderer onNavigate={() => {}} data={{
      apiVersion: 'fluxcd.controlplane.io/v1', kind: 'FluxInstance', metadata: { name: 'flux', namespace: 'flux-system' },
      spec: { distribution: { version: '2.7.x', registry: 'ghcr.io/fluxcd' }, cluster: { type: 'kubernetes', multitenant: false, networkPolicy: true }, storage: { class: 'longhorn', size: '5Gi' } },
      status: { ...ready, lastAppliedRevision: 'v2.7.5@sha256:abc', components: [{ name: 'source-controller', tag: 'v1.7.4' }],
        history: [{ digest: 'sha256:04aade06d35135964597', lastReconciled: '2026-11-12T09:53:02Z', lastReconciledStatus: 'ReconciliationSucceeded', totalReconciliations: 83, metadata: { flux: 'v2.7.5' } }],
        inventory: { entries: [{ id: 'flux-system_source-controller_apps_Deployment', v: 'v1' }] } },
    }} />))
    for (const want of ['Distribution', '2.7.x', 'ghcr.io/fluxcd', 'v2.7.5@sha256:abc', 'source-controller', 'v1.7.4', 'kubernetes', 'longhorn', 'History', '83 runs', 'Inventory']) expect(html).toContain(want)
  })

  it('FluxReport: distribution, cluster, components and reconcilers', () => {
    const html = text(renderToString(<FluxReportRenderer data={{
      apiVersion: 'fluxcd.controlplane.io/v1', kind: 'FluxReport', metadata: { name: 'flux', namespace: 'flux-system' },
      spec: { distribution: { version: 'v2.7.5', status: 'Installed', managedBy: 'flux-operator' }, operator: { version: 'v0.62.1' },
        cluster: { serverVersion: 'v1.33.4+k3s1', platform: 'linux/amd64', nodes: 29 },
        components: [{ name: 'helm-controller', image: 'ghcr.io/fluxcd/helm-controller:v1.4.5@sha256:abc', ready: true, status: 'Current' }],
        reconcilers: [{ kind: 'HelmRelease', stats: { running: 143, failing: 1, suspended: 0, totalSize: '' } }, { kind: 'Bucket', stats: { running: 0, failing: 0, suspended: 0 } }] },
      status: ready,
    }} />))
    for (const want of ['v2.7.5', 'flux-operator', 'v0.62.1', 'v1.33.4+k3s1', 'helm-controller', 'v1.4.5', 'HelmRelease', '143', 'Reconcilers', '>Total<']) expect(html).toContain(want)
    expect(html).not.toContain('>Running<')
    expect(html).toContain('Counts as Flux Operator reports them.')
  })

  it('ResourceSet: inputs, providers, dependencies, inventory', () => {
    const html = text(renderToString(<ResourceSetRenderer onNavigate={() => {}} data={{
      apiVersion: 'fluxcd.controlplane.io/v1', kind: 'ResourceSet', metadata: { name: 'apps', namespace: 'flux-system' },
      spec: { inputs: [{ tenant: 'a' }, { tenant: 'b' }], inputsFrom: [{ kind: 'ResourceSetInputProvider', name: 'prs' }], dependsOn: [{ kind: 'Kustomization', name: 'infra' }] },
      status: { ...ready, inventory: { entries: [{ id: 'team_app_apps_Deployment', v: 'v1' }] } },
    }} />))
    for (const want of ['Inputs', '2 inline', 'prs', 'infra', 'Inventory (1)']) expect(html).toContain(want)
    expect(html).not.toContain('resources) (')
  })

  it('FluxInstance history says 1 run, not 1 runs', () => {
    const html = text(renderToString(<FluxInstanceRenderer onNavigate={() => {}} data={{
      apiVersion: 'fluxcd.controlplane.io/v1', kind: 'FluxInstance', metadata: { name: 'flux', namespace: 'flux-system' },
      spec: { distribution: { version: '2.7.x' } },
      status: { ...ready, history: [{ digest: 'sha256:1', lastReconciledStatus: 'ReconciliationSucceeded', totalReconciliations: 1, metadata: { flux: 'v2.7.5' } }] },
    }} />))
    expect(html).toContain('1 run<')
    expect(html).not.toContain('1 runs')
  })

  it('ResourceSetInputProvider: type and a URL without credentials', () => {
    const html = text(renderToString(<ResourceSetInputProviderRenderer data={{
      apiVersion: 'fluxcd.controlplane.io/v1', kind: 'ResourceSetInputProvider', metadata: { name: 'prs', namespace: 'flux-system' },
      spec: { type: 'GitHubPullRequest', url: 'https://user:token@github.com/org/repo' }, status: ready,
    }} />))
    expect(html).toContain('GitHubPullRequest')
    expect(html).toContain('https://github.com/org/repo')
    expect(html).not.toContain('token')
  })
  it('FluxReport: shows Suspended when reconciliation is disabled', () => {
    const html = text(renderToString(<FluxReportRenderer data={{
      apiVersion: 'fluxcd.controlplane.io/v1', kind: 'FluxReport', metadata: { name: 'flux', namespace: 'flux-system', annotations: { 'fluxcd.controlplane.io/reconcile': 'disabled' } },
      spec: { distribution: { version: 'v2.7.5' } }, status: ready,
    }} />))
    expect(html).toContain('Status')
    expect(html).toContain('Suspended')
  })

  describe('ResourceSetInputProvider: export and schedule', () => {
    const render = (spec: any, status: any, annotations?: any) => text(renderToString(<ResourceSetInputProviderRenderer data={{
      apiVersion: 'fluxcd.controlplane.io/v1', kind: 'ResourceSetInputProvider', metadata: { name: 'prs', namespace: 'flux-system', generation: 2, annotations },
      spec: { type: 'GitHubPullRequest', ...spec }, status: { ...ready, ...status },
    }} />))
    const sets = (n: number) => Array.from({ length: n }, (_, i) => ({ id: String(i), branch: 'secret-branch' }))
    const exported = (n: number) => ({ lastExportedRevision: 'sha256:abc', exportedInputs: sets(n) })

    it('counts the input sets and names their fields, not their values', () => {
      const html = render({}, { lastExportedRevision: 'sha256:abc', exportedInputs: [{ id: '1', sha: 'secret-sha' }, { id: '2', author: 'x' }] })
      expect(html).toContain('2 input sets')
      expect(html).toContain('author, id, sha')
      expect(html).toContain('sha256:abc')
      expect(html).not.toContain('secret-sha')
    })

    it('tells nothing exported yet from an export that matched nothing', () => {
      expect(render({}, {})).toContain('Not exported yet')
      expect(render({}, {})).not.toContain('0 input sets')
      expect(render({}, { lastExportedRevision: 'sha256:abc' })).toContain('0 input sets')
    })

    it('says when the export stopped at the limit', () => {
      const note = 'as many input sets as the limit allows'
      expect(render({}, exported(99))).not.toContain(note)
      expect(render({}, exported(100))).toContain(note)
      expect(render({ filter: { limit: 0 } }, exported(99))).not.toContain(note)
      expect(render({ filter: { limit: 3 } }, exported(2))).not.toContain(note)
      expect(render({ filter: { limit: 3 } }, exported(3))).toContain(note)
      expect(render({ filter: { limit: 200 } }, exported(100))).not.toContain(note)
      // More sets than the limit: the export ran under a higher one, so it didn't stop here.
      expect(render({ filter: { limit: 5 } }, exported(10))).not.toContain(note)
    })

    it('has no limit for a Static provider, which always exports one set', () => {
      const html = render({ type: 'Static', filter: { limit: 1 } }, exported(1))
      expect(html).toContain('1 input set<')
      expect(html).not.toContain('Limit')
      expect(html).not.toContain('as many input sets as the limit')
    })

    const schedule = [{ cron: '0 8 * * 1-5', timeZone: 'Europe/London', window: '8h' }, { cron: '@daily', window: '0s' }]
    const when = '2999-01-02T08:00:00Z'

    it('lists every schedule and the next run', () => {
      const html = render({ schedule }, { nextSchedule: { ...schedule[0], when } })
      for (const want of ['0 8 * * 1-5', 'Europe/London', '8h window', '@daily', 'UTC', 'Next scheduled run', new Date(when).toLocaleString()]) expect(html).toContain(want)
      expect(html).not.toContain('0s window')
    })

    it('says a run was due when its time has passed', () => {
      const html = render({ schedule }, { nextSchedule: { ...schedule[0], when: '2026-01-02T08:00:00Z' } })
      expect(html).toContain('Scheduled run was due')
      expect(html).not.toContain('Next scheduled run')
    })

    it('hides a next run the operator will not make', () => {
      const nextSchedule = { ...schedule[0], when }
      expect(render({ schedule }, { nextSchedule }, { 'fluxcd.controlplane.io/reconcile': 'Disabled' })).not.toContain('Next scheduled run')
      const stalled = (observedGeneration?: number) => render({ schedule }, { nextSchedule, conditions: [{ type: 'Stalled', status: 'True', reason: 'InvalidSchedule', observedGeneration }] })
      expect(stalled()).not.toContain('Next scheduled run')
      expect(stalled(2)).not.toContain('Next scheduled run')
      expect(stalled(1)).toContain('Next scheduled run')
      expect(render({}, {})).not.toContain('Schedule')
    })
  })

  describe('ResourceSet: steps and history', () => {
    const render = (spec: any, status: any) => text(renderToString(<ResourceSetRenderer onNavigate={() => {}} data={{
      apiVersion: 'fluxcd.controlplane.io/v1', kind: 'ResourceSet', metadata: { name: 'apps', namespace: 'flux-system' }, spec, status: { ...ready, ...status },
    }} />))

    it('lists steps in order with their own timeout', () => {
      const html = render({ steps: [{ name: 'crds', timeout: '2m' }, { name: 'apps' }] }, {})
      expect(html).toContain('Steps (2)')
      expect(html).toContain('>crds<')
      expect(html.indexOf('>crds<')).toBeLessThan(html.indexOf('>apps<'))
      expect(html).toContain('2m timeout')
      expect(render({}, {})).not.toContain('Steps')
    })

    it('shows what each run applied, how long it took and why one failed', () => {
      const html = render({}, { history: [
        { digest: 'sha256:04aade06d35135964597', lastReconciled: '2026-11-12T09:53:02Z', lastReconciledDuration: '1m12.904523s', lastReconciledStatus: 'ReconciliationFailed', totalReconciliations: 2, metadata: { inputs: '1', resources: '715' } },
        { digest: 'sha256:1111', lastReconciled: '2026-11-12T09:53:02Z', lastReconciledDuration: '412ms', lastReconciledStatus: 'BuildFailed', totalReconciliations: 1 },
      ] })
      for (const want of ['History', 'sha256:04aade06d351', 'ReconciliationFailed', 'took 1m 12s', '1 input,', '715 resources', '2 runs', 'BuildFailed', 'took &lt;1s', '1 run<']) expect(html).toContain(want)
      expect(html).not.toContain('undefined')
      expect(render({}, {})).not.toContain('History')
    })
  })
})
