import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { AgentgatewayBackendRenderer, AgentgatewayPolicyRenderer } from './AgentgatewayRenderers'
import { getAgentgatewayBackendStatus, getAgentgatewayPolicyStatus } from '../resource-utils-agentgateway'

const CANARY = 'sk-ui-canary-secret-12345'

describe('AgentgatewayRenderers', () => {
  it('renders AgentgatewayBackend AI providers, nested auth, both secretRef+inline, and PartiallyValid degraded badge', () => {
    const backend = {
      apiVersion: 'agentgateway.dev/v1alpha1',
      kind: 'AgentgatewayBackend',
      metadata: { name: 'openai-prod', namespace: 'gateway' },
      spec: {
        ai: {
          groups: [
            {
              providers: [
                {
                  openai: { model: 'gpt-4o' },
                  policies: { auth: { secretRef: { name: 'openai-secret' }, key: CANARY } },
                },
              ],
            },
          ],
        },
        policies: {
          requestHeaderModifier: { set: [{ name: 'Authorization', value: CANARY }] },
        },
      },
      status: {
        conditions: [{ type: 'Accepted', status: 'True', reason: 'PartiallyValid', message: 'fallback invalid' }],
      },
    }
    expect(getAgentgatewayBackendStatus(backend)).toMatchObject({ text: 'PartiallyValid', level: 'degraded' })
    const html = renderToString(<AgentgatewayBackendRenderer data={backend} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Agentgateway Backend')
    expect(html).toContain('openai (gpt-4o)')
    expect(html).toContain('openai-secret')
    expect(html).toContain('Inline credential configured (redacted)')
    expect(html).toContain('PartiallyValid')
    expect(html).not.toContain(CANARY)
  })

  it('renders AgentgatewayPolicy ancestor rejection, structured targetSelectors, and redacts backend auth', () => {
    const policy = {
      apiVersion: 'agentgateway.dev/v1alpha1',
      kind: 'AgentgatewayPolicy',
      metadata: { name: 'metered-policy', namespace: 'gateway' },
      spec: {
        targetSelectors: [
          { group: 'gateway.networking.k8s.io', kind: 'HTTPRoute', matchLabels: { tier: 'gpu' }, sectionName: 'https', port: 443 },
        ],
        traffic: { rateLimit: {} },
        backend: { auth: { key: CANARY } },
      },
      status: {
        ancestors: [
          {
            ancestorRef: { kind: 'Gateway', name: 'ai-gw' },
            controllerName: 'agentgateway.dev/controller',
            conditions: [
              { type: 'Attached', status: 'False', reason: 'NoMatchingTarget', message: 'no route matched tier=gpu' },
            ],
          },
        ],
      },
    }
    expect(getAgentgatewayPolicyStatus(policy)).toMatchObject({ text: 'NoMatchingTarget', level: 'unhealthy' })
    const html = renderToString(<AgentgatewayPolicyRenderer data={policy} />).replace(/<!-- -->/g, '')
    expect(html).toContain('NoMatchingTarget')
    expect(html).toContain('HTTPRoute.gateway.networking.k8s.io[tier=gpu] (https):443')
    expect(html).toContain('Gateway/ai-gw')
    expect(html).toContain('Inline credential configured (redacted)')
    expect(html).not.toContain(CANARY)
  })

  it('renders AgentgatewayPolicy targetRefs cleanly when targetSelectors is omitted', () => {
    const policy = {
      apiVersion: 'agentgateway.dev/v1alpha1',
      kind: 'AgentgatewayPolicy',
      metadata: { name: 'ref-policy', namespace: 'gateway' },
      spec: {
        targetRefs: [{ kind: 'HTTPRoute', name: 'llm-route' }],
        traffic: { rateLimit: {} },
      },
      status: {
        ancestors: [
          {
            ancestorRef: { kind: 'Gateway', name: 'ai-gw' },
            conditions: [{ type: 'Accepted', status: 'True' }],
          },
        ],
      },
    }
    expect(getAgentgatewayPolicyStatus(policy)).toMatchObject({ text: 'Accepted', level: 'healthy' })
    const html = renderToString(<AgentgatewayPolicyRenderer data={policy} />).replace(/<!-- -->/g, '')
    expect(html).toContain('HTTPRoute/llm-route')
    expect(html).toContain('Accepted')
  })
})
