// @vitest-environment jsdom
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const state = vi.hoisted(() => ({
  authMe: undefined as
    | {
        authEnabled: boolean
        authMode?: string
        username?: string
        displayName?: string
        groups?: string[]
      }
    | undefined,
}))

vi.mock('../api/client', () => ({
  useAuthMe: () => ({ data: state.authMe }),
}))
vi.mock('@tanstack/react-query', () => ({
  useQueryClient: () => ({ clear: vi.fn() }),
}))
vi.mock('./ui/Tooltip', () => ({
  Tooltip: ({
    children,
    content,
  }: {
    children: ReactNode
    content: ReactNode
  }) => (
    <>
      {children}
      <span data-tooltip>{content}</span>
    </>
  ),
}))

import { UserMenu } from './UserMenu'

describe('UserMenu display name', () => {
  beforeEach(() => {
    state.authMe = {
      authEnabled: true,
      authMode: 'oidc',
      username: '8f14e45f-ea4b-4f0e-9a4c-3b2b7f6a1c2d',
      displayName: 'Alice Example',
      groups: ['platform'],
    }
  })

  it('shows the configured display name instead of the Kubernetes username', () => {
    const html = renderToStaticMarkup(<UserMenu variant="rail" pinned />)
    expect(html).toContain('Alice Example')
    expect(html).toContain('AE')
    expect(html).not.toContain(state.authMe!.username)
  })

  it('keeps the full explicit display name in the rail when it contains @', () => {
    state.authMe = { ...state.authMe!, displayName: 'alice@corp.example' }
    const html = renderToStaticMarkup(<UserMenu variant="rail" pinned />)
    expect(html).toContain(
      '<span class="pr-3 truncate">alice@corp.example</span>',
    )
  })

  it('falls back to the username when no display name is present', () => {
    state.authMe = { ...state.authMe!, displayName: undefined }
    const html = renderToStaticMarkup(<UserMenu variant="rail" pinned />)
    expect(html).toContain('8f14e45f')
    expect(html).not.toContain('undefined')
  })

  it('treats a whitespace-only display name as absent', () => {
    state.authMe = { ...state.authMe!, displayName: '   ' }
    const html = renderToStaticMarkup(<UserMenu variant="rail" pinned />)
    expect(html).toContain('8f14e45f')
    expect(html).not.toContain('>   <')
  })
})
