import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { AlertBanner, EventsSection, ExternalLinksSection, PodAggregateResources, PodTemplateSection, ProblemAlerts, OperationalIssuesShownContext, RelatedResourcesSection, defaultConditionTone } from './drawer-components'
import type { Relationships } from '../../types'

const problems = [
  { color: 'red' as const, message: 'Application is Degraded' },
  { color: 'yellow' as const, message: 'Application is OutOfSync' },
]

describe('GKE node condition polarity', () => {
  it.each(['StoragePressureRootFileSystem', 'DPv2MigrationUnsupportedCNI', 'UnsupportedEBPFPrograms'])('%s is a problem only when True', type => {
    expect(defaultConditionTone({ type, status: 'False' })).toBe('ok')
    expect(defaultConditionTone({ type, status: 'True' })).toBe('fail')
    expect(defaultConditionTone({ type, status: 'Unknown' })).toBe('unknown')
  })
})

describe('node health monitor conditions', () => {
  it('reads each listed condition by its fault status', () => {
    expect(defaultConditionTone({ type: 'GpuMemWatch', status: 'False' })).toBe('ok')
    expect(defaultConditionTone({ type: 'GpuMemWatch', status: 'True' })).toBe('fail')
    expect(defaultConditionTone({ type: 'NVLinkStatusInactive', status: 'True' })).toBe('warning')
    expect(defaultConditionTone({ type: 'AcceleratedHardwareReady', status: 'False' })).toBe('fail')
    expect(defaultConditionTone({ type: 'GpuMemWatch', status: 'Unknown' })).toBe('unknown')
  })

  it('leaves unlisted conditions unchanged', () => {
    expect(defaultConditionTone({ type: 'Ready', status: 'True' })).toBe('ok')
    expect(defaultConditionTone({ type: 'MemoryPressure', status: 'True' })).toBe('fail')
  })

  it('maps DrainInProgress, Drained, and Job SchedulingBlocked conditions cleanly', () => {
    expect(defaultConditionTone({ type: 'DrainInProgress', status: 'True', reason: 'KubectlDrainStarted' })).toBe('warning')
    expect(defaultConditionTone({ type: 'DrainInProgress', status: 'False', reason: 'KubectlDrainCompleted' })).toBe('ok')
    expect(defaultConditionTone({ type: 'DrainInProgress', status: 'False', reason: 'KubectlDrainFailed' })).toBe('warning')
    expect(defaultConditionTone({ type: 'Drained', status: 'True', reason: 'KubectlDrainCompleted' })).toBe('warning')
    expect(defaultConditionTone({ type: 'Drained', status: 'False', reason: 'KubectlUncordoned' })).toBe('ok')
    expect(defaultConditionTone({ type: 'Drained', status: 'False', reason: 'KubectlDrainFailed' })).toBe('warning')
    expect(defaultConditionTone({ type: 'SchedulingBlocked', status: 'True', reason: 'SchedulingDependencyNotFound' })).toBe('fail')
    expect(defaultConditionTone({ type: 'SchedulingBlocked', status: 'False', reason: 'SchedulingObjectsValid' })).toBe('ok')
  })
})

describe('Pod resize condition tones', () => {
  it('treats PodResizePending Infeasible as fail and Deferred as warning', () => {
    expect(defaultConditionTone({ type: 'PodResizePending', status: 'True', reason: 'Infeasible' })).toBe('fail')
    expect(defaultConditionTone({ type: 'PodResizePending', status: 'True', reason: 'Deferred' })).toBe('warning')
    expect(defaultConditionTone({ type: 'PodResizePending', status: 'True' })).toBe('warning')
    expect(defaultConditionTone({ type: 'PodResizePending', status: 'False' })).toBe('ok')
    expect(defaultConditionTone({ type: 'PodResizePending', status: 'Unknown' })).toBe('unknown')
  })

  it('treats PodResizeInProgress Error as fail and active resize as neutral unknown', () => {
    expect(defaultConditionTone({ type: 'PodResizeInProgress', status: 'True', reason: 'Error' })).toBe('fail')
    expect(defaultConditionTone({ type: 'PodResizeInProgress', status: 'True' })).toBe('unknown')
    expect(defaultConditionTone({ type: 'PodResizeInProgress', status: 'False' })).toBe('ok')
    expect(defaultConditionTone({ type: 'PodResizeInProgress', status: 'Unknown' })).toBe('unknown')
  })

  it('treats SchedulerEvaluationCompleted True as ok', () => {
    expect(defaultConditionTone({ type: 'SchedulerEvaluationCompleted', status: 'True', reason: 'DeferredPodResize' })).toBe('ok')
  })

  it('treats StatefulSet Progressing=False RecreateCompleted as ok while preserving Progressing failures', () => {
    expect(defaultConditionTone({ type: 'Progressing', status: 'False', reason: 'RecreateCompleted' })).toBe('ok')
    expect(defaultConditionTone({ type: 'Progressing', status: 'False', reason: 'ProgressDeadlineExceeded' })).toBe('fail')
    expect(defaultConditionTone({ type: 'Progressing', status: 'False' })).toBe('fail')
  })
})

describe('ProblemAlerts', () => {
  it('renders every problem', () => {
    const html = renderToString(<ProblemAlerts problems={problems} />)
    expect(html).toContain('Application is Degraded')
    expect(html).toContain('Application is OutOfSync')
  })

  it('renders nothing when there are no problems', () => {
    expect(renderToString(<ProblemAlerts problems={[]} />)).toBe('')
  })

  // Regression guard: ProblemAlerts is used only by GitOps renderers, whose
  // problems the live-Issues pipeline does not comprehensively emit. It must NOT
  // suppress itself under the Operational-Issues context — doing so hid real
  // GitOps warnings (e.g. a manual Argo app's OutOfSync). Pod/Workload renderers
  // self-gate their own arrays; this component never should.
  it('still renders under OperationalIssuesShownContext (does not self-suppress)', () => {
    const html = renderToString(
      <OperationalIssuesShownContext.Provider value={true}>
        <ProblemAlerts problems={problems} />
      </OperationalIssuesShownContext.Provider>
    )
    expect(html).toContain('Application is Degraded')
    expect(html).toContain('Application is OutOfSync')
  })
})

function RelationshipsWithTruncatedChildren() {
  return <RelatedResourcesSection relationships={{ children: [{ kind: 'Pod', namespace: 'shop', name: 'web-0' }], ownership: { children: { complete: false, truncated: true } } }} />
}

describe('RelatedResourcesSection relationship rules', () => {
  it('lists what a rule links as References and Referenced By', () => {
    const svc = { kind: 'Service', namespace: 'shop', name: 'checkout-svc' }
    const app = { kind: 'InternalApp', group: 'platform.acme.io', namespace: 'shop', name: 'checkout' }
    const html = renderToString(<RelatedResourcesSection relationships={{ references: [svc], referencedBy: [app] }} onNavigate={() => {}} />)
    expect(html).toContain('References')
    expect(html).toContain('checkout-svc')
    expect(html).toContain('Referenced By')
    expect(html).toContain('checkout')
  })

  it('names each rule link by its label', () => {
    const svc = { kind: 'Service', namespace: 'shop', name: 'checkout-svc', label: 'backend' }
    const cm = { kind: 'ConfigMap', namespace: 'shop', name: 'checkout-config', label: 'config' }
    const html = renderToString(<RelatedResourcesSection relationships={{ references: [svc, cm] }} onNavigate={() => {}} />)
    expect(html).toContain('References · backend')
    expect(html).toContain('References · config')
  })

  it('leaves out a reference to an older revision already listed under Children', () => {
    const old = { kind: 'ReplicaSet', group: 'apps', namespace: 'shop', name: 'web-1' }
    const html = renderToString(<RelatedResourcesSection relationships={{ olderRevisions: [old], references: [old] }} onNavigate={() => {}} />)
    expect(html).not.toContain('>References<')
  })

  it('leaves out a referrer another group already lists', () => {
    const scaler = { kind: 'ScaledObject', group: 'keda.sh', namespace: 'shop', name: 'web-scaler' }
    const html = renderToString(<RelatedResourcesSection relationships={{ scalers: [scaler], referencedBy: [scaler] }} onNavigate={() => {}} />)
    expect(html).toContain('Autoscaler')
    expect(html).not.toContain('Referenced By')
    // Single ResourceRefBadge chip (MiddleEllipsis renders a ghost + visible copy inside one badge button)
    expect(html.match(/<button[^>]*class="badge\b/g)).toHaveLength(1)
    expect(html).toContain('web-scaler')
  })
})

describe('RelatedResourcesSection ownership', () => {
  const rs = { kind: 'ReplicaSet', group: 'apps', namespace: 'shop', name: 'web-7d9f8' }
  const cm = { kind: 'ConfigMap', namespace: 'shop', name: 'web-config' }
  const app = { kind: 'Application', group: 'argoproj.io', namespace: 'argocd', name: 'shop' }

  it('names further owners apart from the owner', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ owner: rs, owners: [rs, cm] }} onNavigate={() => {}} />)
    expect(html).toContain('Also Owned By')
    expect(html).toContain('web-config')
    // Only two badge chips rendered: one for owner (web-7d9f8) and one for extra owner (web-config)
    expect(html.match(/<button[^>]*class="badge\b/g)).toHaveLength(2)
    expect(html).toContain('web-7d9f8')
  })

  it('says how Managed By differs from Owner', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ managers: [app] }} onNavigate={() => {}} />)
    expect(html).toContain("Kubernetes&#x27; garbage collector follows owner references, not these links.")
  })

  it('puts a coverage hint on a button a keyboard can reach', () => {
    const html = renderToString(
      <RelatedResourcesSection relationships={{ children: [rs], ownership: { children: { complete: false, notChecked: [{ reason: 'read_error' }] } } }} />,
    )
    expect(html).toMatch(/<button type="button"[^>]*aria-label="Radar&#x27;s API discovery missed some API groups/)
  })

  it('shows management apart from ownership', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ managers: [app], manages: [rs] }} onNavigate={() => {}} />)
    expect(html).toContain('Managed By')
    expect(html).toContain('Manages')
    expect(html).not.toContain('Owner')
    expect(html).not.toContain('Children')
  })

  it('says which kinds a children list did not check', () => {
    const html = renderToString(
      <RelatedResourcesSection
        relationships={{
          children: [rs],
          ownership: { children: { complete: false, notChecked: [{ group: 'apps', kind: 'ControllerRevision', namespace: 'shop', reason: 'radar_kind_not_collected' }, { group: 'discovery.k8s.io', kind: 'EndpointSlice', namespace: 'shop', reason: 'radar_kind_not_collected' }] } },
        }}
      />,
    )
    expect(html).toContain('Radar doesn&#x27;t collect ControllerRevision or EndpointSlice objects, so none of those are listed.')
    expect(html).not.toContain('More children than shown')
  })

  it('says when a children list was cut short', () => {
    const html = renderToString(<RelationshipsWithTruncatedChildren />)
    expect(html).toContain('More children than shown.')
  })

  it('adds nothing to a complete children list, or one from an older Radar', () => {
    for (const relationships of [{ children: [rs], ownership: { children: { complete: true } } }, { children: [rs] }]) {
      const html = renderToString(<RelatedResourcesSection relationships={relationships} />)
      expect(html).toContain('Children')
      expect(html).not.toContain('Not checked')
    }
  })

  it('says why no owner is named', () => {
    const cases: Array<[Relationships['ownership'], string]> = [
      [{ primaryOwnerState: 'gone', ownerRef: rs, children: { complete: true } }, 'ReplicaSet web-7d9f8 no longer exists.'],
      [{ primaryOwnerState: 'replaced', ownerRef: rs, children: { complete: true } }, 'ReplicaSet web-7d9f8 was deleted and recreated; this object names the earlier one.'],
      [{ primaryOwnerState: 'unknown', ownerRef: rs, children: { complete: true } }, 'Couldn&#x27;t check ReplicaSet web-7d9f8.'],
      [
        { primaryOwnerState: 'unknown', ownerRef: { kind: 'Endpoints', namespace: 'shop', name: 'web' }, ownerReason: 'radar_kind_not_collected', children: { complete: true } },
        'Couldn&#x27;t check Endpoints web (Radar doesn&#x27;t collect it).',
      ],
      [{ primaryOwnerState: 'withheld', children: { complete: true } }, 'Not visible to you.'],
      [{ primaryOwnerState: 'unknown', children: { complete: true } }, 'Couldn&#x27;t check the owner it names.'],
      [{ primaryOwnerState: 'gone', ownerRef: { kind: '', namespace: '', name: '' }, children: { complete: true } }, 'The owner it names no longer exists.'],
      [{ primaryOwnerState: 'unresolvable', children: { complete: true } }, 'Its owner reference can&#x27;t be resolved in this cluster.'],
      [{ primaryOwnerState: 'excluded', children: { complete: true } }, 'Its owner reference names an Event'],
    ]
    for (const [ownership, text] of cases) {
      const html = renderToString(<RelatedResourcesSection relationships={{ ownership }} />)
      expect(html).toContain('Owner')
      expect(html).toContain(text)
    }
  })

  it('lists several owners without a controller as owners', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ owners: [rs, cm], ownership: { primaryOwnerState: 'several', children: { complete: true } } }} />)
    expect(html).toContain('<span>Owners<!-- --> (2)</span>')
    expect(html).toContain('None of them is its controller.')
    expect(html).not.toContain('<span>Owner</span>')
    expect(html).not.toContain('Also Owned By')
  })

  it('lists other owners beside a missing controller as also owned by', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ owners: [cm], ownership: { primaryOwnerState: 'gone', ownerRef: rs, children: { complete: true } } }} />)
    expect(html).toContain('<span>Owner</span>')
    expect(html).toContain('ReplicaSet web-7d9f8 no longer exists.')
    expect(html).toContain('Also Owned By')
  })

  it('says why owner and children could not be read at all', () => {
    expect(renderToString(<RelatedResourcesSection relationships={{ ownership: { unavailableReason: 'connection_changed', children: { complete: false } } }} />)).toContain(
      'Owner and children couldn&#x27;t be read: Radar&#x27;s connection changed meanwhile.',
    )
    expect(renderToString(<RelatedResourcesSection relationships={{ ownership: { unavailableReason: 'user_forbidden', children: { complete: false } } }} />)).toContain(
      'your access lets you open this object, but not list its kind here.',
    )
    for (const reason of ['object_not_found', 'read_error', 'cluster_disconnected']) {
      const html = renderToString(<RelatedResourcesSection relationships={{ ownership: { unavailableReason: reason, children: { complete: false } } }} />)
      expect(html).toContain('Owner and children couldn&#x27;t be read: ')
      expect(html).not.toContain('read: couldn')
    }
  })

  it('keeps loading in the hint beside a Children section', () => {
    const loading = renderToString(
      <RelatedResourcesSection kind="deployments" relationships={{ ownership: { children: { complete: false, notChecked: [{ kind: 'Pod', namespace: 'shop', reason: 'kind_sync_pending' }] } } }} />,
    )
    expect(loading).toContain('Children')
    expect(loading).toContain('aria-label="Radar is still loading Pod objects, so children of that kind aren&#x27;t listed yet."')
    expect(loading).toContain('No children among the kinds Radar checked.')
  })

  it('keeps routine collection limits in the hint', () => {
    const routine = renderToString(
      <RelatedResourcesSection relationships={{ ownership: { children: { complete: false, notChecked: [{ kind: 'Lease', namespace: 'shop', reason: 'radar_kind_not_collected' }] } } }} />,
    )
    expect(routine).toBe('')
    const leaf = renderToString(
      <RelatedResourcesSection kind="configmaps" relationships={{ ownership: { children: { complete: false, notChecked: [{ kind: 'Lease', namespace: 'shop', reason: 'radar_kind_not_collected' }] } } }} />,
    )
    expect(leaf).toBe('')
    const owner = renderToString(
      <RelatedResourcesSection kind="services" relationships={{ ownership: { children: { complete: false, notChecked: [{ kind: 'EndpointSlice', namespace: 'shop', reason: 'radar_kind_not_collected' }] } } }} />,
    )
    expect(owner).toContain('Children')
    expect(owner).toContain('No children among the kinds Radar checked.')
    const ownerComplete = renderToString(<RelatedResourcesSection kind="services" relationships={{ ownership: { children: { complete: true } } }} />)
    expect(ownerComplete).toBe('')
    const elsewhere = renderToString(
      <RelatedResourcesSection
        relationships={{ children: [rs], ownership: { children: { complete: false, notChecked: [{ kind: 'Pod', namespace: 'other', reason: 'radar_namespace_not_collected' }] } } }}
      />,
    )
    expect(elsewhere).toContain('Radar doesn&#x27;t collect every namespace, so children in the others aren&#x27;t listed.')
    expect(elsewhere).not.toContain('Couldn&#x27;t check')
  })

  it('hides a 90-kind warmup on a leaf and counts it beside Children on a parent', () => {
    const notChecked = Array.from({ length: 90 }, (_, i) => ({ kind: `Pending${i}`, reason: 'kind_sync_pending' }))
    const ownership = { children: { complete: false, notChecked } }
    const leaf = renderToString(<RelatedResourcesSection kind="configmaps" relationships={{ owner: rs, ownership }} />)
    expect(leaf).toContain('Owner')
    expect(leaf).not.toContain('Children')
    const parent = renderToString(<RelatedResourcesSection kind="deployments" relationships={{ ownership }} />)
    expect(parent).toContain('No children among the kinds Radar checked.')
    expect(parent).toContain('aria-label="Radar is still loading 90 resource kinds (Pending0, Pending1, Pending2 and 87 more), so children of those kinds aren&#x27;t listed yet."')
    expect(parent).not.toContain('Pending3')
  })

  it('groups and bounds warnings by reason while keeping uncollected kinds in the hint', () => {
    const notChecked = [
      ...['A', 'B', 'C', 'D', 'E'].map(kind => ({ kind, reason: 'radar_forbidden' })),
      { kind: 'B', namespace: 'other', reason: 'radar_forbidden' },
      { kind: 'F', reason: 'kind_sync_timed_out' },
      { kind: 'L', reason: 'kind_sync_failed' },
      { kind: 'G', reason: 'kind_not_watchable' },
      ...['H', 'I', 'J', 'K'].map(kind => ({ kind, reason: 'radar_kind_not_collected' })),
    ]
    const html = renderToString(<RelatedResourcesSection kind="configmaps" relationships={{ ownership: { children: { complete: false, notChecked } } }} />)
    expect(html).toContain('>Couldn&#x27;t check A, B, C and 2 more (Radar may not list it); F and L (loading is overdue); G (its API can&#x27;t be watched).</div>')
    expect(html).toContain('aria-label="Radar doesn&#x27;t collect objects of 4 kinds (H, I, J and 1 more), so none of those are listed."')
  })

  it('merges warnings with the same wording and preserves distinct reasons for the same kind', () => {
    const notChecked = [
      { group: 'apps', kind: 'Deployment', namespace: 'shop', reason: 'radar_forbidden' },
      { group: 'apps', kind: 'Deployment', namespace: 'ops', reason: 'radar_credentials_rejected' },
      { group: 'apps', kind: 'StatefulSet', reason: 'radar_credentials_rejected' },
      { group: 'apps', kind: 'Deployment', namespace: 'dev', reason: 'future_read_code' },
      { kind: 'Pod', reason: 'read_error' },
    ]
    const html = renderToString(<RelatedResourcesSection relationships={{ ownership: { children: { complete: false, notChecked } } }} />)
    expect(html).toContain('>Couldn&#x27;t check Deployment and StatefulSet (Radar may not list it); Deployment and Pod (the read failed).</div>')
  })

  it('distinguishes kinds sharing a name across groups and collapses namespaces', () => {
    const notChecked = [
      { kind: 'Service', namespace: 'first', reason: 'kind_sync_pending' },
      { kind: 'Service', namespace: 'second', reason: 'kind_sync_pending' },
      { kind: 'Service', group: 'serving.knative.dev', reason: 'kind_sync_pending' },
      { kind: 'Cluster', group: 'postgresql.cnpg.io', reason: 'radar_forbidden' },
      { kind: 'Cluster', group: 'cluster.x-k8s.io', reason: 'kind_sync_timed_out' },
    ]
    const html = renderToString(<RelatedResourcesSection relationships={{ ownership: { children: { complete: false, notChecked } } }} />)
    expect(html).toContain('Radar is still loading Service (core) and Service (serving.knative.dev) objects, so children of those kinds aren&#x27;t listed yet.')
    expect(html).toContain('Couldn&#x27;t check Cluster (postgresql.cnpg.io) (Radar may not list it); Cluster (cluster.x-k8s.io) (loading is overdue).')
  })

  it('says why a GitOps manager\'s member list could not be read', () => {
    const unread = renderToString(
      <RelatedResourcesSection relationships={{ ownership: { children: { complete: true }, manages: { membership: 'unreadable', unavailableReason: 'kind_sync_pending' } } }} />,
    )
    expect(unread).toContain('Manages')
    expect(unread).toContain('Couldn&#x27;t read the members its status records (still loading).')
    const noList = renderToString(<RelatedResourcesSection relationships={{ manages: [rs], ownership: { children: { complete: true }, manages: { membership: 'unreadable' } } }} />)
    expect(noList).not.toContain('Couldn&#x27;t read')
    expect(noList).toContain('Its status has no member list Radar can read now, so these are the resources the topology links to it.')
    const cut = renderToString(
      <RelatedResourcesSection relationships={{ manages: [rs], ownership: { children: { complete: true }, manages: { membership: 'unreadable', truncated: true } } }} />,
    )
    expect(cut).toContain('More members than shown.')
    const none = renderToString(<RelatedResourcesSection relationships={{ ownership: { children: { complete: true }, manages: { membership: 'unreadable' } } }} />)
    expect(none).toContain('Its status has no member list Radar can read now.')
    expect(none).not.toContain('these are the resources')
  })

  it('hints, without warning, at kinds API discovery missed', () => {
    const html = renderToString(
      <RelatedResourcesSection relationships={{ children: [rs], ownership: { children: { complete: false, notChecked: [{ reason: 'read_error' }] } } }} />,
    )
    expect(html).toContain('Radar&#x27;s API discovery missed some API groups, so children of their kinds aren&#x27;t listed.')
    expect(html).not.toContain('Couldn&#x27;t check')
  })

  it("says a remote manager's members aren't listed", () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ ownership: { children: { complete: true }, manages: { membership: 'remote' } } }} />)
    expect(html).toContain('Manages')
    expect(html).toContain("Its destination isn&#x27;t this cluster as far as Radar can tell, so its members aren&#x27;t listed.")
  })

  describe('titles managers the way the chip does', () => {
    const other = { ...app, name: 'other' }
    const title = (relationships: Relationships) => {
      const html = renderToString(<RelatedResourcesSection relationships={relationships} onNavigate={() => {}} />)
      return html.includes('Listed By') ? 'Listed By' : html.includes('Managed By') ? 'Managed By' : 'none'
    }
    const answer = (state: 'listed' | 'shared' | 'disagree' | 'agree', recorders = [app]) => ({ state, direct: { object: rs, recorders } })
    it.each(['listed', 'shared', 'disagree'] as const)('a %s answer lists its recorders', state => {
      expect(title({ managers: [app], ownership: { children: { complete: true }, manager: answer(state) } })).toBe('Listed By')
    })
    it('an agree answer manages', () => {
      expect(title({ managers: [app], ownership: { children: { complete: true }, manager: answer('agree') } })).toBe('Managed By')
    })
    it('a manager that is not a direct recorder keeps Managed By', () => {
      expect(title({ managers: [app, other], ownership: { children: { complete: true }, manager: answer('listed') } })).toBe('Managed By')
    })
    it('an inherited answer keeps Managed By', () => {
      expect(title({ managers: [app], ownership: { children: { complete: true }, manager: { ...answer('listed'), via: { object: cm, recorders: [app] } } } })).toBe('Managed By')
    })
    it('a note without managers keeps Managed By', () => {
      expect(title({ ownership: { children: { complete: true }, manager: answer('listed', []), managers: { remote: 1 } } })).toBe('Managed By')
    })
    it('an older Radar without an answer keeps Managed By', () => {
      expect(title({ managers: [app] })).toBe('Managed By')
    })
  })

  it('says which direction Managed By comes from', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ managers: [app] }} onNavigate={() => {}} />)
    expect(html).toContain('Argo CD Applications or Flux objects whose status lists this resource, and other controllers that manage it without an owner reference.')
  })

  it("says outright what it couldn't check about this resource when it lists none", () => {
    const html = renderToString(
      <RelatedResourcesSection relationships={{ ownership: { children: { complete: true }, managers: { remote: 1, notChecked: [{ group: 'argoproj.io', kind: 'Application', reason: 'kind_sync_pending' }] } } }} />,
    )
    expect(html).toContain('Managed By')
    expect(html).toContain('>1 manager lists it for a cluster Radar can&#x27;t confirm is this one.</div>')
    expect(html).toMatch(/aria-label="[^"]*Radar is still loading Application objects, so managers of that kind aren&#x27;t checked yet\./)
  })

  it('does not create a Managed By section during warmup and names all three loading kinds beside a listed manager', () => {
    const notChecked = ['Application', 'Kustomization', 'HelmRelease'].map(kind => ({ kind, reason: 'kind_sync_pending' }))
    const ownership = { children: { complete: true }, managers: { notChecked } }
    expect(renderToString(<RelatedResourcesSection relationships={{ ownership, owner: rs }} />)).not.toContain('Managed By')
    const listed = renderToString(<RelatedResourcesSection relationships={{ ownership, managers: [app] }} />)
    expect(listed).toMatch(/aria-label="[^"]*Radar is still loading Application, Kustomization and HelmRelease objects, so managers of those kinds aren&#x27;t checked yet\./)
  })

  it("keeps it to the hint beside a listed manager", () => {
    const html = renderToString(
      <RelatedResourcesSection relationships={{ managers: [app], ownership: { children: { complete: true }, managers: { remote: 1 } } }} onNavigate={() => {}} />,
    )
    expect(html).toMatch(/aria-label="[^"]*1 manager lists it for a cluster Radar can&#x27;t confirm is this one/)
    expect(html).not.toMatch(/>1 Manager lists it/)
  })

  it("keeps a manager kind discovery couldn't read to the hint, as it would show on every resource", () => {
    const gaps = [{ group: 'argoproj.io', kind: 'Application', reason: 'read_error' }, { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', reason: 'read_error' }]
    const html = renderToString(<RelatedResourcesSection relationships={{ children: [rs], ownership: { children: { complete: true }, managers: { notChecked: gaps } } }} onNavigate={() => {}} />)
    expect(html).not.toContain('Managed By')
    const listed = renderToString(<RelatedResourcesSection relationships={{ managers: [app], ownership: { children: { complete: true }, managers: { notChecked: gaps } } }} onNavigate={() => {}} />)
    expect(listed).toMatch(/aria-label="[^"]*Radar couldn&#x27;t search Application or Kustomization objects, so those managers aren&#x27;t checked\./)
    expect(listed.match(/Radar couldn&#x27;t search/g)).toHaveLength(1)
  })

  it('keeps an unreadable list to the hint, since it may name any resource', () => {
    const none = renderToString(<RelatedResourcesSection relationships={{ children: [rs], ownership: { children: { complete: true }, managers: { unreadable: 1 } } }} onNavigate={() => {}} />)
    expect(none).not.toContain('Managed By')
    const listed = renderToString(<RelatedResourcesSection relationships={{ managers: [app], ownership: { children: { complete: true }, managers: { unreadable: 2 } } }} onNavigate={() => {}} />)
    expect(listed).toMatch(/aria-label="[^"]*2 managers&#x27; member lists can&#x27;t be read/)
  })

  it('says when more than one manager lists a resource', () => {
    const other = { ...app, name: 'other' }
    const html = renderToString(<RelatedResourcesSection relationships={{ managers: [app, other] }} onNavigate={() => {}} />)
    expect(html).toContain('More than one manager lists or links to it.')
  })

  it('shows no Managed By when nothing lists the resource and the search was settled', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ children: [rs], ownership: { children: { complete: true } } }} onNavigate={() => {}} />)
    expect(html).not.toContain('Managed By')
  })

  it('says a recorded member list with nothing to show records none', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ ownership: { children: { complete: true }, manages: { membership: 'recorded' } } }} />)
    expect(html).toContain('Manages')
    expect(html).toContain('Its status records no members to show.')
  })

  it('counts recorded members it does not list', () => {
    const html = renderToString(
      <RelatedResourcesSection relationships={{ manages: [rs], ownership: { children: { complete: true }, manages: { membership: 'recorded', missing: 1, withheld: 2 } } }} />,
    )
    expect(html).toContain('Its status also lists 1 not in the cluster, 2 you can&#x27;t view.')
  })
})

describe('RelatedResourcesSection', () => {
  it('renders an associated Node', () => {
    const html = renderToString(
      <RelatedResourcesSection
        relationships={{ node: { kind: 'Node', namespace: '', name: 'worker-1' } }}
        onNavigate={() => {}}
      />,
    )

    expect(html).toContain('Related Resources')
    expect(html).toContain('Node')
    expect(html).toContain('worker-1')
    expect(html).toContain('<button')
  })
})

describe('Recent Events layout', () => {
  const events = Array.from({ length: 24 }, (_, i) => ({ id: String(i), source: 'k8s_event', eventType: 'Normal', reason: `Reason${i}`, timestamp: '2026-09-27T00:00:00Z' })) as any
  it('keeps drawer scrolling but lets fullscreen events expand in page flow', () => {
    const drawer = renderToString(<EventsSection events={events} />)
    const fullscreen = renderToString(<EventsSection events={events} fullscreen />)
    expect(drawer).toContain('max-h-64')
    expect(drawer).not.toContain('Show 16 more events')
    expect(fullscreen).not.toContain('max-h-64')
    expect(fullscreen).toContain('Show 16 more events')
    expect(fullscreen).toContain('Reason23')
  })
})

describe('dependency relationships', () => {
  it('renders a dependency-only response with the existing navigation control', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ dependencies: [{ kind: 'Issuer', group: 'cert-manager.io', namespace: 'team', name: 'ca' }] }} onNavigate={() => {}} />)
    expect(html).toContain('Depends On')
    expect(html).toContain('ca')
    expect(html).toContain('<button')
    expect(html).not.toContain('Scale Target')
  })

  it('renders the reverse dependency without calling it an autoscaler', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ dependents: [{ kind: 'Certificate', group: 'cert-manager.io', namespace: 'team', name: 'tls' }] }} />)
    expect(html).toContain('Required By')
    expect(html).toContain('tls')
    expect(html).not.toContain('Autoscaler')
  })
})

describe('versioned dependency projections', () => {
  const issuer = { kind: 'Issuer', group: 'cert-manager.io', namespace: 'team', name: 'ca' }
  const certificate = { kind: 'Certificate', group: 'cert-manager.io', namespace: 'team', name: 'tls' }

  it('presents mirrored configuration dependencies once under the specific labels', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ dependencies: [issuer], configRefs: [issuer], dependents: [certificate], consumers: [certificate] }} onNavigate={() => {}} />)
    expect(html).toContain('Depends On')
    expect(html).toContain('Required By')
    expect(html).not.toContain('Configuration')
    expect(html).not.toContain('Used By')
    expect(html.match(/<button/g)).toHaveLength(3)
  })

  it('preserves configuration and consumer groups when dependency fields are absent', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ configRefs: [issuer], consumers: [certificate] }} />)
    expect(html).toContain('Configuration')
    expect(html).toContain('Used By')
    expect(html).not.toContain('Depends On')
  })

  it('retains navigation controls for identically named resources from distinct API groups', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ dependencies: [issuer, { ...issuer, group: 'other.example.com' }, issuer] }} onNavigate={() => {}} />)
    expect(html.match(/<button/g)).toHaveLength(3)
  })
})

describe('namespace deletion condition polarity', () => {
  it.each([
    'NamespaceDeletionDiscoveryFailure',
    'NamespaceDeletionGroupVersionParsingFailure',
    'NamespaceDeletionContentFailure',
    'NamespaceContentRemaining',
    'NamespaceFinalizersRemaining',
  ])('%s treats True as a blocker and False as cleared', (type) => {
    expect(defaultConditionTone({ type, status: 'True' })).toBe('fail')
    expect(defaultConditionTone({ type, status: 'False' })).toBe('ok')
    expect(defaultConditionTone({ type, status: 'Unknown' })).toBe('unknown')
  })
})

describe('monitors projection', () => {
  it('renders Monitored By alone and deduplicates by API group', () => {
    const ref = { kind: 'Widget', group: 'one.example', namespace: 'demo', name: 'shared' }
    const html = renderToString(<RelatedResourcesSection relationships={{ monitors: [ref, ref, { ...ref, group: 'two.example' }] }} onNavigate={() => {}} />)
    expect(html).toContain('Related Resources')
    expect(html).toContain('Monitored By')
    expect(html.match(/<button/g)).toHaveLength(3)
  })
})


describe('monitorTargets projection', () => {
  it('renders Monitors alone and deduplicates by API group', () => {
    const ref = { kind: 'Widget', group: 'one.example', namespace: 'demo', name: 'shared' }
    const html = renderToString(<RelatedResourcesSection relationships={{ monitorTargets: [ref, ref, { ...ref, group: 'two.example' }] }} onNavigate={() => {}} />)
    expect(html).toContain('Related Resources')
    expect(html).toContain('Monitors')
    expect(html.match(/<button/g)).toHaveLength(3)
  })
})


describe('backends projection', () => {
  it('renders Routes To alone and deduplicates by API group', () => {
    const ref = { kind: 'Widget', group: 'one.example', namespace: 'demo', name: 'shared' }
    const html = renderToString(<RelatedResourcesSection relationships={{ backends: [ref, ref, { ...ref, group: 'two.example' }] }} onNavigate={() => {}} />)
    expect(html).toContain('Related Resources')
    expect(html).toContain('Routes To')
    expect(html.match(/<button/g)).toHaveLength(3)
  })
})


describe('routedFrom projection', () => {
  it('renders Routed From alone and deduplicates by API group', () => {
    const ref = { kind: 'Widget', group: 'one.example', namespace: 'demo', name: 'shared' }
    const html = renderToString(<RelatedResourcesSection relationships={{ routedFrom: [ref, ref, { ...ref, group: 'two.example' }] }} onNavigate={() => {}} />)
    expect(html).toContain('Related Resources')
    expect(html).toContain('Routed From')
    expect(html.match(/<button/g)).toHaveLength(3)
  })
})


describe('protects projection', () => {
  it('renders Selects alone and deduplicates by API group', () => {
    const ref = { kind: 'Widget', group: 'one.example', namespace: 'demo', name: 'shared' }
    const html = renderToString(<RelatedResourcesSection relationships={{ protects: [ref, ref, { ...ref, group: 'two.example' }] }} onNavigate={() => {}} />)
    expect(html).toContain('Related Resources')
    expect(html).toContain('Selects')
    expect(html.match(/<button/g)).toHaveLength(3)
  })
})


describe('healthChecks projection', () => {
  it('renders Health Checks alone and deduplicates by API group', () => {
    const ref = { kind: 'Widget', group: 'one.example', namespace: 'demo', name: 'shared' }
    const html = renderToString(<RelatedResourcesSection relationships={{ healthChecks: [ref, ref, { ...ref, group: 'two.example' }] }} onNavigate={() => {}} />)
    expect(html).toContain('Related Resources')
    expect(html).toContain('Health Checks')
    expect(html.match(/<button/g)).toHaveLength(3)
  })
})


describe('stagedPolicies projection', () => {
  it('renders Staged Policies alone and deduplicates by API group', () => {
    const ref = { kind: 'Widget', group: 'one.example', namespace: 'demo', name: 'shared' }
    const html = renderToString(<RelatedResourcesSection relationships={{ stagedPolicies: [ref, ref, { ...ref, group: 'two.example' }] }} onNavigate={() => {}} />)
    expect(html).toContain('Related Resources')
    expect(html).toContain('Staged Policies')
    expect(html.match(/<button/g)).toHaveLength(3)
  })
})


describe('routing version skew', () => {
  it('keeps older Services, Gateways, Routes and Pods fields visible', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{ services: [{kind: 'Service', namespace: 'demo', name: 'web'}], gateways: [{kind: 'HTTPRoute', group: 'gateway.networking.k8s.io', namespace: 'demo', name: 'old-route'}], routes: [{kind: 'IngressRoute', group: 'traefik.io', namespace: 'demo', name: 'route'}], pods: [{kind: 'Deployment', group: 'apps', namespace: 'demo', name: 'old-target'}] }} />)
    for (const label of ['Services', 'Gateways', 'Routes', 'Pods', 'old-route', 'old-target']) expect(html).toContain(label)
  })
})

describe('related resource chips', () => {
  it('tells a Knative Service apart from a core Service', () => {
    const html = renderToString(<RelatedResourcesSection relationships={{
      services: [{ kind: 'Service', namespace: 'team', name: 'web-private' }],
      routedFrom: [{ kind: 'Service', group: 'serving.knative.dev', namespace: 'team', name: 'web' }],
    }} onNavigate={() => {}} />)
    expect(html).toMatch(/>svc<!-- -->\/<\/span>.*web-private</)
    expect(html).toMatch(/>ksvc<!-- -->\/<\/span>.*web</)
  })
})


describe('AlertBanner optional actions', () => {
  it('retains the title-only default without introducing a layout wrapper', () => {
    const html = renderToString(<AlertBanner variant="info" title="Paused" />)
    expect(html).toMatch(/<div class="text-sm font-medium [^"]*">Paused<\/div>/)
    expect(html).not.toContain('justify-between'); expect(html).not.toContain('flex-1')
  })
  it.each([undefined, 'Check connection'])('places the optional action next to the title, retaining the body (%s)', message => {
    const html = renderToString(<AlertBanner variant="warning" title="Metrics unavailable" message={message} action={<button>Open settings</button>} />)
    expect(html).toContain('Metrics unavailable'); expect(html).toContain('<button>Open settings</button>')
    expect(html).toContain('flex-wrap'); if (message) expect(html).toContain(message)
  })
})


describe('RelatedResourcesSection capped lists', () => {
  it('marks a list the server cut short as a lower bound', () => {
    const pods = Array.from({ length: 12 }, (_, i) => ({ kind: 'Pod', namespace: 'shop', name: `web-${i}` }))
    const text = (relationships: Relationships) => renderToString(<RelatedResourcesSection relationships={relationships} onNavigate={() => {}} />).replace(/<!-- -->/g, '')
    const capped = text({ children: pods, ownership: { children: { complete: false, truncated: true } } })
    expect(capped).toContain('Children (12+)')
    expect(capped).toContain('Show the 12 listed')
    const whole = text({ children: pods, ownership: { children: { complete: true } } })
    expect(whole).toContain('Children (12)')
    expect(whole).toContain('Show all 12')
  })
})

describe('PodTemplateSection pod-level resources', () => {
  const container = { name: 'app', image: 'app:1', resources: { requests: { cpu: '100m' } } }

  it('shows spec.resources as its own Pod (aggregate) row beside the container rows', () => {
    const html = renderToString(
      <PodTemplateSection
        template={{ spec: { resources: { requests: { cpu: '2', memory: '1Gi' }, limits: { memory: '2Gi' } }, containers: [container] } }}
      />
    )
    expect(html).toContain('Pod (aggregate)')
    expect(html).toContain('CPU: 2 cores, Mem: 1.00 GiB')
    expect(html).toContain('Mem: 2.00 GiB')
    expect(html).toContain('CPU: 0.10 cores')
  })

  it('renders no aggregate row when the template sets no pod-level resources', () => {
    const html = renderToString(<PodTemplateSection template={{ spec: { containers: [container] } }} />)
    expect(html).not.toContain('Pod (aggregate)')
    expect(renderToString(<PodTemplateSection template={{ spec: { resources: {}, containers: [container] } }} />)).not.toContain('Pod (aggregate)')
    expect(renderToString(<PodTemplateSection template={{ spec: { resources: { requests: {}, limits: {} }, containers: [container] } }} />)).not.toContain('Pod (aggregate)')
  })

  it('shows desired vs applied pod-level resources only when status.resources differs semantically', () => {
    const html = renderToString(
      <PodAggregateResources
        resources={{ requests: { cpu: '4', memory: '8Gi' }, limits: { memory: '16Gi' } }}
        statusResources={{ requests: { cpu: '2', memory: '4Gi' }, limits: { memory: '8Gi' } }}
      />,
    )
    expect(html).toContain('Desired requests')
    expect(html).toContain('Desired limits')
    expect(html).toContain('Applied requests')
    expect(html).toContain('Applied limits')

    const settledHtml = renderToString(
      <PodAggregateResources
        resources={{ requests: { cpu: '2', memory: '4Gi' }, limits: { memory: '8Gi' } }}
        statusResources={{ requests: { cpu: '2000m', memory: '4096Mi' }, limits: { memory: '8192Mi' } }}
      />,
    )
    expect(settledHtml).not.toContain('Desired requests')
    expect(settledHtml).not.toContain('Applied requests')
    expect(settledHtml).toContain('Requests')
  })
})

describe('references the viewer may not read', () => {
  it('lists a referenced Secret by name without a link', () => {
    const configMap = { kind: 'ConfigMap', namespace: 'shop', name: 'web-config' }
    const secret = { kind: 'Secret', namespace: 'shop', name: 'web-tls', state: 'denied' as const }
    const html = renderToString(<RelatedResourcesSection relationships={{ configRefs: [configMap, secret] }} onNavigate={() => {}} />)
    const buttons = html.match(/<button[\s\S]*?<\/button>/g) ?? []
    expect(html).toContain('web-tls')
    expect(html).toContain('not viewable')
    expect(buttons.some((b) => b.includes('web-config'))).toBe(true)
    expect(buttons.some((b) => b.includes('web-tls'))).toBe(false)
  })
})

describe('ExternalLinksSection', () => {
  const render = (annotations: Record<string, string>) => {
    const html = renderToString(<ExternalLinksSection data={{ metadata: { annotations } }} />)
    return { html, hrefs: [...html.matchAll(/href="([^"]*)"/g)].map(m => m[1]) }
  }

  it('links titled Argo CD annotations and a8r.io addresses', () => {
    const { html, hrefs } = render({
      'link.argocd.argoproj.io/dashboard': 'Grafana|https://grafana.example.com/d/1',
      'a8r.io/runbook': 'https://runbooks.example.com/app',
    })
    expect(hrefs).toEqual(['https://grafana.example.com/d/1', 'https://runbooks.example.com/app'])
    expect(html).toContain('>Grafana<')
    expect(html).not.toContain('Grafana|')
    expect(html).toContain('>grafana.example.com<')
    expect(html).toContain('>runbooks.example.com<')
  })

  it('drops user info from both the shown and the opened address', () => {
    const { html, hrefs } = render({ 'link.argocd.argoproj.io/x': 'https://grafana.example.com@other.example/login' })
    expect(html).toContain('>https://other.example/login<')
    expect(hrefs).toEqual(['https://other.example/login'])
  })

  it('shows a8r.io values that are not http(s) addresses as text', () => {
    const { html, hrefs } = render({ 'a8r.io/chat': '#team-payments', 'a8r.io/logs': 'javascript:alert(1)' })
    expect(hrefs).toEqual([])
    expect(html).toContain('#team-payments')
    expect(html).toContain('javascript:alert(1)')
  })

  it('links a Slack address only as the a8r.io chat value', () => {
    const slack = 'slack://channel?team=T1&id=C1'
    const { html, hrefs } = render({ 'a8r.io/chat': slack, 'a8r.io/logs': slack, 'link.argocd.argoproj.io/x': slack })
    expect(hrefs).toEqual(['slack://channel?team=T1&amp;id=C1'])
    expect(html).toContain('>Slack app<')
  })

  it.each(['javascript:alert(1)', 'javascript://slack/%0aalert(1)', 'slack:', 'slackx://channel', 'sl\nack://channel', 'java\nscript:alert(1)'])('keeps the chat value %j as text', value => {
    expect(render({ 'a8r.io/chat': value }).hrefs).toEqual([])
  })

  it('shows an unsafe Argo CD value as text, without a link', () => {
    const { html, hrefs } = render({ 'link.argocd.argoproj.io/x': 'click me|javascript:alert(1)' })
    expect(hrefs).toEqual([])
    expect(html).toContain('click me|javascript:alert(1)')
  })
})
