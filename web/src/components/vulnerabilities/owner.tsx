import { createContext, useContext, type ReactNode } from 'react'
import { Tooltip } from '@skyhook-io/k8s-ui/components/ui/Tooltip'
import { WithTooltip } from '../ui/Tooltip'
import {
  ownerLookup,
  type OwnerLookup,
  type VulnerabilitiesResponse,
  type VulnerabilityOwnerManager,
  type VulnerabilityOwnerRead,
  type VulnerabilityWorkloadOwner,
} from '../../api/vulnerabilities'

/** The answer's owners, for any workload link on the page; absent from an older Radar. */
export interface OwnerInfo {
  find: OwnerLookup
  teamLabel: string
  unavailable?: string
  unchecked?: VulnerabilityOwnerRead[]
}

const OwnerContext = createContext<OwnerInfo | undefined>(undefined)

export function ownerInfo(data: VulnerabilitiesResponse | undefined): OwnerInfo | undefined {
  if (!data?.ownership) return undefined
  return { find: ownerLookup(data.owners), teamLabel: data.ownership.teamLabel, unavailable: data.ownership.unavailable, unchecked: data.ownership.unchecked }
}

export function OwnerProvider({ info, children }: { info: OwnerInfo | undefined; children: ReactNode }) {
  return <OwnerContext.Provider value={info}>{children}</OwnerContext.Provider>
}

export function useOwners(): OwnerInfo | undefined {
  return useContext(OwnerContext)
}

const TOOL_LABEL: Record<VulnerabilityOwnerManager['tool'], string> = { helm: 'Helm release', argocd: 'Argo CD', fluxcd: 'Flux', sveltos: 'Sveltos' }

function managerName(m: VulnerabilityOwnerManager): string {
  return m.namespace ? `${m.namespace}/${m.name}` : m.name
}

export function managerLabel(m: VulnerabilityOwnerManager): string {
  if (m.tool === 'sveltos') return `${TOOL_LABEL[m.tool]} ${m.kind}`
  if (m.tool === 'fluxcd') return m.kind === 'Kustomization' ? 'Flux Kustomization' : 'Flux HelmRelease'
  if (m.tool === 'argocd') return 'Argo CD Application'
  return TOOL_LABEL[m.tool]
}

function readName(r: VulnerabilityOwnerRead): string {
  if (r.group === 'argoproj.io' && r.kind === 'Application') return 'Argo CD Applications'
  if (r.group?.endsWith('.toolkit.fluxcd.io')) return `Flux ${r.kind}s`
  return `${r.kind} objects`
}

function orList(items: string[]): string {
  return items.length <= 1 ? items.join('') : `${items.slice(0, -1).join(', ')} or ${items.at(-1)}`
}

/** Which reads the caller's access kept Radar from, in a sentence or two; undefined when none. */
export function uncheckedReadsText(reads: VulnerabilityOwnerRead[] | undefined): string | undefined {
  if (!reads?.length) return undefined
  const isNamespace = (r: VulnerabilityOwnerRead) => r.kind === 'Namespace' && !r.group
  const managers = reads.filter((r) => !isNamespace(r))
  const full = managers.filter((r) => !r.partial).map(readName)
  const partial = managers.filter((r) => r.partial).map(readName)
  const missing: string[] = []
  if (full.length) missing.push(orList(full))
  if (partial.length) missing.push(`${orList(partial)} outside your namespaces`)
  if (reads.some(isNamespace)) missing.push('namespaces, where a team label may be')
  return missing.map((m, i) => `${i === 0 ? "With your access, Radar couldn't read" : "It also couldn't read"} ${m}.`).join(' ')
}

/** A repository address without its scheme or .git, for a narrow cell. */
export function shortRepo(repo: string): string {
  return repo.replace(/^[a-z][a-z0-9+.-]*:\/\//i, '').replace(/^git@([^:]+):/, '$1/').replace(/\.git$/, '')
}

const UNCHECKED_LINE = "Radar couldn't check what deploys it with your access"

/** The owner's detail lines, for a tooltip. */
function OwnerDetail({ owner, teamLabel, unchecked }: { owner: VulnerabilityWorkloadOwner; teamLabel: string; unchecked?: VulnerabilityOwnerRead[] }) {
  const m = owner.manager
  return (
    <span className="flex flex-col gap-1 text-left">
      {m && (
        <>
          <span>{managerLabel(m)} <span className="font-mono">{managerName(m)}</span></span>
          {m.chart && <span>Chart <span className="font-mono">{m.chart}</span></span>}
          {(m.sources ?? []).map((s) => (
            <span key={`${s.repo}/${s.path ?? ''}`} className="break-all font-mono">{s.repo}{s.path ? ` (${s.path})` : ''}{s.chart ? `, chart ${s.chart}` : ''}</span>
          ))}
          {m.tool === 'helm' && <span>Helm records no source repository.</span>}
          {m.shared && <span>More than one Argo CD or Flux object manages it, or what runs it; this is the one Radar leads with.</span>}
        </>
      )}
      {!m && owner.managerUnchecked && <span>{`${UNCHECKED_LINE}.`} {uncheckedReadsText(unchecked)}</span>}
      {!m && owner.managerUnknown && !owner.managerUnchecked && <span>Radar couldn't tell what deploys it: the evidence disagrees or couldn't all be read.</span>}
      {owner.team && <span>Team <span className="font-mono">{owner.team}</span>, from the {owner.teamFrom === 'namespace' ? "namespace's" : "workload's"} <span className="font-mono">{teamLabel}</span> label</span>}
      {m && <span className="text-theme-text-tertiary">This is the {m.tool === 'sveltos' ? 'profile' : 'app'} that deploys it. The image tag may be set by CI, an override or a values file.</span>}
    </span>
  )
}

/** The Owner column of By workload. Empty when Radar found nothing, never a guess. */
const TEAM_NOT_CHECKED = "Its namespace's team label couldn't be checked with your access."

export function OwnerCell({ workload }: { workload: { kind: string; group?: string; namespace: string; name: string } }) {
  const info = useOwners()
  if (!info) return <span />
  if (info.unavailable) {
    return (
      <WithTooltip tip="Radar couldn't read owners for this answer: it is still loading the cluster or its connection changed. Try again shortly.">
        <span className="text-xs text-theme-text-tertiary">Unknown</span>
      </WithTooltip>
    )
  }
  const owner = info.find(workload)
  // A namespace the viewer can't read may carry a team label: a missing team
  // there is not checked, not none.
  const teamUnchecked = !owner?.team && !!info.unchecked?.some((u) => u.kind === 'Namespace' && !u.group)
  if (!owner) {
    return teamUnchecked ? (
      <WithTooltip tip={TEAM_NOT_CHECKED}>
        <span className="text-xs text-theme-text-tertiary">team not checked</span>
      </WithTooltip>
    ) : <span />
  }
  const m = owner.manager
  const repo = m?.sources?.[0]?.repo
  return (
    <Tooltip content={<OwnerDetail owner={owner} teamLabel={info.teamLabel} unchecked={info.unchecked} />}>
      <span className="flex min-w-0 flex-col text-xs">
        {m ? (
          <>
            <span className="truncate text-theme-text-primary">{m.tool === 'sveltos' ? managerName(m) : m.name}</span>
            <span className="truncate text-theme-text-tertiary">
              {m.tool === 'helm' ? (m.chart ? `Helm · ${m.chart}` : 'Helm release') : repo ? `${TOOL_LABEL[m.tool]} · ${shortRepo(repo)}` : managerLabel(m)}
            </span>
          </>
        ) : owner.managerUnchecked ? (
          <span className="text-theme-text-tertiary">Not checked</span>
        ) : owner.managerUnknown ? (
          <span className="text-theme-text-tertiary">Unknown</span>
        ) : null}
        {owner.team && <span className="truncate text-theme-text-secondary">team: {owner.team}</span>}
        {teamUnchecked && <span className="truncate text-theme-text-tertiary">team not checked</span>}
      </span>
    </Tooltip>
  )
}

/** One line for a workload link's tooltip, or undefined when nothing is known. */
export function ownerTip(owner: VulnerabilityWorkloadOwner | undefined): string | undefined {
  if (!owner) return undefined
  const parts: string[] = []
  const m = owner.manager
  if (m) {
    const from = (m.sources ?? []).map((s) => `${shortRepo(s.repo)}${s.path ? ` (${s.path})` : ''}`).join(', ')
    parts.push(`Deployed by ${managerLabel(m)} ${managerName(m)}${m.chart ? `, chart ${m.chart}` : ''}${from ? `, from ${from}` : ''}`)
    if (m.shared) parts.push('More than one Argo CD or Flux object manages it')
  } else if (owner.managerUnchecked) {
    parts.push(UNCHECKED_LINE)
  } else if (owner.managerUnknown) {
    parts.push("Radar couldn't tell what deploys it")
  }
  if (owner.team) parts.push(`Team ${owner.team}`)
  return parts.length ? `${parts.join('. ')}.` : undefined
}
