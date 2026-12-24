import { Boxes, Package, Timer } from 'lucide-react'
import type { SveltosResourceFacts } from '../../types/sveltos'
import { Section } from '../ui/drawer-components'
import { TimeValue } from '../ui/ScheduleValue'
import { Badge } from '../ui/Badge'

export function SveltosTargetDiagnostics({ data, facts }: { data: any; facts: SveltosResourceFacts }) {
  const { featureSummaries = [], helmReleaseSummaries = [], pendingFeatures = [] } = data.status ?? {}
  const helm = featureSummaries.find((f: any) => f.featureID === 'Helm')
  const dryRun = data.spec?.clusterProfileSpec?.syncMode === 'DryRun'
  return <div className="space-y-4 text-sm break-words">
    <Section title="Features" icon={Boxes}>
      {!facts.features && 'Not reported'}
      {Object.entries(facts.features ?? {}).map(([id, state]) => {
        const feature = featureSummaries.find((f: any) => f.featureID === id)
        const failed = state.startsWith('Failed')
        const applied = state === 'Provisioned' && !dryRun
        const severity = failed ? 'error' : state === 'Blocked' ? 'warning' : applied ? 'success' : state === 'Dry run' ? 'info' : 'neutral'
        return <div key={id} className="space-y-1 py-1">
          <div className="flex items-center gap-2">
            <strong>{id}</strong>
            <Badge severity={severity}>{state}</Badge>
          </div>
          {feature?.lastAppliedTime && (applied || failed) && <p className="text-xs text-theme-text-tertiary">
            {applied ? 'Last applied' : 'Last attempt'} <TimeValue timestamp={feature.lastAppliedTime} />
          </p>}
          {state !== 'Dry run' && <>
            {feature?.failureReason && <p>{feature.failureReason}</p>}
            {feature?.failureMessage && <p className="whitespace-pre-wrap">{feature.failureMessage.trim()}</p>}
            {failed && !feature?.failureMessage && !feature?.failureReason && <p>Reason not reported.</p>}
          </>}
        </div>
      })}
    </Section>
    {helmReleaseSummaries.length > 0 && <Section title="Helm releases" icon={Package}>
      {helmReleaseSummaries.map((release: any, i: number) => {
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
          {conflict && <p className="whitespace-pre-wrap">{release.conflictMessage?.trim() || 'Another profile manages this release. Holder not reported.'}</p>}
          {message && !repeated && <p className="whitespace-pre-wrap">{message.trim()}</p>}
        </div>
      })}
    </Section>}
    {facts.paused && pendingFeatures.length > 0 && <Section title="Pending changes" icon={Timer}>
      {pendingFeatures.map((feature: any, i: number) => <div key={i}>
        <strong>{feature.featureID}</strong> {[feature.reason, feature.message].filter(Boolean).join(' · ')}
        {feature.items?.map((item: any, j: number) => <p key={j}>{[item.change, item.kind, [item.namespace, item.name].filter(Boolean).join('/'), item.detail].filter(Boolean).join(' ')}</p>)}
        {feature.itemsTruncated && <p>Sveltos omitted additional changes.</p>}
      </div>)}
    </Section>}
  </div>
}
