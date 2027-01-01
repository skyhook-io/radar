// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { expect, it, vi } from 'vitest'

const audit = vi.hoisted(() => ({ data: undefined as unknown }))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useAudit: () => ({ data: audit.data, isLoading: false, error: null, refetch: () => {} }),
  useAuditSettings: () => ({ data: undefined }),
  useUpdateAuditSettings: () => ({ mutate: () => {} }),
  useCloudRole: () => ({ canAtLeast: () => true }),
}))

vi.mock('../../context/ConnectionContext', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../context/ConnectionContext')>()),
  useConnection: () => ({ connection: { state: 'connected' } }),
}))

const { AuditView } = await import('./AuditView')

for (const [missingInputs, onlyProtectedSecretsUnread, warns] of [
  [['secrets'], true, false],
  [['secrets', 'pods'], true, true],
  [['secrets'], undefined, true],
] as const) {
  it(`${warns ? 'warns' : 'doesn’t warn'} with ${missingInputs.join(', ')} missing${onlyProtectedSecretsUnread ? ', Secrets only in Radar’s own namespace' : ''}`, () => {
    audit.data = { missingInputs, onlyProtectedSecretsUnread, findings: [], checks: {}, summary: { passing: 4, warning: 0, danger: 0, categories: {} } }
    const html = renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}><MemoryRouter><AuditView namespaces={[]} onNavigateToResource={() => {}} /></MemoryRouter></QueryClientProvider>)
    expect(html.includes('Some checks could not run')).toBe(warns)
    expect(html.includes('Every audited resource passed')).toBe(!warns)
  })
}
