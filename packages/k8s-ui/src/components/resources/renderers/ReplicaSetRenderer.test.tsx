import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { OperationalIssuesShownContext } from '../../ui/drawer-components'
import { ReplicaSetRenderer } from './ReplicaSetRenderer'

describe('ReplicaSetRenderer', () => {
  const degraded = {
    metadata: { name: 'worker-74b5656749' },
    spec: { replicas: 1 },
    status: { readyReplicas: 0, availableReplicas: 0 },
  }

  it('shows Issues Detected when Operational Issues is not shown', () => {
    const html = renderToStaticMarkup(<ReplicaSetRenderer data={degraded} />)
    expect(html).toContain('Issues Detected')
    expect(html).toContain('1 of 1 pods are not ready')
  })

  it('suppresses replica shortfall warnings when Operational Issues is shown, while keeping ReplicaFailure conditions', () => {
    const html = renderToStaticMarkup(
      <OperationalIssuesShownContext.Provider value={true}>
        <ReplicaSetRenderer data={degraded} />
      </OperationalIssuesShownContext.Provider>,
    )
    expect(html).not.toContain('Issues Detected')

    const withReplicaFailure = {
      ...degraded,
      status: {
        ...degraded.status,
        conditions: [{ type: 'ReplicaFailure', status: 'True', message: 'exceeded quota: pods' }],
      },
    }
    const failureHtml = renderToStaticMarkup(
      <OperationalIssuesShownContext.Provider value={true}>
        <ReplicaSetRenderer data={withReplicaFailure} />
      </OperationalIssuesShownContext.Provider>,
    )
    expect(failureHtml).toContain('Issues Detected')
    expect(failureHtml).toContain('exceeded quota: pods')
    expect(failureHtml).not.toContain('pods are not ready')
  })
})
