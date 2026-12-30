// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { PushSecretRenderer } from './PushSecretRenderer'
import { PushSecretCell } from './eso-cells'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true

const NOW = Date.parse('2026-12-01T10:00:00Z')
const at = (secondsAgo: number) => new Date(NOW - secondsAgo * 1000).toISOString()
const plain = (html: string) => html.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').replace(/ ,/g, ',')

function pushSecret({ spec = {}, status = {}, annotations = {} }: { spec?: any; status?: any; annotations?: any } = {}) {
  return {
    apiVersion: 'external-secrets.io/v1alpha1',
    kind: 'PushSecret',
    metadata: { name: 'db', namespace: 'shop', annotations },
    spec: {
      refreshInterval: '1h0m0s',
      updatePolicy: 'Replace',
      deletionPolicy: 'None',
      secretStoreRefs: [{ name: 'aws', kind: 'SecretStore' }],
      selector: { secret: { name: 'db-credentials' } },
      ...spec,
    },
    status: { refreshTime: at(600), conditions: [{ type: 'Ready', status: 'True', reason: 'Synced' }], ...status },
  }
}

const html = (object: any) => renderToStaticMarkup(<PushSecretRenderer data={object} onNavigate={() => {}} />)
const text = (object: any) => plain(html(object))

describe('PushSecretRenderer', () => {
  beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(NOW) })
  afterEach(() => vi.useRealTimers())

  it('names each kind of source', () => {
    expect(text(pushSecret())).toContain('Source Secret db-credentials')
    expect(text(pushSecret({ spec: { selector: { secret: { selector: { matchLabels: { team: 'shop' } } } } } }))).toMatch(/Source Secrets team ?= ?shop/)
    expect(text(pushSecret({ spec: { selector: { secret: { selector: {} } } } }))).toContain('Source Secrets Every Secret in this namespace')
    expect(text(pushSecret({ spec: { selector: { generatorRef: { kind: 'Password', name: 'gen' } } } }))).toContain('Source Generator Password/gen')
  })

  it('lists stores chosen by name and by label', () => {
    const page = text(pushSecret({ spec: { secretStoreRefs: [
      { name: 'aws' },
      { name: 'vault', kind: 'ClusterSecretStore' },
      { kind: 'ClusterSecretStore', labelSelector: { matchLabels: { env: 'prod' } } },
    ] } }))
    expect(page).toContain('Stores aws SecretStore vault ClusterSecretStore')
    expect(page).toMatch(/Every ClusterSecretStore with env ?= ?prod/)
  })

  it('links to the stores and the source with their API group', () => {
    const onNavigate = vi.fn()
    const element = document.createElement('div')
    const root = createRoot(element)
    act(() => root.render(<PushSecretRenderer data={pushSecret({ spec: { dataTo: [{ storeRef: { name: 'vault', kind: 'ClusterSecretStore' } }] } })} onNavigate={onNavigate} />))
    const click = (name: string) => act(() => [...element.querySelectorAll('button')].find(b => b.textContent === name)!.click())
    click('aws')
    expect(onNavigate).toHaveBeenLastCalledWith({ kind: 'SecretStore', group: 'external-secrets.io', namespace: 'shop', name: 'aws' })
    click('vault')
    expect(onNavigate).toHaveBeenLastCalledWith({ kind: 'ClusterSecretStore', group: 'external-secrets.io', namespace: '', name: 'vault' })
    click('db-credentials')
    expect(onNavigate).toHaveBeenLastCalledWith({ kind: 'secrets', group: '', namespace: 'shop', name: 'db-credentials' })
    act(() => root.unmount())
  })

  it('follows the operator when a store has both a name and a selector', () => {
    const both = { name: 'aws', labelSelector: { matchLabels: { env: 'prod' } } }
    expect(text(pushSecret({ spec: { secretStoreRefs: [both] } }))).toMatch(/Store Every SecretStore with env ?= ?prod/)
    expect(text(pushSecret({ spec: { dataTo: [{ storeRef: both }] } }))).not.toContain('Every SecretStore')
  })

  it('explains both policies', () => {
    const defaults = text(pushSecret({ spec: { updatePolicy: undefined, deletionPolicy: undefined } }))
    expect(defaults).toContain('Replace: overwrites entries')
    expect(defaults).toContain('Deletion Policy None Pushed entries stay in the provider when this PushSecret or its source is deleted.')
    const otherHtml = html(pushSecret({ spec: { updatePolicy: 'IfNotExists', deletionPolicy: 'Delete' } }))
    const other = plain(otherHtml)
    expect(other).toContain('IfNotExists: writes an entry only if')
    expect(other).toContain('Deletion Policy Delete Asks the provider to remove tracked entries — including pre-existing ones — when this PushSecret is deleted or stops producing them. Deleting the source Secret may also request removal depending on operator version.')
    const [visible, collapsed] = otherHtml.split('inert=""')
    expect(visible).toContain('text-warning-text')
    expect(visible).toContain('Asks the provider to remove tracked entries')
    expect(visible).toContain('including pre-existing ones')
    expect(visible).not.toContain('2.4.1')
    expect(collapsed).toContain('Some providers keep entries that the operator did not create.')
    expect(collapsed).toContain('External Secrets Operator 2.4.1+')
  })

  it('says what a missing source does to entries under Delete, per kind of source', () => {
    const page = (spec: any) => text(pushSecret({ spec: { deletionPolicy: 'Delete', ...spec } }))
    expect(page({})).toContain('Removal when the source Secret is deleted requires External Secrets Operator 2.4.1+.')
    const pushedOnceHtml = html(pushSecret({ spec: { deletionPolicy: 'Delete', refreshInterval: '0s' } }))
    const [onceVisible, onceCollapsed] = pushedOnceHtml.split('inert=""')
    expect(onceVisible).toContain('at the next requested sync or change.')
    expect(onceCollapsed).toContain('Removal when the source Secret is deleted requires External Secrets Operator 2.4.1+ and runs at the next requested sync or change to this PushSecret.')
    expect(page({ selector: { secret: { selector: { matchLabels: { team: 'shop' } } } } })).toContain('If no Secret matches the labels at the next sync, entries stay and deleting this PushSecret no longer removes them.')
    expect(page({ selector: { generatorRef: { kind: 'Password', name: 'gen' } } })).toContain('Provider caveats Some providers keep entries that the operator did not create. Conditions')
  })

  it('says when a changed source is not pushed on its own', () => {
    expect(text(pushSecret({ spec: { refreshInterval: '0s' } }))).toContain('0s Pushes once. After a successful push')
    expect(text(pushSecret())).not.toContain('Pushes once.')
  })

  it('shows mappings, with a whole Secret as all keys', () => {
    const page = text(pushSecret({ spec: { data: [
      { match: { secretKey: 'password', remoteRef: { remoteKey: 'shop/db', property: 'pw' } } },
      { match: { remoteRef: { remoteKey: 'shop/all' } } },
    ] } }))
    expect(page).toContain('Secret Mappings (2)')
    expect(page).toContain('password shop/db pw')
    expect(page).toContain('All keys shop/all -')
  })

  it('shows bulk rules', () => {
    const page = text(pushSecret({ spec: { dataTo: [
      { storeRef: { name: 'aws' }, match: { regexp: '^DB_' }, rewrite: [{ regexp: {} }] },
      { storeRef: { name: 'aws' }, remoteKey: 'shop/config' },
    ] } }))
    expect(page).toContain('Bulk Rules (2)')
    expect(page).toContain('Keys Matching ^DB_ Pushed As One entry per key Store aws SecretStore Renaming 1 rewrite rule')
    expect(page).toContain('Keys All keys Pushed As One entry at shop/config')
  })

  it('folds a long list of recorded entries', () => {
    const entries = Object.fromEntries(Array.from({ length: 200 }, (_, i) => [`key-${String(i).padStart(3, '0')}`, {}]))
    const page = text(pushSecret({ status: { syncedPushSecrets: { 'SecretStore/aws': entries, 'SecretStore/empty': {} } } }))
    expect(page).toContain('SecretStore/aws key-000')
    expect(page).toContain('key-049 Show all 200')
    expect(page).not.toContain('key-050')
    expect(page).not.toContain('SecretStore/empty')
  })

  it('mentions entries found and kept only where the operator keeps them', () => {
    const page = (updatePolicy: string) => text(pushSecret({ spec: { updatePolicy }, status: { syncedPushSecrets: { 'SecretStore/aws': { db: {} } } } }))
    expect(page('IfNotExists')).toContain('in each store, including ones it found there and kept.')
    expect(page('Replace')).toMatch(/in each store ?\./)
  })

  it('never shows provider metadata or template text', () => {
    const data = { match: { secretKey: 'password', remoteRef: { remoteKey: 'shop/db' } }, metadata: { token: 'LEAK-metadata' } }
    const page = html(pushSecret({
      spec: {
        data: [data],
        dataTo: [{ storeRef: { name: 'aws' }, metadata: { token: 'LEAK-bulk' } }],
        template: {
          data: { url: 'LEAK-template' },
          templateFrom: [{ literal: 'LEAK-literal' }, { configMap: { name: 'tpl', items: [{ key: 'a' }] } }],
          metadata: { annotations: { note: 'LEAK-annotation' } },
        },
      },
      status: { syncedPushSecrets: { 'SecretStore/aws': { 'shop/db': data } } },
    }))
    expect(page).not.toContain('LEAK')
    expect(plain(page)).toContain('Keys url')
    expect(plain(page)).toContain('Templates From inline text, ConfigMap tpl')
  })

  it('has no Template section when a template sets only the type or metadata', () => {
    expect(text(pushSecret({ spec: { template: { type: 'Opaque', metadata: { labels: { a: 'b' } } } } }))).not.toContain('Template')
  })

  it('shows a failed push, a deleted source and a pending request', () => {
    const failed = text(pushSecret({ status: { conditions: [{ type: 'Ready', status: 'False', reason: 'Errored', message: 'could not write' }] } }))
    expect(failed).toContain('PushSecret Not Synced could not write')
    expect(failed).toContain("Status Errored The full error is in the operator&#x27;s log.")
    const gone = text(pushSecret({ status: { conditions: [{ type: 'Ready', status: 'False', reason: 'SourceDeleted', message: 'source secret deleted' }] } }))
    expect(gone).toContain('Source Secret Deleted source secret deleted')
    expect(gone).toContain('Status Source deleted')
    expect(gone).not.toContain('log')
    const requested = { 'external-secrets.io/force-sync': at(12) }
    expect(text(pushSecret({ annotations: requested }))).toContain('Sync Requested 12s ago, not completed yet')
    expect(text(pushSecret({ annotations: requested, status: { conditions: [{ type: 'Ready', status: 'False', reason: 'Errored' }] } }))).toContain('Sync Requested')
    expect(text(pushSecret({ annotations: requested, status: { conditions: [{ type: 'Ready', status: 'False', reason: 'SourceDeleted' }] } }))).not.toContain('Sync Requested')
  })

  it('renders an object the operator has not touched', () => {
    const page = text(pushSecret({ status: { refreshTime: undefined, conditions: undefined } }))
    expect(page).toContain('Status Unknown')
    expect(page).not.toContain('Not Synced')
  })
})

describe('PushSecretCell', () => {
  const cell = (column: string, object: any) => plain(renderToStaticMarkup(<PushSecretCell resource={object} column={column} />)).trim()

  it('shows the store, refresh interval and status', () => {
    expect(cell('store', pushSecret())).toBe('aws')
    expect(cell('store', pushSecret({ spec: { secretStoreRefs: [{ name: 'aws' }, { labelSelector: {} }] } }))).toBe('aws +1')
    expect(cell('store', pushSecret({ spec: { secretStoreRefs: [{ labelSelector: {} }] } }))).toBe('By labels')
    expect(cell('refreshInterval', pushSecret())).toBe('1h0m0s')
    expect(cell('status', pushSecret())).toBe('Synced')
  })
})
