import type { ResourceListResponse } from '../../../types/resource-coverage'
import type { ExtraColumn } from '../ResourcesView'
import { Badge } from '../../ui/Badge'
import { TruncatedText } from '../../ui/TruncatedText'
import { dryRun, getSveltosColumnValue } from '../resource-utils-sveltos'

export function SveltosCell({ resource, column }: { resource: any; column: string }) {
  if (column === 'sveltosResult') {
    const { result, severity, compact } = dryRun(resource)
    return <Badge severity={severity}><TruncatedText text={compact} tooltip={compact !== result ? result : undefined} /></Badge>
  }
  const value = getSveltosColumnValue(resource, column) ?? '-'
  if (column === 'sveltosFeatures' && value !== '-') {
    const severity = value.includes(': Failed') ? 'error'
      : value.includes(': Blocked') ? 'warning'
      : value.includes(': Dry run') ? 'info' : 'neutral'
    return <Badge severity={severity}><TruncatedText text={value} /></Badge>
  }
  return <TruncatedText text={value} className={value === '-' ? 'text-sm text-theme-text-tertiary' : 'text-sm text-theme-text-secondary'} />
}

export function classifierColumns(counts: ResourceListResponse<unknown>['sveltosClassifications']): ExtraColumn[] {
  if (!counts) return []
  type Row = { metadata: { uid: string } }
  const count = (resource: Row) => counts[resource.metadata.uid]
  return (['matched', 'problems'] as const).map(field => {
    const failed = (resource: Row) => field === 'problems' && count(resource)?.failed
    const value = (resource: Row) => {
      const row = count(resource)
      if (!row) return '–'
      return row.incomplete ? `${row[field]} in view` : String(row[field])
    }
    return {
      key: field === 'matched' ? 'sveltosMatches' : 'sveltosProblems',
      label: field === 'matched' ? 'Matches' : 'Needs attention',
      tooltip: field === 'matched' ? 'Matching clusters. Counts in view cover only readable results.' : 'Counts affected clusters. Failed means the classifier itself failed. Matches may be stale.',
      width: 'w-40', sizing: 'fit', sortable: true,
      render: resource => <span className="text-sm tabular-nums">
        {failed(resource) && <><Badge severity="error">Failed</Badge>{' '}</>}{value(resource)}
      </span>,
      getSortValue: resource => (failed(resource) ? 1e9 : 0) + (count(resource)?.[field] ?? -1),
      getFilterValue: resource => failed(resource) ? `Failed · ${value(resource)}` : value(resource),
    }
  })
}
