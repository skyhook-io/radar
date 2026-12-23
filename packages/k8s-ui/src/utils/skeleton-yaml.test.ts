import { parse } from 'yaml'
import { describe, expect, it } from 'vitest'
import { CORE_RESOURCES } from './api-resources'
import { skeletonTemplates } from './skeleton-templates'
import { getSkeletonYaml } from './skeleton-yaml'

describe('getSkeletonYaml', () => {
  it('starts a CloudNativePG Cluster from a spec the operator accepts', () => {
    const yaml = getSkeletonYaml('Cluster', 'postgresql.cnpg.io')
    expect(yaml).toContain('apiVersion: postgresql.cnpg.io/v1')
    expect(yaml).toContain('instances: 3')
    expect(yaml).toContain('size: 1Gi')
  })

  it('keeps core kinds on their own skeleton with or without a group', () => {
    expect(getSkeletonYaml('Pod')).toContain('containers:')
    expect(getSkeletonYaml('Deployment')).toBe(getSkeletonYaml('Deployment', 'apps', { version: 'v1', namespaced: true }))
  })

  it.each([
    ['Service', 'serving.knative.dev', 'v1'],
    ['Cluster', 'cluster.x-k8s.io', 'v1beta2'],
    ['Backup', 'longhorn.io', 'v1beta2'],
  ])('does not give a %s in %s another group’s starter', (kind, group, version) => {
    expect(parse(getSkeletonYaml(kind, group, { version, namespaced: true }))).toEqual({
      apiVersion: `${group}/${version}`,
      kind,
      metadata: { name: `my-${kind.toLowerCase()}`, namespace: 'default' },
      spec: '<spec>',
    })
  })

  it('uses the served version, and a placeholder when it is not known', () => {
    expect(parse(getSkeletonYaml('ScaledObject', 'keda.sh', { version: 'v1alpha1' })).apiVersion).toBe('keda.sh/v1alpha1')
    expect(parse(getSkeletonYaml('ScaledObject', 'keda.sh')).apiVersion).toBe('keda.sh/<version>')
    expect(parse(getSkeletonYaml('ScaledObject')).apiVersion).toBe('<group>/<version>')
    expect(parse(getSkeletonYaml('ScaledObject', undefined, { version: 'v1alpha1' })).apiVersion).toBe('<group>/v1alpha1')
    expect(parse(getSkeletonYaml('Endpoints')).apiVersion).toBe('v1')
    expect(parse(getSkeletonYaml('ReplicationController', '', { version: 'v1' })).apiVersion).toBe('v1')
  })

  it('falls back to a bare manifest when the cluster serves another version than the starter’s', () => {
    const manifest = parse(getSkeletonYaml('HorizontalPodAutoscaler', 'autoscaling', { version: 'v1', namespaced: true }))
    expect(manifest.apiVersion).toBe('autoscaling/v1')
    expect(manifest.spec).toBe('<spec>')
  })

  it('names a namespace only for namespaced kinds', () => {
    const issuer = parse(getSkeletonYaml('ClusterIssuer', 'cert-manager.io', { version: 'v1', namespaced: false, namespace: 'shop' }))
    expect(issuer.metadata).toEqual({ name: 'my-clusterissuer' })
    expect(parse(getSkeletonYaml('PriorityClass', 'scheduling.k8s.io')).metadata).toEqual({ name: 'my-priorityclass' })
  })

  it('creates in the given namespace, and still asks for a bound service account’s own', () => {
    expect(parse(getSkeletonYaml('Pod', '', { namespace: 'shop' })).metadata.namespace).toBe('shop')
    const roleBinding = parse(getSkeletonYaml('RoleBinding', 'rbac.authorization.k8s.io', { namespace: 'shop' }))
    expect([roleBinding.metadata.namespace, roleBinding.subjects[0].namespace]).toEqual(['shop', '<service-account-namespace>'])
    const clusterRoleBinding = parse(getSkeletonYaml('ClusterRoleBinding', 'rbac.authorization.k8s.io', { namespace: 'shop' }))
    expect([clusterRoleBinding.metadata.namespace, clusterRoleBinding.subjects[0].namespace]).toEqual([undefined, '<service-account-namespace>'])
  })

  it.each(['123', '1e3', 'true', 'no', 'null'])('keeps the namespace %s a string', (namespace) => {
    for (const [kind, group] of [['Pod', ''], ['ScaledObject', 'keda.sh']]) {
      expect(getSkeletonYaml(kind, group, { namespace })).toContain(`namespace: "${namespace}"`)
    }
  })
})

describe('skeletonTemplates', () => {
  it.each(Object.entries(skeletonTemplates))('%s matches its key and scope', (key, template) => {
    const manifest = parse(template)
    const [group, kind] = key.split('/')
    expect(manifest.kind).toBe(kind)
    expect(manifest.apiVersion.includes('/') ? manifest.apiVersion.split('/')[0] : '').toBe(group)
    const builtin = CORE_RESOURCES.find(r => r.kind === kind && r.group === group)
    expect(manifest.metadata.namespace !== undefined).toBe(builtin?.namespaced ?? true)
  })

  it.each([
    ['Service', '', ['<app-to-expose>']],
    ['EndpointSlice', 'discovery.k8s.io', ['<service-name>', '<endpoint-ip>']],
    ['Ingress', 'networking.k8s.io', ['<hostname>', '<service-name>']],
    ['NetworkPolicy', 'networking.k8s.io', ['<app-to-protect>', '<app-to-allow>']],
    ['HorizontalPodAutoscaler', 'autoscaling', ['<deployment-name>']],
    ['RoleBinding', 'rbac.authorization.k8s.io', ['<role-name>', '<service-account-name>', '<service-account-namespace>']],
    ['ClusterRoleBinding', 'rbac.authorization.k8s.io', ['<cluster-role-name>', '<service-account-name>', '<service-account-namespace>']],
    ['Database', 'postgresql.cnpg.io', ['<cluster-name>', '<database-name>', '<database-owner>']],
  ])('asks what a %s is for', (kind, group, placeholders) => {
    expect(getSkeletonYaml(kind, group).match(/<[a-z-]+>/g)).toEqual(placeholders)
  })

  it.each(['Backup', 'Schedule', 'Restore'])('makes the namespaces of a Velero %s an explicit choice', (kind) => {
    const { spec } = parse(getSkeletonYaml(kind, 'velero.io'))
    const selection = kind === 'Schedule' ? spec.template : spec
    expect(selection.includedNamespaces).toEqual([expect.stringMatching(/^<.+>$/)])
  })
})
