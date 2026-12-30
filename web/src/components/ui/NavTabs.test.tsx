// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavTab, NavTabs, type NavTabLinkProps } from './NavTabs'
import { CostViewTabs } from '../cost/CostViewTabs'
import { NavCustomizationProvider } from '../../context/NavCustomization'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let container: HTMLDivElement
let root: Root
beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})
afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

function Where() {
  const { pathname, search } = useLocation()
  return <output>{pathname + search}</output>
}

function render(ui: React.ReactNode, entry = '/a', basename?: string) {
  act(() => {
    root.render(
      <MemoryRouter initialEntries={[basename ? `${basename}${entry}` : entry]} basename={basename}>
        <Routes>
          <Route path="*" element={<>{ui}<Where /></>} />
        </Routes>
      </MemoryRouter>,
    )
  })
}

const links = () => [...container.querySelectorAll('a')]

describe('NavTabs', () => {
  it('renders navigation links, not an ARIA tab widget', () => {
    render(
      <NavTabs label="Views">
        <NavTab to="/a" active>A</NavTab>
        <NavTab to="/b" active={false}>B</NavTab>
      </NavTabs>,
    )
    const nav = container.querySelector('nav')!
    expect(nav.getAttribute('aria-label')).toBe('Views')
    expect(nav.className).toBe('flex items-center gap-1 border-b border-theme-border')
    expect(container.querySelector('[role="tab"], [role="tablist"], [aria-selected]')).toBeNull()
    const [a, b] = links()
    expect(a.getAttribute('href')).toBe('/a')
    expect(a.getAttribute('aria-current')).toBe('page')
    expect(b.hasAttribute('aria-current')).toBe(false)
  })

  it('marks only the current section with the accent underline and primary text', () => {
    render(
      <NavTabs label="Views">
        <NavTab to="/a" active>A</NavTab>
        <NavTab to="/b" active={false}>B</NavTab>
      </NavTabs>,
    )
    const [a, b] = links()
    const underline = 'absolute inset-x-2 bottom-0 h-0.5 rounded-full bg-accent'
    expect(a.querySelector('span[aria-hidden]')?.className).toBe(underline)
    expect(b.querySelector('span[aria-hidden]')).toBeNull()
    expect(a.className).toContain('text-theme-text-primary')
    expect(b.className).toContain('text-theme-text-tertiary')
    expect(b.className).toContain('hover:text-theme-text-secondary')
    expect(a.textContent).toBe('A')
  })

  it('appends caller classes to the strip', () => {
    render(<NavTabs label="Views" className="bg-theme-surface/60 px-5"><NavTab to="/a" active>A</NavTab></NavTabs>)
    expect(container.querySelector('nav')!.className).toBe('flex items-center gap-1 border-b border-theme-border bg-theme-surface/60 px-5')
  })

  it('navigates inside the router basename on click', () => {
    render(
      <NavTabs label="Views">
        <NavTab to="/a" active>A</NavTab>
        <NavTab to={{ pathname: '/b', search: 'namespaces=shop' }} active={false}>B</NavTab>
      </NavTabs>,
      '/a',
      '/c/test',
    )
    const b = links()[1]
    expect(b.getAttribute('href')).toBe('/c/test/b?namespaces=shop')
    act(() => b.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 })))
    expect(container.querySelector('output')!.textContent).toBe('/b?namespaces=shop')
  })

  it('hands a custom link the same class, aria-current and underline', () => {
    const Custom = (props: NavTabLinkProps) => <a href="https://fleet.example/x" data-custom {...props} />
    render(
      <NavTabs label="Views">
        <NavTab to="/a" active={false}>A</NavTab>
        <NavTab link={Custom} active>X</NavTab>
      </NavTabs>,
    )
    const [a, x] = links()
    expect(x.hasAttribute('data-custom')).toBe(true)
    expect(x.getAttribute('href')).toBe('https://fleet.example/x')
    expect(x.getAttribute('aria-current')).toBe('page')
    expect(x.className).toBe(a.className.replace('text-theme-text-tertiary hover:text-theme-text-secondary', 'text-theme-text-primary'))
    expect(x.querySelector('span[aria-hidden]')).not.toBeNull()
  })

  it('preserves CostViewTabs RightsizingScanLink host handoff on plain click and native href on modified click', () => {
    const onHostNavigate = vi.fn()
    render(
      <NavCustomizationProvider value={{
        fleetTakeoverHref: (target, search) => (target === 'rightsizing' ? `/fleet/rightsizing${search}` : undefined),
        onHostNavigate,
      }}>
        <CostViewTabs />
      </NavCustomizationProvider>,
      '/cost?namespaces=shop',
      '/c/test',
    )
    const [overview, rightsizing] = links()
    expect(overview.getAttribute('href')).toBe('/c/test/cost?namespaces=shop')
    expect(overview.getAttribute('aria-current')).toBe('page')
    expect(rightsizing.getAttribute('href')).toBe('/fleet/rightsizing?namespaces=shop')

    const plainClick = new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 })
    act(() => { rightsizing.dispatchEvent(plainClick) })
    expect(plainClick.defaultPrevented).toBe(true)
    expect(onHostNavigate).toHaveBeenCalledWith('/fleet/rightsizing?namespaces=shop')

    onHostNavigate.mockClear()
    let linkHandledModClick = false
    const preventJsdomNav = (event: MouseEvent) => {
      linkHandledModClick = event.defaultPrevented
      event.preventDefault()
    }
    container.addEventListener('click', preventJsdomNav)
    const modClick = new MouseEvent('click', { bubbles: true, cancelable: true, button: 0, metaKey: true })
    act(() => { rightsizing.dispatchEvent(modClick) })
    container.removeEventListener('click', preventJsdomNav)
    expect(linkHandledModClick).toBe(false)
    expect(onHostNavigate).not.toHaveBeenCalled()
  })
})
