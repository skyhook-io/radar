// External Secrets Operator CRD utility functions

import type { Issue } from '../issues/types'
import { isApiGroup } from './resource-primitives'
import type { StatusBadge } from './resource-utils'
import { healthColors, formatAge } from './resource-utils'

// ============================================================================
// PROVIDER DETECTION
// ============================================================================

// Keys are the SecretStore `spec.provider` field names. v1 and v1beta1 do not
// carry the same set, so entries dropped upstream (device42, alibaba) stay for
// clusters still serving v1beta1.
const PROVIDER_MAP: Record<string, string> = {
  aws: 'AWS',
  azurekv: 'Azure Key Vault',
  gcpsm: 'GCP Secret Manager',
  vault: 'HashiCorp Vault',
  openBao: 'OpenBao',
  kubernetes: 'Kubernetes',
  crd: 'Kubernetes Resource',
  oracle: 'Oracle Vault',
  ibm: 'IBM Secrets Manager',
  alibaba: 'Alibaba Cloud KMS',
  ovh: 'OVHcloud Secret Manager',
  volcengine: 'Volcengine',
  cloudrusm: 'Cloud.ru Secret Manager',
  nebiusmysterybox: 'Nebius Mysterybox',
  barbican: 'OpenStack Barbican',
  yandexlockbox: 'Yandex Lockbox',
  yandexcertificatemanager: 'Yandex Certificate Manager',
  doppler: 'Doppler',
  onepassword: '1Password',
  onepasswordSDK: '1Password',
  bitwardensecretsmanager: 'Bitwarden Secrets Manager',
  senhasegura: 'senhasegura',
  github: 'GitHub',
  gitlab: 'GitLab',
  webhook: 'Webhook',
  fake: 'Fake',
  keepersecurity: 'Keeper Security',
  scaleway: 'Scaleway',
  conjur: 'CyberArk Conjur',
  delinea: 'Delinea DevOps Secrets Vault',
  secretserver: 'Delinea Secret Server',
  beyondtrust: 'BeyondTrust',
  beyondtrustworkloadcredentials: 'BeyondTrust Workload Credentials',
  chef: 'Chef',
  pulumi: 'Pulumi ESC',
  fortanix: 'Fortanix',
  passworddepot: 'Password Depot',
  passbolt: 'Passbolt',
  previder: 'Previder',
  onboardbase: 'Onboardbase',
  dvls: 'Devolutions Server',
  device42: 'Device42',
  akeyless: 'Akeyless',
  infisical: 'Infisical',
  ngrok: 'ngrok',
}

// A single `aws` key addresses three unrelated AWS products; `service` is a
// required enum and is the only thing that says which one holds the secrets.
const AWS_SERVICE_LABELS: Record<string, string> = {
  SecretsManager: 'AWS Secrets Manager',
  ParameterStore: 'AWS Parameter Store',
  CertificateManager: 'AWS Certificate Manager',
}

/**
 * Detect the provider type from a SecretStore/ClusterSecretStore spec.
 * Checks which provider key exists in spec.provider.
 */
export function getSecretStoreProviderType(resource: any): string {
  const provider = resource.spec?.provider
  if (!provider) return 'Unknown'

  if (provider.aws) return AWS_SERVICE_LABELS[provider.aws.service] ?? 'AWS'

  for (const [key, label] of Object.entries(PROVIDER_MAP)) {
    if (provider[key]) return label
  }

  // Fallback: return the first key found in provider
  const keys = Object.keys(provider).filter(k => k !== 'retrySettings' && k !== 'controller')
  if (keys.length > 0) return keys[0]

  return 'Unknown'
}

/**
 * Get the short provider key (e.g., 'aws', 'vault') for color mapping.
 */
export function getSecretStoreProviderKey(resource: any): string {
  const provider = resource.spec?.provider
  if (!provider) return 'unknown'

  for (const key of Object.keys(PROVIDER_MAP)) {
    if (provider[key]) return key
  }

  return 'unknown'
}

/**
 * Get provider-specific details from a SecretStore/ClusterSecretStore.
 * Returns key-value pairs suitable for display, never exposing secret values.
 */
export function getSecretStoreProviderDetails(resource: any): Array<{ label: string; value: string }> {
  const provider = resource.spec?.provider
  if (!provider) return []

  const details: Array<{ label: string; value: string }> = []

  // AWS
  if (provider.aws) {
    const aws = provider.aws
    if (aws.region) details.push({ label: 'Region', value: aws.region })
    if (aws.service) details.push({ label: 'Service', value: aws.service })
    if (aws.role) details.push({ label: 'Role ARN', value: aws.role })
    if (aws.auth?.jwt?.serviceAccountRef?.name) {
      details.push({ label: 'Service Account', value: aws.auth.jwt.serviceAccountRef.name })
    }
  }

  // Azure Key Vault
  if (provider.azurekv) {
    const az = provider.azurekv
    if (az.vaultUrl) details.push({ label: 'Vault URL', value: az.vaultUrl })
    if (az.tenantId) details.push({ label: 'Tenant ID', value: az.tenantId })
    if (az.authType) details.push({ label: 'Auth Type', value: az.authType })
    if (az.environmentType) details.push({ label: 'Environment', value: az.environmentType })
  }

  // GCP Secret Manager
  if (provider.gcpsm) {
    const gcp = provider.gcpsm
    if (gcp.projectID) details.push({ label: 'Project ID', value: gcp.projectID })
    if (gcp.location) details.push({ label: 'Location', value: gcp.location })
  }

  // HashiCorp Vault
  if (provider.vault) {
    const vault = provider.vault
    if (vault.server) details.push({ label: 'Server', value: vault.server })
    if (vault.path) details.push({ label: 'Path', value: vault.path })
    if (vault.version) details.push({ label: 'Version', value: vault.version })
    if (vault.namespace) details.push({ label: 'Namespace', value: vault.namespace })
    // Auth method detection
    const auth = vault.auth
    if (auth) {
      if (auth.kubernetes) details.push({ label: 'Auth Method', value: 'Kubernetes' })
      else if (auth.appRole) details.push({ label: 'Auth Method', value: 'AppRole' })
      else if (auth.tokenSecretRef) details.push({ label: 'Auth Method', value: 'Token' })
      else if (auth.jwt) details.push({ label: 'Auth Method', value: 'JWT' })
      else if (auth.ldap) details.push({ label: 'Auth Method', value: 'LDAP' })
      else if (auth.userPass) details.push({ label: 'Auth Method', value: 'UserPass' })
      else if (auth.cert) details.push({ label: 'Auth Method', value: 'Certificate' })
      else if (auth.iam) details.push({ label: 'Auth Method', value: 'IAM' })
    }
  }

  // Kubernetes
  if (provider.kubernetes) {
    const k8s = provider.kubernetes
    if (k8s.server?.url) {
      details.push({ label: 'Server', value: k8s.server.url })
    } else {
      details.push({ label: 'Server', value: 'In-cluster' })
    }
    if (k8s.remoteNamespace) details.push({ label: 'Remote Namespace', value: k8s.remoteNamespace })
  }

  // Oracle Vault
  if (provider.oracle) {
    const oracle = provider.oracle
    if (oracle.vault) details.push({ label: 'Vault OCID', value: oracle.vault })
    if (oracle.region) details.push({ label: 'Region', value: oracle.region })
  }

  // IBM
  if (provider.ibm) {
    const ibm = provider.ibm
    if (ibm.serviceUrl) details.push({ label: 'Service URL', value: ibm.serviceUrl })
  }

  // Doppler
  if (provider.doppler) {
    const doppler = provider.doppler
    if (doppler.project) details.push({ label: 'Project', value: doppler.project })
    if (doppler.config) details.push({ label: 'Config', value: doppler.config })
  }

  // 1Password
  if (provider.onepassword) {
    const op = provider.onepassword
    if (op.connectHost) details.push({ label: 'Connect Host', value: op.connectHost })
    if (op.vaults) {
      const vaultNames = Object.keys(op.vaults)
      if (vaultNames.length > 0) details.push({ label: 'Vaults', value: vaultNames.join(', ') })
    }
  }

  // Akeyless
  if (provider.akeyless) {
    const ak = provider.akeyless
    if (ak.akeylessGWApiURL) details.push({ label: 'Gateway URL', value: ak.akeylessGWApiURL })
  }

  return details
}

// ============================================================================
// EXTERNALSECRET UTILITIES
// ============================================================================

export function getExternalSecretStatus(resource: any): StatusBadge {
  const conditions = resource.status?.conditions || []

  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  if (readyCond?.status === 'True') {
    return { text: 'Synced', color: healthColors.healthy, level: 'healthy' }
  }
  if (readyCond?.status === 'False') {
    return { text: readyCond.reason || 'Not Synced', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

// The resource watch can report failure or recovery before Issues polls again.
export function isCurrentExternalSecretRefreshIssue(resource: any, issue: Pick<Issue, 'category' | 'kind' | 'group' | 'namespace' | 'name' | 'first_seen'>): boolean {
  return issue.category === 'secret_refresh_overdue' && issue.kind === 'ExternalSecret' &&
    issue.group === 'external-secrets.io' && isApiGroup(resource?.apiVersion, issue.group) &&
    resource.kind === issue.kind && resource.metadata?.namespace === issue.namespace && resource.metadata?.name === issue.name &&
    trueReadyReason(resource) === 'SecretSynced' && Date.parse(resource.status.refreshTime) < Date.parse(issue.first_seen ?? '')
}

export function getExternalSecretStore(resource: any): { name: string; kind: string } {
  const ref = resource.spec?.secretStoreRef
  return {
    name: ref?.name || '-',
    kind: ref?.kind || 'SecretStore',
  }
}

/**
 * Key for looking this ExternalSecret's store up in a provider map.
 *
 * A ClusterSecretStore is cluster-scoped and referenceable from any namespace,
 * so it keys by name alone; a SecretStore only resolves within the
 * ExternalSecret's own namespace.
 */
export function getExternalSecretStoreKey(resource: any): string {
  const store = getExternalSecretStore(resource)
  if (store.kind === 'ClusterSecretStore') return store.name
  return `${resource?.metadata?.namespace ?? ''}/${store.name}`
}

export function getExternalSecretRefreshInterval(resource: any): string {
  return resource.spec?.refreshInterval || '-'
}

export function getExternalSecretSecretCount(resource: any): number {
  const dataCount = (resource.spec?.data || []).length
  const dataFromCount = (resource.spec?.dataFrom || []).length
  return dataCount + dataFromCount
}

export function getExternalSecretTargetName(resource: any): string {
  return resource.spec?.target?.name || resource.metadata?.name || '-'
}

export function getExternalSecretTargetCreationPolicy(resource: any): string {
  return resource.spec?.target?.creationPolicy || 'Owner'
}

export function getExternalSecretTargetDeletionPolicy(resource: any): string {
  return resource.spec?.target?.deletionPolicy || 'Retain'
}

export function getExternalSecretLastSync(resource: any): string {
  const refreshTime = resource.status?.refreshTime
  if (!refreshTime) return '-'
  return formatAge(refreshTime)
}

function mappingStore(resource: any, source: any): ReturnType<typeof getExternalSecretStore> | undefined {
  const ref = source.sourceRef?.storeRef
  if (!ref?.name) return
  const store = getExternalSecretStore(resource)
  const kind = ref.kind || 'SecretStore'
  if (store.name !== ref.name || store.kind !== kind) return { kind, name: ref.name }
}

export function getExternalSecretDataMappings(resource: any): Array<{
  secretKey: string
  remoteKey: string
  remoteProperty?: string
  remoteVersion?: string
  store?: ReturnType<typeof getExternalSecretStore>
}> {
  const data = resource.spec?.data || []
  return data.map((d: any) => ({
    secretKey: d.secretKey || '',
    remoteKey: d.remoteRef?.key || '',
    remoteProperty: d.remoteRef?.property,
    remoteVersion: d.remoteRef?.version,
    store: mappingStore(resource, d),
  }))
}

export function getExternalSecretDataFromSources(resource: any): Array<{
  type: string
  details: string
  store?: ReturnType<typeof getExternalSecretStore>
}> {
  const dataFrom = resource.spec?.dataFrom || []
  return dataFrom.map((df: any) => {
    if (df.extract) {
      return { type: 'extract', details: df.extract.key || '', store: mappingStore(resource, df) }
    }
    if (df.find) {
      const by = [df.find.name && 'name', df.find.tags && 'tags'].filter(Boolean).join(' and ')
      return { type: 'find', details: by && `by ${by}`, store: mappingStore(resource, df) }
    }
    const generator = df.sourceRef?.generatorRef
    if (generator) {
      return { type: 'generator', details: `${generator.kind || ''}/${generator.name || ''}` }
    }
    return { type: 'unknown', details: '' }
  })
}

/**
 * Get the provider type from an ExternalSecret by reading the secretStoreRef
 * and resolving via the store's spec. Since we don't have the store data here,
 * this is a best-effort based on available info.
 */
export function getExternalSecretProvider(resource: any): string {
  // ExternalSecrets don't directly contain provider info.
  // The provider is on the SecretStore. Return the store name as a hint.
  const store = getExternalSecretStore(resource)
  return store.name !== '-' ? store.name : '-'
}

// ============================================================================
// SYNC REQUESTS
// ============================================================================

// Any annotation change asks the operator for a sync. Radar writes the first
// key; the operator's own docs show the second.
const FORCE_SYNC_ANNOTATIONS = ['external-secrets.io/force-sync', 'force-sync']
const MAX_REQUEST_AHEAD_MS = 5 * 60_000
const SYNC_CLOCK_TOLERANCE_MS = 10_000

function parseRequestTime(value: unknown): number | null {
  if (typeof value !== 'string') return null
  const time = /^\d{9,10}$/.test(value)
    ? Number(value) * 1000
    : /^\d{4}-\d{2}-\d{2}T/.test(value) ? Date.parse(value) : NaN
  return Number.isFinite(time) && time <= Date.now() + MAX_REQUEST_AHEAD_MS ? time : null
}

/** When a sync of an ExternalSecret or PushSecret was last requested, by Radar
 *  or with kubectl, in epoch milliseconds. Null when neither annotation holds a
 *  time, or it is more than five minutes in the future. */
export function getSyncRequestedAt(resource: any): number | null {
  const annotations = resource?.metadata?.annotations ?? {}
  const times = FORCE_SYNC_ANNOTATIONS
    .map(key => parseRequestTime(annotations[key]))
    .filter(time => time !== null)
  return times.length > 0 ? Math.max(...times) : null
}

/** The latest sync request, when no sync has completed since. A sync up to ten
 *  seconds older than the request counts as its answer, because the two times
 *  come from different clocks. Null too when the operator reports success
 *  without a sync time, because nothing can be compared. */
export function getPendingSyncRequest(resource: any): { requestedAt: number } | null {
  const requestedAt = getSyncRequestedAt(resource)
  if (requestedAt === null) return null
  const syncedAt = Date.parse(resource.status?.refreshTime ?? '')
  if (Number.isFinite(syncedAt)) return syncedAt >= requestedAt - SYNC_CLOCK_TOLERANCE_MS ? null : { requestedAt }
  return trueReadyReason(resource) === undefined ? { requestedAt } : null
}

function trueReadyReason(resource: any): string | undefined {
  const ready = (resource?.status?.conditions ?? []).find((c: any) => c.type === 'Ready' && c.status === 'True')
  return ready && (ready.reason ?? '')
}

// Go's duration syntax, which is what the server and the operator parse.
const GO_DURATION = /^[+-]?(?:0|(?:(?:\d+(?:\.\d*)?|\.\d+)(?:ns|us|µs|μs|ms|s|m|h))+)$/

function isZeroDuration(value: unknown): boolean {
  return typeof value === 'string' && GO_DURATION.test(value) && !/[1-9]/.test(value)
}

function isZeroOrNegativeDuration(value: unknown): boolean {
  return isZeroDuration(value) || (typeof value === 'string' && value.startsWith('-') && GO_DURATION.test(value))
}

/** Why a sync request would change nothing on this ExternalSecret, or null when
 *  it could. The server refuses by the same rule and with the same sentences
 *  (external_secrets_sync.go), and both are tested on the same examples. */
export function getExternalSecretSyncNoEffectReason(resource: any): string | null {
  const reason = trueReadyReason(resource)
  if (reason !== 'SecretSynced' && reason !== 'ResourceSynced') return null
  const spec = resource.spec ?? {}
  if (spec.target?.immutable === true && reason === 'SecretSynced') {
    return 'spec.target.immutable is on, so the operator never changes this Secret after creating it.'
  }
  if (spec.refreshPolicy === 'CreatedOnce') {
    return 'refreshPolicy is CreatedOnce, so the operator syncs once and ignores sync requests. Change refreshPolicy to sync again.'
  }
  if ((!spec.refreshPolicy || spec.refreshPolicy === 'Periodic') && isZeroOrNegativeDuration(spec.refreshInterval)) {
    return 'refreshInterval is 0, so the operator syncs once and ignores sync requests. Set an interval, or refreshPolicy OnChange, to sync again.'
  }
  return null
}

// ============================================================================
// PUSHSECRET UTILITIES
// `metadata` and template text are free-form and can hold values, so none of
// these return them.
// ============================================================================

export interface PushSecretStoreRef {
  kind: string
  /** Unset when the stores are chosen by label. */
  name?: string
  selector?: any
}

export type PushSecretSource =
  | { type: 'secret'; name: string }
  | { type: 'selector'; selector: any }
  | { type: 'generator'; kind: string; name: string }

export function getPushSecretStatus(resource: any): StatusBadge {
  const ready = (resource.status?.conditions ?? []).find((c: any) => c.type === 'Ready')
  if (ready?.status === 'False' && ready.reason === 'SourceDeleted') {
    return { text: 'Source deleted', color: healthColors.degraded, level: 'degraded' }
  }
  return getExternalSecretStatus(resource)
}

export function getPushSecretSource(resource: any): PushSecretSource | null {
  const { secret, generatorRef } = resource.spec?.selector ?? {}
  if (generatorRef) return { type: 'generator', kind: generatorRef.kind || '', name: generatorRef.name || '' }
  if (secret?.name) return { type: 'secret', name: secret.name }
  if (secret?.selector) return { type: 'selector', selector: secret.selector }
  return null
}

/** With both a selector and a name set, the operator uses the selector here and
 *  the name in `dataTo`. */
export function getPushSecretStores(resource: any): PushSecretStoreRef[] {
  return (resource.spec?.secretStoreRefs ?? []).map((ref: any) => {
    const kind = ref.kind || 'SecretStore'
    return ref.labelSelector ? { kind, selector: ref.labelSelector } : { kind, name: ref.name }
  })
}

function bulkRuleStore(ref: any): PushSecretStoreRef {
  const kind = ref.kind || 'SecretStore'
  return ref.name ? { kind, name: ref.name } : { kind, selector: ref.labelSelector }
}

export function getPushSecretStoreSummary(resource: any): string {
  const [first, ...rest] = getPushSecretStores(resource)
  if (!first) return '-'
  return `${first.name ?? 'By labels'}${rest.length > 0 ? ` +${rest.length}` : ''}`
}

/** An empty `secretKey` means the whole Secret is pushed as one entry. */
export function getPushSecretMappings(resource: any): Array<{ secretKey: string; remoteKey: string; property: string }> {
  return (resource.spec?.data ?? []).map((d: any) => ({
    secretKey: d.match?.secretKey || '',
    remoteKey: d.match?.remoteRef?.remoteKey || '',
    property: d.match?.remoteRef?.property || '',
  }))
}

/** `spec.dataTo`: rules that push many keys at once. With a `remoteKey` the
 *  keys go into one JSON value; without it each becomes its own entry. */
export function getPushSecretBulkRules(resource: any): Array<{ store: PushSecretStoreRef | null; keyPattern: string; remoteKey: string; rewrites: number }> {
  return (resource.spec?.dataTo ?? []).map((rule: any) => ({
    store: rule.storeRef ? bulkRuleStore(rule.storeRef) : null,
    keyPattern: rule.match?.regexp || '',
    remoteKey: rule.remoteKey || '',
    rewrites: (rule.rewrite ?? []).length,
  }))
}

/** What the operator recorded per store ("SecretStore/aws"), as "remoteKey" or
 *  "remoteKey/property". */
export function getPushSecretRecordedKeys(resource: any): Array<{ store: string; keys: string[] }> {
  return Object.entries<any>(resource.status?.syncedPushSecrets ?? {})
    .map(([store, entries]) => ({ store, keys: Object.keys(entries ?? {}).sort() }))
    .filter(({ keys }) => keys.length > 0)
    .sort((a, b) => a.store.localeCompare(b.store))
}

export function getPushSecretTemplate(resource: any): { keys: string[]; from: string[] } | null {
  const template = resource.spec?.template
  const keys = Object.keys(template?.data ?? {}).sort()
  const from = (template?.templateFrom ?? []).map((source: any) =>
    source.configMap ? `ConfigMap ${source.configMap.name}` : source.secret ? `Secret ${source.secret.name}` : 'inline text')
  return keys.length || from.length ? { keys, from } : null
}

/** Interval 0. The operator doesn't watch the source, so later changes to it
 *  aren't pushed on their own. */
export function isPushedOnce(resource: any): boolean {
  return isZeroDuration(resource.spec?.refreshInterval)
}

// ============================================================================
// CLUSTEREXTERNALSECRET UTILITIES
// ============================================================================

export function getClusterExternalSecretStatus(resource: any): StatusBadge {
  const conditions = resource.status?.conditions || []
  const failedNamespaces = resource.status?.failedNamespaces || []

  if (failedNamespaces.length > 0) {
    return { text: 'Partial Failure', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  if (readyCond?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (readyCond?.status === 'False') {
    return { text: readyCond.reason || 'Not Ready', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  // Check for PartiallyReady or similar
  const partialCond = conditions.find((c: any) => c.type === 'PartiallyReady')
  if (partialCond?.status === 'True') {
    return { text: 'Partial', color: healthColors.degraded, level: 'degraded' }
  }

  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getClusterExternalSecretNamespaceCount(resource: any): number {
  const provisioned = resource.status?.provisionedNamespaces || []
  return provisioned.length
}

export function getClusterExternalSecretFailedCount(resource: any): number {
  const failed = resource.status?.failedNamespaces || []
  // failedNamespaces can be an array of strings or objects with namespace+reason
  return failed.length
}

export function getClusterExternalSecretNamespaces(resource: any): string[] {
  // From spec: either namespaceSelector or explicit namespaces
  return resource.spec?.namespaces || []
}

/** Every namespace label selector, the deprecated single one included. The
 *  operator selects the union of these and the listed names: an empty selector
 *  matches every namespace, and no selector matches none. */
export function getClusterExternalSecretNamespaceSelectors(resource: any): any[] {
  const spec = resource.spec
  return [spec?.namespaceSelector, ...(spec?.namespaceSelectors ?? [])].filter(Boolean)
}

export function getClusterExternalSecretProvisionedNamespaces(resource: any): string[] {
  return resource.status?.provisionedNamespaces || []
}

export function getClusterExternalSecretFailedNamespaces(resource: any): Array<{
  namespace: string
  reason?: string
}> {
  const failed = resource.status?.failedNamespaces || []
  return failed.map((f: any) => {
    if (typeof f === 'string') return { namespace: f }
    return { namespace: f.namespace || f.name || '', reason: f.reason || f.message }
  })
}

// ============================================================================
// SECRETSTORE UTILITIES
// ============================================================================

export function getSecretStoreStatus(resource: any): StatusBadge {
  const conditions = resource.status?.conditions || []

  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  if (readyCond?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (readyCond?.status === 'False') {
    return { text: readyCond.reason || 'Not Ready', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getSecretStoreRetrySettings(resource: any): {
  maxRetries?: number
  retryInterval?: string
} | null {
  const retry = resource.spec?.retrySettings
  if (!retry) return null
  return {
    maxRetries: retry.maxRetries,
    retryInterval: retry.retryInterval,
  }
}

export function getSecretStoreController(resource: any): string | null {
  return resource.spec?.controller || null
}

// ============================================================================
// CLUSTERSECRETSTORE UTILITIES
// ============================================================================

// ClusterSecretStore uses the same structure as SecretStore
export function getClusterSecretStoreStatus(resource: any): StatusBadge {
  return getSecretStoreStatus(resource)
}
