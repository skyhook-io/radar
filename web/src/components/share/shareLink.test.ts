import { afterEach, describe, expect, it } from 'vitest'
import {
  cloudViewUrl,
  drawerSharePath,
  hideCloudShare,
  isCloudShareHidden,
  isLoopbackHostname,
  issueSharePath,
  resetCloudShareHiddenForTests,
} from './shareLink'

describe('drawerSharePath', () => {
  const pod = { kind: 'pods', namespace: 'shop', name: 'checkout-0' }

  it('keeps the address when it already names the resource, with its namespace and filters', () => {
    const location = { pathname: '/resources/pods', search: '?namespaces=shop&q=checkout&resource=shop%2Fcheckout-0&full=1&tab=yaml' }
    expect(drawerSharePath(pod, location)).toBe('/resources/pods?namespaces=shop&q=checkout&resource=shop%2Fcheckout-0&full=1&tab=yaml')
  })

  it('opens the resource itself when the drawer sits over another page', () => {
    const location = { pathname: '/topology', search: '?namespaces=shop&mode=architecture' }
    expect(drawerSharePath(pod, location)).toBe('/resources/pods?resource=shop%2Fcheckout-0')
  })

  it('does not reuse the address of another resource with the same name in another group', () => {
    const service = { kind: 'services', group: 'serving.knative.dev', namespace: 'shop', name: 'web' }
    const location = { pathname: '/resources/services', search: '?resource=shop%2Fweb' }
    expect(drawerSharePath(service, location)).toBe('/resources/services?resource=shop%2Fweb&apiGroup=serving.knative.dev')
  })

  it('links a cluster-scoped resource by name alone', () => {
    expect(drawerSharePath({ kind: 'nodes', name: 'node-a' }, { pathname: '/home', search: '' })).toBe('/resources/nodes?resource=node-a')
  })
})

describe('issueSharePath', () => {
  it('addresses a workload issue within the resource while keeping the namespace view', () => {
    const path = issueSharePath('abc123', { pathname: '/issues', search: '?namespaces=shop' }, {
      kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'checkout',
    })
    expect(path).toBe('/issues?namespaces=shop&kind=Deployment&apiGroup=apps&resource=shop%2Fcheckout&issue=abc123')
  })

  it('keeps the Issues page filters and adds the issue', () => {
    expect(issueSharePath('abc123', { pathname: '/issues', search: '?namespaces=shop&severity=critical' })).toBe(
      '/issues?namespaces=shop&severity=critical&issue=abc123',
    )
  })

  it('replaces a different linked issue', () => {
    expect(issueSharePath('new', { pathname: '/issues', search: '?issue=old' })).toBe('/issues?issue=new')
  })

  it('carries only the namespace view from another page', () => {
    expect(issueSharePath('abc123', { pathname: '/resources/pods', search: '?namespaces=shop&resource=shop%2Fa' })).toBe(
      '/issues?namespaces=shop&issue=abc123',
    )
  })
})

describe('isLoopbackHostname', () => {
  it.each(['localhost', 'LOCALHOST', 'radar.localhost', '127.0.0.1', '127.1.2.3', '::1', '[::1]'])('%s is loopback', (host) => {
    expect(isLoopbackHostname(host)).toBe(true)
  })

  it.each(['radar.example.com', '10.0.0.5', '192.168.1.20', '0.0.0.0', 'localhost.example.com', '128.0.0.1', 'radar'])(
    '%s is reachable by others',
    (host) => {
      expect(isLoopbackHostname(host)).toBe(false)
    },
  )
})

describe('cloudViewUrl', () => {
  it('drops the local context pin', () => {
    expect(cloudViewUrl('https://app.radarhq.io/c/abc', '/cnpg/clusters/db/pg?ctx=kind-dev&tab=backups')).toBe(
      'https://app.radarhq.io/c/abc/cnpg/clusters/db/pg?tab=backups',
    )
  })

  it('opens the same path and query under the cluster page', () => {
    expect(cloudViewUrl('https://app.radarhq.io/c/abc', '/resources/pods?resource=shop%2Fa&namespaces=shop')).toBe(
      'https://app.radarhq.io/c/abc/resources/pods?resource=shop%2Fa&namespaces=shop',
    )
  })

  it('keeps tags the cluster URL already carries', () => {
    expect(cloudViewUrl('https://app.radarhq.io/c/abc?utm_source=radar-oss', '/issues?issue=x')).toBe(
      'https://app.radarhq.io/c/abc/issues?utm_source=radar-oss&issue=x',
    )
  })

  it('opens the cluster page for the root path', () => {
    expect(cloudViewUrl('https://app.radarhq.io/c/abc/', '/')).toBe('https://app.radarhq.io/c/abc')
  })

  it('refuses anything that is not a cluster page', () => {
    expect(cloudViewUrl('https://app.radarhq.io/clusters', '/issues')).toBeNull()
    expect(cloudViewUrl('not a url', '/issues')).toBeNull()
  })
})

describe('hiding the Radar Cloud option', () => {
  afterEach(() => resetCloudShareHiddenForTests())

  it('is remembered in storage', () => {
    const store = new Map<string, string>()
    const storage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => void store.set(k, v) }
    expect(isCloudShareHidden(storage)).toBe(false)
    hideCloudShare(storage)
    resetCloudShareHiddenForTests()
    expect(isCloudShareHidden(storage)).toBe(true)
  })

  it('holds for the page when storage is blocked', () => {
    const blocked = {
      getItem: () => {
        throw new Error('SecurityError')
      },
      setItem: () => {
        throw new Error('SecurityError')
      },
    }
    expect(isCloudShareHidden(blocked)).toBe(false)
    expect(() => hideCloudShare(blocked)).not.toThrow()
    expect(isCloudShareHidden(blocked)).toBe(true)
    expect(isCloudShareHidden(undefined)).toBe(true)
  })
})
