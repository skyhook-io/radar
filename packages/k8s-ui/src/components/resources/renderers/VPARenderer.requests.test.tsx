// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it } from 'vitest'
import { VPARenderer } from './VPARenderer'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
let container: HTMLDivElement | undefined
afterEach(() => { container?.remove(); container = undefined })

function render(targetRequests?: any) {
  container = document.createElement('div')
  document.body.appendChild(container)
  const vpa = {
    metadata: { namespace: 'shop', name: 'web' },
    spec: { targetRef: { apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' }, updatePolicy: { updateMode: 'Off' } },
    status: { recommendation: { containerRecommendations: [
      { containerName: 'app', target: { cpu: '25m', memory: '100Mi' } },
      { containerName: 'sidecar', target: { cpu: '10m', memory: '20Mi' } },
    ] } },
  }
  act(() => { createRoot(container!).render(<VPARenderer data={vpa} targetRequests={targetRequests} />) })
  return container
}

function requestedRow(el: HTMLElement, i: number) {
  const row = [...el.querySelectorAll('tr')].filter(tr => tr.textContent?.startsWith('Requested'))[i]
  return row ? [...row.querySelectorAll('td')].map(td => td.textContent) : undefined
}

describe('VPARenderer requested row', () => {
  it('shows each container\'s declared requests above the target', () => {
    const el = render({ app: { cpu: '100m', memory: '128Mi' }, sidecar: { cpu: '5m' } })
    expect(requestedRow(el, 0)).toEqual(['Requested', '100m', '128 MiB'])
    expect(requestedRow(el, 1)).toEqual(['Requested', '5m', 'not set'])
  })
  it('leaves the row out while the target is unknown', () => {
    expect(requestedRow(render(undefined), 0)).toBeUndefined()
  })
})
