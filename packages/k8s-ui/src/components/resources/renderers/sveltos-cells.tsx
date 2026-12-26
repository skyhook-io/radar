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
