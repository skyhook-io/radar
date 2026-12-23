// @vitest-environment jsdom
import { renderToString } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, ToastProvider } from '@skyhook-io/k8s-ui'
import { expect, it, vi } from 'vitest'
import * as api from '../../api/client'
import { WorkloadView, WorkloadViewRoute } from './WorkloadView'

it.each([
  ['full-page route', undefined, true],
  ['active drawer layer', true, true],
  ['prewarm or outgoing drawer layer', false, false],
] as const)('sets ownership polling for the %s', (_, active, expected) => {
  const client = new QueryClient()
  const hook = vi.spyOn(api, 'useResourceWithRelationships')
  try {
    renderToString(
      <QueryClientProvider client={client}>
        <ToastProvider><DockProvider>
          <MemoryRouter initialEntries={['/workload/configmaps/shop/settings']}>
            {active === undefined
              ? <WorkloadViewRoute />
              : <WorkloadView kind="configmaps" namespace="shop" name="settings" group="" onBack={() => {}} active={active} />}
          </MemoryRouter>
        </DockProvider></ToastProvider>
      </QueryClientProvider>,
    )
    expect(hook).toHaveBeenCalledWith('configmaps', 'shop', 'settings', '', { pollPendingOwnership: expected })
  } finally {
    hook.mockRestore()
    client.clear()
  }
})

it.each([
  ['an open HPA', {}, 15_000],
  ['an HPA opened without its group', { group: '' }, 15_000],
  ['the YAML view', { initialTab: 'yaml' }, undefined],
  ['a hidden drawer layer', { active: false }, undefined],
  ['a custom resource of the same name', { group: 'example.com' }, undefined],
  ['another kind', { kind: 'configmaps', group: '' }, undefined],
] as const)('sets the re-read interval for %s', (_, props, expected) => {
  const client = new QueryClient()
  const hook = vi.spyOn(api, 'useResourceWithRelationships')
  try {
    renderToString(
      <QueryClientProvider client={client}>
        <ToastProvider><DockProvider>
          <MemoryRouter>
            <WorkloadView kind="horizontalpodautoscalers" group="autoscaling" namespace="shop" name="web" expanded={false} onBack={() => {}} {...props} />
          </MemoryRouter>
        </DockProvider></ToastProvider>
      </QueryClientProvider>,
    )
    expect(hook.mock.calls[0][4]?.refetchInterval).toBe(expected)
  } finally {
    hook.mockRestore()
    client.clear()
  }
})
