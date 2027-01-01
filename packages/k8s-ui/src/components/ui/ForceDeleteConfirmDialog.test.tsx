// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ForceDeleteConfirmDialog } from './ForceDeleteConfirmDialog'

let root: Root
const base = { open: true, onClose: vi.fn(), onConfirm: vi.fn(), resourceName: 'web', resourceKind: 'Deployment', namespaceName: 'demo', isLoading: false }
beforeEach(() => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  const host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})
afterEach(async () => {
  await act(async () => root.unmount())
  document.body.replaceChildren()
  vi.clearAllMocks()
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: false })
})

describe('Deletion preview states', () => {
  it.each(['Profile', 'ClusterProfile'])('warns about dry run deletion only on Sveltos %s', async kind => {
    for (const syncMode of ['DryRun', 'Continuous']) {
      const resourceData = { apiVersion: 'config.projectsveltos.io/v1beta1', kind, spec: { syncMode } }
      await act(async () => root.render(<ForceDeleteConfirmDialog {...base} resourceKind={kind} resourceData={resourceData} />))
      expect(document.body.textContent?.includes('This profile is in dry run')).toBe(syncMode === 'DryRun')
    }
  })

  it('takes the host’s action name and consequence line, and can leave out Force delete', async () => {
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} resourceKind="Backup" actionLabel="Delete object" details="Deletes the Backup object. Nothing of it is in storage." allowForce={false} />))
    const text = document.body.textContent ?? ''
    expect(text).toContain('Deletes the Backup object. Nothing of it is in storage.')
    expect(text).not.toContain('permanently delete')
    expect(text).not.toContain('Force delete')
    expect([...document.querySelectorAll('button')].some(b => b.textContent === 'Delete object')).toBe(true)
  })
  it('shows the host’s notice first', async () => {
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} resourceKind="Backup" notice={<p>Nothing of this backup is in storage</p>} />))
    const text = document.body.textContent ?? ''
    expect(text).toContain('Nothing of this backup is in storage')
    expect(text.indexOf('Nothing of this backup')).toBeLessThan(text.indexOf('Force delete'))
  })
  it('warns about the disk before it deletes a VolumeAttachment', async () => {
    const resourceData = { apiVersion: 'storage.k8s.io/v1', kind: 'VolumeAttachment', metadata: { name: 'csi-1' }, spec: { nodeName: 'node-1', source: { persistentVolumeName: 'pv-1' } }, status: { attached: true } }
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} resourceKind="VolumeAttachment" resourceName="csi-1" namespaceName="" resourceData={resourceData} />))
    expect(document.body.textContent).toContain('This can detach the disk from its node')
    await act(async () => document.querySelector<HTMLInputElement>('input[type=checkbox]')!.click())
    expect(document.body.textContent).toContain('The disk can stay attached')
  })
  it('states the namespace-wide deletion consequence without relying on topology', async () => {
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} resourceKind="Namespace" resourceName="demo" namespaceName="" cascadeRootResolved={false} />))
    expect(document.body.textContent).toContain('delete the namespace "demo" and all resources in it')
    expect(document.body.textContent).not.toContain("not in Radar's topology")
  })
  it('shows one advisory statement for a resolved preview', async () => {
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeRootResolved cascadeDependents={[{ kind: 'Pod', namespace: 'demo', name: 'web-pod' }]} />))
    const toggle = [...document.querySelectorAll('button')].find(b => b.textContent?.includes('May also delete'))!
    await act(async () => toggle.click())
    expect(document.body.textContent).toContain('web-pod')
    expect(document.body.textContent).toContain("Kubernetes deletes only those that name this one as their owner")
    expect(document.body.textContent).not.toContain('Other resources may be affected')
  })
  it.each([[], undefined])('omits the advisory statement for an empty resolved preview (%j)', async (dependents) => {
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeRootResolved cascadeDependents={dependents} />))
    expect(document.body.textContent).not.toContain('May affect')
    expect(document.body.textContent).not.toContain('does not predict')
    expect(document.body.textContent).not.toContain('unavailable')
    expect(document.body.textContent).not.toContain('Other resources may be affected')
  })
  it('distinguishes an observed unresolved root from a fetch failure', async () => {
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeRootResolved={false} />))
    expect(document.body.textContent).toContain("Radar couldn't verify which dependent resources")
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeRootResolved={false} cascadePreviewFailed cascadeDependents={[{ kind: 'Pod', namespace: 'demo', name: 'stale' }]} />))
    expect(document.body.textContent).toContain('Deletion preview unavailable')
    expect(document.body.textContent).toContain('Additional resources may be deleted.')
    expect(document.body.textContent).not.toContain('This resource is not in')
    expect(document.body.textContent).not.toContain('Other resources may be affected')
    expect(document.body.textContent).not.toContain('May affect')
    const confirm = [...document.querySelectorAll('button')].find(b => b.textContent === 'Delete')!
    expect(confirm.disabled).toBe(false)
    await act(async () => confirm.click())
    expect(base.onConfirm).toHaveBeenCalledWith(false)
  })
  it('shows loading without presenting stale failure or success as a result', async () => {
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeLoading cascadePreviewFailed cascadeRootResolved />))
    expect(document.body.textContent).toContain('Checking for dependent resources')
    const confirm = Array.from(document.body.querySelectorAll('button')).find(button => button.textContent === 'Delete')!
    expect(confirm.disabled).toBe(true)
    expect(document.body.textContent).not.toContain('unavailable')
    expect(document.body.textContent).not.toContain('does not predict')
  })
})

 it('separates observed collection, uncertainty and partial coverage', async () => {
  await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeRootResolved cascadeDependents={[{kind:'Pod', namespace:'demo', name:'certain'}]} cascadeDetail={{basis:'ownerReferences', possibleDependents:[{kind:'ConfigMap', namespace:'demo', name:'possible'}], coverage:{complete:false,narrowed:true}}} />))
  expect(document.body.textContent).toContain('Garbage collection is expected to delete 1 dependent resource')
  expect(document.body.textContent).toContain('May also delete 1 resource')
  expect(document.body.textContent).toContain('This preview is partial')
 })
 it('does not promise force deletion can undo controller cleanup', async () => {
  await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeDetail={{controllerTeardown:{controller:'Argo CD', action:'prune', destination:'remote'}}} />))
  const force = document.querySelector('input[type="checkbox"]') as HTMLInputElement
  await act(async () => force.click())
  expect(document.body.textContent).toContain('Force delete removes finalizers')
  expect(document.body.textContent).toContain('remaining cleanup may be skipped')
  expect(document.body.textContent).toContain('cannot undo it')
  expect(document.body.textContent).not.toContain('Resources stay')
  expect(document.body.textContent).not.toContain("Argo CD's finalizer")
 })

 it('uses ownership-neutral wording when destination is unknown or foreign finalizers hold deletion', async () => {
  await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeDetail={{controllerTeardown:{controller:'Flux Operator', action:'prune', destination:'unknown'}}} />))
  expect(document.body.textContent).toContain('Flux Operator may prune managed resources')
  expect(document.body.textContent).not.toContain('has a cleanup finalizer')
  const force = document.querySelector('input[type="checkbox"]') as HTMLInputElement
  await act(async () => force.click())
  expect(document.body.textContent).toContain("Force delete removes finalizers, so Flux Operator's remaining cleanup may be skipped.")
  expect(document.body.textContent).not.toContain("Flux Operator's finalizer")
 })

 it("names Flux Operator's own opt-out", async () => {
  await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeDetail={{controllerTeardown:{controller:'Flux Operator', action:'prune', destination:'local'}}} />))
  expect(document.body.textContent).toContain('Flux Operator deletes what its own inventory records')
  expect(document.body.textContent).toContain('Flux Operator skips resources marked fluxcd.controlplane.io/prune: disabled; deleting their Namespace, CRD, or owner can still remove them.')
 })

 it("names source-watcher's opt-out, which only Namespaces have", async () => {
  const render = (managedNamespaces?: unknown) => act(async () => root.render(<ForceDeleteConfirmDialog {...base} resourceData={{ spec: { managedNamespaces } }} cascadeDetail={{controllerTeardown:{controller:'source-watcher', action:'prune', destination:'local'}}} />))
  for (const keeps of [undefined, { prune: false }]) {
    await render(keeps)
    expect(document.body.textContent).toContain('source-watcher deletes the artifacts it generated, which')
    expect(document.body.textContent).not.toContain('namespaces')
  }
  await render({ prune: true })
  expect(document.body.textContent).toContain('source-watcher is configured to prune managed resources')
  expect(document.body.textContent).toContain('the artifacts it generated and the namespaces it prunes')
  expect(document.body.textContent).toContain('It keeps namespaces marked source.extensions.fluxcd.io/prune: Disabled.')
  expect(document.body.textContent).not.toContain('its own inventory records')
  expect(document.body.textContent).not.toContain('skips resources marked')
 })

 it("scopes Helm uninstall keep policy to stored manifest documents", async () => {
  await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeDetail={{controllerTeardown:{controller:'Flux', action:'uninstall', destination:'local'}}} />))
  expect(document.body.textContent).toContain('Helm uninstalls resources in its stored release manifest')
  expect(document.body.textContent).toContain('Helm skips manifest documents marked helm.sh/resource-policy: keep; deleting their Namespace, CRD, or owner can still remove them.')
 })

 it('changes the pending-orphan warning when force is selected', async () => {
  await act(async () => root.render(<ForceDeleteConfirmDialog {...base} cascadeRootResolved cascadeDependents={[{kind:'Pod', namespace:'demo', name:'child'}]} cascadeDetail={{basis:'ownerReferences', propagation:'Orphan'}} />))
  expect(document.body.textContent).toContain('dependents are orphaned')
  expect(document.body.textContent).not.toContain('Garbage collection is expected')
  await act(async () => (document.querySelector('input[type="checkbox"]') as HTMLInputElement).click())
  expect(document.body.textContent).not.toContain('dependents are orphaned')
  expect(document.body.textContent).toContain('Force delete overrides the orphan policy')
  expect(document.body.textContent).toContain('Garbage collection is expected')
 })

describe('paused Crossplane deletion confirmation', () => {
  it('keeps context and permissions while changing only the explicit force selection', async () => {
    const resourceData = { metadata: { name: 'bucket', annotations: { 'crossplane.io/paused': 'true' }, finalizers: ['finalizer.managedresource.crossplane.io'] }, spec: { providerConfigRef: { name: 'default' } } }
    await act(async () => root.render(<ForceDeleteConfirmDialog {...base} resourceData={resourceData} />))
    expect(document.body.textContent).toContain('Pause can hold deletion in Terminating')
    const confirm = [...document.querySelectorAll('button')].find(b => b.textContent === 'Delete')!
    expect(confirm.disabled).toBe(false)
    await act(async () => confirm.click())
    expect(base.onConfirm).toHaveBeenLastCalledWith(false)
    expect(document.body.textContent).toContain('Kubernetes can accept the deletion request')
    const force = document.querySelector('input[type="checkbox"]') as HTMLInputElement
    await act(async () => force.click())
    expect(document.body.textContent).toContain('Force delete bypasses controller cleanup')
    const forceConfirm = [...document.querySelectorAll('button')].find(b => b.textContent === 'Force Delete')!
    await act(async () => forceConfirm.click())
    expect(base.onConfirm).toHaveBeenLastCalledWith(true)
    expect(resourceData.metadata.finalizers).toEqual(['finalizer.managedresource.crossplane.io'])
    expect(resourceData.metadata.annotations['crossplane.io/paused']).toBe('true')
  })
})
