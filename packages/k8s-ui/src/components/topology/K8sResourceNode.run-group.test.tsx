import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { ReactFlowProvider } from '@xyflow/react'
import { K8sResourceNode } from './K8sResourceNode'

function renderBox(nodeData: Record<string, unknown>): string {
  return renderToString(
    <ReactFlowProvider>
      <K8sResourceNode
        id="rungroup/workflowtemplate/ci/build/ci"
        data={{ kind: 'RunGroup', name: 'build', status: 'neutral', nodeData }}
      />
    </ReactFlowProvider>,
  )
}

describe('run group box', () => {
  it('shows how many runs it stands for and which of them failed', () => {
    const html = renderBox({ hiddenRuns: 796, activeRuns: 0, failedRuns: 80 })
    expect(html).toContain('>Runs<')
    expect(html).toContain('>796 more runs<')
    expect(html).toContain('>80 failed<')
  })

  it('is one button named after its counts and the definition, with no expand control', () => {
    const html = renderBox({ hiddenRuns: 12, failedRuns: 3 })
    expect(html).toContain('aria-label="12 more runs, 3 failed. Open run history of build"')
    expect(html.match(/<button/g)).toHaveLength(1)
    expect(html).not.toContain('>build<')
  })
})
