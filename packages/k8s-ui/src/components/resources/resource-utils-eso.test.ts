import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  isCurrentExternalSecretRefreshIssue, getExternalSecretStatus,
  getExternalSecretDataFromSources, getExternalSecretStoreKey, getExternalSecretSyncNoEffectReason,
  getPendingSyncRequest, getSecretStoreProviderKey, getSecretStoreProviderType, getSyncRequestedAt,
} from './resource-utils-eso'
import { getCellFilterValue } from './resource-utils'

const syncFixture: { cases: Array<{ name: string; object: any; noEffect: string }> } = JSON.parse(readFileSync(fileURLToPath(new URL('../../../../../internal/resourceactions/testdata/external_secrets_sync.json', import.meta.url)), 'utf8'))

// The provider label answers "which backend holds these secrets?", so it has to
// track the upstream `spec.provider` field names rather than plausible ones.

describe('getSecretStoreProviderType', () => {
  it('names the AWS product rather than assuming Secrets Manager', () => {
    // One `aws` key addresses three services; `service` is required and is the
    // only thing that distinguishes them.
    const forService = (service: string) =>
      getSecretStoreProviderType({ spec: { provider: { aws: { service, region: 'us-east-1' } } } })

    expect(forService('SecretsManager')).toBe('AWS Secrets Manager')
    expect(forService('ParameterStore')).toBe('AWS Parameter Store')
    expect(forService('CertificateManager')).toBe('AWS Certificate Manager')
  })

  it('falls back to the vendor when an AWS store declares no service', () => {
    // Invalid per the CRD, but naming a product we cannot confirm is worse than
    // naming only the vendor.
    expect(getSecretStoreProviderType({ spec: { provider: { aws: {} } } })).toBe('AWS')
  })

  it('recognises Bitwarden under its real field name', () => {
    expect(getSecretStoreProviderType({ spec: { provider: { bitwardensecretsmanager: {} } } }))
      .toBe('Bitwarden Secrets Manager')
  })

  it('labels providers added after the map was first written', () => {
    expect(getSecretStoreProviderType({ spec: { provider: { openBao: {} } } })).toBe('OpenBao')
    expect(getSecretStoreProviderType({ spec: { provider: { conjur: {} } } })).toBe('CyberArk Conjur')
  })

  it('keeps v1beta1-only providers, which v1 clusters never send', () => {
    expect(getSecretStoreProviderType({ spec: { provider: { device42: {} } } })).toBe('Device42')
  })

  it('shows the raw key rather than Unknown for an unrecognised provider', () => {
    expect(getSecretStoreProviderType({ spec: { provider: { somefutureprovider: {} } } }))
      .toBe('somefutureprovider')
  })

  it('reports nothing when there is no provider at all', () => {
    expect(getSecretStoreProviderType({ spec: {} })).toBe('Unknown')
  })
})

describe('getSecretStoreProviderKey', () => {
  it('stays at the vendor level, which is what the badge colours by', () => {
    const key = (service: string) =>
      getSecretStoreProviderKey({ spec: { provider: { aws: { service } } } })
    expect(key('SecretsManager')).toBe('aws')
    expect(key('ParameterStore')).toBe('aws')
  })
})

describe('getExternalSecretStoreKey', () => {
  // A ClusterSecretStore is referenceable from any namespace, so keying it by
  // namespace would miss every ExternalSecret outside the store's own.
  it('keys a ClusterSecretStore by name alone', () => {
    expect(getExternalSecretStoreKey({
      metadata: { namespace: 'prod' },
      spec: { secretStoreRef: { name: 'vault-global', kind: 'ClusterSecretStore' } },
    })).toBe('vault-global')
  })

  it('scopes a SecretStore to the ExternalSecret namespace', () => {
    expect(getExternalSecretStoreKey({
      metadata: { namespace: 'prod' },
      spec: { secretStoreRef: { name: 'aws', kind: 'SecretStore' } },
    })).toBe('prod/aws')
  })

  it('treats an omitted kind as a SecretStore, as the CRD defaults it', () => {
    expect(getExternalSecretStoreKey({
      metadata: { namespace: 'prod' },
      spec: { secretStoreRef: { name: 'aws' } },
    })).toBe('prod/aws')
  })
})

describe('getExternalSecretDataFromSources', () => {
  const details = (source: any) => getExternalSecretDataFromSources({ spec: { dataFrom: [source] } })[0]

  it('names the generator', () => {
    expect(details({ sourceRef: { generatorRef: { apiVersion: 'generators.external-secrets.io/v1alpha1', kind: 'Password', name: 'gen' } } }))
      .toEqual({ type: 'generator', details: 'Password/gen' })
  })

  it('says how a find source searches', () => {
    expect(details({ find: { name: { regexp: '^db/' } } }).details).toBe('by name')
    expect(details({ find: { tags: { env: 'prod' } } }).details).toBe('by tags')
    expect(details({ find: { name: { regexp: '^db/' }, tags: { env: 'prod' } } }).details).toBe('by name and tags')
  })
})

it('lets a new sync or a failure supersede the overdue badge before the next Issues poll', () => {
  const issue = { category: 'secret_refresh_overdue', kind: 'ExternalSecret', group: 'external-secrets.io', namespace: 'shop', name: 'db', first_seen: '2026-12-01T10:00:00Z' }
  const ready = { type: 'Ready', status: 'True', reason: 'SecretSynced' }
  const resource = {
    apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', metadata: { namespace: 'shop', name: 'db' },
    status: { refreshTime: '2026-12-01T08:00:00Z', conditions: [ready] },
  }
  expect(isCurrentExternalSecretRefreshIssue(resource, issue)).toBe(true)
  expect(isCurrentExternalSecretRefreshIssue(resource, { ...issue, name: 'other' })).toBe(false)
  ready.status = 'False'
  ready.reason = 'SecretSyncedError'
  expect(isCurrentExternalSecretRefreshIssue(resource, issue)).toBe(false)
  expect(getExternalSecretStatus(resource).text).toBe('SecretSyncedError')
  ready.status = 'True'
  ready.reason = 'SecretSynced'
  resource.status.refreshTime = '2026-12-01T10:02:00Z'
  expect(isCurrentExternalSecretRefreshIssue(resource, issue)).toBe(false)
  expect(getExternalSecretStatus(resource).text).toBe('Synced')
})

describe('getExternalSecretSyncNoEffectReason', () => {
  // The server refuses by the same rule, so both sides read the same examples.
  it.each(syncFixture.cases)('$name', ({ object, noEffect }) => {
    expect(getExternalSecretSyncNoEffectReason(object)).toBe(noEffect || null)
  })
})

describe('sync requests', () => {
  const NOW = Date.parse('2026-12-01T10:00:00Z')
  const requested = (annotations: Record<string, string>, status?: any) => ({ metadata: { annotations }, status })
  const KEY = 'external-secrets.io/force-sync'

  beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(NOW) })
  afterEach(() => vi.useRealTimers())

  it('reads both annotations and both time formats, newest first', () => {
    const older = '2026-12-01T09:00:00Z'
    const newer = Date.parse('2026-12-01T09:30:00Z')
    expect(getSyncRequestedAt(requested({ [KEY]: older }))).toBe(Date.parse(older))
    expect(getSyncRequestedAt(requested({ 'force-sync': String(newer / 1000) }))).toBe(newer)
    expect(getSyncRequestedAt(requested({ [KEY]: older, 'force-sync': String(newer / 1000) }))).toBe(newer)
    expect(getSyncRequestedAt(requested({ [KEY]: '2026-12-01T09:30:00.123456789Z' }))).toBe(newer + 123)
  })

  it('ignores values that are not a past time', () => {
    for (const value of ['v2', '', 'true', String(NOW), '2026-12-01T10:06:00Z', '2026']) {
      expect(getSyncRequestedAt(requested({ [KEY]: value }))).toBeNull()
    }
    expect(getSyncRequestedAt({ metadata: {} })).toBeNull()
  })

  it('is pending until a sync at or after the request, with ten seconds for clock differences', () => {
    const annotations = { [KEY]: '2026-12-01T09:59:30Z' }
    const pending = (refreshTime?: string, conditions?: any[]) => getPendingSyncRequest(requested(annotations, { refreshTime, conditions })) !== null
    expect(pending('2026-12-01T09:00:00Z')).toBe(true)
    expect(pending('2026-12-01T09:59:19Z')).toBe(true)
    expect(pending('2026-12-01T09:59:20Z')).toBe(false)
    expect(pending('2026-12-01T09:59:31Z')).toBe(false)
    expect(pending(undefined)).toBe(true)
    expect(pending(undefined, [{ type: 'Ready', status: 'False', reason: 'SecretSyncedError' }])).toBe(true)
    expect(pending(undefined, [{ type: 'Ready', status: 'True', reason: 'Synced' }])).toBe(false)
  })
})

describe('PushSecret status in the table', () => {
  const status = { conditions: [{ type: 'Ready', status: 'False', reason: 'SourceDeleted' }] }

  it('uses the ESO wording only for the ESO kind', () => {
    expect(getCellFilterValue({ apiVersion: 'external-secrets.io/v1alpha1', kind: 'PushSecret', status }, 'status', 'pushsecrets')).toBe('Source deleted')
    expect(getCellFilterValue({ apiVersion: 'other.io/v1', kind: 'PushSecret', status }, 'status', 'pushsecrets')).not.toBe('Source deleted')
  })
})
