import { pluralize, pluralNoun } from './pluralize'

// The API server stores this as backoffLimit when only backoffLimitPerIndex is
// set, meaning the Job has no overall limit.
const NO_OVERALL_LIMIT = 2147483647
const DEFAULT_BACKOFF_LIMIT = 6
const MAX_INDEX_RANGES = 20

export const POD_FAILURE_RULES_NOTE = 'When a pod fails, the first matching rule applies. Other failures count toward the backoff limit.'
export const JOB_SUCCESS_RULES_NOTE = 'Meeting any one rule completes the Job. A failure that ends the Job takes precedence.'

/**
 * A Job's retry limit: `6`, `1 per index` or `1 per index, 10 in total`. Reads
 * the same from a Job and from a CronJob, ScaledJob or JobSet template, where
 * the API server has not filled in the default.
 */
export function formatJobBackoffLimit(jobSpec: any): string {
  const perIndex = jobSpec?.backoffLimitPerIndex
  const overall = jobSpec?.backoffLimit ?? (perIndex != null ? NO_OVERALL_LIMIT : DEFAULT_BACKOFF_LIMIT)
  if (perIndex == null) return String(overall)
  // Kubernetes counts restarts inside a running pod only toward the overall limit.
  const scope = jobSpec.template?.spec?.restartPolicy === 'OnFailure' ? ' (container restarts not counted)' : ''
  return `${perIndex} per index${scope}${overall === NO_OVERALL_LIMIT ? '' : `, ${overall} in total`}`
}

/** The same limit with the number of failed indexes above which Kubernetes ends the Job early. */
export function formatJobRetryLimits(jobSpec: any): string {
  const limit = formatJobBackoffLimit(jobSpec)
  if (jobSpec?.maxFailedIndexes == null) return limit
  return `${limit}, stops early above ${pluralize(jobSpec.maxFailedIndexes, 'failed index', 'failed indexes')}`
}

/**
 * `1, 3-5 (4 of 10)` from the compressed `1,3-5` in status.failedIndexes or
 * status.completedIndexes; `None` when the controller recorded an empty list
 * and undefined when it recorded nothing. Without `completions` the count is
 * left out unless the list is cut short.
 */
export function formatJobIndexes(indexes: string | null | undefined, completions?: number): string | undefined {
  if (indexes == null) return undefined
  const ranges = indexes.split(',').filter(Boolean)
  if (ranges.length === 0) return 'None'
  const total = ranges.reduce((sum, range) => {
    const [first, last = first] = range.split('-').map(Number)
    return sum + last - first + 1
  }, 0)
  const cut = ranges.length > MAX_INDEX_RANGES
  const listed = `${ranges.slice(0, MAX_INDEX_RANGES).join(', ')}${cut ? ', …' : ''}`
  if (completions != null) return `${listed} (${total} of ${completions})`
  return cut ? `${listed} (${total} in total)` : listed
}

/** One line per podFailurePolicy rule, in the order the Job controller tries them. */
export function describePodFailureRules(jobSpec: any): string[] {
  const rules: any[] = jobSpec?.podFailurePolicy?.rules ?? []
  return rules.map((rule) => {
    const match = rule.onExitCodes ? describeExitCodes(rule.onExitCodes) : describePodConditions(rule.onPodConditions ?? [])
    return `${rule.name ? `${rule.name}: ` : ''}${match} → ${describeFailureAction(rule.action)}`
  })
}

/** One line per successPolicy rule. */
export function describeJobSuccessRules(jobSpec: any): string[] {
  const rules: any[] = jobSpec?.successPolicy?.rules ?? []
  return rules.map(({ succeededIndexes, succeededCount }) => {
    if (succeededCount == null && succeededIndexes == null) return 'Empty rule, Kubernetes rejects it'
    if (succeededCount === 0) return 'Any index succeeds'
    if (succeededIndexes == null) return `Any ${succeededCount} ${pluralNoun(succeededCount, 'index', 'indexes')} ${succeededCount === 1 ? 'succeeds' : 'succeed'}`
    const indexes = String(succeededIndexes).split(',').join(', ')
    if (/^\d+$/.test(indexes)) return `Index ${indexes} succeeds`
    if (succeededCount != null) return `At least ${succeededCount} of indexes ${indexes} ${succeededCount === 1 ? 'succeeds' : 'succeed'}`
    return `All of indexes ${indexes} succeed`
  })
}

function describeExitCodes({ operator, values = [], containerName }: { operator: string; values?: number[]; containerName?: string }): string {
  const list = values.length > 1 ? `${values.slice(0, -1).join(', ')} or ${values[values.length - 1]}` : String(values[0])
  const container = containerName ? ` in ${containerName}` : ''
  return operator === 'NotIn' ? `Any non-zero exit code${container} except ${list}` : `Exit code ${list}${container}`
}

function describePodConditions(conditions: { type: string; status?: string }[]): string {
  return conditions
    .map(({ type, status }) => {
      const expected = status || 'True'
      return type === 'DisruptionTarget' && expected === 'True' ? 'Pod disrupted, such as drained or preempted' : `Pod condition ${type} is ${expected}`
    })
    .join(' or ')
}

function describeFailureAction(action: string): string {
  switch (action) {
    case 'FailJob': return 'fail the whole Job'
    case 'FailIndex': return 'fail this index, no retry'
    case 'Ignore': return 'retry, not counted'
    case 'Count': return 'count toward the limit'
    default: return action
  }
}
