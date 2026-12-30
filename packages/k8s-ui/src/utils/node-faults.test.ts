import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { NODE_FAULT_CONDITIONS, getNodeFaultConditionTone, nvsentinelDrainOwned, nvsentinelQuarantineActive } from './node-faults'

const fixture = JSON.parse(readFileSync(fileURLToPath(new URL('../../../../pkg/health/testdata/node_faults.json', import.meta.url)), 'utf8'))

describe('node faults shared Go/TS table', () => {
  it('matches every row of the Go table', () => {
    expect(NODE_FAULT_CONDITIONS).toEqual(fixture.conditions.map((c: any) => ({ type: c.type, faultStatus: c.faultStatus, level: c.level })))
  })

  for (const vector of fixture.vectors) {
    it(vector.name, () => {
      const faults = vector.node.status.conditions
        .map((c: any) => ({ type: c.type, tone: getNodeFaultConditionTone(c) }))
        .filter((c: any) => c.tone === 'fail' || c.tone === 'warning')
      expect(faults).toEqual(vector.faults.map((f: any) => ({ type: f.type, tone: f.level === 'degraded' ? 'warning' : 'fail' })))
    })
  }

  it('reads the non-fault status as healthy and leaves Unknown and unlisted conditions alone', () => {
    expect(getNodeFaultConditionTone({ type: 'GpuMemWatch', status: 'False' })).toBe('ok')
    expect(getNodeFaultConditionTone({ type: 'AcceleratedHardwareReady', status: 'True' })).toBe('ok')
    expect(getNodeFaultConditionTone({ type: 'GpuMemWatch', status: 'Unknown' })).toBeUndefined()
    expect(getNodeFaultConditionTone({ type: 'SomethingElse', status: 'True' })).toBeUndefined()
  })
})

// Same node states as TestNodeFaultReviewedActions in internal/k8s/node_fault_actions_test.go.
describe('nvsentinelQuarantineActive', () => {
  const quarantine = '{"checkName":"GpuMemWatch"}'
  it.each([
    ['no annotations', undefined, false],
    ['an NVSentinel quarantine', { quarantineHealthEvent: quarantine }, true],
    ['a dry-run quarantine', { quarantineHealthEvent: quarantine, quarantineHealthEventDryRun: 'True' }, false],
    ['an empty quarantine list', { quarantineHealthEvent: '[]' }, false],
    ['an empty value', { quarantineHealthEvent: '  ' }, false],
    ['only a leftover cordon label', { other: 'x' }, false],
  ])('%s', (_name, annotations, want) => {
    expect(nvsentinelQuarantineActive(annotations as Record<string, string> | undefined)).toBe(want)
  })
})

describe('nvsentinelDrainOwned', () => {
  const quarantine = { quarantineHealthEvent: '{"checkName":"GpuMemWatch"}' }
  it.each([
    ['active quarantine without state label', quarantine, undefined, true],
    ['quarantined state', quarantine, { 'dgxc.nvidia.com/nvsentinel-state': 'quarantined' }, true],
    ['draining state', quarantine, { 'dgxc.nvidia.com/nvsentinel-state': 'draining' }, true],
    ['drain-failed terminal state allows manual drain', quarantine, { 'dgxc.nvidia.com/nvsentinel-state': 'drain-failed' }, false],
    ['drain-stopped state allows manual drain', quarantine, { 'dgxc.nvidia.com/nvsentinel-state': 'drain-stopped' }, false],
    ['no active quarantine', undefined, { 'dgxc.nvidia.com/nvsentinel-state': 'draining' }, false],
  ])('%s', (_name, annotations, labels, want) => {
    expect(nvsentinelDrainOwned(annotations, labels)).toBe(want)
  })
})
