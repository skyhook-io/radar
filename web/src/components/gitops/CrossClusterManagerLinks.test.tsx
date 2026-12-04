// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import type { CrossClusterManager, NavCustomization } from '../../index'
import { useResourceCrossClusterManagers } from '../../hooks/useCrossClusterManagers'
import { CrossClusterManagerLinks, HelmCrossClusterManagerLinks } from './CrossClusterManagerLinks'

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})
afterEach(() => {
  vi.unstubAllGlobals()
})

const evidence: CrossClusterManager = {
  managementCluster: { id: 'mgmt-id', name: 'mgmt' },
  profile: { kind: 'ClusterProfile', name: 'podinfo', namespace: '' },
  clusterSummary: { namespace: 'fleet', name: 'podinfo-spoke' },
  registeredAs: { namespace: 'fleet', name: 'spoke' },
  match: 'exact',
  evidence: 'provisioned',
  href: '/c/mgmt/gitops/detail/clusterprofiles/_/podinfo',
}

async function mount(nav: NavCustomization, render: React.ReactNode) {
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  const queryClient = new QueryClient()
  await act(async () => {
    root.render(<QueryClientProvider client={queryClient}><NavCustomizationProvider value={nav}>{render}</NavCustomizationProvider></QueryClientProvider>)
  })
  return { container, cleanup: async () => {
    await act(async () => root.unmount())
    container.remove()
    queryClient.clear()
  } }
}

describe('Sveltos cross-cluster attribution', () => {
  it('uses the Helm identity, stays empty while loading, and opens the management profile through the host', async () => {
    let resolve!: (value: CrossClusterManager[]) => void
    const lookup = vi.fn(() => new Promise<CrossClusterManager[]>(r => { resolve = r }))
    const navigate = vi.fn()
    const { container, cleanup } = await mount({ crossClusterManagers: lookup, onHostNavigate: navigate }, <HelmCrossClusterManagerLinks namespace="apps" name="podinfo" />)
    try {
      expect(lookup).toHaveBeenCalledWith({ kind: 'HelmRelease', group: 'helm.sh', namespace: 'apps', name: 'podinfo' })
      expect(container.textContent).toBe('')
      await act(async () => resolve([evidence]))
      await vi.waitFor(() => expect(container.textContent).toBe('Delivered by Sveltos ClusterProfile podinfo on mgmt'))
      const link = container.querySelector('a')!
      expect(link.getAttribute('href')).toBe(evidence.href)
      await act(async () => link.click())
      expect(navigate).toHaveBeenCalledWith(evidence.href)
    } finally {
      await cleanup()
    }
  })

  it('looks up chart objects by release namespace and raw manifests by object identity', async () => {
    function Resource() {
      const { helm, raw } = useResourceCrossClusterManagers({
        kind: 'Deployment', group: 'apps', namespace: 'workload', name: 'podinfo-web',
        annotations: {
          'meta.helm.sh/release-name': 'podinfo',
          'meta.helm.sh/release-namespace': 'apps',
          'projectsveltos.io/owner-kind': 'ClusterProfile',
          'projectsveltos.io/owner-name': 'baseline',
        },
      })
      return <>
        {helm && <CrossClusterManagerLinks managers={helm} />}
        {raw && <CrossClusterManagerLinks managers={raw} />}
      </>
    }
    const lookup = vi.fn(async () => [{ ...evidence, match: 'inferred' as const, evidence: 'conflict' as const, message: 'Another profile manages it.' }])
    const { container, cleanup } = await mount({ crossClusterManagers: lookup }, <Resource />)
    try {
      await vi.waitFor(() => expect(container.querySelectorAll('a')).toHaveLength(2))
      expect(lookup).toHaveBeenCalledWith({ kind: 'HelmRelease', group: 'helm.sh', namespace: 'apps', name: 'podinfo' })
      expect(lookup).toHaveBeenCalledWith({
        kind: 'Deployment', group: 'apps', namespace: 'workload', name: 'podinfo-web',
        annotations: { 'projectsveltos.io/owner-kind': 'ClusterProfile', 'projectsveltos.io/owner-name': 'baseline' },
      })
      expect(container.textContent).toContain('Claimed by Sveltos ClusterProfile podinfo on mgmt, in conflict (matched by cluster name)')
      expect(container.textContent).toContain('Another profile manages it.')
    } finally {
      await cleanup()
    }
  })

  it('labels an annotation match and links to the management profile', async () => {
    const manager: CrossClusterManager = { ...evidence, match: 'annotated', evidence: 'managing' }
    const { container, cleanup } = await mount({}, <CrossClusterManagerLinks managers={[manager]} />)
    try {
      const link = container.querySelector('a')
      expect(link?.getAttribute('href')).toBe(evidence.href)
      expect(link?.textContent).toBe("Managed by Sveltos ClusterProfile podinfo on mgmt (matched by the object's Sveltos annotation)")
    } finally {
      await cleanup()
    }
  })

  it('keeps a routine message in the tooltip and shows a failure inline', async () => {
    const routine: CrossClusterManager = { ...evidence, evidence: 'managing', message: 'ClusterSummary podinfo-sveltos-spoke-a managing it' }
    const failed: CrossClusterManager = { ...evidence, evidence: 'failed', message: 'chart version not found' }
    const { container, cleanup } = await mount({}, <CrossClusterManagerLinks managers={[routine, failed]} />)
    try {
      const links = container.querySelectorAll('a')
      expect(links[0].getAttribute('title')).toContain('ClusterSummary podinfo-sveltos-spoke-a managing it')
      expect(container.textContent).not.toContain('ClusterSummary podinfo-sveltos-spoke-a managing it')
      expect(container.textContent).toContain('chart version not found')
    } finally {
      await cleanup()
    }
  })

  it('renders nothing in standalone Radar or if the lookup fails and logs a shared failure once', async () => {
    const release = <HelmCrossClusterManagerLinks namespace="apps" name="podinfo" />
    const standalone = await mount({}, release)
    expect(standalone.container.textContent).toBe('')
    await standalone.cleanup()

    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const lookup = vi.fn(async () => { throw new Error('Unavailable') })
    const failing = await mount({ crossClusterManagers: lookup }, <>{release}{release}</>)
    try {
      await vi.waitFor(() => expect(warn).toHaveBeenCalledTimes(1))
      expect(lookup).toHaveBeenCalledTimes(1)
      expect(failing.container.textContent).toBe('')
    } finally {
      await failing.cleanup()
      warn.mockRestore()
    }
  })

  it.each([
    ['managing', 'Managed by Sveltos ClusterProfile podinfo on mgmt'],
    ['failed', 'Sveltos ClusterProfile podinfo on mgmt: delivery failed'],
    ['dryRun', 'Sveltos ClusterProfile podinfo on mgmt: dry run, no changes'],
    ['paused', 'Sveltos ClusterProfile podinfo on mgmt: paused'],
    ['removing', 'Sveltos ClusterProfile podinfo on mgmt: removing'],
  ] as const)('uses %s evidence in the link', async (state, label) => {
    const { container, cleanup } = await mount({}, <CrossClusterManagerLinks managers={[{ ...evidence, evidence: state }]} />)
    try {
      expect(container.textContent).toBe(label)
    } finally {
      await cleanup()
    }
  })
})
