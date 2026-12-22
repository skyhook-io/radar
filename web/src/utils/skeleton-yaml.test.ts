import { parse } from 'yaml'
import { describe, expect, it } from 'vitest'
import type { APIResource } from '@skyhook-io/k8s-ui'
import { starterYaml } from './skeleton-yaml'

const discovered = (group: string, version: string, kind: string, name: string, namespaced = true): APIResource =>
  ({ group, version, kind, name, namespaced, isCrd: true, verbs: ['list', 'create'] })
const apiResources = [
  discovered('serving.knative.dev', 'v1', 'Service', 'services'),
  discovered('keda.sh', 'v1alpha1', 'ScaledObject', 'scaledobjects'),
  discovered('cert-manager.io', 'v1', 'ClusterIssuer', 'clusterissuers', false),
]

describe('starterYaml', () => {
  it('takes the kind, version and scope from discovery', () => {
    expect(parse(starterYaml({ name: 'scaledobjects', kind: 'scaledobjects', group: 'keda.sh' }, apiResources, 'shop')))
      .toEqual({ apiVersion: 'keda.sh/v1alpha1', kind: 'ScaledObject', metadata: { name: 'my-scaledobject', namespace: 'shop' } })
    expect(parse(starterYaml({ name: 'clusterissuers', kind: 'ClusterIssuer', group: 'cert-manager.io' }, apiResources, 'shop')).metadata)
      .toEqual({ name: 'my-clusterissuer' })
  })

  it('keeps a Knative Service and a core Service apart', () => {
    expect(parse(starterYaml({ name: 'services', kind: 'Service', group: 'serving.knative.dev' }, apiResources)).apiVersion).toBe('serving.knative.dev/v1')
    expect(parse(starterYaml({ name: 'services', kind: 'Service', group: '' }, apiResources)).spec.ports).toHaveLength(1)
  })
})
