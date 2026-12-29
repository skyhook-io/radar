// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const state = vi.hoisted(() => ({ portForwards: 0, terminals: 0, countsFail: false, unused: [] as { id: string; proxyUrl: string }[], removeUnused: vi.fn(), showError: vi.fn(), proxyError: undefined as string | undefined, saveError: undefined as Error | undefined, mutate: vi.fn(), settle: null as null | { resolve: (v: { context: string; current: boolean }) => void; reject: (e: Error) => void }, retry: vi.fn(), isRetrying: false, prod: {} as Record<string, unknown> }))
class ApiError extends Error {
  constructor(message: string, readonly status: number, readonly data?: Record<string, unknown>) { super(message) }
}
vi.mock('../../api/client', () => ({
  ApiError,
  useContexts: () => ({ data: [
    { name: 'staging', cluster: 'c', user: 'u', namespace: '', isCurrent: false, proxyError: state.proxyError },
    { name: 'prod', cluster: 'c', user: 'u', namespace: '', isCurrent: true, proxyUrl: 'socks5://bastion:1080', ...state.prod },
  ] }),
  useSetContextProxy: () => ({ mutateAsync: state.mutate, isPending: false, error: state.saveError, reset: () => { state.saveError = undefined } }),
  fetchSessionCounts: async () => {
    if (state.countsFail) throw new Error('down')
    return { portForwards: state.portForwards, execSessions: state.terminals, total: state.portForwards + state.terminals }
  },
  useUnusedClusterProxies: () => ({ data: state.unused }),
  useRemoveUnusedClusterProxy: () => ({ mutate: state.removeUnused, isPending: false, error: null, reset: () => {} }),
}))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ retry: state.retry, isRetrying: state.isRetrying, connection: { state: 'connected' } }) }))
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showError: state.showError }) }))

const { ClusterProxyList, joinProxySignIn, splitProxySignIn } = await import('./ClusterProxyForm')
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let host: HTMLDivElement
let root: ReturnType<typeof createRoot>
beforeEach(() => {
  state.portForwards = 0; state.terminals = 0; state.countsFail = false; state.unused = []; state.removeUnused.mockReset(); state.showError.mockReset(); state.proxyError = undefined; state.saveError = undefined; state.mutate.mockReset(); state.retry.mockReset(); state.isRetrying = false; state.prod = {}
  state.mutate.mockImplementation(() => new Promise((resolve, reject) => { state.settle = { resolve, reject } }))
  host = document.createElement('div'); document.body.appendChild(host); root = createRoot(host)
})
afterEach(() => { act(() => root.unmount()); host.remove() })

const rows = () => [...host.querySelectorAll('li')]
const row = (name: string) => rows().find((li) => li.textContent?.startsWith(name))!

async function submit(name: string, url: string) {
  const li = row(name)
  await act(async () => { [...li.querySelectorAll('button')].find((b) => /Set proxy|Change/.test(b.textContent ?? ''))!.click() })
  const input = li.querySelector('input')!
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, url)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
  await act(async () => { li.querySelector('form')!.requestSubmit() })
}

describe('proxy sign-in', () => {
  it('moves a pasted sign-in out of the address and masks the password', async () => {
    act(() => root.render(<ClusterProxyList />))
    await submit('staging', 'socks5://tunnel:p%40ss@bastion:1080')
    const li = row('staging')
    const [address, user, password] = [...li.querySelectorAll('input')]
    expect([address.value, user.value, password.value]).toEqual(['socks5://bastion:1080', 'tunnel', 'p@ss'])
    expect(password.type).toBe('password')
    // Save comes after the last field, so it is where a top-to-bottom fill ends.
    const submitButton = [...li.querySelectorAll('form button')].find((b) => b.textContent === 'Save changes')!
    expect(password.compareDocumentPosition(submitButton) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(state.mutate).toHaveBeenCalledWith({ name: 'staging', proxyUrl: 'socks5://tunnel:p%40ss@bastion:1080', acknowledgeInsecureTls: false })
  })

  it('encodes characters that would break the address', () => {
    expect(joinProxySignIn('http://proxy:3128', 'me@corp', 'a:b/c#d')).toBe('http://me%40corp:a%3Ab%2Fc%23d@proxy:3128')
    expect(joinProxySignIn('http://proxy:3128', '', '')).toBe('http://proxy:3128')
    expect(splitProxySignIn('http://proxy:3128/path@x')).toBeNull()
    expect(splitProxySignIn('socks5://user@host:1080')).toEqual({ address: 'socks5://host:1080', user: 'user', password: '' })
  })
})

describe('ClusterProxyList', () => {
  it('shows why the saved proxies cannot be read instead of forms that would fail', () => {
    state.proxyError = '/home/u/.radar/cluster-proxies.json is not valid JSON; fix or remove it'
    act(() => root.render(<ClusterProxyList />))
    expect(host.textContent).toContain("Radar can't read its saved proxies")
    expect(host.textContent).toContain(state.proxyError)
    expect(host.querySelector('button')).toBeNull()
  })

  it('lists every context, the current one first, with its saved proxy', () => {
    act(() => root.render(<ClusterProxyList />))
    expect(rows().map((li) => li.textContent)).toEqual([
      expect.stringContaining('prodcurrentsocks5://bastion:1080Change'),
      expect.stringContaining('stagingNo proxy savedSet proxy'),
    ])
  })

  it('saves a proxy for another context without asking or reconnecting', async () => {
    state.portForwards = 2
    act(() => root.render(<ClusterProxyList />))
    await submit('staging', 'http://proxy:3128')
    expect(state.mutate).toHaveBeenCalledWith({ name: 'staging', proxyUrl: 'http://proxy:3128', acknowledgeInsecureTls: false })
    expect(document.body.textContent).not.toContain('Reconnect to use the proxy?')
    await act(async () => { state.settle!.resolve({ context: 'staging', current: false }) })
    expect(state.retry).not.toHaveBeenCalled()
    // The row stays open and its save row reports the result; there is no toast.
    const li = row('staging')
    // It also says when a cluster Radar isn't connected to starts using it.
    expect(li.querySelector('[role="status"]')!.textContent).toBe('Saved. Radar uses it the next time it connects to this cluster.')
    expect(li.querySelector('input')!.value).toBe('')
  })

  it('reconnects after a save that finishes once Settings is closed', async () => {
    act(() => root.render(<ClusterProxyList />))
    await submit('prod', 'http://proxy:3128')
    act(() => root.render(<div />))
    await act(async () => { state.settle!.resolve({ context: 'prod', current: true }) })
    expect(state.retry).toHaveBeenCalledTimes(1)
  })

  it('asks before testing a proxy for a cluster that does not verify its certificate, then sends the answer', async () => {
    act(() => root.render(<ClusterProxyList />))
    await submit('staging', 'http://proxy:3128')
    await act(async () => { state.settle!.reject(new ApiError('refused', 409, { error_code: 'insecure_tls_unconfirmed' })) })
    expect(document.body.textContent).toContain('staging skips certificate checks, so this proxy can read what Radar sends to it, including a sign-in token.')
    expect(state.mutate).toHaveBeenCalledTimes(1)
    await act(async () => { [...document.body.querySelectorAll('button')].find((b) => b.textContent === 'Test and save')!.click() })
    expect(state.mutate).toHaveBeenLastCalledWith({ name: 'staging', proxyUrl: 'http://proxy:3128', acknowledgeInsecureTls: true })
    await act(async () => { state.settle!.resolve({ context: 'staging', current: false }) })
    expect(row('staging').querySelector('[role="status"]')!.textContent).toContain('Saved')
  })

  it('says when Radar does not use the saved proxy, and why', () => {
    state.prod = { proxyIssue: 'server_changed' }
    act(() => root.render(<ClusterProxyList />))
    expect(row('prod').querySelector('[role="alert"]')!.textContent).toBe("Radar isn't using this proxy: this cluster's server address changed since it was saved. Save it again or remove it.")
    state.prod = { proxyIssue: 'invalid' }
    act(() => root.render(<ClusterProxyList />))
    expect(row('prod').querySelector('[role="alert"]')!.textContent).toContain("its saved address isn't valid")
    state.prod = { proxyIssue: 'insecure_tls' }
    act(() => root.render(<ClusterProxyList />))
    expect(row('prod').querySelector('[role="alert"]')!.textContent).toContain('this cluster stopped verifying its certificate since it was saved')
  })

  it('offers a reconnect when the connection does not use what is saved, and not while one is running', async () => {
    state.prod = { proxyPending: true }
    state.portForwards = 1
    act(() => root.render(<ClusterProxyList />))
    expect(row('prod').textContent).toContain("The current connection still uses the previous setting.")
    await act(async () => { [...row('prod').querySelectorAll('button')].find((b) => b.textContent === 'Reconnect')!.click() })
    expect(state.retry).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('Radar reconnects to this cluster to use what is saved, which ends 1 port forward.')
    await act(async () => { [...document.body.querySelectorAll('button')].filter((b) => b.textContent === 'Reconnect').at(-1)!.click() })
    expect(state.retry).toHaveBeenCalledTimes(1)

    state.isRetrying = true
    act(() => root.render(<ClusterProxyList />))
    expect(row('prod').textContent).not.toContain("The current connection still uses the previous setting.")
  })

  it('asks before a save for the current context would end open sessions', async () => {
    state.portForwards = 1
    state.terminals = 2
    act(() => root.render(<ClusterProxyList />))
    await submit('prod', 'http://proxy:3128')
    expect(state.mutate).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('ends 1 port forward and 2 terminal sessions')
    // The form waits for the answer: a second click can't queue another save.
    const controls = [...row('prod').querySelectorAll<HTMLInputElement | HTMLButtonElement>('form input, form button')].filter((el) => el.textContent !== 'Proxy needs a sign-in')
    expect(controls.map((el) => el.textContent || 'input')).toContain('Saving…')
    expect(controls.every((el) => el.disabled)).toBe(true)
    const confirm = [...document.body.querySelectorAll('button')].find((b) => b.textContent?.includes('Save and reconnect'))!
    await act(async () => { confirm.click() })
    expect(state.mutate).toHaveBeenCalledTimes(1)
    await act(async () => { state.settle!.resolve({ context: 'prod', current: true }) })
    expect(state.retry).toHaveBeenCalledTimes(1)
  })

  it('wraps a long context name and saved proxy instead of overflowing the card', async () => {
    act(() => root.render(<ClusterProxyList />))
    const li = row('prod')
    await act(async () => { [...li.querySelectorAll('button')].find((b) => b.textContent === 'Change')!.click() })
    const codes = [...li.querySelectorAll('label .inline-code, p .inline-code')]
    expect(codes.map((c) => c.textContent)).toEqual(['socks5://bastion:1080', 'prod'])
    for (const c of codes) expect(c.className).toContain('break-all')
  })

  it('uses the Settings save row: unsaved changes, discard, and the failure kept under the buttons', async () => {
    state.saveError = new Error('The proxy rejected the user or password, so it wasn\'t saved')
    act(() => root.render(<ClusterProxyList />))
    const li = row('staging')
    await act(async () => { [...li.querySelectorAll('button')].find((b) => b.textContent === 'Set proxy')!.click() })
    expect(li.querySelector('[role="alert"]')!.textContent).toContain('rejected the user or password')
    const input = li.querySelector('input')!
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, 'http://proxy:3128')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    expect(li.textContent).toContain('Unsaved changes')
    await act(async () => { [...li.querySelectorAll('button')].find((b) => b.textContent === 'Discard')!.click() })
    expect(input.value).toBe('')
    expect(li.textContent).not.toContain('Unsaved changes')
    expect(state.mutate).not.toHaveBeenCalled()
  })

  it('asks before removing a saved proxy', async () => {
    act(() => root.render(<ClusterProxyList />))
    const li = row('prod')
    await act(async () => { [...li.querySelectorAll('button')].find((b) => b.textContent === 'Change')!.click() })
    await act(async () => { [...li.querySelectorAll('button')].find((b) => b.textContent === 'Remove saved proxy')!.click() })
    expect(state.mutate).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('Remove the saved proxy?')
    await act(async () => { [...document.body.querySelectorAll('button')].find((b) => b.textContent === 'Remove proxy')!.click() })
    expect(state.mutate).toHaveBeenCalledWith({ name: 'prod', proxyUrl: '', acknowledgeInsecureTls: false })
  })

  it('says so when open sessions cannot be counted, instead of reading it as none', async () => {
    state.countsFail = true
    act(() => root.render(<ClusterProxyList />))
    await submit('prod', 'http://proxy:3128')
    expect(state.showError).toHaveBeenCalledWith('Could not check active sessions', expect.stringContaining('ends any open port forwards or terminals'))
    expect(state.mutate).toHaveBeenCalled()
  })

  it('lists a saved proxy whose kubeconfig entry is gone and removes it after asking', async () => {
    state.unused = [{ id: 'kcb1_gone', proxyUrl: 'socks5://old-bastion:1080' }]
    act(() => root.render(<ClusterProxyList />))
    expect(host.textContent).toContain("Saved for a kubeconfig entry Radar doesn't see now")
    await act(async () => { host.querySelector<HTMLButtonElement>('button[aria-label="Remove saved proxy socks5://old-bastion:1080"]')!.click() })
    expect(state.removeUnused).not.toHaveBeenCalled()
    await act(async () => { [...document.body.querySelectorAll('button')].find((b) => b.textContent === 'Remove proxy')!.click() })
    expect(state.removeUnused).toHaveBeenCalledWith('kcb1_gone')
  })

  it('names the removal, not a new proxy, when removing would end open sessions', async () => {
    state.portForwards = 1
    act(() => root.render(<ClusterProxyList />))
    const li = row('prod')
    await act(async () => { [...li.querySelectorAll('button')].find((b) => b.textContent === 'Change')!.click() })
    await act(async () => { [...li.querySelectorAll('button')].find((b) => b.textContent === 'Remove saved proxy')!.click() })
    await act(async () => { [...document.body.querySelectorAll('button')].find((b) => b.textContent === 'Remove proxy')!.click() })
    expect(document.body.textContent).toContain('Radar reconnects to this cluster without the proxy, which ends 1 port forward.')
    expect([...document.body.querySelectorAll('button')].some((b) => b.textContent === 'Remove and reconnect')).toBe(true)
  })
})
