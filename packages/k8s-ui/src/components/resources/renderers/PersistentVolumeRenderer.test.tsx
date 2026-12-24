// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { refToSelectedResource } from '../../../utils/navigation'
import { PVCRenderer } from './PVCRenderer'
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { OperationalIssuesShownContext } from '../../ui/drawer-components'
import { PersistentVolumeRenderer } from './PersistentVolumeRenderer'

const REASON = 'no deletable volume plugin matched'

function render(status: any, issuesShown = false) {
  return renderToStaticMarkup(
    <OperationalIssuesShownContext.Provider value={issuesShown}>
      <PersistentVolumeRenderer data={{ metadata: { name: 'pv-1' }, spec: { volumeAttributesClassName: 'gold' }, status }} />
    </OperationalIssuesShownContext.Provider>,
  )
}

describe('PersistentVolumeRenderer', () => {
  it('shows why a volume failed', () => {
    const html = render({ phase: 'Failed', message: REASON })
    expect(html).toContain('Reclaim failed')
    expect(html.match(new RegExp(REASON, 'g'))).toHaveLength(1)
    expect(html).not.toContain('PV has failed')
    expect(html).toContain('The disk may still exist in your storage system.')
    expect(render({ phase: 'Failed' })).toContain('Kubernetes gave no reason.')
  })

  it('leaves the alarm to Issues when they are shown but keeps the reason', () => {
    const html = render({ phase: 'Failed', message: REASON }, true)
    expect(html).not.toContain('Reclaim failed')
    expect(html.match(new RegExp(REASON, 'g'))).toHaveLength(1)
  })

  it('shows when the phase changed', () => {
    expect(render({ phase: 'Bound', lastPhaseTransitionTime: new Date(Date.now() - 5 * 60_000).toISOString() })).toContain('5m ago')
    expect(render({ phase: 'Bound' })).toContain('Not reported')
  })

  it('shows the attributes class', () => {
    expect(render({ phase: 'Bound' })).toContain('gold')
  })

  it('still warns about a released volume when Issues are shown', () => {
    expect(render({ phase: 'Released' }, true)).toContain('PV is released but not yet available or reclaimed')
  })
})

it.each([PersistentVolumeRenderer, PVCRenderer])('links the cluster-scoped attributes class in %s', async Renderer => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  const element = document.createElement('div')
  const root = createRoot(element)
  const onNavigate = vi.fn(refToSelectedResource)
  const data = { metadata: { namespace: 'shop' }, spec: { volumeAttributesClassName: 'gold' },
    status: { phase: 'Bound', currentVolumeAttributesClassName: 'silver', modifyVolumeStatus: { status: 'InProgress', targetVolumeAttributesClassName: 'gold' } } }
  try {
    await act(async () => root.render(<Renderer data={data} onNavigate={onNavigate} />))
    for (const name of Renderer === PVCRenderer ? ['gold', 'silver'] : ['gold']) {
      const link = [...element.querySelectorAll('button')].find(b => b.textContent === name)
      expect(link).toBeDefined()
      link!.click()
      expect(onNavigate).toHaveLastReturnedWith({ name, kind: 'volumeattributesclasses', group: 'storage.k8s.io', namespace: '' })
    }
    await act(async () => root.render(<Renderer data={{ metadata: {}, spec: {}, status: {} }} onNavigate={onNavigate} />))
    expect(element.textContent).not.toContain('Attributes Class')
  } finally {
    await act(async () => root.unmount())
    Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: false })
  }
})
