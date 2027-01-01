// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { InstallWizard } from './InstallWizard'

const install = vi.hoisted(() => ({}) as { finish: (release: { name: string }) => void; fail: (err: Error) => void })
vi.mock('../ui/YamlEditor', () => ({ YamlEditor: () => <textarea /> }))
vi.mock('../../api/client', () => ({
  useChartDetail: () => ({ data: { name: 'redis', version: '1.0.0', values: {} }, isLoading: false }),
  useArtifactHubChart: () => ({ data: undefined, isLoading: false }),
  useNamespaces: () => ({ data: [] }),
  useCanHelmAct: () => ({ allowed: true }),
  installChartWithProgress: () => new Promise((resolve, reject) => {
    install.finish = resolve
    install.fail = reject
  }),
}))

let root: Root
let host: HTMLDivElement
const onClose = vi.fn()
const onSuccess = vi.fn()

beforeEach(() => {
  vi.useFakeTimers()
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }))
  Element.prototype.scrollIntoView = () => {}
  onClose.mockClear()
  onSuccess.mockClear()
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  act(() => root.render(
    <QueryClientProvider client={new QueryClient()}>
      <InstallWizard repo="demo" chartName="redis" version="1.0.0" source="local" onClose={onClose} onSuccess={onSuccess} />
    </QueryClientProvider>,
  ))
  act(() => { vi.advanceTimersByTime(400) })
})
afterEach(() => {
  act(() => root.unmount())
  host.remove()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]')!
const press = (name: string) => act(() => {
  Array.from(dialog().querySelectorAll('button')).find(b => (b.getAttribute('aria-label') ?? b.textContent?.trim()) === name)!.click()
})
const escape = () => act(() => { dialog().dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })) })
const clickOutside = () => act(() => { dialog().parentElement!.querySelector<HTMLElement>(':scope > .absolute')!.click() })
const startInstall = () => { press('Next'); press('Next'); press('Install') }

it('closes on Escape before anything is installed', () => {
  escape()
  expect(onClose).toHaveBeenCalledOnce()
})

it('leaves Escape in the values editor to the editor', () => {
  press('Next')
  press('Show configuration values(optional)Default values loaded')
  const editor = dialog().querySelector('textarea')!
  act(() => { editor.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })) })
  expect(onClose).not.toHaveBeenCalled()
})

it('ignores Escape and outside clicks while installing, and closes again once it failed', async () => {
  startInstall()
  escape()
  clickOutside()
  expect(onClose).not.toHaveBeenCalled()

  await act(async () => install.fail(new Error('no such image')))
  expect(dialog().textContent).toContain('no such image')
  escape()
  expect(onClose).toHaveBeenCalledOnce()
})

it('opens the release when the install finishes', async () => {
  startInstall()
  await act(async () => install.finish({ name: 'redis' }))
  act(() => { vi.advanceTimersByTime(1500) })
  expect(onSuccess).toHaveBeenCalledWith('redis', 'redis')
})

it('leaves the page alone when an install finishes after the wizard was closed', async () => {
  startInstall()
  press('Close')
  expect(onClose).toHaveBeenCalledOnce()
  await act(async () => install.finish({ name: 'redis' }))
  act(() => { vi.advanceTimersByTime(1500) })
  expect(onSuccess).not.toHaveBeenCalled()
})
