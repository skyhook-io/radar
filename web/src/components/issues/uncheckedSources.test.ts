import { describe, expect, it } from 'vitest'
import { LOADING_LINE, UNKNOWN_SOURCE_LINE, uncheckedSourceLines, uncheckedSourceNotice, uncheckedSubjectWhy } from './uncheckedSources'

describe('uncheckedSourceLines', () => {
  it('names the kinds still loading', () => {
    expect(uncheckedSourceLines([{
      source: 'resources', reason: 'kind_sync_pending',
      kinds: [{ group: 'autoscaling', kind: 'HorizontalPodAutoscaler' }, { kind: 'PersistentVolumeClaim' }],
    }])).toEqual(['Still loading HorizontalPodAutoscalers and PersistentVolumeClaims, so their issues may be missing.'])
  })

  it('caps a long kind list', () => {
    const kinds = ['Pod', 'Node', 'Service', 'Secret', 'ConfigMap'].map((kind) => ({ kind }))
    expect(uncheckedSourceLines([{ source: 'resources', reason: 'kind_sync_failed', kinds }]))
      .toEqual(["Pods, Nodes and 3 more couldn't be loaded, so their issues may be missing."])
  })

  it('says custom resources are loading when no kind can be named', () => {
    expect(uncheckedSourceLines([{ source: 'custom_resources', reason: 'kind_sync_pending' }]))
      .toEqual(['Custom resources are still loading, so failing ones may be missing.'])
  })

  it('names the Helm namespaces that failed, so the rest reads as checked', () => {
    expect(uncheckedSourceLines([{ source: 'helm', reason: 'read_failed', namespaces: ['payments'] }]))
      .toEqual(["Helm releases in payments couldn't be checked, so failed or stuck releases there may be missing."])
    expect(uncheckedSourceLines([{ source: 'helm', reason: 'read_failed', namespaces: ['a', 'b'] }]))
      .toEqual(["Helm releases in 2 namespaces (a and b) couldn't be checked, so failed or stuck releases there may be missing."])
  })

  it("says when Radar's own service account is the problem", () => {
    expect(uncheckedSourceLines([{ source: 'helm', reason: 'caller_access_denied' }]))
      .toEqual(['Radar can\'t read Helm\'s release Secrets here, so failed or stuck releases may be missing.'])
    expect(uncheckedSourceLines([{ source: 'helm', reason: 'collector_access_denied' }]))
      .toEqual(["Helm releases couldn't be checked because Radar's service account isn't allowed to impersonate users, so failed or stuck releases may be missing."])
  })

  it('says Secret collection is off by policy, not that someone lacks access', () => {
    const lines = uncheckedSourceLines([{ source: 'helm', reason: 'collection_disabled_by_policy' }])
    expect(lines).toEqual([
      "Helm releases weren't checked because Secrets aren't collected on this cluster (rbac.secretAccess: none), so failed or stuck releases may be missing.",
    ])
    expect(uncheckedSourceLines([{ source: 'helm', reason: 'caller_access_denied' }])[0]).not.toContain("aren't collected")
  })

  it('says a Kueue queue check was skipped because the caller cannot read ClusterQueues', () => {
    expect(uncheckedSourceLines([{
      source: 'kueue', reason: 'caller_access_denied', kinds: [{ group: 'kueue.x-k8s.io', kind: 'ClusterQueue' }],
    }])).toEqual(["You can't read ClusterQueues, so Radar can't tell you whether a queue your runs wait on is stopped on purpose or broken."])
  })

  it('explains a per-resource gap with or without kinds', () => {
    expect(uncheckedSubjectWhy([{ source: 'kueue', reason: 'caller_access_denied' }])).toBe("you can't read what this check needs")
    expect(uncheckedSubjectWhy([{ source: 'kueue', reason: 'read_failed' }])).toBe("some checks couldn't run")
    expect(uncheckedSubjectWhy(undefined)).toBeUndefined()
  })

  it('names Kueue kinds Radar could not load', () => {
    expect(uncheckedSourceLines([{ source: 'kueue', reason: 'kind_sync_pending', kinds: [{ group: 'kueue.x-k8s.io', kind: 'LocalQueue' }] }]))
      .toEqual(['Still loading LocalQueues, so their issues may be missing.'])
    expect(uncheckedSourceLines([{ source: 'kueue', reason: 'read_failed' }]))
      .toEqual(["Kueue resources couldn't be checked, so blocked runs and broken queues may be missing."])
  })

  it('falls back to the source line for a reason this version does not know', () => {
    expect(uncheckedSourceLines([{ source: 'karpenter', reason: 'something_new' }]))
      .toEqual(["Karpenter resources couldn't be checked, so NodePool and NodeClaim issues may be missing."])
  })

  it('keeps the generic line for an unknown source', () => {
    expect(uncheckedSourceLines([{ source: 'brand_new', reason: 'read_failed' }])).toEqual([UNKNOWN_SOURCE_LINE])
  })
})

describe('uncheckedSourceNotice', () => {
  it('folds everything still loading into one line and keeps the names for the explanation', () => {
    expect(uncheckedSourceNotice([
      { source: 'custom_resources', reason: 'kind_sync_pending' },
      { source: 'kueue', reason: 'kind_sync_pending', kinds: [{ group: 'kueue.x-k8s.io', kind: 'ClusterQueue' }, { group: 'kueue.x-k8s.io', kind: 'Workload' }] },
      { source: 'resources', reason: 'kind_sync_pending', kinds: [{ kind: 'ConfigMap' }, { kind: 'Secret' }] },
    ])).toEqual({
      lines: [LOADING_LINE],
      loadingKinds: ['custom resources', 'ClusterQueues', 'Workloads', 'ConfigMaps', 'Secrets'],
      onlyLoading: true,
    })
  })

  it('keeps gaps that will not clear on their own as their own lines', () => {
    expect(uncheckedSourceNotice([
      { source: 'resources', reason: 'kind_sync_pending', kinds: [{ kind: 'Secret' }] },
      { source: 'resources', reason: 'kind_sync_failed', kinds: [{ kind: 'Pod' }] },
    ])).toEqual({
      lines: [LOADING_LINE, "Pods couldn't be loaded, so their issues may be missing."],
      loadingKinds: ['Secrets'],
      onlyLoading: false,
    })
  })

  it('has nothing to say when every source was checked', () => {
    expect(uncheckedSourceNotice(undefined)).toEqual({ lines: [], loadingKinds: [], onlyLoading: false })
  })
})

describe("Radar's own protected namespace", () => {
  const own = { source: 'helm', reason: 'radar_namespace_protected', namespaces: ['radar'] }

  it('gets no line, and is kept only to compare visits', () => {
    expect(uncheckedSourceNotice([own])).toEqual({ lines: [], loadingKinds: [], onlyLoading: false, protectedScope: 'radar' })
  })

  it('stays a limitation of an investigation, which reads the lines directly', () => {
    expect(uncheckedSourceLines([own])).toEqual(['Radar skips Helm checks in its protected namespace (radar).'])
  })

  it('hides only the Helm gap', () => {
    expect(uncheckedSourceNotice([{ ...own, source: 'kueue' }]).lines).toHaveLength(1)
  })

  it('keeps a notice when an older Radar doesn’t name it, since other namespaces may be unread too', () => {
    const { lines } = uncheckedSourceNotice([{ source: 'helm', reason: 'radar_namespace_protected' }])
    expect(lines).toEqual(["Helm releases couldn't be checked, so failed or stuck releases may be missing."])
  })

  it('is left out of a notice about another gap', () => {
    const { lines } = uncheckedSourceNotice([own, { source: 'helm', reason: 'caller_access_denied', namespaces: ['team-b'] }])
    expect(lines).toEqual(["Radar can't read Helm's release Secrets in team-b, so failed or stuck releases there may be missing."])
  })
})
