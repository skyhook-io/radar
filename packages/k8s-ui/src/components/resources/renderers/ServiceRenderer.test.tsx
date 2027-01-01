import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import { OperationalIssuesShownContext } from '../../ui/drawer-components'
import { ServiceRenderer } from './ServiceRenderer'

const data = { metadata: { name: 'web', namespace: 'team' }, spec: { selector: { app: 'web' } } }
const props = { data, onCopy: () => {}, copied: null }
const slice = (name: string, ready = true) => ({
  metadata: { name },
  addressType: 'IPv4',
  endpoints: [{ addresses: ['10.0.0.1'], conditions: { ready } }],
})

it('renders supplied slices for a selector Service when the host enables the inventory', () => {
  const html = renderToStaticMarkup(<ServiceRenderer {...props} endpointSlicesEnabled endpointSlices={[slice('published', false)]} />)
  expect(html).toContain('EndpointSlices')
  expect(html).toContain('published')
  expect(html).toContain('0/1')
  expect(html).not.toContain('Showing the first')
})

it('keeps the section hidden for selector Services unless the host enables it', () => {
  expect(renderToStaticMarkup(<ServiceRenderer {...props} endpointSlices={[slice('published')]} />)).not.toContain('EndpointSlices')
  const selectorless = { ...data, spec: {} }
  expect(renderToStaticMarkup(<ServiceRenderer {...props} data={selectorless} endpointSlices={[slice('manual')]} />)).toContain('manual')
})

it('separates unavailable, loading and ready-empty inventory', () => {
  const error = renderToStaticMarkup(<ServiceRenderer {...props} endpointSlicesEnabled endpointSlices={[]} endpointSlicesError="Read denied" />)
  expect(error).toContain('EndpointSlice inventory unavailable')
  expect(error).toContain('Read denied')
  expect(error).not.toContain('No EndpointSlices found')
  expect(renderToStaticMarkup(<ServiceRenderer {...props} endpointSlicesEnabled endpointSlicesLoading />)).toContain('Loading EndpointSlices')
  expect(renderToStaticMarkup(<ServiceRenderer {...props} endpointSlicesEnabled endpointSlices={[]} />)).toContain('No EndpointSlices found')
})

it('explains an empty Service by the DaemonSet that no node matches', () => {
  const html = renderToStaticMarkup(<ServiceRenderer {...props} endpointSlicesEnabled endpointSlices={[]} idleDaemonSets={['exporter']} />)
  expect(html).toContain('No matching nodes')
  expect(html).toContain('exporter')
  expect(renderToStaticMarkup(<ServiceRenderer {...props} endpointSlicesEnabled endpointSlices={[]} />)).not.toContain('No matching nodes')
})

it('says when the inventory was cut off', () => {
  const html = renderToStaticMarkup(<ServiceRenderer {...props} endpointSlicesEnabled endpointSlicesTruncated endpointSlices={[slice('a'), slice('b')]} />)
  expect(html).toContain('Showing the first 2 EndpointSlices.')
})

it('does not show slice inventory for ExternalName even when supplied', () => {
  expect(renderToStaticMarkup(<ServiceRenderer {...props} data={{ ...data, spec: { type: 'ExternalName', externalName: 'example.org' } }} endpointSlicesEnabled endpointSlices={[]} />)).not.toContain('EndpointSlices')
})

const loadBalancer = (annotations: Record<string, string>, ip?: string) => ({
  metadata: { ...data.metadata, annotations },
  spec: { ...data.spec, type: 'LoadBalancer' },
  status: { loadBalancer: ip ? { ingress: [{ ip }] } : {} },
})
const announcements = (items: any[], gaps: any[] = []) => ({ data: { items, gaps, truncated: false } })

it('shows the pool a pending Service asked for, and no MetalLB section otherwise', () => {
  const html = renderToStaticMarkup(<ServiceRenderer {...props} data={loadBalancer({ 'metallb.io/address-pool': 'small' })} />)
  expect(html).toContain('Requested pool')
  expect(html).toContain('small')
  expect(renderToStaticMarkup(<ServiceRenderer {...props} data={loadBalancer({})} />)).not.toContain('MetalLB')
})

it('names the announcing node, and does not present BGP configuration as a live session', () => {
  const assigned = loadBalancer({ 'metallb.io/ip-allocated-from-pool': 'small' }, '172.18.0.10')
  const l2 = renderToStaticMarkup(<ServiceRenderer {...props} data={assigned} metalLBAnnouncements={announcements([{ mode: 'layer2', node: 'node-a', interfaces: ['eth0'] }])} />)
  expect(l2).toContain('Announced by')
  expect(l2).toContain('node-a')
  expect(l2).toContain('on eth0')
  expect(l2).not.toContain('sessions')
  const bgp = renderToStaticMarkup(<ServiceRenderer {...props} data={assigned} metalLBAnnouncements={announcements([{ mode: 'bgp', node: 'node-b', peers: ['tor'] }])} />)
  expect(bgp).toContain('to tor')
  expect(bgp).toContain('report whether the sessions are up')
})

it('says no node announces only when both modes were read', () => {
  const assigned = loadBalancer({ 'metallb.io/ip-allocated-from-pool': 'small' }, '172.18.0.10')
  expect(renderToStaticMarkup(<ServiceRenderer {...props} data={assigned} metalLBAnnouncements={announcements([])} />)).toContain('reported a node for this Service')
  const denied = renderToStaticMarkup(<ServiceRenderer {...props} data={assigned} metalLBAnnouncements={announcements([], [{ mode: 'layer2', reason: 'user_forbidden' }])} />)
  expect(denied).not.toContain('reported a node for this Service')
  expect(denied).toContain('have permission')
})

it('leaves a pending address to the issue when one is shown', () => {
  const pending = <ServiceRenderer {...props} data={loadBalancer({})} />
  expect(renderToStaticMarkup(pending)).toContain('Load Balancer Pending')
  // The issue shown may be another one, so the Service still says it is pending.
  const withIssue = renderToStaticMarkup(<OperationalIssuesShownContext.Provider value>{pending}</OperationalIssuesShownContext.Provider>)
  expect(withIssue).not.toContain('Load Balancer Pending')
  expect(withIssue).toMatch(/Load Balancer<.*?>Pending</)
})
