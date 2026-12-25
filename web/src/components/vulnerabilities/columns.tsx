import { useState } from 'react'
import { clsx } from 'clsx'
import { CalendarX } from 'lucide-react'
import { WithTooltip } from '../ui/Tooltip'
import type { VulnerabilitiesResponse, VulnerabilityView } from '../../api/vulnerabilities'

/** A table column that is off until someone turns it on, from the page's
 *  menu ("Show <label>"). */
export interface OptionalColumn {
  key: string
  label: string
  /** Says what the column holds: the column head's tooltip. */
  tip: string
  /** Track width in the table's grid. */
  track: string
  /** Whether any row of the answer has a value for it. A column with none
   *  (an older Radar, an older Trivy, a report that leaves the field out)
   *  isn't offered or drawn, so it never shows as a column of dashes. */
  hasData: (data: VulnerabilitiesResponse) => boolean
}

// Each view's optional columns, in the order they appear. Every value is also
// in that view's CSV, whatever is shown. An entry with no track isn't a grid
// column of the view's table (Package URL sits in an expanded image).
export const OPTIONAL_COLUMNS: Partial<Record<VulnerabilityView, OptionalColumn[]>> = {
  image: [
    { key: 'image.os', label: 'OS', tip: "The image's OS release, as Trivy reports it.", track: 'minmax(140px,0.8fr)', hasData: (d) => !!d.images?.some((i) => i.os) },
    { key: 'image.scanner', label: 'Scanner', tip: "The scanner and version that wrote the image's newest report.", track: '112px', hasData: (d) => !!d.images?.some((i) => i.scanner) },
    { key: 'image.packageUrl', label: 'Package URL', tip: "The package URL (purl) Trivy reports for each finding, in an expanded image's findings.", track: '', hasData: (d) => !!d.images?.some((i) => i.findings.some((f) => f.packageUrl)) },
  ],
  cve: [
    { key: 'cve.epss', label: 'EPSS', tip: 'EPSS by FIRST: the chance of exploitation activity in the next 30 days, and its percentile among scored CVEs.', track: '64px', hasData: (d) => d.intel?.epss.state === 'ready' && !!d.cves?.some((c) => c.epss) },
    { key: 'cve.published', label: 'Published', tip: "When the CVE was published, from Trivy's database. Not when it was found in this cluster.", track: '92px', hasData: (d) => !!d.cves?.some((c) => c.publishedAt) },
    { key: 'cve.age', label: 'Age', tip: 'Days since the CVE was published, not since it was found in this cluster.', track: '76px', hasData: (d) => !!d.cves?.some((c) => c.publishedAt) },
  ],
  workload: [
    { key: 'workload.owner', label: 'Owner', tip: 'The Helm release, the Sveltos profile, or the Argo CD or Flux app and its repository, that deploys the workload, and its team from the team label on the workload or its namespace. Blank when Radar found none of these, and Not checked when your access kept Radar from looking everywhere. It names the app or profile, not the file that sets the image tag.', track: 'minmax(160px,1fr)', hasData: (d) => !!d.ownership },
  ],
}

const STORAGE_KEY = 'radar-vulnerability-columns'

function readShown(): Set<string> {
  try {
    const parsed: unknown = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? '[]')
    return new Set(Array.isArray(parsed) ? parsed.filter((k): k is string => typeof k === 'string') : [])
  } catch {
    return new Set()
  }
}

/** The optional columns this browser shows, across views; none by default. */
export function useOptionalColumns() {
  const [shown, setShown] = useState(readShown)
  const toggle = (key: string) => {
    const next = new Set(shown)
    if (next.has(key)) next.delete(key)
    else next.add(key)
    setShown(next)
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify([...next]))
    } catch {
      // Private windows and blocked storage: the choice lasts this visit.
    }
  }
  return { shown, toggle }
}

/** The view's optional columns this answer has data for. */
export function availableColumns(view: VulnerabilityView, data: VulnerabilitiesResponse): OptionalColumn[] {
  return (OPTIONAL_COLUMNS[view] ?? []).filter((c) => c.hasData(data))
}

/** The view's optional columns, each with whether it is drawn: on in this
 *  browser, and with data in this answer. */
export function columnsFor(view: VulnerabilityView, shown: ReadonlySet<string>, data: VulnerabilitiesResponse): Record<string, boolean> {
  return Object.fromEntries((OPTIONAL_COLUMNS[view] ?? []).map((c) => [c.key.split('.')[1], shown.has(c.key) && c.hasData(data)]))
}

/** A column head with its tooltip, underlined to show there is one. */
export function OptionalHead({ column, align }: { column?: OptionalColumn; align?: 'right' }) {
  if (!column) return null
  return (
    <WithTooltip tip={column.tip}>
      <span className={clsx('underline decoration-dotted underline-offset-2', align === 'right' && 'text-right')}>{column.label}</span>
    </WithTooltip>
  )
}

export function optionalColumn(view: VulnerabilityView, name: string): OptionalColumn | undefined {
  return OPTIONAL_COLUMNS[view]?.find((c) => c.key === `${view}.${name}`)
}

/** Whole days since a timestamp, never negative. */
export function daysSince(iso: string, now = Date.now()): number | undefined {
  const t = Date.parse(iso)
  return Number.isFinite(t) ? Math.max(0, Math.floor((now - t) / 86_400_000)) : undefined
}

/** A timestamp's calendar date, as YYYY-MM-DD in UTC. */
export function isoDate(iso: string): string {
  const t = Date.parse(iso)
  return Number.isFinite(t) ? new Date(t).toISOString().slice(0, 10) : iso
}

/**
 * An image's OS as quiet text, "debian 10.9 · end of life", the end-of-life
 * part only when Trivy says so. lead puts a separator before it, for the
 * image name's line.
 */
export function OsLabel({ os, endOfLife, lead = false, className }: { os?: string; endOfLife?: boolean; lead?: boolean; className?: string }) {
  if (!os && !endOfLife) return null
  return (
    <span className={clsx('flex min-w-0 items-baseline gap-1.5 whitespace-nowrap text-xs text-theme-text-tertiary', className)}>
      {os && <span className="min-w-0 truncate font-mono">{lead && <span aria-hidden>· </span>}{os}</span>}
      {endOfLife && <EndOfLifeNote lead={lead || !!os} />}
    </span>
  )
}

/** Trivy's end-of-life word for an OS: gray, with a mark, never a status colour. */
export function EndOfLifeNote({ lead = false }: { lead?: boolean }) {
  return (
    <WithTooltip tip="Trivy reports this OS release as end of life.">
      <span className="inline-flex shrink-0 items-baseline gap-1 font-sans text-xs text-theme-text-tertiary">
        {lead && <span aria-hidden>·</span>}
        <CalendarX className="h-3 w-3 self-center" aria-hidden />
        end of life
      </span>
    </WithTooltip>
  )
}
