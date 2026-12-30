import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { ResourceRendererDispatch } from '../../shared/ResourceRendererDispatch'
import { InferenceServiceRenderer, inferenceServiceConditionTone } from './InferenceServiceRenderer'
import { LLMInferenceServiceRenderer, llmInferenceServiceConditionTone } from './LLMInferenceServiceRenderer'
import { getInferenceServiceStatus, getLLMInferenceServiceStatus } from '../resource-utils-kserve'

describe('InferenceServiceRenderer', () => {
  it('renders Standard mode model state, lastFailureInfo caveat, canaries, and NEVER observedGeneration lag', () => {
    const data = {
      apiVersion: 'serving.kserve.io/v1beta1',
      kind: 'InferenceService',
      metadata: { name: 'llama-3', namespace: 'ml', generation: 5 },
      spec: {
        predictor: {
          model: {
            modelFormat: { name: 'huggingface' },
            storageUri: 'hf://meta-llama/Llama-3-8B',
            runtime: 'kserve-huggingfaceserver',
          },
        },
      },
      status: {
        observedGeneration: 2, // Must NEVER emit a generation lag warning!
        deploymentMode: 'Standard',
        servingRuntimeName: 'kserve-huggingfaceserver',
        url: 'http://llama-3.ml.example.com',
        modelStatus: {
          transitionStatus: 'UpToDate',
          states: { targetModelState: 'Loaded' },
          lastFailureInfo: { reason: 'OOMKilled', exitCode: 137, message: 'CUDA out of memory' },
        },
        canaryStatuses: [
          { name: 'llama-3-canary', ready: true, trafficPercent: 10 },
        ],
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'PredictorReady', status: 'True' },
          { type: 'Stopped', status: 'False' },
        ],
      },
    }

    expect(inferenceServiceConditionTone(data, { type: 'Stopped', status: 'False' })).toBe('unknown')

    const html = renderToStaticMarkup(
      <ResourceRendererDispatch
        resource={{ kind: 'inferenceservices', namespace: 'ml', name: 'llama-3' }}
        data={data}
        onCopy={() => {}}
        copied={null}
        showCommonSections={false}
      />,
    )
    expect(html).toContain('Serving Overview')
    expect(html).toContain('Standard')
    expect(html).toContain('kserve-huggingfaceserver')
    expect(html).toContain('Last recorded load failure: OOMKilled (exit 137)')
    expect(html).toContain('Retained by KServe across recovery')
    expect(html).toContain('llama-3-canary')
    expect(html).toContain('10% configured')
    expect(html).not.toContain('Observed generation differs')
  })

  it('uses "Last Ready Revision" wording in Knative mode, renders plain declared runtime without status runtime, and ignores modelStatus in ModelMesh mode', () => {
    const knative = {
      apiVersion: 'serving.kserve.io/v1beta1',
      kind: 'InferenceService',
      metadata: { name: 'fraud', namespace: 'ml' },
      spec: {
        predictor: { model: { runtime: 'declared-only-rt' } },
      },
      status: {
        deploymentMode: 'Serverless',
        modelStatus: { transitionStatus: 'InvalidSpec' },
        components: {
          predictor: {
            latestReadyRevision: 'fraud-predictor-00001',
            latestCreatedRevision: 'fraud-predictor-00002',
            traffic: [{ revisionName: 'fraud-predictor-00001', percent: 100 }],
          },
        },
        conditions: [{ type: 'Ready', status: 'False', reason: 'RevisionFailed' }],
      },
    }
    const htmlK = renderToStaticMarkup(<InferenceServiceRenderer data={knative} />)
    expect(htmlK).toContain('Last Ready Revision')
    expect(htmlK).toContain('fraud-predictor-00001')
    expect(htmlK).toContain('declared route weights, not measured requests')
    expect(htmlK).toContain('Invalid model specification')
    expect(htmlK).toContain('Declared Runtime')
    expect(htmlK).toContain('declared-only-rt')
    expect(htmlK).not.toContain('still serving')

    const mesh = {
      apiVersion: 'serving.kserve.io/v1beta1',
      kind: 'InferenceService',
      metadata: { name: 'mm', namespace: 'ml' },
      status: {
        deploymentMode: 'ModelMesh',
        modelStatus: { transitionStatus: 'BlockedByFailedLoad' },
        conditions: [{ type: 'Ready', status: 'True' }],
      },
    }
    expect(getInferenceServiceStatus(mesh).text).toBe('Ready')
    const htmlM = renderToStaticMarkup(<InferenceServiceRenderer data={mesh} />)
    expect(htmlM).toContain('ModelMesh status is managed by a separate controller')
    expect(htmlM).not.toContain('Predictor Model State')
  })

  it('omits empty transitionStatus badge on stopped InferenceService', () => {
    const stopped = {
      apiVersion: 'serving.kserve.io/v1beta1',
      kind: 'InferenceService',
      metadata: { name: 'stopped-isvc', namespace: 'ml', annotations: { 'serving.kserve.io/stop': 'true' } },
      status: {
        deploymentMode: 'Standard',
        modelStatus: { transitionStatus: '' },
        conditions: [
          { type: 'Stopped', status: 'True' },
          { type: 'Ready', status: 'False', reason: 'Stopped' },
        ],
      },
    }
    const html = renderToStaticMarkup(<InferenceServiceRenderer data={stopped} />)
    expect(html).toContain('Serving stopped by request')
    expect(html).not.toContain('(empty)')
  })
})

describe('LLMInferenceServiceRenderer', () => {
  it('renders model, disaggregated prefill, plain-word parallelism, router links, and neutral informational conditions', () => {
    const data = {
      apiVersion: 'serving.kserve.io/v1alpha2',
      kind: 'LLMInferenceService',
      metadata: { name: 'qwen-72b', namespace: 'ml' },
      spec: {
        replicas: 2,
        model: { name: 'Qwen/Qwen2.5-72B', uri: 'hf://Qwen/Qwen2.5-72B' },
        prefill: { replicas: 1 },
        parallelism: { tensor: 4, pipeline: 2 },
        router: {
          gateway: { refs: [{ name: 'ai-gw', namespace: 'infra' }] },
          route: { http: { refs: [{ name: 'qwen-route' }] } },
          scheduler: { pool: { ref: { name: 'qwen-pool' } } },
        },
      },
      status: {
        url: 'https://qwen.ml.example.com',
        conditions: [
          { type: 'Ready', status: 'False', reason: 'WorkloadsNotReady' },
          { type: 'MainWorkloadReady', status: 'True', reason: 'Ready' },
          { type: 'PrefillWorkloadReady', status: 'False', reason: 'ImagePullBackOff', message: 'image pull failed' },
          { type: 'PerModelPathsDropped', status: 'False', reason: 'SingleModel' },
          { type: 'GroupDegraded', status: 'True', reason: 'PodUnhealthy' },
        ],
      },
    }

    expect(llmInferenceServiceConditionTone(data, { type: 'GroupDegraded', status: 'True' })).toBe('warning')
    expect(llmInferenceServiceConditionTone(data, { type: 'ScalingReady', status: 'False', reason: 'WVAUnsupported' })).toBe('unknown')

    const html = renderToStaticMarkup(
      <ResourceRendererDispatch
        resource={{ kind: 'llminferenceservices', namespace: 'ml', name: 'qwen-72b' }}
        data={data}
        onCopy={() => {}}
        copied={null}
        showCommonSections={false}
      />,
    )
    expect(html).toContain('LLM Serving Overview')
    expect(html).toContain('Qwen/Qwen2.5-72B')
    expect(html).toContain('Tensor 4 · Pipeline 2')
    expect(html).toContain('Prefill Replicas (Disaggregated)')
    expect(html).toContain('ai-gw')
    expect(html).toContain('qwen-route')
    expect(html).toContain('qwen-pool')
    expect(html).toContain('PrefillWorkloadReady')
    expect(html).toContain('PerModelPathsDropped')
  })

  it('recognizes explicit stop, failed stop, PresetsCombined=False, and ignores WVAUnsupported', () => {
    const stopped = {
      apiVersion: 'serving.kserve.io/v1alpha2',
      kind: 'LLMInferenceService',
      metadata: { name: 'qwen-72b', namespace: 'ml', annotations: { 'serving.kserve.io/stop': 'true' } },
      status: {
        conditions: [
          { type: 'Ready', status: 'False', reason: 'Stopped' },
          { type: 'WorkloadsReady', status: 'False', reason: 'Stopped' },
          { type: 'DisaggregatedSetUsed', status: 'False', reason: 'Unified' },
        ],
      },
    }
    expect(getLLMInferenceServiceStatus(stopped).text).toBe('Stopped')
    expect(getLLMInferenceServiceStatus(stopped).level).toBe('neutral')
    const html = renderToStaticMarkup(<LLMInferenceServiceRenderer data={stopped} />)
    expect(html).toContain('LLM serving stopped by request')

    const failedDuringStop = {
      apiVersion: 'serving.kserve.io/v1alpha2',
      kind: 'LLMInferenceService',
      metadata: { name: 'qwen-72b', namespace: 'ml', annotations: { 'serving.kserve.io/stop': 'true' } },
      status: {
        conditions: [
          { type: 'Ready', status: 'False', reason: 'Stopped' },
          { type: 'HTTPRoutesReady', status: 'False', reason: 'InvalidRoute' },
        ],
      },
    }
    expect(getLLMInferenceServiceStatus(failedDuringStop)).toMatchObject({ text: 'InvalidRoute', level: 'unhealthy' })

    const groupDegradedDuringStop = {
      apiVersion: 'serving.kserve.io/v1alpha2',
      kind: 'LLMInferenceService',
      metadata: { name: 'qwen-72b', namespace: 'ml', annotations: { 'serving.kserve.io/stop': 'true' } },
      status: {
        conditions: [
          { type: 'Ready', status: 'False', reason: 'Stopped' },
          { type: 'GroupDegraded', status: 'True', reason: 'WorkerPoolDegraded' },
        ],
      },
    }
    expect(getLLMInferenceServiceStatus(groupDegradedDuringStop)).toMatchObject({ text: 'WorkerPoolDegraded', level: 'degraded' })

    const presetFailed = {
      apiVersion: 'serving.kserve.io/v1alpha2',
      kind: 'LLMInferenceService',
      metadata: { name: 'qwen-72b', namespace: 'ml' },
      status: {
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'PresetsCombined', status: 'False', reason: 'PresetNotFound' },
        ],
      },
    }
    expect(getLLMInferenceServiceStatus(presetFailed)).toMatchObject({ text: 'PresetNotFound', level: 'unhealthy' })

    const wvaHealthy = {
      apiVersion: 'serving.kserve.io/v1alpha2',
      kind: 'LLMInferenceService',
      metadata: { name: 'qwen-72b', namespace: 'ml' },
      status: {
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'ScalingReady', status: 'False', reason: 'WVAUnsupported' },
        ],
      },
    }
    expect(getLLMInferenceServiceStatus(wvaHealthy)).toMatchObject({ text: 'Ready', level: 'healthy' })
  })

  it('renders controller-managed Gateways and HTTPRoutes from status.router.gateways[]', () => {
    const observed = {
      apiVersion: 'serving.kserve.io/v1alpha2',
      kind: 'LLMInferenceService',
      metadata: { name: 'managed-llm', namespace: 'ml' },
      spec: {
        model: { name: 'Qwen/Qwen3-32B' },
      },
      status: {
        router: {
          gateways: [
            {
              group: 'gateway.networking.k8s.io',
              kind: 'Gateway',
              name: 'kserve-managed-gw',
              namespace: 'kserve-system',
              httpRoutes: [
                {
                  group: 'gateway.networking.k8s.io',
                  kind: 'HTTPRoute',
                  name: 'managed-llm-route',
                  namespace: 'ml',
                },
              ],
            },
          ],
        },
        conditions: [{ type: 'Ready', status: 'True' }],
      },
    }
    const html = renderToStaticMarkup(<LLMInferenceServiceRenderer data={observed} />)
    expect(html).toContain('Routing &amp; Inference Gateway')
    expect(html).toContain('kserve-managed-gw')
    expect(html).toContain('managed-llm-route')
  })
})
