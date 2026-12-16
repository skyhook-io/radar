// @vitest-environment jsdom
import { createRoot } from 'react-dom/client'
import { act } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { WorkloadView } from './WorkloadView'

vi.mock('../shared/ResourceRendererDispatch', async (original) => ({
  ...await original<typeof import('../shared/ResourceRendererDispatch')>(),
  ResourceRendererDispatch: () => <div />,
}))

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const backup = { apiVersion: 'velero.io/v1', kind: 'Backup', metadata: { name: 'live-partial', namespace: 'velero' }, status: { phase: 'PartiallyFailed' } }
let container: HTMLDivElement | null = null

afterEach(() => {
  container?.remove()
  container = null
})

function render(props: Partial<React.ComponentProps<typeof WorkloadView>>) {
  container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  act(() => {
    root.render(
      <WorkloadView
        kind="backups" group="velero.io" namespace="velero" name="live-partial" resource={backup}
        onBack={() => {}} activeTab="overview" expanded
        titlePrefix={<nav aria-label="Location">Velero / Backups /</nav>}
        renderHeaderActions={() => <button type="button">Delete backup</button>}
        onCollapseToDrawer={() => {}}
        {...props}
      />,
    )
  })
  return container
}

const lineOf = (el: Element) => el.parentElement!.parentElement!

// A workspace page: location and name, then what the object is; its own actions
// sit at the end of the tab bar, while the page controls stay at the top right.
describe('a workspace page header', () => {
  it('puts the name alone on the title line, the status below and the object actions at the end of the tab bar', () => {
    const el = render({ workspaceHeader: true })
    const title = lineOf(el.querySelector('h1')!)
    expect(title.textContent).toContain('Velero / Backups /')
    expect(title.textContent).not.toContain('Namespace')
    const status = [...el.querySelectorAll('span')].find((d) => d.textContent === 'Namespace: velero')!.closest('div')!
    expect(title.contains(status)).toBe(false)
    const del = [...el.querySelectorAll('button')].find((b) => b.textContent === 'Delete backup')!
    const tabBar = el.querySelector('[role="tablist"]')!.parentElement!
    expect(tabBar.contains(del)).toBe(true)
    expect(tabBar.querySelector('[aria-label="Refresh"]')).toBeNull()
    expect(tabBar.querySelector('[aria-label="Collapse to drawer"]')).toBeNull()
    // The page controls come before the status line, so on a narrow pane they
    // wrap right under the name.
    const refresh = el.querySelector('[aria-label="Refresh"]')!
    expect(refresh.compareDocumentPosition(status) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('keeps a long name on one line when asked, rather than wrapping it under the location', () => {
    const el = render({ workspaceHeader: true, truncateName: true })
    expect(lineOf(el.querySelector('h1')!.closest('[class*="max-w-full"]')!.firstElementChild!).className).not.toContain('flex-wrap')
  })

  it('leaves a regular full view as it was: object actions beside the page controls', () => {
    const el = render({})
    const del = [...el.querySelectorAll('button')].find((b) => b.textContent === 'Delete backup')!
    expect(del.parentElement!.querySelector('[aria-label="Refresh"]')).not.toBeNull()
  })
})
