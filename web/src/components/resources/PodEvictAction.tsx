import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { LogOut } from 'lucide-react'
import {
  ActionConfirmDialog,
  AlertBanner,
  type ActionConfirmResult,
  type PodEvictPreview,
} from '@skyhook-io/k8s-ui'
import { actionDialogResult } from '../../api/actions'
import { ApiError } from '../../api/client'
import { getApiBase } from '../../api/config'
import { connectionHeaderValue } from '../../api/connectionBinding'
import { executePodEvict, previewPodEvict, supportsPodEvictAction } from '../../api/podEvict'
import { useReviewedActionMutation } from '../../api/reviewedActionMutation'
import { useCapabilitiesContext } from '../../contexts/CapabilitiesContext'
import { showApiSuccess } from '../ui/Toast'
import { usePodDebugContext } from './PodDebugPermission'

export interface PodEvictTarget {
  apiVersion?: string
  kind?: string
  metadata?: {
    uid?: string
    name?: string
    namespace?: string
    deletionTimestamp?: string
    annotations?: Record<string, string>
    ownerReferences?: Array<{
      kind?: string
      name?: string
      controller?: boolean
    }>
  }
  spec?: {
    nodeName?: string
    volumes?: Array<{ emptyDir?: unknown }>
  }
  status?: {
    phase?: string
  }
}

/**
 * Checks whether a Pod is in a supported v1 eviction state.
 * Mirrors k8score.AssessPodEviction: refuses terminal, terminating, mirror,
 * unmanaged, and emptyDir Pods; live preview still re-checks authoritatively.
 */
export function isPodEvictEligible(pod: PodEvictTarget | undefined): boolean {
  if (!pod || pod.apiVersion !== 'v1' || pod.kind !== 'Pod') return false
  const meta = pod.metadata
  if (!meta?.uid || !meta.namespace || !meta.name) return false
  if (meta.deletionTimestamp) return false
  const phase = pod.status?.phase
  if (phase === 'Succeeded' || phase === 'Failed') return false
  if (meta.annotations?.['kubernetes.io/config.mirror']) return false
  const hasController = meta.ownerReferences?.some(ref => ref.controller === true)
  if (!hasController) return false
  if (pod.spec?.volumes?.some(v => v.emptyDir !== undefined)) return false
  return true
}

type EvictErrorKind =
  | 'pdb_blocked'
  | 'throttled'
  | 'stale'
  | 'replaced'
  | 'gone'
  | 'not_applicable'
  | 'forbidden'
  | 'unknown'
  | 'other'

function classifyEvictError(err: unknown): { kind: EvictErrorKind; dialog: ActionConfirmResult } {
  const error = err instanceof Error ? err : new Error(String(err))
  if (error instanceof ApiError) {
    const code = typeof error.data?.error_code === 'string' ? error.data.error_code : undefined
    if (code === 'pod_eviction_pdb_blocked') {
      return {
        kind: 'pdb_blocked',
        dialog: {
          state: 'error',
          title: 'Eviction temporarily refused by PodDisruptionBudget',
          message: error.message || 'Kubernetes refused eviction because a PodDisruptionBudget currently allows no disruption. The Pod was not evicted.',
        },
      }
    }
    if (code === 'pod_eviction_throttled') {
      return {
        kind: 'throttled',
        dialog: {
          state: 'error',
          title: 'Eviction temporarily throttled',
          message: error.message || 'Kubernetes temporarily throttled the eviction request. The Pod was not evicted; try again shortly.',
        },
      }
    }
    if (code === 'workload_changed' || code === 'context_changed') {
      return {
        kind: 'stale',
        dialog: {
          state: 'error',
          title: code === 'context_changed' ? 'Cluster connection changed' : 'Pod changed during review',
          message: error.message || 'The Pod changed or was replaced since preview. Refresh the preview to inspect the current Pod.',
        },
      }
    }
    if (code === 'workload_not_found' || error.status === 404) {
      return {
        kind: 'gone',
        dialog: {
          state: 'error',
          title: 'Pod is already gone',
          message: error.message || 'This Pod no longer exists; nothing was evicted.',
        },
      }
    }
    if (code === 'workload_terminating' || code === 'pod_evict_not_applicable') {
      return {
        kind: 'not_applicable',
        dialog: {
          state: 'error',
          title: 'Pod cannot be evicted',
          message: error.message,
        },
      }
    }
    if (error.status === 403) {
      return {
        kind: 'forbidden',
        dialog: {
          state: 'error',
          title: 'Permission denied',
          message: error.message || 'Kubernetes denied permission to evict this Pod (create pods/eviction).',
        },
      }
    }
  }
  const dialog = actionDialogResult(error, {
    unknown: 'Eviction outcome is unknown',
    error: 'Eviction could not be completed',
  })!
  return {
    kind: dialog.state === 'unknown' ? 'unknown' : 'other',
    dialog,
  }
}

interface EvictDraft {
  base: string
  connection?: string
  context?: string
  namespace: string
  name: string
  uid: string
}

export function PodEvictAction({
  pod,
  canEvict,
}: {
  pod: PodEvictTarget
  canEvict: boolean
}) {
  const { reviewedActions } = useCapabilitiesContext()
  const context = usePodDebugContext()
  const queryClient = useQueryClient()

  const supported = supportsPodEvictAction(reviewedActions)
  const eligible = isPodEvictEligible(pod)
  const namespace = pod.metadata?.namespace ?? ''
  const name = pod.metadata?.name ?? ''
  const podUID = pod.metadata?.uid ?? ''

  const [draft, setDraft] = useState<EvictDraft>()
  // Ephemeral in-memory live preview only; never persisted or logged.
  const [preview, setPreview] = useState<PodEvictPreview>()
  const [previewLoading, setPreviewLoading] = useState(false)
  const [errorState, setErrorState] = useState<{ kind: EvictErrorKind; dialog: ActionConfirmResult }>()
  const [accepted, setAccepted] = useState(false)

  const submitting = useRef(false)
  const previewSeq = useRef(0)
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])

  const connection = connectionHeaderValue()
  const mutation = useReviewedActionMutation(
    JSON.stringify([getApiBase(), 'pod-evict', namespace, name, podUID]),
    connection ?? '',
    {
      mutationFn: ({ request }: {
        request: { reviewedContext: string; base: string; namespace: string; name: string; uid: string; previewToken: string }
      }) => {
        if (getApiBase() !== request.base || (connectionHeaderValue() ?? '') !== request.reviewedContext) {
          throw new ApiError(
            'The cluster connection changed. Reopen the Pod to review eviction again.',
            409,
            { error_code: 'context_changed' },
          )
        }
        return executePodEvict(request.namespace, request.name, request.reviewedContext || undefined, {
          uid: request.uid,
          previewToken: request.previewToken,
        })
      },
    },
    'Inspect the live Pod before taking another action.',
  )

  const invalidatePodQueries = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: ['resources', 'pods'] })
    void queryClient.invalidateQueries({ queryKey: ['resource', 'pods', namespace, name] })
    void queryClient.invalidateQueries({ queryKey: ['topology'] })
  }, [name, namespace, queryClient])

  const loadPreview = useCallback(async (activeDraft: EvictDraft) => {
    const seq = ++previewSeq.current
    setPreview(undefined)
    setPreviewLoading(true)
    setErrorState(undefined)
    setAccepted(false)
    try {
      const livePreview = await previewPodEvict(activeDraft.namespace, activeDraft.name, activeDraft.connection)
      if (!mounted.current || previewSeq.current !== seq) return
      if (getApiBase() !== activeDraft.base || connectionHeaderValue() !== activeDraft.connection) return
      if (livePreview.target.uid !== activeDraft.uid) {
        setErrorState({
          kind: 'replaced',
          dialog: {
            state: 'error',
            title: 'Pod was replaced',
            message: `Pod ${activeDraft.namespace}/${activeDraft.name} now has a different identity (UID) than the Pod open in this drawer. Close this dialog and reopen the replacement Pod before evicting.`,
          },
        })
        invalidatePodQueries()
        return
      }
      setPreview(livePreview)
    } catch (err) {
      if (!mounted.current || previewSeq.current !== seq) return
      const classified = classifyEvictError(err)
      setErrorState(classified)
      if (classified.kind === 'gone') {
        invalidatePodQueries()
      }
    } finally {
      if (mounted.current && previewSeq.current === seq) {
        setPreviewLoading(false)
      }
    }
  }, [invalidatePodQueries])

  // Clear ephemeral preview state whenever the dialog closes.
  useEffect(() => {
    if (!draft) {
      previewSeq.current++
      setPreview(undefined)
      setPreviewLoading(false)
      setAccepted(false)
    }
  }, [draft])

  function openDialog() {
    const nextDraft: EvictDraft = {
      base: getApiBase(),
      connection: connectionHeaderValue(),
      context,
      namespace,
      name,
      uid: podUID,
    }
    setDraft(nextDraft)
    void loadPreview(nextDraft)
  }

  function closeDialog() {
    if (submitting.current) return
    setDraft(undefined)
    if (errorState?.kind !== 'unknown') {
      setErrorState(undefined)
    }
  }

  function refreshPreview() {
    if (!draft || submitting.current) return
    const nextDraft: EvictDraft = {
      base: getApiBase(),
      connection: connectionHeaderValue(),
      context,
      namespace: draft.namespace,
      name: draft.name,
      uid: draft.uid,
    }
    setDraft(nextDraft)
    void loadPreview(nextDraft)
  }

  async function confirmEvict() {
    if (!draft || !preview || submitting.current || accepted) return
    if (
      preview.target.namespace !== draft.namespace ||
      preview.target.name !== draft.name ||
      preview.target.uid !== draft.uid ||
      namespace !== draft.namespace ||
      name !== draft.name ||
      podUID !== draft.uid
    ) {
      setPreview(undefined)
      setErrorState({
        kind: 'replaced',
        dialog: {
          state: 'error',
          title: 'Pod was replaced',
          message: `Pod ${draft.namespace}/${draft.name} no longer matches the identity open in this drawer. Close this dialog and reopen the Pod before evicting.`,
        },
      })
      invalidatePodQueries()
      return
    }
    const sameConnection = () => getApiBase() === draft.base && connectionHeaderValue() === draft.connection
    submitting.current = true
    setErrorState(undefined)
    try {
      await mutation.mutateAsync({
        request: {
          base: draft.base,
          reviewedContext: draft.connection ?? '',
          namespace: draft.namespace,
          name: draft.name,
          uid: preview.target.uid,
          previewToken: preview.previewToken,
        },
      })
      invalidatePodQueries()
      showApiSuccess(
        'Eviction accepted',
        `Kubernetes accepted eviction for ${draft.namespace}/${draft.name}. Termination and any controller follow-up are tracked separately in the resource view.`,
      )
      if (mounted.current && sameConnection()) {
        setAccepted(true)
        setPreview(undefined)
      }
    } catch (err) {
      if (mounted.current && sameConnection()) {
        const classified = classifyEvictError(err)
        setErrorState(classified)
        if (classified.kind === 'gone') {
          invalidatePodQueries()
        }
      }
    } finally {
      submitting.current = false
      if (mounted.current && !sameConnection()) {
        setDraft(undefined)
      }
    }
  }

  if (!draft && (!supported || !canEvict || !eligible)) return null

  const changedConnection = !!draft && (draft.base !== getApiBase() || draft.connection !== connection)
  const replacedInDrawer = !!draft && (draft.uid !== podUID || draft.namespace !== namespace || draft.name !== name)
  const retainedOutcome = mutation.outcomeError
    ? actionDialogResult(mutation.outcomeError, { unknown: 'Eviction outcome is unknown' })
    : undefined
  const replacedOutcome: ActionConfirmResult | undefined =
    !accepted && replacedInDrawer && !errorState
      ? {
          state: 'error',
          title: 'Pod was replaced',
          message: `Pod ${draft.namespace}/${draft.name} now has a different identity than when this dialog opened. Close this dialog and reopen the replacement Pod before evicting.`,
        }
      : undefined
  const outcome = accepted ? undefined : (errorState?.dialog ?? replacedOutcome ?? retainedOutcome)
  const isUnknown = outcome?.state === 'unknown'
  const isReplaced = !accepted && (errorState?.kind === 'replaced' || replacedInDrawer)
  const isStale = !accepted && !isReplaced && (errorState?.kind === 'stale' || changedConnection)
  const isBlocked =
    !accepted &&
    (isReplaced || errorState?.kind === 'gone' || errorState?.kind === 'not_applicable' || errorState?.kind === 'forbidden')

  const controller = preview?.change.controller
  const isDaemonSet = controller?.kind === 'DaemonSet'
  const isJob = controller?.kind === 'Job'
  const disruption = preview?.change.disruption
  const pdbList = disruption?.podDisruptionBudgets ?? []
  const pdbSummary = pdbList.join(', ') + (disruption?.truncated ? ' (and more)' : '')

  const warnings: string[] = []
  const notes: string[] = []
  if (preview && !accepted) {
    if (isJob) {
      warnings.push(
        'This Pod is managed by a Job. Eviction can cause the Job to fail instead of replacing the Pod.',
      )
    }
    if (disruption?.mayBlock) {
      warnings.push(
        `Matching PodDisruptionBudget${pdbList.length === 1 ? '' : 's'} (${pdbSummary}) currently allow no disruptions, so Kubernetes may refuse this eviction.`,
      )
    } else if (disruption && pdbList.length > 0) {
      notes.push(
        `Kubernetes will enforce matching PodDisruptionBudget${pdbList.length === 1 ? '' : 's'}: ${pdbSummary}.`,
      )
    } else if (!disruption) {
      notes.push(
        'PodDisruptionBudget status could not be checked ahead of time. Kubernetes still enforces any applicable disruption budgets on eviction.',
      )
    }
    if (preview.change.nodeName) {
      notes.push(
        isDaemonSet
          ? `Currently scheduled on node ${preview.change.nodeName}; the DaemonSet controller manages replacement on the same node.`
          : `Currently scheduled on node ${preview.change.nodeName}.`,
      )
    }
  }

  const effectText = accepted ? (
    'Kubernetes accepted the eviction request for this Pod. API acceptance is separate from Pod termination, replacement, or completion; watch the resource view for what the controller does next.'
  ) : changedConnection ? (
    'The cluster connection changed since this dialog opened. Reopen the Pod to review eviction again.'
  ) : previewLoading ? (
    `Loading live eviction preview for Pod ${namespace}/${name}…`
  ) : preview && controller ? (
    <>
      Ask Kubernetes to evict Pod <span className="font-mono">{namespace}/{name}</span> managed by{' '}
      <span className="font-medium text-theme-text-primary">{controller.kind}</span>{' '}
      <span className="font-mono">{controller.name}</span>. Eviction can interrupt the workload, and its controller determines what happens next.
    </>
  ) : (
    `Review eviction for Pod ${namespace}/${name}. Eviction can interrupt the workload, and its controller determines what happens next.`
  )

  const showConfirmButton = !accepted && !changedConnection && !isBlocked

  return (
    <>
      {supported && canEvict && eligible && (
        <button
          type="button"
          onClick={openDialog}
          className="btn-secondary flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium"
        >
          <LogOut className="h-3.5 w-3.5" />
          Evict Pod
        </button>
      )}
      <ActionConfirmDialog
        open={!!draft}
        onClose={closeDialog}
        onConfirm={showConfirmButton ? confirmEvict : undefined}
        title="Evict Pod"
        subject={{ kind: 'Pod', namespace, name }}
        context={draft?.context}
        effect={effectText}
        warnings={warnings}
        notes={notes}
        writes={
          preview && !accepted
            ? [{ summary: `Create policy/v1 pods/eviction on ${namespace}/${name} (bound to reviewed Pod UID)` }]
            : []
        }
        confirmLabel="Evict Pod"
        disruptive={true}
        isLoading={mutation.isPending}
        incompleteReason={
          accepted
            ? undefined
            : previewLoading
              ? 'Loading live eviction preview…'
              : isStale
                ? 'Refresh the preview before evicting.'
                : !preview
                  ? 'A live eviction preview is required before confirming.'
                  : undefined
        }
        disabledReason={
          isBlocked && outcome?.title ? outcome.title : undefined
        }
        result={outcome}
        guard={
          isUnknown ? (
            <div className="space-y-2">
              <p>Inspect the live Pod before taking another action. Repeating an eviction blindly can disrupt a Pod whose controller is already handling termination.</p>
              <button
                type="button"
                className="btn-secondary rounded-lg px-3 py-1.5 text-sm"
                onClick={() => {
                  mutation.acknowledgeOutcome()
                  setErrorState(undefined)
                  if (replacedInDrawer) {
                    setDraft(undefined)
                  } else {
                    refreshPreview()
                  }
                }}
              >
                I checked the live Pod
              </button>
            </div>
          ) : undefined
        }
      >
        {accepted && (
          <AlertBanner
            variant="success"
            title="Eviction accepted"
            message={`Kubernetes accepted eviction for ${namespace}/${name}. Check the resource view for Pod termination and what the controller does next.`}
          />
        )}
        {!accepted && !isUnknown && !isReplaced && isStale && !changedConnection && (
          <div className="flex items-center justify-between gap-3 rounded-lg border border-theme-border bg-theme-elevated px-3 py-2 text-xs text-theme-text-secondary">
            <span>Inspect the live Pod with its current identity before retrying.</span>
            <button
              type="button"
              className="btn-secondary shrink-0 rounded-lg px-2.5 py-1 text-xs font-medium"
              onClick={refreshPreview}
              disabled={previewLoading || mutation.isPending}
            >
              Refresh preview
            </button>
          </div>
        )}
      </ActionConfirmDialog>
    </>
  )
}
