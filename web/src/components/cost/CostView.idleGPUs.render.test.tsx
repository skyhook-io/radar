import { expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'

const query = (data: unknown) => ({ data, isLoading: false, isFetching: false, dataUpdatedAt: 0, error: null, refetch: vi.fn() })

vi.mock('../../api/client', async (importActual) => ({
  ...(await importActual<typeof import('../../api/client')>()),
  useOpenCostSummary: () => query({ available: false, reason: 'no_metrics', currency: 'USD' }),
  useOpenCostNodes: () => query(undefined),
  useClusterInfo: () => query(undefined),
}))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('./CostConnectionAction', () => ({ CostConnectionAction: ({ children }: { children?: React.ReactNode }) => <>{children}</> }))
vi.mock('./IdleGPUCostCard', () => ({ IdleGPUCostCard: () => <div data-idle-gpus-card>idle-gpus</div> }))

const { CostView } = await import('./CostView')

// The idle-GPU figure reads the GPU advisory, not workload allocation, so a
// cost summary without data must not take it (or its setup hint) away.
it('keeps the idle-GPU figure when workload cost is unavailable', () => {
  const html = renderToStaticMarkup(
    <MemoryRouter initialEntries={['/cost']}>
      <CostView onBack={() => {}} namespaces={[]} />
    </MemoryRouter>,
  )
  expect(html).toContain('data-idle-gpus-card')
})
