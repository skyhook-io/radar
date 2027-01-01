// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { ResourceActionsBar } from './ResourceActionsBar'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const cron = '0 9 * * *'

it.each([
  ['no schedule', undefined, false],
  ['only windows', [{ cron, window: '1h' }, { cron, window: '30m' }], true],
  ['a schedule without a window', [{ cron, window: '1h' }, { cron }], false],
  ['the default window', [{ cron, window: '0s' }], false],
])('says Reconcile can be skipped only when every schedule has a window: %s', (_, schedule, skips) => {
  vi.useFakeTimers()
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  act(() => root.render(
    <ResourceActionsBar
      resource={{ kind: 'resourcesetinputproviders', name: 'prs', namespace: 'flux-system' }}
      data={{ apiVersion: 'fluxcd.controlplane.io/v1', metadata: { name: 'prs', namespace: 'flux-system' }, spec: { schedule } }}
      onFluxReconcile={() => {}}
    />,
  ))
  const button = [...host.querySelectorAll('button')].find(b => b.textContent?.trim() === 'Reconcile')!
  act(() => {
    button.dispatchEvent(new MouseEvent('mouseover', { bubbles: true, relatedTarget: document.body }))
    vi.advanceTimersByTime(500)
  })
  const shown = document.body.textContent ?? ''
  expect(shown).toContain('Trigger reconciliation')
  expect(shown.includes('skips it outside the schedule windows')).toBe(skips)
  act(() => root.unmount())
  host.remove()
  vi.useRealTimers()
})
