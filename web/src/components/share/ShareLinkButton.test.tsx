// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ShareLinkButton } from './ShareLinkButton'
import { resetCloudShareHiddenForTests } from './shareLink'

const state = vi.hoisted(() => ({
  capabilities: undefined as Record<string, unknown> | undefined,
  embedded: false,
  connected: [] as { clusterUrl?: string }[],
  pending: false,
  fetching: false,
  desktop: false,
  discoverError: false,
  partialScan: false,
  discoverEnabled: [] as boolean[],
  copyOk: true,
}))
const copyText = vi.hoisted(() => vi.fn(async () => state.copyOk))
const openShareInCloud = vi.hoisted(() => vi.fn())
const recordUsageEvent = vi.hoisted(() => vi.fn())

vi.mock('../../api/client', () => ({
  useCapabilities: () => ({ data: state.capabilities }),
  useClusterInfo: () => ({ data: { context: 'kind-test' } }),
  useCloudInstallDiscover: (enabled: boolean) => {
    state.discoverEnabled.push(enabled)
    const pending = enabled && state.pending
    return { data: enabled && !pending && !state.discoverError ? { connected: state.connected, partialScan: state.partialScan } : undefined, isError: enabled && state.discoverError, isPending: pending, isFetching: enabled && (pending || state.fetching) }
  },
}))
vi.mock('../../api/usage-data', () => ({ recordUsageEvent }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('../../context/NavCustomization', () => ({ useNavCustomization: () => ({ embedded: state.embedded }) }))
vi.mock('../ui/Tooltip', () => ({ Tooltip: ({ children }: { children: ReactNode }) => children }))
vi.mock('@skyhook-io/k8s-ui/utils/clipboard', () => ({ copyText }))
vi.mock('./openShareInCloud', () => ({ openShareInCloud }))
const openExternal = vi.hoisted(() => vi.fn())
vi.mock('../../utils/navigation', () => ({ openExternal }))
let desktopAnswer: Promise<boolean> | null = null
vi.mock('../../utils/desktop-download', () => ({ isDesktopApp: () => desktopAnswer ?? Promise.resolve(state.desktop) }))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const LOCAL = { cloudConnect: { lane: 'driver', appUrl: 'https://cloud.example' }, deployment: { mode: 'local' } }
const SUBJECT = { kind: 'pods', namespace: 'shop', name: 'checkout-0' }
const PATH = '/resources/pods?namespaces=shop&resource=shop%2Fcheckout-0'

let root: Root
let container: HTMLDivElement

beforeEach(() => {
  state.capabilities = LOCAL
  state.embedded = false
  state.connected = []
  state.pending = false
  state.fetching = false
  state.desktop = false
  desktopAnswer = null
  state.discoverError = false
  state.partialScan = false
  openExternal.mockClear()
  state.discoverEnabled = []
  state.copyOk = true
  copyText.mockClear()
  openShareInCloud.mockClear()
  recordUsageEvent.mockClear()
  window.localStorage.clear()
  resetCloudShareHiddenForTests()
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  vi.restoreAllMocks()
})

function render(path = PATH) {
  act(() => {
    root.render(
      <MemoryRouter>
        <ShareLinkButton path={path} subject={SUBJECT} />
      </MemoryRouter>,
    )
  })
}

function trigger(): HTMLButtonElement {
  return container.querySelector('button')!
}

async function click(el: Element) {
  await act(async () => {
    ;(el as HTMLElement).click()
  })
}

function menu(): HTMLElement | null {
  return document.body.querySelector('[role="dialog"]')
}

function item(text: string): HTMLElement {
  const found = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((el) => el.textContent?.includes(text))
  if (!found) throw new Error(`No menu item "${text}"`)
  return found
}

const ABSOLUTE = `${window.location.origin}${PATH}`

describe('ShareLinkButton', () => {
  it('copies at once, then says the link is local and offers Radar Cloud', async () => {
    render()
    expect(trigger().getAttribute('aria-label')).toBe('Copy link')
    expect(menu()).toBeNull()
    await click(trigger())
    expect(copyText).toHaveBeenCalledWith(ABSOLUTE)
    expect(recordUsageEvent).toHaveBeenCalledWith({ type: 'ui', name: 'share:copy-link' })
    expect(menu()?.textContent).toContain('Local link copied')
    expect(menu()?.textContent).toContain(`Works on this computer only (${window.location.host})`)
    expect(menu()?.textContent).toContain('Get a team link')
  })

  it('copies once while a copy is still finishing, and uses one offer for it', async () => {
    let finish!: (ok: boolean) => void
    copyText.mockImplementationOnce(() => new Promise<boolean>((r) => { finish = r }))
    render()
    await click(trigger())
    await click(trigger())
    await act(async () => finish(true))
    expect(copyText).toHaveBeenCalledTimes(1)
    expect(window.localStorage.getItem('radar.share.cloudOption.shown')).toBe('1')
  })

  it('uses no offer when the control is gone before the copy finishes', async () => {
    let finish!: (ok: boolean) => void
    copyText.mockImplementationOnce(() => new Promise<boolean>((r) => { finish = r }))
    render()
    await click(trigger())
    act(() => root.unmount())
    root = createRoot(container)
    await act(async () => finish(true))
    expect(window.localStorage.getItem('radar.share.cloudOption.shown')).toBeNull()
  })

  it('puts focus inside the popup while the Radar Cloud item is still checking', async () => {
    state.pending = true
    render()
    await click(trigger())
    await act(async () => { await new Promise((r) => setTimeout(r, 50)) })
    expect(menu()?.contains(document.activeElement)).toBe(true)
  })

  it('offers Radar Cloud with the first three copies only', async () => {
    render()
    for (let i = 0; i < 3; i++) {
      await click(trigger())
      expect(menu()?.textContent).toContain('Get a team link')
      await click(trigger())
      await act(async () => { await new Promise((r) => setTimeout(r, 300)) })
    }
    await click(trigger())
    expect(copyText).toHaveBeenCalledTimes(4)
    expect(menu()).toBeNull()
    expect(container.textContent).toContain('Link copied')
  })

  it('moves focus into the popup once it opens, and Escape returns it without closing what is underneath', async () => {
    const onOuterKey = vi.fn()
    document.addEventListener('keydown', onOuterKey)
    render()
    await click(trigger())
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 50))
    })
    expect(document.activeElement).toBe(item('Get a team link'))
    await act(async () => {
      document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    expect(onOuterKey).not.toHaveBeenCalled()
    expect(document.activeElement).toBe(trigger())
    document.removeEventListener('keydown', onOuterKey)
  })

  it('opens the Radar Cloud dialog with what was being shared', async () => {
    render()
    await click(trigger())
    await click(item('Get a team link'))
    expect(openShareInCloud).toHaveBeenCalledWith(SUBJECT, 'kind-test')
    expect(recordUsageEvent).toHaveBeenCalledWith({ type: 'ui', name: 'share:cloud' })
    // The local link was already copied by the first click.
    expect(copyText).toHaveBeenCalledTimes(1)
  })

  it('opens this view in Radar Cloud when the cluster is already connected', async () => {
    state.connected = [{ clusterUrl: 'https://cloud.example/c/abc' }]
    render()
    await click(trigger())
    const link = item('Open in Radar Cloud') as HTMLAnchorElement
    expect(link.getAttribute('href')).toBe('https://cloud.example/c/abc/resources/pods?namespaces=shop&resource=shop%2Fcheckout-0')
    expect(link.getAttribute('target')).toBe('_blank')
  })

  it('holds the Radar Cloud item still while the lookup runs', async () => {
    state.pending = true
    render()
    await click(trigger())
    expect(menu()?.textContent).toContain('Checking whether this cluster is connected')
    expect(menu()?.textContent).not.toContain('Get a team link')
    expect(menu()?.textContent).not.toContain('Open in Radar Cloud')
    await click(item('Checking whether this cluster is connected'))
    expect(openShareInCloud).not.toHaveBeenCalled()
  })

  it('holds the item still while a cached answer is checked again', async () => {
    state.connected = [{ clusterUrl: 'https://cloud.example/c/abc' }]
    state.fetching = true
    render()
    await click(trigger())
    expect(menu()?.textContent).toContain('Checking whether this cluster is connected')
    expect(menu()?.querySelector('a[href^="https://cloud.example"]')).toBeNull()
  })

  it('holds the item until Radar knows whether it runs in the desktop app', async () => {
    let answer!: (d: boolean) => void
    desktopAnswer = new Promise<boolean>((r) => { answer = r })
    state.connected = [{ clusterUrl: 'https://cloud.example/c/abc' }]
    render()
    await click(trigger())
    expect(menu()?.textContent).toContain('Checking whether this cluster is connected')
    await act(async () => { answer(false) })
    expect(item('Open in Radar Cloud')).toBeTruthy()
  })

  it('opens Radar Cloud in the system browser from the desktop app', async () => {
    state.desktop = true
    state.connected = [{ clusterUrl: 'https://cloud.example/c/abc' }]
    render()
    await click(trigger())
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
    await click(item('Open in Radar Cloud'))
    expect(openExternal).toHaveBeenCalledWith('https://cloud.example/c/abc/resources/pods?namespaces=shop&resource=shop%2Fcheckout-0')
  })

  it('does not ask to connect when the lookup failed or could not see the whole cluster', async () => {
    for (const setup of [() => { state.discoverError = true }, () => { state.partialScan = true }]) {
      state.discoverError = false
      state.partialScan = false
      setup()
      render()
      await click(trigger())
      expect(menu()?.textContent).not.toContain('Connect this cluster')
      expect(menu()?.textContent).toContain('Share with Radar Cloud')
      await click(item('Share with Radar Cloud'))
      expect(openShareInCloud).toHaveBeenLastCalledWith(SUBJECT, 'kind-test')
      act(() => root.unmount())
      root = createRoot(container)
    }
  })

  it('does not ask a connected cluster without a page link to connect', async () => {
    state.connected = [{}]
    render()
    await click(trigger())
    expect(menu()?.textContent).not.toContain('Connect this cluster')
    await click(item('Share from Radar Cloud'))
    expect(openShareInCloud).toHaveBeenCalledWith(SUBJECT, 'kind-test')
  })

  it('asks whether the cluster is connected only once the menu is open', async () => {
    render()
    expect(state.discoverEnabled.every((enabled) => !enabled)).toBe(true)
    await click(trigger())
    expect(state.discoverEnabled.at(-1)).toBe(true)
  })

  it.each([
    ['a shared install', { cloudConnect: { lane: 'wizard', appUrl: 'https://cloud.example' }, deployment: { mode: 'in-cluster' } }, false],
    ['Radar Cloud turned off', { deployment: { mode: 'local' } }, false],
    ['capabilities still loading', undefined, false],
    ['an embedding host', LOCAL, true],
  ])('copies in one click with no menu for %s', async (_case, capabilities, embedded) => {
    state.capabilities = capabilities
    state.embedded = embedded
    render()
    expect(trigger().getAttribute('aria-label')).toBe('Copy link')
    expect(trigger().hasAttribute('aria-haspopup')).toBe(false)
    await click(trigger())
    expect(copyText).toHaveBeenCalledWith(ABSOLUTE)
    expect(menu()).toBeNull()
    expect(container.textContent).toContain('Link copied')
  })

  it('hides Radar Cloud for good', async () => {
    render()
    await click(trigger())
    await click(document.body.querySelector('[aria-label="Don\'t show Radar Cloud here again"]')!)
    await act(async () => { await new Promise((r) => setTimeout(r, 300)) })
    expect(menu()).toBeNull()
    expect(window.localStorage.getItem('radar.share.cloudOption.hidden')).toBe('true')

    act(() => root.unmount())
    root = createRoot(container)
    resetCloudShareHiddenForTests()
    render()
    expect(trigger().getAttribute('aria-label')).toBe('Copy link')
    await click(trigger())
    expect(menu()).toBeNull()
    expect(copyText).toHaveBeenCalledWith(ABSOLUTE)
  })

  it('keeps Radar Cloud hidden for the page when storage is blocked', async () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('SecurityError')
    })
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('SecurityError')
    })
    render()
    await click(trigger())
    await click(document.body.querySelector('[aria-label="Don\'t show Radar Cloud here again"]')!)
    await act(async () => { await new Promise((r) => setTimeout(r, 300)) })
    expect(menu()).toBeNull()

    act(() => root.unmount())
    root = createRoot(container)
    render()
    expect(trigger().getAttribute('aria-label')).toBe('Copy link')
  })

  it('shows the link to copy by hand when the browser refuses the clipboard', async () => {
    state.capabilities = { deployment: { mode: 'in-cluster' } }
    state.copyOk = false
    render()
    await click(trigger())
    const input = document.body.querySelector<HTMLInputElement>('[role="dialog"] input')
    expect(input?.value).toBe(ABSOLUTE)
    expect(recordUsageEvent).not.toHaveBeenCalled()
  })

  it('does not toggle a parent row when clicked', async () => {
    const onRowClick = vi.fn()
    act(() => {
      root.render(
        <MemoryRouter>
          <div onClick={onRowClick}>
            <ShareLinkButton path={PATH} subject={SUBJECT} />
          </div>
        </MemoryRouter>,
      )
    })
    await click(trigger())
    await click(item('Get a team link'))
    expect(onRowClick).not.toHaveBeenCalled()
  })
})
