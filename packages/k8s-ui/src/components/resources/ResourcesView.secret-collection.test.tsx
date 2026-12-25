// @vitest-environment jsdom
import { useState } from 'react'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { VirtuosoMockContext } from 'react-virtuoso'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourcesView, isColumnSortable } from './ResourcesView'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource, Capabilities, SelectedResource } from '../../types'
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

describe('Secrets list Source column', () => {
  const apiResources: APIResource[] = [
    secrets,
    { group: '', version: 'v1', kind: 'ServiceAccount', name: 'serviceaccounts', namespaced: true, isCrd: false, verbs: ['get', 'list'] },
    { group: 'external-secrets.io', version: 'v1', kind: 'ExternalSecret', name: 'externalsecrets', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
    { group: 'bitnami.com', version: 'v1alpha1', kind: 'SealedSecret', name: 'sealedsecrets', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
    { group: 'cert-manager.io', version: 'v1', kind: 'Certificate', name: 'certificates', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
    { group: 'cert-manager.io', version: 'v1', kind: 'ClusterIssuer', name: 'clusterissuers', namespaced: false, isCrd: true, verbs: ['get', 'list'] },
    { group: 'networking.internal.knative.dev', version: 'v1alpha1', kind: 'Certificate', name: 'certificates', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
    { group: 'custom.example.io', version: 'v1', kind: 'ListOnlySecret', name: 'listonlysecrets', namespaced: true, isCrd: true, verbs: ['list'] },
  ]

  // Mirrors real /api/resources/secrets wire rows: typed informers omit apiVersion and kind.
  const row = (name: string, extra: Record<string, any> = {}, metaExtra: Record<string, any> = {}) => ({
    metadata: { name, namespace: 'shop', uid: `uid-${name}`, creationTimestamp: '2026-01-01T00:00:00Z', ...metaExtra },
    type: 'Opaque',
    data: {},
    ...extra,
  })

  function renderSecrets(options: {
    rows: any[]
    api?: APIResource[]
    onResourceClick?: (res: SelectedResource | null) => void
    controlled?: boolean
    search?: string
    regex?: boolean
    width?: number
    resolveRowCluster?: (r: any) => { id: string; name: string } | undefined
  }) {
    const locationSearch = options.search
      ? `?search=${encodeURIComponent(options.search)}${options.regex ? '&regex=true' : ''}`
      : ''
    window.history.replaceState({}, '', `/resources/secrets${locationSearch}`)
    if (options.width !== undefined) {
      vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(options.width)
    }
    host = document.createElement('div')
    document.body.append(host)
    root = createRoot(host)
    const clicked: Array<SelectedResource | null> = []

    function Harness() {
      const [selected, setSelected] = useState<SelectedResource | null>(null)
      return (
        <VirtuosoMockContext.Provider value={{ viewportHeight: 800, itemHeight: 40 }}>
          <KeyboardShortcutProvider>
            <ResourcesView
              namespaces={[]}
              apiResources={options.api ?? apiResources}
              resourceCounts={{ Secret: options.rows.length }}
              selectedResource={options.controlled ? selected : null}
              selectedKindQuery={{ isLoading: false, data: options.rows, resourceName: 'secrets', group: '' }}
              locationPathname="/resources/secrets"
              locationSearch={locationSearch}
              onNavigate={() => {}}
              onResourceClick={(res) => {
                clicked.push(res)
                options.onResourceClick?.(res)
                if (options.controlled) setSelected(res)
              }}
              resolveRowCluster={options.resolveRowCluster}
            />
          </KeyboardShortcutProvider>
        </VirtuosoMockContext.Provider>
      )
    }

    act(() => { root!.render(<Harness />) })
    return { clicked }
  }

  const headers = () => [...host!.querySelectorAll<HTMLElement>('thead th[data-column-key]')].map(th => th.dataset.columnKey)
  const sourceCells = () => [...host!.querySelectorAll<HTMLElement>('tbody td[data-column-key="source"]')]

  it('shows Source after Type for proven producers and leaves unproven Secrets blank', () => {
    const rows = [
      row('a-eso-owner', {}, { ownerReferences: [{ apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'db-creds', controller: true, uid: 'o1' }] }),
      row('b-sealed', {}, { ownerReferences: [{ apiVersion: 'bitnami.com/v1alpha1', kind: 'SealedSecret', name: 'sealed-app', controller: true, uid: 'o2' }] }),
      row('c-cert', { type: 'kubernetes.io/tls' }, { annotations: { 'cert-manager.io/certificate-name': 'web-tls' } }),
      row('d-reflected-cert', { type: 'kubernetes.io/tls' }, { annotations: { 'cert-manager.io/certificate-name': 'web-tls', 'reflector.v1.k8s.emberstack.com/reflects': 'platform/shared-tls' } }),
      row('e-sa-token', { type: 'kubernetes.io/service-account-token' }, { annotations: { 'kubernetes.io/service-account.name': 'runner' } }),
      row('f-helm-storage', { type: 'helm.sh/release.v1' }, { labels: { owner: 'helm', name: 'payments', version: '2' } }),
      row('g-multi-owners', {}, { ownerReferences: [{ apiVersion: 'apps/v1', kind: 'Deployment', name: 'a', uid: 'o3' }, { apiVersion: 'apps/v1', kind: 'Deployment', name: 'b', uid: 'o4' }] }),
      row('h-eso-merge', {}, { annotations: { 'reconcile.external-secrets.io/data-hash': 'abc' }, labels: { 'reconcile.external-secrets.io/created-by': '123456' } }),
      row('i-helm-managed', {}, { labels: { 'app.kubernetes.io/managed-by': 'Helm' }, annotations: { 'meta.helm.sh/release-name': 'app' } }),
      row('j-argo-managed', {}, { labels: { 'argocd.argoproj.io/instance': 'shop' } }),
      { metadata: { name: 'k-older-server', namespace: 'shop', uid: 'uid-old' } },
    ]
    renderSecrets({ rows, width: 1400 })

    expect(headers()).toEqual(['name', 'namespace', 'type', 'source', 'keys', 'expires', 'age'])
    const texts = sourceCells().map(td => td.textContent?.trim())
    expect(texts).toEqual([
      'ExternalSecret/db-creds',
      'SealedSecret/sealed-app',
      'Certificate/web-tls',
      'Secret/platform/shared-tls',
      'ServiceAccount/runner',
      'Helm/payments',
      '2 owners',
      '-',
      '-',
      '-',
      '-',
    ])
  })

  it('opens the exact producer on click without selecting the Secret row, including colliding API groups and cluster-scoped owners', () => {
    const rows = [
      row('a-cm-cert', { type: 'kubernetes.io/tls' }, { annotations: { 'cert-manager.io/certificate-name': 'cm-tls' } }),
      row('b-knative-cert', { type: 'kubernetes.io/tls' }, { ownerReferences: [{ apiVersion: 'networking.internal.knative.dev/v1alpha1', kind: 'Certificate', name: 'kn-tls', controller: true, uid: 'k1' }] }),
      row('c-cluster-owner', {}, { ownerReferences: [{ apiVersion: 'cert-manager.io/v1', kind: 'ClusterIssuer', name: 'root-ca', controller: true, uid: 'k2' }] }),
      row('d-reflected', {}, { annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'platform/shared-tls' } }),
    ]
    const { clicked } = renderSecrets({ rows, width: 1400 })

    const buttons = sourceCells().map(td => td.querySelector('button'))
    expect(buttons.every(Boolean)).toBe(true)

    act(() => { buttons[0]!.click() })
    act(() => { buttons[1]!.click() })
    act(() => { buttons[2]!.click() })
    act(() => { buttons[3]!.click() })

    expect(clicked).toEqual([
      { kind: 'certificates', group: 'cert-manager.io', namespace: 'shop', name: 'cm-tls' },
      { kind: 'certificates', group: 'networking.internal.knative.dev', namespace: 'shop', name: 'kn-tls' },
      { kind: 'clusterissuers', group: 'cert-manager.io', namespace: '', name: 'root-ca' },
      { kind: 'secrets', group: '', namespace: 'platform', name: 'shared-tls' },
    ])
  })

  it('hands off to ResourcesView cross-kind navigation when selectedResource is controlled', () => {
    const rows = [
      row('a-eso', {}, { ownerReferences: [{ apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'db-creds', controller: true, uid: 'o1' }] }),
    ]
    const { clicked } = renderSecrets({ rows, width: 1400, controlled: true })
    act(() => { sourceCells()[0].querySelector('button')!.click() })
    expect(clicked).toEqual([{ kind: 'externalsecrets', group: 'external-secrets.io', namespace: 'shop', name: 'db-creds' }])
  })

  it('renders plain text instead of a dead button for unopenable kinds, Helm storage, multiple owners, and multi-cluster rows', () => {
    const rows = [
      row('a-missing-crd', {}, { ownerReferences: [{ apiVersion: 'removed.example.io/v1', kind: 'GoneKind', name: 'old', controller: true, uid: 'u1' }] }),
      row('b-no-get-verb', {}, { ownerReferences: [{ apiVersion: 'custom.example.io/v1', kind: 'ListOnlySecret', name: 'no-get', controller: true, uid: 'u2' }] }),
      row('c-helm', { type: 'helm.sh/release.v1' }, { labels: { owner: 'helm', name: 'payments' } }),
      row('d-several', {}, { ownerReferences: [{ apiVersion: 'apps/v1', kind: 'Deployment', name: 'x', uid: 'u3' }, { apiVersion: 'apps/v1', kind: 'Deployment', name: 'y', uid: 'u4' }] }),
    ]
    const { clicked } = renderSecrets({ rows, width: 1400 })
    expect(sourceCells().every(td => td.querySelector('button') === null)).toBe(true)
    // Clicking a non-clickable Source cell selects the Secret row as usual.
    act(() => { sourceCells()[0].click() })
    expect(clicked).toEqual([{ kind: 'secrets', group: '', namespace: 'shop', name: 'a-missing-crd' }])

    // Multi-cluster host: even an openable CRD renders as non-clickable text.
    act(() => root?.unmount()); host?.remove()
    renderSecrets({
      rows: [row('a-eso', {}, { ownerReferences: [{ apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'db', controller: true, uid: 'u5' }] })],
      width: 1400,
      resolveRowCluster: () => ({ id: 'c1', name: 'prod' }),
    })
    expect(sourceCells()[0].querySelector('button')).toBeNull()
    expect(sourceCells()[0].textContent?.trim()).toBe('ExternalSecret/db')
  })

  it('sorts and plain-searches by Source without making other lists source columns sortable or changing regex search', () => {
    const rows = [
      row('z-cert', { type: 'kubernetes.io/tls' }, { annotations: { 'cert-manager.io/certificate-name': 'alpha-tls' } }),
      row('a-eso', {}, { ownerReferences: [{ apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'db-creds', controller: true, uid: 'o1' }] }),
      row('m-plain'),
    ]
    renderSecrets({ rows, width: 1400 })
    act(() => { host!.querySelector<HTMLElement>('thead th[data-column-key="source"]')!.click() })
    const names = [...host!.querySelectorAll<HTMLElement>('tbody td[data-column-key="name"]')].map(td => td.textContent?.trim())
    expect(names).toEqual(['m-plain', 'z-cert', 'a-eso'])
    expect(isColumnSortable({ key: 'source', label: 'Source' })).toBe(false)

    act(() => root?.unmount()); host?.remove(); localStorage.clear()
    renderSecrets({ rows, width: 1400, search: 'ExternalSecret' })
    expect([...host!.querySelectorAll<HTMLElement>('tbody td[data-column-key="name"]')].map(td => td.textContent?.trim())).toEqual(['a-eso'])

    act(() => root?.unmount()); host?.remove(); localStorage.clear()
    renderSecrets({ rows, width: 1400, search: 'ExternalSecret', regex: true })
    expect(host!.querySelectorAll('tbody td[data-column-key="name"]')).toHaveLength(0)
  })

  it('drops Source first on a narrow table and brings it back when room returns', () => {
    const rows = [
      row('a-eso', {}, { ownerReferences: [{ apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'db-creds', controller: true, uid: 'o1' }] }),
    ]
    renderSecrets({ rows, width: 760 })
    expect(headers()).not.toContain('source')

    act(() => root?.unmount()); host?.remove()
    renderSecrets({ rows, width: 1400 })
    expect(headers()).toContain('source')
  })
})
