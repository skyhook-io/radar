import type { APIResource, SelectedResource } from '../../types'
import { CORE_RESOURCES, isBuiltinCoreKind } from '../../utils/api-resources'
import { apiVersionToGroup } from '../../utils/navigation'
import { validateRFC1123Label, validateRFC1123Subdomain } from '../../utils/validators'

const REFLECTOR_REFLECTS_ANNO = 'reflector.v1.k8s.emberstack.com/reflects'
const CERT_MANAGER_CERT_KEY = 'cert-manager.io/certificate-name'
const SA_NAME_ANNO = 'kubernetes.io/service-account.name'
const SA_TOKEN_TYPE = 'kubernetes.io/service-account-token'
const HELM_RELEASE_TYPE = 'helm.sh/release.v1'

export interface SecretSource {
  kind: string
  name: string
  /** API group (`''` for core); undefined when non-navigable. */
  group?: string
  /** Explicit target namespace when different from the Secret's own (Reflector mirrors). */
  explicitNamespace?: string
  prefix?: string
  label: string
  displayText: string
  extraCount?: number
  allOwners?: string[]
  navigable: boolean
}

const asString = (value: unknown): string => (typeof value === 'string' ? value.trim() : '')

function namedSource(
  kind: string,
  name: string,
  opts: { group?: string; label?: string; explicitNamespace?: string; extraCount?: number; allOwners?: string[]; navigable: boolean },
): SecretSource {
  const label = opts.label ?? name
  const prefix = `${kind}/`
  const suffix = opts.extraCount ? ` +${opts.extraCount}` : ''
  return {
    kind,
    name,
    ...(opts.group !== undefined ? { group: opts.group } : {}),
    ...(opts.explicitNamespace !== undefined ? { explicitNamespace: opts.explicitNamespace } : {}),
    prefix,
    label,
    displayText: `${prefix}${label}${suffix}`,
    ...(opts.extraCount ? { extraCount: opts.extraCount } : {}),
    ...(opts.allOwners ? { allOwners: opts.allOwners } : {}),
    navigable: opts.navigable,
  }
}

function parseOwnerApiVersionGroup(apiVersion: unknown): string | null | undefined {
  if (apiVersion === undefined || apiVersion === null || apiVersion === '') return undefined
  if (typeof apiVersion !== 'string') return null
  const trimmed = apiVersion.trim()
  if (!trimmed) return undefined
  if (/\s/.test(trimmed)) return null
  const slash = trimmed.indexOf('/')
  if (slash === -1) return ''
  if (slash === 0 || slash === trimmed.length - 1 || trimmed.indexOf('/', slash + 1) !== -1) return null
  return apiVersionToGroup(trimmed)
}

function parseReflectorSecretSource(raw: unknown, secretNamespace: string, secretName: string) {
  const value = asString(raw)
  const slash = value.indexOf('/')
  if (slash <= 0 || value.indexOf('/', slash + 1) !== -1) return null
  const ns = value.slice(0, slash)
  const name = value.slice(slash + 1)
  if (!validateRFC1123Label(ns).valid || !validateRFC1123Subdomain(name).valid) return null
  if (ns === secretNamespace && name === secretName) return null
  return { namespace: ns, name }
}

/**
 * Derive a Secret's producing source from its own metadata only.
 * Precedence: ownerReferences (controller or sole ref) → Reflector mirror →
 * cert-manager Certificate → ServiceAccount token → Helm release storage.
 */
export function getSecretSource(secret: any): SecretSource | null {
  const meta = secret?.metadata
  if (!meta || typeof meta !== 'object') return null

  const secretNamespace = asString(meta.namespace)
  const secretName = asString(meta.name)
  const rawOwners: any[] = Array.isArray(meta.ownerReferences) ? meta.ownerReferences : []
  const validOwners = rawOwners.filter((ref: any) => ref && asString(ref.kind) && asString(ref.name))

  if (validOwners.length > 0) {
    const controllers = validOwners.filter((ref: any) => ref.controller === true)
    if (controllers.length === 1 || (controllers.length === 0 && validOwners.length === 1)) {
      const primary = controllers.length === 1 ? controllers[0] : validOwners[0]
      const kind = asString(primary.kind)
      const name = asString(primary.name)
      const others = validOwners.filter((ref: any) => ref !== primary)
      const parsedGroup = parseOwnerApiVersionGroup(primary.apiVersion)
      const group = parsedGroup === undefined
        ? (isBuiltinCoreKind(kind) ? '' : undefined)
        : (parsedGroup === null ? undefined : parsedGroup)
      const isEvent = kind === 'Event' && (group === '' || group === 'events.k8s.io')
      return namedSource(kind, name, {
        group,
        extraCount: others.length || undefined,
        allOwners: others.length > 0 ? [primary, ...others].map((r: any) => `${asString(r.kind)}/${asString(r.name)}`) : undefined,
        navigable: group !== undefined && !isEvent,
      })
    }
    const label = `${validOwners.length} owners`
    return {
      kind: '',
      name: '',
      label,
      displayText: label,
      allOwners: validOwners.map((r: any) => `${asString(r.kind)}/${asString(r.name)}`),
      navigable: false,
    }
  }

  const annotations = meta.annotations && typeof meta.annotations === 'object' ? meta.annotations : {}
  const labels = meta.labels && typeof meta.labels === 'object' ? meta.labels : {}

  // Reflector mirrors copy source annotations (including cert-manager.io/certificate-name),
  // so an explicit mirror declaration must win over inherited certificate metadata.
  const reflected = parseReflectorSecretSource(annotations[REFLECTOR_REFLECTS_ANNO], secretNamespace, secretName)
  if (reflected) {
    const label = reflected.namespace !== secretNamespace ? `${reflected.namespace}/${reflected.name}` : reflected.name
    return namedSource('Secret', reflected.name, { group: '', label, explicitNamespace: reflected.namespace, navigable: true })
  }

  const certName = asString(annotations[CERT_MANAGER_CERT_KEY]) || asString(labels[CERT_MANAGER_CERT_KEY])
  if (certName && validateRFC1123Subdomain(certName).valid) {
    return namedSource('Certificate', certName, { group: 'cert-manager.io', navigable: true })
  }

  if (secret?.type === SA_TOKEN_TYPE) {
    const saName = asString(annotations[SA_NAME_ANNO])
    if (saName && validateRFC1123Subdomain(saName).valid) {
      return namedSource('ServiceAccount', saName, { group: '', navigable: true })
    }
  }

  if (secret?.type === HELM_RELEASE_TYPE && asString(labels.owner) === 'helm') {
    const releaseName = asString(labels.name)
    return releaseName
      ? namedSource('Helm', releaseName, { navigable: false })
      : { kind: 'Helm', name: '', label: 'Helm', displayText: 'Helm', navigable: false }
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
  if (!match) return null
  if (match.verbs && match.verbs.length > 0 && !match.verbs.includes('get')) return null
  const namespace = match.namespaced ? (source.explicitNamespace ?? secretNamespace) : ''
  if (match.namespaced && !namespace) return null
  return { kind: match.name, group: match.group, namespace, name: source.name }
}
