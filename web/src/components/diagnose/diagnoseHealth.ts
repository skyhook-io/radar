import type { BadgeSeverity, HealthLevel } from '@skyhook-io/k8s-ui'

type DiagnoseHealth = 'problem' | 'healthy' | 'unknown'

/** The Investigate button's health for a status shown as a tone, matching `diagnoseHealthHint`. */
export function diagnoseHealthForTone(tone: HealthLevel): DiagnoseHealth {
  if (tone === 'unhealthy' || tone === 'alert' || tone === 'degraded') return 'problem'
  return tone === 'healthy' ? 'healthy' : 'unknown'
}

/** The same, for a status shown as a badge severity. */
export function diagnoseHealthForSeverity(severity: BadgeSeverity): DiagnoseHealth {
  if (severity === 'error' || severity === 'alert' || severity === 'warning') return 'problem'
  return severity === 'success' ? 'healthy' : 'unknown'
}
