import { useState, type ReactNode } from 'react'
import { AlertTriangle, Hand } from 'lucide-react'
import type { GitOpsOutsideChange, GitOpsOutsideChanges, GitOpsOutsideOutcome, GitOpsOutsideRef } from '../../../types/gitops-outside'
import { formatRelativeAgeTime } from '../../../utils/format'
import { Collapse, CollapseChevron, useDisclosure } from '../../ui/Collapse'
import { PaneLoader } from '../../ui/PaneLoader'
import { Tooltip } from '../../ui/Tooltip'
import { AlertBanner } from '../../ui/drawer-components'

// What the root's policy says Flux does about a hand edit. Present tense and
// never a promise: drift detection can change, and unknown reads as unknown.
export function outsideOutcomeText(code: GitOpsOutsideOutcome): string {
  switch (code) {
    case 'reverted':
      return "Flux reverts this on its next run only if the chart sets this field; if it's still here after a run, it stays"
    case 'reported':
      return 'Flux reports this drift and leaves it'
    case 'stays':
      return 'Stays until a Helm upgrade or rollback, which resets it if the chart sets this field'
    case 'may-overwrite':
      return 'Flux may overwrite this on its next run'
    case 'ignored':
      return "Ignored by this release's drift rules"
    case 'excluded':
      return 'This object is excluded from drift detection; a Helm upgrade or rollback resets this field if the chart sets it'
    case 'opted-out':
      return 'This object opts out of Flux reconciliation'
    case 'unconfirmed':
      return "Flux may overwrite this on its next run: this object's IfNotPresent annotation protects it only if the source sets it, which Radar can't confirm"
    case 'suspended':
      return 'Flux is suspended and changes nothing until it resumes'
  }
  return "Radar can't tell what Flux does with this field"
}

// The root's policy leaves these fields to the person, so they aren't a warning.
const INTENTIONAL_OUTCOMES = new Set<GitOpsOutsideOutcome>(['ignored', 'opted-out', 'suspended'])

export function outsideChangeNeedsAttention(change: GitOpsOutsideChange): boolean {
  return !change.harmless && !INTENTIONAL_OUTCOMES.has(change.outcome)
}

export interface OutsideChangesCounts {
  count?: number
  attention?: number
  lowerBound?: boolean
}

// A scan that checked nothing has no count; a partial scan's counts are lower bounds.
// Secrets are never part of the scan, which the tab says, so they don't make it partial.
export function outsideChangesCounts(data?: GitOpsOutsideChanges): OutsideChangesCounts {
  if (!data || !data.coverage.listed || data.coverage.remote || data.coverage.noInventory) return {}
  const c = data.coverage
  return {
    count: data.count,
    attention: data.objects.filter((o) => o.changes.some(outsideChangeNeedsAttention)).length,
    lowerBound: !!(c.truncated || c.denied?.length || c.failed?.length || c.unlisted?.length || c.unlistedMore || c.labelScan
      || c.notChecked?.length || c.hiddenMembers || c.outsidePin?.length),
  }
}

export function GitOpsOutsideChangesView({
  data,
  error,
  loading,
  onOpenResource,
}: {
  data?: GitOpsOutsideChanges
  error?: Error | null
  loading?: boolean
  onOpenResource?: (ref: { group?: string; kind: string; namespace?: string; name: string }) => void
}) {
  if (loading && !data) return <PaneLoader label="Reading field managers…" />
  if (error && !data) return <AlertBanner variant="error" title="Couldn't read changes made outside Flux" message={error.message} className="m-4" />
  if (!data) return null

  const coverageNotes = outsideCoverageNotes(data)
  return (
    <div className="min-h-0 flex-1 overflow-auto px-4 py-3 text-sm">
      {error && <AlertBanner variant="warning" title="Couldn't refresh: this is the last list Radar read" message={error.message} className="mb-3" />}
      {data.driftEvents.length > 0 && (
        <div className="mb-3 rounded-md border border-theme-border bg-theme-surface px-3 py-2">
          <div className="mb-1 flex items-center gap-1.5 text-xs font-medium text-theme-text-primary">
            <AlertTriangle className="h-3.5 w-3.5 text-theme-text-tertiary" />
            Flux reported drift
          </div>
          <ul className="space-y-0.5 text-xs text-theme-text-secondary">
            {data.driftEvents.map((ev, i) => (
              <li key={i}>
                <span className="text-theme-text-tertiary">{formatRelativeAgeTime(ev.lastTimestamp)}</span> {ev.message}
              </li>
            ))}
          </ul>
        </div>
      )}

      {data.objects.length === 0 ? (
        <div className="flex items-center gap-2 py-4 text-theme-text-tertiary">
          <Hand className="h-4 w-4" />
          <span>{data.coverage.listed ? 'Radar found no hand edits in the objects it checked.' : 'Radar checked no objects.'}</span>
        </div>
      ) : (
        <table className="w-full table-fixed border-collapse text-xs">
          <thead>
            <tr className="border-b border-theme-border text-left text-theme-text-tertiary">
              <th className="w-1/5 py-1.5 pr-3 font-medium">Object</th>
              <th className="w-1/4 py-1.5 pr-3 font-medium">Field</th>
              <th className="w-1/6 py-1.5 pr-3 font-medium">Written by</th>
              <th className="py-1.5 font-medium">What Flux does</th>
            </tr>
          </thead>
          <tbody>
            {data.objects.flatMap((obj) =>
              obj.changes.map((change, i) => (
                <tr key={`${refKey(obj.ref)}-${change.manager}-${i}`} className="border-b border-theme-border/60 align-top">
                  <td className="py-1.5 pr-3">
                    {i === 0 && <ObjectLink objRef={obj.ref} onOpen={onOpenResource} />}
                  </td>
                  <td className="py-1.5 pr-3 font-mono text-theme-text-primary">
                    {change.paths.map((path) => {
                      const value = change.values?.[path]
                      return (
                        <Tooltip key={path} content={value !== undefined ? `${path} = ${value}` : path} delay={400} wrapperClassName="block max-w-full">
                          <div className="flex min-w-0">
                            <span className="truncate">{path}</span>
                            {value !== undefined && <span className="min-w-0 whitespace-pre-wrap break-all text-theme-text-secondary"> = {value}</span>}
                          </div>
                        </Tooltip>
                      )
                    })}
                    {change.morePaths > 0 && <div className="text-theme-text-tertiary">+{change.morePaths} more</div>}
                  </td>
                  <td className="py-1.5 pr-3 text-theme-text-secondary">
                    <Tooltip content={`Field manager ${change.manager} (${change.operation})`} delay={300}>
                      <span>{change.tool}</span>
                    </Tooltip>
                    {change.time && (
                      <div className="text-theme-text-tertiary">
                        <Tooltip content={`When ${change.tool} last wrote to this object, not necessarily to this field`} delay={300}>
                          <span>{formatRelativeAgeTime(change.time)}</span>
                        </Tooltip>
                      </div>
                    )}
                  </td>
                  <td className="py-1.5 text-theme-text-secondary">{outsideOutcomeText(change.outcome)}</td>
                </tr>
              )),
            )}
          </tbody>
        </table>
      )}

      {data.harmless.length > 0 && (
        <Fold title={`Actions that change no desired state (${data.harmless.reduce((n, h) => n + h.count, 0)})`}>
          {data.harmless.map((h) => (
            <div key={h.tool}>{h.tool} · {h.count} {h.count === 1 ? 'object' : 'objects'}</div>
          ))}
        </Fold>
      )}
      {data.otherWriters.length > 0 && (
        <Fold title={`Other controllers and tools (${data.otherWriters.length})`}>
          <p className="mb-1 text-theme-text-tertiary">Not counted as edits: controllers, operators and the Helm CLI (often the install from before Flux adopted the release).</p>
          {data.otherWriters.map((o) => (
            <div key={o.manager}>{o.manager} · {o.objects} {o.objects === 1 ? 'object' : 'objects'}</div>
          ))}
        </Fold>
      )}
      {coverageNotes.length > 0 && (
        <AlertBanner variant="warning" title="This list may be incomplete" items={coverageNotes} className="mt-3" />
      )}
    </div>
  )
}

// A cluster-scoped kind has no namespace.
function deniedList(lists: { resource: string; namespace: string }[]): string {
  return lists.map((d) => (d.namespace ? `${d.resource} in ${d.namespace}` : d.resource)).join(', ')
}

function outsideCoverageNotes(data: GitOpsOutsideChanges): string[] {
  const c = data.coverage
  const notes: string[] = []
  if (c.truncated) notes.push(`Radar reached its scan limit after ${c.listed} ${c.listed === 1 ? 'object' : 'objects'}; the list is incomplete.`)
  const byRadar = c.denied?.filter((d) => d.by === 'radar') ?? []
  const byUser = c.denied?.filter((d) => d.by !== 'radar') ?? []
  if (byUser.length) notes.push(`You can't list ${deniedList(byUser)}.`)
  if (byRadar.length) notes.push(`Radar's Kubernetes identity can't list ${deniedList(byRadar)}.`)
  if (c.failed?.length) notes.push(`Radar couldn't list ${deniedList(c.failed)}.`)
  if (c.hiddenMembers) notes.push("Access rules hide some of the objects this root manages, so they weren't checked.")
  if (c.outsidePin?.length) notes.push(`Not checked, because Radar is pinned to another namespace with --namespace-scope: ${c.outsidePin.join(', ')}.`)
  if (c.remote) notes.push("This root applies to another cluster, whose objects Radar doesn't read.")
  if (c.noInventory) notes.push("Radar can't read an inventory in this Kustomization's status, so it can't tell which objects it applies; Flux records one once an apply succeeds.")
  if (c.labelScan) notes.push("Radar can't read an inventory in this release's status, so it checked common kinds by Flux labels only; Flux records one from version 2.8, at each install or upgrade, so a release installed earlier and not upgraded since has none.")
  if (c.unlisted?.length) {
    const more = c.unlistedMore ? ` and ${c.unlistedMore} more` : ''
    notes.push(`Not checked, because a list by Flux's labels didn't return them (the labels were removed, or the object is gone): ${c.unlisted.map((r) => `${r.kind} ${r.namespace ? `${r.namespace}/` : ''}${r.name}`).join(', ')}${more}.`)
  }
  if (c.notChecked?.length) notes.push(`Not checked: ${c.notChecked.join(', ')}.`)
  if (c.skipped?.includes('secrets')) notes.push('Secrets are never read: listing them would return their data.')
  return notes
}

function refKey(ref: GitOpsOutsideRef): string {
  return `${ref.group}/${ref.kind}/${ref.namespace}/${ref.name}`
}

function ObjectLink({ objRef, onOpen }: { objRef: GitOpsOutsideRef; onOpen?: (ref: { group?: string; kind: string; namespace?: string; name: string }) => void }) {
  const label = (
    <>
      <span className="text-theme-text-tertiary">{objRef.kind}</span> <span className="text-theme-text-primary">{objRef.name}</span>
    </>
  )
  if (!onOpen) return <div className="truncate">{label}</div>
  return (
    <button type="button" className="max-w-full truncate text-left hover:underline" onClick={() => onOpen({ group: objRef.group, kind: objRef.kind, namespace: objRef.namespace, name: objRef.name })}>
      {label}
    </button>
  )
}

function Fold({ title, children }: { title: string; children: ReactNode }) {
  const [open, setOpen] = useState(false)
  const disclosure = useDisclosure(open)
  return (
    <div className="mt-3 rounded-md border border-theme-border">
      <button
        {...disclosure.buttonProps}
        type="button"
        onClick={() => setOpen((o) => !o)}
        className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-theme-text-secondary hover:bg-theme-hover"
      >
        <CollapseChevron open={open} className="h-3.5 w-3.5" />
        {title}
      </button>
      <Collapse open={open} id={disclosure.panelId}>
        <div className="space-y-0.5 px-3 pb-2 text-xs text-theme-text-secondary">{children}</div>
      </Collapse>
    </div>
  )
}
