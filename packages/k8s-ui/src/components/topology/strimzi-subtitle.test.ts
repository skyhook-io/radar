import { describe, expect, it } from 'vitest'
import { getSubtitle } from './K8sResourceNode'

describe('Strimzi card subtitles', () => {
  const podSet = { apiVersion: 'core.strimzi.io/v1', phase: '3/3 ready' }

  it('shows the status text', () => {
    expect(getSubtitle('Kafka', { apiVersion: 'kafka.strimzi.io/v1', phase: 'Not ready' })).toBe('Not ready')
    expect(getSubtitle('StrimziPodSet', podSet)).toBe('3/3 ready')
  })

  it('leaves another group\'s Kafka alone', () => {
    expect(getSubtitle('Kafka', { apiVersion: 'kubedb.com/v1', phase: 'Ready' })).toBe('')
    expect(getSubtitle('Kafka', { apiVersion: 'kafka.notstrimzi.io/v1', phase: 'Ready' })).toBe('')
  })

  it('shows current Pod health when Pods are collapsed', () => {
    expect(getSubtitle('StrimziPodSet', { ...podSet, podSummary: { total: 3, healthy: 2, degraded: 0, unhealthy: 1 } })).toBe('3/3 ready • 3 pods (1 unhealthy)')
    expect(getSubtitle('StrimziPodSet', { ...podSet, podSummary: { total: 3, healthy: 2, degraded: 1, unhealthy: 0 } })).toBe('3/3 ready • 3 pods (1 pending)')
  })
})
