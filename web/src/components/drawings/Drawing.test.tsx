// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Drawing, TONE_COLOR } from './Drawing'
import { ThemeProvider, useTheme } from '../../context/ThemeContext'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('../../api/preferences', () => ({
  loadPreferences: () => Promise.resolve(null),
  persistPreferences: () => Promise.resolve(),
}))

function ToggleButton() {
  const { toggleTheme } = useTheme()
  return <button type="button" onClick={toggleTheme}>toggle</button>
}

describe('Drawing theme mounting', () => {
  let host: HTMLDivElement | null = null
  let root: Root | null = null
  let origMatchMedia: typeof window.matchMedia | undefined

  beforeEach(() => {
    origMatchMedia = window.matchMedia
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: vi.fn(),
    }))
  })

  afterEach(() => {
    if (origMatchMedia === undefined) {
      delete (window as { matchMedia?: typeof window.matchMedia }).matchMedia
    } else {
      window.matchMedia = origMatchMedia
    }
    if (root) {
      act(() => { root!.unmount() })
      root = null
    }
    if (host) {
      host.remove()
      host = null
    }
    document.documentElement.classList.remove('dark')
    localStorage.clear()
  })

  it('mounts only the active theme SVG with matching CSS layers and tone variables', async () => {
    localStorage.setItem('radar-theme', 'dark')
    document.documentElement.classList.add('dark')
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    act(() => {
      root!.render(
        <ThemeProvider>
          <Drawing drawing={<><rect className="b" width="10" height="10" /><circle className="k" cx="5" cy="5" r="3" /></>} tone="ok" />
          <ToggleButton />
        </ThemeProvider>,
      )
    })

    const darkSvg = host.querySelector('svg')
    expect(host.querySelectorAll('svg').length).toBe(1)
    expect(darkSvg?.classList.contains('drawing-paper')).toBe(true)
    expect(darkSvg?.style.getPropertyValue('--c')).toBe(TONE_COLOR.ok)
    expect(TONE_COLOR).toEqual({
      ok: 'var(--color-success)',
      info: 'var(--color-info)',
      warn: 'var(--color-warning)',
      alert: 'var(--color-alert)',
      crit: 'var(--color-error)',
      quiet: 'var(--text-tertiary)',
    })
    expect(host.querySelector('feDropShadow')).not.toBeNull()

    const btn = host.querySelector('button') as HTMLButtonElement
    await act(async () => {
      btn.click()
      await Promise.resolve()
    })

    const lightSvg = host.querySelector('svg')
    expect(host.querySelectorAll('svg').length).toBe(1)
    expect(lightSvg?.classList.contains('drawing-two-ink')).toBe(true)
    expect(host.querySelector('feDropShadow')).toBeNull()
    expect(host.querySelector('g.lay-c')).not.toBeNull()
    expect(host.querySelector('g.lay-i')).not.toBeNull()
  })

  it('reacts live when an embedding host toggles html.dark directly', async () => {
    localStorage.setItem('radar-theme', 'light')
    document.documentElement.classList.remove('dark')
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    act(() => {
      root!.render(
        <ThemeProvider>
          <Drawing drawing={<rect className="b" width="10" height="10" />} tone="alert" />
        </ThemeProvider>,
      )
    })

    expect(host.querySelector('svg')?.classList.contains('drawing-two-ink')).toBe(true)

    await act(async () => {
      document.documentElement.classList.add('dark')
      await Promise.resolve()
    })

    expect(host.querySelectorAll('svg').length).toBe(1)
    expect(host.querySelector('svg')?.classList.contains('drawing-paper')).toBe(true)
  })
})
