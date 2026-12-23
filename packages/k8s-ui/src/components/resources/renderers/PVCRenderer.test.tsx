import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup, renderToString } from 'react-dom/server'
import { OperationalIssuesShownContext } from '../../ui/drawer-components'
import { PVCRenderer } from './PVCRenderer'

const HEALTHY_DOT = 'bg-emerald-500/20'
const FAILING_DOT = 'bg-red-500/25'

function render(spec: any, status: any, issuesShown = false) {
  const data = { metadata: { name: 'data', namespace: 'demo' }, spec, status: { phase: 'Bound', capacity: { storage: '2Gi' }, ...status } }
  return renderToStaticMarkup(
    <OperationalIssuesShownContext.Provider value={issuesShown}><PVCRenderer data={data} /></OperationalIssuesShownContext.Provider>,
  )
}

const grow = { resources: { requests: { storage: '3Gi' } } }
const failedResize = {
  allocatedResources: { storage: '3Gi' },
  allocatedResourceStatuses: { storage: 'ControllerResizeInProgress' },
  conditions: [{ type: 'ControllerResizeError', status: 'True', message: 'volume is optimizing' }],
}

describe('PVCRenderer', () => {
  it('does not reassure indefinitely pending PVCs as normal', () => {
    const html = renderToString(
      <PVCRenderer
        data={{
          metadata: { name: 'data', namespace: 'demo' },
          spec: { storageClassName: 'standard' },
          status: { phase: 'Pending' },
        }}
      />,
    )

    expect(html).toContain('Pending')
    expect(html).toContain('not yet bound')
    expect(html).toContain('check the StorageClass')
    expect(html).not.toContain('This is normal')
    expect(html).not.toContain('expected indefinitely')
  })

  it('surfaces an unused claim as informational cleanup evidence', () => {
    const html = renderToString(
      <PVCRenderer
        data={{
          metadata: { name: 'archive', namespace: 'demo' },
          status: {
            phase: 'Bound',
            conditions: [
              {
                type: 'Unused',
                status: 'True',
                lastTransitionTime: '2026-08-28T12:00:00Z',
              },
            ],
          },
        }}
      />,
    )

    expect(html).toContain('Unused for about')
    expect(html).toContain('No non-terminal Pod currently references this claim')
    expect(html).toContain('Verify its retention policy and data ownership')
    expect(html).toContain('bg-gray-400/20')
    expect(html).not.toContain('failing')
    expect(html).not.toContain('bg-emerald-500/20')
  })

  it('does not show cleanup guidance while Unused is false or absent', () => {
    for (const conditions of [
      [{ type: 'Unused', status: 'False' }],
      undefined,
    ]) {
      const html = renderToString(
        <PVCRenderer
          data={{
            metadata: { name: 'active', namespace: 'demo' },
            status: { phase: 'Bound', conditions },
          }}
        />,
      )
      expect(html).not.toContain('No non-terminal Pod currently references this claim')
    }
  })

  it.each([
    ['ControllerResizeError', grow, failedResize],
    ['NodeResizeError', grow, { allocatedResourceStatuses: { storage: 'NodeResizeInProgress' }, conditions: [{ type: 'NodeResizeError', status: 'True' }] }],
    ['ModifyVolumeError', { volumeAttributesClassName: 'bad' }, {
      modifyVolumeStatus: { status: 'Infeasible', targetVolumeAttributesClassName: 'bad' },
      conditions: [{ type: 'ModifyVolumeError', status: 'True', reason: 'InvalidArgument' }],
    }],
  ])('marks a current %s as failing, not healthy', (_, spec, status) => {
    const html = render(spec, status)
    expect(html).toContain('Conditions (1) · 1 failing')
    expect(html).toContain(FAILING_DOT)
    expect(html).not.toContain(HEALTHY_DOT)
  })

  it.each(['Resizing', 'FileSystemResizePending', 'ModifyingVolume'])('draws %s as neither healthy nor failing', (type) => {
    for (const status of ['True', 'False']) {
      const html = render(grow, { conditions: [{ type, status }] })
      expect(html).not.toContain(HEALTHY_DOT)
      expect(html).not.toContain('failing')
    }
  })

  it('does not count a left-over error as failing', () => {
    const html = render(grow, {
      allocatedResourceStatuses: { storage: 'NodeResizePending' },
      conditions: [{ type: 'ControllerResizeError', status: 'True', message: 'old' }],
    })
    expect(html).toContain('Waiting for the node')
    expect(html).not.toContain('failing')
    expect(html).not.toContain(HEALTHY_DOT)
    expect(html).not.toContain('Resize failed')
  })

  it('leaves the alarm to Issues when they are shown but keeps the row', () => {
    const alone = render(grow, failedResize)
    expect(alone).toContain('Resize failed')
    expect(alone.match(/volume is optimizing/g)).toHaveLength(2)
    const withIssues = render(grow, failedResize, true)
    expect(withIssues).not.toContain('Resize failed')
    expect(withIssues).toContain('keep it above 2Gi')
  })

  it('shows the requested class with the current one while they differ', () => {
    const rejected = render({ volumeAttributesClassName: 'bad' }, { modifyVolumeStatus: { status: 'Infeasible', targetVolumeAttributesClassName: 'bad' } })
    expect(rejected).toContain('In use: none')
    expect(rejected).toContain('See Conditions for the reason.')
    const settled = render({ volumeAttributesClassName: 'gold' }, { currentVolumeAttributesClassName: 'gold' })
    expect(settled).toContain('gold')
    expect(settled).not.toContain('In use:')
  })

  it('names the size being worked towards only when it is not the requested one', () => {
    const running = { allocatedResources: { storage: '4Gi' }, allocatedResourceStatuses: { storage: 'NodeResizePending' } }
    expect(render(grow, running)).toContain('Resizing To')
    expect(render({ resources: { requests: { storage: '4Gi' } } }, running)).not.toContain('Resizing To')
    expect(render(grow, { ...running, phase: 'Lost' })).not.toContain('Resizing To')
    // Left from an earlier, finished resize.
    for (const storage of ['1500Mi', '2Gi']) expect(render(grow, { ...running, allocatedResources: { storage } })).not.toContain('Resizing To')
  })

  it('adds no rows to a settled claim', () => {
    const request = { resources: { requests: { storage: '1500Mi' } } }
    // A driver that rounds up can leave the allocated size below the capacity for good.
    const html = render(request, { allocatedResources: { storage: '1500Mi' } })
    for (const label of ['Resiz', 'Attributes Class']) expect(html).not.toContain(label)
  })
})
