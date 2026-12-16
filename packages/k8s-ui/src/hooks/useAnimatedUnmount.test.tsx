// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { useAnimatedUnmount } from './useAnimatedUnmount'

// A view rendered from isOpen (a drawer's active layer) must see itself closed in
// the same render its caller hides it, before any effect runs: a drawer link that
// opens another page closes the drawer, and a still-active drawer's tab fallback
// would rewrite that page's ?tab=logs.
it('reports closed in the same render the caller hides it', () => {
  vi.useFakeTimers()
  const seen: { visible: boolean; isOpen: boolean }[] = []
  const Probe = ({ visible }: { visible: boolean }) => {
    const { isOpen } = useAnimatedUnmount(visible, 0)
    seen.push({ visible, isOpen })
    return null
  }
  const host = document.createElement('div')
  const root = createRoot(host)
  act(() => root.render(<Probe visible />))
  act(() => { vi.runAllTimers() })
  expect(seen.at(-1)).toEqual({ visible: true, isOpen: true })
  seen.length = 0
  act(() => root.render(<Probe visible={false} />))
  expect(seen.filter((r) => !r.visible).every((r) => r.isOpen === false)).toBe(true)
  act(() => root.unmount())
  vi.useRealTimers()
})
