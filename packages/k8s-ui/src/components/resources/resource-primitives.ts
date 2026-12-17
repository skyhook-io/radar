// Shared status, format, filter, and API-group primitives kept free of `yaml`
// and CRD-specific helpers so lightweight callers stay out of the full
// resource-utils dependency graph.

import { formatCompactAge } from '../../utils/format'

// Six health levels in escalating urgency order:
//   healthy < neutral < unknown < degraded < alert < unhealthy
// `alert` (orange) is the intermediate tier between degraded (amber) and
// unhealthy (red). Used for severity gradients like Problems/Audit
// (critical/high/medium → unhealthy/alert/degraded), where collapsing
// `high` into either neighbor erases real signal.
export type HealthLevel = 'healthy' | 'degraded' | 'alert' | 'unhealthy' | 'unknown' | 'neutral'

export interface StatusBadge {
  text: string
  color: string
  level: HealthLevel
}

export const healthColors: Record<HealthLevel, string> = {
  healthy: 'status-healthy',
  degraded: 'status-degraded',
  alert: 'status-alert',
  unhealthy: 'status-unhealthy',
  unknown: 'status-unknown',
  neutral: 'status-neutral',
}

/**
 * Exact API-group match for a resource's `apiVersion` ("group/version").
 *
 * Used for the `clusters` and `backups` plurals, where several operators ship
 * the same kind and a wrong guess fabricates a status. A substring test is not
 * a group guard — `extension.postgresql.cnpg.io/v1` contains `postgresql.cnpg.io`
 * — and these are exactly the plurals where that would misfire.
 */
export function isApiGroup(apiVersion: unknown, group: string): boolean {
  if (typeof apiVersion !== 'string') return false
  const slash = apiVersion.lastIndexOf('/')
  // A core-group resource ("v1") has no slash and belongs to no CRD group.
  return slash > 0 && apiVersion.slice(0, slash) === group
}

export function formatDuration(ms: number, detailed: boolean = false): string {
  const seconds = Math.floor(ms / 1000)
  const minutes = Math.floor(seconds / 60)
  const hours = Math.floor(minutes / 60)
  const days = Math.floor(hours / 24)

  if (detailed) {
    if (days > 0) return `${days}d ${hours % 24}h`
    if (hours > 0) return `${hours}h ${minutes % 60}m`
    if (minutes > 0) return `${minutes}m ${seconds % 60}s`
    return `${seconds}s`
  }

  if (days > 0) return `${days}d`
  if (hours > 0) return `${hours}h`
  if (minutes > 0) return `${minutes}m`
  if (seconds > 0) return `${seconds}s`
  return '<1s'
}

// Serialize column filters to URL param format. Columns listed in `excludes`
// emit the explicit "exclude" operator; all others keep the backwards-compatible
// two-part shape. Keys and values are both URI-encoded so a colon inside a
// custom-column key (e.g. "label:tier") or a comma inside a value (e.g.
// "Ready,SchedulingDisabled") survives the round-trip.
export function serializeColumnFilters(
  filters: Record<string, string[]>,
  excludes?: Record<string, boolean>,
): string {
  return Object.entries(filters)
    .filter(([, v]) => v.length > 0)
    .map(([k, vals]) => {
      const op = excludes?.[k] ? 'exclude:' : ''
      return `${encodeURIComponent(k)}:${op}${vals.map(v => encodeURIComponent(v)).join(',')}`
    })
    .join('|')
}

// Split a single "col[:operator]:values" pair into its decoded key, values, and
// whether the explicit exclude operator was present. The first literal colon
// delimits key from the rest (keys are encoded, so their own colons don't
// count); an optional leading "include"/"exclude" token in the remainder is the
// operator. Any other leading token is treated as a value (two-part form), so a
// value literally named "exclude" without a following colon round-trips.
function parseColumnFilterPair(
  pair: string,
): { key: string; values: string[]; exclude: boolean } | null {
  const colonIdx = pair.indexOf(':')
  if (colonIdx <= 0) return null
  const rawKey = pair.slice(0, colonIdx).trim()
  let rest = pair.slice(colonIdx + 1).trim()
  let key: string
  try { key = decodeURIComponent(rawKey) } catch { key = rawKey }
  if (!key) return null
  // Guard against prototype-pollution: the key becomes an object property name
  // downstream, and it comes straight from the URL. Reject the well-known
  // dangerous names so a crafted `filters` param can't touch the prototype.
  if (key === '__proto__' || key === 'prototype' || key === 'constructor') return null

  let exclude = false
  const opIdx = rest.indexOf(':')
  if (opIdx >= 0) {
    const op = rest.slice(0, opIdx).trim().toLowerCase()
    if (op === 'exclude' || op === 'include') {
      exclude = op === 'exclude'
      rest = rest.slice(opIdx + 1).trim()
    }
  }
  if (!rest) return null
  const values = rest.split(',').map(v => {
    try { return decodeURIComponent(v.trim()) } catch { return v.trim() }
  }).filter(Boolean)
  if (!values.length) return null
  return { key, values, exclude }
}

// Parse column filters from URL `filters` param. Each column is either
// "col:val1,val2" (implicit include) or "col:exclude:val1,val2" (explicit
// operator). `|` separates columns, `,` separates values within a column.
// Keys and values are URI-encoded so their own delimiters survive; the operator,
// when present, is the literal token "include" or "exclude".
export function parseColumnFilters(filtersParam: string | null): Record<string, string[]> {
  // Prototype-less accumulator: the keys come from the URL, so a plain object
  // would expose Object.prototype as a write target (js/remote-property-injection).
  const filters: Record<string, string[]> = Object.create(null)
  if (!filtersParam) return filters
  for (const pair of filtersParam.split('|')) {
    const parsed = parseColumnFilterPair(pair)
    // Guard the dynamic write: the key comes from the URL, so reject the
    // prototype-polluting names right at the assignment (js/remote-property-injection).
    if (parsed && parsed.key !== '__proto__' && parsed.key !== 'prototype' && parsed.key !== 'constructor') {
      filters[parsed.key] = parsed.values
    }
  }
  return filters
}

// Which columns are in exclude mode (show non-matching rows). Read from the same
// `filters` param so the operator can't drift out of sync with the values it
// negates — a lone exclude operator with no values is structurally impossible.
export function parseColumnFilterExcludes(filtersParam: string | null): Record<string, boolean> {
  // Prototype-less accumulator: see parseColumnFilters (js/remote-property-injection).
  const excludes: Record<string, boolean> = Object.create(null)
  if (!filtersParam) return excludes
  for (const pair of filtersParam.split('|')) {
    const parsed = parseColumnFilterPair(pair)
    // Guard the dynamic write against prototype-polluting keys from the URL
    // right at the assignment (js/remote-property-injection).
    if (
      parsed && parsed.values.length &&
      parsed.key !== '__proto__' && parsed.key !== 'prototype' && parsed.key !== 'constructor'
    ) {
      // Values are last-write-wins per key in parseColumnFilters, so the mode
      // must track the same final segment: a later include overrides an
      // earlier exclude for the same column, otherwise the two disagree.
      if (parsed.exclude) {
        excludes[parsed.key] = true
      } else {
        delete excludes[parsed.key]
      }
    }
  }
  return excludes
}

/** The Resources list's own filter params in the URL (the kind is in the path, `apiGroup` beside it). */
export const RESOURCE_LIST_FILTER_PARAMS = ['search', 'regex', 'filters', 'problems', 'labels', 'ownerKind', 'ownerName', 'showInactive'] as const

/** The per-kind filters in a query string: what a kind switch resets or restores. */
export function kindFiltersFromSearch(search: string | undefined) {
  const params = new URLSearchParams(search ?? '')
  const filtersParam = params.get('filters')
  return {
    columnFilters: parseColumnFilters(filtersParam),
    columnFilterExcludes: parseColumnFilterExcludes(filtersParam),
    problemFilters: params.get('problems')?.split(',').filter(Boolean) || [],
  }
}

/** The `filters` param value. Drops an exclude flag on a column with no active values. */
export function columnFiltersParam(colFilters: Record<string, string[]>, colExcludes: Record<string, boolean>): string {
  const activeExcludes = Object.fromEntries(
    Object.entries(colExcludes).filter(([k, on]) => on && (colFilters[k]?.length ?? 0) > 0)
  )
  return serializeColumnFilters(colFilters, activeExcludes)
}

/** Inverse of kindFiltersFromSearch: the `filters` + `problems` query, '' when none. */
export function kindFiltersToSearch(f: ReturnType<typeof kindFiltersFromSearch>): string {
  const params = new URLSearchParams()
  const filters = columnFiltersParam(f.columnFilters, f.columnFilterExcludes)
  if (filters) params.set('filters', filters)
  if (f.problemFilters.length > 0) params.set('problems', f.problemFilters.join(','))
  return params.toString()
}

export function formatAge(timestamp: string): string {
  return formatCompactAge(timestamp) || '-'
}

const CRON_WEEKDAYS: Record<string, string> = {
  '0': 'Sunday', '1': 'Monday', '2': 'Tuesday', '3': 'Wednesday', '4': 'Thursday', '5': 'Friday', '6': 'Saturday',
  SUN: 'Sunday', MON: 'Monday', TUE: 'Tuesday', WED: 'Wednesday', THU: 'Thursday', FRI: 'Friday', SAT: 'Saturday',
}

export function cronToHuman(cron: string): string {
  if (!cron) return '-'
  const parts = cron.split(' ')
  if (parts.length !== 5) return cron
  const [minute, hour, dayOfMonth, month, dayOfWeek] = parts
  if (minute === '0' && hour === '0' && dayOfMonth === '*' && month === '*' && dayOfWeek === '*') return 'Daily at midnight'
  if (minute === '0' && hour.startsWith('*/') && dayOfMonth === '*' && month === '*' && dayOfWeek === '*') {
    const interval = hour.slice(2)
    return interval === '1' ? 'Every hour' : `Every ${interval} hours`
  }
  if (minute === '0' && hour !== '*' && dayOfMonth === '*' && month === '*' && dayOfWeek === '*') return `Daily at ${hour}:00`
  // Exclude step-minute ("*/N") here so it falls through to the interval branch
  // below — otherwise "*/5 * * * *" rendered as "Every hour at :*/5" instead of
  // "Every 5 minutes". A literal minute like "30" still reads "Every hour at :30".
  if (minute !== '*' && !minute.startsWith('*/') && hour === '*' && dayOfMonth === '*' && month === '*' && dayOfWeek === '*') {
    return `Every hour at :${minute.padStart(2, '0')}`
  }
  if (minute === '*' && hour === '*' && dayOfMonth === '*' && month === '*' && dayOfWeek === '*') return 'Every minute'
  // Only claim a plain "Every N minutes" when nothing else constrains the window;
  // otherwise "*/5 9 * * *" (only at 09:xx) or "*/5 * * * 1-5" (weekdays only)
  // would read as an unconstrained interval. Constrained shapes fall through to
  // the raw cron rather than assert something misleading.
  if (minute.startsWith('*/') && hour === '*' && dayOfMonth === '*' && month === '*' && dayOfWeek === '*') {
    const interval = minute.slice(2)
    return interval === '1' ? 'Every minute' : `Every ${interval} minutes`
  }
  // Weekday phrasing needs a literal hour:minute — a wildcard/step in either field
  // (e.g. "*/5 * * * 1-5") would render "Weekdays at *:*/5", so let it fall to raw.
  if (
    (dayOfWeek === '1-5' || dayOfWeek === 'MON-FRI') &&
    hour !== '*' && !hour.startsWith('*/') &&
    minute !== '*' && !minute.startsWith('*/')
  ) {
    return `Weekdays at ${hour}:${minute.padStart(2, '0')}`
  }
  // A literal time on every day, or on one day of the week. Literal means a
  // plain number: a list or range ("1,13", "9-17") is not one time.
  const literal = (v: string, max: number) => /^\d{1,2}$/.test(v) && Number(v) <= max
  if (literal(minute, 59) && literal(hour, 23) && dayOfMonth === '*' && month === '*') {
    const at = `${hour}:${minute.padStart(2, '0')}`
    if (dayOfWeek === '*') return `Daily at ${at}`
    const day = CRON_WEEKDAYS[dayOfWeek.toUpperCase()]
    if (day) return `Weekly on ${day} at ${at}`
  }
  return cron
}

// Splits on commas and semicolons, except where the next bracket ahead closes:
// scheduler taints and resolved node labels can contain comma-separated values.
// One pass from the end keeps long messages linear.
function splitSchedulerClauses(m: string): string[] {
  const parts: string[] = []
  let end = m.length
  let insideBrackets = false
  for (let i = m.length - 1; i >= 0; i--) {
    const c = m[i]
    if (c === ']' || c === '}') insideBrackets = true
    else if (c === '[' || c === '{') insideBrackets = false
    else if ((c === ',' || c === ';') && !insideBrackets) {
      parts.push(m.slice(i + 1, end))
      end = i
    }
  }
  parts.push(m.slice(0, end))
  return parts.reverse()
}

/**
 * Condense a kube-scheduler verdict (the PodScheduled=False / FailedScheduling
 * message) for display: drop the "0/N nodes are available:" prefix and the
 * "preemption: …" tail, keeping the per-predicate clause list — which already
 * names untolerated taints, insufficient resources, and affinity/selector
 * misses. Presentation-only; the backend `scheduling` issue source does the
 * structured decomposition + node-label resolution (e.g. naming arm64).
 */
export function summarizeSchedulerMessage(message?: string, options: { plain?: boolean } = {}): string {
  if (!message) return ''
  let m = message.split('. preemption:')[0].split(' preemption:')[0].trim()
  if (options.plain) {
    m = m.replace(/^(?:Pod cannot be scheduled:\s*)?(?:Unschedulable:\s*)?(?:0\/\d+ nodes are available:\s*)?/i, '')
    // Schedulers with dynamic resource allocation append this after the node reasons.
    m = m.replace(/no new claims to deallocate,?/i, '').trim()
  } else {
    const colon = m.indexOf(':')
    if (colon >= 0) m = m.slice(colon + 1).trim()
  }
  m = m.replace(/\.\s*$/, '').trim()
  if (!options.plain) return m
  const total = /0\/(\d+) nodes (?:are )?available/.exec(message)?.[1]
  const causes: [RegExp, string][] = [
    [/^(\d+) (?:Too many pods|(?:node\(s\) )?insufficient pods)(?: \(0\/\d+ nodes available\))?$/i, 'have reached their Pod limit'],
    [/^(\d+) (?:node\(s\) )?Insufficient cpu(?: \(0\/\d+ nodes available\))?$/i, 'do not have enough CPU'],
    [/^(\d+) (?:node\(s\) )?Insufficient memory(?: \(0\/\d+ nodes available\))?$/i, 'do not have enough memory'],
    [/^(\d+) node\(s\) (?:didn.t match Pod.s node affinity\/selector|node affinity\/selector mismatch)(?: \(0\/\d+ nodes available\))?$/i, 'do not match the Pod’s node affinity or selector'],
    [/^(\d+) node\(s\) (?:had )?untolerated taint(?:\(s\))?(?: \{[^}]*\}| [^\s]+)?(?: \(0\/\d+ nodes available\))?$/i, 'have taints the Pod does not tolerate'],
    [/^(\d+) node\(s\) (?:(?:had )?volume node[- ]affinity conflict|didn.t match PersistentVolume.s node affinity)(?: \(0\/\d+ nodes available\))?$/i, 'do not match the volume’s node affinity'],
  ]
  return splitSchedulerClauses(m).filter((part) => part.trim()).map((part) => {
    const clause = part.trim()
    for (const [pattern, cause] of causes) {
      const count = pattern.exec(clause)?.[1]
      if (count) return `${count === '1' ? '1 node' : count === total && count === '2' ? 'both nodes' : count === total ? 'all nodes' : `${count} nodes`} ${count === '1' ? cause.replace(/^have /, 'has ').replace(/^do /, 'does ') : cause}`
    }
    if (/^(?:pod has )?unbound (?:immediate )?PersistentVolumeClaims?(?:\s*\(0\/\d+ nodes available\))?$/i.test(clause)) return 'a required volume claim is not bound'
    return clause
  }).join('; ')
}
