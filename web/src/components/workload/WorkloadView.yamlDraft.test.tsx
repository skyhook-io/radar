// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, ToastProvider } from '@skyhook-io/k8s-ui'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { getApiBase, setApiBase } from '../../api/config'

let latestOnChange: ((v: string) => void) | undefined

vi.mock('@skyhook-io/k8s-ui/components/ui/YamlEditor', () => ({
  YamlEditor: ({ value, onChange }: { value?: string; onChange?: (v: string) => void }) => {
    latestOnChange = onChange
    return <div data-testid="yaml-editor" data-value={value ?? ''} />
  },
}))

const { WorkloadView } = await import('./WorkloadView')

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
  latestOnChange = undefined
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
      </QueryClientProvider>,
    )
  })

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
  it('isolates drafts by apiBase and kubeconfig context in both expanded and drawer views, and restores once cluster-info loads', async () => {
    client.setQueryData(['cluster-info'], { context: 'in-cluster' })
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-hub-a', 'a'),
    })
    setApiBase('/c/cluster-a/api')
    await renderWorkload(true)
    await click(/^Edit$/)
    await act(async () => {
      latestOnChange?.('apiVersion: v1\nkind: ConfigMap\ndata:\n  cluster: edited-hub-a\n')
    })

    // Same origin, same context name ("in-cluster"), different Radar Hub apiBase -> clean in drawer view too.
    setApiBase('/c/cluster-b/api')
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-hub-a', 'b'),
    })
    await renderWorkload(false)
    expect(editorValue()).toBeNull()

    // Back on cluster A, but cluster-info has not arrived yet -> stays clean without dropping the draft.
    await act(async () => root.unmount())
    root = createRoot(host)
    setApiBase('/c/cluster-a/api')
    client.removeQueries({ queryKey: ['cluster-info'] })
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-hub-a', 'a'),
    })
    await renderWorkload(true)
    expect(editorValue()).toBeNull()

    // Once cluster-info resolves, the draft restores with the notice.
    await act(async () => {
      client.setQueryData(['cluster-info'], { context: 'in-cluster' })
      await new Promise((r) => setTimeout(r, 0))
    })
    expect(editorValue()).toContain('edited-hub-a')
    expect(host.querySelector('[role="status"]')?.textContent).toContain('Restored unsaved draft')
  })

  it('resets a mounted editor cleanly when the active context switches and restores on return', async () => {
    client.setQueryData(['cluster-info'], { context: 'radar-test-nonprod' })
    client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
      resource: makeConfigMap('uid-nonprod', 'nonprod'),
    })
    await renderWorkload(true)
    await click(/^Edit$/)
    await act(async () => {
      latestOnChange?.('apiVersion: v1\nkind: ConfigMap\ndata:\n  cluster: edited-nonprod\n')
    })

    await act(async () => {
      client.setQueryData(['cluster-info'], { context: 'radar-test-management' })
      client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
        resource: makeConfigMap('uid-management', 'management'),
      })
      await new Promise((r) => setTimeout(r, 0))
    })
    expect(editorValue()).toBeNull()
    expect(host.textContent).not.toContain('Restored unsaved draft')

    await act(async () => {
      client.setQueryData(['cluster-info'], { context: 'radar-test-nonprod' })
      client.setQueryData(['resource', 'configmaps', 'pr-yaml-draft', 'app-settings', ''], {
        resource: makeConfigMap('uid-nonprod', 'nonprod'),
      })
      await new Promise((r) => setTimeout(r, 0))
    })
    expect(editorValue()).toContain('edited-nonprod')
    expect(host.querySelector('[role="status"]')?.textContent).toContain('Restored unsaved draft')
  })
})
