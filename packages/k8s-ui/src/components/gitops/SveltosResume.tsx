import { controllerText } from './sveltos-source'
import type { SveltosPendingChange, SveltosResumePreview } from '../../types/sveltos'

const fields: Record<string, string> = {
  helmCharts: 'Helm charts', policyRefs: 'Policies', kustomizationRefs: 'Kustomizations',
  templateResourceRefs: 'Template sources', dependsOn: 'Dependencies', syncMode: 'Sync mode',
  stopMatchingBehavior: 'Cleanup', maxUpdate: 'Update limit', tier: 'Tier', patches: 'Patches',
  patchesFrom: 'Patch sources', validateHealths: 'Health checks', reloader: 'Reloader',
  continueOnConflict: 'Continue on conflict', continueOnError: 'Continue on error',
  extraLabels: 'Extra labels', extraAnnotations: 'Extra annotations', transitionFrom: 'Handover',
  preDeployChecks: 'Pre-deployment checks', preDeleteChecks: 'Pre-deletion checks', postDeleteChecks: 'Post-deletion checks',
  healthMonitoring: 'Health monitoring', driftExclusions: 'Drift exclusions', maxConsecutiveFailures: 'Failure limit',
}

const reasons: Record<string, string> = {
  ConfigurationChanged: 'Configuration changed',
  NotDeployed: 'Waiting for deployment',
  PendingRemoval: 'Waiting for removal',
  EvaluationFailed: 'Sveltos couldn’t check for changes',
}

export function formatPendingFeature(feature: Pick<SveltosPendingChange, 'reason' | 'message'>) {
  return controllerText([reasons[feature.reason], feature.message].filter(Boolean).join(' · '))
}

export function formatPendingItem(item: Pick<SveltosPendingChange, 'change' | 'kind' | 'namespace' | 'name' | 'detail' | 'required'>) {
  const name = [item.namespace, item.name].filter(Boolean).join('/')
  const subject = item.kind === 'HelmChart' ? 'Helm release' : item.kind
  if (item.change === 'Removed' && item.kind !== 'HelmChart') {
    return item.required
      ? `Sveltos couldn’t find required ${subject} ${name}. Restore it before resuming or deployment can fail.`
      : `${subject} ${name} is missing or no longer used`
  }
  const verb = item.change === 'Added' ? 'added' : item.change === 'Removed' ? 'marked for removal' : 'changed'
  const detail = controllerText(item.detail || '').replaceAll(' -> ', ' → ').replace('referenced in templateResourceRefs', 'used in a template')
  return [subject, name, verb].filter(Boolean).join(' ') + (detail ? ` (${detail})` : '')
}

/** `summarized`: the general summary of what resuming does is already shown above. */
export function SveltosResume({ preview, spec, dialog = false, summarized = false }: {
  preview: SveltosResumePreview
  spec?: { syncMode?: string }
  dialog?: boolean
  summarized?: boolean
}) {
  const { removals = [], leaving = [], joining = [], pending = [], changedFields = [], stillPaused, unreadable } = preview
  const dry = spec?.syncMode === 'DryRun'
  const once = spec?.syncMode === 'OneTime'
  const visible = dialog ? pending.slice(0, 5) : pending
  const moreChanges = pending.length + (preview.omittedChanges ?? 0) - visible.length
  const mixed = new Set([...leaving, ...joining, ...removals.flatMap(item => item.targets)].map(ref => ref.kind)).size > 1
  const clusters = (refs: typeof joining, total = refs.length) => {
    const names = refs.slice(0, dialog ? 4 : undefined).map(ref => `${mixed ? ref.kind + ' ' : ''}${ref.namespace}/${ref.name}`)
    if (total > names.length) names.push(`${total - names.length} more`)
    return names.join(', ')
  }
  const shown = dialog ? removals.slice(0, 4) : removals
  const moreRemovals = removals.length + (preview.omittedRemovals ?? 0) - shown.length
  const losing = leaving.filter(ref => !ref.keepsResources)
  const keeping = leaving.filter(ref => ref.keepsResources)
  return <div className="min-w-0 space-y-1 break-words text-sm text-theme-text-secondary">
    {losing.length > 0 && <p className="font-medium text-warning-text">
      {clusters(losing)} no longer {losing.length === 1 ? 'matches' : 'match'} and may lose deployed resources.
    </p>}
    {shown.length > 0 && <ul className="list-disc space-y-1 pl-4 font-medium text-warning-text">
      {shown.map((item, i) => <li key={i}>
        {item.kind === 'HelmChart' ? 'Helm release' : 'Resources from ' + item.kind} {[item.namespace, item.name].filter(Boolean).join('/')}
        {item.kind === 'HelmChart' ? ' may be uninstalled from ' : item.local ? ' may be removed from the management cluster, for ' : ' may be removed from '}
        {clusters(item.targets, item.clusters)}.
      </li>)}
      {moreRemovals > 0 && <li>{moreRemovals} more at risk</li>}
    </ul>}
    {preview.comparisonIncomplete && <p>Radar couldn’t compare every edited source. Resources may be removed.</p>}
    {!summarized && spec?.syncMode === 'ContinuousWithDriftDetection' && <p>Changes made directly on the clusters can be overwritten.</p>}
    {keeping.length > 0 && <p>
      {clusters(keeping)} no longer {keeping.length === 1 ? 'matches' : 'match'}{dry ? '.' : ' and will keep deployed resources.'}
    </p>}
    {joining.length > 0 && <p>{clusters(joining)} {joining.length === 1 ? 'now matches' : 'now match'}.</p>}
    {preview.matchesIncomplete && <p>Radar couldn’t check all cluster matches.</p>}
    {!!stillPaused && <p>{stillPaused} {stillPaused === 1 ? 'cluster stays' : 'clusters stay'} paused.</p>}
    {changedFields.length > 0 && <p>
      {dry ? 'Preview changes' : 'Profile edits'} · {changedFields.map(key => fields[key] ?? key.replace(/([A-Z])/g, ' $1').toLowerCase()).join(', ')}
    </p>}
    {(pending.length > 0 || moreChanges > 0) && <ul className="list-disc space-y-1 pl-4">
      {visible.map((change, i) => <li key={i} className={change.required ? 'text-warning-text' : undefined}>
        {change.name ? formatPendingItem(change) : [change.featureID, formatPendingFeature(change)].filter(Boolean).join(' · ')}
        {' · '}{change.clusters} {change.clusters === 1 ? 'cluster' : 'clusters'}
      </li>)}
      {moreChanges > 0 && <li>{moreChanges} more {moreChanges === 1 ? 'change' : 'changes'}</li>}
    </ul>}
    {!!unreadable && <p>Radar couldn’t read results for {unreadable} {unreadable === 1 ? 'cluster' : 'clusters'}.</p>}
    {preview.truncated && <p>Some changes couldn’t be listed.</p>}
    {once && <p>OneTime can retry all features if any are unfinished.</p>}
    {dry ? !summarized && <p>DryRun refreshes previews only.</p> : <p>
      {pending.length === 0 && !removals.length && !unreadable && 'No source changes recorded here. '}
      Sveltos can miss changes or take a few seconds to report them.
    </p>}
  </div>
}
