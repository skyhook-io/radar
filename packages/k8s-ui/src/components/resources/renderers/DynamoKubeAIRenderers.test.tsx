import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import {
  DynamoComponentDeploymentRenderer,
  DynamoGraphDeploymentRenderer,
  KubeAIModelRenderer,
} from './DynamoKubeAIRenderers'
import {
  getDynamoComponentDeploymentStatus,
  getDynamoGraphDeploymentStatus,
  getKubeAIModelStatus,
} from '../resource-utils-dynamo-kubeai'

const CANARY = 'hf-canary-secret-98765'

describe('DynamoKubeAIRenderers', () => {
  it('renders DynamoGraphDeployment v1beta1 declared vs observed components and honors Ready=False over state=successful', () => {
    const dgd = {
      apiVersion: 'nvidia.com/v1beta1',
      kind: 'DynamoGraphDeployment',
      metadata: { name: 'llama-graph', namespace: 'serving', generation: 2 },
      spec: {
        backendFramework: 'vllm',
        components: [
          {
            name: 'Frontend',
            extraPodSpec: { mainContainer: { env: [{ name: 'HF_TOKEN', value: CANARY }] } },
          },
          { name: 'Worker' },
        ],
      },
      status: {
        observedGeneration: 2,
        state: 'successful',
        components: {
          Frontend: { readyReplicas: 1, replicas: 1 },
          WorkerClique: { availableReplicas: 2, replicas: 2 },
        },
        conditions: [
          { type: 'Available', status: 'True' },
          { type: 'Ready', status: 'False', reason: 'WorkerPending' },
        ],
      },
    }
    expect(getDynamoGraphDeploymentStatus(dgd)).toMatchObject({ text: 'WorkerPending', level: 'unhealthy' })
    const html = renderToString(<DynamoGraphDeploymentRenderer data={dgd} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Dynamo Graph Deployment')
    expect(html).toContain('vllm')
    expect(html).toContain('Frontend')
    expect(html).toContain('2/2 available')
    expect(html).toContain('Worker')
    expect(html).toContain('Pending (not yet observed)')
    expect(html).not.toContain(CANARY)

    const startingDgd = {
      ...dgd,
      status: {
        observedGeneration: 2,
        state: 'pending',
        conditions: [{ type: 'Ready', status: 'False', reason: 'some_resources_are_not_ready' }],
      },
    }
    expect(getDynamoGraphDeploymentStatus(startingDgd)).toMatchObject({ level: 'degraded' })
  })

  it('renders DynamoComponentDeployment v1beta1 schema and flags stale observedGeneration as Updating', () => {
    const staleDcd = {
      apiVersion: 'nvidia.com/v1beta1',
      kind: 'DynamoComponentDeployment',
      metadata: { name: 'llama-worker', namespace: 'serving', generation: 2 },
      spec: { type: 'worker', replicas: 2 },
      status: {
        observedGeneration: 1,
        component: { readyReplicas: 2 },
        conditions: [{ type: 'Ready', status: 'True' }],
      },
    }
    expect(getDynamoComponentDeploymentStatus(staleDcd)).toMatchObject({ text: 'Updating', level: 'degraded' })
    const html = renderToString(<DynamoComponentDeploymentRenderer data={staleDcd} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Dynamo Component Deployment')
    expect(html).toContain('worker')
    expect(html).toContain('2/2 ready')
    expect(html).toContain('Observed generation 1 / 2')

    const rollingDcd = {
      apiVersion: 'nvidia.com/v1beta1',
      kind: 'DynamoComponentDeployment',
      metadata: { name: 'llama-worker', namespace: 'serving', generation: 2 },
      spec: { type: 'worker', replicas: 2 },
      status: {
        observedGeneration: 2,
        component: { readyReplicas: 1 },
        conditions: [{ type: 'Ready', status: 'False', reason: 'Progressing' }],
      },
    }
    expect(getDynamoComponentDeploymentStatus(rollingDcd)).toMatchObject({ text: '1/2 ready', level: 'degraded' })
  })

  it('renders KubeAI Model scale-to-zero as neutral idle, awaiting/scaling as degraded, and omits inline env/file secrets', () => {
    const idleModel = {
      apiVersion: 'kubeai.org/v1',
      kind: 'Model',
      metadata: { name: 'gemma-2b', namespace: 'serving' },
      spec: {
        engine: 'VLLM',
        url: `hf://user:${CANARY}@google/gemma-2b?sig=${CANARY}`,
        features: ['TextGeneration'],
        resourceProfile: 'nvidia-gpu-l4:1',
        minReplicas: 0,
        maxReplicas: 4,
        env: { HUGGING_FACE_HUB_TOKEN: CANARY },
        files: [{ path: '/etc/model.cfg', content: CANARY }],
      },
      status: {
        replicas: { all: 0, ready: 0 },
        cache: { loaded: true },
      },
    }
    expect(getKubeAIModelStatus(idleModel)).toMatchObject({ text: 'Scaled to zero', level: 'neutral' })
    const html = renderToString(<KubeAIModelRenderer data={idleModel} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Scaled to zero')
    expect(html).toContain('VLLM')
    expect(html).toContain('Loaded')
    expect(html).toContain('HUGGING_FACE_HUB_TOKEN')
    expect(html).toContain('/etc/model.cfg')
    expect(html).not.toContain(CANARY)

    const awaitingModel = {
      apiVersion: 'kubeai.org/v1',
      kind: 'Model',
      metadata: { name: 'llama-70b', namespace: 'serving' },
      spec: { engine: 'VLLM', replicas: 2, minReplicas: 2 },
      status: { replicas: { all: 0, ready: 0 } },
    }
    expect(getKubeAIModelStatus(awaitingModel)).toMatchObject({ text: 'Awaiting replicas (0/2)', level: 'degraded' })

    const scalingModel = {
      apiVersion: 'kubeai.org/v1',
      kind: 'Model',
      metadata: { name: 'llama-70b', namespace: 'serving' },
      spec: { engine: 'VLLM', replicas: 2, minReplicas: 2 },
      status: { replicas: { all: 1, ready: 1 } },
    }
    expect(getKubeAIModelStatus(scalingModel)).toMatchObject({ text: 'Scaling (1/2)', level: 'degraded' })

    const drainingModel = {
      apiVersion: 'kubeai.org/v1',
      kind: 'Model',
      metadata: { name: 'llama-draining', namespace: 'serving' },
      spec: { engine: 'VLLM', replicas: 1, minReplicas: 0 },
      status: { replicas: { all: 3, ready: 3 } },
    }
    expect(getKubeAIModelStatus(drainingModel)).toMatchObject({ text: 'Scaling down (3 → 1)', level: 'degraded' })

    const noStatusModel = {
      apiVersion: 'kubeai.org/v1',
      kind: 'Model',
      metadata: { name: 'llama-new', namespace: 'serving' },
      spec: { engine: 'VLLM', replicas: 2 },
    }
    const noStatusHtml = renderToString(<KubeAIModelRenderer data={noStatusModel} />).replace(/<!-- -->/g, '')
    expect(noStatusHtml).toContain('2 desired')
    expect(noStatusHtml).not.toContain('0/2 ready')

    const observedOnlyModel = {
      apiVersion: 'kubeai.org/v1',
      kind: 'Model',
      metadata: { name: 'llama-obs', namespace: 'serving' },
      spec: { engine: 'VLLM' },
      status: { replicas: { all: 3, ready: 3 } },
    }
    expect(getKubeAIModelStatus(observedOnlyModel)).toMatchObject({ text: 'Ready (3/3 observed)', level: 'healthy' })
    const obsHtml = renderToString(<KubeAIModelRenderer data={observedOnlyModel} />).replace(/<!-- -->/g, '')
    expect(obsHtml).toContain('3/3 ready (observed)')
  })
})
