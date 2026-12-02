// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { CommitPill } from './CommitPill'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const SHA = '8d2a797' + '0'.repeat(33)
const REPO = 'https://github.com/acme/api'

describe('CommitPill', () => {
  it('links a verified commit to its commit page, with no external-link arrow', () => {
    const html = renderToStaticMarkup(<CommitPill revision={SHA} repository={REPO} />)
    expect(html).toContain(`href="${REPO}/commit/${SHA}"`)
    expect(html).toContain('data-commit-pill="verified"')
    expect(html).toContain('>8d2a797<')
    expect(html).toContain('rounded-full')
    expect(html).not.toContain('lucide-external-link')
    expect(html).not.toContain('unverified')
  })

  it('shows a verified commit without a forge URL as an unlinked pill', () => {
    const html = renderToStaticMarkup(<CommitPill revision={SHA} />)
    expect(html).not.toContain('<a ')
    expect(html).toContain('>8d2a797<')
  })

  it('draws an unverified commit dashed and muted, with an "unverified" suffix and no link', () => {
    const html = renderToStaticMarkup(<CommitPill revision="3bddd44" repository={REPO} variant="unverified" />)
    expect(html).not.toContain('<a ')
    expect(html).toContain('border-dashed')
    expect(html).toContain('text-theme-text-secondary')
    expect(html).toContain('>unverified<')
    // Read and copied as "3bddd44 unverified", not one word.
    expect(html).toMatch(/>3bddd44<\/span> <span[^>]*>unverified</)
  })

  it('draws a suspect commit dashed and unlinked, keeping the warning glyph and tooltip', () => {
    const html = renderToStaticMarkup(<CommitPill revision={SHA} repository={REPO} variant="suspect" />)
    expect(html).toContain('data-commit-pill="suspect"')
    expect(html).toContain('border-dashed')
    expect(html).toContain('border-warning-text/50')
    expect(html).toContain('text-warning-text')
    expect(html).toContain('>8d2a797<')
    expect(html).not.toContain('<a ')
    expect(html).not.toContain('href=')
    expect(html).toContain('tabindex="0"')

    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    vi.useFakeTimers()
    try {
      act(() => {
        root.render(<CommitPill revision={SHA} repository={REPO} variant="suspect" />)
      })
      const pill = host.querySelector<HTMLElement>('[data-commit-pill="suspect"]')
      expect(pill).not.toBeNull()
      expect(pill?.tagName).toBe('SPAN')
      act(() => pill!.focus())
      act(() => { vi.advanceTimersByTime(350) })
      expect(document.body.querySelector('[role="tooltip"]')?.textContent).toBe(`${SHA} (may come from the base image)`)
    } finally {
      act(() => root.unmount())
      host.remove()
      vi.useRealTimers()
    }
  })

  it('leaves a verified commit unlinked when the caller says so', () => {
    const html = renderToStaticMarkup(<CommitPill revision={SHA} repository={REPO} noLink />)
    expect(html).not.toContain('<a ')
    expect(html).toContain('data-commit-pill="verified"')
    expect(html).toContain('>8d2a797<')
  })
})
