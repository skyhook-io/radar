// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import type { Issue } from '@skyhook-io/k8s-ui'
import { CloudAlertPrompt } from './CloudAlertPrompt'
import { OPEN_CLOUD_FUNNEL_EVENT, readOpenRequest } from './cloudHints'
import { clearHintMemory } from './hintStorage'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root

const issue = (id: string) =>
  ({ id, kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'checkout', category: 'crashloop' }) as unknown as Issue

beforeEach(() => {
  window.localStorage.clear()
  window.sessionStorage.clear()
  clearHintMemory()
  const element = document.createElement('div')
  document.body.appendChild(element)
  root = createRoot(element)
})

afterEach(async () => {
  await act(async () => root.unmount())
  document.body.replaceChildren()
})

async function render(...ids: string[]) {
  await act(async () => {
    root.render(<>{ids.map(id => <div key={id} data-issue={id}><CloudAlertPrompt issue={issue(id)} context="kind-a" /></div>)}</>)
  })
}

function button(scope: ParentNode, name: string) {
  return [...scope.querySelectorAll('button')].find(b => b.textContent === name || b.getAttribute('aria-label') === name)
}

describe('CloudAlertPrompt', () => {
  it('is an Alerts section like the rest of the issue body', async () => {
    await render('a')
    expect(document.querySelector('section h4')?.textContent).toBe('Alerts')
    expect(document.body.textContent).toContain('Get alerted when this happens again with Radar Cloud.')
  })

  it('opens the alert dialog for this issue on this cluster', async () => {
    await render('a')
    const requests: ReturnType<typeof readOpenRequest>[] = []
    const listener = (event: Event) => requests.push(readOpenRequest(event))
    window.addEventListener(OPEN_CLOUD_FUNNEL_EVENT, listener)
    await act(async () => button(document, 'Set up alert')!.click())
    window.removeEventListener(OPEN_CLOUD_FUNNEL_EVENT, listener)
    expect(requests).toHaveLength(1)
    expect(requests[0].entry).toBe('alert-issue')
    expect(requests[0].alert).toMatchObject({ intent: 'alert', issueId: 'a', categoryRaw: 'crashloop', name: 'checkout', context: 'kind-a' })
  })

  it('hides for one issue with the X and for every issue with "Don\'t show again"', async () => {
    await render('a', 'b')
    await act(async () => button(document.querySelector('[data-issue="a"]')!, 'Hide for this issue')!.click())
    expect(document.querySelector('[data-issue="a"] section')).toBeNull()
    expect(document.querySelector('[data-issue="b"] section')).not.toBeNull()

    await act(async () => button(document.querySelector('[data-issue="b"]')!, "Don't show again")!.click())
    await act(async () => root.render(<></>))
    await render('c')
    expect(document.querySelector('section')).toBeNull()
  })
})
