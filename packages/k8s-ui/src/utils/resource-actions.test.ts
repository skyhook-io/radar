import { describe, expect, it } from 'vitest'
import {
  RESOURCE_ACTION_CONTRACT_VERSION,
  RESOURCE_ACTION_IDS,
  buildResourceActionTarget,
  deriveResourceActionId,
  isConnectionChangedError,
  isResourceActionDispatchUncertain,
  isTargetReplacedError,
  parseResourceActionId,
  previewAdvisoryWarnings,
  previewBlockingWarnings,
  previewDeltaLines,
  previewFactItems,
  previewHasWarnings,
  previewWrites,
  requiresReapproval,
  resourceActionDialogResult,
  supportsReviewedAction,
} from './resource-actions'
import type { ResourceActionPreviewResponse } from '../types/resource-actions'

describe('deriveResourceActionId', () => {
  it.each([
    [{ kind: 'deployments', group: 'apps', verb: 'scale' as const }, 'apps/Deployment/scale'],
    [{ kind: 'Deployment', apiVersion: 'apps/v1', verb: 'scale' as const }, 'apps/Deployment/scale'],
    [{ kind: 'statefulsets', group: 'apps', verb: 'scale' as const }, 'apps/StatefulSet/scale'],
    [{ kind: 'rollouts', group: 'argoproj.io', verb: 'scale' as const }, 'argoproj.io/Rollout/scale'],
    [{ kind: 'deployments', group: 'apps', verb: 'pause' as const }, 'apps/Deployment/pause'],
    [{ kind: 'deployments', group: 'apps', verb: 'resume' as const }, 'apps/Deployment/resume'],
    [{ kind: 'cronjobs', group: 'batch', verb: 'suspend' as const }, 'batch/CronJob/suspend'],
    [{ kind: 'cronjobs', group: 'batch', verb: 'resume' as const }, 'batch/CronJob/resume'],
    [{ kind: 'deployments', group: 'apps', verb: 'restart' as const }, 'apps/Deployment/restart'],
    [{ kind: 'statefulsets', group: 'apps', verb: 'restart' as const }, 'apps/StatefulSet/restart'],
    [{ kind: 'daemonsets', group: 'apps', verb: 'restart' as const }, 'apps/DaemonSet/restart'],
    [{ kind: 'rollouts', apiVersion: 'argoproj.io/v1alpha1', verb: 'restart' as const }, 'argoproj.io/Rollout/restart'],
    [{ kind: 'deployments', group: 'apps', verb: 'rollback' as const }, 'apps/Deployment/rollback'],
    [{ kind: 'cronjobs', apiVersion: 'batch/v1', verb: 'trigger' as const }, 'batch/CronJob/trigger'],
    [{ kind: 'pods', group: '', verb: 'evict' as const }, 'core/Pod/evict'],
    [{ kind: 'Pod', group: 'core', verb: 'evict' as const }, 'core/Pod/evict'],
    [{ kind: 'pods', apiVersion: 'v1', verb: 'evict' as const }, 'core/Pod/evict'],
  ])('derives exact action ID %j -> %s', (input, expected) => {
    expect(deriveResourceActionId(input)).toBe(expected)
  })

  it.each([
    { kind: 'deployments', group: 'vendor.io', verb: 'scale' as const },
    { kind: 'deployments', group: '', verb: 'scale' as const },
    { kind: 'deployments', verb: 'scale' as const },
    { kind: 'statefulsets', group: 'apps', verb: 'rollback' as const },
    { kind: 'daemonsets', group: 'apps', verb: 'rollback' as const },
    { kind: 'rollouts', group: 'argoproj.io', verb: 'rollback' as const },
    { kind: 'daemonsets', group: 'apps', verb: 'scale' as const },
    { kind: 'jobs', group: 'batch', verb: 'suspend' as const },
    { kind: 'pods', group: 'vendor.io', verb: 'evict' as const },
  ])('returns null for colliding or uncovered target %j', (input) => {
    expect(deriveResourceActionId(input)).toBeNull()
  })

  it('covers all 14 guarantee-sheet action IDs', () => {
    expect(Object.values(RESOURCE_ACTION_IDS)).toHaveLength(14)
    for (const id of Object.values(RESOURCE_ACTION_IDS)) {
      expect(parseResourceActionId(id)).not.toBeNull()
    }
  })
})

describe('supportsReviewedAction', () => {
  it('requires reviewedActions with matching contractVersion and explicit action ID', () => {
    const caps = {
      features: { resourceActions: true },
      reviewedActions: {
        contractVersion: RESOURCE_ACTION_CONTRACT_VERSION,
        actions: ['apps/Deployment/scale', 'apps/Deployment/restart'],
      },
    }
    expect(supportsReviewedAction(caps, 'apps/Deployment/scale')).toBe(true)
    expect(supportsReviewedAction(caps, 'batch/CronJob/trigger')).toBe(false)
    expect(
      supportsReviewedAction({ features: { resourceActions: true } }, 'apps/Deployment/scale'),
    ).toBe(false)
    expect(
      supportsReviewedAction(
        {
          features: { resourceActions: true },
          reviewedActions: { contractVersion: 2, actions: ['apps/Deployment/scale'] },
        },
        'apps/Deployment/scale',
      ),
    ).toBe(false)
  })

  it('returns false on older Radars omitting the flag', () => {
    expect(supportsReviewedAction({ features: {} }, 'apps/Deployment/scale')).toBe(false)
    expect(supportsReviewedAction(undefined, 'apps/Deployment/scale')).toBe(false)
  })
})

describe('buildResourceActionTarget', () => {
  it('omits empty namespace for cluster-scoped targets and trims values', () => {
    expect(buildResourceActionTarget({ namespace: ' prod ', name: ' api ' })).toEqual({
      namespace: 'prod',
      name: 'api',
    })
    expect(buildResourceActionTarget({ namespace: '', name: 'node-1' })).toEqual({
      name: 'node-1',
    })
    expect(buildResourceActionTarget({ name: 'node-1' })).toEqual({
      name: 'node-1',
    })
  })
})

describe('preview formatting helpers', () => {
  const samplePreview: ResourceActionPreviewResponse = {
    actionId: 'apps/Deployment/scale',
    actionVersion: 1,
    target: { namespace: 'prod', name: 'api', uid: 'uid-1', apiVersion: 'apps/v1' },
    previewedAs: { user: 'alice@example.com', groups: ['dev'] },
    summary: 'Scale Deployment prod/api from 2 to 5 replicas.',
    changes: [
      {
        object: { apiVersion: 'apps/v1', kind: 'Deployment', namespace: 'prod', name: 'api', uid: 'uid-1' },
        changeType: 'update',
        deltas: [{ path: '/spec/replicas', before: 2, after: 5 }],
      },
    ],
    facts: {
      autoscaler: {
        state: 'known',
        value: {
          controllers: [
            {
              group: 'autoscaling',
              kind: 'HorizontalPodAutoscaler',
              namespace: 'prod',
              name: 'api-hpa',
            },
          ],
        },
      },
      gitops: {
        state: 'incomplete',
        reason: 'user_forbidden',
      },
    },
    warnings: [
      { code: 'autoscaler_managed', severity: 'warn', message: 'HPA may override manual replica count.' },
      { code: 'terminating', severity: 'blocks', message: 'Deployment is terminating.' },
    ],
    fromPreview: {
      digest: 'v1:sha256:abc',
      actionVersion: 1,
      apiVersion: 'apps/v1',
      preconditions: [{ uid: 'uid-1' }],
    },
  }

  it('separates blocking and advisory warnings, formats ObjectRef deltas/writes, and exact controller facts', () => {
    expect(previewBlockingWarnings(samplePreview)).toEqual(['Deployment is terminating.'])
    expect(previewAdvisoryWarnings(samplePreview)).toEqual(['HPA may override manual replica count.'])
    expect(previewDeltaLines(samplePreview)).toEqual([
      { object: 'Deployment prod/api', changeType: 'update', path: '/spec/replicas', before: '2', after: '5' },
    ])
    expect(previewWrites(samplePreview)).toEqual([
      { summary: 'update Deployment prod/api', detail: '/spec/replicas: 2 -> 5' },
    ])
    const facts = previewFactItems(samplePreview.facts)
    expect(facts.warnings).toEqual([
      'Managed by HorizontalPodAutoscaler prod/api-hpa',
    ])
    expect(facts.notes).toEqual([
      'Could not check GitOps ownership (you may not list it).',
    ])
  })

  it('derives GitOps tool labels from group, formats plain-language incomplete reasons, and ignores known null/empty', () => {
    const items = previewFactItems({
      autoscaler: {
        state: 'known',
        value: {
          controllers: [
            {
              group: 'keda.sh',
              kind: 'ScaledObject',
              namespace: 'prod',
              name: 'worker-so',
            },
          ],
        },
      },
      gitops: {
        state: 'known',
        value: {
          via: { group: 'postgresql.cnpg.io', kind: 'Cluster', namespace: 'prod', name: 'pg-main' },
          controllers: [
            {
              group: 'argoproj.io',
              kind: 'Application',
              namespace: 'argocd',
              name: 'web-app',
              auto: true,
              selfHeal: true,
              prune: true,
            },
            {
              group: 'kustomize.toolkit.fluxcd.io',
              kind: 'Kustomization',
              namespace: 'flux-system',
              name: 'apps',
              suspended: true,
            },
            {
              group: 'helm.toolkit.fluxcd.io',
              kind: 'HelmRelease',
              namespace: 'flux-system',
              name: 'api',
            },
            {
              group: 'custom.gitops.io',
              kind: 'SyncTarget',
              namespace: 'ops',
              name: 'main',
            },
            {
              group: 'toolkit.fluxcd.io',
              kind: 'BareFlux',
              namespace: 'ops',
              name: 'edge',
            },
            {
              group: '.toolkit.fluxcd.io',
              kind: 'LeadingDot',
              namespace: 'ops',
              name: 'edge',
            },
          ],
        },
      },
    })
    expect(items.warnings).toEqual([
      'Managed by ScaledObject prod/worker-so',
      'Managed by Argo CD Application argocd/web-app via Cluster prod/pg-main (auto-sync on, selfHeal on, prune on)',
      'Managed by Flux Kustomization flux-system/apps via Cluster prod/pg-main (suspended)',
      'Managed by Flux HelmRelease flux-system/api via Cluster prod/pg-main',
      'Managed by SyncTarget ops/main via Cluster prod/pg-main',
      'Managed by BareFlux ops/edge via Cluster prod/pg-main',
      'Managed by LeadingDot ops/edge via Cluster prod/pg-main',
    ])
    expect(items.notes).toEqual([])

    // Known null, empty controllers, and unrecognized/speculative objects render nothing.
    expect(
      previewFactItems({
        autoscaler: { state: 'known', value: null },
        gitops: { state: 'known', value: { controllers: [] } },
        unknownFact: { state: 'known', value: { raw: 'object', nested: { a: 1 } } },
      }),
    ).toEqual({ warnings: [], notes: [] })

    expect(
      previewFactItems({
        autoscaler: { state: 'known', value: { owner: { kind: 'HPA', name: 'x' }, summary: 'fake' } },
        gitops: { state: 'known', value: { manager: { kind: 'Application', name: 'y' } } },
      }),
    ).toEqual({ warnings: [], notes: [] })

    // Positive controller facts count as warnings even when server warnings are empty;
    // incomplete facts stay notes and do not trigger previewHasWarnings.
    const cleanPreview: ResourceActionPreviewResponse = {
      ...samplePreview,
      warnings: [],
      facts: {
        autoscaler: { state: 'known', value: null },
        gitops: { state: 'incomplete', reason: 'kind_sync_pending' },
      },
    }
    expect(previewHasWarnings(cleanPreview)).toBe(false)
    expect(previewFactItems(cleanPreview.facts).notes).toEqual([
      'Could not check GitOps ownership (still loading).',
    ])

    const factWarnPreview: ResourceActionPreviewResponse = {
      ...samplePreview,
      warnings: [],
      facts: {
        gitops: {
          state: 'known',
          value: {
            controllers: [{ group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'web-app' }],
          },
        },
      },
    }
    expect(previewHasWarnings(factWarnPreview)).toBe(true)
  })
})

describe('error classification', () => {
  it('distinguishes reapproval, connection-changed 409, identity_required, and uncertain dispatch', () => {
    const mismatch = { code: 'preview_mismatch', retry: 'reapprove', dispatch: 'not_dispatched' }
    expect(requiresReapproval(mismatch)).toBe(true)
    expect(isResourceActionDispatchUncertain(mismatch)).toBe(false)
    expect(isConnectionChangedError(mismatch)).toBe(false)

    const connChanged = Object.assign(new Error('The active cluster connection changed. Reload this view before trying again.'), {
      code: 'invalid_request',
      retry: 'none',
      dispatch: 'not_dispatched',
      status: 409,
    })
    expect(isConnectionChangedError(connChanged)).toBe(true)
    expect(requiresReapproval(connChanged)).toBe(false)
    expect(isResourceActionDispatchUncertain(connChanged)).toBe(false)
    expect(resourceActionDialogResult(connChanged)).toEqual({
      state: 'error',
      title: 'Cluster connection changed',
      message: 'The active cluster connection changed. Reload this view before trying again.',
    })

    const badRequest = Object.assign(new Error('replicas must be >= 0'), {
      code: 'invalid_request',
      retry: 'none',
      dispatch: 'not_dispatched',
      status: 400,
    })
    expect(isConnectionChangedError(badRequest)).toBe(false)
    expect(resourceActionDialogResult(badRequest)).toEqual({
      state: 'error',
      message: 'replicas must be >= 0',
    })

    const replaced = Object.assign(new Error('UID changed'), {
      code: 'target_replaced',
      retry: 'reapprove',
      dispatch: 'not_dispatched',
    })
    expect(requiresReapproval(replaced)).toBe(false)
    expect(isTargetReplacedError(replaced)).toBe(true)
    expect(resourceActionDialogResult(replaced)).toEqual({
      state: 'error',
      title: 'Target changed',
      message: 'UID changed Close and reselect it before trying again.',
    })

    const identityErr = Object.assign(new Error('human identity required'), {
      code: 'identity_required',
      retry: 'none',
      dispatch: 'not_dispatched',
    })
    expect(isResourceActionDispatchUncertain(identityErr)).toBe(false)
    expect(resourceActionDialogResult(identityErr)).toEqual({
      state: 'error',
      title: 'User identity required',
      message: 'human identity required',
    })

    const unknownErr = Object.assign(new Error('timeout'), {
      code: 'dispatch_unknown',
      retry: 'none',
      dispatch: 'unknown',
    })
    expect(isResourceActionDispatchUncertain(unknownErr)).toBe(true)
    expect(resourceActionDialogResult(unknownErr)?.state).toBe('unknown')

    const appliedErr = { code: 'execution_conflict', retry: 'none', dispatch: 'applied' }
    expect(isResourceActionDispatchUncertain(appliedErr)).toBe(true)
  })
})
