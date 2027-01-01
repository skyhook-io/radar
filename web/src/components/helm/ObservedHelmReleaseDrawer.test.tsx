// @vitest-environment jsdom
import { act, type ReactElement } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../api/client'
import type { ObservedHelmReleaseDetail, SelectedHelmRelease } from '../../types'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { ObservedHelmReleaseDrawer } from './ObservedHelmReleaseDrawer'
import { SECRETS_NOT_COLLECTED_BODY, SECRETS_NOT_COLLECTED_TITLE } from '@skyhook-io/k8s-ui/utils/secret-collection'

const detail = vi.hoisted(() => ({ current: {} as { data?: unknown; error?: unknown } }))
const access = vi.hoisted(() => ({ current: { namespaceProtected: false, workloadWritesPending: false }, asked: '' as string | undefined }))

vi.mock('../../contexts/CapabilitiesContext', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../contexts/CapabilitiesContext')>()),
  useNamespacedCapabilities: (namespace: string | undefined) => {
    access.asked = namespace
    return access.current
  },
}))

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useObservedHelmRelease: () => ({ ...detail.current, isLoading: false, refetch: vi.fn() }),
}))

const release = { namespace: 'team-a', name: 'web', observed: true } as SelectedHelmRelease
const seen = { name: 'web', namespace: 'team-a', chart: 'web', resources: [] } as unknown as ObservedHelmReleaseDetail

let root: Root | undefined

function mount(element: ReactElement, location = '/'): HTMLElement {
  const container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => root!.render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={[location]}>{element}</MemoryRouter>
    </QueryClientProvider>,
  ))
  return container
}

afterEach(() => {
  act(() => root?.unmount())
  root = undefined
  access.current = { namespaceProtected: false, workloadWritesPending: false }
  document.body.innerHTML = ''
})

describe('the note above an observed release', () => {
  it('says Secrets are not collected when Radar does not collect them, without blaming access', () => {
    detail.current = { data: seen }
    const text = mount(<ObservedHelmReleaseDrawer release={release} notCollected onClose={vi.fn()} />).textContent
    expect(text).toContain(SECRETS_NOT_COLLECTED_TITLE)
    expect(text).toContain(SECRETS_NOT_COLLECTED_BODY)
    expect(text).not.toContain('Radar can’t read Helm’s release Secrets here')
  })

  it('keeps the denied wording otherwise', () => {
    detail.current = { data: seen }
    const text = mount(<ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />).textContent
    expect(text).toContain('Radar can’t read Helm’s release Secrets here')
    expect(text).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
  })
})

describe('the note above a release in the namespace Radar protects', () => {
  it('says Radar protects its namespace for everyone, not that access is missing', () => {
    detail.current = { data: seen }
    access.current = { namespaceProtected: true, workloadWritesPending: false }
    const text = mount(<ObservedHelmReleaseDrawer release={{ ...release, storageNamespace: 'radar' }} onClose={vi.fn()} />).textContent
    expect(text).toContain('Radar protects its own namespace')
    expect(access.asked).toBe('radar')
    expect(text).toContain('for anyone, owners included')
    expect(text).toContain('use Helm outside Radar')
    expect(text).not.toContain('Radar can’t read')
  })

  it('gives no reason until Radar says which one it is, and keeps what else is missing', () => {
    detail.current = { data: { ...seen, objectCoverage: { status: 'partial', gaps: [{ code: 'read_error', action: 'retry' }] } } }
    access.current = { namespaceProtected: false, workloadWritesPending: true }
    const text = mount(<ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />).textContent
    expect(text).not.toContain('Radar can’t read')
    expect(text).not.toContain('protects')
    expect(text).toContain('a failed release can look fine')
    expect(text).toContain('Some objects weren’t read')
  })
})

describe('a refresh that fails while the drawer shows a release', () => {
  it('stops showing a release that is gone', () => {
    detail.current = { data: seen, error: new ApiError('not found', 404) }
    const text = mount(<ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />).textContent
    expect(text).toContain('No release found on the objects you can read')
    expect(text).not.toContain('Object health')
  })

  it('keeps what it has through a passing failure, and says it did', () => {
    detail.current = { data: seen, error: new ApiError('unavailable', 503) }
    const text = mount(<ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />).textContent
    expect(text).toContain('Object health')
    expect(text).toContain('couldn’t refresh this, so it shows the last read')
  })
})

it('links every matching profile when the viewer cannot read release storage', async () => {
  detail.current = { data: seen }
  const remoteManagers = async () => ['east', 'west'].map(clusterName => ({
    ref: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'baseline' },
    clusterName, href: `/${clusterName}/baseline`, releases: [seen],
  }))
  const view = mount(
    <NavCustomizationProvider value={{ remoteManagers }}>
      <ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />
    </NavCustomizationProvider>,
  )
  await vi.waitFor(() => expect(view.querySelector('a[href="/east/baseline"]')).toBeTruthy())
  expect(view.querySelector('a[href="/west/baseline"]')).toBeTruthy()
  expect(view.textContent).toContain('Delivery status unknown.')
  expect(view.textContent?.match(/A direct Helm change/g)).toHaveLength(1)
})

describe('tabs on an observed release', () => {
  const tabLabels = (container: HTMLElement) => [...container.querySelectorAll('button')].map((b) => b.textContent?.trim()).filter(Boolean)

  it('offers only what can hold data', () => {
    detail.current = { data: seen }
    const labels = tabLabels(mount(<ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />))
    expect(labels).toEqual(expect.arrayContaining(['Overview', 'Resources']))
    for (const gone of ['History', 'Manifest', 'Values', 'Hooks']) expect(labels).not.toContain(gone)
  })

  it('adds History where Flux recorded one', () => {
    detail.current = { data: { ...seen, fluxHistory: [{ revision: 1 }] } }
    expect(tabLabels(mount(<ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />))).toContain('History')
  })

  it('says what the read missed', () => {
    detail.current = { data: { ...seen, objectCoverage: { gaps: [{ code: 'kind_sync_pending' }] } } }
    expect(mount(<ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />).textContent).toContain('so this release may be missing more than usual')
  })
})

describe('versions on an observed release', () => {
  it('shows versions that disagree rather than calling them unknown', () => {
    detail.current = { data: { ...seen, chartVersions: ['1.0.0', '2.0.0'], appVersions: ['1.0', '2.0'] } }
    const text = mount(<ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />).textContent
    expect(text).toContain('Mixed: 1.0.0, 2.0.0')
    expect(text).toContain('Mixed: 1.0, 2.0')
  })
})

describe('the link to the owning Flux HelmRelease', () => {
  it('keeps the namespace pick', () => {
    detail.current = { data: { ...seen, managedByFluxHelmRelease: 'flux-system/web' } }
    let url = ''
    function Location() {
      const { pathname, search } = useLocation()
      url = pathname + search
      return null
    }
    const container = mount(<>
      <ObservedHelmReleaseDrawer release={release} onClose={vi.fn()} />
      <Location />
    </>, '/helm?namespaces=team-a')
    const link = [...container.querySelectorAll('button')].find((b) => b.textContent?.includes('Managed by Flux'))
    act(() => link!.click())
    expect(url).toBe('/gitops/detail/helmreleases/flux-system/web?namespaces=team-a')
  })
})
