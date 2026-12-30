// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { CNPGLogicalPathView } from './CNPGLogicalPath'
import type { CNPGLogicalPath } from './logicalReplication'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

afterEach(() => {
  document.body.innerHTML = ''
  vi.useRealTimers()
})

const path: CNPGLogicalPath = {
  subscription: { namespace: 'db', name: 'sub', cluster: 'pg', applied: true },
  externalCluster: { name: 'upstream', declared: true, subscriberVisible: true },
  publisher: { kind: 'external', reason: 'the external cluster names no host' },
  publication: { name: 'pub' },
  slot: { name: 'sub' },
  failover: { text: 'unknown', tone: 'unknown' },
}

describe('CNPGLogicalPathView', () => {
  it('says unknown parts of the path in words, never as "?"', () => {
    const html = renderToStaticMarkup(<CNPGLogicalPathView path={path} />)
    expect(html).toContain('external cluster upstream')
    expect(html).toContain('database unknown')
    expect(html).not.toMatch(/upstream<\/span>\/\?|\/\?/)
  })

  it('keeps raw CRD host paths and pg_stat_subscription details out of inline copy and distinguishes undeclared/unset external clusters', () => {
    const declared = renderToStaticMarkup(<CNPGLogicalPathView path={path} />)
    const host = document.createElement('div')
    host.innerHTML = declared
    expect(host.textContent).toContain('From external cluster upstream')
    expect(host.textContent).toContain('Apply errors and replication lag are not reported')
    expect(host.textContent).not.toContain('spec.externalClusters[')
    expect(host.textContent).not.toContain('pg_stat_subscription')

    const undeclared = renderToStaticMarkup(
      <CNPGLogicalPathView path={{ ...path, externalCluster: { name: 'missing-ext', declared: false, subscriberVisible: true } }} />,
    )
    expect(undeclared).toContain('Subscription references missing-ext')
    expect(undeclared).not.toContain('From external cluster missing-ext')

    const unset = renderToStaticMarkup(
      <CNPGLogicalPathView path={{ ...path, externalCluster: { declared: false, subscriberVisible: true } }} />,
    )
    expect(unset).toContain('The Subscription does not name an external cluster')
    expect(unset).not.toContain('No external cluster configured on the subscriber')
  })

  it('distinguishes an unreadable subscriber Cluster from a missing externalCluster in the hover tooltip', () => {
    vi.useFakeTimers()
    const hoverText = (externalCluster: CNPGLogicalPath['externalCluster']) => {
      const host = document.createElement('div')
      document.body.appendChild(host)
      const root = createRoot(host)
      act(() => root.render(<CNPGLogicalPathView path={{ ...path, externalCluster }} />))
      const trigger = [...host.querySelectorAll('span')].find((el) => el.textContent === `Subscription references ${externalCluster.name}`)!
      act(() => {
        trigger.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }))
        vi.advanceTimersByTime(350)
      })
      const tooltip = document.body.querySelector('[role="tooltip"]')?.textContent ?? ''
      act(() => root.unmount())
      host.remove()
      return tooltip
    }

    const unreadableTip = hoverText({ name: 'upstream', declared: false, subscriberVisible: false })
    expect(unreadableTip).toContain('subscriber Cluster is not visible')
    expect(unreadableTip).not.toContain('not found')

    const missingTip = hoverText({ name: 'upstream', declared: false, subscriberVisible: true })
    expect(missingTip).toContain("not found in subscriber's spec.externalClusters")
  })

  it('makes detail tooltips keyboard-focusable with aria-description', () => {
    const html = renderToStaticMarkup(
      <CNPGLogicalPathView
        path={{ ...path, failover: { text: 'Enabled', tone: 'healthy', source: 'Declared config', detail: 'From spec.replicationSlots.highAvailability' } }}
        slot={{ text: 'active', tone: 'healthy', source: 'Publisher primary', detail: 'From /pg/status' }}
      />,
    )
    expect(html).toContain('aria-description="Subscriber spec.externalClusters[upstream].connectionParameters.host"')
    expect(html).toContain('aria-description="From /pg/status"')
    expect(html).toContain('aria-description="From spec.replicationSlots.highAvailability"')
    expect(html).toContain('aria-description="CloudNativePG&#x27;s default exporter does not query pg_stat_subscription"')
    expect(html.match(/tabindex="0"/g)?.length).toBeGreaterThanOrEqual(4)
  })
})
