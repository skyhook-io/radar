import { parse } from 'yaml'
import { describe, expect, it } from 'vitest'
import type { APIResource } from '@skyhook-io/k8s-ui'
import { starterFor } from './skeleton-yaml'

const discovered = (group: string, version: string, kind: string, name: string, namespaced = true): APIResource =>
  ({ group, version, kind, name, namespaced, isCrd: true, verbs: ['list', 'create'] })
const apiResources = [
  discovered('serving.knative.dev', 'v1', 'Service', 'services'),
  discovered('keda.sh', 'v1alpha1', 'ScaledObject', 'scaledobjects'),
  discovered('cert-manager.io', 'v1', 'ClusterIssuer', 'clusterissuers', false),
]

const starterYaml = (...args: Parameters<typeof starterFor>) => starterFor(...args).yaml

describe('starterFor', () => {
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

  it('finds the group of a link that does not name one', () => {
    const starter = starterFor({ name: 'scaledobjects', kind: 'scaledobjects', group: '' }, apiResources)
    expect(starter.kind).toBe('ScaledObject')
    expect(parse(starter.yaml).apiVersion).toBe('keda.sh/v1alpha1')
  })

  it('keeps a core kind on its own version and scope when a CRD shares its plural', () => {
    const colliding = [discovered('example.org', 'v1alpha1', 'Endpoints', 'endpoints', false), discovered('', 'v1', 'Endpoints', 'endpoints')]
    expect(parse(starterYaml({ name: 'endpoints', kind: 'Endpoints', group: '' }, colliding)))
      .toEqual({ apiVersion: 'v1', kind: 'Endpoints', metadata: { name: 'my-endpoints', namespace: 'default' } })
  })
})
