import { PauseCircle } from 'lucide-react'
import { AlertBanner } from '../../ui/drawer-components'
import {
  getKedaPause,
  kedaCheckFailed,
  kedaScalingStopped,
  KEDA_PAUSED_ANNOTATION,
  KEDA_PAUSED_REPLICAS_ANNOTATION,
  KEDA_PAUSED_SCALE_IN_ANNOTATION,
  KEDA_PAUSED_SCALE_OUT_ANNOTATION,
  type KedaPause,
} from '../resource-utils-keda'

const CHECK_OPERATOR = 'If this stays, check that the KEDA operator is running and watches this namespace.'

interface Notice {
  title: string
  message: string
  variant?: 'warning'
}

function atReplicas(count: number): string {
  return `at ${count} ${count === 1 ? 'replica' : 'replicas'}`
}

function scaledJobNotice(pause: KedaPause): Notice | null {
  if (pause.resumeRequested) {
    return { title: 'Resume requested', message: `KEDA hasn't confirmed it yet, so it may not start Jobs. ${CHECK_OPERATOR}` }
  }
  if (!pause.full) return null
  if (!pause.reported) {
    return { title: 'Pause requested', message: `KEDA hasn't confirmed it yet, so it may still start Jobs. ${CHECK_OPERATOR}` }
  }
  return {
    title: 'Paused',
    message: `KEDA starts no new Jobs while the ${KEDA_PAUSED_ANNOTATION} annotation is set. Jobs already running continue.`,
  }
}

function scaledObjectNotice(data: any, pause: KedaPause): Notice | null {
  if (pause.resumeRequested) {
    return {
      title: 'Resume requested',
      message: `No annotation pauses scaling any more, but KEDA still reports a pause, so it may not be scaling. ${CHECK_OPERATOR}`,
    }
  }

  if (pause.full) {
    if (pause.replicasUnreadable) {
      return {
        variant: 'warning',
        title: "KEDA can't read the paused replica count",
        message: `${KEDA_PAUSED_REPLICAS_ANNOTATION} must be a whole number, 0 or more. ${kedaScalingStopped(data)
          ? "KEDA doesn't scale the workload while it is set."
          : "KEDA hasn't confirmed a pause yet, so it may still be scaling."}`,
      }
    }
    const held = pause.replicas
    if (held !== undefined && !pause.reported) {
      const pending = kedaScalingStopped(data)
        ? "KEDA hasn't confirmed this replica count yet."
        : "KEDA hasn't confirmed it yet, so it may still be scaling."
      return { title: `Pause requested ${atReplicas(held)}`, message: `${pending} ${CHECK_OPERATOR}` }
    }
    if (!pause.reported) {
      return {
        title: 'Pause requested',
        message: `KEDA hasn't confirmed it yet, so it may still be scaling. ${CHECK_OPERATOR} KEDA older than 2.12 ignores this annotation.`,
      }
    }
    if (held === undefined) {
      return {
        title: 'Autoscaling paused',
        message: `KEDA isn't scaling this workload and has deleted its HPA. The replica count stays as it is, even at 0, while the ${KEDA_PAUSED_ANNOTATION} annotation is set.`,
      }
    }
    return {
      title: `Autoscaling paused ${atReplicas(held)}`,
      message: held === 0
        ? `No Pods run, and triggers can't start any while the ${KEDA_PAUSED_REPLICAS_ANNOTATION} annotation is set.`
        : `KEDA isn't scaling this workload, whatever the load, while the ${KEDA_PAUSED_REPLICAS_ANNOTATION} annotation is set.`,
    }
  }

  if (!pause.scaleIn && !pause.scaleOut) return null
  if (!pause.reported) {
    const key = pause.scaleIn ? KEDA_PAUSED_SCALE_IN_ANNOTATION : KEDA_PAUSED_SCALE_OUT_ANNOTATION
    return { title: 'Pause requested', message: `KEDA hasn't confirmed the ${key} annotation yet. KEDA older than 2.18 ignores it.` }
  }
  if (pause.scaleIn && pause.scaleOut) {
    return {
      title: 'Scale-in and scale-out paused',
      message: `KEDA neither adds nor removes replicas, because of the ${KEDA_PAUSED_SCALE_IN_ANNOTATION} and ${KEDA_PAUSED_SCALE_OUT_ANNOTATION} annotations.`,
    }
  }
  return pause.scaleIn
    ? { title: 'Scale-in paused', message: `KEDA can add replicas but won't remove them, because of the ${KEDA_PAUSED_SCALE_IN_ANNOTATION} annotation.` }
    : { title: 'Scale-out paused', message: `KEDA can remove replicas but won't add them, because of the ${KEDA_PAUSED_SCALE_OUT_ANNOTATION} annotation.` }
}

/** Explains a ScaledObject's or ScaledJob's pause state. Renders nothing when there is none. */
export function KedaPauseNotice({ data, className }: { data: any; className?: string }) {
  const pause = getKedaPause(data)
  const notice = data?.kind === 'ScaledJob' ? scaledJobNotice(pause) : scaledObjectNotice(data, pause)
  if (!notice) return null
  if (kedaCheckFailed(data) && !pause.replicasUnreadable) {
    notice.message = `KEDA's last check failed, so this may not be in effect. The Ready condition says why.`
  }
  return (
    <AlertBanner
      variant={notice.variant ?? 'info'}
      icon={notice.variant ? undefined : PauseCircle}
      title={notice.title}
      message={notice.message}
      className={className}
    />
  )
}
