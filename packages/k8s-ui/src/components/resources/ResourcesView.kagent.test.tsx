// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { VirtuosoMockContext } from 'react-virtuoso'
import { afterEach, expect, it, vi } from 'vitest'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource } from '../../types'
import { getCellFilterKind, hasCuratedColumns, ResourcesView } from './ResourcesView'
import { getCellFilterValue } from './resource-utils'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
Element.prototype.scrollIntoView = vi.fn()

let root: ReturnType<typeof createRoot>
let host: HTMLDivElement
afterEach(() => {
  act(() => root?.unmount())
  host?.remove()
  localStorage.clear()
})

const group = 'api.kagent.dev'
const cases = [
  {
    kind: 'ModelConfig',
    plural: 'modelconfigs',
    spec: { provider: 'OpenAI', model: 'gpt-4o' },
    status: { conditions: [{ type: 'ResolvedRefs', status: 'False', reason: 'APIKeySecretNotFound' }] },
    reading: 'Blocked',
    values: ['OpenAI', 'gpt-4o'],
  },
  {
    kind: 'ModelProviderConfig',
    plural: 'modelproviderconfigs',
    spec: { type: 'Anthropic', endpoint: 'https://models.example/v1' },
    status: {},
    reading: 'No status',
    values: ['Anthropic', 'https://models.example/v1'],
  },
  {
    kind: 'RemoteMCPServer',
    plural: 'remotemcpservers',
    spec: { url: 'https://user:example-password@functions.example/api?code=example-key#example-fragment' },
    status: { conditions: [{ type: 'Accepted', status: 'True' }], discoveredTools: [{ name: 'lookup' }, { name: 'catalog' }] },
    reading: 'Ready',
    values: ['https://[REDACTED]@functions.example/api?[REDACTED]', '2'],
  },
  {
    kind: 'RemoteMCPServer',
    plural: 'remotemcpservers',
    spec: { url: 'https://server.example/mcp' },
    status: { conditions: [{ type: 'Accepted', status: 'True', reason: 'DiscoveryDisabled' }] },
    reading: 'Discovery off',
    values: ['https://server.example/mcp', '-'],
  },
  {
    kind: 'SandboxTemplate',
    plural: 'sandboxtemplates',
    spec: { substrate: { workerPoolRef: { name: 'python-pool' } } },
    status: { conditions: [{ type: 'Ready', status: 'False', reason: 'WorkerPoolNotFound' }] },
    reading: 'Blocked',
    values: ['python-pool'],
  },
]

it.each(cases)('shows $kind as $reading with its curated fields', async ({ kind, plural, spec, status, reading, values }) => {
  expect(hasCuratedColumns(kind, group)).toBe(true)
  expect(hasCuratedColumns(plural, group)).toBe(true)
  expect(hasCuratedColumns(plural, 'example.com')).toBe(false)
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  const apiResource: APIResource = { group, version: 'v1alpha3', kind, name: plural, namespaced: true, isCrd: true, verbs: ['get', 'list'] }
  const data = { apiVersion: `${group}/v1alpha3`, kind, metadata: { name: 'fixture', namespace: 'agents' }, spec, status }
  await act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 48 }}>
      <KeyboardShortcutProvider>
        <ResourcesView
          namespaces={['agents']}
          apiResources={[apiResource]}
          resourceCounts={{ [kind]: 1 }}
          selectedKindQuery={{ isLoading: false, data: [data], resourceName: plural, group }}
          printerTable={{
            kind: plural,
            group,
            columns: [{ name: 'Vendor status', type: 'string', jsonPath: '.status.accepted' }],
            cells: { fixture: ['True'] },
          }}
          locationPathname={`/resources/${plural}`}
          locationSearch={`?apiGroup=${group}`}
          onNavigate={() => {}}
        />
      </KeyboardShortcutProvider>
    </VirtuosoMockContext.Provider>,
  ))
  const table = host.querySelector('table')
  expect(table?.textContent).toContain('Status')
  expect(table?.textContent).not.toContain('Vendor status')
  expect(Array.from(table?.querySelectorAll('tbody td') ?? [], cell => cell.textContent)).toEqual(
    expect.arrayContaining([reading, ...values]),
  )
  expect(host.textContent).not.toMatch(/example-(password|key|fragment)/)
  expect(getCellFilterValue(data, 'status', getCellFilterKind(plural, group))).toBe(reading)
})
