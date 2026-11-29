import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import {
  RESOURCE_ACTION_IDS,
  SCALAR_RESOURCE_ACTION_IDS,
  TYPED_RESOURCE_ACTION_IDS,
  isActionAccessResponse,
  isActionExecuteResult,
  isActionPreview,
  isActionPreviewDetails,
  isResourceActionID,
  type ActionExecuteResult,
  type ActionPreview,
  type ActionPreviewDetails,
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
) as Record<'scale' | 'restart' | 'rollback' | 'trigger' | 'evict', FixturePair>

function summarizePreview(p: ActionPreviewDetails | ActionPreview): string {
  switch (p.actionId) {
    case 'apps/Deployment/rollback':
      return `rev:${p.change.revision}:${p.change.replicaSetUID}:${p.change.changedPaths.length}`
    case 'batch/CronJob/trigger':
      return `job:${p.change.jobName}:${p.change.payloadDigest}`
    case 'core/Pod/evict':
      return `pod:${p.change.controller.kind}/${p.change.controller.name}:${p.change.disruption?.podDisruptionBudgets.join(',') ?? 'unknown'}`
    default:
      return `scalar:${p.change.field}:${String(p.change.before)}->${String(p.change.after)}`
  }
}

function summarizeExecute(r: ActionExecuteResult): string {
  switch (r.actionId) {
    case 'apps/Deployment/rollback':
      return `${r.outcome}:rv:${r.result.resourceVersion}:gen:${r.result.generation}:${r.result.templateDigest}`
    case 'batch/CronJob/trigger':
      return `${r.outcome}:job:${r.result.jobNamespace}/${r.result.jobName}:${r.result.jobUID}`
    case 'core/Pod/evict':
      return `${r.outcome}:evicted:${r.target.uid}:${String(r.result.accepted)}`
    default:
      return `${r.outcome}:${r.result.field}:${String(r.result.after)}:rv:${r.result.resourceVersion}`
  }
}

describe('unified resource action wire fixtures (Go <-> TS agreement)', () => {
  it('covers all 14 unified resource action IDs', () => {
    expect(SCALAR_RESOURCE_ACTION_IDS).toHaveLength(11)
    expect(TYPED_RESOURCE_ACTION_IDS).toEqual([
      'apps/Deployment/rollback',
      'batch/CronJob/trigger',
      'core/Pod/evict',
    ])
    expect(RESOURCE_ACTION_IDS).toHaveLength(14)
    for (const id of RESOURCE_ACTION_IDS) {
      expect(isResourceActionID(id)).toBe(true)
    }
    expect(isResourceActionID('core/Node/cordon')).toBe(false)
  })

  it('decodes Go-marshalled scale and restart preview and execute fixtures', () => {
    const { preview: scalePrev, execute: scaleExec } = fixtures.scale
    expect(isActionPreview(scalePrev)).toBe(true)
    expect(isActionExecuteResult(scaleExec)).toBe(true)
    if (isActionPreview(scalePrev) && isActionExecuteResult(scaleExec)) {
      expect(summarizePreview(scalePrev)).toBe('scalar:spec.replicas:2->5')
      expect(summarizeExecute(scaleExec)).toBe('stored:spec.replicas:5:rv:415')
      expect(scalePrev.parameters).toEqual({ replicas: 5 })
      expect(scaleExec.target.resourceVersion).toBe('412')
    }

    const { preview: restartPrev, execute: restartExec } = fixtures.restart
    expect(isActionPreview(restartPrev)).toBe(true)
    expect(isActionExecuteResult(restartExec)).toBe(true)
    if (isActionPreview(restartPrev) && isActionExecuteResult(restartExec)) {
      expect(restartPrev.parameters).toEqual({ restartAt: '2026-11-28T12:00:00.123456789Z' })
      expect(summarizeExecute(restartExec)).toBe(
        'stored:spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]:2026-11-28T12:00:00.123456789Z:rv:416',
      )
    }
  })

  it('decodes Go-marshalled rollback, trigger, and evict preview and execute fixtures', () => {
    const { preview: rbPrev, execute: rbExec } = fixtures.rollback
    expect(isActionPreview(rbPrev)).toBe(true)
    expect(isActionExecuteResult(rbExec)).toBe(true)
    if (isActionPreview(rbPrev) && isActionExecuteResult(rbExec)) {
      expect(summarizePreview(rbPrev)).toBe('rev:5:rs-uid-5:2')
      expect(summarizeExecute(rbExec)).toBe(`stored:rv:419:gen:8:sha256:${'a'.repeat(64)}`)
      expect(rbPrev.parameters).toEqual({ revision: 5 })
      expect(rbExec.target.resourceVersion).toBe('412')
    }

    const { preview: trigPrev, execute: trigExec } = fixtures.trigger
    expect(isActionPreview(trigPrev)).toBe(true)
    expect(isActionExecuteResult(trigExec)).toBe(true)
    if (isActionPreview(trigPrev) && isActionExecuteResult(trigExec)) {
      expect(summarizePreview(trigPrev)).toBe(`job:nightly-reconcile-manual-7f9k2:sha256:${'b'.repeat(64)}`)
      expect(summarizeExecute(trigExec)).toBe('created:job:shop/nightly-reconcile-manual-7f9k2:job-uid-99')
      expect(trigPrev.parameters).toEqual({ jobName: 'nightly-reconcile-manual-7f9k2' })
    }

    const { preview: evPrev, execute: evExec } = fixtures.evict
    expect(isActionPreview(evPrev)).toBe(true)
    expect(isActionExecuteResult(evExec)).toBe(true)
    if (isActionPreview(evPrev) && isActionExecuteResult(evExec)) {
      expect(evPrev.target.group).toBe('')
      expect(evPrev.target.generation).toBeUndefined()
      expect(evPrev.parameters).toBeUndefined()
      expect(summarizePreview(evPrev)).toBe('pod:ReplicaSet/checkout-6f8b9c7d5:checkout-pdb')
      expect(summarizeExecute(evExec)).toBe('accepted:evicted:pod-uid-3:true')
    }
  })

  it('accepts additive response fields while rejecting bad parameters, outcomes, tokens, and invariants', () => {
    // Additive fields on envelope, target, change, and result are accepted.
    const additiveScalePreview = {
      ...(structuredClone(fixtures.scale.preview) as Record<string, unknown>),
      futureEnvelopeField: true,
      change: {
        ...((fixtures.scale.preview as { change: Record<string, unknown> }).change),
        routingImpact: { matchedPods: 3 },
      },
    }
    expect(isActionPreview(additiveScalePreview)).toBe(true)

    const additiveEvictExec = {
      ...(structuredClone(fixtures.evict.execute) as Record<string, unknown>),
      futureField: 'ok',
      result: { accepted: true, detail: 'queued' },
    }
    expect(isActionExecuteResult(additiveEvictExec)).toBe(true)

    // Unknown or mismatched fields inside executable parameters are rejected.
    const badScaleParams = structuredClone(fixtures.scale.preview) as { parameters: Record<string, unknown> }
    badScaleParams.parameters.extra = true
    expect(isActionPreview(badScaleParams)).toBe(false)

    const mismatchedScaleParams = structuredClone(fixtures.scale.preview) as { parameters: Record<string, unknown> }
    mismatchedScaleParams.parameters.replicas = 9
    expect(isActionPreview(mismatchedScaleParams)).toBe(false)

    // Wrong outcome, missing controller, accepted=false, jobUID==target.uid rejected.
    const wrongEvictOutcome = structuredClone(fixtures.evict.execute) as Record<string, unknown>
    wrongEvictOutcome.outcome = 'stored'
    expect(isActionExecuteResult(wrongEvictOutcome)).toBe(false)

    const evictPreview = structuredClone(fixtures.evict.preview) as { change: Record<string, unknown> }
    delete evictPreview.change.controller
    expect(isActionPreview(evictPreview)).toBe(false)

    const evictExec = structuredClone(fixtures.evict.execute) as { result: Record<string, unknown> }
    evictExec.result.accepted = false
    expect(isActionExecuteResult(evictExec)).toBe(false)

    const triggerExec = structuredClone(fixtures.trigger.execute) as {
      target: { uid: string }
      result: Record<string, unknown>
    }
    triggerExec.result.jobUID = triggerExec.target.uid
    expect(isActionExecuteResult(triggerExec)).toBe(false)

    // Access response validation.
    expect(isActionAccessResponse({ actionId: 'core/Pod/evict', access: 'allowed' })).toBe(true)
    expect(isActionAccessResponse({ actionId: 'core/Pod/evict', access: 'denied', futureNote: 'ok' })).toBe(true)
    expect(isActionAccessResponse({ actionId: 'core/Pod/evict', access: 'maybe' })).toBe(false)
    expect(isActionAccessResponse({ actionId: '', access: 'allowed' })).toBe(false)
  })

  it('validates token-free ActionPreviewDetails while rejecting previewToken/reviewToken', () => {
    for (const key of ['scale', 'restart', 'rollback', 'trigger', 'evict'] as const) {
      const preview = structuredClone(fixtures[key].preview) as Record<string, unknown>
      const details = structuredClone(preview)
      delete details.previewToken
      delete details.parameters

      expect(isActionPreviewDetails(details)).toBe(true)
      expect(isActionPreview(details)).toBe(false)
      expect(isActionPreviewDetails(preview)).toBe(false)
      expect(isActionPreviewDetails({ ...details, reviewToken: 'a'.repeat(64) })).toBe(false)
      // Additive display fields are allowed on details.
      expect(isActionPreviewDetails({ ...details, extraDisplayMeta: true })).toBe(true)
    }

    for (const bad of [null, undefined, 'string', 42, [], {}, { actionId: 'core/Pod/evict' }]) {
      expect(isActionPreviewDetails(bad)).toBe(false)
      expect(isActionPreview(bad)).toBe(false)
      expect(isActionExecuteResult(bad)).toBe(false)
    }
  })
})
