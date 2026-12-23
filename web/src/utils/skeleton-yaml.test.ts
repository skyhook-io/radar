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
    expect(parse(starterYaml({ name: 'scaledobjects', kind: 'scaledobjects', group: 'keda.sh' }, apiResources, { viewed: ['shop'] })))
      .toEqual({ apiVersion: 'keda.sh/v1alpha1', kind: 'ScaledObject', metadata: { name: 'my-scaledobject', namespace: 'shop' } })
    expect(parse(starterYaml({ name: 'clusterissuers', kind: 'ClusterIssuer', group: 'cert-manager.io' }, apiResources, { viewed: ['shop'] })).metadata)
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

  it.each([[[], 'default'], [['shop'], 'shop'], [['shop', 'web'], 'default']])('viewing %j creates in %s', (viewed, expected) => {
    expect(parse(starterYaml({ name: 'pods', kind: 'Pod', group: '' }, apiResources, { viewed })).metadata.namespace).toBe(expected)
  })

  it('fills the Velero installation placeholder only from an explicit namespace', () => {
    const backups = { name: 'backups', kind: 'Backup', group: 'velero.io' }
    const velero = [discovered('velero.io', 'v1', 'Backup', 'backups')]
    expect(parse(starterYaml(backups, velero, { viewed: ['shop'] })).metadata.namespace).toBe('<velero-installation-namespace>')
    expect(parse(starterYaml(backups, velero, { viewed: ['shop'], namespace: 'kommander' })).metadata.namespace).toBe('kommander')
  })

  it('does not guess an apiVersion while a kind is not in discovery', () => {
    expect(parse(starterYaml({ name: 'widgets', kind: 'widgets', group: '' }, undefined)).apiVersion).toBe('<group>/<version>')
  })
})
