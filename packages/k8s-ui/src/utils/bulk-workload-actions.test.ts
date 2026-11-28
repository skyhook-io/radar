import { describe, expect, it } from 'vitest'
import {
  canBulkRestartKind,
  canBulkScaleKind,
  canPatchWorkloadKind,
  canPauseDeployment,
  canSetWorkloadImages,
  canStopWorkflow,
  canSuspendCronJob,
  canSuspendJob,
  canRefreshExternalSecret,
  canTriggerCronJob,
  intersectWorkloadWrites,
  isPausedDeployment,
} from './bulk-workload-actions'
import type { Capabilities, WorkloadWritePermissions } from '../types/core'

const writes = (overrides: Partial<WorkloadWritePermissions> = {}): WorkloadWritePermissions => ({
  deployments: false,
  daemonSets: false,
  statefulSets: false,
  rollouts: false,
  ...overrides,
})

const caps = (workloadWrites: WorkloadWritePermissions): Pick<Capabilities, 'workloadWrites'> => ({
  workloadWrites,
})

describe('bulk workload action gating', () => {
  it('allows restart for patchable workload kinds', () => {
    const all = writes({ deployments: true, daemonSets: true, statefulSets: true, rollouts: true })

    expect(canBulkRestartKind({ name: 'deployments', group: 'apps' }, all)).toBe(true)
    expect(canBulkRestartKind({ name: 'daemonsets', group: 'apps' }, all)).toBe(true)
    expect(canBulkRestartKind({ name: 'statefulsets', group: 'apps' }, all)).toBe(true)
    expect(canBulkRestartKind({ name: 'rollouts', group: 'argoproj.io' }, all)).toBe(true)
  })

  it('shares exact group and kind checks with detail patch actions', () => {
    const all = writes({ deployments: true, daemonSets: true, statefulSets: true, rollouts: true })

    expect(canPatchWorkloadKind({ name: 'deployments', group: 'apps' }, all)).toBe(true)
    expect(canPatchWorkloadKind({ name: 'rollouts', group: 'argoproj.io' }, all)).toBe(true)
    expect(canPatchWorkloadKind({ name: 'deployments', group: 'example.com' }, all)).toBe(false)
    expect(canPatchWorkloadKind({ name: 'services', group: '' }, all)).toBe(false)
    expect(canPatchWorkloadKind({ name: 'deployments', group: 'apps' }, undefined)).toBe(false)
  })

  it('requires an explicit server advertisement for image updates', () => {
    const all = writes({ deployments: true })

    expect(canSetWorkloadImages({ name: 'deployments', group: 'apps' }, all, true)).toBe(true)
    expect(canSetWorkloadImages({ name: 'deployments', group: 'apps' }, all, false)).toBe(false)
    expect(canSetWorkloadImages({ name: 'deployments', group: 'apps' }, undefined, true)).toBe(false)
  })

  it('requires the apps group for built-in workload restart', () => {
    const all = writes({ deployments: true, daemonSets: true, statefulSets: true })

    expect(canBulkRestartKind({ name: 'deployments', group: 'apps' }, all)).toBe(true)
    expect(canBulkRestartKind({ name: 'deployments', group: 'example.com' }, all)).toBe(false)
    expect(canBulkRestartKind({ name: 'deployments' }, all)).toBe(false)
    expect(canBulkRestartKind({ name: 'daemonsets', group: 'example.com' }, all)).toBe(false)
    expect(canBulkRestartKind({ name: 'statefulsets', group: 'example.com' }, all)).toBe(false)
  })

  it('requires the Argo group for rollout restart', () => {
    const all = writes({ rollouts: true })

    expect(canBulkRestartKind({ name: 'rollouts', group: 'argoproj.io' }, all)).toBe(true)
    expect(canBulkRestartKind({ name: 'rollouts', group: 'example.com' }, all)).toBe(false)
    expect(canBulkRestartKind({ name: 'rollouts' }, all)).toBe(false)
  })

  it('allows scale only for deployments and statefulsets', () => {
    const all = writes({ deployments: true, daemonSets: true, statefulSets: true, rollouts: true })

    expect(canBulkScaleKind({ name: 'deployments', group: 'apps' }, all)).toBe(true)
    expect(canBulkScaleKind({ name: 'statefulsets', group: 'apps' }, all)).toBe(true)
    expect(canBulkScaleKind({ name: 'daemonsets', group: 'apps' }, all)).toBe(false)
    expect(canBulkScaleKind({ name: 'rollouts', group: 'argoproj.io' }, all)).toBe(false)
    expect(canBulkScaleKind({ name: 'deployments', group: 'example.com' }, all)).toBe(false)
    expect(canBulkScaleKind({ name: 'deployments' }, all)).toBe(false)
  })

  it('withholds actions when permissions are absent', () => {
    expect(canBulkRestartKind({ name: 'deployments', group: 'apps' }, undefined)).toBe(false)
    expect(canBulkScaleKind({ name: 'deployments', group: 'apps' }, undefined)).toBe(false)
    expect(intersectWorkloadWrites(undefined)).toBeUndefined()
    expect(intersectWorkloadWrites([])).toBeUndefined()
  })

  it('intersects multi-namespace permissions with AND semantics', () => {
    expect(intersectWorkloadWrites([
      caps(writes({ deployments: true, daemonSets: true, statefulSets: true, rollouts: true })),
      caps(writes({ deployments: true, statefulSets: true })),
    ])).toEqual({
      deployments: true,
      daemonSets: false,
      statefulSets: true,
      rollouts: false,
    })
  })
})

describe('Deployment pause', () => {
  const canPatch = writes({ deployments: true, statefulSets: true, daemonSets: true, rollouts: true })

  it('needs the feature, patch permission and a Deployment in the apps group', () => {
    expect(canPauseDeployment({ name: 'deployments', group: 'apps' }, canPatch, true)).toBe(true)
    expect(canPauseDeployment({ name: 'Deployments', group: 'apps' }, canPatch, true)).toBe(true)
    expect(canPauseDeployment({ name: 'deployments', group: 'apps' }, canPatch, false)).toBe(false)
    expect(canPauseDeployment({ name: 'deployments', group: 'apps' }, writes(), true)).toBe(false)
    expect(canPauseDeployment({ name: 'deployments', group: 'apps' }, undefined, true)).toBe(false)
    expect(canPauseDeployment({ name: 'deployments', group: 'vendor.io' }, canPatch, true)).toBe(false)
    expect(canPauseDeployment({ name: 'statefulsets', group: 'apps' }, canPatch, true)).toBe(false)
    expect(canPauseDeployment({ name: 'daemonsets', group: 'apps' }, canPatch, true)).toBe(false)
    expect(canPauseDeployment({ name: 'rollouts', group: 'argoproj.io' }, canPatch, true)).toBe(false)
  })

  it('allows Workflow Stop only with the endpoint and an explicit workflows patch grant', () => {
    const canPatch = writes({ workflows: true })
    expect(canStopWorkflow({ name: 'workflows', group: 'argoproj.io' }, canPatch, true)).toBe(true)
    expect(canStopWorkflow({ name: 'workflows', group: 'argoproj.io' }, canPatch, false)).toBe(false)
    expect(canStopWorkflow({ name: 'workflows', group: 'argoproj.io' }, writes({ workflows: false }), true)).toBe(false)
    // A Radar that predates the field sends no workflows key.
    expect(canStopWorkflow({ name: 'workflows', group: 'argoproj.io' }, writes(), true)).toBe(false)
    expect(canStopWorkflow({ name: 'workflows', group: 'argoproj.io' }, undefined, true)).toBe(false)
    expect(canStopWorkflow({ name: 'workflows', group: 'example.com' }, canPatch, true)).toBe(false)
    expect(canStopWorkflow({ name: 'rollouts', group: 'argoproj.io' }, writes({ rollouts: true, workflows: true }), true)).toBe(false)
  })

  it('reports paused only for a built-in Deployment with spec.paused true', () => {
    const paused = { apiVersion: 'apps/v1', kind: 'Deployment', spec: { paused: true } }

    expect(isPausedDeployment(paused)).toBe(true)
    expect(isPausedDeployment({ ...paused, spec: { paused: false } })).toBe(false)
    expect(isPausedDeployment({ ...paused, spec: {} })).toBe(false)
    expect(isPausedDeployment({ ...paused, spec: { paused: 'true' } })).toBe(false)
    expect(isPausedDeployment({ ...paused, apiVersion: 'vendor.io/v1' })).toBe(false)
    expect(isPausedDeployment({ ...paused, kind: 'Rollout', apiVersion: 'argoproj.io/v1alpha1' })).toBe(false)
    expect(isPausedDeployment(undefined)).toBe(false)
  })
})

describe('CronJob actions', () => {
  it.each([
    [true, false],
    [false, true],
    [false, false],
    [true, true],
  ])('checks create Jobs (%s) and patch CronJobs (%s) independently', (createJobs, cronJobs) => {
    const permissions = writes({ createJobs, cronJobs })
    expect(canTriggerCronJob(permissions)).toBe(createJobs)
    expect(canSuspendCronJob(permissions)).toBe(cronJobs)
  })

  it('keeps actions available when an older Radar omits their permissions', () => {
    expect(canTriggerCronJob(writes())).toBe(true)
    expect(canSuspendCronJob(writes())).toBe(true)
    expect(canTriggerCronJob(undefined)).toBe(true)
    expect(canSuspendCronJob(undefined)).toBe(true)
  })
})

describe('Job and ExternalSecret direct actions', () => {
  it('allows Job suspend/resume only for batch/jobs with an explicit jobs patch grant', () => {
    expect(canSuspendJob({ name: 'jobs', group: 'batch' }, writes({ jobs: true }))).toBe(true)
    expect(canSuspendJob({ name: 'jobs', group: 'batch' }, writes({ jobs: false }))).toBe(false)
    // Older Radar omits the jobs hint: treat absence as unavailable.
    expect(canSuspendJob({ name: 'jobs', group: 'batch' }, writes())).toBe(false)
    expect(canSuspendJob({ name: 'jobs', group: 'batch' }, undefined)).toBe(false)
    expect(canSuspendJob({ name: 'jobs', group: 'example.com' }, writes({ jobs: true }))).toBe(false)
    expect(canSuspendJob({ name: 'cronjobs', group: 'batch' }, writes({ jobs: true, cronJobs: true }))).toBe(false)
  })

  it('allows ExternalSecret refresh only for external-secrets.io/externalsecrets with an explicit patch grant', () => {
    expect(canRefreshExternalSecret({ name: 'externalsecrets', group: 'external-secrets.io' }, writes({ externalSecrets: true }))).toBe(true)
    expect(canRefreshExternalSecret({ name: 'externalsecrets', group: 'external-secrets.io' }, writes({ externalSecrets: false }))).toBe(false)
    // Older Radar omits the externalSecrets hint: treat absence as unavailable.
    expect(canRefreshExternalSecret({ name: 'externalsecrets', group: 'external-secrets.io' }, writes())).toBe(false)
    expect(canRefreshExternalSecret({ name: 'externalsecrets', group: 'external-secrets.io' }, undefined)).toBe(false)
    expect(canRefreshExternalSecret({ name: 'externalsecrets', group: 'example.com' }, writes({ externalSecrets: true }))).toBe(false)
    expect(canRefreshExternalSecret({ name: 'secrets', group: '' }, writes({ externalSecrets: true }))).toBe(false)
  })
})
