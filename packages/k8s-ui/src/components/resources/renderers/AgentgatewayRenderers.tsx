import { KeyRound, Network, Shield } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, ResourceLink, type ConditionTone } from '../../ui/drawer-components'
import type { ResourceRef } from '../../../types'
import {
  getAgentgatewayBackendStatus,
  getAgentgatewayBackendType,
  getAgentgatewayPolicyStatus,
} from '../resource-utils-agentgateway'

interface RendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

const QUALIFIED_SUCCESS_REASONS = new Set(['PartiallyValid', 'PartiallyProgrammed'])

function agwConditionTone(condition: any): ConditionTone {
  const status = String(condition?.status ?? '')
  const reason = String(condition?.reason ?? '').trim()
  if (status === 'True') {
    return QUALIFIED_SUCCESS_REASONS.has(reason) ? 'warning' : 'ok'
  }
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

interface AuthLocation {
  scope: string
  auth: any
}

function collectBackendAuthLocations(spec: any): AuthLocation[] {
  if (!spec || typeof spec !== 'object') return []
  const found: AuthLocation[] = []
  if (spec.policies?.auth) {
    found.push({ scope: 'Backend', auth: spec.policies.auth })
  }
  if (spec.ai?.provider?.policies?.auth) {
    found.push({ scope: 'AI provider', auth: spec.ai.provider.policies.auth })
  }
  if (Array.isArray(spec.ai?.groups)) {
    for (const g of spec.ai.groups) {
      if (!Array.isArray(g?.providers)) continue
      for (const p of g.providers) {
        if (p?.policies?.auth) {
          const provName = ['openai', 'anthropic', 'vertexai', 'gemini', 'bedrock', 'azureopenai']
            .find((k) => Boolean(p[k])) || 'provider'
          found.push({ scope: `AI (${provName})`, auth: p.policies.auth })
        }
      }
    }
  }
  if (Array.isArray(spec.mcp?.targets)) {
    for (const t of spec.mcp.targets) {
      const mcpAuth = t?.policies?.auth ?? t?.static?.policies?.auth
      if (mcpAuth) {
        found.push({ scope: `MCP (${t?.name || 'target'})`, auth: mcpAuth })
      }
    }
  }
  return found
}

function hasAnyHeaderMutations(spec: any): boolean {
  const check = (policies: any) =>
    Boolean(policies?.requestHeaderModifier || policies?.responseHeaderModifier)
  if (check(spec?.policies) || check(spec?.ai?.provider?.policies)) return true
  if (Array.isArray(spec?.ai?.groups)) {
    for (const g of spec.ai.groups) {
      if (Array.isArray(g?.providers) && g.providers.some((p: any) => check(p?.policies))) {
        return true
      }
    }
  }
  if (Array.isArray(spec?.mcp?.targets) && spec.mcp.targets.some((t: any) => check(t?.policies) || check(t?.static?.policies))) {
    return true
  }
  return false
}

// Safely summarizes auth configuration — NEVER displays inline keys or tokens.
// Shows BOTH Secret reference and inline redacted indicator if both are set.
function renderAuthSummary(auth: any, namespace: string, onNavigate?: (ref: ResourceRef) => void) {
  if (!auth || typeof auth !== 'object') return null
  const parts: React.ReactNode[] = []

  if (auth.secretRef?.name) {
    parts.push(
      onNavigate ? (
        <ResourceLink
          key="secretRef"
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
        <span key="secretRef">{`Secret: ${auth.secretRef.name}`}</span>
      ),
    )
  }

  const hasInline = Boolean(
    auth.key || auth.token || auth.apiKey || auth.password || auth.clientSecret || auth.inline || auth.jwks,
  )
  if (hasInline) {
    parts.push(
      <span key="inline" className="text-theme-text-secondary">
        Inline credential configured (redacted)
      </span>,
    )
  }

  if (auth.passthrough) parts.push(<span key="passthrough">Passthrough</span>)
  if (auth.aws) parts.push(<span key="aws">AWS IAM</span>)
  if (auth.gcp) parts.push(<span key="gcp">GCP IAM</span>)

  if (parts.length === 0) return 'Configured'
  if (parts.length === 1) return parts[0]
  return (
    <span className="inline-flex flex-wrap items-center gap-1.5">
      {parts.map((part, idx) => (
        <span key={idx} className="inline-flex items-center gap-1.5">
          {idx > 0 && <span className="text-theme-text-tertiary">+</span>}
          {part}
        </span>
      ))}
    </span>
  )
}

function formatTargetSelector(selector: any): string {
  if (!selector || typeof selector !== 'object') return 'selector'
  const group = typeof selector.group === 'string' ? selector.group : ''
  const kind = typeof selector.kind === 'string' ? selector.kind : ''
  const section = typeof selector.sectionName === 'string' ? selector.sectionName : ''
  const port = typeof selector.port === 'number' && selector.port > 0 ? selector.port : null
  const head = kind && group ? `${kind}.${group}` : kind || group || 'Resource'
  const labels = selector.matchLabels && typeof selector.matchLabels === 'object'
    ? Object.entries(selector.matchLabels)
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([k, v]) => `${k}=${String(v)}`)
    : []
  const labelPart = labels.length > 0 ? `[${labels.join(', ')}]` : ''
  const sectionPart = section ? ` (${section})` : ''
  const portPart = port !== null ? `:${port}` : ''
  return `${head}${labelPart}${sectionPart}${portPart}`
}

function formatAncestorName(ancestor: any): string {
  const ref = ancestor?.ancestorRef
  if (!ref || typeof ref !== 'object') return 'Ancestor'
  const kind = ref.kind || 'Gateway'
  const ns = ref.namespace ? `${ref.namespace}/` : ''
  const name = ref.name || '—'
  const section = ref.sectionName ? `:${ref.sectionName}` : ''
  return `${kind}/${ns}${name}${section}`
}

export function AgentgatewayBackendRenderer({ data, onNavigate }: RendererProps) {
  const status = getAgentgatewayBackendStatus(data)
  const backendType = getAgentgatewayBackendType(data)
  const namespace = data?.metadata?.namespace || ''
  const spec = data?.spec ?? {}
  const providers = extractAIProviders(spec.ai)
  const mcpTargets = Array.isArray(spec.mcp?.targets) ? spec.mcp.targets : []
  const authLocations = collectBackendAuthLocations(spec)
  const hasHeaderMutations = hasAnyHeaderMutations(spec)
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

      {(authLocations.length > 0 || hasHeaderMutations) && (
        <Section title="Credentials & Policies" icon={KeyRound} defaultExpanded>
          <PropertyList>
            {authLocations.map((loc, idx) => (
              <Property
                key={`${loc.scope}-${idx}`}
                label={authLocations.length === 1 && loc.scope === 'Backend' ? 'Authentication' : `${loc.scope} Auth`}
                value={renderAuthSummary(loc.auth, namespace, onNavigate)}
              />
            ))}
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
  const status = getAgentgatewayPolicyStatus(data)
  const namespace = data?.metadata?.namespace || ''
  const spec = data?.spec ?? {}
  const targetRefs = Array.isArray(spec.targetRefs) ? spec.targetRefs : []
  const targetSelectors = Array.isArray(spec.targetSelectors) ? spec.targetSelectors : []
  const authSummary = renderAuthSummary(spec.backend?.auth, namespace, onNavigate)
  const sections = ['frontend', 'traffic', 'backend'].filter((k) => Boolean(spec[k]))
  const trafficFeatures = spec.traffic && typeof spec.traffic === 'object'
    ? Object.keys(spec.traffic)
    : []
  const ancestors = Array.isArray(data?.status?.ancestors) ? data.status.ancestors : []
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
                  .map((r: any) => {
                    const sec = r?.sectionName ? ` (${r.sectionName})` : ''
                    const port = typeof r?.port === 'number' && r.port > 0 ? `:${r.port}` : ''
                    return `${r?.kind || 'Resource'}/${r?.name || '—'}${sec}${port}`
                  })
                  .join(', ')}
              />
            )}
            {targetSelectors.length > 0 && (
              <Property
                label="Target Selectors"
                value={targetSelectors.map((s: any) => formatTargetSelector(s)).join('; ')}
              />
            )}
          </PropertyList>
        </Section>
      )}

      {ancestors.length > 0 && (
        <Section title="Ancestor Attachment" icon={Network} defaultExpanded>
          <div className="space-y-2 text-xs">
            {ancestors.map((ancestor: any, idx: number) => {
              const ancConds = Array.isArray(ancestor?.conditions) ? ancestor.conditions : []
              return (
                <div
                  key={`${formatAncestorName(ancestor)}-${ancestor?.controllerName || idx}`}
                  className="rounded border border-theme-border bg-theme-surface/50 px-2.5 py-2 space-y-1"
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-medium text-theme-text-primary">{formatAncestorName(ancestor)}</span>
                    {ancestor?.controllerName && (
                      <span className="font-mono text-[11px] text-theme-text-tertiary">{ancestor.controllerName}</span>
                    )}
                  </div>
                  {ancConds.length > 0 && (
                    <div className="space-y-0.5">
                      {ancConds.map((c: any, cIdx: number) => {
                        const tone = agwConditionTone(c)
                        return (
                          <div key={`${c?.type || 'cond'}-${cIdx}`} className="flex flex-wrap items-baseline gap-1.5 text-[11px]">
                            <span
                              className={clsx(
                                'font-medium',
                                tone === 'ok' && 'text-emerald-600 dark:text-emerald-400',
                                tone === 'warning' && 'text-amber-600 dark:text-amber-400',
                                tone === 'fail' && 'text-red-600 dark:text-red-400',
                                tone === 'unknown' && 'text-theme-text-secondary',
                              )}
                            >
                              {c?.type}={c?.status}
                              {c?.reason ? ` (${c.reason})` : ''}
                            </span>
                            {c?.message && <span className="text-theme-text-secondary">{c.message}</span>}
                          </div>
                        )
                      })}
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        </Section>
      )}

      {conditions.length > 0 && (
        <ConditionsSection conditions={conditions} getConditionTone={agwConditionTone} />
      )}
    </>
  )
}
