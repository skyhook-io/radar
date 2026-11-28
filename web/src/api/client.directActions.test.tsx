// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { showApiError, showApiNotice, showApiSuccess } from '../components/ui/Toast'
import { makeDefaultQueryClient } from '../RadarApp'
import {
  externalSecretRefreshErrorMessage,
  isJobSuspendTargetGone,
  jobSuspendErrorMessage,
  useRefreshExternalSecret,
  useResumeJob,
  useSuspendJob,
} from './client'

vi.mock('../components/ui/Toast', () => ({
  ToastProvider: ({ children }: { children: React.ReactNode }) => children,
  showApiError: vi.fn(),
  showApiSuccess: vi.fn(),
  showApiNotice: vi.fn(),
}))

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

beforeEach(() => {
  vi.mocked(showApiError).mockClear()
  vi.mocked(showApiNotice).mockClear()
  vi.mocked(showApiSuccess).mockClear()
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

async function runMutation<TVariables>(
  useHook: () => { mutateAsync: (vars: TVariables) => Promise<unknown> },
  variables: TVariables,
  response: { status: number; body: unknown },
) {
  const requests: Array<{ url: string; method?: string; body: unknown; contentType: string | null }> = []
  vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
    requests.push({
      url: String(input),
      method: init?.method,
      body: init?.body,
      contentType: new Headers(init?.headers).get('Content-Type'),
    })
    return new Response(JSON.stringify(response.body), {
      status: response.status,
      headers: { 'Content-Type': 'application/json' },
    })
  }))
  const client = makeDefaultQueryClient()
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  let mutate: (() => Promise<unknown>) | undefined
  function Probe() {
    const m = useHook()
    mutate = () => m.mutateAsync(variables)
    return null
  }
  const root = createRoot(document.createElement('div'))
  await act(async () => {
    root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
  })
  let result: unknown
  let error: unknown
  await act(async () => {
    await mutate!().then(r => { result = r }, e => { error = e })
  })
  act(() => root.unmount())
  return { requests, result, error, invalidated: invalidate.mock.calls.map(c => c[0]?.queryKey) }
}

describe('Job suspend/resume hooks', () => {
  it('posts UID to /jobs/{ns}/{name}/suspend, reports active Pod termination, and invalidates Job queries', async () => {
    const { requests, invalidated } = await runMutation(
      useSuspendJob,
      { namespace: 'batch-ns', name: 'nightly-etl', uid: 'job-uid-1' },
      {
        status: 200,
        body: {
          actionId: 'batch/Job/suspend',
          message: 'Job suspend requested',
          namespace: 'batch-ns',
          name: 'nightly-etl',
          uid: 'job-uid-1',
          resourceVersion: '43',
          generation: 2,
          suspended: true,
          changed: true,
          patchAdmitted: true,
          observedStatus: { activePods: 2, succeededPods: 0, failedPods: 0 },
        },
      },
    )
    expect(requests).toHaveLength(1)
    expect(requests[0].method).toBe('POST')
    expect(requests[0].url).toMatch(/\/jobs\/batch-ns\/nightly-etl\/suspend$/)
    expect(JSON.parse(String(requests[0].body))).toEqual({ uid: 'job-uid-1' })
    expect(showApiSuccess).toHaveBeenCalledWith('Job suspend requested', expect.stringContaining('terminating 2 active Pods'))
    expect(invalidated).toContainEqual(['resource', 'jobs', 'batch-ns', 'nightly-etl'])
    expect(invalidated).toContainEqual(['resources', 'jobs'])
  })

  it('posts UID to /jobs/{ns}/{name}/resume and reports already-running cleanly', async () => {
    const { requests } = await runMutation(
      useResumeJob,
      { namespace: 'batch-ns', name: 'nightly-etl', uid: 'job-uid-1' },
      {
        status: 200,
        body: {
          actionId: 'batch/Job/resume',
          message: 'Job is already running',
          namespace: 'batch-ns',
          name: 'nightly-etl',
          uid: 'job-uid-1',
          resourceVersion: '43',
          generation: 2,
          suspended: false,
          changed: false,
          patchAdmitted: false,
          observedStatus: { activePods: 1, succeededPods: 0, failedPods: 0 },
        },
      },
    )
    expect(requests[0].url).toMatch(/\/jobs\/batch-ns\/nightly-etl\/resume$/)
    expect(showApiNotice).toHaveBeenCalledWith('Job is already running', undefined, 'info')
  })

  it('maps Kueue-managed and stale UID refusals to comprehensible errors, invalidates cache, and leaves suspend errors inline', async () => {
    const { error, invalidated } = await runMutation(
      useSuspendJob,
      { namespace: 'batch-ns', name: 'nightly-etl', uid: 'stale-uid' },
      { status: 409, body: { error: 'replaced', error_code: 'job_replaced' } },
    )
    expect(isJobSuspendTargetGone(error)).toBe(true)
    expect((error as Error).message).toContain('different Job')
    expect(showApiError).not.toHaveBeenCalled()
    expect(invalidated).toContainEqual(['resource', 'jobs', 'batch-ns', 'nightly-etl'])
    expect(jobSuspendErrorMessage({ error_code: 'job_jobset_managed' }, 409, true)).toContain('Manage the JobSet instead')
    expect(jobSuspendErrorMessage({ error_code: 'job_kueue_managed' }, 409, true)).toContain('managed by Kueue')
  })

  it('routes Job resume errors to the visible mutation error toast', async () => {
    const { error, invalidated } = await runMutation(
      useResumeJob,
      { namespace: 'batch-ns', name: 'nightly-etl', uid: 'job-uid-1' },
      { status: 409, body: { error: 'managed by kueue', error_code: 'job_kueue_managed' } },
    )
    expect((error as Error).message).toContain('managed by Kueue')
    expect(showApiError).toHaveBeenCalledWith(
      'Failed to resume Job',
      'This Job is managed by Kueue, which controls its suspension state. Manage it through Kueue instead.',
    )
    expect(invalidated).toContainEqual(['resource', 'jobs', 'batch-ns', 'nightly-etl'])
  })
})

describe('ExternalSecret refresh hook', () => {
  it('posts UID to /externalsecrets/{ns}/{name}/refresh without a redundant success toast and invalidates queries', async () => {
    const { requests, invalidated } = await runMutation(
      useRefreshExternalSecret,
      { namespace: 'payments', name: 'db-creds', uid: 'es-uid-1' },
      {
        status: 200,
        body: {
          actionId: 'external-secrets.io/ExternalSecret/refresh',
          message: 'Refresh requested',
          apiVersion: 'external-secrets.io/v1',
          namespace: 'payments',
          name: 'db-creds',
          uid: 'es-uid-1',
          resourceVersion: '18',
          patchAdmitted: true,
          observedSyncStatus: { ready: 'True', reason: 'SecretSynced' },
        },
      },
    )
    expect(requests).toHaveLength(1)
    expect(requests[0].method).toBe('POST')
    expect(requests[0].url).toMatch(/\/externalsecrets\/payments\/db-creds\/refresh$/)
    expect(JSON.parse(String(requests[0].body))).toEqual({ uid: 'es-uid-1' })
    expect(showApiSuccess).not.toHaveBeenCalled()
    expect(invalidated).toContainEqual(['resource', 'externalsecrets', 'payments', 'db-creds'])
    expect(invalidated).toContainEqual(['resources', 'externalsecrets'])
  })

  it('routes authoritative server refusals to the visible mutation error toast without exposing internal markers', async () => {
    const serverRefusal = 'This ExternalSecret has periodic refreshes disabled and does not support manual refresh.'
    const { error, invalidated } = await runMutation(
      useRefreshExternalSecret,
      { namespace: 'payments', name: 'db-creds', uid: 'es-uid-1' },
      {
        status: 409,
        body: {
          error: serverRefusal,
          error_code: 'externalsecret_refresh_unsupported',
        },
      },
    )
    expect((error as Error).message).toBe(serverRefusal)
    expect(showApiError).toHaveBeenCalledWith('Failed to request ExternalSecret refresh', serverRefusal)
    expect(invalidated).toContainEqual(['resource', 'externalsecrets', 'payments', 'db-creds'])

    const unsupported = externalSecretRefreshErrorMessage({ error_code: 'externalsecret_refresh_unsupported' }, 409)
    expect(unsupported).toContain('does not support manual refresh')
    expect(unsupported).not.toContain('force-sync')
    const replaced = externalSecretRefreshErrorMessage({ error_code: 'externalsecret_replaced' }, 409)
    expect(replaced).toContain('different ExternalSecret')
  })
})
