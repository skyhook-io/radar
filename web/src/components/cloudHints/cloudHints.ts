import { useCapabilities } from '../../api/client'
import { useNavCustomization } from '../../context/NavCustomization'
import { local, safeGet, safeSet } from './hintStorage'

// In-context pointers to Radar Cloud. Each names the surface it came from,
// one of the fixed names below, and nothing about the cluster or the person.
// The name goes out twice: on the dialog's copy fetch to Radar Cloud when the
// dialog opens, and as utm_term on the Radar Cloud links the person clicks. A
// share also puts the resource's kind, namespace and name in the one link that
// opens it in Radar Cloud.
export const CLOUD_HINT_ENTRIES = [
  'ai-setup',
  'ai-shared',
  'settings-ai',
  'gitops-remote',
  'oss-poll',
  'since-last-visit',
  'share',
  'mcp',
] as const
export type CloudHintEntry = (typeof CLOUD_HINT_ENTRIES)[number]

const ENTRY_SET: ReadonlySet<string> = new Set(CLOUD_HINT_ENTRIES)

// The open event is a window event any script can dispatch, so its payload is
// validated before it reaches a URL.
export function isCloudHintEntry(value: unknown): value is CloudHintEntry {
  return typeof value === 'string' && ENTRY_SET.has(value)
}

// What a hint was looking at, shown back in the Cloud dialog and used to build
// the Radar Cloud link that picks up where the person left off: this resource,
// for the team to open ("share"). The kubeconfig context names the cluster the
// resource lives in; a link is built only from that cluster's Radar Cloud URL.
export interface CloudHintSubject {
  intent?: 'share'
  kind: string
  group?: string
  name: string
  namespace?: string
  context: string
}

function isHintSubject(value: unknown): value is CloudHintSubject {
  if (!value || typeof value !== 'object') return false
  const v = value as Record<string, unknown>
  const optionalString = (x: unknown) => x === undefined || typeof x === 'string'
  return (
    (v.intent === undefined || v.intent === 'share') &&
    optionalString(v.group) &&
    typeof v.kind === 'string' &&
    typeof v.name === 'string' &&
    optionalString(v.namespace) &&
    typeof v.context === 'string' &&
    v.context !== ''
  )
}

// Where the dialog opens: the Radar Cloud pitch, or the Self-Managed view a
// person reaches from it with "Self-host Radar Cloud in your network".
export type CloudFunnelView = 'pitch' | 'self-managed'

export interface CloudFunnelOpenRequest {
  entry: CloudHintEntry | null
  subject: CloudHintSubject | null
  view: CloudFunnelView
}

export const OPEN_CLOUD_FUNNEL_EVENT = 'radar:open-cloud-funnel'

// Other OSS surfaces point at Radar Cloud by asking the top-bar button to open
// its dialog, so there is one dialog and one connect flow. The button is
// mounted whenever Radar runs standalone; embedded hosts never mount it, and
// every hint checks useCloudHintsEnabled before rendering.
export function openCloudFunnel(entry?: CloudHintEntry, subject?: CloudHintSubject, view?: CloudFunnelView) {
  window.dispatchEvent(new CustomEvent(OPEN_CLOUD_FUNNEL_EVENT, { detail: { entry, subject, view } }))
}

export function readOpenRequest(event: Event): CloudFunnelOpenRequest {
  const detail = event instanceof CustomEvent ? (event.detail as Record<string, unknown> | null) : null
  const entry = isCloudHintEntry(detail?.entry) ? detail.entry : null
  const subject = entry === 'share' && isHintSubject(detail?.subject) ? detail.subject : null
  const view = detail?.view === 'self-managed' ? 'self-managed' : 'pitch'
  return { entry, subject, view }
}

// Entries that are their own campaign rather than one more way into the
// dialog: their links carry this utm_campaign in place of cloud-modal.
const ENTRY_CAMPAIGN: Partial<Record<CloudHintEntry, string>> = {
  'oss-poll': 'oss-poll',
}

// Adds the entry as utm_term to a link into the Hub. utm_content keeps naming
// the link that was clicked; utm_term says which hint opened the dialog. An
// entry with a campaign of its own also replaces utm_campaign.
export function withCloudHintEntry(url: string, entry: CloudHintEntry | null | undefined): string {
  if (!entry || !isCloudHintEntry(entry)) return url
  try {
    const u = new URL(url)
    u.searchParams.set('utm_term', entry)
    const campaign = ENTRY_CAMPAIGN[entry]
    if (campaign) u.searchParams.set('utm_campaign', campaign)
    return u.toString()
  } catch {
    return url
  }
}

// The same rule the top-bar button follows: the server decides whether there
// is anything to point at (cloudConnect is absent in cloud mode, on a
// tunneled install, out of the rollout cohort, or with RADAR_CLOUD_FUNNEL=off),
// and embedded hosts never show Radar Cloud hints. An operator can hide the
// hints alone (hintsOff) and keep the button.
export function useCloudHintsEnabled(): boolean {
  const { embedded } = useNavCustomization()
  const capabilities = useCapabilities()
  const cloudConnect = capabilities.data?.cloudConnect
  return !embedded && !!cloudConnect && !cloudConnect.hintsOff
}

export type CloudHintSurface = 'ai-shared'

const dismissKey = (surface: CloudHintSurface) => `radar.cloudHint.${surface}.dismissed`

export function isCloudHintDismissed(surface: CloudHintSurface): boolean {
  return safeGet(local, dismissKey(surface)) === 'true'
}

export function dismissCloudHint(surface: CloudHintSurface) {
  safeSet(local, dismissKey(surface), 'true')
}
