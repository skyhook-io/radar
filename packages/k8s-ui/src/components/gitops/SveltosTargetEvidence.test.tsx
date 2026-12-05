import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import fixture from './fixtures/sveltos-v1.18-eks.json'
import type { SveltosClusterRef, SveltosClusterSummary, SveltosProfile } from './sveltos'
import { indexSveltosConfigurations, indexSveltosReports, type SveltosClusterReport } from './sveltos-evidence'
import type { SveltosClusterConfiguration } from './sveltos-clusters'
import { SveltosSummaryFacts } from '../resources/renderers/SveltosRenderers'
import { SveltosPlanOverview, SveltosTargetEvidence, type SveltosTargetEvidenceSources } from './SveltosTargetEvidence'

const data = fixture as unknown as {
  profiles: SveltosProfile[]
  namespacedProfiles: SveltosProfile[]
  summaries: SveltosClusterSummary[]
  configurations: SveltosClusterConfiguration[]
  reports: SveltosClusterReport[]
}
const profile = (name: string) => [...data.profiles, ...data.namespacedProfiles].find(p => p.metadata.name === name)!
const spoke = (name: string): SveltosClusterRef => ({ apiVersion: 'lib.projectsveltos.io/v1beta1', kind: 'SveltosCluster', namespace: 'fleet', name })
const summary = (profileName: string, cluster: string) => data.summaries.find(s =>
  s.spec?.clusterName === cluster && s.metadata.ownerReferences?.some(o => o.uid === profile(profileName).metadata.uid))
const sources: SveltosTargetEvidenceSources = {
  configurations: { index: indexSveltosConfigurations(data.configurations) },
  reports: { index: indexSveltosReports(data.reports) },
}
const render = (name: string, cluster: string, with_: SveltosTargetEvidenceSources = sources) =>
  renderToStaticMarkup(<SveltosTargetEvidence profile={profile(name)} target={spoke(cluster)} summary={summary(name, cluster)} sources={with_} />)

describe('SveltosTargetEvidence', () => {
  it('shows a dry run plan with the ConfigMap change and withholds the Secret diff', () => {
    const html = render('team-quotas', 'spoke-a')
    expect(html).toContain('Dry-run plan: 2 updates')
    expect(html).toContain('ConfigMap platform-baseline/team-quotas')
    expect(html).toContain('Secret platform-baseline/quota-api-key')
    expect(html).toContain('Radar withholds this diff: it holds the contents of a Secret.')
    expect(html).not.toMatch(/c2Vjb25kLXJvdGF0aW9uLXZhbHVl|cm90YXRlZC1rZXktdmFsdWU/)
  })

  it('says why a plan is missing rather than showing none', () => {
    expect(render('team-quotas', 'spoke-a', { reports: { unavailable: "Radar couldn't read ClusterReports in fleet." } }))
      .toContain("Dry-run plan unavailable: Radar couldn&#x27;t read ClusterReports in fleet.")
  })

  it('lists what a profile applied, collapsed to a count', () => {
    const html = render('podinfo', 'spoke-a')
    expect(html).toContain('Applied: 1 Helm release')
    expect(html).toContain('aria-expanded="false"')
  })

  it('says when drift was last corrected in the target facts', () => {
    const html = renderToStaticMarkup(<SveltosSummaryFacts summary={summary('platform-guardrails', 'spoke-a')!} paused={false} />)
    expect(html).toContain('Drift last detected')
    expect(html).toContain('ConfigMap platform-guardrails/guardrails')
    expect(html).toContain('Sveltos has reapplied the profile since')
  })

  it('groups a fleet dry run by identical plans', () => {
    const reports = indexSveltosReports(data.reports)
    const html = renderToStaticMarkup(<SveltosPlanOverview profile={profile('team-quotas')} targets={[spoke('spoke-a'), spoke('spoke-b')]} reports={reports} />)
    expect(html).toContain('Same plan on all 2 clusters')
    expect(html).toContain('2 updates</span> on 2 clusters: spoke-a, spoke-b')
    const missing = renderToStaticMarkup(<SveltosPlanOverview profile={profile('team-quotas')} targets={[spoke('spoke-a'), spoke('spoke-c')]} reports={reports} />)
    expect(missing).toContain('2 different plans across 2 clusters')
    expect(missing).toContain('Plan pending</span> on 1 cluster: spoke-c')
  })
})
