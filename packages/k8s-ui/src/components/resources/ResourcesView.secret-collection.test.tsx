// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { VirtuosoMockContext } from 'react-virtuoso'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourcesView } from './ResourcesView'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource, Capabilities } from '../../types'
import {
  SECRETS_LIVE_READ_NOTE,
  SECRETS_MANUAL_NO_ACCESS_TITLE,
  SECRETS_NOT_COLLECTED_BODY,
  SECRETS_NOT_COLLECTED_TITLE,
} from '../../utils/secret-collection'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
Element.prototype.scrollIntoView = vi.fn()

const secrets: APIResource = { group: '', version: 'v1', kind: 'Secret', name: 'secrets', namespaced: true, isCrd: false, verbs: ['get', 'list'] }
const configMaps: APIResource = { group: '', version: 'v1', kind: 'ConfigMap', name: 'configmaps', namespaced: true, isCrd: false, verbs: ['get', 'list'] }

const secretRow = { apiVersion: 'v1', kind: 'Secret', metadata: { name: 'db-creds', namespace: 'shop', uid: 'u1', creationTimestamp: '2026-01-01T00:00:00Z' }, type: 'Opaque', data: {} }

let root: ReturnType<typeof createRoot> | undefined
let host: HTMLDivElement | undefined

afterEach(() => {
  act(() => root?.unmount())
  host?.remove()
  root = undefined
  host = undefined
  localStorage.clear()
  window.history.replaceState({}, '', '/')
})

function render(options: {
  resource?: APIResource
  secretCollection?: Capabilities['secretCollection']
  rows?: unknown[]
  forbidden?: boolean
  secretLiveRead?: boolean
  error?: unknown
  refetch?: () => void
  dataUpdatedAt?: number
}) {
  const resource = options.resource ?? secrets
  const path = `/resources/${resource.name}`
  window.history.replaceState({}, '', path)
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  act(() => {
    root!.render(
      <VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 40 }}>
        <KeyboardShortcutProvider>
          <ResourcesView
            namespaces={[]}
            apiResources={[resource]}
            resourceCounts={{ [resource.kind]: options.rows?.length ?? 0 }}
            resourceForbidden={options.forbidden ? [resource.kind] : []}
            resourceReasons={options.forbidden ? { [resource.kind]: 'unavailable' } : {}}
            selectedKindQuery={{ isLoading: false, data: options.error ? undefined : options.rows ?? [], error: options.error as Error | undefined, refetch: options.refetch, dataUpdatedAt: options.dataUpdatedAt, resourceName: resource.name, group: '' }}
            locationPathname={path}
            locationSearch=""
            onNavigate={() => {}}
            onClearNamespaces={() => {}}
            secretCollection={options.secretCollection}
            secretLiveRead={options.secretLiveRead}
          />
        </KeyboardShortcutProvider>
      </VirtuosoMockContext.Provider>,
    )
  })
}

describe('Secrets list when Secret collection is off by policy', () => {
  it('replaces the access state with the policy notice when there are no rows', () => {
    render({ secretCollection: 'disabled-by-policy', forbidden: true })
    expect(host!.textContent).toContain(SECRETS_NOT_COLLECTED_TITLE)
    expect(host!.textContent).toContain(SECRETS_NOT_COLLECTED_BODY)
    expect(host!.textContent).not.toContain("isn't available here")
    expect(host!.textContent).not.toContain("You don't have access")
    expect(host!.textContent).not.toContain('No Secrets found')
  })

  it('shows the notice above rows Radar did return', () => {
    render({ secretCollection: 'disabled-by-policy', rows: [secretRow] })
    expect(host!.querySelector('[role="status"]')?.textContent).toContain(SECRETS_NOT_COLLECTED_TITLE)
    expect(host!.textContent).toContain('db-creds')
  })

  it('keeps the existing states when collection is enabled or not reported', () => {
    for (const secretCollection of ['enabled', undefined] as const) {
      render({ secretCollection, forbidden: true })
      expect(host!.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
      expect(host!.textContent).toContain("isn't available here")
      act(() => root?.unmount())
      host?.remove()
      render({ secretCollection })
      expect(host!.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
      act(() => root?.unmount())
      host?.remove()
    }
    root = undefined
  })

  it('leaves other kinds alone', () => {
    render({ resource: configMaps, secretCollection: 'disabled-by-policy' })
    expect(host!.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
  })
})

describe('Secrets list when a cluster admin picks where Radar reads Secrets', () => {
  it('says how to grant Radar access when it can read Secrets nowhere', () => {
    render({ secretCollection: 'manual', forbidden: true })
    expect(host!.textContent).toContain(SECRETS_MANUAL_NO_ACCESS_TITLE)
    expect(host!.textContent).not.toContain("isn't available here")
    expect(host!.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
  })

  it('shows rows from the namespaces Radar was granted without a policy notice', () => {
    render({ secretCollection: 'manual', rows: [secretRow] })
    expect(host!.textContent).toContain('db-creds')
    expect(host!.textContent).not.toContain(SECRETS_MANUAL_NO_ACCESS_TITLE)
    expect(host!.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
  })

  it('leaves other kinds alone', () => {
    render({ resource: configMaps, secretCollection: 'manual', forbidden: true })
    expect(host!.textContent).not.toContain(SECRETS_MANUAL_NO_ACCESS_TITLE)
    expect(host!.textContent).toContain("isn't available here")
  })

  it('never reads Secrets live, even from a Radar that can', () => {
    render({ secretCollection: 'manual', secretLiveRead: true, forbidden: true })
    expect(host!.textContent).toContain(SECRETS_MANUAL_NO_ACCESS_TITLE)
    expect(host!.textContent).not.toContain(SECRETS_LIVE_READ_NOTE)
    act(() => root?.unmount())
    host?.remove()
    render({ secretCollection: 'manual', secretLiveRead: true, rows: [secretRow], forbidden: true })
    expect(host!.textContent).not.toContain(SECRETS_LIVE_READ_NOTE)
    expect(host!.textContent).toContain('Auto-updating')
    expect(host!.querySelector('svg.lucide-shield')).not.toBeNull()
  })
})

describe('Secrets list read live as the signed-in person', () => {
  const notCollected = Object.assign(new Error("Radar doesn't collect Secrets on this cluster"), {
    status: 503,
    data: { error: "Radar doesn't collect Secrets on this cluster", error_code: 'radar_kind_not_collected' },
  })

  it('renders the rows with the live note and a Refresh that re-reads the list', () => {
    const refetch = vi.fn()
    render({ secretCollection: 'disabled-by-policy', secretLiveRead: true, rows: [secretRow], forbidden: true, refetch })
    expect(host!.textContent).toContain('db-creds')
    expect(host!.textContent).toContain(SECRETS_LIVE_READ_NOTE)
    expect(host!.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
    const refresh = [...host!.querySelectorAll('button')].find((b) => b.textContent?.includes('Refresh'))
    act(() => refresh!.click())
    expect(refetch).toHaveBeenCalledTimes(1)
  })

  it('answers an empty live list as empty, not as unavailable from the cache counts', () => {
    render({ secretCollection: 'disabled-by-policy', secretLiveRead: true, rows: [], forbidden: true })
    expect(host!.textContent).toContain(SECRETS_LIVE_READ_NOTE)
    expect(host!.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
    expect(host!.textContent).not.toContain("isn't available here")
  })

  it('shows a refusal of the live read as the caller\'s own access', () => {
    const denied = Object.assign(new Error('Kubernetes doesn\'t allow you to list Secrets across the cluster'), {
      status: 403,
      data: { error_code: 'user_forbidden' },
    })
    render({ secretCollection: 'disabled-by-policy', secretLiveRead: true, error: denied, forbidden: true })
    expect(host!.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
    expect(host!.textContent).not.toContain("isn't available here")
    expect(host!.textContent).toContain("You don't have access to Secret")
  })

  it('says a session without a user token needs one, rather than that access is denied', () => {
    const message = 'Live actions need a user token, which only single sign-on sessions carry; this request has none.'
    const tokenRequired = Object.assign(new Error(message), { status: 403, data: { error: message, reason: 'user_token_required' } })
    render({ secretCollection: 'disabled-by-policy', secretLiveRead: true, error: tokenRequired, forbidden: true })
    expect(host!.textContent).toContain(message)
    expect(host!.textContent).not.toContain("You don't have access to Secret")
    expect(host!.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
  })

  it("keeps today's notice when Radar can't read them as the caller", () => {
    render({ secretCollection: 'disabled-by-policy', secretLiveRead: true, error: notCollected })
    expect(host!.textContent).toContain(SECRETS_NOT_COLLECTED_TITLE)
    expect(host!.textContent).not.toContain(SECRETS_LIVE_READ_NOTE)
  })

  it('says when the list was read instead of claiming it auto-updates', () => {
    render({ secretCollection: 'disabled-by-policy', secretLiveRead: true, rows: [secretRow], dataUpdatedAt: Date.now() - 3 * 60_000 })
    expect(host!.textContent).toContain('Updated 3m ago')
    expect(host!.textContent).not.toContain('Auto-updating')
    act(() => root?.unmount())
    host?.remove()
    render({ secretCollection: 'enabled', rows: [secretRow], dataUpdatedAt: Date.now() - 3 * 60_000 })
    expect(host!.textContent).toContain('Auto-updating')
  })

  it("doesn't mark Secrets restricted in the sidebar from the cache counts", () => {
    const sidebarShield = () => host!.querySelector('svg.lucide-shield')
    render({ secretCollection: 'disabled-by-policy', secretLiveRead: true, rows: [secretRow], forbidden: true })
    expect(sidebarShield()).toBeNull()
    act(() => root?.unmount())
    host?.remove()
    render({ secretCollection: 'disabled-by-policy', secretLiveRead: false, rows: [secretRow], forbidden: true })
    expect(sidebarShield()).not.toBeNull()
  })

  it("keeps today's notice on a Radar without the live read", () => {
    render({ secretCollection: 'disabled-by-policy', secretLiveRead: false, rows: [secretRow] })
    expect(host!.querySelector('[role="status"]')?.textContent).toContain(SECRETS_NOT_COLLECTED_TITLE)
    expect(host!.textContent).not.toContain(SECRETS_LIVE_READ_NOTE)
  })
})
