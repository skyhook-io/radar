import { KeyRound, Network, Shield } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, ResourceLink, type ConditionTone } from '../../ui/drawer-components'
import type { ResourceRef } from '../../../types'
import { getAgentgatewayBackendType, getAgentgatewayStatus } from '../resource-utils-agentgateway'

interface RendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

function agwConditionTone(condition: any): ConditionTone {
  const status = String(condition?.status ?? '')
  if (status === 'True') return 'ok'
  if (status === 'False') return 'fail'
  return 'unknown'
}

function extractAIProviders(ai: any): { provider: string; model?: string }[] {
  if (!ai || typeof ai !== 'object') return []
  const out: { provider: string; model?: string }[] = []
  const inspect = (obj: any) => {
    if (!obj || typeof obj !== 'object') return
    for (const key of ['openai', 'anthropic', 'vertexai', 'gemini', 'bedrock', 'azureopenai']) {
      if (obj[key] && typeof obj[key] === 'object') {
        out.push({ provider: key, model: obj[key].model })
      }
    }
  }
  inspect(ai.provider)
  if (Array.isArray(ai.groups)) {
    for (const g of ai.groups) {
      if (Array.isArray(g?.providers)) {
        for (const p of g.providers) {
          inspect(p)
        }
      }
    }
  }
  return out
}

// Safely summarizes auth configuration — NEVER displays inline keys or tokens.
function renderAuthSummary(auth: any, namespace: string, onNavigate?: (ref: ResourceRef) => void) {
  if (!auth || typeof auth !== 'object') return null
  if (auth.secretRef?.name) {
    return onNavigate ? (
      <ResourceLink
        name={auth.secretRef.name}
        kind="secrets"
        namespace={namespace}
        onNavigate={() =>
          onNavigate({
            kind: 'Secret',
            group: '',
            namespace,
            name: auth.secretRef.name,
          })
        }
      />
    ) : (
      `Secret: ${auth.secretRef.name}`
    )
  }
  if (auth.key || auth.token || auth.apiKey || auth.password || auth.inline) {
    return <span className="text-theme-text-secondary">Inline credential configured (redacted)</span>
  }
  if (auth.passthrough) {
    return 'Passthrough'
  }
  if (auth.aws) {
    return 'AWS IAM'
  }
  if (auth.gcp) {
    return 'GCP IAM'
  }
  return 'Configured'
}

export function AgentgatewayBackendRenderer({ data, onNavigate }: RendererProps) {
  const status = getAgentgatewayStatus(data)
  const backendType = getAgentgatewayBackendType(data)
  const namespace = data?.metadata?.namespace || ''
  const spec = data?.spec ?? {}
  const providers = extractAIProviders(spec.ai)
  const mcpTargets = Array.isArray(spec.mcp?.targets) ? spec.mcp.targets : []
  const authNode = spec.policies?.auth
  const authSummary = renderAuthSummary(authNode, namespace, onNavigate)
  const hasHeaderMutations = Boolean(spec.policies?.requestHeaderModifier || spec.policies?.responseHeaderModifier)
  const conditions = Array.isArray(data?.status?.conditions) ? data.status.conditions : []

  return (
    <>
      <Section title="Agentgateway Backend" icon={Network} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={<span className={clsx('badge-sm', status.color)}>{status.text}</span>}
          />
          <Property label="Backend Type" value={backendType} />
          {providers.length > 0 && (
            <Property
              label="AI Providers"
              value={providers.map((p) => (p.model ? `${p.provider} (${p.model})` : p.provider)).join(', ')}
            />
          )}
          {mcpTargets.length > 0 && (
            <Property
              label="MCP Targets"
              value={mcpTargets.map((t: any) => t?.name || 'target').join(', ')}
            />
          )}
          {spec.static?.host && (
            <Property
              label="Static Host"
              value={spec.static.port ? `${spec.static.host}:${spec.static.port}` : spec.static.host}
            />
          )}
        </PropertyList>
      </Section>

      {(authSummary || hasHeaderMutations) && (
        <Section title="Credentials & Policies" icon={KeyRound} defaultExpanded>
          <PropertyList>
            {authSummary && <Property label="Authentication" value={authSummary} />}
            {hasHeaderMutations && (
              <Property label="Header Modifiers" value="Configured (values omitted)" />
            )}
          </PropertyList>
        </Section>
      )}

      {conditions.length > 0 && (
        <ConditionsSection conditions={conditions} getConditionTone={agwConditionTone} />
      )}
    </>
  )
}

export function AgentgatewayPolicyRenderer({ data, onNavigate }: RendererProps) {
  const status = getAgentgatewayStatus(data)
  const namespace = data?.metadata?.namespace || ''
  const spec = data?.spec ?? {}
  const targetRefs = Array.isArray(spec.targetRefs) ? spec.targetRefs : []
  const targetSelectors = Array.isArray(spec.targetSelectors) ? spec.targetSelectors : []
  const authSummary = renderAuthSummary(spec.backend?.auth, namespace, onNavigate)
  const sections = ['frontend', 'traffic', 'backend'].filter((k) => Boolean(spec[k]))
  const trafficFeatures = spec.traffic && typeof spec.traffic === 'object'
    ? Object.keys(spec.traffic)
    : []
  const conditions = Array.isArray(data?.status?.conditions) ? data.status.conditions : []

  return (
    <>
      <Section title="Agentgateway Policy" icon={Shield} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={<span className={clsx('badge-sm', status.color)}>{status.text}</span>}
          />
          {sections.length > 0 && (
            <Property label="Policy Scopes" value={sections.join(', ')} />
          )}
          {trafficFeatures.length > 0 && (
            <Property label="Traffic Controls" value={trafficFeatures.join(', ')} />
          )}
          {authSummary && <Property label="Backend Auth" value={authSummary} />}
        </PropertyList>
      </Section>

      {(targetRefs.length > 0 || targetSelectors.length > 0) && (
        <Section title="Targets" icon={Network} defaultExpanded>
          <PropertyList>
            {targetRefs.length > 0 && (
              <Property
                label="Target Refs"
                value={targetRefs
                  .map((r: any) => `${r?.kind || 'Resource'}/${r?.name || '—'}${r?.sectionName ? ` (${r.sectionName})` : ''}`)
                  .join(', ')}
              />
            )}
            {targetSelectors.length > 0 && (
              <Property
                label="Target Selectors"
                value={`${targetSelectors.length} label selector${targetSelectors.length === 1 ? '' : 's'} configured`}
              />
            )}
          </PropertyList>
        </Section>
      )}

      {conditions.length > 0 && (
        <ConditionsSection conditions={conditions} getConditionTone={agwConditionTone} />
      )}
    </>
  )
}
