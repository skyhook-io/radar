import { describe, test, expect, afterEach } from 'vitest'
import { englishPlural } from './pluralize'
import { kindToPlural, kindToPluralWithGroup, pluralToKind, knownKindForPluralWithGroup, refToSelectedResource, initNavigationMap, resetNavigationMap, laneId, laneResourceKey, groupQualifiesLaneId, parseLaneId, timelineOwnerRef } from './navigation'

afterEach(() => {
  resetNavigationMap()
})

describe('kindToPlural', () => {
  test('singular PascalCase to plural lowercase', () => {
    expect(kindToPlural('Secret')).toBe('secrets')
    expect(kindToPlural('Deployment')).toBe('deployments')
    expect(kindToPlural('Pod')).toBe('pods')
    expect(kindToPlural('Service')).toBe('services')
    expect(kindToPlural('ConfigMap')).toBe('configmaps')
    expect(kindToPlural('Node')).toBe('nodes')
    expect(kindToPlural('Job')).toBe('jobs')
    expect(kindToPlural('CronJob')).toBe('cronjobs')
  })

  test('handles kinds ending in s/x/ch/sh (adds -es)', () => {
    expect(kindToPlural('Ingress')).toBe('ingresses')
  })

  test('handles kinds ending in consonant+y (changes to -ies)', () => {
    expect(kindToPlural('NetworkPolicy')).toBe('networkpolicies')
    expect(kindToPlural('CalicoNetworkPolicy')).toBe('networkpolicies')
    expect(kindToPlural('CalicoGlobalNetworkPolicy')).toBe('globalnetworkpolicies')
    expect(kindToPlural('CalicoStagedNetworkPolicy')).toBe('stagednetworkpolicies')
    expect(kindToPlural('CalicoStagedGlobalNetworkPolicy')).toBe('stagedglobalnetworkpolicies')
    expect(kindToPlural('CalicoStagedKubernetesNetworkPolicy')).toBe('stagedkubernetesnetworkpolicies')
  })

  test('handles already-plural kind names (Endpoints)', () => {
    // The Kind "Endpoints" IS its resource name; englishPlural would wrongly
    // yield "endpointses" (ends in s → +es) without the builtin map entry.
    expect(kindToPlural('Endpoints')).toBe('endpoints')
    expect(pluralToKind('endpoints')).toBe('Endpoints')
  })

  test('handles EndpointSlice before discovery loads', () => {
    expect(kindToPlural('EndpointSlice')).toBe('endpointslices')
    expect(pluralToKind('endpointslices')).toBe('EndpointSlice')
  })

  test('handles kinds ending in ss (Class-suffix)', () => {
    expect(kindToPlural('StorageClass')).toBe('storageclasses')
    expect(kindToPlural('IngressClass')).toBe('ingressclasses')
    expect(kindToPlural('PriorityClass')).toBe('priorityclasses')
    expect(kindToPlural('RuntimeClass')).toBe('runtimeclasses')
    expect(kindToPlural('GatewayClass')).toBe('gatewayclasses')
    expect(kindToPlural('EC2NodeClass')).toBe('ec2nodeclasses')
  })

  test('idempotent on known plurals (prevents double-pluralization)', () => {
    // This was the original bug: "secrets" → "secretses"
    expect(kindToPlural('secrets')).toBe('secrets')
    expect(kindToPlural('services')).toBe('services')
    expect(kindToPlural('ingresses')).toBe('ingresses')
    expect(kindToPlural('deployments')).toBe('deployments')
    expect(kindToPlural('pods')).toBe('pods')
    expect(kindToPlural('configmaps')).toBe('configmaps')
    expect(kindToPlural('nodes')).toBe('nodes')
    expect(kindToPlural('storageclasses')).toBe('storageclasses')
    expect(kindToPlural('networkpolicies')).toBe('networkpolicies')
    expect(kindToPlural('horizontalpodautoscalers')).toBe('horizontalpodautoscalers')
  })

  test('handles aliases', () => {
    expect(kindToPlural('HorizontalPodAutoscaler')).toBe('horizontalpodautoscalers')
    expect(kindToPlural('pvc')).toBe('persistentvolumeclaims')
    expect(kindToPlural('PodGroup')).toBe('pods')
  })

  // A cold direct-URL load runs kindToPlural against the URL's plural slug one
  // round-trip BEFORE initNavigationMap lands, so the discovered-plural guard
  // can't fire for a CRD absent from BUILTIN_PLURAL_TO_KIND.
  describe('CRD plurals before the discovery map arrives', () => {
    test('idempotent on unknown lowercase plurals', () => {
      expect(kindToPlural('schedules')).toBe('schedules')
      expect(kindToPlural('validatingpolicies')).toBe('validatingpolicies')
      expect(kindToPlural('virtualservices')).toBe('virtualservices')
      expect(kindToPlural('clusters')).toBe('clusters')
      expect(kindToPlural('backups')).toBe('backups')
    })

    // Plurals of `*se` singulars — Flux's HelmRelease and coordination.k8s.io's
    // Lease are both kinds Radar handles, and both reach this cold path.
    test('idempotent on plurals of *se singulars', () => {
      expect(kindToPlural('helmreleases')).toBe('helmreleases')
      expect(kindToPlural('leases')).toBe('leases')
      expect(kindToPlural('databases')).toBe('databases')
    })

    test('still pluralizes singular PascalCase CRD kinds', () => {
      expect(kindToPlural('Schedule')).toBe('schedules')
      expect(kindToPlural('ValidatingPolicy')).toBe('validatingpolicies')
      expect(kindToPlural('VirtualService')).toBe('virtualservices')
      expect(kindToPlural('Cluster')).toBe('clusters')
    })

    // Lowercase does NOT imply plural. WorkloadViewRoute passes the URL segment
    // through verbatim, so /workload/deployment/ns/name yields "deployment";
    // pkg/topology's normalizeKind likewise returns its input unchanged when a
    // kind resolves through neither its static map nor discovery, so a
    // ResourceRef can carry "certificaterequest". Both must still pluralize —
    // including the singulars that already end in 's'.
    test('still pluralizes lowercase singular kinds', () => {
      expect(kindToPlural('deployment')).toBe('deployments')
      expect(kindToPlural('pod')).toBe('pods')
      expect(kindToPlural('cronjob')).toBe('cronjobs')
      expect(kindToPlural('certificaterequest')).toBe('certificaterequests')
      expect(kindToPlural('validatingpolicy')).toBe('validatingpolicies')
      expect(kindToPlural('ingress')).toBe('ingresses')
      expect(kindToPlural('nodeclass')).toBe('nodeclasses')
      expect(kindToPlural('ec2nodeclass')).toBe('ec2nodeclasses')
      expect(kindToPlural('storageclass')).toBe('storageclasses')
    })

    test('leaves the empty-string result unchanged', () => {
      expect(kindToPlural('')).toBe(englishPlural(''))
    })

    test('agrees with the post-discovery answer', () => {
      const inputs = ['schedules', 'validatingpolicies', 'Schedule', 'ValidatingPolicy']
      const cold = inputs.map(kindToPlural)
      initNavigationMap([
        { group: 'velero.io', version: 'v1', kind: 'Schedule', name: 'schedules', namespaced: true, isCrd: true, verbs: [] },
        { group: 'kyverno.io', version: 'v1alpha1', kind: 'ValidatingPolicy', name: 'validatingpolicies', namespaced: false, isCrd: true, verbs: [] },
      ])
      expect(inputs.map(kindToPlural)).toEqual(cold)
    })
  })
})

// Demonstrate that the naive .toLowerCase() + 's' pattern used by renderers is broken.
// These tests prove WHY renderers must use kindToPlural() instead of ad-hoc pluralization.
describe('naive pluralization (renderer bug demonstration)', () => {
  const naivePlural = (kind: string) => kind.toLowerCase() + 's'

  test('breaks for Class-suffix kinds (triple-s)', () => {
    // What HPARenderer, KarpenterNodePoolRenderer, etc. actually produce
    expect(naivePlural('EC2NodeClass')).toBe('ec2nodeclasss')   // WRONG
    expect(kindToPlural('EC2NodeClass')).toBe('ec2nodeclasses')  // CORRECT
  })

  test('breaks for Policy-suffix kinds', () => {
    expect(naivePlural('NetworkPolicy')).toBe('networkpolicys')  // WRONG
    expect(kindToPlural('NetworkPolicy')).toBe('networkpolicies') // CORRECT
  })

  test('breaks for Ingress-like kinds (ending in s)', () => {
    expect(naivePlural('Ingress')).toBe('ingresss')   // WRONG
    expect(kindToPlural('Ingress')).toBe('ingresses')  // CORRECT
  })

  test('breaks for Repository-suffix kinds', () => {
    expect(naivePlural('GitRepository')).toBe('gitrepositorys')    // WRONG
    expect(kindToPlural('GitRepository')).toBe('gitrepositories')  // CORRECT
  })
})

describe('pluralToKind', () => {
  test('reverse mapping for known plurals', () => {
    expect(pluralToKind('secrets')).toBe('Secret')
    expect(pluralToKind('deployments')).toBe('Deployment')
    expect(pluralToKind('horizontalpodautoscalers')).toBe('HorizontalPodAutoscaler')
    expect(pluralToKind('ingresses')).toBe('Ingress')
    expect(pluralToKind('configmaps')).toBe('ConfigMap')
    expect(pluralToKind('networkpolicies')).toBe('NetworkPolicy')
    expect(pluralToKind('storageclasses')).toBe('StorageClass')
  })

  test('PascalCase input returned as-is', () => {
    expect(pluralToKind('Deployment')).toBe('Deployment')
    expect(pluralToKind('Secret')).toBe('Secret')
  })

  test('fallback de-pluralization for unknown kinds', () => {
    expect(pluralToKind('widgets')).toBe('Widget')
  })

  test('fallback handles -ies suffix', () => {
    // Unknown kind not in the map
    expect(pluralToKind('batteries')).toBe('Battery')
  })

  test('fallback handles -ses suffix', () => {
    // "databases" triggers the -ses rule (strips 2 chars) — a known limitation
    // of the heuristic fallback. Known kinds use the PLURAL_TO_KIND map instead.
    expect(pluralToKind('databases')).toBe('Databas')
  })
})

describe('initNavigationMap', () => {
  const coreNode = { group: '', version: 'v1', kind: 'Node', name: 'nodes', namespaced: false, isCrd: false, verbs: ['get'] }
  const customNode = { group: 'collision.example.io', version: 'v1', kind: 'Node', name: 'workerhosts', namespaced: false, isCrd: true, verbs: ['get'] }

  test.each([
    ['core listed first', [coreNode, customNode]],
    ['custom listed first', [customNode, coreNode]],
  ])('keeps the core plural for a Kind a CRD reuses under another plural (%s)', (_, resources) => {
    initNavigationMap(resources)
    expect(kindToPlural('Node')).toBe('nodes')
    expect(kindToPluralWithGroup('Node', '')).toBe('nodes')
    expect(refToSelectedResource({ kind: 'Node', group: '', name: 'worker' }).kind).toBe('nodes')
    expect(kindToPluralWithGroup('Node', 'collision.example.io')).toBe('workerhosts')
  })

  test('keeps the core plural when partial discovery omits the core group', () => {
    initNavigationMap([customNode])
    expect(refToSelectedResource({ kind: 'Node', group: '', name: 'worker' }).kind).toBe('nodes')
    expect(kindToPluralWithGroup('Node', 'collision.example.io')).toBe('workerhosts')
  })

  test.each([
    ['partial discovery', [{ ...customNode, name: 'node' }]],
    ['full discovery', [coreNode, { ...customNode, name: 'node' }]],
  ])('keeps the core plural when a CRD registers the core Kind word as its plural (%s)', (_, resources) => {
    initNavigationMap(resources)
    expect(refToSelectedResource({ kind: 'Node', group: '', name: 'worker' }).kind).toBe('nodes')
    expect(kindToPlural('node')).toBe('node')
    expect(kindToPluralWithGroup('Node', 'collision.example.io')).toBe('node')
  })

  test('resolves a group-qualified Kind spelled like a core plural to its own resource', () => {
    initNavigationMap([
      { group: '', version: 'v1', kind: 'Endpoints', name: 'endpoints', namespaced: true, isCrd: false, verbs: ['get'] },
      { group: 'custom.example.io', version: 'v1', kind: 'Endpoints', name: 'virtualendpoints', namespaced: true, isCrd: true, verbs: ['get'] },
    ])
    expect(kindToPluralWithGroup('Endpoints', 'custom.example.io')).toBe('virtualendpoints')
    expect(kindToPluralWithGroup('Endpoints', '')).toBe('endpoints')
  })

  test('keeps a lowercase group plural rather than reading it as another Kind', () => {
    initNavigationMap([
      { group: 'shapes.example.io', version: 'v1', kind: 'Widget', name: 'widgets', namespaced: true, isCrd: true, verbs: ['get'] },
      { group: 'shapes.example.io', version: 'v1', kind: 'Widgets', name: 'widgetsets', namespaced: true, isCrd: true, verbs: ['get'] },
    ])
    expect(kindToPluralWithGroup('widgets', 'shapes.example.io')).toBe('widgets')
    expect(kindToPluralWithGroup('Widgets', 'shapes.example.io')).toBe('widgetsets')
    expect(kindToPluralWithGroup('Widget', 'shapes.example.io')).toBe('widgets')
  })

  test('keeps last-wins for Kinds that only CRDs declare', () => {
    initNavigationMap([
      { group: 'a.example.io', version: 'v1', kind: 'Widget', name: 'widgets', namespaced: true, isCrd: true, verbs: [] },
      { group: 'b.example.io', version: 'v1', kind: 'Widget', name: 'gadgets', namespaced: true, isCrd: true, verbs: [] },
    ])
    expect(kindToPlural('Widget')).toBe('gadgets')
  })

  test('discovered API resources override heuristic pluralization', () => {
    // Before init, an unknown CRD would hit the heuristic fallback
    // After init, it uses the discovered plural name
    initNavigationMap([
      { group: 'external-secrets.io', version: 'v1', kind: 'SecretStore', name: 'secretstores', namespaced: true, isCrd: true, verbs: ['get'] },
      { group: 'external-secrets.io', version: 'v1', kind: 'ClusterSecretStore', name: 'clustersecretstores', namespaced: false, isCrd: true, verbs: ['get'] },
    ])
    expect(kindToPlural('SecretStore')).toBe('secretstores')
    expect(kindToPlural('ClusterSecretStore')).toBe('clustersecretstores')
    expect(pluralToKind('secretstores')).toBe('SecretStore')
    expect(pluralToKind('clustersecretstores')).toBe('ClusterSecretStore')
  })

  test('prevents double-pluralization of discovered plurals', () => {
    initNavigationMap([
      { group: 'external-secrets.io', version: 'v1', kind: 'SecretStore', name: 'secretstores', namespaced: true, isCrd: true, verbs: ['get'] },
    ])
    // Passing an already-plural kind should be idempotent
    expect(kindToPlural('secretstores')).toBe('secretstores')
  })

  test('builtin core mappings win over colliding discovered resources', () => {
    // metrics.k8s.io exposes a resource named "pods" with kind "PodMetrics".
    // Without first-wins on builtins, this clobbers core "pods" → "Pod" and
    // every Pod-keyed lookup (timeline kind filter, badge color, etc.) breaks.
    initNavigationMap([
      { group: '', version: 'v1', kind: 'Pod', name: 'pods', namespaced: true, isCrd: false, verbs: ['get'] },
      { group: 'metrics.k8s.io', version: 'v1beta1', kind: 'PodMetrics', name: 'pods', namespaced: true, isCrd: false, verbs: ['get'] },
    ])
    expect(pluralToKind('pods')).toBe('Pod')
    expect(knownKindForPluralWithGroup('pods', '')).toBe('Pod')
    expect(knownKindForPluralWithGroup('pods', 'metrics.k8s.io')).toBe('PodMetrics')
    expect(kindToPluralWithGroup('PodMetrics', 'metrics.k8s.io')).toBe('pods')
  })

  test('resolves discovered plural collisions by API group', () => {
    initNavigationMap([
      { group: 'a.example.io', version: 'v1', kind: 'Widget', name: 'widgets', namespaced: true, isCrd: true, verbs: ['get'] },
      { group: 'b.example.io', version: 'v1', kind: 'OtherWidget', name: 'widgets', namespaced: true, isCrd: true, verbs: ['get'] },
    ])
    expect(knownKindForPluralWithGroup('widgets', 'a.example.io')).toBe('Widget')
    expect(knownKindForPluralWithGroup('widgets', 'b.example.io')).toBe('OtherWidget')
    expect(knownKindForPluralWithGroup('OtherWidget', 'b.example.io')).toBe('OtherWidget')
  })

  test('does not invent a Kind for an undiscovered irregular CRD', () => {
    expect(knownKindForPluralWithGroup('databases', 'postgresql.cnpg.io')).toBeUndefined()
    expect(kindToPluralWithGroup('Database', 'postgresql.cnpg.io')).toBe('databases')
    expect(kindToPluralWithGroup('databases', 'postgresql.cnpg.io')).toBe('databases')
  })

  test('keeps the virtual PodGroup alias distinct from scheduling PodGroup', () => {
    initNavigationMap([
      { group: 'scheduling.k8s.io', version: 'v1beta1', kind: 'PodGroup', name: 'podgroups', namespaced: true, isCrd: false, verbs: ['get', 'list'] },
      { group: 'example.io', version: 'v1', kind: 'PodGroup', name: 'custompodgroups', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
    ])

    expect(kindToPlural('PodGroup')).toBe('pods')
    expect(kindToPluralWithGroup('PodGroup', 'scheduling.k8s.io')).toBe('podgroups')
    expect(kindToPluralWithGroup('PodGroup', 'example.io')).toBe('custompodgroups')
    expect(kindToPluralWithGroup('podgroups', 'scheduling.k8s.io')).toBe('podgroups')
  })

  test('preserves aliases and plural slugs before group discovery is initialized', () => {
    expect(kindToPluralWithGroup('PodGroup', 'scheduling.k8s.io')).toBe('podgroups')
    expect(kindToPluralWithGroup('CalicoGlobalNetworkPolicy', 'projectcalico.org')).toBe('globalnetworkpolicies')
    expect(kindToPluralWithGroup('schedules', 'velero.io')).toBe('schedules')
  })
})

describe('refToSelectedResource', () => {
  test('converts singular kind to plural for navigation', () => {
    const result = refToSelectedResource({
      kind: 'Secret',
      name: 'test-tls',
      namespace: 'platform',
    })
    expect(result).toEqual({
      kind: 'secrets',
      name: 'test-tls',
      namespace: 'platform',
      group: undefined,
    })
  })

  test('uses the API group when a real resource collides with a virtual kind', () => {
    initNavigationMap([
      { group: 'scheduling.k8s.io', version: 'v1beta1', kind: 'PodGroup', name: 'podgroups', namespaced: true, isCrd: false, verbs: ['get', 'list'] },
    ])
    expect(refToSelectedResource({ kind: 'PodGroup', name: 'batch', namespace: 'default', group: 'scheduling.k8s.io' })).toEqual({
      kind: 'podgroups',
      name: 'batch',
      namespace: 'default',
      group: 'scheduling.k8s.io',
    })
  })

  test('preserves group field', () => {
    const result = refToSelectedResource({
      kind: 'Certificate',
      name: 'my-cert',
      namespace: 'default',
      group: 'cert-manager.io',
    })
    expect(result).toEqual({
      kind: 'certificates',
      name: 'my-cert',
      namespace: 'default',
      group: 'cert-manager.io',
    })
  })

  test('resolves AWS IngressClassParams without discovery', () => {
    expect(refToSelectedResource({ kind: 'IngressClassParams', name: 'alb', group: 'elbv2.k8s.aws' })).toEqual({
      kind: 'ingressclassparams',
      name: 'alb',
      namespace: '',
      group: 'elbv2.k8s.aws',
    })
    expect(knownKindForPluralWithGroup('ingressclassparams', 'elbv2.k8s.aws')).toBe('IngressClassParams')
    // Hosts without discovery fold the plural back to a Kind and re-pluralize it.
    expect(pluralToKind('ingressclassparams')).toBe('IngressClassParams')
    expect(kindToPlural(pluralToKind('ingressclassparams'))).toBe('ingressclassparams')
  })

  test('normalizes an omitted namespace for cluster-scoped references', () => {
    expect(refToSelectedResource({ kind: 'NodePool', name: 'spot' })).toEqual({
      kind: 'nodepools',
      name: 'spot',
      namespace: '',
      group: undefined,
    })
  })
})

describe('lane identity helpers', () => {
  test('groupQualifiesLaneId: only CRD groups qualify', () => {
    expect(groupQualifiesLaneId('')).toBe(false)          // core
    expect(groupQualifiesLaneId(undefined)).toBe(false)
    expect(groupQualifiesLaneId('apps')).toBe(false)       // built-in
    expect(groupQualifiesLaneId('batch')).toBe(false)
    expect(groupQualifiesLaneId('networking.k8s.io')).toBe(false)
    expect(groupQualifiesLaneId('resource.k8s.io')).toBe(false)
    expect(groupQualifiesLaneId('postgresql.cnpg.io')).toBe(true)
    expect(groupQualifiesLaneId('cluster.x-k8s.io')).toBe(true)
  })

  test('laneId: bare for core/built-in, qualified for CRD groups', () => {
    expect(laneId('Pod', '', 'team-a', 'x')).toBe('Pod/team-a/x')
    expect(laneId('Deployment', 'apps', 'ns', 'web')).toBe('Deployment/ns/web')
    expect(laneId('ResourceClaim', 'resource.k8s.io', 'ml', 'gpu')).toBe('ResourceClaim/ml/gpu')
    expect(laneId('Cluster', 'postgresql.cnpg.io', 'prod', 'main-db')).toBe('Cluster.postgresql.cnpg.io/prod/main-db')
  })

  test('laneResourceKey is always group-less', () => {
    expect(laneResourceKey('Cluster', 'prod', 'main-db')).toBe('Cluster/prod/main-db')
    expect(laneResourceKey('Pod', 'team-a', 'x')).toBe('Pod/team-a/x')
  })

  test('parseLaneId round-trips both bare and qualified ids', () => {
    expect(parseLaneId('Pod/team-a/x')).toEqual({ kind: 'Pod', group: '', namespace: 'team-a', name: 'x' })
    expect(parseLaneId('Cluster.postgresql.cnpg.io/prod/main-db')).toEqual({
      kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'prod', name: 'main-db',
    })
    expect(parseLaneId('bogus')).toBeNull()
  })
})

describe('pluralToKind on absent input', () => {
  // A saved investigation can carry an empty kind. This runs over every row of
  // the run list, so throwing here took the whole investigations panel down and
  // made every other run unopenable — one bad row, no panel.
  test('returns the empty string instead of throwing', () => {
    expect(() => pluralToKind('')).not.toThrow()
    expect(pluralToKind('')).toBe('')
  })
})

describe('timelineOwnerRef', () => {
  test('keeps the recorded group while the owner scope is unknown', () => {
    const owner = { kind: 'Profile', name: 'team-a', apiVersion: 'kubeflow.org/v1' }
    expect(timelineOwnerRef(owner, '')).toEqual({ kind: 'Profile', group: 'kubeflow.org', namespace: '', name: 'team-a' })
  })

  test('does not take a core kind name for the core group when no apiVersion was recorded', () => {
    expect(timelineOwnerRef({ kind: 'Service', name: 'api' }, 'shop').group).toBeUndefined()
  })
})

describe('Chaos Mesh irregular plurals before discovery loads', () => {
  test.each([
    ['PodChaos', 'podchaos'],
    ['NetworkChaos', 'networkchaos'],
    ['StressChaos', 'stresschaos'],
    ['DNSChaos', 'dnschaos'],
    ['HTTPChaos', 'httpchaos'],
    ['IOChaos', 'iochaos'],
    ['TimeChaos', 'timechaos'],
    ['Schedule', 'schedules'],
  ])('maps %s in chaos-mesh.org to %s', (kind, plural) => {
    expect(kindToPluralWithGroup(kind, 'chaos-mesh.org')).toBe(plural)
    if (kind !== 'Schedule') {
      expect(knownKindForPluralWithGroup(plural, 'chaos-mesh.org')).toBe(kind)
    }
    expect(
      refToSelectedResource({
        kind,
        group: 'chaos-mesh.org',
        namespace: 'chaos-ops',
        name: 'exp-1',
      }),
    ).toEqual({
      kind: plural,
      group: 'chaos-mesh.org',
      namespace: 'chaos-ops',
      name: 'exp-1',
    })
  })
})
