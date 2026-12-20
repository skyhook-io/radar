import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { AgentgatewayBackendRenderer, AgentgatewayPolicyRenderer } from './AgentgatewayRenderers'

const CANARY = 'sk-ui-canary-secret-12345'

describe('AgentgatewayRenderers', () => {
  it('renders AgentgatewayBackend AI providers and redacts inline auth keys', () => {
    const backend = {
      apiVersion: 'agentgateway.dev/v1alpha1',
      kind: 'AgentgatewayBackend',
      metadata: { name: 'openai-prod', namespace: 'gateway' },
      spec: {
        ai: { provider: { openai: { model: 'gpt-4o' } } },
        policies: {
          auth: { key: CANARY },
          requestHeaderModifier: { set: [{ name: 'Authorization', value: CANARY }] },
        },
      },
      status: { conditions: [{ type: 'Accepted', status: 'True', reason: 'Accepted' }] },
    }
    const html = renderToString(<AgentgatewayBackendRenderer data={backend} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Agentgateway Backend')
    expect(html).toContain('openai (gpt-4o)')
    expect(html).toContain('Inline credential configured (redacted)')
    expect(html).not.toContain(CANARY)
  })

  it('renders AgentgatewayPolicy targetRefs, discloses targetSelectors, and redacts backend auth', () => {
    const policy = {
      apiVersion: 'agentgateway.dev/v1alpha1',
      kind: 'AgentgatewayPolicy',
      metadata: { name: 'metered-policy', namespace: 'gateway' },
      spec: {
        targetRefs: [{ kind: 'HTTPRoute', name: 'llm-route' }],
        targetSelectors: [{ matchLabels: { tier: 'gpu' } }],
        traffic: { rateLimit: {} },
        backend: { auth: { key: CANARY } },
      },
      status: { conditions: [{ type: 'Accepted', status: 'True' }] },
    }
    const html = renderToString(<AgentgatewayPolicyRenderer data={policy} />).replace(/<!-- -->/g, '')
    expect(html).toContain('HTTPRoute/llm-route')
    expect(html).toContain('1 label selector configured')
    expect(html).toContain('Inline credential configured (redacted)')
    expect(html).not.toContain(CANARY)
  })
})
