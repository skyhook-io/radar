import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import {
  DynamoComponentDeploymentRenderer,
  DynamoGraphDeploymentRenderer,
  KubeAIModelRenderer,
} from './DynamoKubeAIRenderers'

const CANARY = 'hf-canary-secret-98765'

describe('DynamoKubeAIRenderers', () => {
  it('renders DynamoGraphDeployment v1beta1 components without leaking env secrets', () => {
    const dgd = {
      apiVersion: 'nvidia.com/v1beta1',
      kind: 'DynamoGraphDeployment',
      metadata: { name: 'llama-graph', namespace: 'serving' },
      spec: {
        backendFramework: 'vllm',
        services: {
          Frontend: { extraPodSpec: { mainContainer: { env: [{ name: 'HF_TOKEN', value: CANARY }] } } },
        },
      },
      status: {
        state: 'successful',
        components: { Frontend: { readyReplicas: 1, replicas: 1 }, Worker: { readyReplicas: 2, replicas: 2 } },
      },
    }
    const html = renderToString(<DynamoGraphDeploymentRenderer data={dgd} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Dynamo Graph Deployment')
    expect(html).toContain('vllm')
    expect(html).toContain('Frontend')
    expect(html).toContain('2/2 ready')
    expect(html).not.toContain(CANARY)
  })

  it('renders DynamoComponentDeployment status and replicas', () => {
    const dcd = {
      apiVersion: 'nvidia.com/v1beta1',
      kind: 'DynamoComponentDeployment',
      metadata: { name: 'llama-worker', namespace: 'serving' },
      spec: { componentType: 'worker', replicas: 2 },
      status: { readyReplicas: 2, conditions: [{ type: 'Ready', status: 'True' }] },
    }
    const html = renderToString(<DynamoComponentDeploymentRenderer data={dcd} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Dynamo Component Deployment')
    expect(html).toContain('worker')
    expect(html).toContain('2/2 ready')
  })

  it('renders KubeAI Model scale-to-zero as neutral idle and omits inline env values', () => {
    const model = {
      apiVersion: 'kubeai.org/v1',
      kind: 'Model',
      metadata: { name: 'gemma-2b', namespace: 'serving' },
      spec: {
        engine: 'VLLM',
        url: 'hf://google/gemma-2b',
        features: ['TextGeneration'],
        resourceProfile: 'nvidia-gpu-l4:1',
        minReplicas: 0,
        maxReplicas: 4,
        env: { HUGGING_FACE_HUB_TOKEN: CANARY },
      },
      status: {
        replicas: { all: 0, ready: 0 },
        cache: { loaded: true },
      },
    }
    const html = renderToString(<KubeAIModelRenderer data={model} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Scaled to zero')
    expect(html).toContain('VLLM')
    expect(html).toContain('Loaded')
    expect(html).toContain('HUGGING_FACE_HUB_TOKEN')
    expect(html).not.toContain(CANARY)
  })
})
