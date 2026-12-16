// @vitest-environment jsdom
import { act, useContext } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { RegistryAccessModeContext } from '@skyhook-io/k8s-ui'
import { RegistryAccessModeProvider } from './RegistryAccessMode'

let capabilities: unknown
let clusterInfo: unknown
vi.mock('../api/client', () => ({
  useCapabilities: () => ({ data: capabilities }),
  useClusterInfo: () => ({ data: clusterInfo }),
}))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

function Probe() {
  return <span>{useContext(RegistryAccessModeContext) ?? 'none'}</span>
}

let root: ReturnType<typeof createRoot> | null = null
afterEach(() => {
  act(() => root?.unmount())
  root = null
})

function read(): string {
  const host = document.createElement('div')
  root = createRoot(host)
  act(() => root!.render(<RegistryAccessModeProvider><Probe /></RegistryAccessModeProvider>))
  return host.textContent ?? ''
}

it('says nothing until capabilities and cluster info have loaded', () => {
  capabilities = undefined
  clusterInfo = { platform: 'eks' }
  expect(read()).toBe('none')
})

it('names the EKS/GKE fix for signed-in in-cluster and cloud Radar, and the local one on a loopback local Radar', () => {
  capabilities = { deployment: { mode: 'in-cluster' }, authEnabled: true, localTerminal: false }
  clusterInfo = { platform: 'eks' }
  expect(read()).toBe('eks')
  act(() => root?.unmount())
  capabilities = { deployment: { mode: 'cloud' }, authEnabled: true, localTerminal: false }
  clusterInfo = { platform: 'gke' }
  expect(read()).toBe('gke')
  act(() => root?.unmount())
  capabilities = { deployment: { mode: 'local' }, localTerminal: true }
  clusterInfo = { platform: 'gke' }
  expect(read()).toBe('local')
})
