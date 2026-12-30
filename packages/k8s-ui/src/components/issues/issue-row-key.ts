import type { Issue } from './types'

/** Stable row identity: cluster_id scopes the id across a fleet. */
export function issueRowKey(issue: Issue): string {
  return `${issue.cluster_id ?? ''}:${issue.id}`
}
