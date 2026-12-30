import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ResourceActionError,
  actionQueryKeys,
  actionSuccessCopy,
  checkResourceActionAccess,
  executeResourceAction,
  executeReviewedActionWithRecovery,
  previewResourceAction,
  resourceActionPath,
} from './resourceActions'
import { observeConnectionStatus, resetConnectionBindingForTest } from './connectionBinding'
import { getApiBase, setApiBase } from './config'
import type { ResourceActionPreviewResponse } from '@skyhook-io/k8s-ui'
import { isConnectionChangedError, isResourceActionDispatchUncertain, previewHasWarnings, readResourceActionError } from '@skyhook-io/k8s-ui'

function makePreview(overrides: Partial<ResourceActionPreviewResponse> = {}): ResourceActionPreviewResponse {
  return {
    actionId: 'apps/Deployment/scale',
    actionVersion: 1,
    target: { namespace: 'prod', name: 'web', uid: 'uid-1', apiVersion: 'apps/v1' },
    previewedAs: { user: 'alice', groups: ['devs'] },
    summary: 'Scale Deployment prod/web from 2 to 4 replicas.',
    changes: [
      {
        object: { apiVersion: 'apps/v1', kind: 'Deployment', namespace: 'prod', name: 'web', uid: 'uid-1' },
        changeType: 'update',
        deltas: [{ path: '/spec/replicas', before: 2, after: 4 }],
      },
    ],
    facts: {},
    warnings: [],
    fromPreview: {
      digest: 'v1:sha256:digest-1',
      actionVersion: 1,
      apiVersion: 'apps/v1',
      preconditions: [{ resourceVersion: '10', uid: 'uid-1' }],
    },
    ...overrides,
  }
}

describe('D4 resource actions HTTP client', () => {
  let originalApiBase: string

  beforeEach(() => {
    originalApiBase = getApiBase()
    setApiBase('/api')
    resetConnectionBindingForTest()
  })

  afterEach(() => {
    setApiBase(originalApiBase)
    resetConnectionBindingForTest()
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('builds exact D4 URLs for access, preview, and execute stages', () => {
    expect(resourceActionPath('apps/Deployment/scale', 'preview')).toBe(
      '/resource-actions/apps/Deployment/scale/preview',
    )
    expect(resourceActionPath('argoproj.io/Rollout/restart', 'execute')).toBe(
      '/resource-actions/argoproj.io/Rollout/restart/execute',
    )
    expect(resourceActionPath('core/Pod/evict', 'access')).toBe(
      '/resource-actions/core/Pod/evict/access',
    )
    expect(() => resourceActionPath('bad-id', 'preview')).toThrow()
  })

  it('sends closed request bodies, exact /access contract, verbatim fromPreview, and pins X-Radar-Connection', async () => {
    observeConnectionStatus({ connectionId: 'conn-1' })
    const calls: Array<{ url: string; body: Record<string, unknown>; conn: string | null }> = []
    const preview = makePreview()

    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async (input, init) => {
        const url = String(input)
        calls.push({
          url,
          body: JSON.parse(String(init?.body)),
          conn: new Headers(init?.headers).get('X-Radar-Connection'),
        })
        if (url.endsWith('/access')) {
          return Response.json({ access: 'allowed' })
        }
        if (url.endsWith('/preview')) return Response.json(preview)
        return Response.json({ executionId: 'exec-1', outcome: 'applied', effects: [] })
      }),
    )

    const access = await checkResourceActionAccess(
      'core/Pod/evict',
      { namespace: 'prod', name: 'web-0' },
      { connectionId: 'conn-1' },
    )
    const p = await previewResourceAction(
      'apps/Deployment/scale',
      { target: { namespace: 'prod', name: 'web' }, parameters: { replicas: 4 } },
      { connectionId: 'conn-1' },
    )
    // Simulate cluster connection switch before execute; pinned connectionId must still be sent.
    observeConnectionStatus({ connectionId: 'conn-2' })

    const exec = await executeResourceAction(
      'apps/Deployment/scale',
      {
        target: { namespace: 'prod', name: 'web' },
        parameters: { replicas: 4 },
        executionId: 'exec-1',
        fromPreview: p.fromPreview,
      },
      { connectionId: 'conn-1' },
    )

    expect(access).toEqual({ access: 'allowed' })
    expect(exec.outcome).toBe('applied')
    expect(calls[0]).toEqual({
      url: '/api/resource-actions/core/Pod/evict/access',
      body: { target: { namespace: 'prod', name: 'web-0' } },
      conn: 'conn-1',
    })
    expect(calls[1]).toEqual({
      url: '/api/resource-actions/apps/Deployment/scale/preview',
      body: { target: { namespace: 'prod', name: 'web' }, parameters: { replicas: 4 } },
      conn: 'conn-1',
    })
    expect(calls[2]).toEqual({
      url: '/api/resource-actions/apps/Deployment/scale/execute',
      body: {
        target: { namespace: 'prod', name: 'web' },
        parameters: { replicas: 4 },
        executionId: 'exec-1',
        fromPreview: preview.fromPreview,
      },
      conn: 'conn-1',
    })
  })

  it('refuses before dispatch when selected UID does not match preview target UID', async () => {
    const fetchMock = vi.fn<typeof fetch>()
    vi.stubGlobal('fetch', fetchMock)

    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'apps/Deployment/scale',
        target: { namespace: 'prod', name: 'web' },
        uid: 'uid-selected',
        parameters: { replicas: 4 },
        preview: makePreview({ target: { namespace: 'prod', name: 'web', uid: 'uid-replaced', apiVersion: 'apps/v1' } }),
      }),
    ).rejects.toSatisfy((err: unknown) => {
      return (
        err instanceof ResourceActionError &&
        err.code === 'target_replaced' &&
        err.dispatch === 'not_dispatched'
      )
    })
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('requires explicit reapproval on preview_mismatch even when the refreshed preview is unchanged', async () => {
    const firstPreview = makePreview()
    const unchangedRefreshedPreview = makePreview({
      fromPreview: {
        digest: firstPreview.fromPreview.digest,
        actionVersion: 1,
        apiVersion: 'apps/v1',
        preconditions: [{ resourceVersion: '11', uid: 'uid-1' }],
      },
    })
    const seen: Array<{ url: string; body: Record<string, unknown> }> = []

    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async (input, init) => {
        const url = String(input)
        const body = JSON.parse(String(init?.body))
        seen.push({ url, body })
        if (url.endsWith('/execute')) {
          return Response.json(
            {
              code: 'preview_mismatch',
              message: 'target state changed before execution',
              retry: 'reapprove',
              dispatch: 'not_dispatched',
            },
            { status: 409 },
          )
        }
        return Response.json(unchangedRefreshedPreview)
      }),
    )

    let idSeq = 0
    const result = await executeReviewedActionWithRecovery({
      actionId: 'apps/Deployment/scale',
      target: { namespace: 'prod', name: 'web' },
      uid: 'uid-1',
      parameters: { replicas: 4 },
      preview: firstPreview,
      createId: () => `exec-${++idSeq}`,
    })

    expect(result.status).toBe('reapprove')
    expect(result.preview).toEqual(unchangedRefreshedPreview)
    expect(result.reason).toBe('target state changed before execution')
    expect(seen.map((s) => s.url)).toEqual([
      '/api/resource-actions/apps/Deployment/scale/execute',
      '/api/resource-actions/apps/Deployment/scale/preview',
    ])
    expect(idSeq).toBe(1)
  })

  it('never auto-refreshes or retries removed preview_stale envelopes', async () => {
    const fetchMock = vi.fn<typeof fetch>(async () =>
      Response.json(
        {
          code: 'preview_stale',
          message: 'resourceVersion changed',
          retry: 'refresh_preview_if_unchanged',
          dispatch: 'not_dispatched',
        },
        { status: 409 },
      ),
    )
    vi.stubGlobal('fetch', fetchMock)

    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'apps/Deployment/scale',
        target: { namespace: 'prod', name: 'web' },
        uid: 'uid-1',
        parameters: { replicas: 4 },
        preview: makePreview(),
      }),
    ).rejects.toSatisfy((err: unknown) =>
      err instanceof ResourceActionError &&
      err.status === 409 &&
      err.retry === 'none' &&
      err.dispatch === 'not_dispatched',
    )
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('never resends after dispatch_unknown or network failure during execute', async () => {
    const firstPreview = makePreview()
    const fetchMock = vi.fn<typeof fetch>(async () =>
      Response.json(
        {
          code: 'dispatch_unknown',
          message: 'apiserver connection dropped after write',
          retry: 'none',
          dispatch: 'unknown',
          executionId: 'exec-1',
        },
        { status: 503 },
      ),
    )
    vi.stubGlobal('fetch', fetchMock)

    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'apps/Deployment/scale',
        target: { namespace: 'prod', name: 'web' },
        parameters: { replicas: 4 },
        preview: firstPreview,
      }),
    ).rejects.toSatisfy((err: unknown) => {
      return (
        err instanceof ResourceActionError &&
        err.code === 'dispatch_unknown' &&
        err.dispatch === 'unknown' &&
        isResourceActionDispatchUncertain(err)
      )
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)

    const netMock = vi.fn<typeof fetch>(async () => {
      throw new TypeError('Failed to fetch')
    })
    vi.stubGlobal('fetch', netMock)

    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'apps/Deployment/scale',
        target: { namespace: 'prod', name: 'web' },
        parameters: { replicas: 4 },
        preview: firstPreview,
      }),
    ).rejects.toSatisfy((err: unknown) => {
      return err instanceof ResourceActionError && err.dispatch === 'unknown' && isResourceActionDispatchUncertain(err)
    })
    expect(netMock).toHaveBeenCalledTimes(1)
  })

  it('surfaces 401 identity_required without triggering window reload', async () => {
    const reload = vi.fn()
    vi.stubGlobal('window', { location: { pathname: '/resources', search: '', reload } })
    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async () =>
        Response.json(
          {
            code: 'identity_required',
            message: 'A signed-in user identity is required to execute this action.',
            retry: 'none',
            dispatch: 'not_dispatched',
          },
          { status: 401 },
        ),
      ),
    )

    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'apps/Deployment/scale',
        target: { namespace: 'prod', name: 'web' },
        parameters: { replicas: 4 },
        preview: makePreview(),
      }),
    ).rejects.toSatisfy((err: unknown) => {
      return (
        err instanceof ResourceActionError &&
        err.status === 401 &&
        err.code === 'identity_required' &&
        err.dispatch === 'not_dispatched'
      )
    })
    expect(reload).not.toHaveBeenCalled()
  })

  it('parses executedAs on fresh 202 accepted (without effects), allows recovered 202 without executedAs, and rejects malformed 2xx execute responses as dispatch_unknown', async () => {
    const preview = makePreview({ actionId: 'core/Pod/evict', target: { namespace: 'prod', name: 'web-0', uid: 'pod-1', apiVersion: 'v1' } })

    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async () =>
        Response.json(
          {
            executionId: 'exec-202',
            outcome: 'accepted',
            executedAs: { user: 'alice@example.com', groups: ['devs'] },
          },
          { status: 202 },
        ),
      ),
    )
    const freshAccepted = await executeReviewedActionWithRecovery({
      actionId: 'core/Pod/evict',
      target: { namespace: 'prod', name: 'web-0' },
      uid: 'pod-1',
      preview,
      createId: () => 'exec-202',
    })
    expect(freshAccepted.status).toBe('completed')
    expect(freshAccepted.response).toEqual({
      executionId: 'exec-202',
      outcome: 'accepted',
      executedAs: { user: 'alice@example.com', groups: ['devs'] },
    })

    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async () =>
        Response.json({ executionId: 'exec-202-recovered', outcome: 'accepted' }, { status: 202 }),
      ),
    )
    const recoveredAccepted = await executeReviewedActionWithRecovery({
      actionId: 'core/Pod/evict',
      target: { namespace: 'prod', name: 'web-0' },
      uid: 'pod-1',
      preview,
      createId: () => 'exec-202-recovered',
    })
    expect(recoveredAccepted.status).toBe('completed')
    expect(recoveredAccepted.response).toEqual({ executionId: 'exec-202-recovered', outcome: 'accepted' })

    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async () =>
        Response.json(
          { executionId: 'exec-200', outcome: 'applied', executedAs: { user: 'alice', groups: [] }, effects: [] },
          { status: 200 },
        ),
      ),
    )
    const applied = await executeReviewedActionWithRecovery({
      actionId: 'apps/Deployment/scale',
      target: { namespace: 'prod', name: 'web' },
      uid: 'uid-1',
      parameters: { replicas: 4 },
      preview: makePreview(),
      createId: () => 'exec-200',
    })
    expect(applied.response).toEqual({
      executionId: 'exec-200',
      outcome: 'applied',
      executedAs: { user: 'alice', groups: [] },
    })

    for (const badResponse of [
      () => new Response('<html>gateway ok</html>', { status: 200, headers: { 'Content-Type': 'text/html' } }),
      () => Response.json({}),
      () => Response.json({ executionId: 'exec-sent', outcome: 'bogus' }),
      () => Response.json({ executionId: 'exec-sent', outcome: 'applied' }, { status: 202 }),
      () => Response.json({ executionId: 'exec-sent', outcome: 'accepted' }, { status: 200 }),
      () => Response.json({ executionId: 'exec-sent', outcome: 'accepted', effects: [] }, { status: 202 }),
      () => Response.json({ executionId: 'exec-sent', outcome: 'accepted', executedAs: { user: '' } }, { status: 202 }),
      () =>
        Response.json(
          { executionId: 'exec-sent', outcome: 'accepted', executedAs: { user: 'alice', groups: [123] } },
          { status: 202 },
        ),
      () => Response.json({ executionId: 'exec-sent', outcome: 'applied' }, { status: 201 }),
      () => Response.json({ executionId: 'exec-wrong', outcome: 'applied' }, { status: 200 }),
    ]) {
      const mock = vi.fn<typeof fetch>(async () => badResponse())
      vi.stubGlobal('fetch', mock)
      await expect(
        executeReviewedActionWithRecovery({
          actionId: 'apps/Deployment/scale',
          target: { namespace: 'prod', name: 'web' },
          uid: 'uid-1',
          parameters: { replicas: 4 },
          preview: makePreview(),
          createId: () => 'exec-sent',
        }),
      ).rejects.toSatisfy((err: unknown) =>
        err instanceof ResourceActionError &&
        err.code === 'dispatch_unknown' &&
        err.dispatch === 'unknown' &&
        err.retry === 'none' &&
        isResourceActionDispatchUncertain(err),
      )
      expect(mock).toHaveBeenCalledTimes(1)
    }
  })

  it('preserves validated executionId when pod eviction returns a non-accepted 200 outcome and never retries', async () => {
    const preview = makePreview({
      actionId: 'core/Pod/evict',
      target: { namespace: 'prod', name: 'web-0', uid: 'pod-1', apiVersion: 'v1' },
    })

    for (const outcome of ['applied', 'noop'] as const) {
      const mock = vi.fn<typeof fetch>(async () =>
        Response.json({ executionId: `exec-evict-${outcome}`, outcome }, { status: 200 }),
      )
      vi.stubGlobal('fetch', mock)

      await expect(
        executeReviewedActionWithRecovery({
          actionId: 'core/Pod/evict',
          target: { namespace: 'prod', name: 'web-0' },
          uid: 'pod-1',
          preview,
          createId: () => `exec-evict-${outcome}`,
        }),
      ).rejects.toSatisfy((err: unknown) =>
        err instanceof ResourceActionError &&
        err.status === 200 &&
        err.code === 'dispatch_unknown' &&
        err.dispatch === 'unknown' &&
        err.retry === 'none' &&
        err.executionId === `exec-evict-${outcome}` &&
        readResourceActionError(err)?.executionId === `exec-evict-${outcome}` &&
        isResourceActionDispatchUncertain(err),
      )
      expect(mock).toHaveBeenCalledTimes(1)
    }
  })

  it('treats replacement UID as terminal during reapproval while keeping same-UID changes confirmable', async () => {
    const firstPreview = makePreview()
    const replacedPreview = makePreview({
      target: { namespace: 'prod', name: 'web', uid: 'uid-replacement', apiVersion: 'apps/v1' },
      fromPreview: {
        digest: 'v1:sha256:digest-replacement',
        actionVersion: 1,
        apiVersion: 'apps/v1',
        preconditions: [{ resourceVersion: '1', uid: 'uid-replacement' }],
      },
    })

    // Case 1: server target_replaced / none / not_dispatched (including Pod evict) never re-previews
    const directReplacedFetch = vi.fn<typeof fetch>(async () =>
      Response.json(
        { code: 'target_replaced', message: 'object recreated', retry: 'none', dispatch: 'not_dispatched' },
        { status: 409 },
      ),
    )
    vi.stubGlobal('fetch', directReplacedFetch)
    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'apps/Deployment/scale',
        target: { namespace: 'prod', name: 'web' },
        uid: 'uid-1',
        parameters: { replicas: 4 },
        preview: firstPreview,
      }),
    ).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ResourceActionError &&
        err.status === 409 &&
        err.code === 'target_replaced' &&
        err.retry === 'none' &&
        err.dispatch === 'not_dispatched',
    )
    expect(directReplacedFetch).toHaveBeenCalledTimes(1)

    const podReplacedFetch = vi.fn<typeof fetch>(async () =>
      Response.json(
        { code: 'target_replaced', message: 'Pod was recreated with a new UID.', retry: 'none', dispatch: 'not_dispatched' },
        { status: 409 },
      ),
    )
    vi.stubGlobal('fetch', podReplacedFetch)
    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'core/Pod/evict',
        target: { namespace: 'prod', name: 'web-0' },
        uid: 'pod-1',
        preview: makePreview({
          actionId: 'core/Pod/evict',
          target: { namespace: 'prod', name: 'web-0', uid: 'pod-1', apiVersion: 'v1' },
        }),
      }),
    ).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ResourceActionError &&
        err.status === 409 &&
        err.code === 'target_replaced' &&
        err.retry === 'none' &&
        err.dispatch === 'not_dispatched',
    )
    expect(podReplacedFetch).toHaveBeenCalledTimes(1)

    // Case 2: preview_mismatch refresh sees replacement UID -> throws target_replaced
    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async (input) => {
        if (String(input).endsWith('/execute')) {
          return Response.json(
            { code: 'preview_mismatch', message: 'changed', retry: 'reapprove', dispatch: 'not_dispatched' },
            { status: 409 },
          )
        }
        return Response.json(replacedPreview)
      }),
    )
    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'apps/Deployment/scale',
        target: { namespace: 'prod', name: 'web' },
        uid: 'uid-1',
        parameters: { replicas: 4 },
        preview: firstPreview,
      }),
    ).rejects.toSatisfy((err: unknown) => err instanceof ResourceActionError && err.code === 'target_replaced')

    // Case 3: preview_mismatch refresh keeps same UID -> remains eligible for reapproval
    const sameUidUpdated = makePreview({
      summary: 'Scale Deployment prod/web from 3 to 4 replicas.',
      fromPreview: {
        digest: 'v1:sha256:digest-same-uid-2',
        actionVersion: 1,
        apiVersion: 'apps/v1',
        preconditions: [{ resourceVersion: '12', uid: 'uid-1' }],
      },
    })
    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async (input) => {
        if (String(input).endsWith('/execute')) {
          return Response.json(
            { code: 'preview_mismatch', message: 'intent changed', retry: 'reapprove', dispatch: 'not_dispatched' },
            { status: 409 },
          )
        }
        return Response.json(sameUidUpdated)
      }),
    )
    const reapprove = await executeReviewedActionWithRecovery({
      actionId: 'apps/Deployment/scale',
      target: { namespace: 'prod', name: 'web' },
      uid: 'uid-1',
      parameters: { replicas: 4 },
      preview: firstPreview,
    })
    expect(reapprove.status).toBe('reapprove')
    expect(reapprove.preview?.target.uid).toBe('uid-1')
  })

  it('surfaces typed 409 connection_changed across access, preview, and execute without auto re-preview and drops the 409 invalid_request heuristic', async () => {
    const reloadMessage = 'the active cluster connection changed since this view loaded; reload the page and try again'
    const seen: Array<{ url: string; conn: string | null }> = []

    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async (input, init) => {
        const url = String(input)
        seen.push({ url, conn: new Headers(init?.headers).get('X-Radar-Connection') })
        return Response.json(
          {
            code: 'connection_changed',
            message: reloadMessage,
            retry: 'none',
            dispatch: 'not_dispatched',
          },
          { status: 409 },
        )
      }),
    )

    observeConnectionStatus({ connectionId: 'conn-2' })

    await expect(
      checkResourceActionAccess('core/Pod/evict', { namespace: 'prod', name: 'web-0' }, { connectionId: 'conn-1' }),
    ).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ResourceActionError &&
        err.status === 409 &&
        err.code === 'connection_changed' &&
        err.retry === 'none' &&
        err.dispatch === 'not_dispatched' &&
        err.message === reloadMessage &&
        isConnectionChangedError(err) &&
        !isResourceActionDispatchUncertain(err),
    )

    await expect(
      previewResourceAction(
        'apps/Deployment/scale',
        { target: { namespace: 'prod', name: 'web' }, parameters: { replicas: 4 } },
        { connectionId: 'conn-1' },
      ),
    ).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ResourceActionError &&
        err.status === 409 &&
        err.code === 'connection_changed' &&
        err.retry === 'none' &&
        err.dispatch === 'not_dispatched' &&
        err.message === reloadMessage &&
        isConnectionChangedError(err) &&
        !isResourceActionDispatchUncertain(err),
    )

    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'apps/Deployment/scale',
        target: { namespace: 'prod', name: 'web' },
        uid: 'uid-1',
        parameters: { replicas: 4 },
        preview: makePreview(),
        options: { connectionId: 'conn-1' },
      }),
    ).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ResourceActionError &&
        err.status === 409 &&
        err.code === 'connection_changed' &&
        err.retry === 'none' &&
        err.dispatch === 'not_dispatched' &&
        err.message === reloadMessage &&
        isConnectionChangedError(err) &&
        !isResourceActionDispatchUncertain(err),
    )

    // Exactly one call per stage: execute 409 connection_changed must not trigger an automatic preview.
    expect(seen).toEqual([
      { url: '/api/resource-actions/core/Pod/evict/access', conn: 'conn-1' },
      { url: '/api/resource-actions/apps/Deployment/scale/preview', conn: 'conn-1' },
      { url: '/api/resource-actions/apps/Deployment/scale/execute', conn: 'conn-1' },
    ])

    // 409 invalid_request is no longer misclassified as connection_changed.
    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async () =>
        Response.json(
          { code: 'invalid_request', message: 'conflict invalid request', retry: 'none', dispatch: 'not_dispatched' },
          { status: 409 },
        ),
      ),
    )
    await expect(
      previewResourceAction(
        'apps/Deployment/scale',
        { target: { namespace: 'prod', name: 'web' }, parameters: { replicas: 4 } },
        { connectionId: 'conn-1' },
      ),
    ).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ResourceActionError &&
        err.status === 409 &&
        err.code === 'invalid_request' &&
        !isConnectionChangedError(err),
    )
  })

  it('handles open-enum future error codes, unknown write dispatch values, and unknown warning severities safely', async () => {
    // 1. Unknown error code with retry: reapprove + dispatch: not_dispatched refreshes preview once for explicit reapproval.
    const refreshedPreview = makePreview({
      summary: 'Refreshed preview after future policy drift.',
      fromPreview: {
        digest: 'v1:sha256:digest-future-2',
        actionVersion: 1,
        apiVersion: 'apps/v1',
        preconditions: [{ resourceVersion: '15', uid: 'uid-1' }],
      },
    })
    const reapproveCalls: string[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async (input) => {
        const url = String(input)
        reapproveCalls.push(url)
        if (url.endsWith('/execute')) {
          return Response.json(
            { code: 'future_policy_drift', message: 'Policy changed before execution.', retry: 'reapprove', dispatch: 'not_dispatched' },
            { status: 409 },
          )
        }
        return Response.json(refreshedPreview)
      }),
    )
    const reapprove = await executeReviewedActionWithRecovery({
      actionId: 'apps/Deployment/scale',
      target: { namespace: 'prod', name: 'web' },
      uid: 'uid-1',
      parameters: { replicas: 4 },
      preview: makePreview(),
    })
    expect(reapprove).toEqual({
      status: 'reapprove',
      preview: refreshedPreview,
      reason: 'Policy changed before execution.',
    })
    expect(reapproveCalls).toEqual([
      '/api/resource-actions/apps/Deployment/scale/execute',
      '/api/resource-actions/apps/Deployment/scale/preview',
    ])

    // 2. Unknown error code with retry: later + dispatch: not_dispatched is not uncertain and never auto-retries.
    const laterFetch = vi.fn<typeof fetch>(async () =>
      Response.json(
        { code: 'future_rate_limited', message: 'Try again shortly.', retry: 'later', dispatch: 'not_dispatched' },
        { status: 503 },
      ),
    )
    vi.stubGlobal('fetch', laterFetch)
    await expect(
      executeReviewedActionWithRecovery({
        actionId: 'apps/Deployment/scale',
        target: { namespace: 'prod', name: 'web' },
        uid: 'uid-1',
        parameters: { replicas: 4 },
        preview: makePreview(),
      }),
    ).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ResourceActionError &&
        err.code === 'future_rate_limited' &&
        err.retry === 'later' &&
        err.dispatch === 'not_dispatched' &&
        !isResourceActionDispatchUncertain(err),
    )
    expect(laterFetch).toHaveBeenCalledTimes(1)

    // 3. Unknown or removed write dispatch values are normalized to unknown/none even on HTTP 409 with retry: reapprove or known codes.
    for (const payload of [
      { code: 'future_ambiguous', message: 'Write may have landed.', retry: 'reapprove', dispatch: 'partially_applied' },
      {
        code: 'partially_applied',
        message: 'drain of Node worker-1 is incomplete',
        retry: 'reapprove',
        dispatch: 'partial',
        partial: {
          remaining: [{ object: { apiVersion: 'v1', kind: 'Pod', namespace: 'shop', name: 'web-2', uid: 'u2' }, state: 'pdb_blocked' }],
          remainingTotal: 1,
        },
      },
      { code: 'execution_conflict', message: 'Write already applied.', retry: 'none', dispatch: 'applied' },
      { code: 'connection_changed', message: 'Connection lost after write.', retry: 'none', dispatch: 'unknown' },
    ]) {
      const uncertainFetch = vi.fn<typeof fetch>(async () => Response.json(payload, { status: 409 }))
      vi.stubGlobal('fetch', uncertainFetch)
      await expect(
        executeReviewedActionWithRecovery({
          actionId: 'apps/Deployment/scale',
          target: { namespace: 'prod', name: 'web' },
          uid: 'uid-1',
          parameters: { replicas: 4 },
          preview: makePreview(),
        }),
      ).rejects.toSatisfy(
        (err: unknown) =>
          err instanceof ResourceActionError &&
          err.dispatch === 'unknown' &&
          err.retry === 'none' &&
          isResourceActionDispatchUncertain(err),
      )
      expect(uncertainFetch).toHaveBeenCalledTimes(1)
    }

    // 4. Preview with unknown warning severity is accepted and triggers previewHasWarnings (blocking auto-execute).
    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async () =>
        Response.json(
          makePreview({
            warnings: [{ code: 'future_caution', severity: 'critical', message: 'Future policy warning.' }],
          }),
        ),
      ),
    )
    const previewWithUnknownSeverity = await previewResourceAction('apps/Deployment/scale', {
      target: { namespace: 'prod', name: 'web' },
      parameters: { replicas: 4 },
    })
    expect(previewWithUnknownSeverity.warnings).toEqual([
      { code: 'future_caution', severity: 'critical', message: 'Future policy warning.' },
    ])
    expect(previewHasWarnings(previewWithUnknownSeverity)).toBe(true)
  })

  it('marks preview network errors as not_dispatched rather than dispatch_unknown', async () => {
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async () => { throw new TypeError('Failed to fetch') }))
    await expect(
      previewResourceAction('apps/Deployment/scale', { target: { namespace: 'prod', name: 'web' }, parameters: { replicas: 4 } }),
    ).rejects.toSatisfy((err: unknown) =>
      err instanceof ResourceActionError &&
      err.dispatch === 'not_dispatched' &&
      !isResourceActionDispatchUncertain(err),
    )
  })
})

describe('External Secrets sync copy', () => {
  it('says the sync was requested, not that it happened', () => {
    expect(actionSuccessCopy('external-secrets.io/ExternalSecret/sync')).toEqual({ applied: 'Sync requested' })
    expect(actionSuccessCopy('external-secrets.io/PushSecret/sync')).toEqual({ applied: 'Sync requested' })
  })
})

describe('Sveltos profile actions', () => {
  it('refreshes the profile, list and GitOps rows after pausing', () => {
    const profileKeys = actionQueryKeys('config.projectsveltos.io/ClusterProfile/pause', 'clusterprofiles', { name: 'fleet' })
    expect(profileKeys).toContainEqual(['resource', 'clusterprofiles', '', 'fleet'])
    expect(profileKeys).toContainEqual(['resources', 'clusterprofiles'])
    expect(profileKeys).toContainEqual(['gitops-rows-main'])
  })
})

describe('Node action copy and refresh', () => {
  it('words applied, no-op and accepted outcomes for Node actions', () => {
    expect(actionSuccessCopy('core/Node/cordon')).toMatchObject({ applied: 'Node cordoned', noop: 'Node already cordoned' })
    expect(actionSuccessCopy('core/Node/uncordon')).toMatchObject({ applied: 'Node uncordoned', noop: 'Node already schedulable' })
    expect(actionSuccessCopy('core/Node/drain')).toMatchObject({
      applied: 'Node drained',
      accepted: { title: 'Drain accepted', detail: "Pod deletion not yet confirmed. Check the node's pods." },
    })
  })

  it('refreshes the GPU queries after a Node action and only then', () => {
    const nodeKeys = actionQueryKeys('core/Node/cordon', 'nodes', { name: 'gpu-1' })
    expect(nodeKeys).toContainEqual(['gpus'])
    expect(nodeKeys).toContainEqual(['resource', 'nodes', '', 'gpu-1'])
    expect(actionQueryKeys('apps/Deployment/scale', 'deployments', { namespace: 'ml', name: 'web' })).not.toContainEqual(['gpus'])
  })
})
