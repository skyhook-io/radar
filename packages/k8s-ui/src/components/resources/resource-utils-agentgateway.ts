// Agentgateway (agentgateway.dev/v1alpha1) utility functions.
// Never surfaces literal auth keys, tokens, or inline header values.

import type { StatusBadge } from './resource-utils'
import { healthColors } from './resource-utils'

export const AGENTGATEWAY_GROUP = 'agentgateway.dev'

export function isAgentgatewayResource(data: any): boolean {
  return data?.apiVersion === 'agentgateway.dev/v1alpha1'
}

export function getAgentgatewayStatus(resource: any): StatusBadge {
  const conditions = Array.isArray(resource?.status?.conditions) ? resource.status.conditions : []
  const accepted = conditions.find((c: any) => c?.type === 'Accepted')
    || conditions.find((c: any) => c?.type === 'Ready')
  if (accepted?.status === 'True') {
    return { text: accepted.type || 'Accepted', color: healthColors.healthy, level: 'healthy' }
  }
  if (accepted?.status === 'False') {
    return { text: accepted.reason || `Not${accepted.type || 'Accepted'}`, color: healthColors.unhealthy, level: 'unhealthy' }
  }
  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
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
