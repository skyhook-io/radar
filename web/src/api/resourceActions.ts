import { useCallback, useMemo, useRef, useSyncExternalStore } from 'react'
import { useMutation, useQueryClient, type QueryClient } from '@tanstack/react-query'
import {
  RESOURCE_ACTION_IDS,
  SVELTOS_CONFIG_GROUP,
  buildResourceActionTarget,
  isConnectionChangedError,
  isResourceActionDispatchUncertain,
  parseResourceActionId,
  readResourceActionError,
  sveltosProfileApiPath,
  requiresReapproval,
  supportsReviewedAction,
  type AccessReason,
  type ResourceActionAccessRequest,
  type ResourceActionAccessResponse,
  type ResourceActionAccessVerdict,
  type ResourceActionCallerIdentity,
  type ResourceActionClientAdapter,
  type ResourceActionDispatch,
  type ResourceActionErrorEnvelope,
  type ResourceActionExecuteResponse,
  type ResourceActionExecuteResult,
  type ResourceActionFromPreview,
  type ResourceActionID,
  type ResourceActionPreviewResponse,
  type ResourceActionRetry,
  type ResourceActionStage,
  type ResourceActionTarget,
  type SveltosPauseState,
} from '@skyhook-io/k8s-ui'
import { ApiError, apiFetch, resourceQueryOptions, useCapabilities, useRadarFeature } from './client'
import { apiUrl, getApiBase } from './config'
import { connectionHeaderValue, connectionHeaders } from './connectionBinding'
import { httpStatusMessage, markShownInline, readErrorResponse } from './httpErrors'
import { DEFAULT_OUTCOME_RECOVERY_INSTRUCTION, getReviewedActionOutcomeStore } from './reviewedActionMutation'
import { trimInfinitePages } from './sveltos'
import { showApiError, showApiNotice, showApiSuccess } from '../components/ui/Toast'

export type SveltosPauseOutcomeKind = 'applied' | 'alreadyInDesiredState'

export interface SveltosPauseOutcome {
  outcome: SveltosPauseOutcomeKind
  uid?: string
  resourceVersion: string
  paused: boolean
  pauseAnnotationPresent: boolean
  pauseState: SveltosPauseState
  reconciliationLabel?: string
}

export interface SveltosProfilePauseOptions {
  /**
   * Explicit Radar API base (e.g. from Radar Hub targeting a management
   * cluster) used without mutating the global API base. When provided, the
   * host is responsible for capability gating.
   */
  apiBase?: string
  /** Called when a pause/resume write succeeds, even if the dialog unmounts before completion. */
  onWritten?: (result: SveltosPauseOutcome) => void
  /** When the caller issues its own scoped fresh detail read, mark profile detail queries stale without double-fetching. */
  skipProfileRefetch?: boolean
  /** The caller settles the overview from its own fresh readback. */
  skipOverviewRefetch?: boolean
}

export function resolveSveltosPauseApiBase(apiBase?: string): string {
  if (apiBase) return apiBase.replace(/\/+$/, '')
  return getApiBase()
}

export function useSveltosProfilePause(pause: boolean, hookOptions?: SveltosProfilePauseOptions) {
  const queryClient = useQueryClient()
  const hasExplicitHookBase = Boolean(hookOptions?.apiBase)
  const { guard } = useRadarFeature('sveltos', { enabled: !hasExplicitHookBase })
  const onWrittenRef = useRef(hookOptions?.onWritten)
  onWrittenRef.current = hookOptions?.onWritten
  return useMutation({
    mutationFn: async (vars: {
      kind: 'clusterprofiles' | 'profiles'
      namespace: string
      name: string
      uid: string
      resourceVersion: string
      apiBase?: string
      connectionId?: string | undefined
    }): Promise<SveltosPauseOutcome> => {
      const { kind, namespace, name, uid, resourceVersion, apiBase: callApiBase } = vars
      const hasExplicitTarget = hasExplicitHookBase
      const resolvedApiBase = resolveSveltosPauseApiBase(callApiBase ?? hookOptions?.apiBase)
      const connectionId = 'connectionId' in vars ? vars.connectionId : connectionHeaderValue(resolvedApiBase)
      const path = `${sveltosProfileApiPath(kind, namespace || '_', name)}/${pause ? 'pause' : 'resume'}`
      const post = async () => {
        const response = await apiFetch(
          apiUrl(path, resolvedApiBase),
          {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', ...connectionHeaders(connectionId) },
            body: JSON.stringify({ resourceVersion, uid }),
          },
          { connectionId },
        )
        if (!response.ok) {
          const { body, unknownRoute } = await readErrorResponse(response)
          throw new ApiError(
            body.error || httpStatusMessage(response.status, response.statusText),
            response.status,
            body,
            { unknownRoute },
          )
        }
        return response.json() as Promise<SveltosPauseOutcome>
      }
      const updated = await (hasExplicitTarget ? post() : guard(post))

      const sameTarget = hasExplicitTarget
        ? connectionHeaderValue(resolvedApiBase) === connectionId
        : getApiBase() === resolvedApiBase && connectionHeaderValue(resolvedApiBase) === connectionId

      if (updated.pauseAnnotationPresent !== pause) {
        if (sameTarget) {
          trimInfinitePages(queryClient, ['sveltos', 'profile', resolvedApiBase, kind, namespace, name])
          trimInfinitePages(queryClient, ['sveltos', 'overview', resolvedApiBase])
          void queryClient.invalidateQueries({ queryKey: ['sveltos', 'profile', resolvedApiBase, kind, namespace, name] })
          void queryClient.invalidateQueries({ queryKey: ['sveltos', 'overview', resolvedApiBase] })
          if (resolvedApiBase === getApiBase()) {
            const rawKey = resourceQueryOptions(kind, namespace, name, SVELTOS_CONFIG_GROUP).queryKey
            void queryClient.invalidateQueries({ queryKey: rawKey, exact: true })
          }
        }
        const error = new Error(pause
          ? 'Kubernetes returned the profile without the pause annotation.'
          : 'Kubernetes returned the profile with the pause annotation still set.')
        markShownInline(error)
        throw error
      }

      if (sameTarget) {
        if (!hookOptions?.skipOverviewRefetch) {
          trimInfinitePages(queryClient, ['sveltos', 'overview', resolvedApiBase])
          void queryClient.invalidateQueries({ queryKey: ['sveltos', 'overview', resolvedApiBase] })
        }
        if (!hookOptions?.skipProfileRefetch) {
          trimInfinitePages(queryClient, ['sveltos', 'profile', resolvedApiBase, kind, namespace, name])
          void queryClient.invalidateQueries({ queryKey: ['sveltos', 'profile', resolvedApiBase, kind, namespace, name] })
        } else {
          void queryClient.invalidateQueries({
            queryKey: ['sveltos', 'profile', resolvedApiBase, kind, namespace, name],
            refetchType: 'none',
          })
        }
        if (resolvedApiBase === getApiBase()) {
          const rawKey = resourceQueryOptions(kind, namespace, name, SVELTOS_CONFIG_GROUP).queryKey
          void queryClient.invalidateQueries({ queryKey: rawKey, exact: true })
        }
      }
      return updated
    },
    onSuccess: (result) => {
      if (result.outcome === 'alreadyInDesiredState') {
        showApiNotice(pause ? 'Profile was already paused' : 'Profile was already resumed', undefined, 'info')
      } else {
        showApiSuccess(pause ? 'Profile pause request accepted' : 'Profile resume request accepted')
      }
      onWrittenRef.current?.(result)
    },
    meta: {
      errorMessage: pause ? 'Could not pause the profile' : 'Could not resume the profile',
    },
  })
}

export interface ResourceActionRequestOptions {
  apiBase?: string
  connectionId?: string
  signal?: AbortSignal
}

export class ResourceActionError extends ApiError {
  readonly code: string
  readonly retry: ResourceActionRetry
  readonly dispatch: ResourceActionDispatch
  readonly executionId?: string
  readonly envelope?: ResourceActionErrorEnvelope

  constructor(params: {
    message: string
    status: number
    code: string
    retry: ResourceActionRetry
    dispatch: ResourceActionDispatch
    executionId?: string
    envelope?: ResourceActionErrorEnvelope
    data?: Record<string, unknown>
    unknownRoute?: boolean
  }) {
    super(params.message, params.status, params.data, { unknownRoute: params.unknownRoute })
    this.name = 'ResourceActionError'
    this.code = params.code
    this.retry = params.retry
    this.dispatch = params.dispatch
    this.executionId = params.executionId
    this.envelope = params.envelope
  }
}

export function resourceActionPath(actionId: ResourceActionID, stage: ResourceActionStage): string {
  const parsed = parseResourceActionId(actionId)
  if (!parsed) throw new Error(`Invalid resource action ID: "${actionId}"`)
  return `/resource-actions/${encodeURIComponent(parsed.group)}/${encodeURIComponent(parsed.kind)}/${encodeURIComponent(parsed.verb)}/${stage}`
}

function createExecutionId(): string {
  return typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
    ? crypto.randomUUID()
    : `exec-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`
}

const VALID_RETRY = new Set<string>(['none', 'reapprove', 'later'])
const VALID_ACCESS = new Set<string>(['allowed', 'denied', 'unknown'])

function parseCallerIdentity(raw: unknown): ResourceActionCallerIdentity | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const obj = raw as Record<string, unknown>
  if (typeof obj.user !== 'string' || !obj.user.trim()) return null
  if (obj.groups !== undefined) {
    if (!Array.isArray(obj.groups) || !obj.groups.every((g) => typeof g === 'string')) return null
    return { user: obj.user, groups: [...obj.groups] }
  }
  return { user: obj.user }
}

function parseExecuteResponse(
  status: number,
  raw: unknown,
  expectedExecutionId: string,
): ResourceActionExecuteResponse {
  const invalid = () =>
    new ResourceActionError({
      message: 'Radar returned an unexpected execution response.',
      status,
      code: 'dispatch_unknown',
      retry: 'none',
      dispatch: 'unknown',
    })
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) throw invalid()
  const body = raw as Record<string, unknown>
  if (typeof body.executionId !== 'string' || !expectedExecutionId || body.executionId !== expectedExecutionId) {
    throw invalid()
  }
  let executedAs: ResourceActionCallerIdentity | undefined
  if (body.executedAs !== undefined) {
    const parsed = parseCallerIdentity(body.executedAs)
    if (!parsed) throw invalid()
    executedAs = parsed
  }
  if (status === 202 && body.outcome === 'accepted') {
    if (body.effects !== undefined) throw invalid()
    return { executionId: body.executionId, outcome: 'accepted', ...(executedAs ? { executedAs } : {}) }
  }
  if (status === 200 && (body.outcome === 'applied' || body.outcome === 'noop')) {
    return { executionId: body.executionId, outcome: body.outcome, ...(executedAs ? { executedAs } : {}) }
  }
  throw invalid()
}

function parseAccessResponse(status: number, raw: unknown): ResourceActionAccessResponse {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    throw new ResourceActionError({
      message: 'Radar returned an unexpected access response.',
      status,
      code: 'invalid_response',
      retry: 'none',
      dispatch: 'not_dispatched',
    })
  }
  const access = (raw as Record<string, unknown>).access
  if (typeof access !== 'string' || !VALID_ACCESS.has(access)) {
    throw new ResourceActionError({
      message: 'Radar returned an unexpected access verdict.',
      status,
      code: 'invalid_response',
      retry: 'none',
      dispatch: 'not_dispatched',
    })
  }
  const reasonCode = (raw as Record<string, unknown>).reasonCode
  return {
    access: access as ResourceActionAccessVerdict,
    ...(typeof reasonCode === 'string' && VALID_ACCESS_REASONS.has(reasonCode) ? { reasonCode: reasonCode as AccessReason } : {}),
  }
}

const VALID_ACCESS_REASONS = new Set<string>(['user_denied', 'radar_ceiling', 'identity_unsupported', 'check_failed', 'impersonation_unavailable'])

function parsePreviewResponse(status: number, raw: unknown): ResourceActionPreviewResponse {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    throw new ResourceActionError({
      message: 'Radar returned an unexpected preview response.',
      status,
      code: 'invalid_response',
      retry: 'none',
      dispatch: 'not_dispatched',
    })
  }
  const body = raw as Record<string, unknown>
  const target = body.target as Record<string, unknown> | undefined
  const fromPreview = body.fromPreview as Record<string, unknown> | undefined
  if (!target || typeof target.uid !== 'string' || !fromPreview || typeof fromPreview.digest !== 'string') {
    throw new ResourceActionError({
      message: 'Radar returned an incomplete preview response.',
      status,
      code: 'invalid_response',
      retry: 'none',
      dispatch: 'not_dispatched',
    })
  }
  return raw as ResourceActionPreviewResponse
}

async function parseResourceActionErrorResponse(response: Response, stage: ResourceActionStage): Promise<ResourceActionError> {
  const { body, unknownRoute } = await readErrorResponse(response)
  const rawCode = typeof body.code === 'string' && body.code.trim() ? body.code : undefined
  const rawRetry = typeof body.retry === 'string' ? body.retry : undefined
  const rawDispatch = typeof body.dispatch === 'string' ? body.dispatch : undefined
  const message =
    (typeof body.message === 'string' && body.message) ||
    (typeof body.error === 'string' && body.error) ||
    `HTTP ${response.status}`
  const executionId = typeof body.executionId === 'string' ? body.executionId : undefined

  if (rawCode && rawRetry !== undefined && rawDispatch !== undefined) {
    const dispatch: ResourceActionDispatch =
      rawCode === 'dispatch_unknown' || rawDispatch !== 'not_dispatched' ? 'unknown' : 'not_dispatched'
    const retry: ResourceActionRetry =
      dispatch === 'not_dispatched' && VALID_RETRY.has(rawRetry) ? (rawRetry as ResourceActionRetry) : 'none'
    const envelope: ResourceActionErrorEnvelope = {
      code: rawCode,
      message,
      retry,
      dispatch,
      ...(executionId ? { executionId } : {}),
    }
    return new ResourceActionError({ ...envelope, status: response.status, envelope, data: body, unknownRoute })
  }

  const refusal = typeof body.error_code === 'string' ? body.error_code : undefined
  const hasUncertainDispatch = rawDispatch !== undefined && rawDispatch !== 'not_dispatched'
  const dispatch: ResourceActionDispatch =
    hasUncertainDispatch ||
    rawCode === 'dispatch_unknown' ||
    (stage === 'execute' && (response.status >= 500 || response.status === 408))
      ? 'unknown'
      : 'not_dispatched'
  const code = rawCode ?? (dispatch === 'unknown' ? 'dispatch_unknown' : refusal ?? `http_${response.status}`)
  return new ResourceActionError({ message, status: response.status, code, retry: 'none', dispatch, data: body, unknownRoute })
}

async function sendResourceActionRequest<TResponse>(
  path: string,
  stage: ResourceActionStage,
  body: unknown,
  options?: ResourceActionRequestOptions,
  expectedExecutionId?: string,
): Promise<TResponse> {
  let response: Response
  try {
    response = await apiFetch(apiUrl(path, options?.apiBase ?? getApiBase()), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...connectionHeaders(options?.connectionId) },
      body: JSON.stringify(body),
      signal: options?.signal,
    })
  } catch (err) {
    const detail = err instanceof Error && err.message ? err.message : 'Network error'
    if (stage === 'execute') {
      throw new ResourceActionError({
        message: `${detail}. Radar could not confirm whether Kubernetes applied this action.`,
        status: 503,
        code: 'dispatch_unknown',
        retry: 'none',
        dispatch: 'unknown',
      })
    }
    throw new ResourceActionError({
      message: detail,
      status: 503,
      code: 'temporarily_unavailable',
      retry: 'later',
      dispatch: 'not_dispatched',
    })
  }
  if (!response.ok) throw await parseResourceActionErrorResponse(response, stage)
  let raw: unknown
  try {
    raw = await response.json()
  } catch {
    if (stage === 'execute') {
      throw new ResourceActionError({
        message: 'Radar returned an unreadable response after execution.',
        status: response.status,
        code: 'dispatch_unknown',
        retry: 'none',
        dispatch: 'unknown',
      })
    }
    throw new ResourceActionError({
      message: `Radar returned an unreadable ${stage} response.`,
      status: response.status,
      code: 'invalid_response',
      retry: 'none',
      dispatch: 'not_dispatched',
    })
  }
  if (stage === 'execute') return parseExecuteResponse(response.status, raw, expectedExecutionId ?? '') as TResponse
  if (stage === 'access') return parseAccessResponse(response.status, raw) as TResponse
  return parsePreviewResponse(response.status, raw) as TResponse
}

/** Exact resource-action access check (`POST /api/resource-actions/{group}/{kind}/{verb}/access`). */
export function checkResourceActionAccess(
  actionId: ResourceActionID,
  target: ResourceActionTarget,
  options?: ResourceActionRequestOptions,
): Promise<ResourceActionAccessResponse> {
  const payload: ResourceActionAccessRequest = {
    target: buildResourceActionTarget(target),
  }
  return sendResourceActionRequest<ResourceActionAccessResponse>(resourceActionPath(actionId, 'access'), 'access', payload, options)
}

export function previewResourceAction<P extends Record<string, unknown> = Record<string, unknown>>(
  actionId: ResourceActionID,
  request: { target: ResourceActionTarget; parameters?: P; actionVersion?: number },
  options?: ResourceActionRequestOptions,
): Promise<ResourceActionPreviewResponse> {
  const payload = {
    target: buildResourceActionTarget(request.target),
    parameters: request.parameters ?? {},
    ...(request.actionVersion !== undefined ? { actionVersion: request.actionVersion } : {}),
  }
  return sendResourceActionRequest<ResourceActionPreviewResponse>(resourceActionPath(actionId, 'preview'), 'preview', payload, options)
}

export async function executeResourceAction<P extends Record<string, unknown> = Record<string, unknown>>(
  actionId: ResourceActionID,
  request: { target: ResourceActionTarget; parameters?: P; executionId: string; fromPreview: ResourceActionFromPreview },
  options?: ResourceActionRequestOptions,
): Promise<ResourceActionExecuteResponse> {
  const response = await sendResourceActionRequest<ResourceActionExecuteResponse>(
    resourceActionPath(actionId, 'execute'),
    'execute',
    {
      target: buildResourceActionTarget(request.target),
      parameters: request.parameters ?? {},
      executionId: request.executionId,
      fromPreview: request.fromPreview,
    },
    options,
    request.executionId,
  )
  if (actionId === RESOURCE_ACTION_IDS.podEvict && response.outcome !== 'accepted') {
    throw new ResourceActionError({
      message: 'Kubernetes did not confirm whether eviction was accepted.',
      status: 200,
      code: 'dispatch_unknown',
      retry: 'none',
      dispatch: 'unknown',
      executionId: response.executionId,
    })
  }
  return response
}

function targetReplacedError(): ResourceActionError {
  return new ResourceActionError({
    message: 'A different object now has this name. Close and reselect it before trying again.',
    status: 409,
    code: 'target_replaced',
    retry: 'none',
    dispatch: 'not_dispatched',
  })
}

/**
 * Executes a resource action from an approved preview. Verifies selected UID
 * before dispatch, sends one execute request, refreshes preview for explicit
 * reapproval on `retry: 'reapprove'`, and never auto-re-executes, retries
 * after uncertain dispatch, or downgrades to a legacy write.
 */
export async function executeReviewedActionWithRecovery<P extends Record<string, unknown> = Record<string, unknown>>({
  actionId,
  target,
  uid,
  parameters,
  preview,
  options,
  createId = createExecutionId,
}: {
  actionId: ResourceActionID
  target: ResourceActionTarget
  uid?: string
  parameters?: P
  preview: ResourceActionPreviewResponse
  options?: ResourceActionRequestOptions
  createId?: () => string
}): Promise<ResourceActionExecuteResult> {
  if (uid && preview.target.uid !== uid) {
    throw targetReplacedError()
  }
  const expectedUid = uid || preview.target.uid

  try {
    const response = await executeResourceAction(
      actionId,
      { target, parameters, executionId: createId(), fromPreview: preview.fromPreview },
      options,
    )
    return { status: 'completed', response, preview }
  } catch (err) {
    if (requiresReapproval(err)) {
      const reason = err instanceof Error ? err.message : 'The target changed before execution.'
      let refreshed: ResourceActionPreviewResponse
      try {
        refreshed = await previewResourceAction(actionId, { target, parameters }, options)
      } catch (refreshErr) {
        if (isConnectionChangedError(refreshErr)) {
          throw refreshErr
        }
        throw err
      }
      if (refreshed.target.uid !== expectedUid) {
        throw targetReplacedError()
      }
      return { status: 'reapprove', preview: refreshed, reason }
    }
    throw err
  }
}

export function actionQueryKeys(actionId: ResourceActionID, kind: string, target: ResourceActionTarget): unknown[][] {
  const parsed = parseResourceActionId(actionId)
  const namespace = target.namespace ?? ''
  const name = target.name
  const keys: unknown[][] =
    parsed?.group === 'batch' && parsed.kind === 'CronJob'
      ? [
          ['resources', 'cronjobs'],
          ['resources', 'jobs'],
          ['resource', 'cronjobs', namespace, name],
          ['workload-runs', 'cronjobs', namespace, name],
          ['applications'],
          ['dashboard'],
          ['resource-counts'],
          ['topology'],
        ]
      : [
          ['resources', kind],
          ['resource', kind, namespace, name],
          ...(parsed?.verb === 'rollback' ? [['workload-revisions', kind, namespace, name]] : []),
          ...(parsed?.group === 'core' && parsed.kind === 'Node' ? [['gpus']] : []),
          ['topology'],
        ]
  return keys
}

function invalidateQueriesForAction(queryClient: QueryClient, actionId: ResourceActionID, kind: string, target: ResourceActionTarget) {
  for (const queryKey of actionQueryKeys(actionId, kind, target)) queryClient.invalidateQueries({ queryKey })
}

const ACTION_SUCCESS_COPY: Record<string, { applied: string; noop?: string; accepted?: { title: string; detail?: string } }> = {
  scale: { applied: 'Workload scaled', noop: 'Workload already at requested replicas' },
  restart: { applied: 'Workload restarting', noop: 'Restart already requested' },
  'Deployment/pause': { applied: 'Rollout paused', noop: 'Rollout already paused' },
  'Deployment/resume': { applied: 'Rollout resumed', noop: 'Rollout already running' },
  rollback: { applied: 'Rollback initiated', noop: 'Already at selected revision' },
  'CronJob/trigger': { applied: 'CronJob triggered' },
  'CronJob/suspend': { applied: 'CronJob suspended', noop: 'CronJob already suspended' },
  'CronJob/resume': { applied: 'CronJob resumed', noop: 'CronJob already active' },
  'Workload/stop': { applied: 'Workload stopping', noop: 'Workload already inactive' },
  'Workload/resume': { applied: 'Workload reactivated', noop: 'Workload already active' },
  'Pod/evict': {
    applied: 'Eviction accepted',
    accepted: {
      title: 'Eviction accepted',
      detail: 'Kubernetes accepted the eviction request. Termination and controller follow-up happen separately.',
    },
  },
  'Node/cordon': { applied: 'Node cordoned', noop: 'Node already cordoned' },
  'Node/uncordon': { applied: 'Node uncordoned', noop: 'Node already schedulable' },
  'Node/drain': {
    applied: 'Node drained',
    noop: 'Node already drained',
    accepted: { title: 'Evictions accepted', detail: "Deletion not yet confirmed. Check the node's pods." },
  },
}

export function actionSuccessCopy(actionId: ResourceActionID) {
  const parsed = parseResourceActionId(actionId)
  return (
    (parsed ? ACTION_SUCCESS_COPY[`${parsed.kind}/${parsed.verb}`] ?? ACTION_SUCCESS_COPY[parsed.verb] : undefined) ??
    { applied: 'Action completed', noop: 'No change required' }
  )
}

function reportActionSuccess(actionId: ResourceActionID, response: ResourceActionExecuteResponse, successMessage?: string) {
  const copy = actionSuccessCopy(actionId)
  if (response.outcome === 'noop') showApiNotice(copy.noop ?? 'No change required', undefined, 'info')
  else if (response.outcome === 'accepted') showApiSuccess(copy.accepted?.title ?? 'Action accepted', copy.accepted?.detail)
  else showApiSuccess(successMessage ?? copy.applied)
}

export function useResourceActionAdapter(): ResourceActionClientAdapter {
  const queryClient = useQueryClient()
  const { data: capabilities } = useCapabilities()
  const { support, blockedReason } = useRadarFeature('resourceActions')
  const apiBase = getApiBase()
  const context = queryClient.getQueryData<{ context?: string }>(['connection-status'])?.context
  const outcomes = getReviewedActionOutcomeStore(queryClient)
  const outcomeVersion = useSyncExternalStore(outcomes.subscribe, outcomes.getVersion, () => 0)

  const supportsAction = useCallback((actionId: ResourceActionID) => supportsReviewedAction(capabilities, actionId), [capabilities])
  const getOutcomeError = useCallback(
    (lockKey: string) => outcomes.get(lockKey).error,
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [outcomes, outcomeVersion],
  )
  const getConnectionId = useCallback(() => connectionHeaderValue(apiBase), [apiBase])

  const preview = useCallback<ResourceActionClientAdapter['preview']>(
    (params) => {
      if (support !== 'supported') {
        return Promise.reject(
          new ResourceActionError({
            message: blockedReason || 'Resource action preview is not supported on this Radar.',
            status: 409,
            code: 'action_not_applicable',
            retry: 'none',
            dispatch: 'not_dispatched',
          }),
        )
      }
      const connectionId = 'connectionId' in params ? params.connectionId : connectionHeaderValue(apiBase)
      return previewResourceAction(params.actionId, { target: params.target, parameters: params.parameters }, { apiBase, connectionId })
    },
    [apiBase, blockedReason, support],
  )

  const execute = useCallback<ResourceActionClientAdapter['execute']>(
    async (params) => {
      const { actionId, kind, target, uid, parameters, preview: approvedPreview, lockKey, suppressToast, successMessage } = params
      const connectionId = 'connectionId' in params ? params.connectionId : connectionHeaderValue(apiBase)
      const previous = outcomes.get(lockKey)
      if (previous.error) throw previous.error
      if (previous.pending) {
        throw new ResourceActionError({
          message: 'A write to this target is still in progress. Wait for its result.',
          status: 409,
          code: 'execution_conflict',
          retry: 'none',
          dispatch: 'not_dispatched',
        })
      }

      outcomes.set(lockKey, { pending: true, error: null })
      let retainedError: Error | null = null
      try {
        const result = await executeReviewedActionWithRecovery({
          actionId,
          target,
          uid,
          parameters,
          preview: approvedPreview,
          options: { apiBase, connectionId },
        })
        if (result.status === 'completed' && result.response) {
          invalidateQueriesForAction(queryClient, actionId, kind, target)
          if (!suppressToast) reportActionSuccess(actionId, result.response, successMessage)
        }
        return result
      } catch (err) {
        const error = err instanceof Error ? err : new Error(String(err))
        markShownInline(error)
        if (isResourceActionDispatchUncertain(error)) {
          const message = error.message.includes(DEFAULT_OUTCOME_RECOVERY_INSTRUCTION)
            ? error.message
            : [error.message, DEFAULT_OUTCOME_RECOVERY_INSTRUCTION].filter(Boolean).join(' ')
          retainedError =
            error instanceof ResourceActionError
              ? new ResourceActionError({
                  message,
                  status: error.status,
                  code: error.code,
                  retry: error.retry,
                  dispatch: error.dispatch,
                  executionId: error.executionId,
                  envelope: error.envelope,
                  data: error.data,
                  unknownRoute: error.unknownRoute,
                })
              : Object.assign(new Error(message), {
                  code: 'dispatch_unknown',
                  retry: 'none',
                  dispatch: 'unknown',
                })
          markShownInline(retainedError)
          throw retainedError
        }
        const info = readResourceActionError(error)
        if (info?.code === 'target_replaced' || info?.code === 'target_not_found' || info?.status === 404) {
          invalidateQueriesForAction(queryClient, actionId, kind, target)
        }
        throw error
      } finally {
        outcomes.set(lockKey, { pending: false, error: retainedError })
      }
    },
    [apiBase, outcomes, queryClient],
  )

  const invalidateBulk = useCallback(() => {
    queryClient.invalidateQueries({ queryKey: ['resources'] })
    queryClient.invalidateQueries({ queryKey: ['topology'] })
  }, [queryClient])

  const reportBulkResult = useCallback<NonNullable<ResourceActionClientAdapter['reportBulkResult']>>(
    ({ action, requested, succeeded, noopCount, failedMessages, unknownCount }) => {
      const verbPast = action === 'restart' ? 'Restarted' : 'Scaled'
      if (failedMessages.length > 0 || unknownCount > 0) {
        const suffix = unknownCount > 0 ? ` (${unknownCount} uncertain — check cluster state before retrying)` : ''
        showApiError(`${verbPast} ${succeeded} of ${requested} workloads${suffix}`, failedMessages.join('\n'))
        return
      }
      if (action === 'scale' && noopCount === requested && requested > 0) {
        showApiNotice('Workloads already at requested replicas', undefined, 'info')
        return
      }
      showApiSuccess(action === 'restart' ? 'Workloads restarting' : 'Workloads scaled')
    },
    [],
  )

  return useMemo(
    () => ({ context, getConnectionId, support, blockedReason, supportsAction, getOutcomeError, preview, execute, invalidateBulk, reportBulkResult }),
    [blockedReason, context, execute, getConnectionId, getOutcomeError, invalidateBulk, preview, reportBulkResult, support, supportsAction],
  )
}
