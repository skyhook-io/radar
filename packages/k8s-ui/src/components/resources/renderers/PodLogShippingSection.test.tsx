import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { PodLogShippingSection } from './PodLogShippingSection'
import type { LogShipping, LogRoute } from '../../../types/core'

const flow = (patch: Partial<LogRoute>): LogRoute => ({
  provider: 'logging-operator', kind: 'ClusterFlow', group: 'logging.banzaicloud.io', namespace: 'logging-system', name: 'optin', selected: false, uncertain: false, ignored: false, excluded: false,
  unmet: [], hasFilters: false, destinations: [{ kind: 'ClusterOutput', namespace: 'logging-system', name: 'loki', type: 'loki', found: true, active: true }], ...patch,
})
const answer = (patch: Partial<LogShipping>): LogShipping => ({ providers: ['logging-operator'], routes: [], shipped: false, uncertain: false, readErrors: [], ...patch })
const render = (data: LogShipping | null, error: Error | null = null) =>
  renderToString(<PodLogShippingSection data={data} loading={false} error={error} />).replace(/<!-- -->/g, '')

describe('PodLogShippingSection', () => {
  it('lists selecting Flows first with outputs', () => {
    const html = render(answer({ shipped: true, routes: [flow({ selected: true, delivers: true })] }))
    expect(html).toContain('Routed to an active output by')
    expect(html).toContain('optin')
    expect(html).toContain('loki')
  })
  it('warns that a filtering Flow may drop lines', () => {
    expect(render(answer({ shipped: true, routes: [flow({ selected: true, delivers: true, hasFilters: true })] }))).toContain('This ClusterFlow filters records; some lines may be dropped.')
  })
  it('names the closest Flow when none selects', () => {
    const html = render(answer({ routes: [
      flow({ name: 'far', unmet: ['label a=1', 'label b=2'] }),
      flow({ name: 'optin', unmet: ['label example.com/loki-logs=true'] }),
    ] }))
    expect(html).toContain('No Logging operator Flow selects this pod.')
    expect(html).not.toContain('lost with the pod')
    expect(html).toContain('Closest match: optin')
    expect(html).toContain('label example.com/loki-logs=true')
  })
  it('says may be selected when uncertain', () => {
    const html = render(answer({ uncertain: true, routes: [flow({ uncertain: true })] }))
    expect(html).toContain('may be selected')
    expect(html).not.toContain('No Logging operator Flow selects')
  })
  it('never says not shipped when Flows were unread', () => {
    const html = render(answer({ readErrors: [{ group: 'logging.banzaicloud.io', resource: 'clusterflows' }], routes: [flow({ unmet: ['label x=1'] })] }))
    expect(html).toContain('Radar could not read ClusterFlows')
    expect(html).not.toContain('No Logging operator Flow selects')
  })
  it('says a selected Flow delivers nothing, and why', () => {
    const html = render(answer({ routes: [flow({ selected: true, delivers: false, active: false })] }))
    expect(html).toContain('Selected, but its logs go nowhere')
    expect(html).toContain('the ClusterFlow is inactive')
    expect(html).not.toContain('Routed to an active output by')
    expect(html).not.toContain('No Logging operator Flow selects')
    const missing = render(answer({ routes: [flow({ selected: true, delivers: false, destinations: [{ kind: 'ClusterOutput', name: 'loki', found: false }] })] }))
    expect(missing).toContain('no destination it names exists and is active')
  })
  it('never offers an excluding Flow as the closest match', () => {
    const html = render(answer({ routes: [flow({ name: 'no-debug', excluded: true }), flow({ name: 'optin', unmet: ['label a=1'] })] }))
    expect(html).toContain('Closest match: optin')
    expect(html).toContain('Excluded by no-debug')
  })
  it('links outputs with the namespace the server resolved, and not when it is unknown', () => {
    const navigated: any[] = []
    const html = renderToString(<PodLogShippingSection data={answer({ shipped: true, routes: [flow({ selected: true, delivers: true, destinations: [
      { kind: 'ClusterOutput', namespace: 'logging-system', name: 'loki', type: 'loki', found: true, active: true },
      { kind: 'ClusterOutput', name: 'gone', found: false },
    ] })] })} loading={false} error={null} onNavigate={(r) => navigated.push(r)} />)
    expect(html).toMatch(/<button[^>]*>loki \(loki\)/)
    expect(html).not.toMatch(/<button[^>]*>gone/)
  })
  it('names unread destination kinds', () => {
    const html = render(answer({ readErrors: [{ group: 'logging.banzaicloud.io', resource: 'clusteroutputs' }], routes: [flow({ selected: true })] }))
    expect(html).toContain('Radar could not read ClusterOutputs')
  })
  it('renders nothing when not installed', () => {
    expect(render(answer({ providers: [] }))).toBe('')
  })
  it('shows a failed request as an alert, not as not shipped', () => {
    const html = render(null, new Error('boom'))
    expect(html).toContain('boom')
    expect(html).not.toContain('No Logging operator Flow selects')
  })
  it('keeps no earlier answer after a failed refresh', () => {
    const html = render(answer({ shipped: true, routes: [flow({ selected: true, delivers: true })] }), new Error('boom'))
    expect(html).toContain('Could not read log shipping')
    expect(html).not.toContain('Routed to an active output by')
  })
  it('calls an output several Loggings resolve differently neither found nor missing', () => {
    const html = render(answer({ uncertain: true, routes: [flow({ uncertain: true, destinations: [{ kind: 'ClusterOutput', name: 'loki', found: false, unresolved: true }] })] }))
    expect(html).toContain('differs by Logging')
    expect(html).not.toContain('not found')
  })
  it('says when an unchecked Flow may stop the Logging', () => {
    const routes = [flow({ selected: true, delivers: true, renderUnverified: true })]
    expect(render(answer({ uncertain: true, routes }))).toContain('check every Flow its Logging may process')
  })
  it('says an output of a kind Radar could not read is not read, not missing', () => {
    const html = render(answer({ readErrors: [{ group: 'logging.banzaicloud.io', resource: 'clusteroutputs' }], routes: [flow({ selected: true, destinations: [{ kind: 'ClusterOutput', namespace: 'logging-system', name: 'loki', found: false }] })] }))
    expect(html).toContain('not read')
    expect(html).not.toContain('not found')
  })
  it('names the default flow that ships what no Flow selects', () => {
    const html = render(answer({ shipped: true, routes: [
      flow({ kind: 'Logging', namespace: '', name: 'default', fallback: true, selected: true, delivers: true }),
      flow({ name: 'optin', unmet: ['label x=1'] }),
    ] }))
    expect(html).toContain('Routed to an active output by')
    expect(html).toContain('default flow of Logging default')
    expect(html).not.toContain('No Logging operator Flow selects')
  })
  it('says why a Flow is invalid', () => {
    const html = render(answer({ routes: [flow({ ignored: true, invalid: 'match and selectors are both set' })] }))
    expect(html).toContain('ClusterFlow optin is invalid: match and selectors are both set')
    expect(html).not.toContain('rejected')
  })
  it('says a route of a Logging the operator cannot render may ship', () => {
    const html = render(answer({ uncertain: true, routes: [flow({ uncertain: true, renderBlocked: true }), flow({ name: 'bad', ignored: true, invalid: 'it names Output gone', renderBlocked: true })] }))
    expect(html).toContain('May be shipped by')
    expect(html).toContain('skipInvalidResources')
    expect(html).toContain('ClusterFlow bad is invalid: it names Output gone')
  })
  it('says the pod asks the collector to drop its logs', () => {
    const html = render(answer({ uncertain: true, excludeAnnotation: 'fluentbit.io/exclude', routes: [flow({ selected: true, delivers: true })] }))
    expect(html).toContain('fluentbit.io/exclude')
    expect(html).toContain('K8S-Logging.Exclude')
  })
})
