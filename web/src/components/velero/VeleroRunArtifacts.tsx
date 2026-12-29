import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { Download } from 'lucide-react'
import { Badge, RadarUpgradeAction, Tooltip, pluralize, getRadarUpgradeRequirement, radarUpgradeDetail, radarUpgradeHeadline } from '@skyhook-io/k8s-ui'
import { triggerBlobDownload } from '@skyhook-io/k8s-ui/utils/download'
import { useRadarFeature } from '../../api/client'
import { fetchVeleroRunLogFile, useVeleroRunContents, useVeleroRunLog, veleroRunLogFilename, type VeleroLogLevel } from '../../api/velero'
import { useDesktopBlobDownload } from '../../hooks/useDesktopDownload'
import { useToast } from '../ui/Toast'
import { Notice, SectionTable, Segments } from '../workspace/layout'

type RunProps = { kind: 'backups' | 'restores'; namespace: string; name: string }
const actions = ['failed', 'warned', 'created', 'updated', 'skipped'] as const
// warned is a "failed" entry of a restore that settled with no errors
// (classified by the server).
const actionLabels: Record<string, string> = { failed: 'Failed', warned: 'With warnings', created: 'Created', updated: 'Updated', skipped: 'Skipped' }
const actionSeverity = (action: string) => action === 'failed' ? 'error' : action === 'warned' ? 'warning' : 'neutral'
const levels: VeleroLogLevel[] = ['error', 'warning', 'info', 'debug', 'other']
const inputClass = 'rounded-lg border border-theme-border bg-theme-elevated px-3 py-1.5 text-sm text-theme-text-primary'

export function ArtifactError({ error, retry, hasData, label = 'Velero run contents and log' }: { error: Error; retry: () => void; hasData: boolean; label?: string }) {
  const upgrade = getRadarUpgradeRequirement(error)
  return <Notice>{hasData && <div>The last refresh failed; the previous result is shown below.</div>}{upgrade ? <>{radarUpgradeHeadline(label)}<div>{radarUpgradeDetail(upgrade)}</div><RadarUpgradeAction requirement={upgrade} /></> : <>{error.message} <button type="button" className="btn-secondary px-2 py-1" onClick={retry}>Retry</button></>}</Notice>
}

export function VeleroRunContents({ kind, namespace, name }: RunProps) {
  const [text, setText] = useState('')
  const [q, setQuery] = useState('')
  const [action, setAction] = useState('')
  const [selectedNamespace, setNamespace] = useState('')
  const query = useVeleroRunContents(kind, namespace, name, { q, action, namespace: selectedNamespace })
  const data = query.data
  return <div className="space-y-3 p-4">
    <form className="flex flex-wrap items-center gap-2" onSubmit={(e) => { e.preventDefault(); setQuery(text) }}>
      <input aria-label="Filter contents" placeholder="Kind, namespace or name" className={`${inputClass} w-64 max-w-full`} value={text} onChange={(e) => setText(e.target.value)} />
      <button type="submit" className="btn-secondary px-3 py-1.5 text-sm">Search</button>
      <select aria-label="Contents namespace" className={inputClass} value={selectedNamespace} onChange={(e) => setNamespace(e.target.value)}>
        <option value="">All namespaces</option>
        {(data?.namespaces ?? (selectedNamespace ? [selectedNamespace] : [])).map((ns) => <option key={ns} value={ns}>{ns}</option>)}
      </select>
    </form>
    {kind === 'restores' && <Segments label="Restore action" value={action} onChange={setAction} options={[
      { id: '', label: 'All actions', count: data?.total },
      ...actions.filter((id) => id !== 'warned' || (data?.actions[id] ?? 0) > 0 || action === id).map((id) => ({ id, label: actionLabels[id], count: data ? data.actions[id] ?? 0 : undefined })),
    ]} />}
    {query.error && <ArtifactError error={query.error} hasData={!!data} retry={() => void query.refetch()} />}
    {query.isPending && <p className="text-sm text-theme-text-secondary">Loading contents…</p>}
    {data && <>
      <p className="text-sm text-theme-text-secondary">{pluralize(data.total, 'item')} · {pluralize(data.namespaces.length, 'namespace')} · {pluralize(data.matched, 'matching item')}</p>
      {kind === 'restores' && ((data.actions.failed ?? 0) > 0 || (data.actions.warned ?? 0) > 0) && <p className="text-xs text-theme-text-secondary">
        Velero records an item as failed when any warning or error was reported for it. {(data.actions.warned ?? 0) > 0 ? 'This restore finished with no errors, so those items read With warnings. ' : ''}These counts are items; the restore’s warning count is Velero’s messages, and the Log counts log lines, so the three can differ.
      </p>}
      {data.truncated && <Notice>Showing the first 5,000 matching items. Counts and filters cover the whole file.</Notice>}
      {data.matched === 0 && <Notice>{data.total === 0 ? 'Velero recorded no items in this run.' : 'No contents match these filters.'}</Notice>}
      {data.groups.filter((g) => g.matched > 0).map((group) => <SectionTable
        key={group.kind}
        title={group.kind}
        subtitle={`${group.count} total · ${group.matched} matching`}
        minWidth={480}
        columns={[
          { header: 'Namespace', width: '180px', cell: (item) => item.namespace || 'Cluster-scoped' },
          { header: 'Name', cell: (item) => <span className="font-mono text-xs break-all">{item.name}</span> },
          ...(kind === 'restores' ? [{ header: 'Action', width: '140px', cell: (item: (typeof group.items)[number]) => item.action ? <Badge severity={actionSeverity(item.action)}>{actionLabels[item.action] ?? item.action}</Badge> : 'Not recorded' }] : []),
        ]}
        rows={group.items}
        rowKey={(item) => `${item.namespace}/${item.name}/${item.action ?? ''}`}
        empty="Matching items omitted by the row limit. Narrow the filters to see them."
      />)}
    </>}
  </div>
}

export function VeleroRunLog({ kind, namespace, name }: RunProps) {
  const [text, setText] = useState('')
  const [q, setQuery] = useState('')
  // Until the user picks levels, the server chooses (levels=auto): a run with
  // errors or warnings opens on them, a clean run on every level, in one
  // download.
  const [chosen, setSelected] = useState<string | null>(null)
  const [wrap, setWrap] = useState(true)
  const requested = chosen === null ? 'auto' : chosen === 'all' ? levels.join(',') : chosen === 'problems' ? 'error,warning' : chosen
  const query = useVeleroRunLog(kind, namespace, name, requested, q)
  const data = query.data
  const selected = chosen ?? (data?.levels.includes('info') ? 'all' : 'problems')
  const count = (level: VeleroLogLevel) => data ? `${data.partial ? '≥' : ''}${data.counts[level]}` : undefined
  const { support, guard } = useRadarFeature('veleroLogDownload')
  const desktopDownload = useDesktopBlobDownload()
  const { showSuccess } = useToast()
  const download = useMutation({
    // A paused request would run after the browser is back online, maybe on
    // another cluster. The file is saved here, not returned, because a
    // mutation's result stays in memory after the tab closes.
    networkMode: 'always',
    mutationFn: () => guard(async () => {
      const filename = veleroRunLogFilename(kind, name)
      triggerBlobDownload(await fetchVeleroRunLogFile(kind, namespace, name), filename, desktopDownload)
      if (!desktopDownload) showSuccess('Log download started', `Saving ${filename}. Check your browser Downloads.`)
    }),
    meta: { errorMessage: 'Could not download the log' },
  })
  // Every filter is its own request, so this remembers that the log has lines
  // rather than hiding the button while the next filter loads.
  const [hasLines, setHasLines] = useState(false)
  if (!hasLines && data && (data.partial || levels.some((level) => data.counts[level] > 0))) setHasLines(true)
  const downloadable = support === 'supported' && hasLines
  return <div className="space-y-3 p-4">
    <div className="flex flex-wrap items-center gap-2">
      <Segments label="Log levels" value={selected} onChange={setSelected} options={[
        { id: 'problems', label: 'Errors + warnings' },
        ...levels.map((id) => ({ id, label: id[0].toUpperCase() + id.slice(1), count: count(id) })),
      ]} />
      <button type="button" aria-pressed={selected === 'all'} className="btn-secondary px-3 py-1.5 text-sm" onClick={() => setSelected('all')}>Show all levels</button>
    </div>
    <form className="flex flex-wrap items-center gap-3" onSubmit={(e) => { e.preventDefault(); setQuery(text) }}>
      <input aria-label="Search log" placeholder="Search log text" className={inputClass} value={text} onChange={(e) => setText(e.target.value)} />
      <button type="submit" className="btn-secondary px-3 py-1.5 text-sm">Search</button>
      <label className="flex items-center gap-2 text-sm text-theme-text-secondary"><input type="checkbox" checked={wrap} onChange={(e) => setWrap(e.target.checked)} />Wrap lines</label>
      {downloadable && <Tooltip content="Saves the log without this tab’s filters or line limit. It hides the same secrets as this tab.">
        <button type="button" disabled={download.isPending} className="btn-secondary inline-flex items-center gap-1.5 px-3 py-1.5 text-sm" onClick={() => download.mutate()}>
          <Download aria-hidden="true" className="h-4 w-4" />{download.isPending ? 'Downloading…' : 'Download log'}
        </button>
      </Tooltip>}
    </form>
    {query.error && <ArtifactError error={query.error} hasData={!!data} retry={() => void query.refetch()} />}
    {query.isPending && <p className="text-sm text-theme-text-secondary">Loading log…</p>}
    {data?.partial && <Notice>Counts and search cover the first {(data.decodedBytes / (1 << 20)).toFixed(2)} MiB of decoded log ({data.limit}). Later lines were not read.{downloadable && (data.limit === '64 KiB line limit' ? ' Download log continues past this point, unless a line is over 1 MiB.' : ' Download log stops at the same point.')}</Notice>}
    {kind === 'restores' && <p className="text-xs text-theme-text-secondary">Velero stores a restore’s log when its main pass ends. Failures it records after that, such as failed post-restore hooks, are in the Overview’s messages, not here.</p>}
    {data?.truncated && <Notice>Showing the first {pluralize(data.lines.length, 'matching line')}. Counts and search cover {data.partial ? 'the decoded prefix' : 'the whole log'}.{downloadable && !data.partial && ' Download log saves every line.'}</Notice>}
    {data && <SectionTable
      title="Run log"
      subtitle={`${data.matched} matching lines`}
      minWidth={480}
      columns={[
        { header: 'Line', width: '70px', cell: (line) => line.number },
        { header: 'Level', width: '100px', cell: (line) => <Badge severity={line.level === 'error' ? 'error' : line.level === 'warning' ? 'warning' : 'neutral'}>{line.level}</Badge> },
        { header: 'Text', cell: (line) => <div className={wrap ? 'font-mono text-xs whitespace-pre-wrap [overflow-wrap:anywhere]' : 'overflow-x-auto font-mono text-xs whitespace-pre'}>{line.text}</div> },
      ]}
      rows={data.lines}
      rowKey={(line) => String(line.number)}
      empty={data.partial ? 'No matching log lines in the decoded prefix.' : 'No matching log lines. Try another level or search.'}
    />}
  </div>
}
