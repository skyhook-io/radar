import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { InferenceObjectiveRenderer, InferencePoolRenderer } from './InferenceGatewayRenderers'

describe('InferenceGatewayRenderers', () => {
  it('renders v1 InferencePool with target ports, selector, EPP Service, and gateway parent conditions', () => {
    const pool = {
      apiVersion: 'inference.networking.k8s.io/v1',
      kind: 'InferencePool',
      metadata: { name: 'llama-pool', namespace: 'serving' },
      spec: {
        targetPorts: [{ number: 8000 }],
        selector: { matchLabels: { app: 'vllm-llama' } },
        endpointPickerRef: { name: 'llama-epp', port: { number: 9002 }, failureMode: 'FailClose' },
      },
      status: {
        parents: [
          {
            parentRef: { kind: 'Gateway', name: 'inference-gw' },
            controllerName: 'gateway.envoyproxy.io/gatewayclass-controller',
            conditions: [
              { type: 'Accepted', status: 'True', reason: 'Accepted' },
              { type: 'ResolvedRefs', status: 'True', reason: 'ResolvedRefs' },
            ],
          },
        ],
      },
    }
    const html = renderToString(<InferencePoolRenderer data={pool} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Accepted')
    expect(html).toContain('8000')
    expect(html).toContain('llama-epp:9002')
    expect(html).toContain('FailClose')
    expect(html).toContain('vllm-llama')
    expect(html).toContain('Gateway Attachments (1)')
  })

  it('hides synthetic Status/default parent entry on v1alpha2 InferencePool', () => {
    const pool = {
      apiVersion: 'inference.networking.x-k8s.io/v1alpha2',
      kind: 'InferencePool',
      metadata: { name: 'orphan-pool', namespace: 'serving' },
      spec: { targetPortNumber: 8000, extensionRef: { name: 'orphan-epp' } },
      status: {
        parent: [
          {
            parentRef: { kind: 'Status', name: 'default' },
            conditions: [{ type: 'Accepted', status: 'False' }],
          },
        ],
      },
    }
    const html = renderToString(<InferencePoolRenderer data={pool} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Not referenced')
    expect(html).not.toContain('Gateway Attachments')
  })

  it('renders InferenceObjective pool reference and priority', () => {
    const obj = {
      apiVersion: 'llm-d.ai/v1alpha2',
      kind: 'InferenceObjective',
      metadata: { name: 'chat-priority', namespace: 'serving' },
      spec: { poolRef: { name: 'llama-pool' }, priority: 10 },
      status: { conditions: [{ type: 'Accepted', status: 'True', reason: 'Accepted' }] },
    }
    const html = renderToString(<InferenceObjectiveRenderer data={obj} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Inference Objective')
    expect(html).toContain('llama-pool')
    expect(html).toContain('10')
    expect(html).toContain('Accepted')
  })
})
