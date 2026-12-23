import { describe, expect, it } from 'vitest'
import { ApiError } from '../../api/client'
import { hasVulnerabilityReports, isKindUnknown, parseWorkloadParam, vulnerabilitiesPath, workloadParam } from '../../api/vulnerabilities'
import { exposedCountTip, exposureGapSentence, exposureUnknownIn, feedNote, feedStatusText, findingsCertainty, intelNotes, gapSentence, imageParts, riskBadgeLabel, riskBadgeSummary, riskEntries, riskEvidence, RISK_WHY, routesTip, workloadNamesTip } from './parts'
import { moreFiltersLabel, severityFilterLabel } from './filters'
import type { RiskyWorkload } from '../../api/vulnerabilities'

describe('vulnerabilities helpers', () => {
  it('builds the request from filters', () => {
    expect(vulnerabilitiesPath({ view: 'cve', namespaces: ['shop', 'prod'], severities: ['critical', 'high'], fixableOnly: true, query: ' zlib ' }))
      .toBe('/vulnerabilities?view=cve&namespaces=shop%2Cprod&severity=critical%2Chigh&fixable=1&q=zlib')
    expect(vulnerabilitiesPath({ view: 'image', workload: { kind: 'Deployment', namespace: 'shop', name: 'web' } }))
      .toBe('/vulnerabilities?view=image&workloadKind=Deployment&workloadNamespace=shop&workloadName=web')
    expect(vulnerabilitiesPath({ view: 'fix', exposed: true })).toBe('/vulnerabilities?view=fix&exposed=1')
    expect(vulnerabilitiesPath({ view: 'fix', exposed: false })).toBe('/vulnerabilities?view=fix')
  })

  it('round-trips the workload filter and rejects anything else', () => {
    const w = { kind: 'Deployment', namespace: 'shop', name: 'checkout' }
    expect(parseWorkloadParam(workloadParam(w))).toEqual(w)
    expect(parseWorkloadParam('checkout')).toBeUndefined()
    expect(parseWorkloadParam('Deployment//checkout')).toBeUndefined()
    expect(parseWorkloadParam(null)).toBeUndefined()
  })

  it('reads a 404 as no scanner only when the handler says the kind is unknown', () => {
    expect(isKindUnknown(new ApiError('no kind', 404, { error_code: 'kind_unknown' }))).toBe(true)
    expect(isKindUnknown(new ApiError('not found', 404))).toBe(false)
    expect(isKindUnknown(new ApiError('boom', 500, { error_code: 'kind_unknown' }))).toBe(false)
  })

  it('detects the report kind by group and plural, not by kind name alone', () => {
    expect(hasVulnerabilityReports(undefined)).toBe(false)
    expect(hasVulnerabilityReports([{ name: 'vulnerabilityreports', kind: 'VulnerabilityReport', group: 'example.com', version: 'v1', namespaced: true, verbs: [], isCrd: true }])).toBe(false)
    expect(hasVulnerabilityReports([{ name: 'vulnerabilityreports', kind: 'VulnerabilityReport', group: 'aquasecurity.github.io', version: 'v1alpha1', namespaced: true, verbs: [], isCrd: true }])).toBe(true)
  })

  it('names withheld namespaces and says counts cover the rest', () => {
    expect(gapSentence([])).toBeNull()
    expect(gapSentence([{ code: 'user_forbidden', namespaces: { count: 2, names: ['a', 'b'] } }]))
      .toBe("Your access doesn't include the reports in 2 namespaces (a, b). Counts cover the rest.")
    const unknown = { extent: 'unknown' }
    expect(gapSentence([{ code: 'radar_namespace_not_collected', kinds: { count: 1, names: [{ kind: 'VulnerabilityReport', group: 'aquasecurity.github.io' }] }, namespaces: unknown }]))
      .toBe("Radar doesn't collect reports in some namespaces. Counts cover the rest.")
    expect(gapSentence([{ code: 'user_forbidden', kinds: { count: 1, names: [{ kind: 'Pod' }] }, namespaces: { count: 1, names: ['kube-system'] } }]))
      .toBe("Your access doesn't include some Pods in 1 namespace (kube-system); their scans aren't counted. Counts cover the rest.")
    // Without ReplicaSets only the workload names change; every count holds.
    expect(gapSentence([{ code: 'radar_kind_not_collected', kinds: { count: 1, names: [{ kind: 'ReplicaSet', group: 'apps' }] }, namespaces: unknown }]))
      .toBe("Radar doesn't collect ReplicaSets, so Deployments there are named and counted by their ReplicaSets.")
    // A ReplicaSet the caller may not read withholds its scans.
    expect(gapSentence([{ code: 'user_forbidden', kinds: { count: 1, names: [{ kind: 'ReplicaSet', group: 'apps' }] }, namespaces: { count: 1, names: ['shop'] } }]))
      .toBe("Your access doesn't include some ReplicaSets in 1 namespace (shop); their scans aren't counted. Counts cover the rest.")
  })

  it('keeps totals exact when only rows are capped or names change', () => {
    const summary = { imagesScanned: 3, imagesUnscanned: 0 } as Parameters<typeof findingsCertainty>[0]['summary']
    const coverage = { complete: false, gaps: [], inactiveReports: 0, rowsOmitted: 40 }
    expect(findingsCertainty({ summary, coverage })).toBe('exact')
    const rs = { code: 'radar_kind_not_collected', kinds: { count: 1, names: [{ kind: 'ReplicaSet' }] } }
    expect(findingsCertainty({ summary, coverage: { ...coverage, gaps: [rs] } })).toBe('exact')
    expect(findingsCertainty({ summary, coverage: { ...coverage, gaps: [{ code: 'user_forbidden' }] } })).toBe('lower_bound')
    expect(findingsCertainty({ summary, coverage: { ...coverage, gaps: [{ ...rs, code: 'user_forbidden' }] } })).toBe('lower_bound')
  })

  it('leads an image with the part that tells images apart', () => {
    expect(imageParts('us-central1-docker.pkg.dev/online-boutique-ci/microservices-demo/currencyservice:v0.10.7'))
      .toEqual({ name: 'currencyservice:v0.10.7', path: 'us-central1-docker.pkg.dev/online-boutique-ci/microservices-demo' })
    expect(imageParts('redis:alpine')).toEqual({ name: 'redis:alpine', path: '' })
    expect(imageParts('ghcr.io/acme/app:1@sha256:abc').name).toBe('app:1')
  })

  const w = (name: string, container = 'app', namespace = 'shop') => ({ kind: 'Deployment', group: 'apps', namespace, name, container })
  const route = { via: 'LoadBalancer', namespace: 'kube-system', name: 'traefik' }

  it('names a row\'s workloads once each, for its count\'s tooltip', () => {
    expect(workloadNamesTip([w('a'), w('a', 'sidecar'), w('b')])).toBe('a and b, in 1 namespace')
    // Same name in another namespace is another workload.
    expect(workloadNamesTip([w('a'), w('a', 'app', 'other')])).toBe('a and a, in 2 namespaces')
    expect(workloadNamesTip([w('a'), w('b'), w('c')], { total: 8, listed: 2 })).toBe('a, b and 6 more, in at least 1 namespace')
    expect(workloadNamesTip([w('a'), w('b')], { capped: true })).toBe('a, b and more, in at least 1 namespace')
    expect(workloadNamesTip([])).toBeUndefined()
    // Exposed first, then the ones behind the risk badge, so both are named.
    const first = [(x: { name: string }) => x.name === 'd', (x: { name: string }) => x.name === 'e']
    expect(workloadNamesTip([w('a'), w('b'), w('c'), w('d'), w('e')], { listed: 2, first })).toBe('d, e and 3 more, in 1 namespace')
  })

  it('leads the risk badge with the most serious factor and counts every other one', () => {
    expect(riskBadgeLabel(['mayRunAsRoot', 'privileged', 'hostPort'])).toBe('Privileged +2')
    expect(riskBadgeLabel(['runsAsRoot', 'hostAccess'])).toBe('Host access +1')
    expect(riskBadgeLabel(['runsAsRoot'])).toBe('Runs as root')
    // Common factors alone bring no badge, unless the risk filter selects one.
    expect(riskBadgeLabel(['mayRunAsRoot', 'hostPort'])).toBeNull()
    expect(riskBadgeLabel(['mayRunAsRoot', 'hostPort'], new Set(['hostPort']))).toBe('Host port +1')
    expect(riskBadgeLabel(undefined)).toBeNull()
  })

  it('names the risk badge for what it holds, one factor or how many more', () => {
    expect(riskBadgeSummary(['privileged'])).toBe('Privileged')
    expect(riskBadgeSummary(['privileged', 'hostPort'])).toBe('Privileged and 1 more risky setting')
    expect(riskBadgeSummary(['mayRunAsRoot', 'privileged', 'hostPort', 'hostAccess', 'runsAsRoot', 'privilegeEscalation'])).toBe('Privileged and 5 more risky settings')
    expect(riskBadgeSummary(['mayRunAsRoot', 'hostPort'])).toBeNull()
    expect(riskBadgeSummary(['mayRunAsRoot', 'hostPort'], new Set(['hostPort']))).toBe('Host port and 1 more risky setting')
  })

  // Settings in the words pkg/audit's PodRisks writes them.
  const agent: RiskyWorkload = {
    kind: 'DaemonSet', group: 'apps', namespace: 'kube-system', name: 'node-agent',
    factors: ['privileged', 'hostAccess', 'runsAsRoot', 'dangerousCapabilities', 'privilegeEscalation', 'hostPort'],
    settings: [
      { factor: 'privileged', check: 'privileged', message: 'Container "agent" runs in privileged mode' },
      { factor: 'hostAccess', check: 'hostNetwork', message: 'Pod uses host network' },
      { factor: 'hostAccess', check: 'hostPID', message: 'Pod uses host PID namespace' },
      { factor: 'hostAccess', check: 'dockerSocketMount', message: 'Volume "sock" mounts container runtime socket /var/run/docker.sock' },
      { factor: 'hostAccess', check: 'sensitiveHostPath', message: 'Volume "root" mounts the entire host root filesystem' },
      { factor: 'runsAsRoot', check: 'runAsRoot', message: 'Container "agent" runs as root (runAsUser: 0)' },
      { factor: 'dangerousCapabilities', check: 'dangerousCapabilities', message: 'Container "agent" adds dangerous capability SYS_ADMIN' },
      { factor: 'dangerousCapabilities', check: 'insecureCapabilities', message: 'Container "agent" adds insecure capability NET_RAW' },
      { factor: 'privilegeEscalation', check: 'privilegeEscalation', message: 'Container "agent" allows privilege escalation' },
      { factor: 'hostPort', message: 'Container "agent" binds host port 9100' },
    ],
  }
  const exporter: RiskyWorkload = {
    kind: 'DaemonSet', group: 'apps', namespace: 'monitoring', name: 'node-exporter',
    factors: ['hostAccess', 'mayRunAsRoot', 'dangerousCapabilities', 'hostPort'],
    settings: [
      { factor: 'hostAccess', check: 'hostPID', message: 'Pod uses host PID namespace' },
      { factor: 'hostAccess', check: 'sensitiveHostPath', message: 'Volume "proc" mounts sensitive host path /proc' },
      { factor: 'hostPort', message: 'Container "exporter" binds host port 9100' },
    ],
  }

  it('shortens each setting behind a factor to its key setting', () => {
    expect(riskEvidence('hostAccess', [agent])).toEqual(['hostNetwork', 'hostPID', 'hostPath /var/run/docker.sock', '+1 more'])
    expect(riskEvidence('hostAccess', [exporter])).toEqual(['hostPID', 'hostPath /proc'])
    expect(riskEvidence('dangerousCapabilities', [agent])).toEqual(['SYS_ADMIN', 'NET_RAW'])
    expect(riskEvidence('hostPort', [agent, exporter])).toEqual(['9100'])
    // What the factor's rule admits, with or without its settings.
    expect(riskEvidence('runsAsRoot', [])).toEqual(['runAsUser 0'])
    expect(riskEvidence('mayRunAsRoot', [])).toEqual(['runAsNonRoot not set'])
    expect(riskEvidence('privilegeEscalation', [])).toEqual(['not disabled'])
    // No settings sent (a common factor the filter doesn't select): nothing to say.
    expect(riskEvidence('dangerousCapabilities', [exporter])).toEqual([])
  })

  it('lists every factor in the popover, serious first, with its evidence, workloads and why', () => {
    const row = riskEntries(['hostPort', 'mayRunAsRoot', 'privileged', 'hostAccess', 'dangerousCapabilities'], [agent, exporter])
    expect(row.map((e) => [e.label, e.evidence, e.workloads.map((w) => w.name), e.serious])).toEqual([
      ['Privileged', [], ['node-agent'], true],
      ['Host access', ['hostNetwork', 'hostPID', 'hostPath /var/run/docker.sock', '+2 more'], ['node-agent', 'node-exporter'], true],
      ['May run as root', ['runAsNonRoot not set'], ['node-exporter'], false],
      ['Dangerous capabilities', ['SYS_ADMIN', 'NET_RAW'], ['node-agent', 'node-exporter'], false],
      ['Host port', ['9100'], ['node-agent', 'node-exporter'], false],
    ])
    // A workload's own popover names it only where nothing else says what was found.
    const own = riskEntries(['privileged', 'dangerousCapabilities', 'privilegeEscalation'], [{ ...exporter, factors: ['privileged', 'dangerousCapabilities', 'privilegeEscalation'] }], true)
    expect(own.map((e) => [e.label, e.evidence, e.workloads.map((w) => w.name)])).toEqual([
      ['Privileged', [], ['node-exporter']],
      ['Dangerous capabilities', [], ['node-exporter']],
      ['Privilege escalation', ['not disabled'], []],
    ])
    expect(Object.values(RISK_WHY).map((r) => r.why).join(' ')).not.toMatch(/—/)
  })

  it('labels the severity and More filters chips by what is on', () => {
    expect(severityFilterLabel([])).toBe('Severity')
    expect(severityFilterLabel(['critical'])).toBe('Critical')
    expect(severityFilterLabel(['unknown'])).toBe('Unrated')
    expect(severityFilterLabel(['high', 'critical'])).toBe('Severity: 2')
    expect(moreFiltersLabel(0)).toBe('More filters')
    expect(moreFiltersLabel(2)).toBe('More filters · 2')
  })

  it('says how many of a count have a route, listing the first few', () => {
    const exposed = ['a', 'b', 'c', 'd'].map((name) => ({ kind: 'Deployment', group: 'apps', namespace: 'shop', name, routes: [route] }))
    const tip = exposedCountTip(exposed, 5, 9)
    expect(tip.startsWith('5 of 9 workloads are exposed')).toBe(true)
    expect(tip).toContain('a (LoadBalancer kube-system/traefik)')
    expect(tip).not.toContain('d (')
    expect(tip.endsWith('and 2 more')).toBe(true)
    expect(exposedCountTip(exposed.slice(0, 1), 1, 5)).not.toContain('more')
    // A list read names three routes per workload and counts the rest.
    const capped = [{ ...exposed[0], routes: [route, route, route], routesTotal: 200 }]
    expect(exposedCountTip(capped, 1, 5)).toContain('and 197 more)')
    expect(routesTip(capped[0].routes, 200)).toMatch(/and 197 more$/)
  })

  it('reads a workload namespace as unknown only where an exposure gap covers it', () => {
    const ingress = { count: 1, names: [{ kind: 'Ingress', group: 'networking.k8s.io' }] }
    const listed = { code: 'user_forbidden', kinds: ingress, namespaces: { count: 2, names: ['shop', 'prod'] } }
    expect(exposureUnknownIn(undefined, 'shop')).toBe(false)
    expect(exposureUnknownIn([listed], 'shop')).toBe(true)
    expect(exposureUnknownIn([listed], 'dev')).toBe(false)
    expect(exposureUnknownIn([{ ...listed, namespaces: { extent: 'all' } }], 'dev')).toBe(true)
    expect(exposureUnknownIn([{ ...listed, namespaces: { extent: 'unknown' } }], 'dev')).toBe(true)
    // A capped list names 64 of 65: the 65th may be in it.
    expect(exposureUnknownIn([{ ...listed, namespaces: { count: 65, names: Array.from({ length: 64 }, (_, i) => `ns-${i}`) } }], 'ns-64')).toBe(true)
  })

  it('names the route kinds and namespaces exposure could not be read in', () => {
    const ingress = { count: 1, names: [{ kind: 'Ingress', group: 'networking.k8s.io' }] }
    expect(exposureGapSentence(undefined)).toBeNull()
    expect(exposureGapSentence([])).toBeNull()
    const two = exposureGapSentence([{ code: 'user_forbidden', kinds: ingress, namespaces: { count: 2, names: ['a', 'b'] } }])
    expect(two).toContain('Ingresses')
    expect(two).toContain('2 namespaces')
    expect(exposureGapSentence([{ code: 'radar_kind_not_collected', kinds: { count: 2, names: [{ kind: 'HTTPRoute' }, { kind: 'GRPCRoute' }] }, namespaces: { extent: 'all' } }]))
      .toContain("couldn't read HTTPRoutes and GRPCRoutes, so")
    const hidden = exposureGapSentence([{ code: 'user_forbidden', kinds: { count: 1, names: [{ kind: 'HTTPRoute' }] }, namespaces: { count: 1, names: ['shop'] } }])
    expect(hidden).not.toContain("Radar couldn't read")
    expect(hidden).toContain('HTTPRoutes')
    expect(hidden).toContain('1 namespace')
    const missing = exposureGapSentence([{ code: 'object_not_found', kinds: { count: 1, names: [{ kind: 'ListenerSet' }] }, namespaces: { count: 1, names: ['shop'] } }])
    expect(missing).toBe("Some routes to workloads in 1 namespace name ListenerSets Radar can't find, so those workloads read Exposure unknown.")
  })
})

describe('feed status', () => {
  const age = (iso: string) => (iso === '2026-11-24T10:00:00Z' ? '3m ago' : '?')
  it("says which of Radar Cloud's catalogs Radar holds and when it was checked", () => {
    expect(feedStatusText({ kev: { state: 'ready', version: '2026.11.20', checkedAt: '2026-11-24T10:00:00Z' }, epss: { state: 'ready', version: '2026-11-22' } }, age))
      .toBe("Radar Cloud's CISA catalog 2026.11.20, checked 3m ago. EPSS scores from 2026-11-22.")
  })
  it('says why a stale copy is stale', () => {
    expect(feedStatusText({ kev: { state: 'ready', version: '2026.11.20', checkedAt: '2026-11-24T10:00:00Z', stale: true, error: 'the feed answered HTTP 503' }, epss: { state: 'unavailable' } }, age))
      .toBe("Radar Cloud's CISA catalog 2026.11.20, checked 3m ago. Out of date: Radar Cloud couldn't refresh it (the feed answered HTTP 503).")
  })
})

describe('without a feed', () => {
  it("says why calmly, naming Radar Cloud's setting, never a cluster one", () => {
    const missing = feedNote('KEV', { state: 'unavailable', error: "couldn't reach Radar Cloud: i/o timeout" })!
    expect(missing).toContain("isn't available from Radar Cloud")
    expect(missing).toContain('within the hour')
    expect(feedNote('KEV', { state: 'disabled' })).toBe('KEV is turned off on this Radar Cloud (HUB_KEV_FEED).')
    expect(feedNote('KEV', { state: 'disabled', downloadsOff: true })).toContain('HUB_KEV_FEED to a file')
    for (const state of ['unavailable', 'disabled'] as const) {
      const note = feedNote('KEV', { state })!
      expect(note).not.toContain('--kev-feed')
      expect(note).not.toContain('Helm')
    }
    expect(feedNote('KEV', { state: 'loading' })).toBe("Radar is loading CISA's Known Exploited Vulnerabilities catalog from Radar Cloud.")
    expect(intelNotes({ kev: { state: 'unavailable' }, epss: { state: 'disabled' } })).toEqual([])
  })
})
