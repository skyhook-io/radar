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
  previewDeltaLines,
  previewFactItems,
  previewHasWarnings,
  previewWarnings,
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
    [{ kind: 'jobs', group: 'batch', verb: 'suspend' as const }, 'batch/Job/suspend'],
    [{ kind: 'Job', apiVersion: 'batch/v1', verb: 'resume' as const }, 'batch/Job/resume'],
    [{ kind: 'deployments', group: 'apps', verb: 'restart' as const }, 'apps/Deployment/restart'],
    [{ kind: 'statefulsets', group: 'apps', verb: 'restart' as const }, 'apps/StatefulSet/restart'],
    [{ kind: 'daemonsets', group: 'apps', verb: 'restart' as const }, 'apps/DaemonSet/restart'],
    [{ kind: 'rollouts', apiVersion: 'argoproj.io/v1alpha1', verb: 'restart' as const }, 'argoproj.io/Rollout/restart'],
    [{ kind: 'deployments', group: 'apps', verb: 'rollback' as const }, 'apps/Deployment/rollback'],
    [{ kind: 'statefulsets', group: 'apps', verb: 'rollback' as const }, 'apps/StatefulSet/rollback'],
    [{ kind: 'StatefulSet', apiVersion: 'apps/v1', verb: 'rollback' as const }, 'apps/StatefulSet/rollback'],
    [{ kind: 'daemonsets', group: 'apps', verb: 'rollback' as const }, 'apps/DaemonSet/rollback'],
    [{ kind: 'DaemonSet', apiVersion: 'apps/v1', verb: 'rollback' as const }, 'apps/DaemonSet/rollback'],
    [{ kind: 'cronjobs', apiVersion: 'batch/v1', verb: 'trigger' as const }, 'batch/CronJob/trigger'],
    [{ kind: 'pods', group: '', verb: 'evict' as const }, 'core/Pod/evict'],
    [{ kind: 'Pod', group: 'core', verb: 'evict' as const }, 'core/Pod/evict'],
    [{ kind: 'pods', apiVersion: 'v1', verb: 'evict' as const }, 'core/Pod/evict'],
    [{ kind: 'nodes', group: '', verb: 'cordon' as const }, 'core/Node/cordon'],
    [{ kind: 'Node', apiVersion: 'v1', verb: 'uncordon' as const }, 'core/Node/uncordon'],
    [{ kind: 'nodes', group: 'core', verb: 'drain' as const }, 'core/Node/drain'],
  ])('derives exact action ID %j -> %s', (input, expected) => {
    expect(deriveResourceActionId(input)).toBe(expected)
  })

  it.each([
    { kind: 'deployments', group: 'vendor.io', verb: 'scale' as const },
    { kind: 'deployments', group: '', verb: 'scale' as const },
    { kind: 'deployments', verb: 'scale' as const },
    { kind: 'statefulsets', group: 'vendor.io', verb: 'rollback' as const },
    { kind: 'daemonsets', group: 'vendor.io', verb: 'rollback' as const },
    { kind: 'rollouts', group: 'argoproj.io', verb: 'rollback' as const },
    { kind: 'Rollout', apiVersion: 'argoproj.io/v1alpha1', verb: 'rollback' as const },
    { kind: 'daemonsets', group: 'apps', verb: 'scale' as const },
    { kind: 'jobs', group: 'batch.volcano.sh', verb: 'suspend' as const },
    { kind: 'pods', group: 'vendor.io', verb: 'evict' as const },
    { kind: 'nodes', group: 'vendor.io', verb: 'drain' as const },
    { kind: 'nodes', group: '', verb: 'evict' as const },
  ])('returns null for colliding or uncovered target %j', (input) => {
    expect(deriveResourceActionId(input)).toBeNull()
  })

  it('covers all 30 known resource action IDs', () => {
    expect(Object.values(RESOURCE_ACTION_IDS)).toHaveLength(30)
    expect(RESOURCE_ACTION_IDS.nodeCordon).toBe('core/Node/cordon')
    expect(RESOURCE_ACTION_IDS.nodeUncordon).toBe('core/Node/uncordon')
    expect(RESOURCE_ACTION_IDS.nodeDrain).toBe('core/Node/drain')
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
      { code: 'future_policy_notice', severity: 'critical', message: 'Future policy requires manual review.' },
    ],
    fromPreview: {
      digest: 'v1:sha256:abc',
      actionVersion: 1,
      apiVersion: 'apps/v1',
      preconditions: [{ uid: 'uid-1' }],
    },
  }

  it('accepts known and unknown warning severities, formats ObjectRef deltas/writes, and exact controller facts', () => {
    expect(previewWarnings(samplePreview)).toEqual([
      'HPA may override manual replica count.',
      'Future policy requires manual review.',
    ])
    expect(
      previewHasWarnings({
        ...samplePreview,
        facts: {},
        warnings: [{ code: 'future_notice', severity: 'caution', message: 'Review future caution warning.' }],
      }),
    ).toBe(true)
    expect(previewDeltaLines(samplePreview)).toEqual([
      { object: 'Deployment prod/api', changeType: 'update', path: '/spec/replicas', before: '2', after: '5' },
    ])
    expect(previewWrites(samplePreview)).toEqual([
      { summary: 'update Deployment prod/api', detail: '/spec/replicas: 2 -> 5' },
    ])
    const generatedPreview = (before: unknown) => ({
      ...samplePreview,
      changes: [{ ...samplePreview.changes[0], deltas: [{ path: '/metadata/annotations/example.com~1at', before, after: '<generated-at-execute>' }] }],
    })
    const generated = (before: unknown) => previewDeltaLines(generatedPreview(before))[0]
    expect(previewWrites(generatedPreview(null))[0].detail).toBe('/metadata/annotations/example.com/at = the time you confirm')
    expect(generated(null)).toMatchObject({ path: '/metadata/annotations/example.com/at', before: undefined, after: 'the time you confirm' })
    expect(generated('2026-01-01T00:00:00Z')).toMatchObject({ before: '2026-01-01T00:00:00Z', after: 'the time you confirm' })
    const facts = previewFactItems(samplePreview.facts)
    expect(facts.warnings).toEqual([
      'Managed by HorizontalPodAutoscaler prod/api-hpa',
    ])
    expect(facts.notes).toEqual([
      'Could not check GitOps ownership (you may not list it).',
    ])
  })

  it('reads a null value as an added or removed field and unescapes the path', () => {
    const lines = previewDeltaLines({
      ...samplePreview,
      changes: [{ ...samplePreview.changes[0], deltas: [
        { path: '/metadata/annotations/a', before: null, after: 'true' },
        { path: '/metadata/annotations/example.com~1b~0c', before: '3', after: null },
      ] }],
    })
    expect(lines.map(({ path, before, after }) => [path, before, after])).toEqual([
      ['/metadata/annotations/a', undefined, 'true'],
      ['/metadata/annotations/example.com/b~c', '3', undefined],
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
  it('distinguishes reapproval, typed connection_changed, target_replaced, open-enum codes, and uncertain dispatch', () => {
    const mismatch = { code: 'preview_mismatch', retry: 'reapprove', dispatch: 'not_dispatched' }
    expect(requiresReapproval(mismatch)).toBe(true)
    expect(isResourceActionDispatchUncertain(mismatch)).toBe(false)
    expect(isConnectionChangedError(mismatch)).toBe(false)

    const connChanged = Object.assign(new Error('The active cluster connection changed.'), {
      code: 'connection_changed',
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
      message: 'The active cluster connection changed. Reload or reconnect this view before trying again.',
    })

    // 409 invalid_request is no longer heuristically classified as connection_changed.
    const conflictInvalidRequest = Object.assign(new Error('stale parameter format'), {
      code: 'invalid_request',
      retry: 'none',
      dispatch: 'not_dispatched',
      status: 409,
    })
    expect(isConnectionChangedError(conflictInvalidRequest)).toBe(false)
    expect(resourceActionDialogResult(conflictInvalidRequest)).toEqual({
      state: 'error',
      message: 'stale parameter format',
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
      retry: 'none',
      dispatch: 'not_dispatched',
      status: 409,
    })
    expect(requiresReapproval(replaced)).toBe(false)
    expect(isTargetReplacedError(replaced)).toBe(true)
    expect(isResourceActionDispatchUncertain(replaced)).toBe(false)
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

    // Future unknown error codes honor known retry/dispatch fields.
    const futureReapprove = { code: 'future_policy_drift', retry: 'reapprove', dispatch: 'not_dispatched', status: 409 }
    expect(requiresReapproval(futureReapprove)).toBe(true)
    expect(isResourceActionDispatchUncertain(futureReapprove)).toBe(false)

    const futureLater = { code: 'future_rate_limit', retry: 'later', dispatch: 'not_dispatched', status: 503 }
    expect(requiresReapproval(futureLater)).toBe(false)
    expect(isResourceActionDispatchUncertain(futureLater)).toBe(false)

    const unknownErr = Object.assign(new Error('timeout'), {
      code: 'dispatch_unknown',
      retry: 'none',
      dispatch: 'unknown',
    })
    expect(isResourceActionDispatchUncertain(unknownErr)).toBe(true)
    expect(resourceActionDialogResult(unknownErr)?.state).toBe('unknown')

    // Unknown or removed dispatch values are treated as ambiguous and never retried.
    const futureDispatchErr = Object.assign(new Error('write state unclear'), {
      code: 'future_ambiguous_code',
      retry: 'reapprove',
      dispatch: 'partially_applied',
      status: 409,
    })
    expect(isResourceActionDispatchUncertain(futureDispatchErr)).toBe(true)
    expect(requiresReapproval(futureDispatchErr)).toBe(false)
    expect(resourceActionDialogResult(futureDispatchErr)?.state).toBe('unknown')

    const removedAppliedDispatchErr = Object.assign(new Error('already applied'), {
      code: 'execution_conflict',
      retry: 'none',
      dispatch: 'applied',
      status: 409,
    })
    expect(isResourceActionDispatchUncertain(removedAppliedDispatchErr)).toBe(true)
    expect(resourceActionDialogResult(removedAppliedDispatchErr)?.state).toBe('unknown')

    // Known or future codes cannot override write-dispatch uncertainty.
    const connChangedUncertain = Object.assign(new Error('connection dropped after send'), {
      code: 'connection_changed',
      retry: 'none',
      dispatch: 'unknown',
      status: 409,
    })
    expect(isResourceActionDispatchUncertain(connChangedUncertain)).toBe(true)
    expect(resourceActionDialogResult(connChangedUncertain)?.state).toBe('unknown')
  })

  it('keeps a partially applied envelope uncertain and never offers reapproval from it', () => {
    const partial = Object.assign(new Error('drain of Node worker-1 is incomplete'), {
      code: 'partially_applied',
      retry: 'reapprove',
      dispatch: 'partial',
      status: 503,
    })
    expect(isResourceActionDispatchUncertain(partial)).toBe(true)
    expect(requiresReapproval(partial)).toBe(false)
  })
})
