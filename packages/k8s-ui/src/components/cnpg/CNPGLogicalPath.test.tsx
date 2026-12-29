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
    expect(declared).toContain('From external cluster upstream')
    expect(declared).toContain('Apply errors and replication lag are not reported')
    expect(declared).not.toContain('spec.externalClusters[')
    expect(declared).not.toContain('pg_stat_subscription')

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
})
