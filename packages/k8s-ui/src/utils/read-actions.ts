// What resolves each read code, mirroring Radar's pkg/readreason. A test
// checks this table against pkg/readreason/testdata/actions.json.
export type ReadAction =
  | 'retry'
  | 'wait'
  | 'check_target'
  | 'change_request'
  | 'user_access'
  | 'radar_config'
  | 'none'

export const READ_ACTIONS: Record<string, ReadAction> = {
  cluster_connecting: 'retry',
  cluster_disconnected: 'radar_config',
  connection_changed: 'check_target',
  filter_eval_failed: 'change_request',
  findings_scan_incomplete: 'change_request',
  kind_not_watchable: 'change_request',
  kind_not_searchable: 'change_request',
  kind_sync_pending: 'retry',
  kind_sync_timed_out: 'wait',
  kind_unknown: 'change_request',
  legacy_group_only: 'none',
  list_too_large: 'change_request',
  namespace_not_found: 'change_request',
  namespace_required: 'change_request',
  object_not_found: 'none',
  outside_namespace_pin: 'radar_config',
  radar_ceiling: 'radar_config',
  radar_namespace_protected: 'radar_config',
  radar_credentials_rejected: 'radar_config',
  radar_forbidden: 'radar_config',
  radar_kind_not_collected: 'radar_config',
  radar_namespace_not_collected: 'radar_config',
  read_error: 'retry',
  response_truncated: 'none',
  user_forbidden: 'user_access',
  user_namespace_not_visible: 'change_request',
  user_no_namespace_access: 'user_access',
  user_permission_check_failed: 'retry',
}

// Spellings Radar releases sent before the shared vocabulary, for codes that
// kept their meaning: a newer UI reading an older Radar reads them as the code
// they became.
const LEGACY_READ_CODES: Record<string, string> = {
  kind_sync_failed: 'kind_sync_timed_out',
  rbac_denied: 'user_forbidden',
}

/** The current spelling of a read code, translating one an older Radar sent. */
export function canonicalReadCode(code: unknown): unknown {
  return typeof code === 'string' ? (LEGACY_READ_CODES[code] ?? code) : code
}

/** The action for a code; an unknown code (from a newer Radar) is treated as needing a change. */
export function readActionFor(code: unknown): ReadAction | undefined {
  const current = canonicalReadCode(code)
  return typeof current === 'string' ? (READ_ACTIONS[current] ?? 'change_request') : undefined
}

/** Why a read failed, in a few plain words; an unknown code reads as a failed read. */
export function gapReasonText(reason: string): string {
  switch (canonicalReadCode(reason)) {
    case 'radar_kind_not_collected':
    case 'radar_namespace_not_collected':
      return "Radar doesn't collect it"
    case 'kind_sync_pending':
      return 'still loading'
    case 'kind_sync_timed_out':
      return 'loading is overdue'
    case 'radar_forbidden':
    case 'radar_credentials_rejected':
      return 'Radar may not list it'
    case 'radar_namespace_protected':
      return 'Radar protects its own namespace'
    case 'radar_ceiling':
      return "it isn't enabled for Radar on this cluster"
    case 'kind_not_watchable':
      return "its API can't be watched"
    case 'user_permission_check_failed':
      return "your access couldn't be checked"
    case 'user_forbidden':
      return 'you may not list it'
    case 'kind_unknown':
      return "Radar's API discovery doesn't list its kind or version"
    case 'object_not_found':
      return "Radar doesn't have it yet"
    case 'legacy_group_only':
      return 'it exists only in an older API group, which newer versions of its controller may not read'
    case 'cluster_connecting':
      return 'Radar is still connecting'
    case 'cluster_disconnected':
      return 'Radar lost its connection'
    case 'connection_changed':
      return "Radar's connection changed meanwhile"
    case 'response_truncated':
      return 'the response size limit omitted results'
    default:
      return 'the read failed'
  }
}
