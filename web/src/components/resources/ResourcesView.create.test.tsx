// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { SelectedKindInfo } from '@skyhook-io/k8s-ui'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { ResourcesView } from './ResourcesView'

vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected', context: 'test' } }) }))
vi.mock('../dock', () => ({ useOpenLogs: () => () => {}, useOpenWorkloadLogs: () => () => {} }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../../context/clusterConnected', () => ({ useClusterConnected: () => true }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let create: ((kind: SelectedKindInfo) => void) | undefined
vi.mock('@skyhook-io/k8s-ui', async () => ({
  ...await vi.importActual<typeof import('@skyhook-io/k8s-ui')>('@skyhook-io/k8s-ui'),
  ResourcesView: (props: { onCreateResource?: typeof create }) => {
    create = props.onCreateResource
    return null
  },
}))

let host: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient

beforeEach(async () => {
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }))
  onlineManager.setOnline(false)
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(['api-resources'], [
    { name: 'globalnetworkpolicies', kind: 'GlobalNetworkPolicy', group: 'crd.projectcalico.org', version: 'v1', namespaced: false, verbs: ['list', 'create'], isCrd: true },
    { name: 'backups', kind: 'Backup', group: 'velero.io', version: 'v1', namespaced: true, verbs: ['list', 'create'], isCrd: true },
  ])
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  await act(async () => root.render(
    <QueryClientProvider client={client}>
      <NavCustomizationProvider value={{ embedded: true }}>
        <MemoryRouter initialEntries={['/resources/pods']}>
          <ResourcesView namespaces={['shop']} selectedResource={null} onResourceClick={() => {}} onClearNamespaces={() => {}} />
        </MemoryRouter>
      </NavCustomizationProvider>
    </QueryClientProvider>,
  ))
})

afterEach(async () => {
  await act(async () => root.unmount())
  host.remove()
  client.clear()
  onlineManager.setOnline(true)
})

it.each([
  ['GlobalNetworkPolicy', 'globalnetworkpolicies', 'crd.projectcalico.org', 'Replace <spec> before continuing'],
  ['Backup', 'backups', 'velero.io', 'Replace <velero-installation-namespace>, <namespace-to-back-up> before continuing'],
])('opens a %s starter in Create and refuses it untouched', async (kind, name, group, refusal) => {
  await act(async () => create!({ kind, name, group }))
  expect(document.querySelector('[role="radio"][aria-checked="true"]')?.textContent).toBe('create')
  const submit = [...document.querySelectorAll('button')].find(b => b.textContent === 'Create')!
  await act(async () => submit.click())
  expect(document.body.textContent).toContain(refusal)
})
