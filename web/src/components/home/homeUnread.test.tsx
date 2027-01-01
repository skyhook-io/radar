// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { DashboardResponse } from '../../api/client'

const inventory = vi.hoisted(() => ({ value: undefined as unknown, error: undefined as unknown }))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useHelmInventory: () => ({ data: inventory.value, isError: !!inventory.error, error: inventory.error }),
}))

const { CertificatesCard, HelmCard } = await import('./homeStatusCards')
const { UnreadAreasLine, UnreadAreasProvider } = await import('./homeUnread')

let root: ReturnType<typeof createRoot>
let host: HTMLDivElement
beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} })
  host = document.createElement('div')
  root = createRoot(host)
})
afterEach(async () => {
  await act(async () => root.unmount())
  vi.unstubAllGlobals()
  inventory.value = undefined
  inventory.error = undefined
})

async function renderInLine(node: React.ReactNode) {
  await act(async () => root.render(<UnreadAreasProvider render={(areas) => <UnreadAreasLine areas={areas} />}>{node}</UnreadAreasProvider>))
  return host.textContent ?? ''
}

const dashboard = (certificateHealth: DashboardResponse['certificateHealth']) => ({ certificateHealth, resourceCounts: {} }) as unknown as DashboardResponse

describe('areas Radar could read nothing of', () => {
  it('names Helm in one line when neither its records nor labelled objects are readable', async () => {
    inventory.value = { releases: [], observed: [], storageDenied: { extent: 'all' }, objectCoverage: { status: 'complete' } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toBe('Not readable here: Helm.')
  })

  it('keeps a card with the reason when an older Radar refuses the release list', async () => {
    const { ApiError } = await import('../../api/client')
    inventory.error = new ApiError('insufficient permissions to list Helm releases', 403)
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    // An older Radar sends this for its own refusals too, so it isn't folded away.
    expect(text).not.toContain('Not readable here')
    expect(text).toContain('insufficient permissions to list Helm releases')
  })

  it('treats any other 403, such as a refused sign-in, as a failed read with its reason', async () => {
    const { ApiError } = await import('../../api/client')
    inventory.error = new ApiError('token rejected by the cluster', 403)
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).not.toContain('Not readable here')
    expect(text).toContain('token rejected by the cluster')
  })

  it('keeps a partly checked Helm card when the records it read held no release', async () => {
    inventory.value = { releases: [], observed: [], storageDenied: { count: 1, names: ['team-b'] }, objectCoverage: { status: 'complete' } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).not.toContain('Not readable here')
    expect(text).toContain('Partly checked')
    expect(host.querySelector('button')).not.toBeNull()
  })

  it('folds Helm into the line when every picked namespace’s records were refused, named', async () => {
    inventory.value = { releases: [], observed: [], storageDenied: { count: 1, names: ['team-b'] }, objectCoverage: { status: 'complete' } }
    const text = await renderInLine(<HelmCard namespaces={['team-b']} onNavigate={() => {}} />)
    expect(text).toBe('Not readable here: Helm.')
  })

  it('says Radar doesn’t collect Helm’s records when its Secret collection is off', async () => {
    inventory.value = { releases: [], observed: [], storageDenied: { extent: 'all' }, storageNotCollected: true, objectCoverage: { status: 'complete' } }
    await act(async () => root.render(<UnreadAreasProvider render={(areas) => <span>{areas.map((x) => x.why).join('|')}</span>}><HelmCard namespaces={[]} onNavigate={() => {}} /></UnreadAreasProvider>))
    expect(host.textContent).toContain('Radar doesn’t collect Secrets here')
  })

  it('keeps the Helm card while the label search over refused records is unfinished', async () => {
    inventory.value = { releases: [], observed: [], storageDenied: { extent: 'all' }, objectCoverage: { status: 'partial', gaps: [{ code: 'kind_sync_pending', action: 'retry' }] } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).not.toContain('Not readable here')
    expect(text).toContain('can’t be read here')
    expect(text).toContain('still searching')
  })

  it('says the label search couldn’t reach everything when its gap won’t close by waiting', async () => {
    inventory.value = { releases: [], observed: [], storageDenied: { extent: 'all' }, objectCoverage: { status: 'partial', gaps: [{ code: 'radar_credentials_rejected', action: 'radar_config' }] } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).not.toContain('still searching')
    expect(text).toContain('couldn’t search every object')
    expect(text).toContain('Radar may not list it')
  })

  it('names a lasting search gap even while another kind is still loading', async () => {
    inventory.value = { releases: [], observed: [], storageDenied: { extent: 'all' }, objectCoverage: { status: 'partial', gaps: [{ code: 'kind_sync_pending', action: 'retry' }, { code: 'radar_credentials_rejected', action: 'radar_config' }] } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toContain('still searching')
    expect(text).toContain('Radar may not list it')
  })

  it('names a failed object read instead of saying the search is running', async () => {
    inventory.value = { releases: [], observed: [], storageDenied: { extent: 'all' }, objectCoverage: { status: 'partial', gaps: [{ code: 'user_permission_check_failed', action: 'retry' }] } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).not.toContain('still searching')
    expect(text).toContain('your access couldn')
    expect(host.querySelector('button')).not.toBeNull()
  })

  it('folds Helm into the line when no records were read anywhere, even with the refused namespaces named', async () => {
    inventory.value = { releases: [], observed: [], storageDenied: { count: 1, names: ['team-a'] }, storageReadNowhere: true, objectCoverage: { status: 'complete' } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toBe('Not readable here: Helm.')
  })

  it('shows the server’s reason when the first read fails', async () => {
    inventory.error = new Error('impersonation denied for user dev')
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toContain('Couldn')
    expect(text).toContain('impersonation denied for user dev')
  })

  it('names Certificates in one line when no Secret or cert-manager Certificate is readable', async () => {
    const text = await renderInLine(<CertificatesCard data={dashboard({ total: 0, healthy: 0, warning: 0, critical: 0, expired: 0, partial: true, unread: true })} onNavigate={() => {}} />)
    expect(text).toBe('Not readable here: Certificates.')
  })

  it('keeps a card that has something to show, and no line', async () => {
    const text = await renderInLine(<CertificatesCard data={dashboard({ total: 2, healthy: 2, warning: 0, critical: 0, expired: 0, partial: true, certManager: 2 })} onNavigate={() => {}} />)
    expect(text).not.toContain('Not readable here')
    expect(text).toContain('2 cert-manager certificates')
    expect(text).toContain('other TLS Secrets weren’t read')
  })
})

describe('Helm releases found from labels', () => {
  const observed = (name: string, extra: object = {}) => ({ name, namespace: 'apps', chart: name, chartVersion: '1.0.0', resourceCount: 3, resourceHealth: 'healthy', ...extra })

  it('lists them, puts an unhealthy one first, and never gives an all-clear', async () => {
    inventory.value = { releases: [], observed: [observed('api'), observed('billing', { resourceHealth: 'degraded', healthIssue: 'CrashLoopBackOff' })], storageDenied: { extent: 'all' } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toContain('1 with unhealthy workloads')
    expect(text.indexOf('billing')).toBeLessThan(text.indexOf('api'))
    expect(text).toContain('CrashLoopBackOff')
    expect(text).toContain('release status not read')
    expect(text).not.toContain('All deployed')
    expect(text).not.toContain('Couldn')
    expect(text).not.toContain('Not readable here')
  })

  const ownNamespace = { storageDenied: { count: 1, names: ['radar'] }, storageProtectedNamespace: 'radar', objectCoverage: { status: 'complete', gaps: [] } }
  const web = { name: 'web', namespace: 'team-a', chart: 'web', chartVersion: '1', appVersion: '1', status: 'deployed', revision: 1, updated: '2026-12-01T00:00:00Z', resourceHealth: 'healthy' }

  it('doesn’t call the list partly checked when only Radar’s own namespace is unread', async () => {
    inventory.value = { releases: [web], observed: [observed('radar', { namespace: 'radar' })], ...ownNamespace }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toContain('2 releases')
    expect(text).not.toContain('Partly checked')
    expect(text).not.toContain('All deployed')
  })

  it('says so when a release beside it has records stored outside the picked namespaces', async () => {
    inventory.value = { releases: [web], observed: [observed('api', { storageNamespace: 'flux-system' })], ...ownNamespace }
    expect(await renderInLine(<HelmCard namespaces={['team-a', 'radar']} onNavigate={() => {}} />)).toContain('release status not read')
  })

  it('says some objects weren’t read when the search for that release is incomplete', async () => {
    const gap = { objectCoverage: { status: 'partial', gaps: [{ code: 'read_error', action: 'retry' }] } }
    for (const releases of [[web], []]) {
      inventory.value = { releases, observed: [observed('radar', { namespace: 'radar' })], ...ownNamespace, ...gap }
      expect(await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)).toContain('some objects weren’t read')
    }
  })

  it('says the label search isn’t finished while kinds are still loading', async () => {
    inventory.value = { releases: [], observed: [observed('radar', { namespace: 'radar' })], ...ownNamespace, objectCoverage: { status: 'partial', gaps: [{ code: 'kind_sync_pending', action: 'retry' }] } }
    expect(await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)).toContain('the label search isn’t finished')
  })

  it('doesn’t vouch for a release in Radar’s own namespace that it found no objects of', async () => {
    inventory.value = { releases: [web], observed: [], ...ownNamespace }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toContain('All releases read from Helm are deployed')
  })

  it('says when a list holding only Radar’s own release didn’t refresh', async () => {
    inventory.value = { releases: [], observed: [observed('radar', { namespace: 'radar' })], ...ownNamespace }
    inventory.error = new Error('timeout')
    expect(await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)).toContain('didn’t refresh')
  })

  it('names only the other namespace when both are unread', async () => {
    inventory.value = { releases: [web], observed: [], ...ownNamespace, storageDenied: { count: 2, names: ['radar', 'team-b'] } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toContain('some namespaces weren’t read')
  })

  it('still says another namespace is unread when only Radar’s own release was found', async () => {
    inventory.value = { releases: [], observed: [observed('radar', { namespace: 'radar' })], ...ownNamespace, storageDenied: { count: 2, names: ['radar', 'team-b'] } }
    expect(await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)).toContain('release status not read')
  })

  it('still counts an unhealthy release in Radar’s own namespace', async () => {
    inventory.value = { releases: [], observed: [observed('radar', { namespace: 'radar', resourceHealth: 'unhealthy', healthIssue: 'CrashLoopBackOff' })], ...ownNamespace }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toContain('1 with unhealthy workloads')
    expect(text).not.toContain('release status not read')
  })

  it('shows no Helm card when Radar’s own namespace is the only one unread and nothing was found', async () => {
    inventory.value = { releases: [], observed: [], ...ownNamespace }
    expect(await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)).toBe('')
  })

  it('doesn’t call Helm unreadable when only Radar’s own namespace is picked', async () => {
    inventory.value = { releases: [], observed: [], ...ownNamespace, storageReadNowhere: true }
    expect(await renderInLine(<HelmCard namespaces={['radar']} onNavigate={() => {}} />)).toBe('')
  })

  it('keeps the card when the search for that release is incomplete', async () => {
    inventory.value = { releases: [], observed: [], ...ownNamespace, objectCoverage: { status: 'partial', gaps: [{ code: 'read_error', action: 'retry' }] } }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).not.toContain('protects')
    expect(text).toContain('couldn’t search every object')
  })

  it('keeps an unhealthy labelled release beside releases Helm’s records list', async () => {
    inventory.value = {
      releases: [{ name: 'web', namespace: 'team-a', chart: 'web', chartVersion: '1', appVersion: '1', status: 'deployed', revision: 1, updated: '2026-12-01T00:00:00Z', resourceHealth: 'healthy' }],
      observed: [observed('billing', { namespace: 'team-b', resourceHealth: 'degraded', healthIssue: 'CrashLoopBackOff' })],
      storageDenied: { extent: 'some' },
      objectCoverage: { status: 'complete' },
    }
    const text = await renderInLine(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(text).toContain('1 unhealthy')
    expect(text.indexOf('billing')).toBeLessThan(text.indexOf('web'))
    expect(text).toContain('CrashLoopBackOff')
  })
})
