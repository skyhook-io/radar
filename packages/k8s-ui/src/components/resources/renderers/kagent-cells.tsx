import { clsx } from 'clsx'
import { Tooltip } from '../../ui/Tooltip'
import { getKagentColumnValue, getKagentAgentRevisions, getKagentStatus } from '../resource-utils-kagent'

function Empty() {
  return <span className="text-sm text-theme-text-tertiary">-</span>
}

function TextCell({ value, mono, title }: { value: string | number | undefined; mono?: boolean; title?: string }) {
  if (value === undefined || value === '' || value === '-') return <Empty />
  return (
    <Tooltip content={title ?? String(value)}>
      <span className={clsx('text-sm text-theme-text-secondary truncate block', mono && 'font-mono text-xs')}>{value}</span>
    </Tooltip>
  )
}

export function KagentCell({ resource, column }: { resource: any; column: string }) {
  switch (column) {
    case 'status': {
      const status = getKagentStatus(resource)
      if (!status) return <Empty />
      const badge = <span className={clsx('badge', status.color)}>{status.text}</span>
      return status.message ? <Tooltip content={status.message}>{badge}</Tooltip> : badge
    }
    case 'kagentRevision':
      return <TextCell value={getKagentColumnValue(resource, column)} mono title={getKagentAgentRevisions(resource).latestSuccessful} />
    default:
      return <TextCell value={getKagentColumnValue(resource, column)} />
  }
}
