// Utility functions for Helm components

import { getHelmStatusColor } from '../../utils/badge-colors'
import type { HelmInventoryResponse } from '../../api/client'
import type { ObservedHelmRelease } from '../../types'
// Re-export formatAge from resource-utils to avoid duplication
export { formatAge } from '../resources/resource-utils'

/**
 * Where Helm's storage went unread, leaving out the namespace Radar protects
 * for everyone: that one is expected and nobody can act on it. Undefined when
 * nothing else is unread.
 */
export function unexpectedStorageGap(inventory: HelmInventoryResponse | undefined): HelmInventoryResponse['storageDenied'] {
  const denied = inventory?.storageDenied
  const own = inventory?.storageProtectedNamespace
  if (!own || !denied?.names?.includes(own)) return denied
  const names = denied.names.filter((ns) => ns !== own)
  return names.length > 0 ? { count: names.length, names } : undefined
}

/** Whether an observed release's records are in the namespace Radar protects. */
export function storedInProtectedNamespace(release: ObservedHelmRelease, inventory: HelmInventoryResponse | undefined): boolean {
  const own = inventory?.storageProtectedNamespace
  return Boolean(own) && (release.storageNamespace || release.namespace) === own
}

export const PROTECTED_RECORDS = 'Radar protects its own namespace, so it doesn’t read Helm’s records there for anyone. Use Helm outside Radar to see them.'

// Get status color classes for Helm release status
// Delegates to centralized badge-colors for consistency
export function getStatusColor(status: string): string {
  return getHelmStatusColor(status)
}

// Format date for display
export function formatDate(dateString: string): string {
  const date = new Date(dateString)
  return date.toLocaleString(undefined, {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })
}

// Truncate text with ellipsis
export function truncate(text: string, maxLength: number): string {
  if (text.length <= maxLength) return text
  return text.slice(0, maxLength - 3) + '...'
}

// Get chart display name (combines chart name and version)
export function getChartDisplay(chart: string, version: string): string {
  return `${chart}-${version}`
}

// Re-export kindToPlural from centralized navigation utils
export { kindToPlural } from '../../utils/navigation'

// Re-export from k8s-ui where the predicate lives next to the
// Helm status color palette and is unit-tested.
export { isHelmReleaseActionable } from '../../utils/badge-colors'
