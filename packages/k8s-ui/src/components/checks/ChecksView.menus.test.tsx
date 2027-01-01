// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ChecksView } from './ChecksView'
import type { Check, EffectiveCheckFinding } from './types'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let host: HTMLDivElement
let root: Root
beforeEach(() => { host = document.createElement('div'); document.body.append(host); root = createRoot(host) })
afterEach(() => { act(() => root.unmount()); host.remove() })

function check(cluster: string): Check {
  const finding: EffectiveCheckFinding = {
    source: 'radar_builtin',
    resource: { cluster_id: cluster, group: '', kind: 'Secret', namespace: 'test', name: 'cert' },
    checkID: 'tlsCertificateExpiry', category: 'Reliability', originalSeverity: 'danger',
    effectiveSeverity: 'high', message: 'expires soon',
    state: { visibility: 'visible', source: 'detector_default', scoreImpact: 'counts', alertImpact: 'alerts', complianceImpact: 'counts' },
  }
  return {
    id: cluster, source: 'radar_builtin', subject: finding.resource,
    checkID: 'tlsCertificateExpiry', category: 'Reliability', effectiveSeverity: 'high',
    title: 'TLS certificate expiring', message: finding.message, affectedFindings: 1,
    affectedResources: 1, representativeFinding: finding, findings: [finding],
  }
}

// The parts of a click the browser sends, in order. A menu that closes on the
// first one never receives the last.
function mouseClick(el: Element) {
  act(() => { el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true })) })
  if (!el.isConnected || el.closest('[inert]')) return
  act(() => { el.dispatchEvent(new MouseEvent('click', { bubbles: true })) })
}

it('hides a check when its menu item is clicked with the mouse', () => {
  const onHideCheck = vi.fn()
  act(() => root.render(<ChecksView checks={[check('one')]} catalog={{}} anyData onHideCheck={onHideCheck} />))
  const trigger = host.querySelector('button[aria-label="More actions"]')!
  const row = trigger.closest('[role="button"]')!
  const wasOpen = row.getAttribute('aria-expanded')
  mouseClick(trigger)
  mouseClick(document.querySelector('[role="menuitem"]')!)
  expect(onHideCheck).toHaveBeenCalledWith('tlsCertificateExpiry', 'TLS certificate expiring')
  expect(row.getAttribute('aria-expanded')).toBe(wasOpen)
})

it('keeps the cluster list open while the list itself scrolls', () => {
  act(() => root.render(<ChecksView checks={[check('one'), check('two')]} catalog={{}} anyData clusterLabel={(c) => c.subject.cluster_id} />))
  const button = [...host.querySelectorAll('button')].find(b => b.textContent?.trim() === 'Clusters')!
  mouseClick(button)
  const list = document.querySelector('[data-cluster-menu]')!
  act(() => { list.dispatchEvent(new Event('scroll')) })
  expect(button.getAttribute('aria-expanded')).toBe('true')
  act(() => { document.dispatchEvent(new Event('scroll')) })
  expect(button.getAttribute('aria-expanded')).toBe('false')
})
