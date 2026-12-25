import type { SelectedResource } from '../../types'
import { objectReferenceToResourceRef, refToSelectedResource } from '../../utils/navigation'
import { validateRFC1123Label, validateRFC1123Subdomain } from '../../utils/validators'

const REFLECTOR_ANNO = 'reflector.v1.k8s.emberstack.com/reflects'
const REPLICATOR_FROM_ANNO = 'replicator.v1.mittwald.de/replicate-from'
const REPLICATOR_SOURCE_ANNO = 'replicator.v1.mittwald.de/replicated-from-source'
const CERT_MANAGER_CERT_KEY = 'cert-manager.io/certificate-name'
const COPY_ORIGIN_KEYS = [
  REFLECTOR_ANNO,
  REPLICATOR_FROM_ANNO,
  REPLICATOR_SOURCE_ANNO,
  'replicator.v1.mittwald.de/replicated-from-version',
  'kubed.appscode.com/origin',
  'kubed.appscode.com/origin.namespace',
  'generate.kyverno.io/policy-name',
  'secretsync.cilium.io/owning-secret-name',
]

export interface SecretSource {
  kind: string
  label: string
  displayText: string
  target: SelectedResource | null
}

function parseMirrorSecretRef(raw: unknown, secretNamespace: string, secretName: string) {
  if (typeof raw !== 'string') return null
  const slash = raw.indexOf('/')
  if (slash <= 0 || raw.indexOf('/', slash + 1) !== -1) return null
  const namespace = raw.slice(0, slash)
  const name = raw.slice(slash + 1)
  if (!validateRFC1123Label(namespace).valid || !validateRFC1123Subdomain(name).valid) return null
  return namespace === secretNamespace && name === secretName ? null : { namespace, name }
}

/**
 * Derive a Secret's producing source from its own metadata only.
 * Precedence: unique controller ownerReference → Reflector/Replicator mirror → cert-manager Certificate.
 */
export function getSecretSource(secret: any): SecretSource | null {
  const meta = secret?.metadata
  if (!meta || typeof meta !== 'object') return null

  const secretNamespace = typeof meta.namespace === 'string' ? meta.namespace : ''
  const secretName = typeof meta.name === 'string' ? meta.name : ''
  const controllers = (Array.isArray(meta.ownerReferences) ? meta.ownerReferences : []).filter(
    (ref: any) => ref?.controller === true && typeof ref.kind === 'string' && ref.kind.trim() && typeof ref.name === 'string' && ref.name.trim(),
  )
  if (controllers.length > 1) return null
  if (controllers.length === 1) {
    const owner = controllers[0]
    const kind = owner.kind.trim()
    const name = owner.name.trim()
    const ref = objectReferenceToResourceRef({
      apiVersion: typeof owner.apiVersion === 'string' ? owner.apiVersion : undefined,
      kind,
      namespace: secretNamespace || undefined,
      name,
    })
    const isEvent = ref && ref.kind === 'Event' && (ref.group === '' || ref.group === 'events.k8s.io')
    return { kind, label: name, displayText: `${kind}/${name}`, target: ref && !isEvent ? refToSelectedResource(ref) : null }
  }

  const annotations = meta.annotations && typeof meta.annotations === 'object' ? meta.annotations : {}
  const labels = meta.labels && typeof meta.labels === 'object' ? meta.labels : {}

  const mirrored = parseMirrorSecretRef(annotations[REFLECTOR_ANNO], secretNamespace, secretName)
    ?? parseMirrorSecretRef(annotations[REPLICATOR_FROM_ANNO], secretNamespace, secretName)
    ?? parseMirrorSecretRef(annotations[REPLICATOR_SOURCE_ANNO], secretNamespace, secretName)
  if (mirrored) {
    const label = mirrored.namespace !== secretNamespace ? `${mirrored.namespace}/${mirrored.name}` : mirrored.name
    const target = refToSelectedResource({ kind: 'Secret', group: '', namespace: mirrored.namespace, name: mirrored.name })
    return { kind: 'Secret', label, displayText: `Secret/${label}`, target }
  }

  if (COPY_ORIGIN_KEYS.some(k => Boolean(annotations[k] || labels[k]))) return null

  const rawCert = typeof annotations[CERT_MANAGER_CERT_KEY] === 'string' ? annotations[CERT_MANAGER_CERT_KEY] : ''
  if (rawCert && validateRFC1123Subdomain(rawCert).valid) {
    const ref = objectReferenceToResourceRef({ apiVersion: 'cert-manager.io/v1', kind: 'Certificate', namespace: secretNamespace || undefined, name: rawCert })
    return { kind: 'Certificate', label: rawCert, displayText: `Certificate/${rawCert}`, target: ref ? refToSelectedResource(ref) : null }
  }

  return null
}

export const getSecretSourceDisplayText = (secret: any): string => getSecretSource(secret)?.displayText ?? ''
