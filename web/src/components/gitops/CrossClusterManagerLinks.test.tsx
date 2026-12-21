// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import type { CrossClusterManager, NavCustomization } from '../../index'
import { HelmReleaseDrawer } from '../helm/HelmReleaseDrawer'
import { getApiBase } from '../../api/config'
import { crossClusterHelmRef, useResourceCrossClusterManagers } from '../../hooks/useCrossClusterManagers'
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
      await vi.waitFor(() => expect(container.textContent).toBe('Sveltos on mgmt: delivered by podinfo'))
      const link = container.querySelector('a')!
      expect(link.getAttribute('href')).toBe(evidence.href)
      await act(async () => link.click())
      expect(navigate).toHaveBeenCalledWith(evidence.href)
    } finally {
      await cleanup()
    }
  })

  it('hides the untracked upgrade source only when the Helm drawer shows a Sveltos owner', () => {
    const release = { namespace: 'apps', name: 'podinfo' }
    const queryClient = new QueryClient()
    queryClient.setQueryData(['helm-upgrade-info', release.namespace, release.name], {
      updateAvailable: false, sourceIssue: 'untracked', error: 'No recorded source',
    })
    const render = (managers: CrossClusterManager[]) => {
      queryClient.setQueryData(['cross-cluster-managers', getApiBase(), crossClusterHelmRef(release.namespace, release.name)], managers)
      return renderToStaticMarkup(
        <MemoryRouter>
          <QueryClientProvider client={queryClient}>
            <NavCustomizationProvider value={{ crossClusterManagers: async () => managers }}>
              <HelmReleaseDrawer release={release} onClose={vi.fn()} />
            </NavCustomizationProvider>
          </QueryClientProvider>
        </MemoryRouter>,
      )
    }

    expect(render([{ ...evidence, evidence: 'dry_run' }])).toContain('upgrade source not tracked')
    const owned = render([evidence])
    expect(owned).toContain('delivered by')
    expect(owned).not.toContain('upgrade source not tracked')
    queryClient.clear()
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
      expect(container.textContent).toContain('Sveltos on mgmt: claimed by podinfo, in conflict')
      expect(container.textContent).not.toContain('likely match: same certificate')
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
      expect(link?.textContent).toBe('podinfo')
      expect(container.textContent).toBe("Sveltos on mgmt: managed by podinfo (matched by the object's Sveltos annotation)")
    } finally {
      await cleanup()
    }
  })

  it('omits routine management messages from the inline link', async () => {
    const routine: CrossClusterManager = { ...evidence, evidence: 'managing', message: 'ClusterSummary podinfo-sveltos-spoke-a managing it' }
    const { container, cleanup } = await mount({}, <CrossClusterManagerLinks managers={[routine]} />)
    try {
      expect(container.textContent).not.toContain('ClusterSummary podinfo-sveltos-spoke-a managing it')
    } finally {
      await cleanup()
    }
  })

  it('states one management cluster once and drops a conflict message that names the owner already shown', async () => {
    const owner: CrossClusterManager = { ...evidence, clusterSummary: { namespace: 'fleet', name: 'podinfo-sveltos-spoke-a' } }
    const rival: CrossClusterManager = {
      ...evidence, profile: { kind: 'ClusterProfile', name: 'podinfo-rival', namespace: '' },
      clusterSummary: { namespace: 'fleet', name: 'podinfo-rival-sveltos-spoke-a' },
      evidence: 'conflict', message: 'ClusterSummary podinfo-sveltos-spoke-a managing it',
      href: '/c/mgmt/gitops/detail/clusterprofiles/_/podinfo-rival',
    }
    const team: CrossClusterManager = {
      ...evidence, managementCluster: { id: 'other-id', name: 'other' },
      profile: { kind: 'Profile', name: 'web', namespace: 'team-a' }, evidence: 'failed', message: 'chart not found',
    }
    const { container, cleanup } = await mount({}, <CrossClusterManagerLinks managers={[rival, owner, team]} />)
    try {
      expect(container.textContent).toBe('Sveltos on mgmt: delivered by podinfo · podinfo-rival also claims it (conflict)Sveltos on other: team-a/web failed to deliver itchart not found')
      expect([...container.querySelectorAll('a')].map(link => link.getAttribute('href'))).toEqual([owner.href, rival.href, team.href])
    } finally {
      await cleanup()
    }
  })

  it('keeps a conflict message when the owner it names is not shown', async () => {
    const rival: CrossClusterManager = { ...evidence, evidence: 'conflict', message: 'ClusterSummary other-spoke managing it' }
    const { container, cleanup } = await mount({}, <CrossClusterManagerLinks managers={[rival]} />)
    try {
      expect(container.textContent).toBe('Sveltos on mgmt: claimed by podinfo, in conflictClusterSummary other-spoke managing it')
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
    ['dry_run', 'Sveltos on mgmt: podinfo would deliver it (dry run)'],
    ['paused', 'Sveltos on mgmt: podinfo is paused'],
    ['removing', 'Sveltos on mgmt: podinfo is removing it'],
  ] as const)('uses %s evidence in the link', async (state, label) => {
    const { container, cleanup } = await mount({}, <CrossClusterManagerLinks managers={[{ ...evidence, evidence: state }]} />)
    try {
      expect(container.textContent).toBe(label)
    } finally {
      await cleanup()
    }
  })
})
