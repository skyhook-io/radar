import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { controlNamespacesOf, flowOwners, invalidOutputRefs, loggingsReadComplete } from './LoggingFlowHostRenderer'

describe('controlNamespacesOf', () => {
  it('lists each Logging control namespace once', () => {
    expect(controlNamespacesOf([{ spec: { controlNamespace: 'a' } }, { spec: { controlNamespace: 'a' } }, { spec: {} }], true)).toEqual(['a'])
  })
  it('is empty when a complete read found no Logging', () => {
    expect(controlNamespacesOf([], true)).toEqual([])
  })
  it('is undefined while unknown, so the drawer claims nothing', () => {
    expect(controlNamespacesOf(undefined, true)).toBeUndefined()
    expect(controlNamespacesOf([{ spec: { controlNamespace: 'a' } }], false)).toBeUndefined()
  })
  it('counts only the Loggings with the flow\'s loggingRef', () => {
    const loggings = [{ spec: { controlNamespace: 'a' } }, { spec: { loggingRef: 'second', controlNamespace: 'b', allowClusterResourcesFromAllNamespaces: true } }]
    expect(controlNamespacesOf(loggings, true)).toEqual(['a'])
    expect(controlNamespacesOf(loggings, true, 'second')).toBeUndefined()
    expect(controlNamespacesOf(loggings, true, 'none')).toEqual([])
  })
  it('is undefined when a Logging takes cluster resources from every namespace', () => {
    expect(controlNamespacesOf([{ spec: { controlNamespace: 'a', allowClusterResourcesFromAllNamespaces: true } }], true)).toBeUndefined()
  })
})

describe('flowOwners', () => {
  const flow = { kind: 'Flow', metadata: { name: 'app', namespace: 'team' }, spec: {} }
  const owns = (logging: any, f: any = flow) => flowOwners(f, [logging])?.length
  it('follows the namespaces a Logging watches', () => {
    expect(owns({ spec: {} })).toBe(1)
    expect(owns({ spec: { watchNamespaces: ['team'] } })).toBe(1)
    expect(owns({ spec: { watchNamespaces: ['other'] } })).toBe(0)
    expect(owns({ spec: { watchNamespaces: ['other'], watchNamespaceSelector: {} } })).toBe(1)
    expect(owns({ spec: { watchNamespaces: ['other'] }, status: { watchNamespaces: ['*'] } })).toBe(1)
    expect(owns({ spec: { loggingRef: 'second' } })).toBe(0)
  })
  it('is unknown when only a selector could admit the Flow', () => {
    const watchNamespaceSelector = { matchLabels: { logs: 'on' } }
    expect(owns({ spec: { watchNamespaceSelector } })).toBeUndefined()
    expect(owns({ spec: { watchNamespaceSelector }, status: { watchNamespaces: ['other'] } })).toBe(0)
  })
  it('takes a ClusterFlow by control namespace', () => {
    const clusterFlow = { ...flow, kind: 'ClusterFlow' }
    expect(owns({ spec: { controlNamespace: 'team', watchNamespaces: ['x'] } }, clusterFlow)).toBe(1)
    expect(owns({ spec: { controlNamespace: 'logging' } }, clusterFlow)).toBe(0)
    expect(owns({ spec: { controlNamespace: 'logging', allowClusterResourcesFromAllNamespaces: true } }, clusterFlow)).toBe(1)
  })
})

describe('invalidOutputRefs', () => {
  const flow = { kind: 'Flow', metadata: { name: 'app', namespace: 'team' }, spec: { globalOutputRefs: ['loki'], localOutputRefs: ['out'] } }
  const logging = (controlNamespace: string, spec: any = {}) => ({ spec: { controlNamespace, ...spec } })
  const output = (namespace: string, name: string, spec: any = {}) => ({ metadata: { name, namespace }, spec })
  const none = { missing: [], protectedRefs: [] }
  it('names refs no output of the Flow\'s Logging backs', () => {
    expect(invalidOutputRefs(flow, [logging('logging')], [output('logging', 'loki', { loggingRef: 'other' })], [output('team', 'out')]).missing).toEqual(['ClusterOutput loki'])
    expect(invalidOutputRefs(flow, [logging('logging')], [output('logging', 'loki')], [output('other', 'out')]).missing).toEqual(['Output out'])
    expect(invalidOutputRefs(flow, [logging('logging')], [output('team', 'loki')], undefined).missing).toEqual(['ClusterOutput loki'])
    expect(invalidOutputRefs(flow, [logging('logging', { allowClusterResourcesFromAllNamespaces: true })], [output('team', 'loki')], undefined)).toEqual(none)
  })
  it('names protected ClusterOutputs a namespaced Flow uses', () => {
    const outs = [output('logging', 'loki', { protected: true })]
    expect(invalidOutputRefs(flow, [logging('logging')], outs, undefined)).toEqual({ missing: [], protectedRefs: ['loki'] })
    expect(invalidOutputRefs({ ...flow, kind: 'ClusterFlow', metadata: { namespace: 'logging' } }, [logging('logging')], outs, undefined)).toEqual(none)
  })
  it('ignores the outputs of a Logging that shares the ref but does not watch the Flow', () => {
    const loggings = [logging('logging-a', { watchNamespaces: ['team'] }), logging('logging-b', { watchNamespaces: ['other'] })]
    expect(invalidOutputRefs(flow, loggings, [output('logging-b', 'loki')], undefined).missing).toEqual(['ClusterOutput loki'])
    expect(invalidOutputRefs(flow, loggings, [output('logging-a', 'loki', { protected: true }), output('logging-b', 'loki')], undefined).protectedRefs).toEqual(['loki'])
  })
  it('is valid while one Logging that takes the Flow can render it', () => {
    expect(invalidOutputRefs(flow, [logging('logging-a'), logging('logging-b')], [output('logging-b', 'loki')], undefined)).toEqual(none)
  })
  it('claims nothing it did not read, or without a Logging', () => {
    expect(invalidOutputRefs(flow, [logging('logging')], undefined, undefined)).toEqual(none)
    expect(invalidOutputRefs(flow, undefined, [], [])).toEqual(none)
    expect(invalidOutputRefs(flow, [], [], [])).toEqual(none)
  })
})

describe('loggingsReadComplete', () => {
  it('trusts only a read that says it is complete', () => {
    expect(loggingsReadComplete({ isError: false, coverage: { status: 'complete' } })).toBe(true)
    expect(loggingsReadComplete({ isError: false, coverage: { status: 'partial' } })).toBe(false)
    expect(loggingsReadComplete({ isError: false, coverage: { status: 'complete', narrowedBy: ['user_access'] } })).toBe(false)
    expect(loggingsReadComplete({ isError: false, coverage: undefined })).toBe(false) // an older Radar's bare array
    expect(loggingsReadComplete({ isError: true, coverage: { status: 'complete' } })).toBe(false)
  })
})

describe('LoggingFlowHostRenderer', () => {
  it('says when it could not read the outputs instead of looking checked', async () => {
    vi.resetModules()
    vi.doMock('../../../api/client', () => ({
      useResources: (kind: string) => kind === 'clusteroutputs'
        ? { data: undefined, error: new Error('boom'), isError: true }
        : { data: [], error: null, isError: false, coverage: { status: 'complete' } },
    }))
    const { LoggingFlowHostRenderer: Host } = await import('./LoggingFlowHostRenderer')
    const html = renderToStaticMarkup(<Host data={{ kind: 'ClusterFlow', metadata: { name: 'all', namespace: 'logging' }, spec: { globalOutputRefs: ['loki'] } }} />)
    expect(html).toContain('Could not check whether this flow&#x27;s outputs exist: boom')
    expect(html).not.toContain('Invalid ClusterFlow')
    vi.doUnmock('../../../api/client')
  })
})
