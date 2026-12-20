// @vitest-environment jsdom
//
// A reader must not take [REDACTED] for something that the app wrote.
import { act, type ComponentProps } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { LogCore } from './LogCore'

vi.mock('react-virtuoso', () => ({ Virtuoso: () => null }))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let root: Root
let element: HTMLDivElement
beforeEach(() => {
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} })
  element = document.createElement('div')
  document.body.appendChild(element)
  root = createRoot(element)
})
afterEach(async () => {
  await act(async () => root.unmount())
  element.remove()
  vi.unstubAllGlobals()
})

const noop = () => {}

async function render(content: string) {
  const entry = {
    id: 1, timestamp: '2026-11-01T05:30:00Z', content, container: 'app',
    isJson: false, isLogfmt: false, level: 'info', levelSource: 'keyword',
  } satisfies ComponentProps<typeof LogCore>['entries'][number]
  await act(async () => root.render(
    <LogCore entries={[entry]} isLoading={false} isStreaming={false} isFollowing={false}
      onStopStream={noop} onRefresh={noop} onDownload={noop} />,
  ))
}

it('says that Radar hides secrets once a line has a hidden value', async () => {
  await render('connected to db')
  expect(element.textContent).not.toContain('Radar shows [REDACTED]')
  await render('connecting with password=[REDACTED]')
  expect(element.textContent).toContain('Radar shows [REDACTED] in place of passwords, keys and tokens')
})
