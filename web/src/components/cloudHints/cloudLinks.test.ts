import { describe, expect, it } from 'vitest'
import { cloudResourceUrl, clusterIdFromUrl } from './cloudLinks'

const subject = {
  intent: 'share' as const,
  kind: 'Deployment',
  group: 'apps',
  name: 'checkout-api',
  namespace: 'shop',
  context: 'prod-eu',
}

describe('clusterIdFromUrl', () => {
  it('reads the cluster ID from a Radar Cloud cluster URL', () => {
    expect(clusterIdFromUrl('https://app.radarhq.io/c/cl_123')).toBe('cl_123')
    expect(clusterIdFromUrl('https://app.radarhq.io/c/cl_123/resources/pods')).toBe('cl_123')
  })
  it('returns nothing for anything else', () => {
    expect(clusterIdFromUrl('https://app.radarhq.io/clusters/one')).toBeUndefined()
    expect(clusterIdFromUrl('not a url')).toBeUndefined()
    expect(clusterIdFromUrl(undefined)).toBeUndefined()
  })
})

describe('cloudResourceUrl', () => {
  it('opens the same resource inside the cluster page, starting nothing', () => {
    const url = cloudResourceUrl('https://app.radarhq.io/c/cl_123/', subject)!
    const u = new URL(url)
    expect(u.pathname).toBe('/c/cl_123/resources/deployments')
    expect(u.searchParams.get('resource')).toBe('shop/checkout-api')
    expect(u.searchParams.get('apiGroup')).toBe('apps')
    expect(url).not.toContain('investigate')
  })

  it('keeps a query the cluster URL already carries', () => {
    const u = new URL(cloudResourceUrl('https://app.radarhq.io/c/cl_123?utm_source=radar-oss&utm_term=share', subject)!)
    expect(u.pathname).toBe('/c/cl_123/resources/deployments')
    expect(u.searchParams.get('utm_term')).toBe('share')
    expect(u.searchParams.get('resource')).toBe('shop/checkout-api')
  })

  it('builds from the cluster, whatever page of it the link pointed at', () => {
    const u = new URL(cloudResourceUrl('https://app.radarhq.io/c/cl_123/resources/pods?apiGroup=x', { ...subject, group: '' })!)
    expect(u.pathname).toBe('/c/cl_123/resources/deployments')
    expect(u.searchParams.has('apiGroup')).toBe(false)
  })

  it('gives no link for anything but a cluster page', () => {
    expect(cloudResourceUrl('https://app.radarhq.io/clusters', subject)).toBeNull()
    expect(cloudResourceUrl('not a url', subject)).toBeNull()
  })
})
