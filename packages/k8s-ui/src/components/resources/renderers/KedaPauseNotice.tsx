import { Clock, PauseCircle } from 'lucide-react'
import { AlertBanner } from '../../ui/drawer-components'
import { Disclosure } from '../../ui/Disclosure'
import {
  getKedaPause,
  kedaCheckFailed,
  kedaPauseAnnotations,
  kedaScalingStopped,
  KEDA_PAUSED_ANNOTATION,
  KEDA_PAUSED_REPLICAS_ANNOTATION,
  type KedaPause,
} from '../resource-utils-keda'

const OPERATOR_RUNS = 'check that the KEDA operator (usually keda-operator in the keda namespace) is running and watches this namespace.'
const CHECK_OPERATOR = 'Check that the KEDA operator (usually keda-operator in the keda namespace) is running and watches this namespace.'
const SWITCHED_DETAIL = 'If a one-way pause was set first, KEDA 2.18 and 2.19 keep scaling until every pause annotation is removed and you pause again.'
const SWITCHED_REPLACE_DETAIL = 'Replacing a one-way pause with a full pause on KEDA 2.18 or 2.19 can also leave scaling active until all pause annotations are removed and you pause again.'
const MIN_REPLICA_DETAILS = 'KEDA can still raise the workload to its minimum, except from 0 while a trigger is active or when idleReplicaCount is set.'

interface Notice {
  title: string
  message: string
  detailsTitle?: string
  details?: string[]
  variant?: 'warning'
}

function replicaCount(count: number): string {
  return `${count} ${count === 1 ? 'replica' : 'replicas'}`
}

function annotationNames(keys: string[]): string {
  if (keys.length < 2) return `the ${keys[0]} annotation`
  return `the ${keys.slice(0, -1).join(', ')} and ${keys[keys.length - 1]} annotations`
}

/** True with or without a Resume button, which removes the full pause only. */
function resumeStep(data: any): string {
  const keys = kedaPauseAnnotations(data)
  const isFull = (key: string): boolean => key === KEDA_PAUSED_ANNOTATION || key === KEDA_PAUSED_REPLICAS_ANNOTATION
  const full = keys.filter(isFull)
  const oneWay = keys.filter((key) => !isFull(key))
  if (full.length === 0 || oneWay.length === 0) return `To resume, remove ${annotationNames(keys)}.`
  return `To resume, remove ${annotationNames(full)}. ${oneWay.join(' and ')} ${oneWay.length === 1 ? 'stays' : 'stay'} in effect until removed too.`
}

function endPauseInsteadStep(data: any): string {
  return `To end the pause instead, ${resumeStep(data).replace(/^To resume, /, '')}`
}

function pauseRequested(data: any, consequence: string, mayBeUnsupported = false): string {
  const unsupported = mayBeUnsupported ? ' If this persists, your KEDA version may not support this pause.' : ''
  return `KEDA hasn't confirmed ${annotationNames(kedaPauseAnnotations(data))} yet, so it may still ${consequence}. This normally takes seconds.${unsupported}`
}

function resumeDetails(data: any): string[] {
  if (data.kind === 'ScaledJob') {
    return [
      'If new Jobs keep appearing, KEDA has resumed and its Paused condition is out of date (a known KEDA bug).',
      `If a trigger is active but no new Jobs appear, ${OPERATOR_RUNS}`,
    ]
  }
  if (data.status?.lastActiveTime) {
    return [
      'If Last Active keeps updating, KEDA has resumed and its Paused condition is out of date (a known KEDA bug).',
      `Otherwise, ${OPERATOR_RUNS}`,
    ]
  }
  return [CHECK_OPERATOR]
}

function resumeRequested(data: any, consequence: string): Notice {
  if (KEDA_PAUSED_ANNOTATION in (data.metadata?.annotations ?? {})) {
    return {
      title: 'Resume requested',
      message: `KEDA still reports a pause, so it may not ${consequence}. Remove ${KEDA_PAUSED_ANNOTATION} completely — older KEDA versions pause regardless of its value.`,
      detailsTitle: 'If this does not clear',
      details: [`This normally takes seconds. If it stays, ${OPERATOR_RUNS}`],
    }
  }
  return {
    title: 'Resume requested',
    message: `No pause annotation is active, but KEDA still reports a pause and may not ${consequence}. This normally clears within seconds.`,
    detailsTitle: 'If this does not clear',
    details: resumeDetails(data),
  }
}

function scaledJobNotice(data: any, pause: KedaPause): Notice | null {
  if (pause.resumeRequested) return resumeRequested(data, 'start Jobs')
  if (!pause.full) return null
  if (!pause.reported) {
    return {
      title: 'Pause requested',
      message: pauseRequested(data, 'start Jobs'),
      detailsTitle: 'If this does not clear',
      details: [CHECK_OPERATOR],
    }
  }
  return { title: 'Paused', message: `KEDA starts no new Jobs. Jobs already running continue. ${resumeStep(data)}` }
}

function scaledObjectNotice(data: any, pause: KedaPause): Notice | null {
  if (pause.resumeRequested) return resumeRequested(data, 'be scaling')

  if (pause.full) {
    if (pause.replicasUnreadable) {
      return {
        variant: 'warning',
        title: "KEDA can't read the paused replica count",
        message: `${KEDA_PAUSED_REPLICAS_ANNOTATION} is "${data.metadata.annotations[KEDA_PAUSED_REPLICAS_ANNOTATION]}", but it must be a whole number, 0 or more. ${kedaScalingStopped(data)
          ? 'Scaling is paused at the current replica count.'
          : "KEDA hasn't confirmed a pause yet, so it may still be scaling."} Correct the value to hold that many replicas. ${resumeStep(data)}`,
      }
    }
    const held = pause.replicas
    if (!pause.reported) {
      return {
        title: held === undefined ? 'Pause requested' : `Pause requested at ${replicaCount(held)}`,
        message: pauseRequested(data, 'be scaling', held === undefined),
        detailsTitle: 'If this does not clear',
        details: [
          CHECK_OPERATOR,
          ...(held === undefined ? [`KEDA older than 2.12 ignores ${KEDA_PAUSED_ANNOTATION}.`] : []),
        ],
      }
    }
    const switched = pause.scaleIn || pause.scaleOut
    if (held === undefined) {
      if (switched) {
        return {
          variant: 'warning',
          title: 'Pause may not be in effect',
          message: `KEDA reports this workload as paused, but scaling may still be active because a one-way pause is also set. If its HPA still exists or replicas still change with load, remove all pause annotations, wait until KEDA no longer reports a pause, then pause again (KEDA can scale the workload in between). ${endPauseInsteadStep(data)}`,
          detailsTitle: 'Why scaling may still be active',
          details: [SWITCHED_DETAIL],
        }
      }
      return {
        title: 'Autoscaling paused',
        message: `KEDA reports this workload as paused — replicas stay as they are, even at 0. ${resumeStep(data)}`,
        detailsTitle: 'If replicas still change',
        details: [SWITCHED_REPLACE_DETAIL],
      }
    }
    if (!pause.replicasReported) {
      if (switched) {
        return {
          variant: 'warning',
          title: `Pause may not be in effect (requested ${replicaCount(held)})`,
          message: `KEDA reports this workload as paused, but scaling may still be active because a one-way pause is also set, and it hasn't recorded the requested count yet. If its HPA still exists or replicas still change with load, remove all pause annotations, wait until KEDA no longer reports a pause, then pause again (KEDA can scale the workload in between). ${endPauseInsteadStep(data)}`,
          detailsTitle: 'Version & troubleshooting details',
          details: [
            SWITCHED_DETAIL,
            'Some KEDA versions, including 2.18 and 2.19, also omit status.pausedReplicaCount when the workload already runs that count.',
            `Otherwise, ${OPERATOR_RUNS}`,
          ],
        }
      }
      return {
        title: `Autoscaling paused, ${replicaCount(held)} requested`,
        message: `KEDA reports this workload as paused${held === 0 ? " (triggers can't start Pods at 0)" : ''}, though it hasn't recorded the requested count yet. ${resumeStep(data)}`,
        detailsTitle: 'If replicas still change or the count does not appear',
        details: [
          'This normally takes seconds. Some KEDA versions, including 2.18 and 2.19, omit status.pausedReplicaCount when the workload already runs that count.',
          SWITCHED_REPLACE_DETAIL,
          `Otherwise, ${OPERATOR_RUNS}`,
        ],
      }
    }
    return {
      title: `Autoscaling paused at ${replicaCount(held)}`,
      message: `${held === 0 ? "Triggers can't start Pods." : "KEDA isn't scaling this workload, whatever the load."} ${resumeStep(data)}`,
    }
  }

  if (!pause.scaleIn && !pause.scaleOut) return null
  if (!pause.reported) {
    return {
      title: 'Pause requested',
      message: pauseRequested(data, 'scale both ways', true),
      detailsTitle: 'If this does not clear',
      details: [CHECK_OPERATOR, 'KEDA older than 2.18 ignores one-way pauses.'],
    }
  }
  if (pause.scaleIn && pause.scaleOut) {
    return {
      title: 'Scale-in/out paused',
      message: `KEDA won't add or remove replicas for load, and triggers can't start Pods from 0 (it may still enforce minReplicaCount). ${resumeStep(data)}`,
      detailsTitle: 'Minimum replica details',
      details: [MIN_REPLICA_DETAILS],
    }
  }
  return pause.scaleIn
    ? { title: 'Scale-in paused', message: `KEDA can add replicas but won't remove them in response to load. ${resumeStep(data)}` }
    : {
        title: 'Scale-out paused',
        message: `KEDA can remove replicas but won't add them for load, and triggers can't start Pods from 0 (it may still enforce minReplicaCount). ${resumeStep(data)}`,
        detailsTitle: 'Minimum replica details',
        details: [MIN_REPLICA_DETAILS],
      }
}

/** Explains a ScaledObject's or ScaledJob's pause state. Renders nothing when there is none. */
export function KedaPauseNotice({ data, className }: { data: any; className?: string }) {
  const pause = getKedaPause(data)
  const notice = data?.kind === 'ScaledJob' ? scaledJobNotice(data, pause) : scaledObjectNotice(data, pause)
  if (!notice) return null
  if (kedaCheckFailed(data) && !pause.replicasUnreadable) {
    notice.message = pause.resumeRequested
      ? "KEDA's last check failed, so the resume may not be in effect. The Ready condition has the reason."
      : `KEDA's last check failed, so the pause may not be in effect. The Ready condition has the reason. ${resumeStep(data)}`
    notice.detailsTitle = undefined
    notice.details = undefined
  }
  return (
    <AlertBanner
      variant={notice.variant ?? 'info'}
      icon={notice.variant ? undefined : pause.reported ? PauseCircle : Clock}
      title={notice.title}
      message={notice.message}
      className={className}
    >
      {notice.details && notice.details.length > 0 && (
        <Disclosure
          className="mt-1.5"
          chevronClassName="h-3 w-3 shrink-0"
          summaryClassName="text-[11px] font-medium text-theme-text-secondary hover:text-theme-text-primary"
          summary={notice.detailsTitle ?? 'Details'}
        >
          <div className="mt-1 space-y-1 text-[11px] leading-relaxed text-theme-text-secondary">
            {notice.details.map((line) => <p key={line}>{line}</p>)}
          </div>
        </Disclosure>
      )}
    </AlertBanner>
  )
}
