import { useMemo, type ReactNode } from 'react'
import type { YamlPreviewResult } from './YamlReview'
import { parseAllDocuments } from 'yaml'
import { splitYamlDocuments } from '../../utils/yaml'
import { apiVersionToGroup } from '../../utils/navigation'
import { resourceKey } from '../../utils/resource-refs'
import { getCrossplanePauseState, isComposite, isCrossplanePaused, isManagedResource } from '../resources/resource-utils-crossplane'
import { AlertBanner } from './drawer-components'

const crossplaneFinalizers = new Set([
  'finalizer.managedresource.crossplane.io',
  'composite.apiextensions.crossplane.io',
  'finalizer.apiextensions.crossplane.io',
])

function isCrossplaneOperationResource(data: any): boolean {
  return isManagedResource(data) || isComposite(data) || getCrossplanePauseState(data) === 'acknowledged'
}

function isAnnotatedCrossplanePause(data: any): boolean {
  return isCrossplanePaused(data) && isCrossplaneOperationResource(data)
}

function resourceNames(resources: any[]): string {
  const names = resources.slice(0, 5).map(data => {
    const label = data.metadata?.name || data.metadata?.generateName || 'Unnamed'
    return `${data.kind ?? 'Resource'} ${data.metadata?.namespace ? `${data.metadata.namespace}/` : ''}${label}`
  })
  if (resources.length > 5) names.push(`and ${resources.length - 5} more`)
  return names.join(', ')
}

export function CrossplaneDeleteNotice({ resources, force = false }: { resources: any[]; force?: boolean }) {
  const paused = resources.filter(isAnnotatedCrossplanePause)
  if (paused.length === 0) return null
  const blocked = paused.filter(data =>
    data.metadata?.finalizers?.some((finalizer: string) => crossplaneFinalizers.has(finalizer)),
  )
  const forceTargets = paused.filter(data => data.metadata?.finalizers?.length > 0)
  const alreadyDeleting = blocked.some(data => data.metadata?.deletionTimestamp)
  if (force ? forceTargets.length === 0 : blocked.length === 0) {
    return <p className="text-xs text-theme-text-secondary">
      Reconciliation pause is requested for {resourceNames(paused)}. The pause annotation alone does not block Kubernetes deletion; remaining finalizers determine whether cleanup must finish first.
    </p>
  }
  return <AlertBanner
    variant="warning"
    className="mb-2"
    title={force ? 'Force delete bypasses controller cleanup' : alreadyDeleting ? 'Deletion requested while reconciliation is paused' : 'Pause can hold deletion in Terminating'}
    message={<>
      {force
        ? resources.length === 1
          ? <p>Reconciliation pause is requested for {resourceNames(forceTargets)}. This resource has finalizers.</p>
          : <p>Of {resources.length} selected resources, {forceTargets.length} {forceTargets.length === 1 ? 'has' : 'have'} pause requested and finalizers: {resourceNames(forceTargets)}.</p>
        : resources.length === 1
          ? <p>Pause requested on {resourceNames(blocked)}. This resource holds a Crossplane finalizer.</p>
          : <p>Of {resources.length} selected resources, {blocked.length} {blocked.length === 1 ? 'has' : 'have'} pause requested and {blocked.length === 1 ? 'holds' : 'hold'} a Crossplane finalizer: {resourceNames(blocked)}.</p>}
      {force ? <p className="mt-1">Force delete strips finalizers and can leave external or related resources behind. It does not resume reconciliation or guarantee what other controllers will delete.</p> : <p className="mt-1">{alreadyDeleting ? resources.length === 1 ? 'Deletion has already been requested.' : 'Some deletions have already been requested.' : 'Kubernetes can accept the deletion request.'} The pause annotation tells {blocked.length === 1 ? 'this resource’s controller' : 'these resources’ controllers'} to defer finalizer cleanup. Removing the pause requests resumption and may allow pending work, including deletion under {blocked.length === 1 ? 'its policies' : 'their policies'}.</p>}
    </>}
  />
}

const CROSSPLANE_PAUSED_ANNOTATION = 'crossplane.io/paused'

function targetIdentity(data: any): string | null {
  const name = data?.metadata?.name
  if (typeof name !== 'string' || name.length === 0) return null
  const group = typeof data?.apiVersion === 'string' ? apiVersionToGroup(data.apiVersion) : ''
  return resourceKey(group, data?.kind ?? '', data?.metadata?.namespace ?? '', name)
}

function uniqueTargets(items: any[]): any[] {
  const seen = new Set<string>()
  return items.filter(item => {
    const key = targetIdentity(item)
    if (key === null) return true
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
}

function identitySet(items: any[]): Set<string> {
  const keys = new Set<string>()
  for (const item of items) {
    const key = targetIdentity(item)
    if (key !== null) keys.add(key)
  }
  return keys
}

function isPauseAnnotationOmitted(data: any): boolean {
  return data?.metadata?.annotations?.[CROSSPLANE_PAUSED_ANNOTATION] === undefined
}

function isExplicitNonPausingValue(data: any): boolean {
  return !isCrossplanePaused(data) && !isPauseAnnotationOmitted(data)
}

type PreviewOutcome = 'kept' | 'requested' | 'cleared'

interface ApplyPreviewSummary {
  kept: any[]
  requested: any[]
  cleared: any[]
  conflicting: any[]
}

function groupPreviewOutcomes(entries: Array<{ outcome: PreviewOutcome; resource: any }>): ApplyPreviewSummary {
  const kept: any[] = []
  const requested: any[] = []
  const cleared: any[] = []
  const conflicting: any[] = []
  const byKey = new Map<string, { outcomes: Set<PreviewOutcome>; resource: any }>()
  const unnamed: Array<{ outcome: PreviewOutcome; resource: any }> = []

  for (const entry of entries) {
    const key = targetIdentity(entry.resource)
    if (key === null) {
      unnamed.push(entry)
      continue
    }
    const existing = byKey.get(key)
    if (existing) {
      existing.outcomes.add(entry.outcome)
    } else {
      byKey.set(key, { outcomes: new Set([entry.outcome]), resource: entry.resource })
    }
  }

  const pushOutcome = (outcome: PreviewOutcome, resource: any) => {
    if (outcome === 'kept') kept.push(resource)
    else if (outcome === 'requested') requested.push(resource)
    else cleared.push(resource)
  }

  for (const { outcomes, resource } of byKey.values()) {
    if (outcomes.size > 1) conflicting.push(resource)
    else pushOutcome([...outcomes][0], resource)
  }
  for (const entry of unnamed) pushOutcome(entry.outcome, entry.resource)

  return { kept, requested, cleared, conflicting }
}

function ApplyNoticeBody({
  resources,
  unknownResources = [],
  omissionUnverified = false,
  preview,
  children,
}: {
  resources: any[]
  unknownResources?: any[]
  omissionUnverified?: boolean
  preview?: ApplyPreviewSummary
  children?: ReactNode
}) {
  const paused = uniqueTargets(resources.filter(isAnnotatedCrossplanePause))
  const unknown = uniqueTargets(unknownResources)
  if (paused.length === 0 && unknown.length === 0) return null

  const kept = preview?.kept ?? []
  const requested = preview?.requested ?? []
  const cleared = preview?.cleared ?? []
  const conflicting = preview?.conflicting ?? []
  const previewItems = [...kept, ...requested, ...cleared, ...conflicting]

  const pausedKeys = identitySet(paused)
  const pausedRefs = new Set(paused)
  const unknownKeys = identitySet(unknown)
  const unknownRefs = new Set(unknown)
  const previewKeys = identitySet(previewItems)
  const previewRefs = new Set(previewItems)

  const inSet = (keys: Set<string>, refs: Set<any>, data: any) => {
    const key = targetIdentity(data)
    return (key !== null && keys.has(key)) || refs.has(data)
  }

  // Deduplicate overlapping named targets (and identical unnamed object refs)
  // so each resource, deferral rule, and caveat appears at most once.
  const unlistedPaused = paused.filter(data => !inSet(previewKeys, previewRefs, data))
  const pausedVerified = unlistedPaused.filter(data => !inSet(unknownKeys, unknownRefs, data))
  const pausedUnverified = unlistedPaused.filter(data => inSet(unknownKeys, unknownRefs, data))
  const additionalUnknown = unknown.filter(data => !inSet(pausedKeys, pausedRefs, data))

  const showOmissionCaveat = Boolean(
    omissionUnverified || unknownResources.some(isPauseAnnotationOmitted),
  )
  const explicitUnpauseTargets = uniqueTargets(unknownResources.filter(isExplicitNonPausingValue))

  const hasPreview = previewItems.length > 0
  const hasPausedLine = pausedVerified.length > 0 || pausedUnverified.length > 0
  const isMixedBatch = paused.length > 0 && additionalUnknown.length > 0
  const pausedLineText = pausedVerified.length > 0 && pausedUnverified.length > 0
    ? `${resourceNames(pausedVerified)}; ${resourceNames(pausedUnverified)} (live pause state is unverified)`
    : pausedUnverified.length > 0
      ? `${resourceNames(pausedUnverified)} (live pause state is unverified)`
      : resourceNames(pausedVerified)
  const inlinePausedInDeferral = isMixedBatch && !hasPreview && hasPausedLine
  const deferralSubject = inlinePausedInDeferral
    ? pausedLineText
    : resourceNames(paused)

  return <AlertBanner
    variant="info"
    className="mb-2"
    title={paused.length > 0 ? 'Pause affects reconciliation' : 'Existing pause state is unknown'}
    message={<>
      {kept.length > 0 && <p>Server preview keeps the pause request on {resourceNames(kept)}.</p>}
      {requested.length > 0 && <p className={kept.length > 0 ? 'mt-1' : undefined}>Server preview requests a pause on {resourceNames(requested)}.</p>}
      {cleared.length > 0 && <p className={kept.length > 0 || requested.length > 0 ? 'mt-1' : undefined}>Server preview clears the pause request on {resourceNames(cleared)}.</p>}
      {conflicting.length > 0 && <p className={kept.length > 0 || requested.length > 0 || cleared.length > 0 ? 'mt-1' : undefined}>Server preview has conflicting pause outcomes for {resourceNames(conflicting)}.</p>}
      {hasPausedLine && !inlinePausedInDeferral && (
        <p className={hasPreview ? 'mt-1' : undefined}>{pausedLineText}.</p>
      )}
      {!inlinePausedInDeferral && additionalUnknown.length > 0 && (
        <p className={hasPreview || hasPausedLine ? 'mt-1' : undefined}>
          {pausedUnverified.length > 0
            ? `Also unverified: ${resourceNames(additionalUnknown)}.`
            : `Live pause state is unverified for ${resourceNames(additionalUnknown)}.`}
        </p>
      )}
      {paused.length > 0 ? (
        <p className={inlinePausedInDeferral ? undefined : 'mt-1'}>
          {isMixedBatch
            ? `A pause defers reconciliation for ${deferralSubject}.`
            : `A pause defers ${paused.length === 1 ? 'this resource’s' : 'these resources’'} reconciliation.`} Kubernetes can still accept edits, and other resources&apos; controllers may continue independently. Removing <code>crossplane.io/paused</code> requests resumption and may allow pending work, including deletion.
        </p>
      ) : (
        <p className="mt-1">
          If <code>crossplane.io/paused</code> is <code>&quot;true&quot;</code> on an existing resource, its controller defers reconciliation.
        </p>
      )}
      {inlinePausedInDeferral && additionalUnknown.length > 0 && (
        <p className="mt-1">
          {pausedUnverified.length > 0
            ? `Also unverified: ${resourceNames(additionalUnknown)}.`
            : `Live pause state is unverified for ${resourceNames(additionalUnknown)}.`}
        </p>
      )}
      {explicitUnpauseTargets.length > 0 && (
        <p className="mt-1">
          If {resourceNames(explicitUnpauseTargets)} {explicitUnpauseTargets.length === 1 ? 'is' : 'are'} currently paused, applying this change can lift the pause and allow pending work, including deletion.
        </p>
      )}
      {showOmissionCaveat && (
        <p className="mt-1">
          Omitting <code>crossplane.io/paused</code> from server-side apply YAML does not guarantee removing a live pause — and if applying does remove it, pending work (including deletion) may proceed.
        </p>
      )}
      {children}
    </>}
  />
}

export function CrossplaneApplyNotice({ resources, unknownResources = [], children }: { resources: any[]; unknownResources?: any[]; children?: ReactNode }) {
  return <ApplyNoticeBody resources={resources} unknownResources={unknownResources}>{children}</ApplyNoticeBody>
}

function yamlObjects(yaml: string): any[] {
  try {
    return parseAllDocuments(yaml).map(document => document.errors.length ? null : document.toJS({ maxAliasCount: 100 }))
  } catch {
    return []
  }
}

export function CrossplaneYamlApplyNotice({ yaml, baselineYaml = '', baselineUnavailable = false, previewDocuments, mode = 'apply', resourceData }: {
  yaml: string
  baselineYaml?: string
  baselineUnavailable?: boolean
  previewDocuments?: YamlPreviewResult[]
  mode?: 'apply' | 'create' | 'update'
  resourceData?: unknown
}) {
  const context = useMemo(() => {
    const submitted = splitYamlDocuments(yaml).map(document => document.content)
    const original = splitYamlDocuments(baselineYaml).map(document => document.content)
    const matchesTarget = (data: any, target: any) => {
      if (!data || !target || typeof data.apiVersion !== 'string' || typeof target.apiVersion !== 'string') return false
      const key = targetIdentity(data)
      return key !== null && key === targetIdentity(target)
    }
    const pairs = (previewDocuments
      ? previewDocuments.map(preview => ({
          after: yamlObjects(preview.predictedYaml || preview.submittedYaml || submitted[preview.index] || '')[0],
          before: yamlObjects(preview.baselineYaml || original[preview.index] || '')[0],
          preview,
        }))
      : Array.from({ length: Math.max(submitted.length, original.length) }, (_, index) => ({
          after: yamlObjects(submitted[index] || '')[0],
          before: yamlObjects(original[index] || '')[0],
          preview: undefined,
        }))).map(pair => matchesTarget(pair.before, pair.after) ? pair : { ...pair, before: undefined })
    const rawSource = pairs.length === 1 && isAnnotatedCrossplanePause(resourceData) ? resourceData as any : undefined
    const matchesRaw = (data: any) => matchesTarget(data, rawSource)
    const rawPause = matchesRaw(pairs[0]?.after) ? rawSource : undefined
    const hasPause = (data: any) => isCrossplanePaused(data) && (isCrossplaneOperationResource(data) || Boolean(rawPause && matchesRaw(data)))

    const resources: any[] = []
    const unknownResources: any[] = []
    const previewEntries: Array<{ outcome: PreviewOutcome; resource: any }> = []
    let omissionUnverified = false

    for (const pair of pairs) {
      const afterPaused = hasPause(pair.after)
      const beforePaused = hasPause(pair.before)
      const pausedSource = afterPaused ? pair.after : beforePaused ? pair.before : undefined
      if (pausedSource) {
        resources.push(isAnnotatedCrossplanePause(pausedSource) ? pausedSource : rawPause)
      }
      // Server-side dry-run can return predictedYaml alongside status === 'unavailable'
      // when Kubernetes accepts the dry-run but Radar cannot read the live resource.
      const unavailableWithoutBaseline = pair.preview?.status === 'unavailable'
        && !pair.preview.baselineYaml
        && !pair.before
        && pair.preview.action !== 'create'
      if (
        mode !== 'create'
        && (baselineUnavailable || unavailableWithoutBaseline)
        && pair.after
        && (isCrossplaneOperationResource(pair.after) || Boolean(rawPause && matchesRaw(pair.after)))
      ) {
        unknownResources.push(pair.after)
      }
      if (pair.preview?.predictedYaml && !unavailableWithoutBaseline) {
        if (beforePaused && afterPaused) previewEntries.push({ outcome: 'kept', resource: pair.after })
        else if (!beforePaused && afterPaused) previewEntries.push({ outcome: 'requested', resource: pair.after })
        else if (beforePaused && !isCrossplanePaused(pair.after)) previewEntries.push({ outcome: 'cleared', resource: pair.before })
      } else if (beforePaused && isPauseAnnotationOmitted(pair.after)) {
        omissionUnverified = true
      }
    }

    return { resources, unknownResources, preview: groupPreviewOutcomes(previewEntries), omissionUnverified }
  }, [yaml, baselineYaml, baselineUnavailable, previewDocuments, mode, resourceData])
  return (
    <ApplyNoticeBody
      resources={context.resources}
      unknownResources={context.unknownResources}
      omissionUnverified={context.omissionUnverified}
      preview={context.preview}
    />
  )
}
