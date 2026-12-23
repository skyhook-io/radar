// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider, onlineManager } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { guardRadarFeature, type RadarFeature, type RadarFeatureSupport } from '../../api/radarFeatures'
import type { VeleroRunContentsResponse, VeleroRunLogResponse } from '../../api/velero'

const state = vi.hoisted(() => ({
  support: 'supported' as RadarFeatureSupport,
  downloadSupport: 'supported' as RadarFeatureSupport,
  fetch: vi.fn(),
  download: vi.fn(),
}))
const { isDesktopApp, desktopSaveBlob } = vi.hoisted(() => ({ isDesktopApp: vi.fn(), desktopSaveBlob: vi.fn() }))
vi.mock('../../utils/desktop-download', () => ({ isDesktopApp, desktopSaveBlob, desktopSaveFile: vi.fn() }))
vi.mock('../../utils/desktop-open-folder', () => ({ openFile: vi.fn(), openFolder: vi.fn() }))
vi.mock('../../api/client', async (original) => ({
  ...(await original<typeof import('../../api/client')>()),
  useRadarFeature: (feature: RadarFeature) => {
    const support = feature === 'veleroLogDownload' ? state.downloadSupport : state.support
    return {
      support,
      gatedKey: [support],
      guard: <T,>(request: () => Promise<T>) => guardRadarFeature(feature, support, { currentVersion: 'v1.16.0' }, request),
    }
  },
  fetchJSON: (path: string, init: RequestInit) => state.fetch(path, init),
  apiFetch: (url: string, init: RequestInit) => state.download(url, init),
}))

import { ApiError } from '../../api/client'
import { isShownInline } from '../../api/httpErrors'
import { ToastProvider } from '../ui/Toast'
import { VeleroRunContents, VeleroRunLog } from './VeleroRunArtifacts'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let host: HTMLDivElement
let root: Root
let client: QueryClient
const props = { kind: 'restores' as const, namespace: 'velero', name: 'recovery' }
const contents = (patch: Partial<VeleroRunContentsResponse> = {}): VeleroRunContentsResponse => ({
  groups: [{ kind: 'v1/ConfigMap', count: 6001, matched: 6001, items: [{ namespace: 'app', name: 'first', action: 'created' }] }],
  total: 6002, matched: 6002, namespaces: ['app', 'empty-app'], actions: { created: 6001, failed: 1 }, truncated: true, ...patch,
})
const log = (patch: Partial<VeleroRunLogResponse> = {}): VeleroRunLogResponse => ({
  lines: [{ number: 42, level: 'warning', text: 'level=warning msg="storage retry"' }],
  counts: { error: 0, warning: 1, info: 9999, debug: 7, other: 2 }, matched: 1, truncated: false, partial: false, decodedBytes: 4096, levels: ['error', 'warning'], ...patch,
})
async function mount(node: ReactNode) {
  await act(async () => { root.render(<QueryClientProvider client={client}><ToastProvider>{node}</ToastProvider></QueryClientProvider>) })
}
async function settle(test: () => boolean) {
  for (let i = 0; i < 50 && !test(); i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 10)) })
  expect(test()).toBe(true)
}
function button(label: string) {
  return [...host.querySelectorAll('button')].find((b) => b.textContent?.startsWith(label))!
}
async function search(label: string, text: string) {
  const input = host.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)!
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, text)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
  await act(async () => { input.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })) })
}
function lastParams() { return new URL(state.fetch.mock.calls.at(-1)![0], 'http://localhost').searchParams }

beforeEach(() => {
  state.support = 'supported'
  state.downloadSupport = 'supported'
  state.fetch.mockReset()
  state.download.mockReset()
  isDesktopApp.mockReset().mockResolvedValue(false)
  desktopSaveBlob.mockReset()
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})
afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  host.remove()
})

for (const [label, Component] of [['contents', VeleroRunContents], ['log', VeleroRunLog]] as const) {
  describe(label, () => {
    it('loads only when mounted, using a POST', async () => {
      state.fetch.mockImplementation(() => new Promise(() => {}))
      expect(state.fetch).not.toHaveBeenCalled()
      await mount(<Component {...props} />)
      expect(host.textContent).toContain(`Loading ${label}…`)
      expect(state.fetch.mock.calls[0][0]).toContain(`/velero/restores/velero/recovery/${label}?`)
      expect(state.fetch.mock.calls[0][1].method).toBe('POST')
    })

    it('fetches again when the user reopens the tab', async () => {
      state.fetch.mockResolvedValue(label === 'contents' ? contents() : log())
      await mount(<Component {...props} />)
      await settle(() => state.fetch.mock.calls.length === 1 && !host.textContent!.includes('Loading'))
      await mount(null)
      await mount(<Component {...props} />)
      await settle(() => state.fetch.mock.calls.length === 2)
    })

    it.each([['Velero has no '+label+' for this run', 404], ['no access to this Velero Restore', 403], ['the object store refused it', 503]])('shows the server answer: %s', async (message, status) => {
      state.fetch.mockRejectedValue(new ApiError(message, status))
      await mount(<Component {...props} />)
      await settle(() => host.textContent!.includes(message))
      expect(host.textContent).toContain('Retry')
      expect(host.textContent).not.toContain('No matching')
      expect(state.fetch).toHaveBeenCalledTimes(1)
    })

    it('gates an older Radar without posting', async () => {
      state.support = 'unsupported'
      await mount(<Component {...props} />)
      await settle(() => host.textContent!.includes('needs a newer Radar'))
      expect(state.fetch).not.toHaveBeenCalled()
    })
  })
}

describe('Contents rows and filters', () => {
  it('shows groups, whole-file counts, empty namespaces and truncation without live links', async () => {
    state.fetch.mockResolvedValue(contents())
    await mount(<VeleroRunContents {...props} />)
    await settle(() => host.textContent!.includes('6,000') || host.textContent!.includes('6,002') || host.textContent!.includes('6002 items'))
    expect(host.textContent).toContain('v1/ConfigMap')
    expect(host.textContent).toContain('Counts and filters cover the whole file')
    expect(host.querySelector('option[value="empty-app"]')).not.toBeNull()
    expect(host.querySelector('a')).toBeNull()
    expect([...host.querySelectorAll('[role="tablist"] button')].map((el) => el.textContent)).toEqual(['All actions6002', 'Failed1', 'Created6001', 'Updated0', 'Skipped0'])
  })

  it('posts action, namespace and text filters and displays a late failed result', async () => {
    state.fetch.mockResolvedValue(contents())
    await mount(<VeleroRunContents {...props} />)
    await settle(() => host.textContent!.includes('first'))
    state.fetch.mockResolvedValue(contents({ matched: 1, truncated: false, groups: [{ kind: 'v1/ConfigMap', count: 6001, matched: 1, items: [{ namespace: 'app', name: 'late-failure', action: 'failed' }] }] }))
    await act(async () => button('Failed').click())
    await settle(() => host.textContent!.includes('late-failure'))
    expect(lastParams().get('action')).toBe('failed')
    await search('Filter contents', 'late-failure')
    await settle(() => lastParams().get('q') === 'late-failure' && !!host.querySelector('option[value="app"]'))
    const select = host.querySelector('select')!
    await act(async () => { select.value = 'app'; select.dispatchEvent(new Event('change', { bubbles: true })) })
    await settle(() => lastParams().get('namespace') === 'app')
    expect(lastParams().get('action')).toBe('failed')
    expect(lastParams().get('q')).toBe('late-failure')
  })

  it('reads failed entries of a restore that settled without errors as with warnings, in their own segment', async () => {
    state.fetch.mockResolvedValue(contents({
      total: 9, matched: 9, truncated: false, actions: { warned: 6, created: 3 },
      groups: [{ kind: 'v1/ConfigMap', count: 9, matched: 9, items: [{ namespace: 'demo-copy', name: 'settings', action: 'warned' }, { namespace: 'demo-copy', name: 'fresh', action: 'created' }] }],
    }))
    await mount(<VeleroRunContents {...props} />)
    await settle(() => host.textContent!.includes('settings'))
    const tabs = [...host.querySelectorAll('[role="tablist"] button')].map((el) => el.textContent)
    expect(tabs).toEqual(['All actions9', 'Failed0', 'With warnings6', 'Created3', 'Updated0', 'Skipped0'])
    const row = [...host.querySelectorAll('tr')].find((tr) => tr.textContent!.includes('settings'))!
    expect(row.textContent).toContain('With warnings')
    expect(row.textContent).not.toContain('Failed')
    expect(host.textContent).toContain('finished with no errors')
    expect(host.textContent).toContain('the restore’s warning count is Velero’s messages, and the Log counts log lines')
  })

  it('keeps Velero’s failed entries and explains its vocabulary otherwise', async () => {
    state.fetch.mockResolvedValue(contents({
      total: 2, matched: 2, truncated: false, actions: { failed: 1, created: 1 },
      groups: [{ kind: 'v1/ConfigMap', count: 2, matched: 2, items: [{ namespace: 'demo-copy', name: 'settings', action: 'failed' }, { namespace: 'demo-copy', name: 'fresh', action: 'created' }] }],
    }))
    await mount(<VeleroRunContents {...props} />)
    await settle(() => host.textContent!.includes('settings'))
    const tabs = [...host.querySelectorAll('[role="tablist"] button')].map((el) => el.textContent)
    expect(tabs).toEqual(['All actions2', 'Failed1', 'Created1', 'Updated0', 'Skipped0'])
    expect(host.textContent).toContain('Velero records an item as failed when any warning or error was reported for it.')
    expect(host.textContent).not.toContain('finished with no errors')
  })

  it('counts in the singular when there is one', async () => {
    state.fetch.mockResolvedValue(contents({ total: 1, matched: 1, namespaces: ['app'], truncated: false, groups: [{ kind: 'v1/ConfigMap', count: 1, matched: 1, items: [{ namespace: 'app', name: 'first', action: 'created' }] }] }))
    await mount(<VeleroRunContents {...props} />)
    await settle(() => host.textContent!.includes('1 item · 1 namespace · 1 matching item'))
    expect(host.textContent).not.toContain('1 namespaces')
  })

  it.each([true, false])('distinguishes an empty file from an empty filter (empty file: %s)', async (empty) => {
    state.fetch.mockResolvedValue(contents({ total: empty ? 0 : 6002, matched: 0, groups: [], truncated: false }))
    await mount(<VeleroRunContents {...props} />)
    await settle(() => host.textContent!.includes(empty ? 'Velero recorded no items' : 'No contents match these filters'))
  })
})

describe('Log rows and filters', () => {
  it('opens on errors and warnings, with counts from all levels', async () => {
    state.fetch.mockResolvedValue(log())
    await mount(<VeleroRunLog {...props} />)
    await settle(() => host.textContent!.includes('storage retry'))
    expect(lastParams().get('levels')).toBe('auto')
    expect(button('Errors + warnings').getAttribute('aria-selected')).toBe('true')
    expect(button('Info').textContent).toBe('Info9999')
  })

  // The server picks every level for a clean log, so opening it is one
  // download, not a problems read followed by an everything read.
  it('opens a run with no errors or warnings on every level, in one request', async () => {
    const clean = log({ counts: { error: 0, warning: 0, info: 3, debug: 0, other: 0 }, lines: [{ number: 1, level: 'info', text: 'level=info msg="backup completed"' }], matched: 3, levels: ['error', 'warning', 'info', 'debug', 'other'] })
    state.fetch.mockResolvedValue(clean)
    await mount(<VeleroRunLog {...props} />)
    await settle(() => host.textContent!.includes('backup completed'))
    expect(lastParams().get('levels')).toBe('auto')
    expect(button('Show all levels').getAttribute('aria-pressed')).toBe('true')
    expect(state.fetch).toHaveBeenCalledTimes(1)
    state.fetch.mockResolvedValue(log({ ...clean, lines: [], matched: 0, levels: ['error', 'warning'] }))
    await act(async () => button('Errors + warnings').click())
    await settle(() => lastParams().get('levels') === 'error,warning' && host.textContent!.includes('No matching log lines'))
    expect(state.fetch).toHaveBeenCalledTimes(2)
  })

  it('posts level and text filters and wraps on demand', async () => {
    state.fetch.mockResolvedValue(log())
    await mount(<VeleroRunLog {...props} />)
    await settle(() => host.textContent!.includes('storage retry'))
    await act(async () => button('Debug').click())
    await settle(() => lastParams().get('levels') === 'debug')
    await act(async () => button('Show all levels').click())
    await settle(() => lastParams().get('levels') === 'error,warning,info,debug,other')
    await search('Search log', 'retry')
    await settle(() => lastParams().get('q') === 'retry')
    const checkbox = host.querySelector<HTMLInputElement>('input[type="checkbox"]')!
    expect(checkbox.checked).toBe(true)
    await act(async () => checkbox.click())
    expect(checkbox.checked).toBe(false)
    expect(host.querySelector('td div.whitespace-pre')).not.toBeNull()
  })

  it('names the decoded prefix separately from the matching-row cap', async () => {
    state.fetch.mockResolvedValue(log({ partial: true, truncated: true, decodedBytes: 64 << 20, limit: '64 MiB decoded limit' }))
    await mount(<VeleroRunLog {...props} />)
    await settle(() => host.textContent!.includes('Counts and search cover the first 64.00 MiB'))
    expect(host.textContent).toContain('Showing the first 1 matching line.')
    expect(host.textContent).toContain('the decoded prefix')
    expect(button('Error').textContent).toBe('Errors + warnings')
    expect([...host.querySelectorAll('[role="tab"]')].some((el) => el.textContent === 'Error≥0')).toBe(true)
  })

  it.each([true, false])('gives an honest empty state (partial: %s)', async (partial) => {
    state.fetch.mockResolvedValue(log({ lines: [], matched: 0, partial, limit: partial ? '64 KiB line limit' : undefined }))
    await mount(<VeleroRunLog {...props} />)
    await settle(() => host.textContent!.includes('No matching log lines'))
    expect(host.textContent).toContain(partial ? 'in the decoded prefix' : 'Try another level or search')
  })
})

describe('Download log', () => {
  const saved: { file: string; blob: Blob }[] = []
  beforeEach(() => {
    saved.length = 0
    let latest: Blob
    URL.createObjectURL = (blob: Blob) => { latest = blob; return 'blob:log' }
    URL.revokeObjectURL = () => {}
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) { saved.push({ file: this.download, blob: latest }) })
  })
  afterEach(() => { vi.restoreAllMocks() })
  const file = (text = 'level=info msg=ok\n') => new Response(text, { headers: { 'Content-Type': 'text/plain; charset=utf-8' } })
  const refusal = (status: number, body: object) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
  const downloadButton = () => button('Download')
  async function open(patch: Partial<VeleroRunLogResponse> = {}, kind: 'backups' | 'restores' = 'restores') {
    state.fetch.mockResolvedValue(log(patch))
    await mount(<VeleroRunLog {...props} kind={kind} />)
    await settle(() => !host.textContent!.includes('Loading log…'))
  }

  it.each(['unsupported', 'unknown'] as const)('is not offered when this Radar’s support is %s', async (support) => {
    state.downloadSupport = support
    for (const cut of [{ truncated: true }, { partial: true, limit: '64 KiB line limit' }, { partial: true, limit: '64 MiB decoded limit' }]) {
      await mount(null)
      client.clear()
      await open(cut)
      expect(host.textContent).toContain('storage retry')
      expect(downloadButton()).toBeUndefined()
      expect(host.textContent).not.toContain('Download log')
    }
  })

  it('is offered for a log with lines, whatever the filter matches, and not for an empty one', async () => {
    const none = { error: 0, warning: 0, info: 0, debug: 0, other: 0 }
    await open({ lines: [], matched: 0, counts: none })
    expect(downloadButton()).toBeUndefined()
    await mount(null)
    client.clear()
    await open({ lines: [], matched: 0 })
    expect(host.textContent).toContain('No matching log lines')
    expect(downloadButton().textContent).toBe('Download log')
    await mount(null)
    client.clear()
    await open({ lines: [], matched: 0, counts: none, partial: true, limit: '64 KiB line limit' })
    expect(downloadButton().textContent).toBe('Download log')
  })

  it('stays while the next filter loads', async () => {
    await open()
    state.fetch.mockImplementation(() => new Promise(() => {}))
    await act(async () => button('Debug').click())
    expect(host.textContent).toContain('Loading log…')
    expect(downloadButton().textContent).toBe('Download log')
  })

  it.each([['backups', 'velero-backup-recovery.log'], ['restores', 'velero-restore-recovery.log']] as const)('saves the whole log of one of the %s, without the tab’s filters', async (kind, name) => {
    await open({}, kind)
    await act(async () => button('Debug').click())
    await search('Search log', 'retry')
    state.download.mockResolvedValue(file('level=info msg=everything\n'))
    await act(async () => downloadButton().click())
    await settle(() => saved.length === 1)
    const [url, init] = state.download.mock.calls[0]
    expect(url).toMatch(new RegExp(`/velero/${kind}/velero/recovery/log/download$`))
    expect(init.method).toBe('POST')
    expect(saved[0].file).toBe(name)
    expect(await saved[0].blob.text()).toBe('level=info msg=everything\n')
    expect(document.body.textContent).toContain(`Saving ${name}. Check your browser Downloads.`)
    expect(client.getMutationCache().getAll().at(-1)!.state).toMatchObject({ status: 'success', data: undefined })
  })

  it('saves nothing when a sign-in page answers instead of Radar', async () => {
    await open()
    state.download.mockResolvedValue(new Response('<html>Sign in</html>', { status: 200, headers: { 'Content-Type': 'text/html; charset=utf-8' } }))
    await act(async () => downloadButton().click())
    const mutation = () => client.getMutationCache().getAll().at(-1)
    await settle(() => mutation()?.state.status === 'error')
    expect((mutation()!.state.error as Error).message).toBe('Radar got a web page instead of the log. Reload the page and sign in again.')
    expect(saved).toHaveLength(0)
    expect(document.body.textContent).not.toContain('Log download started')
  })

  it('fails at once while the browser is offline, instead of saving later', async () => {
    await open()
    onlineManager.setOnline(false)
    try {
      state.download.mockRejectedValue(new TypeError('Failed to fetch'))
      await act(async () => downloadButton().click())
      await settle(() => client.getMutationCache().getAll().at(-1)?.state.status === 'error')
      expect(downloadButton().disabled).toBe(false)
    } finally {
      onlineManager.setOnline(true)
    }
    expect(state.download).toHaveBeenCalledTimes(1)
  })

  it('is disabled while the file is on its way', async () => {
    await open()
    let finish!: (response: Response) => void
    state.download.mockReturnValue(new Promise<Response>((resolve) => { finish = resolve }))
    await act(async () => downloadButton().click())
    await settle(() => downloadButton().textContent === 'Downloading…')
    expect(downloadButton().disabled).toBe(true)
    await act(async () => downloadButton().click())
    expect(state.download).toHaveBeenCalledTimes(1)
    await act(async () => finish(file()))
    await settle(() => downloadButton().textContent === 'Download log')
    expect(downloadButton().disabled).toBe(false)
  })

  it.each([
    [503, { error: 'the object store refused it' }],
    [409, { error: 'Nothing was changed: the cluster changed since this view loaded. Check the current cluster and try again.', error_code: 'context_changed' }],
  ])('saves nothing and reports the server’s reason for a %s', async (status, body) => {
    await open()
    state.download.mockResolvedValue(refusal(status, body))
    await act(async () => downloadButton().click())
    const mutation = () => client.getMutationCache().getAll().at(-1)
    await settle(() => mutation()?.state.status === 'error')
    expect(mutation()!.options.meta?.errorMessage).toBe('Could not download the log')
    expect((mutation()!.state.error as Error).message).toBe(body.error)
    expect(isShownInline(mutation()!.state.error)).toBe(false)
    expect(saved).toHaveLength(0)
    expect(downloadButton().disabled).toBe(false)
  })

  it('saves through the desktop app’s own dialog', async () => {
    isDesktopApp.mockResolvedValue(true)
    desktopSaveBlob.mockResolvedValue('/tmp/velero-restore-recovery.log')
    await open()
    state.download.mockResolvedValue(file())
    await act(async () => downloadButton().click())
    await settle(() => desktopSaveBlob.mock.calls.length === 1)
    expect(desktopSaveBlob.mock.calls[0][1]).toBe('velero-restore-recovery.log')
    expect(await (desktopSaveBlob.mock.calls[0][0] as Blob).text()).toBe('level=info msg=ok\n')
    expect(saved).toHaveLength(0)
    await settle(() => document.body.textContent!.includes('File saved'))
    expect(document.body.textContent).not.toContain('Log download started')
  })

  it('says beside each cut what the file has that the tab does not', async () => {
    const every = 'Download log saves every line.'
    const further = 'Download log continues past this point, unless a line is over 1 MiB.'
    const same = 'Download log stops at the same point.'
    await open({ truncated: true })
    expect(host.textContent).toContain(`Counts and search cover the whole log. ${every}`)
    for (const [limit, continues] of [['64 KiB line limit', true], ['64 MiB decoded limit', false], ['16 MiB compressed limit', false]] as const) {
      await mount(null)
      client.clear()
      await open({ partial: true, truncated: true, limit })
      expect(host.textContent!.includes(further)).toBe(continues)
      expect(host.textContent!.includes(same)).toBe(!continues)
      expect(host.textContent).not.toContain(every)
    }
  })
})
