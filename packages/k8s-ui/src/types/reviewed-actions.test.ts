import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import {
  TYPED_REVIEWED_ACTION_IDS,
  isTypedReviewDetails,
  isTypedReviewExecuteResult,
  isTypedReviewPreview,
  isTypedReviewedActionID,
  type TypedReviewDetails,
  type TypedReviewExecuteResult,
  type TypedReviewPreview,
} from './reviewed-actions'

interface FixturePair {
  preview: unknown
  execute: unknown
}

const fixtures = JSON.parse(
  readFileSync(
    fileURLToPath(new URL('../../../../pkg/resourceactions/testdata/typed_review_fixtures.json', import.meta.url)),
    'utf8',
  ),
) as Record<'rollback' | 'trigger' | 'evict', FixturePair>

function summarizePreview(p: TypedReviewDetails | TypedReviewPreview): string {
  switch (p.actionId) {
    case 'apps/Deployment/rollback':
      return `rev:${p.change.revision}:${p.change.replicaSetUID}:${p.change.changedPaths.length}`
    case 'batch/CronJob/trigger':
      return `job:${p.change.jobName}:${p.change.payloadDigest}`
    case 'core/Pod/evict':
      return `pod:${p.change.controller.kind}/${p.change.controller.name}:${p.change.disruption?.podDisruptionBudgets.join(',') ?? 'unknown'}`
  }
}

function summarizeExecute(r: TypedReviewExecuteResult): string {
  switch (r.actionId) {
    case 'apps/Deployment/rollback':
      return `rv:${r.result.resourceVersion}:gen:${r.result.generation}:${r.result.templateDigest}`
    case 'batch/CronJob/trigger':
      return `job:${r.result.jobNamespace}/${r.result.jobName}:${r.result.jobUID}`
    case 'core/Pod/evict':
      return `evicted:${r.target.uid}:${String(r.result.accepted)}`
  }
}

describe('typed reviewed action wire fixtures (Go <-> TS agreement)', () => {
  it('covers all three typed reviewed action IDs', () => {
    expect(TYPED_REVIEWED_ACTION_IDS).toEqual([
      'apps/Deployment/rollback',
      'batch/CronJob/trigger',
      'core/Pod/evict',
    ])
    for (const id of TYPED_REVIEWED_ACTION_IDS) {
      expect(isTypedReviewedActionID(id)).toBe(true)
    }
    expect(isTypedReviewedActionID('apps/Deployment/scale')).toBe(false)
  })

  it('decodes Go-marshalled rollback preview and execute fixtures', () => {
    const { preview, execute } = fixtures.rollback
    expect(isTypedReviewPreview(preview)).toBe(true)
    expect(isTypedReviewExecuteResult(execute)).toBe(true)
    if (!isTypedReviewPreview(preview) || !isTypedReviewExecuteResult(execute)) return

    expect(summarizePreview(preview)).toBe('rev:5:rs-uid-5:2')
    expect(summarizeExecute(execute)).toBe(
      `rv:419:gen:8:sha256:${'a'.repeat(64)}`,
    )
    expect(preview.target.generation).toBe(7)
    expect(execute.target.resourceVersion).toBe('412')
  })

  it('decodes Go-marshalled trigger preview and execute fixtures', () => {
    const { preview, execute } = fixtures.trigger
    expect(isTypedReviewPreview(preview)).toBe(true)
    expect(isTypedReviewExecuteResult(execute)).toBe(true)
    if (!isTypedReviewPreview(preview) || !isTypedReviewExecuteResult(execute)) return

    expect(summarizePreview(preview)).toBe(
      `job:nightly-reconcile-manual-7f9k2:sha256:${'b'.repeat(64)}`,
    )
    expect(summarizeExecute(execute)).toBe('job:shop/nightly-reconcile-manual-7f9k2:job-uid-99')
    expect(execute.target.uid).toBe('cj-uid-2')
  })

  it('decodes Go-marshalled evict preview and execute fixtures', () => {
    const { preview, execute } = fixtures.evict
    expect(isTypedReviewPreview(preview)).toBe(true)
    expect(isTypedReviewExecuteResult(execute)).toBe(true)
    if (!isTypedReviewPreview(preview) || !isTypedReviewExecuteResult(execute)) return

    expect(preview.target.group).toBe('')
    expect(preview.target.generation).toBeUndefined()
    expect(summarizePreview(preview)).toBe('pod:ReplicaSet/checkout-6f8b9c7d5:checkout-pdb')
    expect(summarizeExecute(execute)).toBe('evicted:pod-uid-3:true')
  })

  it('rejects scalar action IDs, missing Pod controller, extra keys, and invalid receipts', () => {
    const rollbackPreview = structuredClone(fixtures.rollback.preview) as Record<string, unknown>
    rollbackPreview.actionId = 'apps/Deployment/scale'
    expect(isTypedReviewPreview(rollbackPreview)).toBe(false)

    const evictPreview = structuredClone(fixtures.evict.preview) as { change: Record<string, unknown> }
    delete evictPreview.change.controller
    expect(isTypedReviewPreview(evictPreview)).toBe(false)

    const evictExec = structuredClone(fixtures.evict.execute) as { result: Record<string, unknown> }
    evictExec.result.accepted = false
    expect(isTypedReviewExecuteResult(evictExec)).toBe(false)

    const evictExecLegacyUID = structuredClone(fixtures.evict.execute) as { result: Record<string, unknown> }
    evictExecLegacyUID.result.podUID = 'pod-uid-3'
    expect(isTypedReviewExecuteResult(evictExecLegacyUID)).toBe(false)

    const triggerExec = structuredClone(fixtures.trigger.execute) as {
      target: { uid: string }
      result: Record<string, unknown>
    }
    triggerExec.result.jobUID = triggerExec.target.uid
    expect(isTypedReviewExecuteResult(triggerExec)).toBe(false)

    const triggerExecBadName = structuredClone(fixtures.trigger.execute) as {
      result: Record<string, unknown>
    }
    triggerExecBadName.result.jobName = 'UpperCase_Invalid'
    expect(isTypedReviewExecuteResult(triggerExecBadName)).toBe(false)
  })

  it('validates token-free TypedReviewDetails projections while rejecting reviewToken, unknown fields, and malformed objects', () => {
    for (const key of ['rollback', 'trigger', 'evict'] as const) {
      const preview = fixtures[key].preview as Record<string, unknown>
      const details = {
        actionId: preview.actionId,
        target: structuredClone(preview.target),
        change: structuredClone(preview.change),
      }
      expect(isTypedReviewDetails(details)).toBe(true)
      // Token-free details must not satisfy the cluster preview guard (reviewToken is required there).
      expect(isTypedReviewPreview(details)).toBe(false)
      // Cluster preview containing reviewToken must not satisfy the token-free details guard.
      expect(isTypedReviewDetails(preview)).toBe(false)
      // Extra unknown top-level field on details is rejected.
      expect(isTypedReviewDetails({ ...details, extraField: true })).toBe(false)
      // Unknown field inside target is rejected by both guards.
      expect(isTypedReviewDetails({
        ...details,
        target: { ...(details.target as Record<string, unknown>), extra: 'nope' },
      })).toBe(false)
      // Unknown field inside change is rejected by both guards.
      expect(isTypedReviewDetails({
        ...details,
        change: { ...(details.change as Record<string, unknown>), extra: 'nope' },
      })).toBe(false)
    }

    // Malformed objects and primitives are rejected.
    for (const bad of [null, undefined, 'string', 42, [], {}, { actionId: 'core/Pod/evict' }]) {
      expect(isTypedReviewDetails(bad)).toBe(false)
      expect(isTypedReviewPreview(bad)).toBe(false)
      expect(isTypedReviewExecuteResult(bad)).toBe(false)
    }

    // Malformed change fields (e.g. missing controller, invalid jobName, empty changedPaths) fail details too.
    const badEvict = structuredClone(fixtures.evict.preview) as Record<string, unknown>
    delete badEvict.reviewToken
    delete (badEvict.change as Record<string, unknown>).controller
    expect(isTypedReviewDetails(badEvict)).toBe(false)

    const badTrigger = structuredClone(fixtures.trigger.preview) as Record<string, unknown>
    delete badTrigger.reviewToken
    ;(badTrigger.change as Record<string, unknown>).jobName = 'Bad_Job_Name'
    expect(isTypedReviewDetails(badTrigger)).toBe(false)

    const badRollback = structuredClone(fixtures.rollback.preview) as Record<string, unknown>
    delete badRollback.reviewToken
    ;(badRollback.change as Record<string, unknown>).changedPaths = []
    expect(isTypedReviewDetails(badRollback)).toBe(false)
  })
})
