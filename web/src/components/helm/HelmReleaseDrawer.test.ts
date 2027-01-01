// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, createElement } from 'react'
import { createRoot } from 'react-dom/client'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { controllerManagedText, otherController, releaseControllerOf } from './releaseController'
import { HelmReleaseDrawer, DEFAULT_SHOW_EFFECTIVE_VALUES, effectiveHelmStorageNamespace, getUpgradeSourceIssueLabel, getUpgradeSourceIssueTooltip, isUpgradeSourceIssueActionable, upgradePickerVersions } from './HelmReleaseDrawer'

describe('Helm values view', () => {
  it('opens on user overrides', () => {
    expect(DEFAULT_SHOW_EFFECTIVE_VALUES).toBe(false)
  })
})

describe('isUpgradeSourceIssueActionable', () => {
  it('allows explicit association for ambiguous and unavailable sources', () => {
    expect(isUpgradeSourceIssueActionable('ambiguous_repository')).toBe(true)
    expect(isUpgradeSourceIssueActionable('ambiguous_source')).toBe(true)
    expect(isUpgradeSourceIssueActionable('source_unavailable')).toBe(true)
  })

  it('lets OCI registration help untracked and repo-index states', () => {
    expect(isUpgradeSourceIssueActionable('untracked')).toBe(true)
    expect(isUpgradeSourceIssueActionable('repo_index_error')).toBe(true)
  })

  it('does not treat a missing reason code as actionable', () => {
    expect(isUpgradeSourceIssueActionable(undefined)).toBe(false)
  })
})

describe('effectiveHelmStorageNamespace', () => {
  it('falls back to the release namespace when storageNamespace is empty', () => {
    expect(effectiveHelmStorageNamespace({ namespace: 'production', name: 'release', storageNamespace: '' })).toBe('production')
  })

  it('uses an explicit storage namespace', () => {
    expect(effectiveHelmStorageNamespace({ namespace: 'production', name: 'release', storageNamespace: 'helm-storage' })).toBe('helm-storage')
  })
})

describe('upgradePickerVersions', () => {
  it('lists the repository versions when the installed one is still published', () => {
    expect(upgradePickerVersions(['1.5.0', '1.4.0'], '1.4.0')).toEqual([
      { version: '1.5.0', selectable: true },
      { version: '1.4.0', selectable: true },
    ])
  })

  it('shows a dropped installed version in order but not selectable', () => {
    expect(upgradePickerVersions(['1.6.0', '1.5.0', '1.3.0'], '1.4.0')).toEqual([
      { version: '1.6.0', selectable: true },
      { version: '1.5.0', selectable: true },
      { version: '1.4.0', selectable: false },
      { version: '1.3.0', selectable: true },
    ])
  })

  it('offers a picker even when only one newer version is left', () => {
    expect(upgradePickerVersions(['1.5.0'], '1.4.0')).toEqual([
      { version: '1.5.0', selectable: true },
      { version: '1.4.0', selectable: false },
    ])
  })

  it('puts a dropped version older than every listed one at the end', () => {
    expect(upgradePickerVersions(['2.1.0', '2.0.0'], '1.0.0')?.at(-1)).toEqual({ version: '1.0.0', selectable: false })
  })

  it('has nothing to pick with a single published version that is the installed one', () => {
    expect(upgradePickerVersions(['1.5.0'], '1.5.0')).toBeNull()
    expect(upgradePickerVersions(undefined, '1.5.0')).toBeNull()
  })
})

describe('release controller', () => {
  const k3s = (exists?: boolean) => ({ tool: 'k3s', kind: 'HelmChart', group: 'helm.cattle.io', namespace: 'kube-system', name: 'traefik', valuesRef: { kind: 'HelmChartConfig', group: 'helm.cattle.io', namespace: 'kube-system', name: 'traefik', exists } })

  it('reads the generic field, and the Flux field from an older Radar', () => {
    expect(releaseControllerOf({ controller: k3s(true) })).toEqual(k3s(true))
    expect(releaseControllerOf({ managedByFluxHelmRelease: 'flux-system/app' })).toEqual({ tool: 'flux', kind: 'HelmRelease', group: 'helm.toolkit.fluxcd.io', namespace: 'flux-system', name: 'app' })
    expect(releaseControllerOf({})).toBeUndefined()
  })

  it('words any controller, naming where values change', () => {
    expect(controllerManagedText(k3s(true))).toBe('Managed by k3s. HelmChart kube-system/traefik installs this release from its own definition, so an upgrade or rollback here is overwritten the next time helm-controller runs the install Job (when the HelmChart or its HelmChartConfig changes). Change values in HelmChartConfig kube-system/traefik.')
    expect(controllerManagedText(k3s(false))).toBe('Managed by k3s. HelmChart kube-system/traefik installs this release from its own definition, so an upgrade or rollback here is overwritten the next time helm-controller runs the install Job (when the HelmChart or its HelmChartConfig changes). Create a HelmChartConfig kube-system/traefik to change its values.')
    expect(controllerManagedText(k3s(undefined))).toContain('(create it if it does not exist)')
    const fleet = { tool: 'fleet', kind: 'Bundle', group: 'fleet.cattle.io', namespace: 'fleet-local', name: 'app' }
    expect(controllerManagedText(fleet)).toBe('Managed by fleet. Bundle fleet-local/app installs this release from its own definition, so an upgrade or rollback here can be overwritten by that Bundle. Change it through that Bundle.')
  })
})

describe('controllers other than Flux', () => {
  it('are the ones that hide upgrade hints and get the generic note; Flux keeps its own routing', () => {
    expect(otherController({ controller: { tool: 'k3s', kind: 'HelmChart', group: 'helm.cattle.io', namespace: 'kube-system', name: 'traefik' } })?.tool).toBe('k3s')
    expect(otherController({ managedByFluxHelmRelease: 'flux-system/x' })).toBeUndefined()
    expect(otherController({})).toBeUndefined()
  })
})

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const drawer = vi.hoisted(() => ({
  allowed: true,
  target: 7 as number | undefined,
  stuck: false,
  error: null as Error | null,
  loaded: true,
  rollback: vi.fn(),
  sourceSupport: 'supported',
  upgrade: { updateAvailable: true, latestVersion: '3.4.5' } as Record<string, unknown>,
}))

vi.mock('./TrackChartSourceDialog', () => ({ TrackChartSourceDialog: ({ open }: { open: boolean }) => (open ? 'chart source dialog' : null) }))

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useCanHelmAct: () => ({ allowed: drawer.allowed }),
  useHelmRelease: () => ({
    error: drawer.error,
    data: !drawer.loaded ? undefined : {
      name: 'web', namespace: 'apps', revision: 9, status: drawer.stuck ? 'pending-upgrade' : 'failed', history: [], resources: [],
      lastOperation: drawer.stuck
        ? { kind: 'pending', status: 'stuck_pending', pendingStatus: 'pending-upgrade', revision: 9, message: 'Pending' }
        : { kind: 'upgrade_failed', status: 'failed', revision: 9, message: 'Upgrade failed' },
      operationInsight: { state: 'active', suggestedCompare: { revision1: 7, revision2: 9 } },
      suggestedRollbackRevision: drawer.target,
    },
    refetch: vi.fn(),
  }),
  useRadarFeature: () => ({ support: drawer.sourceSupport }),
  useHelmManifest: () => ({}),
  useHelmValues: () => ({}),
  useHelmUpgradeInfo: () => ({ data: drawer.upgrade }),
  useHelmReleaseVersions: () => ({}),
  useHelmSourceVersions: () => ({}),
  useHelmUninstall: () => ({}),
  useHelmPreviewValues: () => ({}),
  rollbackWithProgress: drawer.rollback,
}))

describe('Sveltos delivery', () => {
  it.each([
    ['Continuous', 'Failed', true],
    ['Continuous', 'Cleaning up', true],
    ['OneTime', 'Delivered', false],
    ['DryRun', 'Dry run', false],
  ] as const)('shows the release holder and routes upgrades for %s / %s', async (syncMode, state, active) => {
    const root = createRoot(document.body.appendChild(document.createElement('div')))
    let resolve!: () => void
    const promise = new Promise<void>(done => { resolve = done })
    const remoteManagers = async () => {
      await promise
      return [{
        ref: { group: 'config.projectsveltos.io', kind: 'Profile', namespace: 'team', name: 'catalog' },
        clusterName: 'central', href: '/central/catalog', syncMode, state, reason: active ? 'Chart download failed' : 'Checked yesterday.',
        releases: [{ namespace: 'apps', name: 'web' }],
      }]
    }
    drawer.allowed = true
    try {
      await act(async () => root.render(createElement(QueryClientProvider, { client: new QueryClient() },
        createElement(NavCustomizationProvider, {
          value: { remoteManagers },
          children: createElement(MemoryRouter, {}, createElement(HelmReleaseDrawer, {
            release: { name: 'web', namespace: 'apps' }, onClose: vi.fn(),
          })),
        }),
      )))
      expect(document.body.textContent).toContain('3.4.5')
      await act(async () => resolve())
      await vi.waitFor(() => expect(document.querySelector('a[href="/central/catalog"]')?.textContent).toContain('Profile team/catalog on central'))
      expect(document.body.textContent).toContain(active ? 'Chart download failed.' : syncMode === 'OneTime' ? 'delivers here only once' : 'from an earlier delivery')
      expect(document.body.textContent?.includes('A direct Helm change can be overwritten.')).toBe(active)
      expect(document.body.textContent).toContain('3.4.5')
      expect(Array.from(document.querySelectorAll('button')).some(button => button.textContent?.includes('3.4.5'))).toBe(!active)
    } finally {
      act(() => root.unmount())
    }
  })
})

describe('chart source badge', () => {
  const show = (allowed: boolean, check: (badge: HTMLElement) => void) => {
    const root = createRoot(document.body.appendChild(document.createElement('div')))
    const upgrade = drawer.upgrade
    drawer.allowed = allowed
    drawer.upgrade = { updateAvailable: false, error: 'chart source is not tracked', sourceIssue: 'untracked' }
    try {
      act(() => root.render(createElement(QueryClientProvider, { client: new QueryClient() },
        createElement(MemoryRouter, {}, createElement(HelmReleaseDrawer, { release: { name: 'web', namespace: 'apps' }, onClose: vi.fn() })),
      )))
      check([...document.querySelectorAll<HTMLElement>('.badge')].find((el) => el.textContent?.includes('chart source'))!)
    } finally {
      act(() => root.unmount())
      drawer.allowed = true
      drawer.upgrade = upgrade
    }
  }

  it('says what to do and opens the source picker for someone who can choose', () => {
    show(true, (badge) => {
      expect(badge.textContent).toBe('choose chart source')
      expect(document.body.textContent).not.toContain('chart source dialog')
      act(() => badge.click())
      expect(document.body.textContent).toContain('chart source dialog')
    })
  })

  it('waits for the release, which says whether something else manages its source', () => {
    drawer.loaded = false
    try {
      show(true, (badge) => {
        expect(badge).toBeUndefined()
        expect(document.querySelector('[aria-label="Choose chart source"]')).toBeNull()
      })
    } finally {
      drawer.loaded = true
    }
  })

  it('offers no picker on a Radar that can’t set a source', () => {
    drawer.sourceSupport = 'unsupported'
    try {
      show(true, (badge) => {
        expect(badge.tagName).toBe('SPAN')
        expect(badge.textContent).toBe('chart source unknown')
      })
    } finally {
      drawer.sourceSupport = 'supported'
    }
  })

  it('states the fact as plain text for someone who can’t', () => {
    show(false, (badge) => {
      expect(badge.tagName).toBe('SPAN')
      expect(badge.textContent).toBe('chart source unknown')
    })
  })

  it('tells a reader what failed, then why they can’t change it', () => {
    expect(getUpgradeSourceIssueTooltip('repo_index_error', false, 'Needs the member role.')).toBe('A configured Helm repo index failed, so Radar can’t look for updates. Needs the member role.')
    expect(getUpgradeSourceIssueTooltip('source_unavailable', false, undefined)).toContain('not configured or cannot verify')
  })

  it('never tells a reader to choose or confirm', () => {
    for (const issue of ['untracked', 'ambiguous_repository', 'ambiguous_source', 'source_change_required', 'source_confirmation_required', 'source_unavailable', 'repo_index_error'] as const) {
      expect(getUpgradeSourceIssueLabel(issue, false)).not.toMatch(/^(choose|confirm) /)
    }
  })
})

describe('upgrade failure banner', () => {
  it('only opens the existing confirmation for a writer with an explicit rollback target', async () => {
    const root = createRoot(document.body.appendChild(document.createElement('div')))
    const client = new QueryClient()
    const render = () => act(() => root.render(createElement(QueryClientProvider, { client },
      createElement(MemoryRouter, {}, createElement(HelmReleaseDrawer, {
        release: { name: 'web', namespace: 'apps', storageNamespace: 'storage' }, onClose: vi.fn(),
      })),
    )))
    const button = (text: string) => Array.from(document.querySelectorAll('button')).find(b => b.textContent === text)
    const label = 'Roll back to revision 7'
    try {
      drawer.allowed = false
      render()
      expect(button('Compare rev 7 to 9')).toBeDefined()
      expect(button(label)).toBeUndefined()
      drawer.allowed = true
      drawer.target = undefined
      render()
      expect(button(label)).toBeUndefined()
      drawer.target = 7
      drawer.error = new Error('Refresh failed')
      render()
      expect(button(label)).toBeUndefined()
      drawer.error = null
      render()
      expect(document.body.textContent).not.toContain('Check that the upgrade has stopped before rolling back.')
      expect(button(label)).toBeDefined()
      act(() => button(label)!.click())
      expect(document.body.textContent).toContain('Rollback "web" to revision 7?')
      expect(drawer.rollback).not.toHaveBeenCalled()
      act(() => button('Cancel')!.click())
      expect(drawer.rollback).not.toHaveBeenCalled()
      drawer.stuck = true
      render()
      expect(document.body.textContent).toContain('Check that the upgrade has stopped before rolling back.')
      act(() => button(label)!.click())
      drawer.rollback.mockRejectedValueOnce(new Error('Release changed'))
      await act(async () => button('Rollback')!.click())
      expect(drawer.rollback).toHaveBeenCalledWith(expect.anything(), 'storage', 'web', 7, expect.any(Function))
      expect(document.body.textContent).toContain('Release changed')
    } finally {
      act(() => root.unmount())
      document.body.replaceChildren()
    }
  })
})
