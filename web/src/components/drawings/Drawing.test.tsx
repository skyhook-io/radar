// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Drawing, TONE_COLOR } from './Drawing'
import { CARD_DRAWINGS } from './cardDrawings'
import { PAGE_DRAWINGS } from './pageDrawings'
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
    expect(host.querySelector('feDropShadow')).toBeNull()
    expect(host.querySelectorAll('.vsh-fill')).toHaveLength(2)

    const btn = host.querySelector('button') as HTMLButtonElement
    await act(async () => {
      btn.click()
      await Promise.resolve()
    })

    const lightSvg = host.querySelector('svg')
    expect(host.querySelectorAll('svg').length).toBe(1)
    expect(lightSvg?.classList.contains('drawing-two-ink')).toBe(true)
    expect(host.querySelector('feDropShadow')).toBeNull()
    expect(host.querySelector('.vsh-fill')).toBeNull()
    expect(host.querySelector('g.lay-c')).not.toBeNull()
    expect(host.querySelector('g.lay-i')).not.toBeNull()
  })

  it('interleaves pure-vector shadows only for raised paper shapes and preserves existing transforms', () => {
    localStorage.setItem('radar-theme', 'dark')
    document.documentElement.classList.add('dark')
    const styleEl = document.createElement('style')
    styleEl.textContent = readFileSync(resolve(__dirname, 'drawings.css'), 'utf8')
    document.head.appendChild(styleEl)
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    try {
      act(() => {
        root!.render(
          <ThemeProvider>
            <Drawing
              drawing={
                <>
                  <path className="shk" d="M0 0L10 10" />
                  <path className="shk hands" d="M0 0L10 10" />
                  <path className="shk arm" d="M0 0L10 10" />
                  <path className="kd legs" d="M0 0L10 10" />
                  <path className="kd karc" d="M0 0L10 10" />
                  <path className="kd" d="M0 0L10 10" />
                  <path className="dt" d="M0 0L10 10" />
                  <circle className="led" cx="5" cy="5" r="2" />
                  <rect className="b2" width="10" height="10" />
                  <circle className="k2" cx="5" cy="5" r="3" />
                  <circle className="hole" cx="5" cy="5" r="2" />
                  <rect id="body" className="b" transform="rotate(10)" width="10" height="10" />
                </>
              }
              tone="info"
            />
          </ThemeProvider>,
        )
      })

      const children = Array.from(host.querySelector('svg')!.children)
      expect(children.map((el) => el.getAttribute('class'))).toEqual([
        'vsh-stroke-6', 'shk',
        'vsh-stroke-6', 'shk hands',
        'vsh-stroke-4', 'shk arm',
        'vsh-stroke-4', 'kd legs',
        'vsh-stroke-4', 'kd karc',
        'kd',
        'dt',
        'led',
        'vsh-fill', 'b2',
        'vsh-fill', 'k2',
        'vsh-fill', 'hole',
        'vsh-fill', 'b',
      ])

      const stroke6Style = getComputedStyle(children[0])
      expect(stroke6Style.fill).toBe('none')
      expect(stroke6Style.strokeWidth).toBe('6')

      const stroke4Style = getComputedStyle(children[4])
      expect(stroke4Style.fill).toBe('none')
      expect(stroke4Style.strokeWidth).toBe('4')

      const fillStyle = getComputedStyle(children[13])
      expect(fillStyle.stroke).toBe('none')
      expect(fillStyle.fillOpacity).toBe('0.36')

      const bodyShadow = children[children.length - 2]
      const bodyFg = children[children.length - 1]
      expect(bodyShadow.getAttribute('transform')).toBe('translate(0.8 1.8) rotate(10)')
      expect(bodyShadow.getAttribute('id')).toBeNull()
      expect(bodyFg.getAttribute('id')).toBe('body')
    } finally {
      styleEl.remove()
    }
  })

  it('renders all card and page drawings in dark mode with zero SVG filters and matched shadows', () => {
    localStorage.setItem('radar-theme', 'dark')
    document.documentElement.classList.add('dark')
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    const allDrawings = [...Object.entries(CARD_DRAWINGS), ...Object.entries(PAGE_DRAWINGS)]
    act(() => {
      root!.render(
        <ThemeProvider>
          {allDrawings.map(([id, el], idx) => (
            <Drawing key={`${id}-${idx}`} drawing={el} tone="info" />
          ))}
        </ThemeProvider>,
      )
    })

    expect(host.querySelectorAll('svg')).toHaveLength(allDrawings.length)
    expect(host.querySelectorAll('filter, feDropShadow')).toHaveLength(0)
    expect(host.querySelectorAll('.vsh-fill, .vsh-stroke-4, .vsh-stroke-6').length).toBeGreaterThan(200)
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
