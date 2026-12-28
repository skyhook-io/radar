import type { ReactNode } from 'react'
import { Tooltip } from '@skyhook-io/k8s-ui'
import { useResource, useWorkloadLogs, type WorkloadLogsResponse } from '../../api/client'

/** Lines of the check's output shown in the drawer; the Job's logs have the rest. */
const OUTPUT_LINES = 6
const TAIL_LINES = 50

interface AnalysisRunMeasurement { phase?: string; metadata?: Record<string, string> }
interface AnalysisRunLike {
  metadata?: { namespace?: string }
  status?: { metricResults?: { name?: string; phase?: string; measurements?: AnalysisRunMeasurement[] }[] }
}

/**
 * The Job that ran a failed metric's last measurement. Argo Rollouts' job
 * provider records it on the measurement as "job-name" (and "job-namespace"
 * when it isn't the AnalysisRun's).
 */
export function failedMetricJob(run: AnalysisRunLike | undefined, metricName?: string): { namespace: string; name: string } | undefined {
  const results = run?.status?.metricResults ?? []
  // The metric Kargo's message names comes first, so the output matches the row's "Verification failed: <metric>".
  const named = metricName ? results.filter((m) => m.name === metricName) : []
  const failed = results.filter((m) => m.phase === 'Failed' || m.phase === 'Error')
  for (const metric of named.length ? named : failed.length ? failed : results) {
    const last = metric.measurements?.at(-1)
    const name = last?.metadata?.['job-name']
    if (name) return { namespace: last?.metadata?.['job-namespace'] || run?.metadata?.namespace || '', name }
  }
  return undefined
}

/** The last non-empty lines the Job's containers printed, oldest first. */
export function outputLines(logs: WorkloadLogsResponse | undefined, max: number): string[] {
  const lines = (logs?.logs ?? []).flatMap((l) => l.content.split('\n')).map((l) => l.trimEnd()).filter((l) => l.trim() !== '')
  return lines.slice(-max)
}

/**
 * What a failed verification's check printed, read from the Job it ran. Kargo's
 * own message only says a metric failed ("Metric "error-rate" assessed
 * Failed"); the check's output says why. Shows `fallback` when the run didn't
 * use a Job or its logs are gone.
 */
export function VerificationOutput({ run, metric, stage, fallback, compact, onOpenJob }: {
  run: { namespace: string; name: string }
  /** The metric Kargo's message names, when it names one. */
  metric?: string
  /** Names the stage the output is from, when the row covers several. */
  stage?: string
  fallback?: ReactNode
  compact?: boolean
  onOpenJob?: (namespace: string, name: string) => void
}) {
  const analysisRun = useResource<AnalysisRunLike>('analysisruns', run.namespace, run.name, 'argoproj.io')
  const job = failedMetricJob(analysisRun.data, metric)
  const logs = useWorkloadLogs(job ? 'jobs' : '', job?.namespace ?? '', job?.name ?? '', { tailLines: TAIL_LINES })
  const lines = outputLines(logs.data, compact ? 1 : OUTPUT_LINES)
  if (!job || lines.length === 0) return <>{fallback ?? null}</>
  if (compact) {
    const all = outputLines(logs.data, OUTPUT_LINES).join('\n')
    return (
      <Tooltip content={<pre className="whitespace-pre-wrap font-mono text-xs">{all}</pre>} wrapperClassName="block min-w-0">
        <span className="block truncate">
          <span className="text-theme-text-tertiary">{stage ? `The check printed in ${stage}: ` : 'The check printed: '}</span>
          <span className="font-mono">{lines[0]}</span>
        </span>
      </Tooltip>
    )
  }
  return (
    <span className="flex flex-col gap-1">
      <span className="text-xs text-theme-text-tertiary">The check printed:</span>
      <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-md border border-theme-border bg-theme-base px-2 py-1.5 font-mono text-xs text-theme-text-primary">{lines.join('\n')}</pre>
      {onOpenJob && (
        <button type="button" onClick={() => onOpenJob(job.namespace, job.name)} className="self-start text-xs text-accent-text hover:underline">
          Open the check’s Job for full logs
        </button>
      )}
    </span>
  )
}
