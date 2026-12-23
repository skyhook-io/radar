import type { DisabledFeature } from '../context/NavCustomization'
import type { MainView } from '../types'

// Extended MainView type that includes all app-level views
export type AppMainView =
  | MainView
  | 'traffic'
  | 'cost'
  | 'capacity'
  | 'cnpg'
  | 'velero'
  | 'substrate'
  | 'agent-sandbox'
  | 'kagent'
  | 'gpus'
  | 'longhorn'
  | 'workload'
  | 'checks'
  | 'gitops'
  | 'compare'
  | 'helmCompare'
  | 'issues'
  | 'applications'
  | 'investigations'

// View switching keyboard shortcuts
// `g`+mnemonic sequences cover every view. Numeric 1–N can't: there are 12
// views and only 9 single digits, so `10`/`11` never match a keypress (a
// KeyboardEvent.key is one character). `g`-prefixed mnemonics scale, are the
// GitHub/Linear convention, and their second keys are all distinct (no clash
// with the scoped `g g` table shortcut). The letters are fixed regardless of
// position, so reordering the rail never changes a shortcut.
export const VIEW_SHORTCUT_KEYS: Record<AppMainView, string> = {
  home: 'g h', resources: 'g r', issues: 'g i', topology: 'g t',
  applications: 'g a', timeline: 'g l', traffic: 'g f', helm: 'g m',
  gitops: 'g o', checks: 'g u', cost: 'g c', capacity: 'g p',
  // Non-rail views (reachable via deep links / actions, not the rail) get no
  // dedicated mnemonic — listed for exhaustiveness so the type stays total.
  workload: '', compare: '', helmCompare: '', investigations: '', cnpg: '', velero: '', substrate: '', 'agent-sandbox': '', kagent: '', gpus: '', longhorn: '',
}

const DISABLED_FEATURE_VIEWS: Record<DisabledFeature, AppMainView> = {
  cost: 'cost',
  capacity: 'capacity',
  checks: 'checks',
  traffic: 'traffic',
  gpus: 'gpus',
}

export function viewShortcutViews<V extends string>(
  keys: Record<V, string>,
  disabledFeatures?: readonly DisabledFeature[],
): V[] {
  const disabledViews = new Set<string>(
    (disabledFeatures ?? []).map((feature) => DISABLED_FEATURE_VIEWS[feature]),
  )
  return (Object.keys(keys) as V[]).filter(
    (view) => keys[view] !== '' && !disabledViews.has(view),
  )
}
