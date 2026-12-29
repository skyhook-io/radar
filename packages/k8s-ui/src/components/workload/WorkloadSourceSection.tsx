import type { ReactNode } from 'react'
import { clsx } from 'clsx'
import { AlertTriangle, ExternalLink, GitCommitHorizontal } from 'lucide-react'
import type {
  DeploymentSourceEntry,
  ImageSourceAlternative,
  ImageSourceAlternativeField,
  ImageSourceContainerKind,
  ImageSourceOrigin,
  ImageSourceSuspect,
  ImageSourceSuspectBecause,
  WorkloadDeploymentSource,
  WorkloadDeploymentUnknown,
  WorkloadImageSource,
  WorkloadSourceState,
} from '../../types/workload-source'
import {
  buildCommitBrowseUrl,
  buildForgePathBrowseUrl,
  buildForgeRepoBrowseUrl,
  formatRepoDisplayName,
  shortCommitSha,
} from '../../utils/git-provider-urls'
import { formatRelativeAgeTime } from '../../utils/format'
import { pluralize } from '../../utils/pluralize'
import { Badge } from '../ui/Badge'
import { Disclosure } from '../ui/Disclosure'
import { RadarUpgradeNote } from '../ui/RadarUpgradeNote'
import { Tooltip } from '../ui/Tooltip'
import { Section } from '../ui/drawer-components'
import { CommitPill, type CommitPillVariant } from '../code/CommitPill'
import { CodeSetterNote, codeSideText } from '../code/CodeChangeBadge'
import { useRegistryAccessHowTo } from '../code/RegistryAccessContext'
import { codeSetter, imageMatchesTemplate, normalizeGitOpsManager, type AppCodeSetter, type GitOpsManager } from '../../utils/app-code'
import { stripTrailingSlashes } from '../../utils/url-path'

const DOCS_URL = 'https://github.com/skyhook-io/radar/blob/main/docs/workload-source.md'
const CREDENTIALS_DOCS_URL = `${DOCS_URL}#authorization-and-private-registry-credentials`
const FOCUSABLE_TOOLTIP_CLASS =
  'rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent'

export interface WorkloadSourceSectionProps {
  state?: WorkloadSourceState
  variant?: 'inline' | 'card' | 'section'
  className?: string
  /** Current container images declared in the workload's Pod template, keyed by container name. */
  templateImages?: Record<string, string>
}

const CONTAINER_KIND_RANK: Record<ImageSourceContainerKind, number> = {
  container: 0,
  sidecar: 1,
  init: 2,
  ephemeral: 3,
}

const CONTAINER_KIND_BADGE: Partial<Record<ImageSourceContainerKind, string>> = {
  sidecar: 'sidecar',
  init: 'init',
  ephemeral: 'ephemeral',
}

export function originLabel(from: ImageSourceOrigin): string {
  switch (from) {
    case 'provenance':
      return 'from build provenance'
    case 'oci-label':
      return "from the image's labels"
    case 'label-schema':
      return "from the image's label-schema labels"
    case 'pod-env':
      return "from the Pod's DD_GIT_* variables"
    case 'image-env':
      return "from the image's DD_GIT_* variables"
    case 'image-tag':
      return 'tag looks like a commit (unverified)'
  }
}

function inheritedBecause(because: ImageSourceSuspectBecause, field: ImageSourceAlternativeField): string | undefined {
  switch (because) {
    case 'provenance_differs':
      return `build provenance names a different ${field === 'repository' ? 'repository' : 'commit'}`
    case 'label_older_than_image':
      return 'its label was set more than a day before this image was built'
    case 'names_base_image':
      return "it names the base image's own repository"
  }
  return undefined
}

function suspectText(suspect: ImageSourceSuspect, field?: ImageSourceAlternativeField, because?: ImageSourceSuspectBecause): string {
  switch (suspect) {
    case 'may_be_inherited': {
      const reason = because ? inheritedBecause(because, field ?? 'revision') : undefined
      if (!reason) return 'This value may come from the base image'
      return `Probably the base image's ${field === 'repository' ? 'repository' : 'commit'}, not yours: ${reason}`
    }
    case 'dirty_checkout':
      return 'Built from a modified checkout'
    case 'unpaired':
      if (field === 'repository') return 'Repository from a different source than the commit'
      if (field === 'revision') return 'Commit from a different source than the repository'
      return 'Repository and commit come from different sources'
    case 'no_build_timestamp':
      return 'Reported by image label; image has no build timestamp to check whether it was inherited'
  }
}

function unreadableProvenanceReasonLabel(reason: string | undefined): string | null {
  switch (reason) {
    case 'rate_limited':
      return 'registry rate-limited lookups'
    case 'budget_exhausted':
      return 'lookup timed out or hit the per-request limit'
    case 'registry_unavailable':
      return "couldn't reach the image registry"
    case 'registry_auth_required':
      return 'registry credentials required'
    case 'registry_blocked':
      return 'registry blocked by network policy'
    case 'no_source_metadata':
    case undefined:
    case '':
      return null
    default:
      return reason.replace(/_/g, ' ')
  }
}

type UnknownCopy = { content: ReactNode; docsUrl?: string; howTo?: ReactNode }

function unreadableProvenanceCopy(reason: string | undefined): UnknownCopy {
  const label = unreadableProvenanceReasonLabel(reason)
  const docsUrl =
    reason === 'registry_auth_required' || reason === 'registry_blocked'
      ? CREDENTIALS_DOCS_URL
      : undefined
  return {
    content: label
      ? `Build provenance couldn't be read (${label}), so Radar can't tell which commit this is.`
      : "Build provenance couldn't be read, so Radar can't tell which commit this is.",
    docsUrl,
  }
}

function unknownReasonCopy(reason: string): UnknownCopy {
  switch (reason) {
    case 'no_source_metadata':
      // Common for third-party and sidecar images, so the fix is shown once per
      // workload (CommitHowTo) instead of on every row.
      return {
        content: 'Commit not known: the image doesn\'t record it.',
        howTo: (
          <>
            To show it for your own images, add{' '}
            <code className="font-mono text-[11px] text-theme-text-secondary">
              org.opencontainers.image.source
            </code>{' '}
            and{' '}
            <code className="font-mono text-[11px] text-theme-text-secondary">.revision</code>{' '}
            labels in CI (docker/metadata-action sets them).
          </>
        ),
        docsUrl: DOCS_URL,
      }
    case 'platform_unknown':
      return {
        content:
          "Radar can't tell which platform build these Pods run, and the builds it checked don't agree (or there were too many to check).",
      }
    case 'registry_auth_required':
      return {
        content: "Radar can't read this private image's metadata.",
        docsUrl: CREDENTIALS_DOCS_URL,
      }
    case 'rate_limited':
      return {
        content: 'The image registry rate-limited metadata lookups. Try again shortly.',
      }
    case 'registry_unavailable':
      return {
        content: "Couldn't reach the image registry to read metadata.",
      }
    case 'registry_blocked':
      return {
        content: 'Radar blocked this registry address under its network policy.',
        docsUrl: CREDENTIALS_DOCS_URL,
      }
    case 'budget_exhausted':
      return {
        content: 'Reading image metadata timed out or hit the per-request lookup limit.',
      }
    case 'image_not_found':
      return {
        content:
          "The registry didn't return this image (it may be gone, or hidden behind credentials Radar can't use).",
      }
    case 'image_identity_unknown':
      return {
        content:
          'No registry digest is recorded for this container (not pulled yet, or loaded onto the node directly).',
      }
    default:
      return {
        content: "Image source metadata couldn't be read.",
      }
  }
}

function deploymentUnknownText(unknown: WorkloadDeploymentUnknown): string | null {
  switch (unknown.reason) {
    case 'no_manager':
    case 'no_manager_found':
      return null
    case 'manager_unknown':
      return "Radar couldn't tell what deployed this."
    case 'manager_ambiguous':
      return "Radar couldn't identify a single GitOps manager."
    case 'manager_unreadable':
      return "GitOps manager couldn't be read with your current permissions."
    case 'manager_unsupported':
      if (unknown.tool === 'sveltos') return 'Tracked by Sveltos. Radar has no synced revision for this profile.'
      if (unknown.tool === 'helm') {
        return "Installed with Helm. Radar doesn't show Helm release revisions here yet."
      }
      return "Managed by a tool that doesn't expose a synced revision in Radar's cache."
    case 'manager_unavailable':
      return "Radar couldn't read ownership right now."
    default:
      return 'Deployment manager synced revision unavailable.'
  }
}

function deploymentToolPrefix(tool: string, kind: string): string {
  switch (tool) {
    case 'argocd':
      return `Argo CD ${kind}`
    case 'fluxcd':
      return `Flux ${kind}`
    default:
      return kind
  }
}

function cleanRepoPath(path: string | undefined): string {
  if (!path) return ''
  const trimmed = stripTrailingSlashes(path.trim().replace(/^\.\/+/, '').replace(/^\/+/, ''))
  return trimmed === '.' ? '' : trimmed
}

function orderImageRows(images: WorkloadImageSource[]): WorkloadImageSource[] {
  return images
    .map((row, index) => ({ row, index }))
    .sort((a, b) => {
      const rankDiff = (CONTAINER_KIND_RANK[a.row.kind] ?? 4) - (CONTAINER_KIND_RANK[b.row.kind] ?? 4)
      return rankDiff !== 0 ? rankDiff : a.index - b.index
    })
    .map((entry) => entry.row)
}

function qualifiedOrigin(label: 'repo' | 'commit', origin: string): string {
  return origin.startsWith('from ') ? `${label} ${origin}` : `${label}: ${origin}`
}

function rowOriginSummary(row: WorkloadImageSource): string | null {
  const repo = row.source.repository
  const rev = row.source.revision
  const candidate = row.source.revisionCandidate

  if (repo && rev) {
    const repoOrigin = originLabel(repo.from)
    const revOrigin = originLabel(rev.from)
    return repoOrigin === revOrigin
      ? repoOrigin
      : `${qualifiedOrigin('repo', repoOrigin)} · ${qualifiedOrigin('commit', revOrigin)}`
  }
  if (repo && candidate) {
    return `${qualifiedOrigin('repo', originLabel(repo.from))} · ${originLabel(candidate.from)}`
  }
  if (repo) return originLabel(repo.from)
  if (rev) return originLabel(rev.from)
  if (candidate) return originLabel(candidate.from)
  return null
}

// One warning line per suspect code. A commit's rule wins over the
// repository's: the commit is what a reader acts on.
function collectWarningSuspects(row: WorkloadImageSource): string[] {
  const lines: string[] = []
  const seen = new Set<ImageSourceSuspect>()
  const facts = [
    { fact: row.source.revision, field: 'revision' as const },
    { fact: row.source.repository, field: 'repository' as const },
  ]
  for (const { fact, field } of facts) {
    if (!fact?.suspect || fact.suspect === 'unpaired' || seen.has(fact.suspect)) continue
    seen.add(fact.suspect)
    lines.push(suspectText(fact.suspect, field, fact.suspectBecause))
  }
  return lines
}

function crossOriginPairingState(row: WorkloadImageSource): {
  crossOriginSuspect: boolean
  repoSideSuspect: boolean
  revSideSuspect: boolean
} {
  const repo = row.source.repository
  const rev = row.source.revision
  const isCrossOrigin = Boolean(repo && rev && repo.from !== rev.from)
  const repoSideSuspect =
    repo?.suspect === 'unpaired' || (isCrossOrigin && repo?.suspect === 'may_be_inherited')
  const revSideSuspect =
    rev?.suspect === 'unpaired' || (isCrossOrigin && rev?.suspect === 'may_be_inherited')
  return {
    crossOriginSuspect: isCrossOrigin && (repoSideSuspect || revSideSuspect),
    repoSideSuspect,
    revSideSuspect,
  }
}

function unpairedNote(row: WorkloadImageSource): string | null {
  const { repoSideSuspect, revSideSuspect } = crossOriginPairingState(row)
  if (repoSideSuspect && revSideSuspect) return suspectText('unpaired')
  if (repoSideSuspect) return suspectText('unpaired', 'repository')
  if (revSideSuspect) return suspectText('unpaired', 'revision')
  return null
}

function SourceSkeleton() {
  return (
    <div className="space-y-2" role="status" aria-busy="true">
      <span className="sr-only">Loading workload source</span>
      <div className="h-4 w-56 animate-pulse rounded bg-theme-elevated" />
      <div className="h-3.5 w-40 animate-pulse rounded bg-theme-elevated" />
    </div>
  )
}

function ExternalLinkAnchor({ href, children, className }: { href: string; children: ReactNode; className?: string }) {
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      className={clsx('inline-flex items-center gap-1 text-accent-text hover:underline', className)}
    >
      <span>{children}</span>
      <ExternalLink className="h-3 w-3 shrink-0" aria-hidden />
    </a>
  )
}

function CommitValue({
  repoURL,
  revision,
  variant = 'verified',
  noLink = false,
  muted = false,
}: {
  repoURL?: string
  revision: string
  variant?: CommitPillVariant
  noLink?: boolean
  muted?: boolean
}) {
  return <CommitPill revision={revision} repository={repoURL} variant={variant} noLink={noLink} muted={muted} />
}

const ALTERNATIVE_FIELD_ORDER: ImageSourceAlternativeField[] = ['repository', 'revision']

const BATCH_WORKLOAD_KINDS = new Set(['Job', 'CronJob', 'Workflow'])

function alternativeFieldLabel(field: ImageSourceAlternativeField): string {
  return field === 'repository' ? 'Repository' : 'Commit'
}

function groupAlternatives(
  alternatives: ImageSourceAlternative[],
): Array<{ field: ImageSourceAlternativeField; label: string; items: ImageSourceAlternative[] }> {
  const byField = new Map<ImageSourceAlternativeField, ImageSourceAlternative[]>()
  for (const alt of alternatives) {
    const list = byField.get(alt.field) ?? []
    list.push(alt)
    byField.set(alt.field, list)
  }
  const groups: Array<{ field: ImageSourceAlternativeField; label: string; items: ImageSourceAlternative[] }> = []
  for (const field of ALTERNATIVE_FIELD_ORDER) {
    const items = byField.get(field)
    if (items && items.length > 0) {
      groups.push({ field, label: alternativeFieldLabel(field), items })
    }
  }
  return groups
}

function AlternativeRow({ alt }: { alt: ImageSourceAlternative }) {
  const displayValue =
    alt.field === 'repository' ? formatRepoDisplayName(alt.value) : shortCommitSha(alt.value)
  const truncated = alt.field === 'revision' && displayValue !== alt.value
  const valueNode = (
    <span
      tabIndex={truncated ? 0 : undefined}
      className={clsx(
        'break-all font-mono text-theme-text-primary',
        truncated && FOCUSABLE_TOOLTIP_CLASS,
      )}
    >
      {displayValue}
    </span>
  )

  return (
    <li className="flex flex-wrap items-baseline gap-x-1.5 gap-y-0.5 text-xs text-theme-text-secondary">
      {truncated ? <Tooltip content={alt.value}>{valueNode}</Tooltip> : valueNode}
      <span className="text-theme-text-tertiary">({originLabel(alt.from)})</span>
      {alt.suspect && (
        <span className={alt.suspect === 'unpaired' ? 'text-theme-text-tertiary' : 'text-warning-text'}>
          · {suspectText(alt.suspect, alt.field, alt.suspectBecause)}
        </span>
      )}
    </li>
  )
}

function RowDetailsTooltip({ row }: { row: WorkloadImageSource }) {
  return (
    <div className="space-y-1 text-[11px]">
      <div className="break-all font-mono">
        <span className="font-sans text-theme-text-tertiary">Image: </span>
        {row.image}
      </div>
      {row.digest && (
        <div className="break-all font-mono">
          <span className="font-sans text-theme-text-tertiary">Digest: </span>
          {row.digest}
        </div>
      )}
      {row.platformAssumed ? (
        <div className="text-theme-text-tertiary">Platform: platform unknown</div>
      ) : row.platform ? (
        <div className="font-mono">
          <span className="font-sans text-theme-text-tertiary">Platform: </span>
          {row.platform}
        </div>
      ) : null}
    </div>
  )
}

const SINCE_FROM: Record<string, string> = {
  recorded: 'from a running-code change Radar recorded',
  replicaset: "from when the ReplicaSet running this image was created",
}

// What runs now, since when, what ran before, and who set the image. Each
// piece shows only when the server sent it (an older Radar sends none).
function RunningSinceLine({ row, setBy, gitopsManager }: { row: WorkloadImageSource; setBy?: AppCodeSetter; gitopsManager?: GitOpsManager }) {
  const since = row.runningSince && Number.isFinite(Date.parse(row.runningSince)) ? row.runningSince : undefined
  const prev = row.previous
  const curRev = row.source.revision && !row.source.revision.suspect ? row.source.revision.value.toLowerCase() : undefined
  const prevRev = prev?.revision?.toLowerCase()
  const sameCommitRebuild = Boolean(
    curRev && prevRev && (curRev === prevRev || curRev.startsWith(prevRev) || prevRev.startsWith(curRev)),
  )
  const showPrevRevision = Boolean(prev?.revision && !sameCommitRebuild)
  const sameImageText = Boolean(
    prev?.image &&
      row.image &&
      (prev.image === row.image || codeSideText({ image: prev.image }).text === codeSideText({ image: row.image }).text),
  )
  const prevText = prev && !showPrevRevision
    ? codeSideText({
      image: sameImageText ? undefined : prev.image,
      digest: prev.digest === row.digest ? undefined : prev.digest,
    }).text
    : undefined
  const pieces: ReactNode[] = []
  if (since) {
    const from = row.runningSinceFrom ? SINCE_FROM[row.runningSinceFrom] : undefined
    pieces.push(
      <Tooltip key="since" content={<span>{new Date(since).toLocaleString()}{from ? <span className="block text-theme-text-tertiary">{from}</span> : null}</span>}>
        <span tabIndex={0} className={clsx('underline decoration-dotted underline-offset-2', FOCUSABLE_TOOLTIP_CLASS)}>
          running since {formatRelativeAgeTime(since)}
        </span>
      </Tooltip>,
    )
  }
  if (showPrevRevision && prev?.revision) {
    pieces.push(<span key="was" className="inline-flex items-center gap-1">was <CommitPill revision={prev.revision} repository={prev.repository} muted /></span>)
  } else if (prevText && prevText !== 'image') {
    pieces.push(<span key="was">was <span className="font-mono">{prevText}</span></span>)
  }
  if (setBy) pieces.push(<CodeSetterNote key="set" setBy={setBy} gitopsManager={gitopsManager} />)
  if (pieces.length === 0) return null
  return (
    <div data-running-since="" className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs text-theme-text-tertiary">
      {pieces.map((piece, i) => (
        <span key={i} className="inline-flex items-center gap-x-1.5">
          {i > 0 && <span aria-hidden>·</span>}
          {piece}
        </span>
      ))}
    </div>
  )
}

function ImageSourceRow({
  row,
  showPodCount,
  showPlatform,
  showLatestRun,
  setBy,
  gitopsManager,
}: {
  row: WorkloadImageSource
  showPodCount: boolean
  showPlatform: boolean
  showLatestRun: boolean
  /** Who set this container's image, on the cohort matching the current template. */
  setBy?: AppCodeSetter
  /** The workload's GitOps manager (Argo CD or Flux). */
  gitopsManager?: GitOpsManager
}) {
  const isSecondary = row.kind !== 'container'
  const kindBadge = CONTAINER_KIND_BADGE[row.kind]
  const repo = row.source.repository
  const rev = row.source.revision
  const candidate = !rev ? row.source.revisionCandidate : undefined
  const repoUnpaired = repo?.suspect === 'unpaired'
  const revUnpaired = rev?.suspect === 'unpaired'
  const { crossOriginSuspect } = crossOriginPairingState(row)
  // A repository or revision the base image may have set is not linked as this image's own.
  const repoInherited = repo?.suspect === 'may_be_inherited'
  const revInherited = rev?.suspect === 'may_be_inherited'
  const blockCommitLink = repoUnpaired || revUnpaired || crossOriginSuspect || repoInherited || revInherited
  const repoDisplay = repo ? formatRepoDisplayName(repo.value) : ''
  const repoUrl = repo && !repoUnpaired && !repoInherited ? buildForgeRepoBrowseUrl(repo.value) : null
  const hasCodeFacts = Boolean(repo || rev || candidate)
  const originText = hasCodeFacts ? rowOriginSummary(row) : null
  const newestPodAt = showLatestRun ? row.newestPodAt?.trim() || '' : ''
  const latestRunText = newestPodAt ? formatRelativeAgeTime(newestPodAt, '') : ''
  const latestRunExact =
    newestPodAt && Number.isFinite(Date.parse(newestPodAt))
      ? new Date(newestPodAt).toLocaleString()
      : newestPodAt
  const warningSuspects = collectWarningSuspects(row)
  const registryHowToFor = useRegistryAccessHowTo()
  const registryHowTo = row.unknown?.reason === 'registry_auth_required' ? registryHowToFor([row.image]) : null
  const unpairedMessage = unpairedNote(row)
  const showProvenanceUnreadable = row.provenance === 'unreadable' && hasCodeFacts
  const alternatives = row.source.alternatives ?? []
  const groupedAlternatives = groupAlternatives(alternatives)
  const unknown =
    !hasCodeFacts && row.provenance === 'unreadable'
      ? unreadableProvenanceCopy(row.unknown?.reason)
      : row.unknown
        ? unknownReasonCopy(row.unknown.reason)
        : null

  return (
    <div data-container-kind={row.kind} className="min-w-0 space-y-1">
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-xs">
        <Tooltip content={<RowDetailsTooltip row={row} />}>
          <span
            tabIndex={0}
            className={clsx(
              'font-mono font-medium',
              isSecondary ? 'text-theme-text-tertiary' : 'text-theme-text-secondary',
              FOCUSABLE_TOOLTIP_CLASS,
            )}
          >
            {row.container}
          </span>
        </Tooltip>
        {kindBadge && (
          <Badge tone="structural" size="sm">
            {kindBadge}
          </Badge>
        )}
        {showPlatform &&
          (row.platformAssumed ? (
            <Badge tone="structural" size="sm">
              platform unknown
            </Badge>
          ) : row.platform ? (
            <Badge tone="structural" size="sm">
              {row.platform}
            </Badge>
          ) : null)}
        {showPodCount && (
          <Badge tone="structural" size="sm">
            {pluralize(row.pods, 'pod')}
          </Badge>
        )}

        {hasCodeFacts && (
          <span className="inline-flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5">
            {repo && (
              repoUrl ? (
                <ExternalLinkAnchor href={repoUrl} className="break-all font-mono text-xs">
                  {repoDisplay}
                </ExternalLinkAnchor>
              ) : (
                <span
                  className={clsx(
                    'break-all font-mono text-xs',
                    repoUnpaired || repoInherited || isSecondary ? 'text-theme-text-secondary' : 'text-theme-text-primary',
                  )}
                >
                  {repoDisplay}
                </span>
              )
            )}

            {rev ? (
              <>
                <CommitValue
                  repoURL={repo?.value}
                  revision={rev.value}
                  // Only the commit's own suspect weakens it; a suspect
                  // repository beside it just withholds the commit link.
                  variant={rev.suspect === 'may_be_inherited' ? 'suspect' : rev.suspect ? 'unverified' : 'verified'}
                  noLink={blockCommitLink}
                  muted={isSecondary}
                />
              </>
            ) : candidate ? (
              <>
                <CommitValue revision={candidate.value} variant="unverified" muted={isSecondary} />
              </>
            ) : repo ? (
              <span className="text-theme-text-tertiary">commit unknown</span>
            ) : null}

            {originText && (
              <span className="text-theme-text-tertiary">· {originText}</span>
            )}
          </span>
        )}

        {latestRunText && (
          <Tooltip content={latestRunExact}>
            <span
              tabIndex={0}
              className={clsx('text-theme-text-tertiary', FOCUSABLE_TOOLTIP_CLASS)}
            >
              {hasCodeFacts ? '· ' : ''}latest run {latestRunText}
            </span>
          </Tooltip>
        )}
      </div>

      {/* Inline per-row qualifier for a fact (e.g. modified checkout or inherited), not a problem banner. */}
      {warningSuspects.map((text) => (
        <div key={text} className="flex items-start gap-1.5 text-xs text-warning-text">
          <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden />
          <span>{text}</span>
        </div>
      ))}

      <RunningSinceLine row={row} setBy={setBy} gitopsManager={gitopsManager} />

      {unpairedMessage && (
        <div className="text-xs text-theme-text-tertiary">
          {unpairedMessage}
        </div>
      )}

      {showProvenanceUnreadable && (
        <div className="text-xs text-theme-text-tertiary">
          Build provenance couldn&apos;t be read; showing image metadata only.
        </div>
      )}

      {unknown ? (
        <div className="text-xs text-theme-text-tertiary">
          <span>{unknown.content}</span>
          {registryHowTo && (
            <span data-registry-howto="">{' '}{registryHowTo}</span>
          )}
          {!unknown.howTo && unknown.docsUrl && (
            <>
              {' '}
              <ExternalLinkAnchor href={unknown.docsUrl} className="text-xs font-medium">
                Learn more
              </ExternalLinkAnchor>
            </>
          )}
        </div>
      ) : null}

      {groupedAlternatives.length > 0 && (
        <Disclosure
          summary={`Other values seen (${alternatives.length})`}
          summaryClassName="text-xs text-theme-text-tertiary hover:text-theme-text-secondary"
          chevronClassName="h-3 w-3"
        >
          <div className="mt-1 space-y-1.5 pl-4">
            {groupedAlternatives.map((group) => (
              <div key={group.field} data-alternative-group={group.field} className="space-y-0.5">
                <div className="text-[11px] font-medium text-theme-text-tertiary">
                  {group.label}
                </div>
                <ul className="space-y-0.5 pl-2">
                  {group.items.map((alt, idx) => (
                    <AlternativeRow key={`${alt.from}-${alt.value}-${idx}`} alt={alt} />
                  ))}
                </ul>
              </div>
            ))}
          </div>
        </Disclosure>
      )}
    </div>
  )
}

function deploymentTargetInfo(entry: DeploymentSourceEntry): { label: string; browseUrl: string | null } {
  const repoDisplay = entry.repoURL ? formatRepoDisplayName(entry.repoURL) : ''
  const path = cleanRepoPath(entry.path)
  const label = entry.chart
    ? entry.chart
    : repoDisplay && path
      ? `${repoDisplay}/${path}`
      : repoDisplay || path || ''
  const ref = entry.revision?.trim() || entry.targetRevision?.trim() || undefined
  const browseUrl = entry.chart
    ? null
    : (path ? buildForgePathBrowseUrl(entry.repoURL, path, ref) : null) ?? buildForgeRepoBrowseUrl(entry.repoURL)
  return { label, browseUrl }
}

function DeploymentTargetLabel({ entry, label, browseUrl }: { entry: DeploymentSourceEntry; label: string; browseUrl: string | null }) {
  if (browseUrl) {
    return (
      <ExternalLinkAnchor href={browseUrl} className="break-all font-mono text-xs">
        {label}
      </ExternalLinkAnchor>
    )
  }
  const chartRepoTip = entry.chart && entry.repoURL?.trim() ? entry.repoURL.trim() : undefined
  const node = (
    <span
      tabIndex={chartRepoTip ? 0 : undefined}
      className={clsx(
        'break-all font-mono text-xs text-theme-text-primary',
        chartRepoTip && FOCUSABLE_TOOLTIP_CLASS,
      )}
    >
      {label}
    </span>
  )
  return chartRepoTip ? <Tooltip content={chartRepoTip}>{node}</Tooltip> : node
}

function DeploymentRevisionValue({ entry }: { entry: DeploymentSourceEntry }) {
  if (!entry.revision) return null
  const commitUrl = entry.chart ? null : buildCommitBrowseUrl(entry.repoURL, entry.revision)
  const shortRev = shortCommitSha(entry.revision)
  const revTruncated = shortRev !== entry.revision

  const node = commitUrl ? (
    <ExternalLinkAnchor href={commitUrl} className="font-mono text-xs">
      {shortRev}
    </ExternalLinkAnchor>
  ) : (
    <span
      tabIndex={revTruncated ? 0 : undefined}
      className={clsx(
        'font-mono text-xs text-theme-text-primary',
        revTruncated && FOCUSABLE_TOOLTIP_CLASS,
      )}
    >
      {shortRev}
    </span>
  )

  return revTruncated ? <Tooltip content={entry.revision}>{node}</Tooltip> : node
}

function sourceRefBadge(tool: string, entry: DeploymentSourceEntry | null | undefined): string {
  if (!entry) return ''
  return tool === 'fluxcd' ? entry.appliedRef?.trim() || '' : entry.ref?.trim() || ''
}

function ComparedRevisionValue({ raw }: { raw: string }) {
  const trimmed = raw.trim()
  const display = shortCommitSha(trimmed)
  const truncated = display !== trimmed
  const node = (
    <span
      tabIndex={truncated ? 0 : undefined}
      className={clsx(
        'font-mono text-theme-text-secondary',
        truncated && FOCUSABLE_TOOLTIP_CLASS,
      )}
    >
      {display}
    </span>
  )
  return truncated ? <Tooltip content={trimmed}>{node}</Tooltip> : node
}

function ComparedRevisionNote({
  tool,
  comparedRevision,
  syncStatus,
}: {
  tool: string
  comparedRevision: string
  syncStatus: string
}) {
  if (tool === 'fluxcd') {
    return (
      <>
        Last attempted <ComparedRevisionValue raw={comparedRevision} />
        {syncStatus && syncStatus !== 'Synced' ? ` (${syncStatus})` : ''}
      </>
    )
  }
  return (
    <>
      Compared revision <ComparedRevisionValue raw={comparedRevision} />
      {syncStatus ? ` (${syncStatus})` : ''}
    </>
  )
}

function DeploymentSourceItem({
  entry,
  tool,
  syncStatus,
}: {
  entry: DeploymentSourceEntry
  tool: string
  syncStatus: string
}) {
  const refBadge = sourceRefBadge(tool, entry)
  const targetRevision = entry.targetRevision?.trim() || ''
  const comparedRevision = entry.comparedRevision?.trim() || ''
  const { label: targetLabel, browseUrl: repoBrowseUrl } = deploymentTargetInfo(entry)
  const hasRevision = Boolean(entry.revision)

  if (!refBadge && !targetLabel && !hasRevision && !targetRevision && !comparedRevision) return null

  return (
    <span className="inline-flex min-w-0 flex-wrap items-center gap-1 font-mono text-xs">
      {refBadge && (
        <Badge tone="structural" size="sm">
          {refBadge}
        </Badge>
      )}
      {(targetLabel || hasRevision) && (
        <span className="inline-flex min-w-0 flex-wrap items-center gap-0.5">
          {targetLabel && (
            <DeploymentTargetLabel entry={entry} label={targetLabel} browseUrl={repoBrowseUrl} />
          )}
          {hasRevision && (
            <>
              {targetLabel && <span className="text-theme-text-tertiary">@</span>}
              <DeploymentRevisionValue entry={entry} />
            </>
          )}
        </span>
      )}
      {targetRevision && (
        <span className="font-sans text-theme-text-tertiary">
          (target <span className="font-mono">{targetRevision}</span>)
        </span>
      )}
      {comparedRevision && (
        <span className="font-sans text-theme-text-tertiary">
          · <ComparedRevisionNote tool={tool} comparedRevision={comparedRevision} syncStatus={syncStatus} />
        </span>
      )}
    </span>
  )
}

const DEPLOYED_CONFIG_HINT =
  "The deployment repository revision this manager last recorded deploying. The running code above is read from the images, and can be a different commit."

function DeploymentSourceLine({
  deployment,
  deploymentUnknown,
}: {
  deployment?: WorkloadDeploymentSource
  deploymentUnknown?: WorkloadDeploymentUnknown
}) {
  if (deployment) {
    const managerPrefix = deploymentToolPrefix(deployment.tool, deployment.manager.kind)
    const managerDisplay = `${managerPrefix} ${deployment.manager.name}`
    const managerNamespace = deployment.manager.namespace?.trim() || ''
    const managerNode = (
      <span
        tabIndex={managerNamespace ? 0 : undefined}
        className={clsx(
          'font-medium text-theme-text-primary',
          managerNamespace && FOCUSABLE_TOOLTIP_CLASS,
        )}
      >
        {managerDisplay}
      </span>
    )
    const sources = deployment.sources ?? []
    const singleSource = sources.length === 1 ? sources[0] : null
    const singleRef = sourceRefBadge(deployment.tool, singleSource)
    const singleTargetRevision = singleSource?.targetRevision?.trim() || ''
    const singleTarget = singleSource ? deploymentTargetInfo(singleSource) : null
    const singleCompared = singleSource?.comparedRevision?.trim() || ''
    const anyMultiCompared =
      sources.length > 1 && sources.some((entry) => Boolean(entry.comparedRevision?.trim()))
    const hasReadableRepo = sources.some((entry) => Boolean(entry.repoURL?.trim()))
    const syncStatus = deployment.syncStatus?.trim() || ''
    const showStatusNote =
      Boolean(singleCompared) || (!anyMultiCompared && Boolean(syncStatus && syncStatus !== 'Synced'))

    return (
      <div className="space-y-1 border-t border-theme-border-subtle pt-2 text-xs">
        <div className="flex min-w-0 flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
          <span className="text-theme-text-tertiary">GitOps manager:</span>
          {managerNamespace ? (
            <Tooltip content={`Namespace: ${managerNamespace}`}>{managerNode}</Tooltip>
          ) : (
            managerNode
          )}
          {sources.length === 0 ? (
            <>
              <span className="text-theme-text-tertiary">·</span>
              <span className="text-theme-text-tertiary">No deployment recorded yet</span>
            </>
          ) : singleSource ? (
            <>
              {singleRef && (
                <>
                  <span className="text-theme-text-tertiary">·</span>
                  <Badge tone="structural" size="sm">
                    {singleRef}
                  </Badge>
                </>
              )}
              {singleTarget?.label && (
                <>
                  <span className="text-theme-text-tertiary">·</span>
                  <DeploymentTargetLabel
                    entry={singleSource}
                    label={singleTarget.label}
                    browseUrl={singleTarget.browseUrl}
                  />
                </>
              )}
              {singleTargetRevision && (
                <>
                  <span className="text-theme-text-tertiary">·</span>
                  <span className="text-theme-text-tertiary">
                    target <span className="font-mono text-theme-text-secondary">{singleTargetRevision}</span>
                  </span>
                </>
              )}
              {singleSource.revision ? (
                <>
                  <span className="text-theme-text-tertiary">·</span>
                  <span className="whitespace-nowrap">
                    <Tooltip content={DEPLOYED_CONFIG_HINT}>
                      <span tabIndex={0} className={clsx('text-theme-text-tertiary', FOCUSABLE_TOOLTIP_CLASS)}>config</span>
                    </Tooltip>{' '}
                    <DeploymentRevisionValue entry={singleSource} />
                    {deployment.syncedAt && (
                      <span className="text-theme-text-tertiary">
                        {' '}· {formatRelativeAgeTime(deployment.syncedAt)}
                      </span>
                    )}
                  </span>
                </>
              ) : deployment.syncedAt ? (
                <>
                  <span className="text-theme-text-tertiary">·</span>
                  <span className="whitespace-nowrap text-theme-text-tertiary">
                    deployed {formatRelativeAgeTime(deployment.syncedAt)}
                  </span>
                </>
              ) : null}
            </>
          ) : (
            <>
              {sources.map((entry, idx) => (
                <span
                  key={`${entry.ref ?? entry.appliedRef ?? ''}-${entry.repoURL ?? ''}-${entry.path ?? ''}-${entry.chart ?? ''}-${idx}`}
                  className="inline-flex flex-wrap items-baseline gap-1.5"
                >
                  <span className="text-theme-text-tertiary">·</span>
                  <DeploymentSourceItem
                    entry={entry}
                    tool={deployment.tool}
                    syncStatus={syncStatus}
                  />
                </span>
              ))}
              <span className="whitespace-nowrap text-theme-text-tertiary">
                (config last deployed
                {deployment.syncedAt ? ` · ${formatRelativeAgeTime(deployment.syncedAt)}` : ''})
              </span>
            </>
          )}
        </div>

        {deployment.sourceCurrent === false && (
          <div className="text-theme-text-tertiary">
            {hasReadableRepo
              ? 'Source has changed since this was applied.'
              : 'Source may have changed since this was applied.'}
          </div>
        )}

        {showStatusNote && (
          <div className="text-theme-text-tertiary">
            {singleCompared ? (
              <ComparedRevisionNote
                tool={deployment.tool}
                comparedRevision={singleCompared}
                syncStatus={syncStatus}
              />
            ) : (
              syncStatus
            )}
          </div>
        )}
      </div>
    )
  }

  if (deploymentUnknown) {
    const note = deploymentUnknownText(deploymentUnknown)
    if (!note) return null
    return (
      <div className="border-t border-theme-border-subtle pt-2 text-xs text-theme-text-tertiary">
        {note}
      </div>
    )
  }

  return null
}

// One CI hint per workload: shown when an app container (not a sidecar or init
// image, which teams usually don't build) has no verified commit, or reports a
// commit its base image may have set.
function CommitHowTo({ rows }: { rows: WorkloadImageSource[] }) {
  const copy = unknownReasonCopy('no_source_metadata')
  const missing = rows.some(
    (row) =>
      row.kind === 'container' &&
      !row.source.revision &&
      row.provenance !== 'unreadable' &&
      // A registry failure means Radar didn't see the labels, not that they're missing.
      (row.unknown ? row.unknown.reason === 'no_source_metadata' : Boolean(row.source.revisionCandidate)),
  )
  const inherited = !missing && rows.some(
    (row) => row.kind === 'container' && row.source.revision?.suspect === 'may_be_inherited',
  )
  if ((!missing && !inherited) || !copy.howTo) return null
  return (
    <Disclosure
      summary={inherited ? 'How to record your own commit' : 'How to add commits to your images'}
      summaryClassName="text-xs text-theme-text-tertiary hover:text-theme-text-secondary"
      chevronClassName="h-3 w-3"
    >
      <div className="mt-1 pl-4 text-xs text-theme-text-tertiary">
        {inherited ? (
          <>
            Set{' '}
            <code className="font-mono text-[11px] text-theme-text-secondary">org.opencontainers.image.source</code>{' '}
            and{' '}
            <code className="font-mono text-[11px] text-theme-text-secondary">.revision</code>{' '}
            on your final build stage (docker/metadata-action does), or keep BuildKit provenance on.
          </>
        ) : (
          copy.howTo
        )}
        {copy.docsUrl && (
          <>
            {' '}
            <ExternalLinkAnchor href={copy.docsUrl} className="text-xs font-medium">
              Learn more
            </ExternalLinkAnchor>
          </>
        )}
      </div>
    </Disclosure>
  )
}

function rowMatchesTemplateImage(row: WorkloadImageSource, templateImage: string | undefined): boolean {
  return imageMatchesTemplate(row.image, row.digest, templateImage)
}

function pickNewestCohortIndices(rows: WorkloadImageSource[], indices: number[]): number[] | null {
  if (indices.length <= 1) return indices
  const cohorts = new Map<string, { indices: number[]; newestMs: number }>()
  for (const idx of indices) {
    const row = rows[idx]
    const key = row.digest || row.image
    const ms = row.newestPodAt ? Date.parse(row.newestPodAt) : NaN
    const existing = cohorts.get(key)
    if (!existing) {
      cohorts.set(key, { indices: [idx], newestMs: ms })
    } else {
      existing.indices.push(idx)
      if (Number.isFinite(ms) && (!Number.isFinite(existing.newestMs) || ms > existing.newestMs)) {
        existing.newestMs = ms
      }
    }
  }
  if (cohorts.size === 1) return indices

  let bestMs = -Infinity
  let bestIndices: number[] | null = null
  let ties = 0
  for (const cohort of cohorts.values()) {
    if (!Number.isFinite(cohort.newestMs)) return null
    if (cohort.newestMs > bestMs) {
      bestMs = cohort.newestMs
      bestIndices = cohort.indices
      ties = 1
    } else if (cohort.newestMs === bestMs) {
      ties += 1
    }
  }
  return ties === 1 ? bestIndices : null
}

function resolveSetByPlacement(
  orderedImages: WorkloadImageSource[],
  imageSetBy: Record<string, { manager: string }> | undefined,
  templateImages: Record<string, string> | undefined,
): { rowSetBy: Map<number, AppCodeSetter>; containerSetBy: Map<string, AppCodeSetter> } {
  const rowSetBy = new Map<number, AppCodeSetter>()
  const containerSetBy = new Map<string, AppCodeSetter>()
  if (!imageSetBy) return { rowSetBy, containerSetBy }

  const indicesByContainer = new Map<string, number[]>()
  orderedImages.forEach((row, idx) => {
    const list = indicesByContainer.get(row.container)
    if (list) list.push(idx)
    else indicesByContainer.set(row.container, [idx])
  })

  for (const [container, entry] of Object.entries(imageSetBy)) {
    const setter = codeSetter(entry?.manager)
    if (!setter) continue
    const containerIndices = indicesByContainer.get(container) ?? []
    if (containerIndices.length === 0) {
      containerSetBy.set(container, setter)
      continue
    }

    const tmpl = templateImages?.[container]?.trim()
    let targetIndices: number[] | null
    if (tmpl) {
      const matched = containerIndices.filter((idx) => rowMatchesTemplateImage(orderedImages[idx], tmpl))
      targetIndices = matched.length > 0 ? pickNewestCohortIndices(orderedImages, matched) : null
    } else {
      targetIndices = pickNewestCohortIndices(orderedImages, containerIndices)
    }

    if (targetIndices && targetIndices.length > 0) {
      for (const idx of targetIndices) rowSetBy.set(idx, setter)
    } else {
      containerSetBy.set(container, setter)
    }
  }

  return { rowSetBy, containerSetBy }
}

function ContainerSetterLine({
  container,
  setBy,
  gitopsManager,
}: {
  container: string
  setBy: AppCodeSetter
  gitopsManager?: GitOpsManager
}) {
  return (
    <div
      data-template-setter={container}
      className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs text-theme-text-tertiary"
    >
      <span className="font-mono text-theme-text-secondary">{container}</span>
      <span>template:</span>
      <CodeSetterNote setBy={setBy} gitopsManager={gitopsManager} />
    </div>
  )
}

function SourceBody({
  state,
  templateImages,
}: {
  state: WorkloadSourceState
  templateImages?: Record<string, string>
}) {
  if (state.status === 'loading') {
    return <SourceSkeleton />
  }

  if (state.status === 'unsupported') {
    return (
      <RadarUpgradeNote
        requirement={state.upgrade ?? { feature: 'Workload source' }}
      />
    )
  }

  if (state.status === 'error') {
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs text-theme-text-tertiary">
        <span>Couldn&apos;t load source: {state.message}</span>
        {state.onRetry && (
          <button
            type="button"
            onClick={state.onRetry}
            className="font-medium text-accent-text hover:underline"
          >
            Retry
          </button>
        )}
      </div>
    )
  }

  const orderedImages = orderImageRows(state.data.images ?? [])
  const containerCounts = new Map<string, number>()
  const containerDigestCounts = new Map<string, number>()
  const lastRowIndexByContainer = new Map<string, number>()
  orderedImages.forEach((row, index) => {
    containerCounts.set(row.container, (containerCounts.get(row.container) ?? 0) + 1)
    lastRowIndexByContainer.set(row.container, index)
    if (row.digest) {
      const key = `${row.container}:${row.digest}`
      containerDigestCounts.set(key, (containerDigestCounts.get(key) ?? 0) + 1)
    }
  })
  const isBatchWorkload = BATCH_WORKLOAD_KINDS.has(state.data.workload.kind)
  const showBatchSampleNote = isBatchWorkload && orderedImages.length > 0
  const hasDeployment = Boolean(state.data.deployment)
  const gitopsManager = normalizeGitOpsManager(state.data.deployment?.tool)
  const { rowSetBy, containerSetBy } = resolveSetByPlacement(orderedImages, state.data.imageSetBy, templateImages)
  const orphanContainerSetters = [...containerSetBy.entries()].filter(([c]) => !lastRowIndexByContainer.has(c))

  return (
    <div className="space-y-2.5">
      {orderedImages.length > 0 ? (
        <div className="space-y-2">
          {hasDeployment && (
            <div className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">Running code</div>
          )}
          {orderedImages.map((row, index) => {
            const containerSetter =
              lastRowIndexByContainer.get(row.container) === index ? containerSetBy.get(row.container) : undefined
            const rowKey = `${row.kind}:${row.container}:${row.digest || row.image}:${row.platform ?? ''}`
            return (
              <div key={rowKey} className="space-y-1">
                <ImageSourceRow
                  row={row}
                  showPodCount={(containerCounts.get(row.container) ?? 0) > 1}
                  showPlatform={Boolean(row.digest && (containerDigestCounts.get(`${row.container}:${row.digest}`) ?? 0) > 1)}
                  showLatestRun={isBatchWorkload}
                  setBy={rowSetBy.get(index)}
                  gitopsManager={gitopsManager}
                />
                {containerSetter && (
                  <ContainerSetterLine container={row.container} setBy={containerSetter} gitopsManager={gitopsManager} />
                )}
              </div>
            )
          })}
          {orphanContainerSetters.map(([container, setter]) => (
            <ContainerSetterLine key={`setter:${container}`} container={container} setBy={setter} gitopsManager={gitopsManager} />
          ))}
          <CommitHowTo rows={orderedImages} />
        </div>
      ) : (
        <div className="space-y-1.5">
          <div className="text-xs text-theme-text-tertiary">
            {isBatchWorkload
              ? 'No pods to inspect for running code.'
              : 'No active pods to inspect for running code.'}
          </div>
          {orphanContainerSetters.map(([container, setter]) => (
            <ContainerSetterLine key={`setter:${container}`} container={container} setBy={setter} gitopsManager={gitopsManager} />
          ))}
        </div>
      )}

      <DeploymentSourceLine
        deployment={state.data.deployment}
        deploymentUnknown={state.data.deploymentUnknown}
      />

      {(showBatchSampleNote || state.refreshError) && (
        <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px] text-theme-text-tertiary">
          {showBatchSampleNote && <span>based on the most recent Pods</span>}
          {state.refreshError && (
            <>
              {showBatchSampleNote && <span aria-hidden>·</span>}
              <span>couldn&apos;t refresh ({state.refreshError})</span>
              {state.onRetry && (
                <button
                  type="button"
                  onClick={state.onRetry}
                  className="font-medium text-accent-text hover:underline"
                >
                  Retry
                </button>
              )}
            </>
          )}
        </div>
      )}
    </div>
  )
}

export function WorkloadSourceSection({
  state,
  variant = 'inline',
  className,
  templateImages,
}: WorkloadSourceSectionProps) {
  if (!state) return null

  if (variant === 'section') {
    const section = (
      <Section title="Source" icon={GitCommitHorizontal} defaultExpanded={true}>
        <SourceBody state={state} templateImages={templateImages} />
      </Section>
    )
    return className ? <div className={className}>{section}</div> : section
  }

  if (variant === 'card') {
    return (
      <section
        className={clsx(
          'rounded-lg border border-theme-border bg-theme-surface p-4 shadow-theme-sm',
          className,
        )}
      >
        <div className="mb-3 flex min-w-0 items-center gap-2">
          <GitCommitHorizontal className="h-4 w-4 shrink-0 text-theme-text-secondary" aria-hidden />
          <h2 className="truncate text-[11px] font-semibold uppercase tracking-wide text-theme-text-secondary">
            Source
          </h2>
        </div>
        <SourceBody state={state} templateImages={templateImages} />
      </section>
    )
  }

  return (
    <div className={clsx('min-w-0', className)}>
      <div className="mb-2 text-xs font-medium text-theme-text-tertiary">Source</div>
      <SourceBody state={state} templateImages={templateImages} />
    </div>
  )
}
