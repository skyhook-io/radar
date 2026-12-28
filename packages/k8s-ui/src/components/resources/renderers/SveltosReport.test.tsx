// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { SveltosRenderer } from './SveltosRenderers'
import { expect, it, vi } from 'vitest'

it('opens the exact report from both links and resets disclosures across reports', async () => {
  const config = 'config.projectsveltos.io'
  const metadata = { namespace: 'fleet', name: 'first', labels: { 'projectsveltos.io/cluster-type': 'Capi' } }
  const report = { kind: 'ClusterReport', metadata, spec: { clusterNamespace: 'fleet', clusterName: 'east' } }
  const navigate = vi.fn()
  const container = document.createElement('div')
  const root = createRoot(container)
  const show = async (data: any) => act(async () => {
    root.render(<SveltosRenderer data={data} facts={{ state: 'Active' }} onNavigate={navigate} />)
  })
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  try {
    const profile = { kind: 'ClusterProfile', metadata: { name: 'team-quotas' }, spec: { syncMode: 'DryRun' },
      status: { matchingClusters: [{ kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }] } }
    const summary = { kind: 'ClusterSummary', metadata: { ownerReferences: [{ apiVersion: config + '/v1beta1', kind: profile.kind, name: profile.metadata.name }] },
      spec: { clusterName: 'spoke-a', clusterNamespace: 'fleet', clusterType: 'Sveltos', clusterProfileSpec: profile.spec } }
    for (const data of [profile, summary]) {
      await show(data)
      const link = [...container.querySelectorAll('button')].find(b => b.textContent === 'View dry run')
      expect(link).toBeDefined()
      link!.click()
      expect(navigate).toHaveBeenLastCalledWith({ kind: 'ClusterReport', group: config, namespace: 'fleet', name: 'team-quotas--sveltos--spoke-a' })
      navigate.mockClear()
    }
    await show({ ...report, status: { releaseReports: [{ action: 'No Action', chartName: 'shop', message: 'Managed by another ClusterProfile' }] } })
    const unchanged = [...container.querySelectorAll('button')].find(b => b.textContent === '1 unchanged')
    await act(async () => unchanged!.click())
    expect(container.textContent).toContain('Managed by another ClusterProfile')
    expect(container.textContent).toContain('1 unchanged')
    const release = { chartName: 'shop', chartVersion: '2', action: 'Update Values', message: ' ui:\n+  message: SENTINEL' }
    await show({ ...report, status: { releaseReports: [release] } })
    expect(container.textContent).toContain('Helm release shop 2')
    expect(container.textContent).not.toContain('SENTINEL')
    const values = [...container.querySelectorAll('button')].find(b => b.textContent?.includes('may contain Secret values'))
    expect(values?.getAttribute('aria-expanded')).toBe('false')
    await act(async () => values!.click())
    expect(container.textContent).toContain('SENTINEL')
    await show({ ...report, metadata: { ...metadata, labels: undefined, name: 'team-quotas--capi--east',
      ownerReferences: [{ apiVersion: config + '/v1beta1', kind: profile.kind, name: profile.metadata.name }] } })
    expect(container.textContent).toContain('fleet/east')
    expect([...container.querySelectorAll('button')].some(b => b.textContent === 'fleet/east')).toBe(false)
    const rows = Array.from({ length: 4 }, (_, i) => ({ action: 'Update', resource: { kind: 'Service', name: String(i) }, message: '+  port: 80' }))
    await show({ ...report, status: { resourceReports: rows } })
    expect(container.textContent).not.toContain('port: 80')
    const cluster = [...container.querySelectorAll('button')].find(b => b.textContent === 'fleet/east')
    cluster!.click()
    expect(navigate).toHaveBeenCalledWith({ kind: 'Cluster', group: 'cluster.x-k8s.io', namespace: 'fleet', name: 'east' })
    await show({ ...report, metadata: { ...metadata, name: 'second' }, status: { resourceReports: rows.slice(0, 1) } })
    expect(container.textContent).toContain('port: 80')
  } finally {
    await act(async () => root.unmount())
    Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: false })
  }
})
