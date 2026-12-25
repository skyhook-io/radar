// @vitest-environment jsdom
import { act, useEffect } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, ToastProvider } from '@skyhook-io/k8s-ui'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { getApiBase, setApiBase } from '../../api/config'
import { ConnectionProvider, useConnection, type ConnectionState } from '../../context/ConnectionContext'

const editorRef: { onChange?: (v: string) => void } = {}
const connectionRef: { update?: (status: ConnectionState) => void } = {}

vi.mock('@skyhook-io/k8s-ui/components/ui/YamlEditor', () => ({
  YamlEditor: ({ value, onChange }: { value?: string; onChange?: (v: string) => void }) => {
    useEffect(() => {
      editorRef.onChange = onChange
      return () => {
        if (editorRef.onChange === onChange) editorRef.onChange = undefined
      }
    }, [onChange])
    return <div data-testid="yaml-editor" data-value={value ?? ''} />
  },
}))

const { WorkloadView } = await import('./WorkloadView')

function ConnectionBridge() {
  const { updateFromSSE } = useConnection()
  useEffect(() => {
    const update = (status: ConnectionState) => updateFromSSE(status)
    connectionRef.update = update
    return () => {
      if (connectionRef.update === update) connectionRef.update = undefined
    }
  }, [updateFromSSE])
  return null
}

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let host: HTMLDivElement
let root: Root
let client: QueryClient
let wasOnline: boolean
let originalApiBase: string

const makeConfigMap = (uid: string, cluster: string) => ({
  apiVersion: 'v1',
  kind: 'ConfigMap',
  metadata: { namespace: 'pr-yaml-draft', name: 'app-settings', uid },
  data: { cluster },
})

beforeEach(() => {
  editorRef.onChange = undefined
  connectionRef.update = undefined
  sessionStorage.clear()
  originalApiBase = getApiBase()
  setApiBase('/api')
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  wasOnline = onlineManager.isOnline()
  onlineManager.setOnline(false)
})

afterEach(async () => {
  await act(async () => root.unmount())
  host.remove()
  client.clear()
  setApiBase(originalApiBase)
  onlineManager.setOnline(wasOnline)
})

const renderWorkload = (expanded: boolean) =>
  act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ConnectionProvider>
          <ConnectionBridge />
          <ToastProvider>
            <DockProvider>
              <MemoryRouter initialEntries={['/workload/configmaps/pr-yaml-draft/app-settings?tab=yaml']}>
                <WorkloadView
                  kind="configmaps"
                  group=""
                  namespace="pr-yaml-draft"
                  name="app-settings"
                  expanded={expanded}
                  initialTab="yaml"
                  onBack={() => {}}
                />
              </MemoryRouter>
            </DockProvider>
          </ToastProvider>
        </ConnectionProvider>
      </QueryClientProvider>,
    )
  })

const setConnectionContext = async (context: string) => {
  await act(async () => {
    connectionRef.update?.({ state: context ? 'connected' : 'connecting', context })
    await new Promise((r) => setTimeout(r, 0))
  })
}

const click = async (label: RegExp) => {
  const button = [...host.querySelectorAll('button')].find((b) => label.test(b.textContent ?? ''))
  if (!button) throw new Error(`no button ${label} in ${host.textContent}`)
  await act(async () => {
    button.click()
    await new Promise((r) => setTimeout(r, 0))
  })
}

const editorValue = () =>
  host.querySelector('[data-testid="yaml-editor"]')?.getAttribute('data-value') ?? null

describe('WorkloadView YAML draft cluster scoping', () => {
  it('isolates drafts by apiBase in expanded and drawer views, and restores once connection context arrives', async () => {
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-hub-a', 'a'),
    })
    setApiBase('/c/cluster-a/api')
    await renderWorkload(true)
    await setConnectionContext('in-cluster')
    await click(/^Edit$/)
    await act(async () => {
      editorRef.onChange?.('apiVersion: v1\nkind: ConfigMap\ndata:\n  cluster: edited-hub-a\n')
    })

    // Same origin, same context ("in-cluster"), same UID, different Radar Hub apiBase -> clean in drawer view too.
    setApiBase('/c/cluster-b/api')
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-hub-a', 'b'),
    })
    await renderWorkload(false)
    expect(editorValue()).toBeNull()

    // Back on cluster A in drawer mode -> restores the same scoped draft with the notice.
    setApiBase('/c/cluster-a/api')
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-hub-a', 'a'),
    })
    await renderWorkload(false)
    expect(editorValue()).toContain('edited-hub-a')
    expect(host.querySelector('[role="status"]')?.textContent).toContain('Restored an unsaved draft')

    // Fresh mount on cluster A before connection context is known -> stays clean without dropping the draft.
    await act(async () => root.unmount())
    root = createRoot(host)
    setApiBase('/c/cluster-a/api')
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-hub-a', 'a'),
    })
    await renderWorkload(true)
    expect(editorValue()).toBeNull()

    // Once connection context arrives, the draft restores with the notice.
    await setConnectionContext('in-cluster')
    expect(editorValue()).toContain('edited-hub-a')
    expect(host.querySelector('[role="status"]')?.textContent).toContain('Restored an unsaved draft')
  })

  it('isolates a mounted editor by kubeconfig context alone (even with the same UID) and restores on return', async () => {
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-same', 'nonprod'),
    })
    await renderWorkload(true)
    await setConnectionContext('radar-test-nonprod')
    await click(/^Edit$/)
    await act(async () => {
      editorRef.onChange?.('apiVersion: v1\nkind: ConfigMap\ndata:\n  cluster: edited-nonprod\n')
    })

    await setConnectionContext('radar-test-management')
    expect(editorValue()).toBeNull()
    expect(host.textContent).not.toContain('Restored an unsaved draft')

    await setConnectionContext('radar-test-nonprod')
    expect(editorValue()).toContain('edited-nonprod')
    expect(host.querySelector('[role="status"]')?.textContent).toContain('Restored an unsaved draft')
  })

  it('keeps an in-progress edit when cluster-info resolves after the user starts typing', async () => {
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-nonprod', 'nonprod'),
    })
    await renderWorkload(true)
    await setConnectionContext('radar-test-nonprod')

    // User clicks Edit and types while /cluster-info has not resolved yet.
    expect(client.getQueryData(['cluster-info'])).toBeUndefined()
    await click(/^Edit$/)
    await act(async () => {
      editorRef.onChange?.('apiVersion: v1\nkind: ConfigMap\ndata:\n  cluster: typed-before-cluster-info\n')
    })

    // Late cluster-info arrival must not remount the editor or discard typed text.
    await act(async () => {
      client.setQueryData(['cluster-info'], { context: 'radar-test-nonprod' })
      await new Promise((r) => setTimeout(r, 0))
    })
    expect(editorValue()).toContain('typed-before-cluster-info')
    expect(host.querySelector('[role="status"]')).toBeNull()
  })
})
