// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const state = vi.hoisted(() => ({
  throwPostgres: false,
  recordedEvents: [] as { type: string; name: string }[],
}))

vi.mock('../workspace/useWorkspaceNavigate', () => ({ useWorkspaceNavigate: () => () => {} }))
vi.mock('../../api/usage-data', () => ({
  recordUsageEvent: (event: { type: string; name: string }) => {
    state.recordedEvents.push(event)
  },
}))
vi.mock('./PostgresCardContent', () => ({
  PostgresCardContent: ({ namespaces }: { namespaces: string[] }) => {
    if (state.throwPostgres) throw new Error('unexpected render failure')
    return <div data-testid="postgres-content">postgres:{namespaces.join(',')}</div>
  },
}))
vi.mock('./BackupsCardContent', () => ({
  BackupsCardContent: () => <div data-testid="backups-content">backups-loaded</div>,
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let host: HTMLDivElement
let root: Root

beforeEach(() => {
  state.throwPostgres = false
  state.recordedEvents = []
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})

afterEach(() => {
  act(() => root.unmount())
  host.remove()
})

describe('Lazy platform-service Home cards', () => {
  it('mounts PostgresCardContent only after CNPG CRDs are discovered', async () => {
    const { PostgresCard } = await import('./homeStatusCards')
    await act(async () => {
      root.render(<PostgresCard namespaces={['db']} apiResources={[]} />)
    })
    expect(host.innerHTML).toBe('')

    await act(async () => {
      root.render(<PostgresCard namespaces={['db']} apiResources={[{ group: 'postgresql.cnpg.io', name: 'clusters' }] as never} />)
    })
    expect(host.textContent).toContain('postgres:db')
  })

  it('mounts BackupsCardContent only after Velero CRDs are discovered', async () => {
    const { BackupsCard } = await import('./homeStatusCards')
    await act(async () => {
      root.render(<BackupsCard apiResources={[]} />)
    })
    expect(host.innerHTML).toBe('')

    await act(async () => {
      root.render(<BackupsCard apiResources={[{ group: 'velero.io', name: 'backups' }] as never} />)
    })
    expect(host.textContent).toContain('backups-loaded')
  })

  it('recovers from render exceptions on Try Again and resetKey change without blaming the cluster read', async () => {
    const { PostgresCard } = await import('./homeStatusCards')
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      state.throwPostgres = true
      await act(async () => {
        root.render(<PostgresCard namespaces={['db']} apiResources={[{ group: 'postgresql.cnpg.io', name: 'clusters' }] as never} />)
      })
      expect(host.textContent).toContain('Something went wrong')
      expect(host.textContent).not.toContain("Couldn't check")
      expect(host.querySelector('button button')).toBeNull()
      expect(state.recordedEvents).toContainEqual({ type: 'ui', name: 'ui_error:Home' })

      // Ordinary render exceptions clear when scope changes.
      state.throwPostgres = false
      await act(async () => {
        root.render(<PostgresCard namespaces={['other']} apiResources={[{ group: 'postgresql.cnpg.io', name: 'clusters' }] as never} />)
      })
      expect(host.textContent).toContain('postgres:other')

      // And also recover via the explicit Try Again button.
      state.throwPostgres = true
      await act(async () => {
        root.render(<PostgresCard namespaces={['retry']} apiResources={[{ group: 'postgresql.cnpg.io', name: 'clusters' }] as never} />)
      })
      expect(host.textContent).toContain('Something went wrong')
      expect(host.querySelector('button button')).toBeNull()
      state.throwPostgres = false
      const retryBtn = [...host.querySelectorAll('button')].find((b) => b.textContent === 'Try Again')
      expect(retryBtn).toBeDefined()
      await act(async () => {
        retryBtn!.click()
      })
      expect(host.textContent).toContain('postgres:retry')
    } finally {
      errSpy.mockRestore()
    }
  })

  it('offers Reload without nested buttons when a lazy platform card dynamic import rejects', async () => {
    vi.resetModules()
    vi.doMock('./BackupsCardContent', () => {
      throw new SyntaxError('Unexpected token in lazy chunk')
    })
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      const { BackupsCard } = await import('./homeStatusCards')
      await act(async () => {
        root.render(<BackupsCard apiResources={[{ group: 'velero.io', name: 'backups' }] as never} />)
      })
      expect(host.textContent).toContain('Reload required')
      expect(host.textContent).toContain('failed to load')
      expect(host.querySelector('button button')).toBeNull()
      expect(state.recordedEvents).toContainEqual({ type: 'ui', name: 'ui_error:Home' })
      const reloadBtn = [...host.querySelectorAll('button')].find((b) => b.textContent === 'Reload')
      expect(reloadBtn).toBeDefined()

      // Dynamic-import rejections stay latched across resetKey changes because
      // React.lazy caches the rejected promise until page reload.
      await act(async () => {
        root.render(
          <BackupsCard
            apiResources={[
              { group: 'velero.io', name: 'backups' },
              { group: 'velero.io', name: 'schedules' },
            ] as never}
          />,
        )
      })
      expect(host.textContent).toContain('Reload required')
      expect(host.querySelector('button button')).toBeNull()
    } finally {
      vi.doMock('./BackupsCardContent', () => ({
        BackupsCardContent: () => <div data-testid="backups-content">backups-loaded</div>,
      }))
      vi.resetModules()
      errSpy.mockRestore()
    }
  })
})
