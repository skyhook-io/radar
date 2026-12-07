// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, SVELTOS_CONFIG_GROUP, ToastProvider } from '@skyhook-io/k8s-ui'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import * as sveltosApi from '../../api/sveltos'
import { WorkloadView } from './WorkloadView'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const CLUSTER_PROFILE = {
  apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
  kind: 'ClusterProfile',
  metadata: { name: 'podinfo', uid: 'uid-cp-1' },
  spec: { syncMode: 'Continuous' },
}

describe('WorkloadView Sveltos profile delivery error state', () => {
  let host: HTMLDivElement
  let root: ReturnType<typeof createRoot>
  let client: QueryClient
  let wasOnline: boolean
  let detailSpy: ReturnType<typeof vi.spyOn>

  beforeEach(() => {
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(['resource', 'clusterprofiles', '', 'podinfo', SVELTOS_CONFIG_GROUP], {
      resource: CLUSTER_PROFILE,
      sveltos: {
        profile: {
          matchingCount: 2,
          syncMode: 'Continuous',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          specSummary: {},
        },
      },
    })
    wasOnline = onlineManager.isOnline()
    onlineManager.setOnline(false)
    detailSpy = vi.spyOn(sveltosApi, 'useSveltosProfileDetail')
  })

  afterEach(() => {
    act(() => root.unmount())
    host.remove()
    detailSpy.mockRestore()
    client.clear()
    onlineManager.setOnline(wasOnline)
  })

  it('shows a muted load-error note when the first delivery fetch fails without cached data', async () => {
    detailSpy.mockReturnValue({
      data: undefined,
      isError: true,
      error: new Error('503 service unavailable'),
      isLoading: false,
      isFetching: false,
      support: 'supported',
      upgrade: undefined,
    } as unknown as ReturnType<typeof sveltosApi.useSveltosProfileDetail>)

    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <ToastProvider>
            <DockProvider>
              <MemoryRouter initialEntries={['/resources/clusterprofiles']}>
                <WorkloadView
                  kind="clusterprofiles"
                  group={SVELTOS_CONFIG_GROUP}
                  namespace=""
                  name="podinfo"
                  expanded={false}
                  onBack={() => {}}
                />
              </MemoryRouter>
            </DockProvider>
          </ToastProvider>
        </QueryClientProvider>,
      )
    })

    expect(host.textContent).toContain('Matching clusters')
    expect(host.textContent).toContain("Couldn't load delivery for this profile")
  })
})
