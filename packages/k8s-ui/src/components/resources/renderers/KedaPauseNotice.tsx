import { Clock, PauseCircle } from 'lucide-react'
import { AlertBanner } from '../../ui/drawer-components'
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
const CHECK_OPERATOR = `This normally takes seconds. If it stays, ${OPERATOR_RUNS}`
const stuckOrOperator = (sign: string, otherwise: string) => `This normally takes seconds. If it stays while ${sign}, KEDA has resumed and its Paused condition is out of date, a known KEDA bug. ${otherwise}, ${OPERATOR_RUNS}`

interface Notice {
  title: string
  message: string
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

function pauseRequested(data: any, consequence: string): string {
  return `KEDA hasn't confirmed ${annotationNames(kedaPauseAnnotations(data))} yet, so it may still ${consequence}. ${CHECK_OPERATOR}`
}

function resumeHint(data: any): string {
  if (data.kind === 'ScaledJob') return stuckOrOperator('new Jobs keep appearing', 'If a trigger is active but no new Jobs appear')
  return data.status?.lastActiveTime ? stuckOrOperator('Last Active keeps updating', 'Otherwise') : CHECK_OPERATOR
}

function resumeRequested(data: any, consequence: string): Notice {
  const next = KEDA_PAUSED_ANNOTATION in (data.metadata?.annotations ?? {})
    ? `Some older KEDA versions pause on the ${KEDA_PAUSED_ANNOTATION} annotation whatever its value, so remove it. ${CHECK_OPERATOR}`
    : `No annotation pauses scaling any more. ${resumeHint(data)}`
  return { title: 'Resume requested', message: `KEDA still reports a pause, so it may not ${consequence}. ${next}` }
}

function scaledJobNotice(data: any, pause: KedaPause): Notice | null {
  if (pause.resumeRequested) return resumeRequested(data, 'start Jobs')
  if (!pause.full) return null
  if (!pause.reported) return { title: 'Pause requested', message: pauseRequested(data, 'start Jobs') }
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
          : "KEDA hasn't confirmed a pause yet, so it may still be scaling."} Correct the number to hold that many replicas. ${resumeStep(data)}`,
      }
    }
    const held = pause.replicas
    if (!pause.reported) {
      const pending = pauseRequested(data, 'be scaling')
      return held === undefined
        ? { title: 'Pause requested', message: `${pending} KEDA older than 2.12 ignores ${KEDA_PAUSED_ANNOTATION}.` }
        : { title: `Pause requested at ${replicaCount(held)}`, message: pending }
    }
    const switched = pause.scaleIn || pause.scaleOut
      ? 'If the one-way pause was set first, KEDA 2.18 and 2.19 keep scaling until every pause annotation is removed and you pause again. '
      : ''
    if (held === undefined) {
      return {
        title: 'Autoscaling paused',
        message: `KEDA isn't scaling this workload, so its replica count stays as it is, even at 0. ${switched}${resumeStep(data)}`,
      }
    }
    if (!pause.replicasReported) {
      return {
        title: `Autoscaling paused, ${replicaCount(held)} requested`,
        message: `KEDA isn't scaling this workload, but it hasn't recorded the requested count yet. This normally takes seconds. Some KEDA versions, including 2.18 and 2.19, can leave out a count the workload already runs. Otherwise, if this stays, check that the KEDA operator is running and watches this namespace. ${switched}${resumeStep(data)}`,
      }
    }
    return {
      title: `Autoscaling paused at ${replicaCount(held)}`,
      message: `${held === 0 ? "Triggers can't start Pods." : "KEDA isn't scaling this workload, whatever the load."} ${resumeStep(data)}`,
    }
  }

  if (!pause.scaleIn && !pause.scaleOut) return null
  if (!pause.reported) {
    return { title: 'Pause requested', message: `${pauseRequested(data, 'scale both ways')} KEDA older than 2.18 ignores one-way pauses.` }
  }
  if (pause.scaleIn && pause.scaleOut) {
    return {
      title: 'Scale-in/out paused',
      message: `KEDA neither adds nor removes replicas in response to load, and triggers can't start Pods from 0. It can still raise the workload to its minimum, but not from 0 while a trigger is active or when idleReplicaCount is set. ${resumeStep(data)}`,
    }
  }
  return pause.scaleIn
    ? { title: 'Scale-in paused', message: `KEDA can add replicas but won't remove them in response to load. ${resumeStep(data)}` }
    : { title: 'Scale-out paused', message: `KEDA can remove replicas but won't add them in response to load, and triggers can't start Pods from 0. It can still raise the workload to its minimum, but not from 0 while a trigger is active or when idleReplicaCount is set. ${resumeStep(data)}` }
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
  }
  return (
    <AlertBanner
      variant={notice.variant ?? 'info'}
      icon={notice.variant ? undefined : pause.reported ? PauseCircle : Clock}
      title={notice.title}
      message={notice.message}
      className={className}
    />
  )
}
