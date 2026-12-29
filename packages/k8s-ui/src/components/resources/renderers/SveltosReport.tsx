import { DiffLine } from '../../shared/UnifiedDiff'
import { Badge } from '../../ui/Badge'
import { Disclosure } from '../../ui/Disclosure'
import { dryRun, hasDiff, type ReportEntry } from '../resource-utils-sveltos'

export function secretDiff(message: string) {
  return message.split('\n').flatMap(line => {
    const key = /^[+-]  [a-zA-Z0-9_.-]+:/.exec(line)
    return key ? [key[0] + ' …'] : []
  })
}

function ReportDiff({ message, secret }: { message: string; secret: boolean }) {
  const lines = secret ? secretDiff(message) : message.split('\n')
  return <div className="mt-1 max-h-80 overflow-auto rounded-md border border-theme-border bg-theme-well p-2 font-mono text-xs">
    {lines.length ? lines.map((line, i) => <DiffLine key={i} line={line} />) : 'Secret changes hidden'}
  </div>
}

function rowKey({ resource, releaseNamespace, chartName, action }: ReportEntry) {
  return [resource?.group, resource?.kind, resource?.namespace, resource?.name, releaseNamespace, chartName, action].join('/')
}

export function ReportAction({ row }: { row: ReportEntry }) {
  const { action, resource, releaseNamespace, chartName, chartVersion } = row
  const severity = action === 'Error' ? 'error' : action === 'Conflict' ? 'warning' : action === 'Delete' ? 'alert' : 'neutral'
  return <div className="flex flex-wrap items-center gap-2">
    <Badge severity={severity}>{action || 'Unknown'}</Badge>
    <span className="break-all font-medium">{resource
      ? [resource.kind, [resource.namespace, resource.name].filter(Boolean).join('/')].join(' ')
      : ['Helm release', [releaseNamespace, chartName].filter(Boolean).join('/'), chartVersion].filter(Boolean).join(' ')}</span>
  </div>
}

function PlanRow({ row, initial }: { row: ReportEntry; initial: boolean }) {
  const { action, message, resource } = row
  const secret = resource?.kind === 'Secret' && !resource.group
  const values = action === 'Update Values'
  return <div className="space-y-1 py-2 text-sm">
    <ReportAction row={row} />
    {message && hasDiff(row) ? <Disclosure mountLazily defaultOpen={initial && !values}
      summary={values ? 'Show Helm diff · may contain Secret values' : secret ? 'Changed keys · values hidden' : 'Diff'}>
      <ReportDiff message={message} secret={secret} />
    </Disclosure> : message && (!resource || action !== 'No Action') && <p className="whitespace-pre-wrap break-words">
      {secret ? 'Secret details hidden' : message}
    </p>}
  </div>
}

export function ReportRows({ data }: { data: any }) {
  const { groups, diffs, priority } = dryRun(data)
  if (!groups.length) return <p className="text-sm">Sveltos may still be evaluating this cluster or have nothing to report.</p>
  return <>
    <p className="text-sm">This dry run shows what Sveltos would change on the target cluster. Nothing was applied.</p>
    {groups.map(([source, items]) => {
      const unchanged = items.filter(row => row.action === 'No Action')
      const changes = items.filter(row => row.action !== 'No Action').sort((a, b) => priority(a.action) - priority(b.action))
      return <div key={source} className="min-w-0 divide-y divide-theme-border">
        {groups.length > 1 && <h4 className="pb-1.5 pt-3 text-sm font-medium">{source}</h4>}
        {changes.map(row => <PlanRow key={rowKey(row)} row={row} initial={diffs <= 3} />)}
        {!!unchanged.length && <Disclosure className="py-2" summaryClassName="text-sm text-theme-text-secondary"
          summary={`${unchanged.length} unchanged`} mountLazily>
          {unchanged.map(row => <PlanRow key={rowKey(row)} row={row} initial={false} />)}
        </Disclosure>}
      </div>
    })}
  </>
}
