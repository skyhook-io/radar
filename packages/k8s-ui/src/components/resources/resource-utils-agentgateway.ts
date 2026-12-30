// Agentgateway (agentgateway.dev/v1alpha1) utility functions.
// Never surfaces literal auth keys, tokens, or inline header values.

import type { StatusBadge } from './resource-utils'
import { healthColors } from './resource-utils'
import { getGatewayPolicyStatus } from './gateway-policy-status'

export const AGENTGATEWAY_GROUP = 'agentgateway.dev'

const QUALIFIED_SUCCESS_REASONS = new Set(['PartiallyValid', 'PartiallyProgrammed'])

export function isAgentgatewayResource(data: any): boolean {
  return data?.apiVersion === 'agentgateway.dev/v1alpha1'
}

export function getAgentgatewayBackendStatus(resource: any): StatusBadge {
  const conditions = Array.isArray(resource?.status?.conditions) ? resource.status.conditions : []
  const accepted = conditions.find((c: any) => c?.type === 'Accepted')
    || conditions.find((c: any) => c?.type === 'Ready')
  if (accepted?.status === 'True') {
    const reason = typeof accepted.reason === 'string' ? accepted.reason.trim() : ''
    if (QUALIFIED_SUCCESS_REASONS.has(reason)) {
      return { text: reason, color: healthColors.degraded, level: 'degraded' }
    }
    return { text: accepted.type || 'Accepted', color: healthColors.healthy, level: 'healthy' }
  }
  if (accepted?.status === 'False') {
    return { text: accepted.reason || `Not${accepted.type || 'Accepted'}`, color: healthColors.unhealthy, level: 'unhealthy' }
  }
  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

// AgentgatewayPolicy follows Gateway API PolicyStatus (status.ancestors[].conditions).
// Reuse the shared GEP-713 reader first, falling back to top-level status.conditions
// only when ancestors are absent.
export function getAgentgatewayPolicyStatus(resource: any): StatusBadge {
  const ancestorStatus = getGatewayPolicyStatus(resource)
  if (ancestorStatus) {
    const level = ancestorStatus.tone
    return {
      text: ancestorStatus.text,
      color: healthColors[level] ?? healthColors.unknown,
      level,
    }
  }
  return getAgentgatewayBackendStatus(resource)
}

export function getAgentgatewayStatus(resource: any): StatusBadge {
  if (resource?.kind === 'AgentgatewayPolicy' || Array.isArray(resource?.status?.ancestors)) {
    return getAgentgatewayPolicyStatus(resource)
  }
  return getAgentgatewayBackendStatus(resource)
}

export function getAgentgatewayBackendType(resource: any): string {
  const spec = resource?.spec
  if (!spec || typeof spec !== 'object') return 'Unknown'
  if (spec.ai) return 'AI'
  if (spec.mcp) return 'MCP'
  if (spec.static) return 'Static'
  if (spec.dynamicForwardProxy) return 'DynamicForwardProxy'
  return 'Custom'
}
