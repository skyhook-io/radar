import { useLayoutEffect, useRef, useState } from 'react'
import { Bug } from 'lucide-react'
import { accessReasonCopy, ActionConfirmDialog, getDefaultContainerName, getExecContainerNames, isRadarAccessReason, RadarUpgradeNote, useOpenTerminal, type AccessReason, type ActionConfirmResult, type ImpersonationCapability } from '@skyhook-io/k8s-ui'
import { PodDebugPermission, PodDebugPermissionScope, usePodDebugContext } from './PodDebugPermission'
import { Tooltip } from '../ui/Tooltip'
import { actionDialogResult } from '../../api/actions'
import { ApiError, useRadarFeature } from '../../api/client'
import { connectionHeaderValue } from '../../api/connectionBinding'
import { getApiBase } from '../../api/config'
import { useReviewedActionMutation } from '../../api/reviewedActionMutation'
import { useCapabilitiesContext } from '../../contexts/CapabilitiesContext'
import { useNavCustomization } from '../../context/NavCustomization'
import { createPodDebugContainer, usePodDebugAccess, type DebugProfile } from '../../api/podDebug'

export interface PodDebugTarget {
  apiVersion: string
  kind: string
  metadata: { uid: string; name: string; namespace: string; deletionTimestamp?: string }
  spec: {
    containers: { name: string }[]
    ephemeralContainers?: { name: string; image: string; targetContainerName?: string }[]
    initContainers?: { name: string; restartPolicy?: string }[]
    os?: { name?: string }
    hostPID?: boolean
    nodeSelector?: Record<string, string>
  }
  status: {
    phase?: string
    ephemeralContainerStatuses?: { name: string; state?: {
      running?: { startedAt?: string }
      waiting?: { reason?: string; message?: string }
      terminated?: { exitCode: number; reason?: string; message?: string }
    } }[]
    containerStatuses?: ContainerStatus[]
    initContainerStatuses?: ContainerStatus[]
  }
}

interface ContainerStatus {
  name: string
  state?: Partial<Record<'running' | 'waiting' | 'terminated', object>>
}

const DEBUG_PROFILES: { value: DebugProfile | ''; label: string; hint: string }[] = [
  { value: '', label: 'Automatic', hint: 'Standard permissions, or restricted ones where the namespace requires them. Choose General to trace processes or read files of a container that doesn’t run as root.' },
  { value: 'general', label: 'General', hint: 'Runs as root and can trace processes and read the target container’s files. The image must include the tools, such as strace.' },
  { value: 'restricted', label: 'Restricted', hint: 'Runs with no extra permissions as a non-root user, the target’s own if the Pod sets one. Choose it when a policy refuses the others or the Pod must not run as root.' },
]

export function runningPodDebugTargets(pod: PodDebugTarget): string[] | undefined {
  const os = pod.spec?.os?.name || pod.spec?.nodeSelector?.['kubernetes.io/os'] || pod.spec?.nodeSelector?.['beta.kubernetes.io/os']
  if (!pod.metadata.uid || pod.apiVersion !== 'v1' || pod.kind !== 'Pod' || pod.status.phase !== 'Running' || pod.metadata.deletionTimestamp || os?.toLowerCase() === 'windows') return undefined
  return getExecContainerNames(pod, { runningOnly: true })
}

export function debugAccessMessage(readOnly: boolean, error: unknown, state: string | undefined, pod: PodDebugTarget | undefined) {
  if (readOnly) return 'This view can’t add a debug container.'
  if (state === 'unavailable' && !error) return 'Debugging is unavailable. Check Pod exec access and whether exec is enabled on this Radar.'
  const reason = error ? 'Radar couldn’t check' : state === 'check_failed' ? 'Kubernetes couldn’t complete the check for' : 'Kubernetes couldn’t confirm'
  return <>{reason} permission to <PodDebugPermissionScope pod={pod?.metadata} />.</>
}

// Copy for a debug refusal that comes from Radar, not the user's role.
function radarDenialCopy(reason: AccessReason | undefined, impersonation?: ImpersonationCapability): string | undefined {
  return isRadarAccessReason(reason) ? accessReasonCopy(reason, impersonation) : undefined
}

export function usePodDetailAccess(pod: PodDebugTarget | undefined, namespace: {
  canExec: boolean; canOpenEphemeralTerminal: boolean; podDebugImage?: string
}) {
  const { embedded } = useNavCustomization()
  const { deployment, impersonation, nodeDebug } = useCapabilitiesContext()
  const eligible = pod?.apiVersion === 'v1' && pod.kind === 'Pod' && pod.status.phase === 'Running' && !pod.metadata.deletionTimestamp
  const execOnly = !!embedded || deployment?.mode === 'cloud' || !pod || !runningPodDebugTargets(pod)?.length
  // The server distinguishes node shells from ordinary Pods sharing the prefix.
  const checkNodeShell = deployment?.mode === 'cloud' && nodeDebug === false &&
    pod?.metadata.namespace === 'default' && pod.metadata.name.startsWith('radar-node-debug-')
  const { query, unverifiedImage, unverifiedReview, recheckAccess } = usePodDebugAccess(pod?.metadata.namespace ?? '', pod?.metadata.name ?? '', pod?.metadata.uid ?? '',
    !!eligible && (checkNodeShell || !namespace.canExec || (!execOnly && !namespace.podDebugImage)), execOnly, eligible && !execOnly ? namespace.podDebugImage : undefined)
  const named = eligible && !query.error ? query.data : undefined
  const debugImage = execOnly || query.error || named?.state === 'denied' || named?.state === 'unavailable' || named?.state === 'check_failed' ? undefined :
    named?.state === 'allowed' ? named.image : namespace.podDebugImage || unverifiedImage
  const readOnly = !!embedded || deployment?.mode === 'cloud'
  return {
    canExec: (!checkNodeShell && namespace.canExec) || named?.exec === true,
    canOpenEphemeralTerminal: (!checkNodeShell && namespace.canOpenEphemeralTerminal) || named?.exec === true,
    debugImage,
    reviewStatus: { message: debugAccessMessage(readOnly, query.error, named?.state, pod), refusal: readOnly ? undefined : query.data?.refusedAttempt?.message,
      recheck: readOnly ? undefined : recheckAccess, checking: query.isFetching },
    debugDenial: !execOnly && named?.state === 'denied' ? { refusal: named.refusedAttempt?.message, reason: radarDenialCopy(named.reasonCode, impersonation) } : undefined,
    unverifiedReview: namespace.podDebugImage ? undefined : unverifiedReview,
  }
}

function profileOption(profile: DebugProfile | '') {
  return DEBUG_PROFILES.find(({ value }) => value === profile)!
}

function refusalCode(error: unknown) {
  return error instanceof ApiError ? error.data?.error_code : undefined
}

export function PodDebugAction({ pod, defaultImage, failedContainer, unverifiedReview, debugDenial, reviewStatus, hideLauncher }: {
  pod: PodDebugTarget; defaultImage?: string; hideLauncher?: boolean; failedContainer?: string; debugDenial?: { refusal?: string; reason?: string }; unverifiedReview?: ReturnType<typeof usePodDebugAccess>['unverifiedReview']; reviewStatus?: ReturnType<typeof usePodDetailAccess>['reviewStatus']
}) {
  const openTerminal = useOpenTerminal()
  const eligibleTargets = runningPodDebugTargets(pod)
  const targets = eligibleTargets ?? []
  const context = usePodDebugContext()
  const profiles = useRadarFeature('podDebugProfiles')
  const stoppable = useRadarFeature('podDebugStop').support === 'supported'
  const [draft, setDraft] = useState<{ target: string; image: string; profile: DebugProfile | ''; base: string; connection?: string; context?: string }>()
  const [result, setResult] = useState<ActionConfirmResult>()
  const submitting = useRef(false)
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])

  // Support can be lost while the dialog is open.
  const profilesSupported = profiles.support === 'supported'
  const profileBlocked = !!draft?.profile && !profilesSupported
  const profileHint = profilesSupported ? profileOption(draft?.profile ?? '').hint : profiles.blockedReason
  const { namespace, name, uid } = pod.metadata
  const connection = connectionHeaderValue()
  const mutation = useReviewedActionMutation(
    JSON.stringify([getApiBase(), 'pod-debug', uid]), connection ?? '', {
      mutationFn: ({ request }: { request: { reviewedContext: string; base: string; targetContainer: string; image?: string; profile?: DebugProfile } }) => {
        if (getApiBase() !== request.base || (connectionHeaderValue() ?? '') !== request.reviewedContext) {
          throw new ApiError('The cluster connection changed. Reopen the Pod to debug it.', 409)
        }
        return createPodDebugContainer(namespace, name, request.reviewedContext || undefined, {
          uid, targetContainer: request.targetContainer, image: request.image, profile: request.profile,
        })
      },
    }, '',
  )
  const changedConnection = !!draft && (draft.base !== getApiBase() || draft.connection !== connection)
  const blockedMessage = changedConnection ? 'The cluster connection changed. Reopen the Pod to debug it.' :
    !eligibleTargets?.length ? 'This Pod no longer has a running container eligible for debugging.' :
    !debugDenial && !defaultImage ? reviewStatus?.message : undefined
  const canReview = !blockedMessage && !debugDenial
  const previousRefusal = !changedConnection && (debugDenial?.refusal || (blockedMessage && reviewStatus?.refusal))
  const busy = mutation.isPending
  const refused = unverifiedReview?.refused
  // These refuse the chosen profile, not the user's access.
  const refusedProfile = ['admission_denied', 'sign_in_required'].includes(String(refusalCode(mutation.error)))
  const refusedNow = result?.state === 'error' && mutation.error instanceof ApiError && mutation.error.status === 403 && !refusedProfile && !!unverifiedReview
  const recheckRequired = !!refused && !refused.rechecked
  const outcome = result ?? actionDialogResult(mutation.outcomeError, {
    unknown: 'Radar could not confirm whether the debug container was added',
  })
  function show() {
    if (!defaultImage && !debugDenial) return
    const preferred = failedContainer || getDefaultContainerName(pod)
    const connection = connectionHeaderValue()
    setDraft({ target: preferred && targets.includes(preferred) ? preferred : targets[0], image: defaultImage ?? '', profile: '', base: getApiBase(), connection, context })
  }

  async function start() {
    if (!draft || !defaultImage || debugDenial || blockedMessage || submitting.current || refusedNow || recheckRequired || profileBlocked || !targets.includes(draft.target)) return
    const sameConnection = () => getApiBase() === draft.base && connectionHeaderValue() === draft.connection
    submitting.current = true
    setResult(undefined)
    try {
      const { containerName, image } = await mutation.mutateAsync({ request: {
        base: draft.base, reviewedContext: draft.connection ?? '', targetContainer: draft.target, image: draft.image.trim() === defaultImage ? undefined : draft.image.trim() || undefined,
        profile: draft.profile || undefined,
      } })
      unverifiedReview?.clearRefusal()
      if (!sameConnection()) return
      openTerminal({
        namespace, podName: name, containerName, containers: [containerName],
        debugSession: { connectionId: draft.connection, apiBase: draft.base, podUID: uid, image },
      })
      if (mounted.current) setDraft(undefined)
    } catch (error) {
      // Policies run after the permission check, so access was allowed.
      const policy = refusalCode(error) === 'admission_denied'
      if (policy) unverifiedReview?.clearRefusal()
      if (mounted.current && sameConnection()) setResult(actionDialogResult(error instanceof Error ? error : new Error(String(error)), {
        unknown: 'Radar could not confirm whether the debug container was added',
        error: policy ? `The cluster’s policy refused a debug container with the ${profileOption(draft.profile).label} profile. Nothing was added to the Pod.` : undefined,
      }))
    } finally {
      submitting.current = false
      if (mounted.current && !sameConnection()) setDraft(undefined)
    }
  }

  if (!draft && (!targets.length || (!defaultImage && !debugDenial))) return null
  return <>
    {!hideLauncher && targets.length > 0 && (debugDenial ? <Tooltip content={debugDenial.reason ?? 'View the permission needed to debug this Pod'}>
      <button type="button" className="btn-secondary flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium" onClick={show}><Bug className="h-3.5 w-3.5" />Debug</button>
    </Tooltip> : defaultImage && <button type="button" className={`${failedContainer ? 'btn-brand' : 'btn-secondary'} flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium`} onClick={show}>
      <Bug className="h-3.5 w-3.5" />{unverifiedReview ? recheckRequired ? 'Review debug refusal' : refused ? 'Review another debug attempt' : 'Review debug container' : failedContainer ? 'Start a debug container' : 'Debug'}
    </button>)}
    <ActionConfirmDialog open={!!draft} title="Debug Pod" context={draft?.context} writes={canReview ? [{ summary: `Update pods/ephemeralcontainers on ${namespace}/${name}` }] : []} subject={{ kind: 'Pod', namespace, name }}
      effect={blockedMessage || (debugDenial ? debugDenial.reason ?? <PodDebugPermission namespace={namespace} name={name} /> : `Start an ephemeral container and open a terminal in it. Its entry stays on the Pod until the Pod is deleted. It keeps running after you close the terminal${stoppable ? ', until you stop it' : ''}${draft?.profile === 'general' ? ', and anyone who can exec into this Pod can use it' : ''}.`)}
      warnings={canReview && draft?.profile === 'general' && pod.spec.hostPID ? ['This Pod shares the node’s processes, so General can reach every process on the node and, through them, the node’s files.'] : []}
      onClose={() => {
        if (submitting.current) return
        setDraft(undefined)
        if (refusedNow && mutation.error) unverifiedReview?.rememberRefusal(mutation.error.message)
        if (result?.state === 'error') setResult(undefined)
      }}
      onConfirm={canReview ? start : undefined} confirmLabel="Start debug container" isLoading={busy} result={outcome}
      guard={outcome?.state === 'unknown' && <div className="space-y-2">
        <p>Inspect the Pod YAML for an added ephemeral container before you retry.</p>
        <button type="button" className="btn-secondary px-3 py-1.5 text-sm"
        onClick={() => {
          mutation.acknowledgeOutcome()
          setResult(undefined)
        }}>I checked the Pod YAML</button></div>}
      incompleteReason={!canReview ? undefined : refusedNow ? 'Close to recheck access after the refusal.' : recheckRequired ? 'Recheck access before reviewing another attempt.' : draft && !targets.includes(draft.target) ? 'Select a running container.' : profileBlocked ? 'Choose Automatic. This Radar doesn’t offer the chosen profile.' : undefined}>
      {previousRefusal &&
        <div className="text-warning-text"><p>The last debug request was refused.</p><p className="break-words">{previousRefusal}</p></div>}
      {!canReview && !changedConnection && reviewStatus?.recheck &&
        <button type="button" className="btn-secondary px-2 py-1" disabled={reviewStatus.checking} onClick={() => void reviewStatus.recheck?.()}>{reviewStatus.checking ? 'Checking…' : 'Recheck access'}</button>}
      {draft && canReview && <div className="grid gap-3">
        {refused && <div className="space-y-1 text-sm text-warning-text"><p>The last debug request was refused.</p><p className="break-words">{refused.message}</p>
          {recheckRequired && <button type="button" className="btn-secondary px-2 py-1" onClick={() => void unverifiedReview?.recheckAccess()}>Recheck access</button>}</div>}
        {unverifiedReview && <p className="text-sm text-theme-text-secondary">Radar verified terminal access to this Pod. Kubernetes will decide whether to allow <code className="inline-code">update pods/ephemeralcontainers</code> when you confirm.</p>}
        <label className="grid gap-1">Target container
          <select className="rounded border border-theme-border bg-theme-surface px-2 py-1.5" value={draft.target} disabled={busy}
            onChange={event => setDraft({ ...draft, target: event.target.value })}>
            {!targets.includes(draft.target) && <option value={draft.target} disabled>{draft.target} (stopped)</option>}
            {targets.map(name => <option key={name} value={name}>{name}</option>)}
          </select>
        </label>
        <label className="grid gap-1">Debug image
          <input className="rounded border border-theme-border bg-theme-surface px-2 py-1.5" placeholder={defaultImage} value={draft.image} disabled={busy}
            onChange={event => setDraft({ ...draft, image: event.target.value })} />
          <span className="text-xs text-theme-text-tertiary">
            {draft.image.trim() && draft.image.trim() !== defaultImage
              ? <>Server default: <code className="inline-code">{defaultImage}</code></>
              : 'Using the server default. Edit to override it for this container.'}
          </span>
        </label>
        <label className="grid gap-1">Permission profile
          <select className="rounded border border-theme-border bg-theme-surface px-2 py-1.5" value={draft.profile} disabled={busy}
            onChange={event => setDraft({ ...draft, profile: event.target.value as DebugProfile | '' })}>
            {DEBUG_PROFILES.map(({ value, label }) => <option key={value} value={value} disabled={!!value && !profilesSupported}>{label}</option>)}
          </select>
          {profileHint && <span className="text-xs text-theme-text-tertiary">{profileHint}</span>}
        </label>
        {profiles.upgrade && <RadarUpgradeNote requirement={profiles.upgrade} />}
      </div>}
    </ActionConfirmDialog>
  </>
}
