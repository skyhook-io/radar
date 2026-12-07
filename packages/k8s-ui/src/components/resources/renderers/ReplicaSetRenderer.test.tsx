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

  it('suppresses duplicate Issues Detected banner when Operational Issues is shown', () => {
    const html = renderToStaticMarkup(
      <OperationalIssuesShownContext.Provider value={true}>
        <ReplicaSetRenderer data={degraded} />
      </OperationalIssuesShownContext.Provider>,
    )
    expect(html).not.toContain('Issues Detected')
  })
})
