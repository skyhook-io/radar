import type { ReactNode } from 'react'
import { Clock } from 'lucide-react'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, useOperationalIssuesShown } from '../../ui/drawer-components'
import { formatDuration, getJobCompletions, isJobTerminatingOrTerminal, isKueueQueuedJob } from '../resource-utils'
import { ExplainedLabel } from './ContainerEnvironmentSection'
import { pluralize } from '../../../utils/pluralize'
import { describeJobSuccessRules, describePodFailureRules, formatJobBackoffLimit, formatJobIndexes, formatJobRetryLimits, JOB_SUCCESS_RULES_NOTE, POD_FAILURE_RULES_NOTE } from '../../../utils/job-policy'

interface JobRendererProps {
  data: any
  admissionContent?: ReactNode
  kueueManaged?: boolean
  sourceSection?: ReactNode
}

function extractPodFailurePolicyRuleName(message?: string): string | undefined {
  if (!message) return undefined
  const marker = 'matching FailJob rule at index '
  const idx = message.indexOf(marker)
  if (idx < 0) return undefined
  let pos = idx + marker.length
  const digitStart = pos
  while (pos < message.length && message.charCodeAt(pos) >= 48 && message.charCodeAt(pos) <= 57) {
    pos++
  }
  if (pos === digitStart || !message.startsWith(' (', pos)) return undefined
  const nameStart = pos + 2
  const close = message.indexOf(')', nameStart)
  if (close <= nameStart) return undefined
  return message.slice(nameStart, close)
}

// Extract problems from Job status and conditions. When Operational Issues
// already owns problem presentation, suppress the terminal Failed condition
// (detected directly by internal/k8s/detect.go's failedJobCondition) while
// keeping in-progress retry-budget warnings.
function getJobProblems(data: any, operationalIssuesShown = false): string[] {
  const problems: string[] = []
  const status = data.status || {}
  const spec = data.spec || {}
  const conditions = status.conditions || []

  // Check for Failed condition
  const failedCondition = conditions.find((c: any) => c.type === 'Failed' && c.status === 'True')
  if (failedCondition && !operationalIssuesShown) {
    if (failedCondition.reason === 'BackoffLimitExceeded') {
      // This reason always means the overall limit; failed indexes have their own reasons.
      const scope = spec.backoffLimitPerIndex != null ? 'overall backoff limit' : 'backoff limit'
      problems.push(`Job failed: reached ${scope} (${formatJobBackoffLimit({ backoffLimit: spec.backoffLimit })})`)
    } else if (failedCondition.reason === 'DeadlineExceeded') {
      problems.push(`Job failed: exceeded active deadline (${spec.activeDeadlineSeconds}s)`)
    } else if (failedCondition.reason === 'PodFailurePolicy') {
      const ruleName = extractPodFailurePolicyRuleName(failedCondition.message)
      const suffix = ruleName ? ` (${ruleName})` : ''
      const detail = suffix && failedCondition.message?.endsWith(suffix)
        ? failedCondition.message.slice(0, -suffix.length)
        : failedCondition.message
      problems.push(
        ruleName
          ? `Job failed (podFailurePolicy rule "${ruleName}")${detail ? ': ' + detail : ''}`
          : `Job failed: ${failedCondition.reason}${failedCondition.message ? ' - ' + failedCondition.message : ''}`,
      )
    } else {
      problems.push(`Job failed: ${failedCondition.reason}${failedCondition.message ? ' - ' + failedCondition.message : ''}`)
    }
  }

  // Check for pod failures without terminal condition yet. A Job that already
  // completed successfully (Complete condition) keeps its earlier failed pod
  // attempts in status.failed — those are retries, not a problem — so don't flag
  // them, or the drawer would read red while the table badge is calm neutral.
  const completeCondition = conditions.find((c: any) => c.type === 'Complete' && c.status === 'True')
  const schedulingBlocked = conditions.find((c: any) => c.type === 'SchedulingBlocked' && c.status === 'True')
  if (!isJobTerminatingOrTerminal(data) && spec.suspend !== true && schedulingBlocked && !operationalIssuesShown) {
    problems.push(
      `Job scheduling blocked${schedulingBlocked.reason ? ` (${schedulingBlocked.reason})` : ''}${schedulingBlocked.message ? ': ' + schedulingBlocked.message : ''}`,
    )
  }
  if (!failedCondition && !completeCondition && status.failed > 0) {
    problems.push(`${pluralize(status.failed, 'pod')} failed — backoff limit ${formatJobBackoffLimit(spec)}`)
  }

  return problems
}

function jobCompletions(data: any): string {
  const { succeeded, total } = getJobCompletions(data)
  if (data.spec?.completions == null) return `${succeeded} succeeded, needs at least 1 (work queue)`
  const completedIndexes = succeeded < total && data.status?.completedIndexes
  const indexes = completedIndexes ? ` · ${/^\d+$/.test(completedIndexes) ? 'index' : 'indexes'} ${formatJobIndexes(completedIndexes)}` : ''
  return `${succeeded} of ${total}${indexes}`
}

export function JobRenderer({ data, admissionContent, kueueManaged = false, sourceSection }: JobRendererProps) {
  const status = data.status || {}
  const spec = data.spec || {}
  const conditions = status.conditions || []

  const startTime = status.startTime ? new Date(status.startTime) : null
  const terminalCondition = conditions.find((c: any) => (c.type === 'Complete' || c.type === 'Failed') && c.status === 'True')
  const finishedAt = status.completionTime || terminalCondition?.lastTransitionTime
  const completionTime = finishedAt ? new Date(finishedAt) : null
  const duration = startTime && completionTime
    ? formatDuration(completionTime.getTime() - startTime.getTime(), true)
    : startTime
    ? formatDuration(Date.now() - startTime.getTime(), true) + ' (running)'
    : null

  // Check for problems (terminal failure is suppressed when Operational Issues already owns it)
  const operationalIssuesShown = useOperationalIssuesShown()
  const problems = getJobProblems(data, operationalIssuesShown)
  const hasProblems = problems.length > 0

  const isComplete = conditions.some((c: any) => c.type === 'Complete' && c.status === 'True')
  const isSuspended = spec.suspend === true
  const pods = [
    (status.active || (!terminalCondition && !isSuspended)) && `${status.active || 0} active`,
    status.ready != null && (status.active || status.ready) && `${status.ready} ready`,
    status.terminating && `${status.terminating} terminating`,
    status.failed && `${status.failed} failed`,
  ].filter(Boolean).join(' · ')
  const failureRules = describePodFailureRules(spec)
  const successRules = describeJobSuccessRules(spec)
  const heldByKueue = kueueManaged || isKueueQueuedJob(data)

  return (
    <>
      {/* Problems alert */}
      {hasProblems && (
        <AlertBanner variant="error" title="Job Issues" items={problems} />
      )}

      {/* Suspended is an intentional state, not a fault — keep it informational. */}
      {isSuspended && !hasProblems && (
        <AlertBanner variant="info"
          title={heldByKueue ? 'Held by Kueue until admitted' : 'Job Suspended'}
          message={heldByKueue ? 'See Kueue admission for the queue and admission evidence.' : 'Pods will not be created until this Job is resumed.'}
        />
      )}

      {/* Success banner */}
      {isComplete && !hasProblems && (
        <AlertBanner variant="success" title="Job Completed Successfully" />
      )}

      {admissionContent}

      <Section title="Status" icon={Clock}>
        <PropertyList>
          <Property label="Completions" value={jobCompletions(data)} />
          <Property label="Failed Indexes" value={status.failedIndexes && formatJobIndexes(status.failedIndexes)} />
          <Property label="Pods" value={pods} />
          {duration && <Property label="Duration" value={duration} />}
        </PropertyList>
      </Section>

      {sourceSection}

      <Section title="Configuration">
        <PropertyList>
          {spec.completionMode === 'Indexed' && <Property label="Completion Mode" value={spec.completionMode} />}
          {spec.podReplacementPolicy === 'Failed' && !spec.podFailurePolicy && (
            <Property label="Pod Replacement Policy" value={spec.podReplacementPolicy} />
          )}
          {spec.managedBy && spec.managedBy !== 'kubernetes.io/job-controller' && <Property label="Managed By" value={spec.managedBy} />}
          <Property label="Parallelism" value={spec.parallelism ?? 1} />
          <Property label="Backoff Limit" value={formatJobRetryLimits(spec)} />
          {spec.activeDeadlineSeconds && <Property label="Deadline" value={`${spec.activeDeadlineSeconds}s`} />}
          {spec.ttlSecondsAfterFinished !== undefined && (
            <Property label="TTL After Finish" value={`${spec.ttlSecondsAfterFinished}s`} />
          )}
          {failureRules.length > 0 && (
            <Property label={<ExplainedLabel label="Pod Failure Rules" explanation={POD_FAILURE_RULES_NOTE} />} value={<RuleList rules={failureRules} />} />
          )}
          {successRules.length > 0 && (
            <Property label={<ExplainedLabel label="Success Rules" explanation={JOB_SUCCESS_RULES_NOTE} />} value={<RuleList rules={successRules} />} />
          )}
        </PropertyList>
      </Section>

      <ConditionsSection conditions={status.conditions} />
    </>
  )
}

function RuleList({ rules }: { rules: string[] }) {
  return (
    <ul className="list-disc space-y-1 pl-4 [overflow-wrap:anywhere]">
      {rules.map((rule, index) => <li key={index}>{rule}</li>)}
    </ul>
  )
}
