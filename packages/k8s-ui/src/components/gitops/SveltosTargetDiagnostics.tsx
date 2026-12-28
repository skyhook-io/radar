import { controllerText } from './sveltos-source'
import { formatPendingItem, formatPendingFeature } from './SveltosResume'
import { Boxes, Package, Timer } from 'lucide-react'
import type { SveltosResourceFacts } from '../../types/sveltos'
import { formatResourceActionObject } from '../../utils/resource-actions'
import { Disclosure } from '../ui/Disclosure'
import { Section } from '../ui/drawer-components'
import { TimeValue } from '../ui/ScheduleValue'
import { Badge } from '../ui/Badge'

// Errors kept in these states describe an earlier attempt. A feature being removed can report a current one.
const OLD_FEATURE_ERROR = ['Blocked', 'Provisioning', 'Dry run']
const REMOVING = ['Removing', 'AgentRemoving', 'Removed']
const OLD_RELEASE_ERROR = [...OLD_FEATURE_ERROR, ...REMOVING]

export function SveltosTargetDiagnostics({ data, facts }: { data: any; facts: SveltosResourceFacts }) {
  const { featureSummaries = [], helmReleaseSummaries = [], pendingFeatures = [] } = data.status ?? {}
  const releases = OLD_RELEASE_ERROR.includes(facts.features?.Helm ?? '')
    ? helmReleaseSummaries.filter((r: any) => !r.failureMessage && r.status !== 'Conflict')
    : helmReleaseSummaries
  const helm = featureSummaries.find((f: any) => f.featureID === 'Helm')
  const dryRun = data.spec?.clusterProfileSpec?.syncMode === 'DryRun'
  return <div className="space-y-4 text-sm break-words">
    <Section title="Features" icon={Boxes}>
      {!facts.features && 'Not reported'}
      {Object.entries(facts.features ?? {}).map(([id, state]) => {
        const feature = featureSummaries.find((f: any) => f.featureID === id)
        const failed = state.startsWith('Failed')
        const applied = state === 'Provisioned' && !dryRun
        const stopped = failed && !dryRun && feature?.status === 'FailedNonRetriable'
        const drift = feature?.driftHistory
        const queued = !dryRun && ((feature?.status === 'Provisioning' && feature.hash == null) ||
          (id === 'Helm' && !REMOVING.includes(state) && helmReleaseSummaries.some((release: any) => release.status === 'Managing' && release.needsRedeploy)))
        const changes = (drift?.resources ?? []).map((r: any, i: number) => <p key={i}>
          {formatResourceActionObject(r)} {r.helmReleaseName && <>· Helm release {r.helmReleaseNamespace}/{r.helmReleaseName} </>}
          · <TimeValue timestamp={r.detectedTime} />
        </p>)
        const severity = failed ? 'error' : state === 'Blocked' ? 'warning' : applied ? 'success' : state === 'Dry run' ? 'info' : 'neutral'
        return <div key={id} className="space-y-1 py-1">
          <div className="flex items-center gap-2">
            <strong>{id}</strong>
            <Badge severity={severity}>{stopped ? 'Failed · retries stopped' : state}</Badge>
          </div>
          {failed && feature?.consecutiveFailures >= 2 && <p>Failed {feature.consecutiveFailures.toLocaleString()} times in a row</p>}
          {feature?.lastAppliedTime && (applied || failed) && <p className="text-xs text-theme-text-tertiary">
            {applied ? 'Last applied' : 'Last attempt'} <TimeValue timestamp={feature.lastAppliedTime} />
          </p>}
          {drift?.lastDetectedTime && <div className="space-y-1 text-theme-text-secondary">
            <p>Changed on the cluster</p>
            {!drift.resources?.some((r: any) => r.detectedTime === drift.lastDetectedTime) && <p>
              Sveltos didn’t record which object changed. <TimeValue timestamp={drift.lastDetectedTime} />
            </p>}
            {changes.slice(0, 3)}
            {changes.length > 3 && <Disclosure summary={`${changes.length - 3} more ${changes.length === 4 ? 'object' : 'objects'}`}>
              <div className="space-y-1 pt-1">{changes.slice(3)}</div>
            </Disclosure>}
            {drift.truncated && <p>Sveltos omitted some changed objects.</p>}
            {queued && <p className={facts.paused ? 'text-warning-text' : undefined}>
              Redeploy pending.{facts.paused && ' Resuming can overwrite changes on the cluster.'}
            </p>}
            {applied && !queued && <p>Sveltos has redeployed since the latest change.</p>}
          </div>}
          {!OLD_FEATURE_ERROR.includes(state) && <>
            {feature?.failureReason && <p>{controllerText(feature.failureReason)}</p>}
            {feature?.failureMessage && <p className="whitespace-pre-wrap">{controllerText(feature.failureMessage.trim())}</p>}
            {failed && !feature?.failureMessage && !feature?.failureReason && <p>Reason not reported.</p>}
          </>}
        </div>
      })}
    </Section>
    {releases.length > 0 && <Section title="Helm releases" icon={Package}>
      {releases.map((release: any, i: number) => {
        const conflict = release.status === 'Conflict'
        const message = release.failureMessage
        const releaseID = `${release.releaseNamespace}/${release.releaseName}`
        const repeated = message && helm?.failureMessage?.endsWith(`releaseNamespace=${release.releaseNamespace}, releaseName=${release.releaseName}: ${message}`)
        return <div key={i} className="space-y-1 py-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono">{releaseID}</span>
            <Badge severity={release.failureMessage ? 'error' : conflict ? 'warning' : 'neutral'}>
              {release.failureMessage ? 'Reconciliation failed' : conflict && dryRun ? 'Would conflict' : release.status || 'Not reported'}
            </Badge>
            {release.chartVersion}
          </div>
          {release.status === 'Managing' && (release.latestVersion || release.latestPatchVersion) && <p className="text-xs text-theme-text-secondary">
            Newer chart available · {release.latestVersion || release.latestPatchVersion}
            {release.latestPatchVersion && release.latestPatchVersion !== release.latestVersion && release.latestVersion &&
              <> · Patch {release.latestPatchVersion}</>}
          </p>}
          {conflict && <p className="whitespace-pre-wrap">{release.conflictMessage?.trim() ? controllerText(release.conflictMessage.trim()) : 'Another profile manages this release. Holder not reported.'}</p>}
          {message && !repeated && <p className="whitespace-pre-wrap">{controllerText(message.trim())}</p>}
        </div>
      })}
    </Section>}
    {facts.paused && pendingFeatures.length > 0 && <Section title="Pending changes" icon={Timer}>
      {pendingFeatures.map((feature: any, i: number) => <div key={i}>
        <strong>{feature.featureID}</strong> {formatPendingFeature(feature)}
        {feature.items?.map((item: any, j: number) => <p key={j}>{formatPendingItem(item)}</p>)}
        {feature.itemsTruncated && <p>Sveltos omitted additional changes.</p>}
      </div>)}
    </Section>}
  </div>
}
