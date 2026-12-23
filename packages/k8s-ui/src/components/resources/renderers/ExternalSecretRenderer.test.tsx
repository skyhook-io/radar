// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ExternalSecretRenderer } from './ExternalSecretRenderer'

const NOW = Date.parse('2026-12-01T10:00:00Z')
const at = (secondsAgo: number) => new Date(NOW - secondsAgo * 1000).toISOString()

function text({ requested, synced, spec = {}, ready = 'True' }: { requested?: number; synced?: number; spec?: any; ready?: string }) {
  const html = renderToStaticMarkup(<ExternalSecretRenderer data={{
    metadata: { name: 'db', namespace: 'shop', annotations: requested === undefined ? {} : { 'external-secrets.io/force-sync': at(requested) } },
    spec: { refreshInterval: '1h', ...spec },
    status: {
      refreshTime: synced === undefined ? undefined : at(synced),
      conditions: [{ type: 'Ready', status: ready, reason: ready === 'True' ? 'SecretSynced' : 'SecretSyncedError' }],
    },
  }} />)
  return html.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').replace(/ ,/g, ',')
}

describe('ExternalSecretRenderer sync request', () => {
  beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(NOW) })
  afterEach(() => vi.useRealTimers())

  it('shows no row without a request, or once a sync has answered it', () => {
    expect(text({ synced: 3600 })).not.toContain('Sync Requested')
    expect(text({ requested: 30, synced: 28 })).not.toContain('Sync Requested')
  })

  it('says a fresh request is not completed yet', () => {
    const html = text({ requested: 12, synced: 3600 })
    expect(html).toContain('12s ago, not completed yet')
    expect(html).not.toContain('may be stopped')
  })

  it('suggests a stopped operator when nothing answers for a minute', () => {
    expect(text({ requested: 180, synced: 3600 })).toContain('3m ago, not completed The operator may be stopped or may not manage this object.')
  })

  it('leaves the operator out of it while syncs fail', () => {
    const html = text({ requested: 180, ready: 'False' })
    expect(html).toContain('3m ago, not completed yet')
    expect(html).not.toContain('may be stopped')
  })

  it('explains a request the operator ignores', () => {
    expect(text({ requested: 3 * 86400, synced: 5 * 86400, spec: { refreshPolicy: 'CreatedOnce' } }))
      .toContain('3d ago, has no effect refreshPolicy is CreatedOnce')
  })
})

it('shows non-periodic refresh and immutable targets only when configured', () => {
  for (const refreshPolicy of ['OnChange', 'CreatedOnce']) {
    const html = text({ spec: { refreshPolicy, target: { immutable: true } } })
    expect(html).toContain(`Refresh Policy ${refreshPolicy}`)
    expect(html).toContain('Immutable Yes')
    expect(html).not.toContain('Refresh Interval')
  }
  for (const spec of [{}, { refreshPolicy: 'Periodic', target: { immutable: false } }]) {
    expect(text({ spec })).not.toMatch(/Refresh Policy|Immutable/)
    expect(text({ spec })).toContain('Refresh Interval 1h')
  }
})

it('identifies only store overrides, including same-name stores of different scopes', () => {
  const html = text({ spec: {
    secretStoreRef: { name: 'shop' },
    data: [
      { secretKey: 'one', remoteRef: { key: 'first' } },
      { secretKey: 'two', remoteRef: { key: 'second' }, sourceRef: { storeRef: { name: 'shop', kind: 'SecretStore' } } },
      { secretKey: 'three', remoteRef: { key: 'third' }, sourceRef: { storeRef: { name: 'shop', kind: 'ClusterSecretStore' } } },
    ],
    dataFrom: [{ extract: { key: 'db' }, sourceRef: { storeRef: { name: 'vault' } } }],
  } })
  expect(html).toContain('one first - two second - three third ClusterSecretStore/shop')
  expect(html).toContain('extract SecretStore/vault db')
})

it('opens mapping stores in their own scope even without a page store', async () => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  const element = document.createElement('div')
  const root = createRoot(element)
  const onNavigate = vi.fn()
  const data = { metadata: { name: 'db', namespace: 'shop' }, spec: {
    data: [{ secretKey: 'db', remoteRef: { key: 'first' }, sourceRef: { storeRef: { name: 'local' } } }],
    dataFrom: [{ find: { tags: { env: 'prod' } }, sourceRef: { storeRef: { kind: 'ClusterSecretStore', name: 'global' } } }],
  } }
  try {
    await act(async () => root.render(<ExternalSecretRenderer data={data} onNavigate={onNavigate} />))
    for (const button of element.querySelectorAll('button')) {
      if (button.textContent?.includes('SecretStore/')) button.click()
    }
    expect(onNavigate.mock.calls).toEqual([
      [{ kind: 'SecretStore', name: 'local', group: 'external-secrets.io', namespace: 'shop' }],
      [{ kind: 'ClusterSecretStore', name: 'global', group: 'external-secrets.io', namespace: '' }],
    ])
  } finally {
    await act(async () => root.unmount())
    Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: false })
  }
})
