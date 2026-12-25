import type { APIResource, SelectedResource } from '../../types'
import { CORE_RESOURCES, isBuiltinCoreKind } from '../../utils/api-resources'
import { apiVersionToGroup } from '../../utils/navigation'
import { validateRFC1123Label, validateRFC1123Subdomain } from '../../utils/validators'

const REFLECTOR_REFLECTS_ANNO = 'reflector.v1.k8s.emberstack.com/reflects'
const REPLICATOR_FROM_ANNO = 'replicator.v1.mittwald.de/replicate-from'
const REPLICATOR_SOURCE_ANNO = 'replicator.v1.mittwald.de/replicated-from-source'
const CERT_MANAGER_CERT_KEY = 'cert-manager.io/certificate-name'
const COPY_ORIGIN_KEYS = [
  REFLECTOR_REFLECTS_ANNO,
  REPLICATOR_FROM_ANNO,
  REPLICATOR_SOURCE_ANNO,
  'replicator.v1.mittwald.de/replicated-from-version',
  'kubed.appscode.com/origin',
  'kubed.appscode.com/origin.namespace',
]

export interface SecretSource {
  kind: string
  name: string
  group?: string
  /** Explicit target namespace when different from the Secret's own (Reflector mirrors). */
  namespace?: string
  label: string
  displayText: string
  navigable: boolean
}

function parseOwnerApiVersionGroup(apiVersion: unknown): string | null | undefined {
  if (apiVersion === undefined || apiVersion === null || apiVersion === '') return undefined
  if (typeof apiVersion !== 'string') return null
  if (/\s/.test(apiVersion)) return null
  const slash = apiVersion.indexOf('/')
  if (slash === -1) return ''
  if (slash === 0 || slash === apiVersion.length - 1 || apiVersion.indexOf('/', slash + 1) !== -1) return null
  return apiVersionToGroup(apiVersion)
}

function parseReflectorMirror(raw: unknown, secretNamespace: string, secretName: string) {
  if (typeof raw !== 'string') return null
  const slash = raw.indexOf('/')
  if (slash <= 0 || raw.indexOf('/', slash + 1) !== -1) return null
  const ns = raw.slice(0, slash)
  const name = raw.slice(slash + 1)
  if (!validateRFC1123Label(ns).valid || !validateRFC1123Subdomain(name).valid) return null
  if (ns === secretNamespace && name === secretName) return null
  return { namespace: ns, name }
}

/**
 * Derive a Secret's producing source from its own metadata only.
 * Precedence: unique controller ownerReference → Reflector mirror → cert-manager Certificate.
 * Non-controller ownerReferences (e.g. Secrets Store CSI driver GC links to workloads) are excluded.
 */
export function getSecretSource(secret: any): SecretSource | null {
  const meta = secret?.metadata
  if (!meta || typeof meta !== 'object') return null

  const secretNamespace = typeof meta.namespace === 'string' ? meta.namespace : ''
  const secretName = typeof meta.name === 'string' ? meta.name : ''
  const rawOwners: any[] = Array.isArray(meta.ownerReferences) ? meta.ownerReferences : []
  const controllers = rawOwners.filter(
    (ref: any) => ref?.controller === true && typeof ref.kind === 'string' && ref.kind.trim() && typeof ref.name === 'string' && ref.name.trim(),
  )

  if (controllers.length > 1) return null
  if (controllers.length === 1) {
    const ref = controllers[0]
    const kind = ref.kind.trim()
    const name = ref.name.trim()
    const parsedGroup = parseOwnerApiVersionGroup(ref.apiVersion)
    const group = parsedGroup === undefined
      ? (isBuiltinCoreKind(kind) ? '' : undefined)
      : (parsedGroup === null ? undefined : parsedGroup)
    const isEvent = kind === 'Event' && (group === '' || group === 'events.k8s.io')
    return { kind, name, group, label: name, displayText: `${kind}/${name}`, navigable: group !== undefined && !isEvent }
  }

  const annotations = meta.annotations && typeof meta.annotations === 'object' ? meta.annotations : {}
  const labels = meta.labels && typeof meta.labels === 'object' ? meta.labels : {}

  // Reflector and kubernetes-replicator copy source annotations (including
  // cert-manager.io/certificate-name), so an explicit mirror declaration must
  // win over inherited certificate metadata.
  const mirrored = parseReflectorMirror(annotations[REFLECTOR_REFLECTS_ANNO], secretNamespace, secretName)
    ?? parseReflectorMirror(annotations[REPLICATOR_FROM_ANNO], secretNamespace, secretName)
    ?? parseReflectorMirror(annotations[REPLICATOR_SOURCE_ANNO], secretNamespace, secretName)
  if (mirrored) {
    const label = mirrored.namespace !== secretNamespace ? `${mirrored.namespace}/${mirrored.name}` : mirrored.name
    return { kind: 'Secret', name: mirrored.name, group: '', namespace: mirrored.namespace, label, displayText: `Secret/${label}`, navigable: true }
  }

  // Suppress local Certificate fallback when copy/mirror metadata indicates this Secret
  // was synced from elsewhere and may carry an inherited cert-manager annotation.
  if (COPY_ORIGIN_KEYS.some(k => Boolean(annotations[k] || labels[k]))) return null

  const rawCert = typeof annotations[CERT_MANAGER_CERT_KEY] === 'string' ? annotations[CERT_MANAGER_CERT_KEY] : ''
  if (rawCert && validateRFC1123Subdomain(rawCert).valid) {
    return { kind: 'Certificate', name: rawCert, group: 'cert-manager.io', label: rawCert, displayText: `Certificate/${rawCert}`, navigable: true }
  }

  return null
}

export const getSecretSourceDisplayText = (secret: any): string => getSecretSource(secret)?.displayText ?? ''

export interface SecretSourceAPIResourceIndex {
  byGroupKind: ReadonlyMap<string, APIResource | null>
  collidingKinds: ReadonlySet<string>
  loaded: boolean
}

export function buildAPIResourceIndex(apiResources?: readonly APIResource[]): SecretSourceAPIResourceIndex {
  const byGroupKind = new Map<string, APIResource | null>()
  const groupsByKind = new Map<string, Set<string>>()
  if (!apiResources?.length) return { byGroupKind, collidingKinds: new Set(), loaded: false }
  for (const r of apiResources) {
    const key = `${r.group}/${r.kind}`
    const existing = byGroupKind.get(key)
    if (existing === undefined) byGroupKind.set(key, r)
    else if (existing !== null && (existing.name !== r.name || existing.namespaced !== r.namespaced)) byGroupKind.set(key, null)
    let groups = groupsByKind.get(r.kind)
    if (!groups) { groups = new Set(); groupsByKind.set(r.kind, groups) }
    groups.add(r.group)
  }
  const collidingKinds = new Set<string>()
  for (const [kind, groups] of groupsByKind) if (groups.size > 1) collidingKinds.add(kind)
  return { byGroupKind, collidingKinds, loaded: true }
}

export function resolveSecretSourceTarget(
  source: SecretSource,
  secretNamespace: string,
  index?: SecretSourceAPIResourceIndex,
): SelectedResource | null {
  if (!source.navigable || source.group === undefined || !source.kind || !source.name) return null
  const match = index?.loaded
    ? index.byGroupKind.get(`${source.group}/${source.kind}`)
    : CORE_RESOURCES.find(r => r.group === source.group && r.kind === source.kind)
  if (!match || !match.verbs?.includes('get')) return null
  const namespace = match.namespaced ? (source.namespace ?? secretNamespace) : ''
  if (match.namespaced && !namespace) return null
  return { kind: match.name, group: match.group, namespace, name: source.name }
}
