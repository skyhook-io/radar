import { describe, expect, it } from 'vitest'
import { getServiceEndpointsStatus, type ServiceEndpointsContext } from './resource-utils'

const service = (spec: object = {}) => ({ metadata: { name: 'web', namespace: 'shop' }, spec: { selector: { app: 'web' }, ...spec } })
const counted = (ready: number, total: number): ServiceEndpointsContext => ({ servicePodCounts: { counts: { 'shop/web': { ready, total } } } })
const flagged = { auditBadges: { 'shop/web': { danger: 0, warning: 1 } } }

describe('getServiceEndpointsStatus', () => {
  it.each([
    [3, 3, '3/3 ready', 'status-healthy'],
    [1, 3, '1/3 ready', 'status-degraded'],
    [0, 3, '0/3 ready', 'status-unhealthy'],
    [0, 0, '0 pods', 'status-unknown'],
  ])('%i of %i ready', (ready, total, status, color) => {
    expect(getServiceEndpointsStatus(service(), counted(ready, total))).toEqual({ status, color })
  })

  it('keeps the audit warning only while no pods are known', () => {
    expect(getServiceEndpointsStatus(service(), { ...flagged, ...counted(0, 0) }).status).toBe('No endpoints')
    expect(getServiceEndpointsStatus(service(), flagged).status).toBe('No endpoints')
    expect(getServiceEndpointsStatus(service(), { ...flagged, ...counted(2, 2) }).status).toBe('2/2 ready')
  })

  it('shows "-" and why when the pods cannot be counted, never a zero or a guess', () => {
    const denied = { servicePodCounts: { counts: {}, uncounted: { shop: 'user_forbidden' } } }
    expect(getServiceEndpointsStatus(service(), { ...flagged, ...denied })).toMatchObject({ status: '-', hint: "You don't have access to list pods in this namespace" })
    expect(getServiceEndpointsStatus(service(), { servicePodCountsError: 'needs a newer Radar' })).toMatchObject({ status: '-', hint: 'needs a newer Radar' })
    expect(getServiceEndpointsStatus(service())).toMatchObject({ status: '-', hint: expect.any(String) })
  })

  it('does not alarm about unready pods a Service publishes anyway', () => {
    const peers = service({ publishNotReadyAddresses: true })
    expect(getServiceEndpointsStatus(peers, counted(1, 3))).toMatchObject({ status: '1/3 ready', color: 'status-unknown', hint: expect.any(String) })
    expect(getServiceEndpointsStatus(peers, counted(3, 3)).color).toBe('status-healthy')
  })

  it('mentions terminating pods without counting them against the Service', () => {
    const draining = (ready: number, total: number, terminating: number) => ({ ...flagged, servicePodCounts: { counts: { 'shop/web': { ready, total, terminating } } } })
    expect(getServiceEndpointsStatus(service(), draining(3, 3, 1))).toEqual({ status: '3/3 ready', color: 'status-healthy', hint: 'Not counting 1 terminating pod' })
    expect(getServiceEndpointsStatus(service({ publishNotReadyAddresses: true }), draining(1, 3, 1)).hint).toMatch(/publishNotReadyAddresses.*Not counting 1 terminating pod/)
    expect(getServiceEndpointsStatus(service(), draining(0, 0, 2))).toEqual({ status: '0 pods', color: 'status-unknown', hint: 'Not counting 2 terminating pods' })
  })

  it('leaves Services without a pod selector as they were', () => {
    expect(getServiceEndpointsStatus(service({ type: 'ExternalName' }), counted(0, 0)).status).toBe('External')
    expect(getServiceEndpointsStatus(service({ selector: undefined })).status).toBe('None')
  })
})
