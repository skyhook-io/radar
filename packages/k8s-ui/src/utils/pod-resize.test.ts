import { describe, expect, it } from 'vitest'
import {
  getPodResizeConditions,
  hasResourceRequirementsDiff,
  resourceQuantitiesEqual,
} from './pod-resize'

describe('getPodResizeConditions', () => {
  it('preserves concurrent Infeasible and Error resize conditions ordered by severity', () => {
    const result = getPodResizeConditions([
      { type: 'PodResizeInProgress', status: 'True', reason: 'Error', message: 'cgroup write failed' },
      { type: 'PodResizePending', status: 'True', reason: 'Infeasible', message: 'Node lacks memory' },
      { type: 'Ready', status: 'True' },
    ], 'Running')
    expect(result).toEqual([
      { state: 'infeasible', label: 'Resize infeasible', severity: 'error', message: 'Node lacks memory' },
      { state: 'error', label: 'Resize error', severity: 'error', message: 'cgroup write failed' },
    ])
  })

  it('ignores resize conditions on terminal Pods and non-True conditions', () => {
    const conds = [
      { type: 'PodResizePending', status: 'True', reason: 'Infeasible', message: 'stale' },
      { type: 'PodResizeInProgress', status: 'False', reason: 'Error', message: 'cleared' },
    ]
    expect(getPodResizeConditions(conds, 'Succeeded')).toEqual([])
    expect(getPodResizeConditions(conds, 'Failed')).toEqual([])
    expect(getPodResizeConditions([conds[1]], 'Running')).toEqual([])
  })

  it('classifies Deferred and plain InProgress states', () => {
    expect(
      getPodResizeConditions([
        { type: 'PodResizePending', status: 'True', reason: 'Deferred', message: 'waiting' },
      ], 'Running'),
    ).toEqual([
      { state: 'deferred', label: 'Resize deferred', severity: 'warning', message: 'waiting' },
    ])
    expect(
      getPodResizeConditions([
        { type: 'PodResizeInProgress', status: 'True' },
      ], 'Running'),
    ).toEqual([
      { state: 'in_progress', label: 'Resizing', severity: 'neutral', message: undefined },
    ])
  })
})

describe('resource quantity comparison', () => {
  it('treats semantically equivalent Kubernetes quantities as equal', () => {
    expect(resourceQuantitiesEqual('500m', '0.5')).toBe(true)
    expect(resourceQuantitiesEqual('700m', '0.7')).toBe(true)
    expect(resourceQuantitiesEqual('2300m', '2.3')).toBe(true)
    expect(resourceQuantitiesEqual('1000m', '1')).toBe(true)
    expect(resourceQuantitiesEqual('1Gi', '1024Mi')).toBe(true)
    expect(resourceQuantitiesEqual('2Gi', '1Gi')).toBe(false)
  })

  it('reports a diff only when applied status.resources exists and differs semantically', () => {
    expect(
      hasResourceRequirementsDiff(
        { requests: { cpu: '1', memory: '1Gi' } },
        { requests: { cpu: '1000m', memory: '1024Mi' } },
      ),
    ).toBe(false)
    expect(
      hasResourceRequirementsDiff(
        { requests: { cpu: '2', memory: '2Gi' } },
        undefined,
      ),
    ).toBe(false)
    expect(
      hasResourceRequirementsDiff(
        { requests: { cpu: '2', memory: '2Gi' } },
        { requests: { cpu: '1', memory: '2Gi' } },
      ),
    ).toBe(true)
  })
})
