// @vitest-environment jsdom
import { act, type ComponentProps } from 'react'
import { flushSync } from 'react-dom'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  BulkReviewedActionDialog,
  RESOURCE_ACTION_IDS,
  ResourceActionsBar,
  type ResourceActionClientAdapter,
  type ResourceActionPreviewResponse,
} from '@skyhook-io/k8s-ui'
import { WorkloadRenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/WorkloadRenderer'
import { JobSuspendAction, type JobSuspendTarget } from '../components/resources/JobSuspendAction'
import { useResourceActionAdapter } from './resourceActions'
import { getApiBase } from './config'
import { observeConnectionStatus, resetConnectionBindingForTest } from './connectionBinding'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

interface RecordedCall {
  url: string
  method: string
  body?: Record<string, unknown>
  connectionId: string | null
}

function makePreview(actionId: string, overrides: Partial<ResourceActionPreviewResponse> = {}): ResourceActionPreviewResponse {
  return {
    actionId,
    actionVersion: 1,
    target: { namespace: 'prod', name: 'web', uid: 'uid-1', apiVersion: 'apps/v1' },
    summary: `Preview for ${actionId}`,
    changes: [{
      object: { apiVersion: 'apps/v1', kind: 'Deployment', namespace: 'prod', name: 'web', uid: 'uid-1' },
      changeType: 'update',
      deltas: [{ path: '/spec/replicas', before: 2, after: 4 }],
    }],
    facts: {},
    warnings: [],
    fromPreview: {
      digest: `v1:sha256:${actionId}:1`,
      actionVersion: 1,
      apiVersion: 'apps/v1',
      preconditions: [{ uid: 'uid-1', resourceVersion: '10' }],
    },
    ...overrides,
  }
}

const DEPLOYMENT_DATA = {
  apiVersion: 'apps/v1',
  kind: 'Deployment',
  metadata: { name: 'web', namespace: 'prod', uid: 'uid-1' },
  spec: { replicas: 2, paused: false },
  status: { readyReplicas: 2 },
}

const CRONJOB_DATA = {
  apiVersion: 'batch/v1',
  kind: 'CronJob',
  metadata: { name: 'nightly', namespace: 'prod', uid: 'cj-1' },
  spec: { suspend: false },
}

// A reviewed scale never calls onScale, but the renderer offers Scale only when it is passed.
const allowScale = async () => {}

function WorkloadHarness(props: Omit<ComponentProps<typeof WorkloadRenderer>, 'resourceActionAdapter'>) {
  const adapter = useResourceActionAdapter()
  return <WorkloadRenderer onScale={allowScale} {...props} resourceActionAdapter={adapter} />
}

function ActionsBarHarness(props: Omit<ComponentProps<typeof ResourceActionsBar>, 'resourceActionAdapter'>) {
  const adapter = useResourceActionAdapter()
  return <ResourceActionsBar {...props} resourceActionAdapter={adapter} />
}

function BulkHarness(props: Omit<ComponentProps<typeof BulkReviewedActionDialog>, 'adapter'>) {
  const adapter = useResourceActionAdapter()
  return <BulkReviewedActionDialog {...props} adapter={adapter} />
}

function QueryBackedWorkloadHarness({ namespace, name }: { namespace: string; name: string }) {
  const { data } = useQuery({
    queryKey: ['resource', 'deployments', namespace, name],
    queryFn: async () => {
      const res = await fetch(`/api/resources/deployments/${namespace}/${name}`)
      return res.json()
    },
  })
  if (!data) return null
  return <WorkloadHarness kind="deployments" data={data} />
}

describe('D4 resource actions UI regression journeys', () => {
  let host: HTMLDivElement
  let root: Root
  let client: QueryClient
  let calls: RecordedCall[]

  beforeEach(() => {
    calls = []
    if (typeof globalThis.ResizeObserver === 'undefined') {
      vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    }
    resetConnectionBindingForTest()
    observeConnectionStatus({ connectionId: 'conn-1' })
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    client.setQueryData(['connection-status'], { context: 'eks-staging' })
    client.setQueryData(['version-check', getApiBase()], {})
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    host.remove()
    document.body.innerHTML = ''
    client.clear()
    resetConnectionBindingForTest()
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  })

  function seedD4(actions: string[] = Object.values(RESOURCE_ACTION_IDS)) {
    client.setQueryData(['capabilities'], {
      features: { resourceActions: true, deploymentPause: true, workloadRestartPreconditions: true, cronJobTriggerJobName: true },
      reviewedActions: { contractVersion: 1, actions },
    })
  }

  function seedLegacy() {
    client.setQueryData(['capabilities'], {
      features: { deploymentPause: true, workloadRestartPreconditions: true, cronJobTriggerJobName: true },
    })
  }

  function stubFetch(handler: (call: RecordedCall) => Response | Promise<Response>) {
    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async (input, init) => {
        const call: RecordedCall = {
          url: String(input),
          method: init?.method ?? 'GET',
          body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
          connectionId: new Headers(init?.headers).get('X-Radar-Connection'),
        }
        calls.push(call)
        return handler(call)
      }),
    )
  }

  const render = (node: React.ReactNode) =>
    act(async () => {
      root.render(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
    })

  const buttonByText = (label: string) =>
    [...document.querySelectorAll('button')].filter((b) => b.textContent?.trim() === label).at(-1)

  it('Scale uses one ActionConfirmDialog with D4 preview, exact controller facts, warnings, and pinned connection', async () => {
    seedD4()
    const legacyScale = vi.fn(async () => {})
    stubFetch(({ url, body }) => {
      if (url.endsWith('/apps/Deployment/scale/preview')) {
        return Response.json(
          makePreview('apps/Deployment/scale', {
            previewedAs: { user: 'local-kubeconfig' },
            summary: 'Scale Deployment prod/web from 2 to 3 replicas.',
            changes: [{
              object: { apiVersion: 'apps/v1', kind: 'Deployment', namespace: 'prod', name: 'web', uid: 'uid-1' },
              changeType: 'update',
              deltas: [{ path: '/spec/replicas', before: 2, after: 3 }],
            }],
            facts: {
              gitops: {
                state: 'known',
                value: {
                  controllers: [{ group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'web-app', selfHeal: true }],
                },
              },
            },
            warnings: [{ code: 'gitops_managed', severity: 'warn', message: 'Argo CD selfHeal may revert manual scaling.' }],
          }),
        )
      }
      if (url.endsWith('/apps/Deployment/scale/execute')) return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      return Response.json({})
    })

    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} onScale={legacyScale} />)
    await act(async () => buttonByText('Scale')!.click())
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
    expect(document.body.textContent).toContain('eks-staging')

    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Scale Deployment prod/web from 2 to 3 replicas.')
      expect(document.body.textContent).toContain('/spec/replicas:')
      expect(document.body.textContent).toContain('Argo CD selfHeal may revert manual scaling.')
      expect(document.body.textContent).toContain('Managed by Argo CD Application argocd/web-app (selfHeal on)')
    })
    expect(document.body.textContent).not.toContain('local-kubeconfig')
    expect(document.body.textContent).not.toContain('Previewed as')
    expect(document.body.textContent).not.toContain('The API write')

    // Simulate connection switch while dialog is open — execute must still send conn-1
    observeConnectionStatus({ connectionId: 'conn-2' })
    await act(async () => buttonByText('Apply')!.click())

    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(legacyScale).not.toHaveBeenCalled()
    expect(calls.map((c) => c.url)).toEqual([
      '/api/resource-actions/apps/Deployment/scale/preview',
      '/api/resource-actions/apps/Deployment/scale/execute',
    ])
    expect(calls[1].connectionId).toBe('conn-1')
  })

  it('Preserves HPA-managed scale restriction under D4', async () => {
    seedD4()
    await render(
      <WorkloadHarness
        kind="deployments"
        data={DEPLOYMENT_DATA}
        scaleBlockedBy={[{ kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'web-hpa' }]}
      />,
    )
    const scaleBtn = buttonByText('Scale')!
    expect(scaleBtn.disabled).toBe(true)
    expect(scaleBtn.getAttribute('aria-label')).toContain('HorizontalPodAutoscaler prod/web-hpa')
  })

  it('Scale keeps dialog open on identity_required and locks Confirm across reopen after dispatch_unknown', async () => {
    seedD4()
    const legacyScale = vi.fn(async () => {})
    let mode: 'identity' | 'unknown' = 'identity'
    stubFetch(({ url }) => {
      if (url.endsWith('/preview')) return Response.json(makePreview('apps/Deployment/scale'))
      if (url.endsWith('/execute')) {
        return mode === 'identity'
          ? Response.json({ code: 'identity_required', message: 'Human sign-in required.', retry: 'none', dispatch: 'not_dispatched' }, { status: 401 })
          : Response.json({ code: 'dispatch_unknown', message: 'Connection lost after dispatch.', retry: 'none', dispatch: 'unknown' }, { status: 503 })
      }
      return Response.json({})
    })

    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} onScale={legacyScale} />)
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

    await act(async () => buttonByText('Apply')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('User identity required')
      expect(document.body.textContent).toContain('Human sign-in required.')
    })
    expect(legacyScale).not.toHaveBeenCalled()

    mode = 'unknown'
    await act(async () => buttonByText('Apply')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Radar could not tell whether this took effect')
      expect(document.body.textContent).toContain('Inspect the current state in Kubernetes first, then reload this page and review the action again.')
      expect(buttonByText('Apply')!.disabled).toBe(true)
    })

    await act(async () => buttonByText('Cancel')!.click())
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    expect(document.body.textContent).toContain('Radar could not tell whether this took effect')
    expect(document.body.textContent).toContain('Inspect the current state in Kubernetes first, then reload this page and review the action again.')
    expect(buttonByText('Apply')!.disabled).toBe(true)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(2)
  })

  it('D4 Restart refuses mismatched selected UID and requires one visible confirmation for both clean and warning previews', async () => {
    seedD4()
    const legacyRestart = vi.fn()
    let previewUid = 'uid-replaced'
    let emitWarning = false
    stubFetch(({ url, body }) => {
      if (url.endsWith('/apps/Deployment/restart/preview')) {
        return Response.json(
          makePreview('apps/Deployment/restart', {
            target: { namespace: 'prod', name: 'web', uid: previewUid, apiVersion: 'apps/v1' },
            previewedAs: { user: 'alice@example.com' },
            summary: 'Restart Deployment prod/web.',
            changes: [{
              object: { apiVersion: 'apps/v1', kind: 'Deployment', namespace: 'prod', name: 'web', uid: previewUid },
              changeType: 'update',
              deltas: [{ path: '/spec/template/metadata/annotations/kubectl.kubernetes.io~1restartedAt', after: '<at execute>' }],
            }],
            warnings: emitWarning ? [{ code: 'gitops_self_heal', severity: 'warn', message: 'GitOps controller may reconcile this change.' }] : [],
          }),
        )
      }
      if (url.endsWith('/apps/Deployment/restart/execute')) return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      return Response.json({})
    })

    await render(
      <ActionsBarHarness
        resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
        data={DEPLOYMENT_DATA}
        onRestart={legacyRestart}
      />,
    )

    // Mismatched UID -> refuses before execute and keeps Confirm disabled
    await act(async () => buttonByText('Restart')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Target changed')
      expect(document.body.textContent).toContain('Close and reselect')
      expect(buttonByText('Restart')!.disabled).toBe(true)
    })
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
    await act(async () => buttonByText('Cancel')!.click())

    // Matching UID + clean preview -> opens one confirmation dialog, waits for Restart confirm, and shows real user identity
    calls.length = 0
    previewUid = 'uid-1'
    await act(async () => buttonByText('Restart')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Restart Deployment prod/web.')
      expect(document.body.textContent).toContain('Previewed as alice@example.com')
      expect(buttonByText('Restart')!.disabled).toBe(false)
    })
    expect(calls.map((c) => c.url)).toEqual(['/api/resource-actions/apps/Deployment/restart/preview'])

    await act(async () => buttonByText('Restart')!.click())
    await vi.waitFor(() => {
      expect(calls.map((c) => c.url)).toEqual([
        '/api/resource-actions/apps/Deployment/restart/preview',
        '/api/resource-actions/apps/Deployment/restart/execute',
      ])
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0)
    })
    expect(legacyRestart).not.toHaveBeenCalled()

    // Preview with warning -> opens single ActionConfirmDialog and waits for confirmation
    emitWarning = true
    await act(async () => buttonByText('Restart')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('GitOps controller may reconcile this change.')
    })
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)

    await act(async () => buttonByText('Restart')!.click())
    await vi.waitFor(() => {
      expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(2)
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0)
    })
    expect(legacyRestart).not.toHaveBeenCalled()
  })

  it('CronJob Trigger uses D4 dialog without editable Job name and never downgrades on error', async () => {
    seedD4()
    const legacyTrigger = vi.fn()
    stubFetch(({ url }) => {
      if (url.endsWith('/batch/CronJob/trigger/preview')) {
        return Response.json(
          makePreview('batch/CronJob/trigger', {
            target: { namespace: 'prod', name: 'nightly', uid: 'cj-1', apiVersion: 'batch/v1' },
            summary: 'Create a Job from CronJob prod/nightly.',
            changes: [{ object: { apiVersion: 'batch/v1', kind: 'Job', namespace: 'prod', name: '<derived>' }, changeType: 'create' }],
          }),
        )
      }
      if (url.endsWith('/batch/CronJob/trigger/execute')) {
        return Response.json({ code: 'forbidden', message: 'cannot create jobs', retry: 'none', dispatch: 'not_dispatched' }, { status: 403 })
      }
      return Response.json({})
    })

    await render(
      <ActionsBarHarness
        resource={{ kind: 'cronjobs', group: 'batch', namespace: 'prod', name: 'nightly' }}
        data={CRONJOB_DATA}
        onTriggerCronJob={legacyTrigger}
        cronJobTriggerDialog
      />,
    )
    await act(async () => buttonByText('Trigger')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Create a Job from CronJob prod/nightly.')
    })
    expect(document.querySelector('input[aria-label="Job name"]')).toBeNull()
    expect(calls[0].body).toEqual({ target: { namespace: 'prod', name: 'nightly' }, parameters: {} })

    await act(async () => buttonByText('Trigger')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Permission denied')
      expect(document.body.textContent).toContain('cannot create jobs')
    })
    expect(legacyTrigger).not.toHaveBeenCalled()
  })

  it('Deployment, StatefulSet, and DaemonSet rollbacks use D4 dialog while Rollouts and unadvertised actions stay legacy', async () => {
    seedD4()
    const legacyRollback = vi.fn()
    const revisions = [
      { number: 2, createdAt: '2026-11-29T10:00:00Z', image: 'app:v2', isCurrent: true, replicas: 2 },
      { number: 1, createdAt: '2026-11-28T10:00:00Z', image: 'app:v1', isCurrent: false, replicas: 0 },
    ]
    const reviewedTargets = [
      {
        kind: 'deployments',
        dataKind: 'Deployment',
        group: 'apps',
        apiVersion: 'apps/v1',
        name: 'web',
        uid: 'uid-1',
        actionId: 'apps/Deployment/rollback',
      },
      {
        kind: 'statefulsets',
        dataKind: 'StatefulSet',
        group: 'apps',
        apiVersion: 'apps/v1',
        name: 'db',
        uid: 'uid-2',
        actionId: 'apps/StatefulSet/rollback',
      },
      {
        kind: 'daemonsets',
        dataKind: 'DaemonSet',
        group: 'apps',
        apiVersion: 'apps/v1',
        name: 'agent',
        uid: 'uid-3',
        actionId: 'apps/DaemonSet/rollback',
      },
    ]

    for (const target of reviewedTargets) {
      calls.length = 0
      stubFetch(({ url, body }) => {
        if (url.endsWith(`/${target.actionId}/preview`)) {
          return Response.json(
            makePreview(target.actionId, {
              target: { namespace: 'prod', name: target.name, uid: target.uid, apiVersion: target.apiVersion },
              summary: `Roll back ${target.dataKind} prod/${target.name} to revision #1.`,
              changes: [{
                object: { apiVersion: target.apiVersion, kind: target.dataKind, namespace: 'prod', name: target.name, uid: target.uid },
                changeType: 'update',
                deltas: [{ path: '/spec/template/spec/containers/0/image', before: 'app:v2', after: 'app:v1' }],
              }],
            }),
          )
        }
        if (url.endsWith(`/${target.actionId}/execute`)) return Response.json({ executionId: body?.executionId, outcome: 'applied' })
        return Response.json({})
      })

      await render(
        <ActionsBarHarness
          resource={{ kind: target.kind, group: target.group, namespace: 'prod', name: target.name }}
          data={{ apiVersion: target.apiVersion, kind: target.dataKind, metadata: { name: target.name, namespace: 'prod', uid: target.uid }, spec: { template: {} } }}
          revisions={revisions}
          onRollback={legacyRollback}
        />,
      )
      await act(async () => buttonByText('Rollback')!.click())
      await act(async () => buttonByText('Rollback')!.click())
      await vi.waitFor(() => {
        expect(document.body.textContent).toContain(`Roll back ${target.dataKind} prod/${target.name} to revision #1.`)
        expect(document.body.textContent).toContain('app:v2')
        expect(document.body.textContent).toContain('app:v1')
      })
      expect(buttonByText('Confirm')).toBeUndefined()

      await act(async () => buttonByText('Rollback')!.click())
      await vi.waitFor(() => {
        expect(calls.map((c) => c.url)).toEqual([
          `/api/resource-actions/${target.actionId}/preview`,
          `/api/resource-actions/${target.actionId}/execute`,
        ])
        expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0)
      })
      expect(calls[0].body).toEqual({ target: { namespace: 'prod', name: target.name }, parameters: { revision: 1 } })
      expect(legacyRollback).not.toHaveBeenCalled()
    }

    // Argo Rollouts stay on the legacy inline confirm path even when the server advertises argoproj.io/Rollout/rollback.
    seedD4([...Object.values(RESOURCE_ACTION_IDS), 'argoproj.io/Rollout/rollback'])
    calls.length = 0
    await render(
      <ActionsBarHarness
        resource={{ kind: 'rollouts', group: 'argoproj.io', namespace: 'prod', name: 'checkout' }}
        data={{
          apiVersion: 'argoproj.io/v1alpha1',
          kind: 'Rollout',
          metadata: { name: 'checkout', namespace: 'prod', uid: 'uid-4' },
          spec: { template: {} },
        }}
        revisions={revisions}
        onRollback={legacyRollback}
      />,
    )
    await act(async () => buttonByText('Rollback')!.click())
    await act(async () => buttonByText('Rollback')!.click())
    expect(buttonByText('Confirm')).toBeDefined()
    await act(async () => buttonByText('Confirm')!.click())
    expect(legacyRollback).toHaveBeenCalledWith({ kind: 'rollouts', namespace: 'prod', name: 'checkout', revision: 1 }, expect.any(Object))
    expect(calls).toHaveLength(0)

    // Version skew: older Radar with resourceActions enabled but without the newer rollback action IDs falls back cleanly.
    seedD4([RESOURCE_ACTION_IDS.deploymentRollback])
    legacyRollback.mockClear()
    calls.length = 0
    await render(
      <ActionsBarHarness
        resource={{ kind: 'statefulsets', group: 'apps', namespace: 'prod', name: 'db' }}
        data={{ apiVersion: 'apps/v1', kind: 'StatefulSet', metadata: { name: 'db', namespace: 'prod', uid: 'uid-2' } }}
        revisions={revisions}
        onRollback={legacyRollback}
      />,
    )
    await act(async () => buttonByText('Rollback')!.click())
    await act(async () => buttonByText('Rollback')!.click())
    expect(buttonByText('Confirm')).toBeDefined()
    await act(async () => buttonByText('Confirm')!.click())
    expect(legacyRollback).toHaveBeenCalledWith({ kind: 'statefulsets', namespace: 'prod', name: 'db', revision: 1 }, expect.any(Object))
    expect(calls).toHaveLength(0)
  })

  it('Older Radar without resourceActions uses legacy paths cleanly (including editable CronJob trigger)', async () => {
    seedLegacy()
    const legacyRestart = vi.fn()
    const legacyPause = vi.fn()
    stubFetch(() => Response.json({}))

    await render(
      <>
        <ActionsBarHarness
          resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
          data={DEPLOYMENT_DATA}
          onRestart={legacyRestart}
          onPauseDeployment={legacyPause}
          onResumeDeployment={vi.fn()}
        />
        <ActionsBarHarness
          resource={{ kind: 'cronjobs', group: 'batch', namespace: 'prod', name: 'nightly' }}
          data={CRONJOB_DATA}
          onTriggerCronJob={vi.fn()}
          cronJobTriggerDialog
        />
      </>,
    )
    await act(async () => buttonByText('Restart')!.click())
    await act(async () => buttonByText('Pause rollout')!.click())
    await act(async () => buttonByText('Trigger')!.click())
    expect(document.querySelector('input[aria-label="Job name"]')).not.toBeNull()
    expect(legacyRestart).toHaveBeenCalledOnce()
    expect(legacyPause).toHaveBeenCalledOnce()
    expect(calls).toHaveLength(0)
  })

  it('BulkReviewedActionDialog verifies selected UIDs, pins connection, executes in one confirmation, and locks after ambiguity', async () => {
    seedD4()
    const onCompleted = vi.fn()
    let failSecondWithUnknown = false
    stubFetch(({ url, body }) => {
      const name = (body?.target as { name?: string })?.name ?? 'unknown'
      if (url.endsWith('/apps/Deployment/scale/preview')) {
        return Response.json(
          makePreview('apps/Deployment/scale', {
            target: { namespace: 'prod', name, uid: `uid-${name}`, apiVersion: 'apps/v1' },
            summary: `Scale ${name} to 4`,
            changes: [{
              object: { apiVersion: 'apps/v1', kind: 'Deployment', namespace: 'prod', name, uid: `uid-${name}` },
              changeType: 'update',
              deltas: [{ path: '/spec/replicas', before: 2, after: 4 }],
            }],
          }),
        )
      }
      if (url.endsWith('/apps/Deployment/scale/execute')) {
        if (failSecondWithUnknown && name === 'worker') {
          return Response.json({ code: 'dispatch_unknown', message: 'stream dropped', retry: 'none', dispatch: 'unknown' }, { status: 503 })
        }
        return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      }
      return Response.json({})
    })

    const frozenItems = [
      { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'api', uid: 'uid-api' },
      { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'worker', uid: 'uid-worker' },
    ]
    const bulkProps = {
      open: true,
      mode: 'scale' as const,
      kindLabel: 'Deployment',
      actionId: 'apps/Deployment/scale' as const,
      items: frozenItems,
      connectionId: 'conn-1',
      initialReplicas: 4,
      commonCurrentReplicas: 2,
      onClose: () => {},
      onCompleted,
    }

    await render(<BulkHarness {...bulkProps} />)
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('prod/api')
      expect(document.body.textContent).toContain('prod/worker')
      expect(buttonByText('Scale to 4')!.disabled).toBe(false)
    })

    observeConnectionStatus({ connectionId: 'conn-2' })
    await act(async () => buttonByText('Scale to 4')!.click())
    await vi.waitFor(() => expect(onCompleted).toHaveBeenCalledOnce())
    const execCalls = calls.filter((c) => c.url.endsWith('/apps/Deployment/scale/execute'))
    expect(execCalls).toHaveLength(2)
    expect(execCalls.every((c) => c.connectionId === 'conn-1')).toBe(true)

    failSecondWithUnknown = true
    await render(<BulkHarness {...bulkProps} />)
    await vi.waitFor(() => expect(buttonByText('Scale to 4')!.disabled).toBe(false))
    await act(async () => buttonByText('Scale to 4')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Radar could not tell whether every change took effect')
      expect(buttonByText('Scale to 4')!.disabled).toBe(true)
    })
  })

  it('Scale and low-risk Pause require explicit reapproval on preview_mismatch even when refreshed preview is unchanged', async () => {
    seedD4()
    let previewCount = 0
    let executeCount = 0

    stubFetch(({ url, body }) => {
      if (url.endsWith('/apps/Deployment/scale/preview')) {
        previewCount += 1
        return Response.json(
          makePreview('apps/Deployment/scale', {
            summary: 'Scale Deployment prod/web from 2 to 3 replicas.',
            fromPreview: {
              digest: 'v1:sha256:stable-digest',
              actionVersion: 1,
              apiVersion: 'apps/v1',
              preconditions: [{ uid: 'uid-1', resourceVersion: String(10 + previewCount) }],
            },
          }),
        )
      }
      if (url.endsWith('/apps/Deployment/scale/execute')) {
        executeCount += 1
        if (executeCount === 1) {
          return Response.json(
            { code: 'preview_mismatch', message: 'Deployment changed before execution.', retry: 'reapprove', dispatch: 'not_dispatched' },
            { status: 409 },
          )
        }
        return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      }
      return Response.json({})
    })

    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} />)
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

    // First click sends one execute -> preview_mismatch -> refreshes preview -> must stay open for explicit confirmation.
    await act(async () => buttonByText('Apply')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Deployment changed before execution.')
      expect(buttonByText('Apply')!.disabled).toBe(false)
    })
    expect(previewCount).toBe(2)
    expect(executeCount).toBe(1)

    // Second explicit click executes once with the refreshed preview and closes the dialog.
    await act(async () => buttonByText('Apply')!.click())
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(executeCount).toBe(2)

    // Low-risk auto-execute-if-clean flow also opens for explicit confirmation on preview_mismatch with an unchanged clean preview.
    previewCount = 0
    executeCount = 0
    stubFetch(({ url, body }) => {
      if (url.endsWith('/apps/Deployment/pause/preview')) {
        previewCount += 1
        return Response.json(
          makePreview('apps/Deployment/pause', {
            summary: 'Pause rollout for Deployment prod/web.',
            fromPreview: {
              digest: 'v1:sha256:pause-stable-digest',
              actionVersion: 1,
              apiVersion: 'apps/v1',
              preconditions: [{ uid: 'uid-1', resourceVersion: String(20 + previewCount) }],
            },
          }),
        )
      }
      if (url.endsWith('/apps/Deployment/pause/execute')) {
        executeCount += 1
        if (executeCount === 1) {
          return Response.json(
            { code: 'preview_mismatch', message: 'Deployment changed before pause.', retry: 'reapprove', dispatch: 'not_dispatched' },
            { status: 409 },
          )
        }
        return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      }
      return Response.json({})
    })

    await render(
      <ActionsBarHarness
        resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
        data={DEPLOYMENT_DATA}
        onPauseDeployment={vi.fn()}
        onResumeDeployment={vi.fn()}
      />,
    )
    await act(async () => buttonByText('Pause rollout')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Deployment changed before pause.')
      expect(buttonByText('Pause rollout')!.disabled).toBe(false)
    })
    expect(previewCount).toBe(2)
    expect(executeCount).toBe(1)

    await act(async () => buttonByText('Pause rollout')!.click())
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(executeCount).toBe(2)
  })

  const job = { ...DEPLOYMENT_DATA, kind: 'Job', apiVersion: 'batch/v1', spec: {}, status: {} }

  function JobBar({ data }: { data: JobSuspendTarget }) {
    const adapter = useResourceActionAdapter()
    return (
      <ResourceActionsBar
        resource={{ kind: 'jobs', group: 'batch', namespace: 'prod', name: 'web' }}
        data={data}
        resourceActionAdapter={adapter}
        integrationActions={<JobSuspendAction job={data} adapter={adapter} enabled />}
      />
    )
  }

  it.each([['Suspend', undefined], ['Suspend', false], ['Resume', true]] as const)(
    'requires review before Job %s (suspend=%s) even with zero Pods',
    async (label, suspend) => {
      seedD4()
      const id = 'batch/Job/' + label.toLowerCase()
      const summary = suspend ? 'New Pods can start. Any deadline starts over.' : 'Running Pods stop. Unfinished work is lost.'
      const preview = makePreview(id, {
        target: { ...job.metadata, apiVersion: job.apiVersion }, summary,
        changes: [{ object: { ...job.metadata, kind: 'Job', apiVersion: job.apiVersion }, changeType: 'update', deltas: [{ path: '/spec/suspend', before: !!suspend, after: !suspend }] }],
      })
      stubFetch(({ url, body }) => {
        if (url.includes('/kueue/admission/')) return Response.json({ uid: 'uid-1', workloads: [] })
        if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
        if (url.endsWith('/preview')) return Response.json(preview)
        return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      })
      await render(<JobBar data={{ ...job, spec: { suspend } }} />)
      await vi.waitFor(() => expect(buttonByText(label)).toBeDefined())
      expect(buttonByText(suspend ? 'Suspend' : 'Resume')).toBeUndefined()
      await act(async () => buttonByText(label)!.click())
      await vi.waitFor(() => expect(document.body.textContent).toContain(summary))
      expect(calls.some(c => c.url.endsWith('/execute'))).toBe(false)
      await act(async () => buttonByText(label)!.click())
      const actions = calls.filter(c => c.url.includes('/resource-actions/'))
      expect(actions.map(c => c.url)).toEqual(['access', 'preview', 'execute'].map(stage => `/api/resource-actions/${id}/${stage}`))
      expect(actions.every(c => c.connectionId === 'conn-1')).toBe(true)
      expect(actions[2].body?.fromPreview).toEqual(preview.fromPreview)
    },
  )

  it('skips Job actions and their requests on older Radar and ineligible Jobs', async () => {
    seedD4(['batch/CronJob/suspend'])
    stubFetch(() => Response.json({ access: 'allowed' }))
    await render(<JobBar data={job} />)
    expect(calls).toHaveLength(0)
    await render(<></>)
    seedD4()
    for (const data of [
      { ...job, apiVersion: 'batch.volcano.sh/v1alpha1' },
      { ...job, spec: { managedBy: 'vendor.io/controller' } },
      { ...job, status: { conditions: [{ type: 'Complete', status: 'True' }] } },
      { ...job, metadata: { ...job.metadata, deletionTimestamp: '2026-01-01' } },
      { ...job, metadata: { ...job.metadata, labels: { 'kueue.x-k8s.io/queue-name': 'ml' } } },
      { ...job, metadata: { ...job.metadata, ownerReferences: [{ controller: true, kind: 'JobSet' }] } },
    ]) {
      await render(<JobBar data={data} />)
      expect(buttonByText('Suspend')).toBeUndefined()
    }
    expect(calls).toHaveLength(0)
  })

  it.each(['denied', 'unknown', 'queued', 'unreadable'])('hides Job Resume when %s', async state => {
    seedD4()
    stubFetch(({ url }) => url.includes('/kueue/admission/')
      ? Response.json({ uid: 'uid-1', workloads: state === 'queued' ? [{}] : [] }, { status: state === 'unreadable' ? 403 : 200 })
      : Response.json({ access: state === 'denied' || state === 'unknown' ? state : 'allowed' }))
    await render(<JobBar data={{ ...job, spec: { suspend: true } }} />)
    await vi.waitFor(() => {
      expect(calls.some(c => c.url.endsWith('/Job/resume/access'))).toBe(true)
      expect(calls.some(c => c.url.includes('/kueue/admission/'))).toBe(state === 'queued' || state === 'unreadable')
      expect(client.isFetching()).toBe(0)
    })
    expect(buttonByText('Resume')).toBeUndefined()
  })

  it('Deployment pause/resume and CronJob suspend/resume run D4 low-risk flow and controls wait cleanly while capabilities load', async () => {
    seedD4()
    const legacyPause = vi.fn()
    const legacySuspend = vi.fn()
    stubFetch(({ url, body }) => {
      if (url.endsWith('/preview')) {
        const actionId = url.split('/resource-actions/')[1].replace('/preview', '')
        return Response.json(
          makePreview(actionId, {
            target: actionId.startsWith('batch/CronJob/')
              ? { namespace: 'prod', name: 'nightly', uid: 'cj-1', apiVersion: 'batch/v1' }
              : { namespace: 'prod', name: 'web', uid: 'uid-1', apiVersion: 'apps/v1' },
          }),
        )
      }
      if (url.endsWith('/execute')) return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      return Response.json({})
    })

    await render(
      <ActionsBarHarness
        resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
        data={DEPLOYMENT_DATA}
        onPauseDeployment={legacyPause}
        onResumeDeployment={vi.fn()}
      />,
    )
    await act(async () => buttonByText('Pause rollout')!.click())
    await vi.waitFor(() => {
      expect(calls.map((c) => c.url)).toEqual([
        '/api/resource-actions/apps/Deployment/pause/preview',
        '/api/resource-actions/apps/Deployment/pause/execute',
      ])
    })
    expect(legacyPause).not.toHaveBeenCalled()

    calls.length = 0
    await render(
      <ActionsBarHarness
        resource={{ kind: 'cronjobs', group: 'batch', namespace: 'prod', name: 'nightly' }}
        data={CRONJOB_DATA}
        onSuspendCronJob={legacySuspend}
        onResumeCronJob={vi.fn()}
      />,
    )
    await act(async () => buttonByText('Suspend')!.click())
    await vi.waitFor(() => {
      expect(calls.map((c) => c.url)).toEqual([
        '/api/resource-actions/batch/CronJob/suspend/preview',
        '/api/resource-actions/batch/CronJob/suspend/execute',
      ])
    })
    expect(legacySuspend).not.toHaveBeenCalled()

    // Unknown capabilities (still loading): controls stay disabled with reason, no dead-end dialog, no legacy write
    client.removeQueries({ queryKey: ['capabilities'] })
    let resolveCaps!: (res: Response) => void
    stubFetch(({ url, body }) => {
      if (url.endsWith('/capabilities')) {
        return new Promise<Response>((resolve) => { resolveCaps = resolve })
      }
      if (url.endsWith('/apps/Deployment/restart/preview')) return Response.json(makePreview('apps/Deployment/restart'))
      if (url.endsWith('/apps/Deployment/restart/execute')) return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      return Response.json({})
    })
    const legacyRestart = vi.fn()
    await render(
      <>
        <ActionsBarHarness
          resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
          data={DEPLOYMENT_DATA}
          onRestart={legacyRestart}
        />
        <WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} onScale={vi.fn(async () => {})} />
      </>,
    )
    expect(buttonByText('Restart')!.disabled).toBe(true)
    expect(buttonByText('Scale')!.disabled).toBe(true)
    expect(document.body.textContent).toContain("Checking this cluster's Radar")
    await act(async () => buttonByText('Restart')!.click())
    expect(legacyRestart).not.toHaveBeenCalled()
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0)

    // Resolving to new Radar enables D4 preview dialog without reopening or refreshing
    await act(async () => {
      resolveCaps(
        Response.json({
          features: { resourceActions: true, deploymentPause: true, workloadRestartPreconditions: true, cronJobTriggerJobName: true },
          reviewedActions: { contractVersion: 1, actions: Object.values(RESOURCE_ACTION_IDS) },
        }),
      )
    })
    await vi.waitFor(() => {
      expect(buttonByText('Restart')!.disabled).toBe(false)
      expect(buttonByText('Scale')!.disabled).toBe(false)
    })
    await act(async () => buttonByText('Restart')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Preview for apps/Deployment/restart')
    })
    await act(async () => buttonByText('Cancel')!.click())

    // Loading -> older Radar resolves to legacy immediate route cleanly
    await act(async () => {
      void client.resetQueries({ queryKey: ['capabilities'] })
    })
    await vi.waitFor(() => expect(buttonByText('Restart')!.disabled).toBe(true))
    await act(async () => {
      resolveCaps(
        Response.json({
          features: { deploymentPause: true, workloadRestartPreconditions: true, cronJobTriggerJobName: true },
        }),
      )
    })
    await vi.waitFor(() => expect(buttonByText('Restart')!.disabled).toBe(false))
    await act(async () => buttonByText('Restart')!.click())
    expect(legacyRestart).toHaveBeenCalledOnce()
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0)
  })

  it('D4 Restart opens dialog and surfaces positive controller facts and incomplete-fact notes', async () => {
    seedD4()
    stubFetch(({ url, body }) => {
      if (url.endsWith('/apps/Deployment/restart/preview')) {
        return Response.json(
          makePreview('apps/Deployment/restart', {
            summary: 'Restart Deployment prod/web.',
            warnings: [],
            facts: {
              gitops: {
                state: 'known',
                value: {
                  controllers: [{ group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'web-app', auto: true }],
                },
              },
              autoscaler: {
                state: 'incomplete',
                reason: 'user_forbidden',
              },
            },
          }),
        )
      }
      if (url.endsWith('/apps/Deployment/restart/execute')) {
        return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      }
      return Response.json({})
    })

    await render(
      <ActionsBarHarness
        resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
        data={DEPLOYMENT_DATA}
        onRestart={vi.fn()}
      />,
    )
    await act(async () => buttonByText('Restart')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Managed by Argo CD Application argocd/web-app (auto-sync on)')
      expect(document.body.textContent).toContain('Could not check autoscaler ownership (you may not list it).')
    })
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
  })

  it('Prevents duplicate rapid confirm clicks from surfacing a conflict error while one execute is pending', async () => {
    seedD4()
    let resolveExecute!: (response: Response) => void
    let sentExecutionId: unknown
    stubFetch(({ url, body }) => {
      if (url.endsWith('/apps/Deployment/scale/preview')) {
        return Response.json(makePreview('apps/Deployment/scale'))
      }
      if (url.endsWith('/apps/Deployment/scale/execute')) {
        sentExecutionId = body?.executionId
        return new Promise<Response>((resolve) => {
          resolveExecute = resolve
        })
      }
      return Response.json({})
    })

    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} />)
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

    // Dispatch two clicks in the same turn before React renders isExecuting: true.
    const applyBtn = buttonByText('Apply')!
    await act(async () => {
      applyBtn.click()
      applyBtn.click()
    })

    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)
    expect(document.body.textContent).not.toContain('still in progress')

    await act(async () => {
      resolveExecute(Response.json({ executionId: sentExecutionId, outcome: 'applied' }))
    })
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
  })

  it('Locks Confirm with recovery guidance when execute returns an unparseable 200 or mismatched executionId', async () => {
    seedD4()
    stubFetch(({ url }) => {
      if (url.endsWith('/apps/Deployment/scale/preview')) return Response.json(makePreview('apps/Deployment/scale'))
      if (url.endsWith('/apps/Deployment/scale/execute')) {
        return Response.json({ executionId: 'wrong-exec-id', outcome: 'applied' })
      }
      return Response.json({})
    })

    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} />)
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

    await act(async () => buttonByText('Apply')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Radar could not tell whether this took effect')
      expect(document.body.textContent).toContain('Inspect the current state in Kubernetes first, then reload this page and review the action again.')
      expect(buttonByText('Apply')!.disabled).toBe(true)
    })

    // Closing and reopening must keep the outcome lock and recovery guidance active, without "Preview failed".
    await act(async () => buttonByText('Cancel')!.click())
    await act(async () => buttonByText('Scale')!.click())
    expect(document.body.textContent).toContain('Radar could not tell whether this took effect')
    expect(document.body.textContent).toContain('Inspect the current state in Kubernetes first, then reload this page and review the action again.')
    expect(document.body.textContent).not.toContain('Preview failed')
    expect(buttonByText('Apply')!.disabled).toBe(true)
  })

  it('Clears executable preview and disables Confirm when target is replaced during execute (single and bulk)', async () => {
    seedD4()
    let previewCalls = 0
    stubFetch(({ url }) => {
      if (url.endsWith('/apps/Deployment/scale/preview')) {
        previewCalls += 1
        return Response.json(
          makePreview('apps/Deployment/scale', {
            target: { namespace: 'prod', name: 'web', uid: previewCalls === 1 ? 'uid-1' : 'uid-replaced', apiVersion: 'apps/v1' },
          }),
        )
      }
      if (url.endsWith('/apps/Deployment/scale/execute')) {
        return Response.json(
          { code: 'preview_mismatch', message: 'target changed', retry: 'reapprove', dispatch: 'not_dispatched' },
          { status: 409 },
        )
      }
      return Response.json({})
    })

    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} />)
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

    await act(async () => buttonByText('Apply')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Target changed')
      expect(document.body.textContent).toContain('Close and reselect')
      expect(buttonByText('Apply')!.disabled).toBe(true)
    })

    // Bulk: replacement UID during execute clears preview so bulk cannot apply to replacement
    calls.length = 0
    let bulkPreviewCount = 0
    stubFetch(({ url, body }) => {
      const name = (body?.target as { name?: string })?.name ?? 'unknown'
      if (url.endsWith('/apps/Deployment/scale/preview')) {
        bulkPreviewCount += 1
        const uid = name === 'worker' && bulkPreviewCount > 2 ? 'uid-worker-new' : `uid-${name}`
        return Response.json(
          makePreview('apps/Deployment/scale', {
            target: { namespace: 'prod', name, uid, apiVersion: 'apps/v1' },
          }),
        )
      }
      if (url.endsWith('/apps/Deployment/scale/execute')) {
        if (name === 'worker') {
          return Response.json(
            { code: 'preview_mismatch', message: 'target changed', retry: 'reapprove', dispatch: 'not_dispatched' },
            { status: 409 },
          )
        }
        return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      }
      return Response.json({})
    })

    await render(
      <BulkHarness
        open
        mode="scale"
        kindLabel="Deployment"
        actionId="apps/Deployment/scale"
        items={[
          { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'api', uid: 'uid-api' },
          { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'worker', uid: 'uid-worker' },
        ]}
        connectionId="conn-1"
        initialReplicas={4}
        commonCurrentReplicas={2}
        onClose={() => {}}
        onCompleted={() => {}}
      />,
    )
    await vi.waitFor(() => expect(buttonByText('Scale to 4')!.disabled).toBe(false))
    await act(async () => buttonByText('Scale to 4')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Close and reselect')
      expect(buttonByText('Scale to 4')!.disabled).toBe(true)
    })
  })

  it('Debounces rapid replica changes in BulkReviewedActionDialog while disabling Confirm until previews finish', async () => {
    vi.useFakeTimers()
    try {
      seedD4()
      stubFetch(({ url, body }) => {
        const name = (body?.target as { name?: string })?.name ?? 'unknown'
        if (url.endsWith('/apps/Deployment/scale/preview')) {
          return Response.json(
            makePreview('apps/Deployment/scale', {
              target: { namespace: 'prod', name, uid: `uid-${name}`, apiVersion: 'apps/v1' },
            }),
          )
        }
        return Response.json({})
      })

      await render(
        <BulkHarness
          open
          mode="scale"
          kindLabel="Deployment"
          actionId="apps/Deployment/scale"
          items={[
            { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'api', uid: 'uid-api' },
            { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'worker', uid: 'uid-worker' },
          ]}
          connectionId="conn-1"
          initialReplicas={2}
          commonCurrentReplicas={2}
          onClose={() => {}}
          onCompleted={() => {}}
        />,
      )
      await act(async () => { await Promise.resolve() })
      expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(2)

      // Rapidly step replicas 2 -> 3 -> 4 -> 5 without waiting for debounce
      const incBtn = document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!
      await act(async () => { incBtn.click() })
      await act(async () => { incBtn.click() })
      await act(async () => { incBtn.click() })

      // Still debouncing: no extra preview calls yet and Confirm stays disabled
      expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(2)
      expect(buttonByText('Scale to 5')!.disabled).toBe(true)

      await act(async () => { vi.advanceTimersByTime(260) })
      await act(async () => { await Promise.resolve() })

      const previews = calls.filter((c) => c.url.endsWith('/preview'))
      expect(previews).toHaveLength(4)
      expect(previews.slice(2).every((c) => (c.body?.parameters as { replicas?: number })?.replicas === 5)).toBe(true)
      expect(buttonByText('Scale to 5')!.disabled).toBe(false)
    } finally {
      vi.useRealTimers()
    }
  })

  it('Does not auto-execute a pending preview after the selected target changes or unmounts', async () => {
    let resolveFirstPreview!: (preview: ResourceActionPreviewResponse) => void
    const execute = vi.fn<ResourceActionClientAdapter['execute']>()
    const preview = vi.fn<ResourceActionClientAdapter['preview']>(
      () => new Promise<ResourceActionPreviewResponse>((resolve) => { resolveFirstPreview = resolve }),
    )
    const adapter: ResourceActionClientAdapter = {
      context: 'eks-staging',
      getConnectionId: () => 'conn-1',
      support: 'supported',
      supportsAction: () => true,
      getOutcomeError: () => null,
      preview,
      execute,
    }

    const otherDeployment = {
      apiVersion: 'apps/v1',
      kind: 'Deployment',
      metadata: { name: 'api', namespace: 'prod', uid: 'uid-2' },
      spec: { replicas: 2, paused: false },
      status: { readyReplicas: 2 },
    }

    await render(
      <ResourceActionsBar
        resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
        data={DEPLOYMENT_DATA}
        onPauseDeployment={vi.fn()}
        onResumeDeployment={vi.fn()}
        resourceActionAdapter={adapter}
      />,
    )

    await act(async () => buttonByText('Pause rollout')!.click())
    expect(preview).toHaveBeenCalledTimes(1)

    // Commit the new target synchronously (before passive useEffect invalidates seqRef),
    // then resolve the previous target's pending preview in the same turn.
    await act(async () => {
      flushSync(() => {
        root.render(
          <QueryClientProvider client={client}>
            <ResourceActionsBar
              resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'api' }}
              data={otherDeployment}
              onPauseDeployment={vi.fn()}
              onResumeDeployment={vi.fn()}
              resourceActionAdapter={adapter}
            />
          </QueryClientProvider>,
        )
      })
      resolveFirstPreview(
        makePreview('apps/Deployment/pause', {
          target: { namespace: 'prod', name: 'web', uid: 'uid-1', apiVersion: 'apps/v1' },
        }),
      )
      await Promise.resolve()
    })

    expect(execute).not.toHaveBeenCalled()

    // Unmounting while a clean auto-execute preview is pending also blocks execution.
    await act(async () => buttonByText('Pause rollout')!.click())
    expect(preview).toHaveBeenCalledTimes(2)
    await act(async () => {
      flushSync(() => {
        root.render(<QueryClientProvider client={client}><div /></QueryClientProvider>)
      })
      resolveFirstPreview(
        makePreview('apps/Deployment/pause', {
          target: { namespace: 'prod', name: 'api', uid: 'uid-2', apiVersion: 'apps/v1' },
        }),
      )
      await Promise.resolve()
    })
    expect(execute).not.toHaveBeenCalled()
  })

  it('Clears bulk loading state when preview dependencies change during execution', async () => {
    let resolveExecute!: (result: Awaited<ReturnType<ResourceActionClientAdapter['execute']>>) => void
    const onClose = vi.fn()
    const makeAdapter = (previewFn: ResourceActionClientAdapter['preview']): ResourceActionClientAdapter => ({
      context: 'eks-staging',
      getConnectionId: () => 'conn-1',
      support: 'supported',
      supportsAction: () => true,
      getOutcomeError: () => null,
      preview: previewFn,
      execute: () => new Promise((resolve) => { resolveExecute = resolve }),
    })

    const preview1: ResourceActionClientAdapter['preview'] = async ({ actionId, target }) =>
      makePreview(actionId, { target: { namespace: target.namespace, name: target.name, uid: 'uid-api', apiVersion: 'apps/v1' } })
    const preview2: ResourceActionClientAdapter['preview'] = async ({ actionId, target }) =>
      makePreview(actionId, { target: { namespace: target.namespace, name: target.name, uid: 'uid-api', apiVersion: 'apps/v1' } })

    const items = [{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'api', uid: 'uid-api' }]
    await render(
      <BulkReviewedActionDialog
        open
        mode="restart"
        kindLabel="Deployment"
        actionId="apps/Deployment/restart"
        items={items}
        connectionId="conn-1"
        adapter={makeAdapter(preview1)}
        onClose={onClose}
        onCompleted={() => {}}
      />,
    )
    await vi.waitFor(() => expect(buttonByText('Restart 1 workload')!.disabled).toBe(false))

    await act(async () => buttonByText('Restart 1 workload')!.click())
    expect(buttonByText('Restarting...')!.disabled).toBe(true)
    expect(buttonByText('Cancel')!.disabled).toBe(true)

    // Trigger a preview-effect re-run mid-execution (bumping seqRef).
    await render(
      <BulkReviewedActionDialog
        open
        mode="restart"
        kindLabel="Deployment"
        actionId="apps/Deployment/restart"
        items={items}
        connectionId="conn-1"
        adapter={makeAdapter(preview2)}
        onClose={onClose}
        onCompleted={() => {}}
      />,
    )

    await act(async () => {
      resolveExecute({ status: 'completed', response: { executionId: 'exec-1', outcome: 'applied' } })
    })

    await vi.waitFor(() => {
      expect(buttonByText('Cancel')!.disabled).toBe(false)
      expect(buttonByText('Restart 1 workload')!.disabled).toBe(true)
    })
    await act(async () => buttonByText('Cancel')!.click())
    expect(onClose).toHaveBeenCalledOnce()
  })

  it('Previews both workloads when the desired count changes after a partial scale failure', async () => {
    vi.useFakeTimers()
    try {
      seedD4()
      const onCompleted = vi.fn()
      stubFetch(({ url, body }) => {
        const name = (body?.target as { name?: string })?.name ?? 'unknown'
        const replicas = (body?.parameters as { replicas?: number })?.replicas ?? 4
        if (url.endsWith('/apps/Deployment/scale/preview')) {
          return Response.json(
            makePreview('apps/Deployment/scale', {
              target: { namespace: 'prod', name, uid: `uid-${name}`, apiVersion: 'apps/v1' },
              summary: `Scale ${name} to ${replicas}`,
              changes: [{
                object: { apiVersion: 'apps/v1', kind: 'Deployment', namespace: 'prod', name, uid: `uid-${name}` },
                changeType: 'update',
                deltas: [{ path: '/spec/replicas', before: 2, after: replicas }],
              }],
            }),
          )
        }
        if (url.endsWith('/apps/Deployment/scale/execute')) {
          if (name === 'worker' && replicas === 4) {
            return Response.json(
              { code: 'action_not_applicable', message: 'quota exceeded at 4 replicas', retry: 'none', dispatch: 'not_dispatched' },
              { status: 422 },
            )
          }
          return Response.json({ executionId: body?.executionId, outcome: 'applied' })
        }
        return Response.json({})
      })

      await render(
        <BulkHarness
          open
          mode="scale"
          kindLabel="Deployment"
          actionId="apps/Deployment/scale"
          items={[
            { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'api', uid: 'uid-api' },
            { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'worker', uid: 'uid-worker' },
          ]}
          connectionId="conn-1"
          initialReplicas={4}
          commonCurrentReplicas={2}
          onClose={() => {}}
          onCompleted={onCompleted}
        />,
      )
      await act(async () => { await Promise.resolve() })
      expect(buttonByText('Scale to 4')!.disabled).toBe(false)

      await act(async () => { buttonByText('Scale to 4')!.click() })
      await act(async () => { await Promise.resolve() })
      expect(document.body.textContent).toContain('Done')
      expect(document.body.textContent).toContain('quota exceeded at 4 replicas')
      expect(onCompleted).not.toHaveBeenCalled()

      // Set a new desired count for the whole selection.
      const decBtn = document.querySelector<HTMLButtonElement>('button[aria-label="Decrease replicas"]')!
      await act(async () => { decBtn.click() })
      await act(async () => { vi.advanceTimersByTime(260) })
      await act(async () => { await Promise.resolve() })

      // Both workloads are eligible for the new count, including the one scaled to 4.
      const previewsAt3 = calls.filter(
        (c) => c.url.endsWith('/preview') && (c.body?.parameters as { replicas?: number })?.replicas === 3,
      )
      expect(previewsAt3.map((c) => (c.body?.target as { name?: string })?.name)).toEqual(['api', 'worker'])
      expect(document.body.textContent).not.toContain('Done')
      expect(buttonByText('Scale to 3')!.disabled).toBe(false)

      await act(async () => { buttonByText('Scale to 3')!.click() })
      await act(async () => { await Promise.resolve() })

      const execsAt3 = calls.filter(
        (c) => c.url.endsWith('/execute') && (c.body?.parameters as { replicas?: number })?.replicas === 3,
      )
      expect(execsAt3.map((c) => (c.body?.target as { name?: string })?.name)).toEqual(['api', 'worker'])
      expect(onCompleted).toHaveBeenCalledOnce()
    } finally {
      vi.useRealTimers()
    }
  })

  it('Surfaces 409 connection_changed reload/reconnect guidance in single and low-risk dialogs without automatic preview or execute', async () => {
    seedD4()
    const reloadMessage = 'the active cluster connection changed since this view loaded; reload the page and try again'

    stubFetch(({ url }) => {
      if (url.endsWith('/apps/Deployment/scale/preview')) {
        return Response.json(makePreview('apps/Deployment/scale'))
      }
      if (url.endsWith('/apps/Deployment/scale/execute')) {
        return Response.json(
          { code: 'connection_changed', message: reloadMessage, retry: 'none', dispatch: 'not_dispatched' },
          { status: 409 },
        )
      }
      if (url.endsWith('/apps/Deployment/pause/preview') || url.endsWith('/apps/Deployment/restart/preview')) {
        return Response.json(
          { code: 'connection_changed', message: reloadMessage, retry: 'none', dispatch: 'not_dispatched' },
          { status: 409 },
        )
      }
      return Response.json({})
    })

    // 1. Scale execute directly returns 409 connection_changed -> shows reload/reconnect guidance, disables Confirm, zero automatic re-preview.
    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} />)
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

    observeConnectionStatus({ connectionId: 'conn-2' })
    await act(async () => buttonByText('Apply')!.click())

    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Cluster connection changed')
      expect(document.body.textContent).toContain(reloadMessage)
      expect(document.body.textContent).toContain('Reload required')
      expect(buttonByText('Apply')!.disabled).toBe(true)
    })
    expect(document.body.textContent).not.toContain('Radar could not tell whether this took effect')
    expect(calls.map((c) => c.url)).toEqual([
      '/api/resource-actions/apps/Deployment/scale/preview',
      '/api/resource-actions/apps/Deployment/scale/execute',
    ])
    expect(calls.every((c) => c.connectionId === 'conn-1')).toBe(true)

    // Stepping replicas after connection_changed must not fire any preview requests.
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Decrease replicas"]')!.click())
    expect(calls).toHaveLength(2)

    // 2. Low-risk Pause preview returns 409 connection_changed -> opens dialog with reload/reconnect guidance and zero execute calls.
    calls.length = 0
    await render(
      <ActionsBarHarness
        resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
        data={DEPLOYMENT_DATA}
        onPauseDeployment={vi.fn()}
        onResumeDeployment={vi.fn()}
      />,
    )
    await act(async () => buttonByText('Pause rollout')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Cluster connection changed')
      expect(document.body.textContent).toContain(reloadMessage)
      expect(document.body.textContent).toContain('Reload required')
      expect(buttonByText('Pause rollout')!.disabled).toBe(true)
    })
    expect(calls.map((c) => c.url)).toEqual(['/api/resource-actions/apps/Deployment/pause/preview'])

    // 3. 409 invalid_request is NOT treated as connection_changed.
    calls.length = 0
    stubFetch(() =>
      Response.json(
        { code: 'invalid_request', message: 'Parameter schema conflict.', retry: 'none', dispatch: 'not_dispatched' },
        { status: 409 },
      ),
    )
    await render(
      <ActionsBarHarness
        resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
        data={DEPLOYMENT_DATA}
        onRestart={vi.fn()}
      />,
    )
    await act(async () => buttonByText('Restart')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Parameter schema conflict.')
      expect(buttonByText('Restart')!.disabled).toBe(true)
    })
    expect(document.body.textContent).not.toContain('Cluster connection changed')
    expect(document.body.textContent).not.toContain('Reload required')
  })

  it.each([
    { stage: 'preview' as const, expectedPreviews: 2, expectedExecutes: 0 },
    { stage: 'execute' as const, expectedPreviews: 2, expectedExecutes: 2 },
  ])(
    'Issues zero follow-up previews when stepping or editing replicas after bulk $stage connection_changed',
    async ({ stage, expectedPreviews, expectedExecutes }) => {
      vi.useFakeTimers()
      try {
        seedD4()
        stubFetch(({ url, body }) => {
          const name = (body?.target as { name?: string })?.name ?? 'unknown'
          if (url.endsWith('/apps/Deployment/scale/preview')) {
            if (stage === 'preview') {
              return Response.json(
                { code: 'connection_changed', message: 'The active cluster connection changed.', retry: 'none', dispatch: 'not_dispatched' },
                { status: 409 },
              )
            }
            return Response.json(
              makePreview('apps/Deployment/scale', {
                target: { namespace: 'prod', name, uid: `uid-${name}`, apiVersion: 'apps/v1' },
              }),
            )
          }
          if (url.endsWith('/apps/Deployment/scale/execute')) {
            return Response.json(
              { code: 'connection_changed', message: 'The active cluster connection changed.', retry: 'none', dispatch: 'not_dispatched' },
              { status: 409 },
            )
          }
          return Response.json({})
        })

        await render(
          <BulkHarness
            open
            mode="scale"
            kindLabel="Deployment"
            actionId="apps/Deployment/scale"
            items={[
              { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'api', uid: 'uid-api' },
              { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'worker', uid: 'uid-worker' },
            ]}
            connectionId="conn-1"
            initialReplicas={4}
            commonCurrentReplicas={2}
            onClose={() => {}}
            onCompleted={() => {}}
          />,
        )
        await act(async () => { await Promise.resolve() })

        if (stage === 'execute') {
          expect(buttonByText('Scale to 4')!.disabled).toBe(false)
          await act(async () => { buttonByText('Scale to 4')!.click() })
          await act(async () => { await Promise.resolve() })
        }

        expect(document.body.textContent).toContain('Cluster connection changed')
        expect(document.body.textContent).toContain('Reload or reconnect this view before trying again.')
        expect(document.body.textContent).toContain('Reload required')
        expect(buttonByText('Scale to 4')!.disabled).toBe(true)
        expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(expectedPreviews)
        expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(expectedExecutes)

        // Stepping replicas past debounce must issue zero follow-up previews and keep Confirm disabled.
        const incBtn = document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!
        await act(async () => { incBtn.click() })
        await act(async () => { vi.advanceTimersByTime(260) })
        await act(async () => { await Promise.resolve() })

        expect(buttonByText('Scale to 5')!.disabled).toBe(true)
        expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(expectedPreviews)
        expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(expectedExecutes)

        // Editing the replica input directly past debounce must also issue zero previews.
        const input = document.querySelector<HTMLInputElement>('input[aria-label="Replicas"]')!
        const setInputValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
        await act(async () => {
          setInputValue.call(input, '7')
          input.dispatchEvent(new Event('input', { bubbles: true }))
        })
        await act(async () => { vi.advanceTimersByTime(260) })
        await act(async () => { await Promise.resolve() })

        expect(input.value).toBe('7')
        expect(buttonByText('Scale to 7')!.disabled).toBe(true)
        expect(document.body.textContent).toContain('Cluster connection changed')
        expect(document.body.textContent).toContain('Reload required')
        expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(expectedPreviews)
        expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(expectedExecutes)
      } finally {
        vi.useRealTimers()
      }
    },
  )

  it('Handles direct 409 target_replaced/none in single and bulk dialogs without automatically previewing the replacement', async () => {
    seedD4()
    stubFetch(({ url }) => {
      if (url.endsWith('/apps/Deployment/scale/preview')) {
        return Response.json(makePreview('apps/Deployment/scale'))
      }
      if (url.endsWith('/apps/Deployment/scale/execute')) {
        return Response.json(
          { code: 'target_replaced', message: 'Deployment prod/web was replaced.', retry: 'none', dispatch: 'not_dispatched' },
          { status: 409 },
        )
      }
      return Response.json({})
    })

    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} />)
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

    await act(async () => buttonByText('Apply')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Target changed')
      expect(document.body.textContent).toContain('Deployment prod/web was replaced. Close and reselect it before trying again.')
      expect(document.body.textContent).toContain('Reselection required')
      expect(buttonByText('Apply')!.disabled).toBe(true)
    })
    expect(document.body.textContent).not.toContain('Close and reselect this object')
    expect(calls.map((c) => c.url)).toEqual([
      '/api/resource-actions/apps/Deployment/scale/preview',
      '/api/resource-actions/apps/Deployment/scale/execute',
    ])

    // Bulk: direct 409 target_replaced/none on one item never re-previews that replacement, even when replicas change later.
    vi.useFakeTimers()
    try {
      calls.length = 0
      stubFetch(({ url, body }) => {
        const name = (body?.target as { name?: string })?.name ?? 'unknown'
        if (url.endsWith('/apps/Deployment/scale/preview')) {
          return Response.json(
            makePreview('apps/Deployment/scale', {
              target: { namespace: 'prod', name, uid: `uid-${name}`, apiVersion: 'apps/v1' },
            }),
          )
        }
        if (url.endsWith('/apps/Deployment/scale/execute')) {
          if (name === 'worker') {
            return Response.json(
              { code: 'target_replaced', message: 'Deployment prod/worker was replaced.', retry: 'none', dispatch: 'not_dispatched' },
              { status: 409 },
            )
          }
          return Response.json({ executionId: body?.executionId, outcome: 'applied' })
        }
        return Response.json({})
      })

      await render(
        <BulkHarness
          open
          mode="scale"
          kindLabel="Deployment"
          actionId="apps/Deployment/scale"
          items={[
            { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'api', uid: 'uid-api' },
            { kind: 'deployments', group: 'apps', namespace: 'prod', name: 'worker', uid: 'uid-worker' },
          ]}
          connectionId="conn-1"
          initialReplicas={4}
          commonCurrentReplicas={2}
          onClose={() => {}}
          onCompleted={() => {}}
        />,
      )
      await act(async () => { await Promise.resolve() })
      expect(buttonByText('Scale to 4')!.disabled).toBe(false)

      await act(async () => { buttonByText('Scale to 4')!.click() })
      await act(async () => { await Promise.resolve() })
      // All remaining targets are replaced -> keep close/reselect and disable Confirm.
      expect(document.body.textContent).toContain('Target changed')
      expect(document.body.textContent).toContain('Close and reselect it before trying again.')
      expect(document.body.textContent).toContain('Reselection required')
      expect(buttonByText('Scale to 4')!.disabled).toBe(true)
      expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(2)
      expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(2)

      // Stepping replicas creates a mixed selection: api is executable at 3, worker stays replaced.
      const decBtn = document.querySelector<HTMLButtonElement>('button[aria-label="Decrease replicas"]')!
      await act(async () => { decBtn.click() })
      await act(async () => { vi.advanceTimersByTime(260) })
      await act(async () => { await Promise.resolve() })

      const previewsAt3 = calls.filter(
        (c) => c.url.endsWith('/preview') && (c.body?.parameters as { replicas?: number })?.replicas === 3,
      )
      expect(previewsAt3.map((c) => (c.body?.target as { name?: string })?.name)).toEqual(['api'])
      expect(document.body.textContent).toContain('Some targets changed')
      expect(document.body.textContent).toContain(
        '1 selected workload was replaced and will be skipped. Only the remaining 1 workload can run.',
      )
      expect(document.body.textContent).toContain('Deployment prod/worker was replaced. Close and reselect it before trying again.')
      expect(buttonByText('Scale to 3')!.disabled).toBe(false)

      // Confirming in the mixed state executes only the remaining executable target, then returns to all-replaced guidance.
      await act(async () => { buttonByText('Scale to 3')!.click() })
      await act(async () => { await Promise.resolve() })
      const execsAt3 = calls.filter(
        (c) => c.url.endsWith('/execute') && (c.body?.parameters as { replicas?: number })?.replicas === 3,
      )
      expect(execsAt3.map((c) => (c.body?.target as { name?: string })?.name)).toEqual(['api'])
      expect(document.body.textContent).toContain('Target changed')
      expect(document.body.textContent).toContain('Reselection required')
      expect(buttonByText('Scale to 3')!.disabled).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  })

  it('Handles open-enum warning severity, real 422 applicability refusals, and unknown write dispatch values safely in the UI', async () => {
    seedD4()

    // 1. Low-risk Pause with an unknown warning severity displays the warning, requires explicit review (no auto-execute), and executes on explicit Confirm.
    stubFetch(({ url, body }) => {
      if (url.endsWith('/apps/Deployment/pause/preview')) {
        return Response.json(
          makePreview('apps/Deployment/pause', {
            summary: 'Pause rollout for Deployment prod/web.',
            warnings: [{ code: 'future_guard', severity: 'critical', message: 'Future policy requires operator confirmation.' }],
          }),
        )
      }
      if (url.endsWith('/apps/Deployment/pause/execute')) {
        return Response.json({ executionId: body?.executionId, outcome: 'applied' })
      }
      return Response.json({})
    })

    await render(
      <ActionsBarHarness
        resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
        data={DEPLOYMENT_DATA}
        onPauseDeployment={vi.fn()}
        onResumeDeployment={vi.fn()}
      />,
    )
    await act(async () => buttonByText('Pause rollout')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Future policy requires operator confirmation.')
      expect(buttonByText('Pause rollout')!.disabled).toBe(false)
    })
    expect(calls.map((c) => c.url)).toEqual(['/api/resource-actions/apps/Deployment/pause/preview'])

    await act(async () => buttonByText('Pause rollout')!.click())
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(calls.map((c) => c.url)).toEqual([
      '/api/resource-actions/apps/Deployment/pause/preview',
      '/api/resource-actions/apps/Deployment/pause/execute',
    ])

    // 2. Real server 422 action_not_applicable on preview still prevents the action and disables Confirm.
    calls.length = 0
    stubFetch(({ url }) => {
      if (url.endsWith('/apps/Deployment/pause/preview')) {
        return Response.json(
          { code: 'action_not_applicable', message: 'Deployment is terminating.', retry: 'none', dispatch: 'not_dispatched' },
          { status: 422 },
        )
      }
      return Response.json({})
    })
    await act(async () => buttonByText('Pause rollout')!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Deployment is terminating.')
      expect(buttonByText('Pause rollout')!.disabled).toBe(true)
    })
    expect(calls.map((c) => c.url)).toEqual(['/api/resource-actions/apps/Deployment/pause/preview'])
    await act(async () => buttonByText('Cancel')!.click())

    // 3. Unknown write dispatch value on HTTP 409 execute (even with retry: reapprove) locks Confirm as uncertain with zero retries.
    calls.length = 0
    stubFetch(({ url }) => {
      if (url.endsWith('/apps/Deployment/scale/preview')) return Response.json(makePreview('apps/Deployment/scale'))
      if (url.endsWith('/apps/Deployment/scale/execute')) {
        return Response.json(
          { code: 'future_ambiguous', message: 'Write status could not be confirmed.', retry: 'reapprove', dispatch: 'partially_applied' },
          { status: 409 },
        )
      }
      return Response.json({})
    })
    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} />)
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

    await act(async () => buttonByText('Apply')!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Radar could not tell whether this took effect')
      expect(document.body.textContent).toContain('Inspect the current state in Kubernetes first, then reload this page and review the action again.')
      expect(buttonByText('Apply')!.disabled).toBe(true)
    })
    expect(calls.map((c) => c.url)).toEqual([
      '/api/resource-actions/apps/Deployment/scale/preview',
      '/api/resource-actions/apps/Deployment/scale/execute',
    ])

    // Reopening keeps Confirm locked.
    await act(async () => buttonByText('Cancel')!.click())
    await act(async () => buttonByText('Scale')!.click())
    expect(document.body.textContent).toContain('Radar could not tell whether this took effect')
    expect(buttonByText('Apply')!.disabled).toBe(true)
  })

  const deploymentWith = (overrides: { name?: string; uid?: string; replicas?: number }) => {
    const replicas = overrides.replicas ?? DEPLOYMENT_DATA.spec.replicas
    return {
      ...DEPLOYMENT_DATA,
      metadata: {
        ...DEPLOYMENT_DATA.metadata,
        ...(overrides.name !== undefined ? { name: overrides.name } : {}),
        ...(overrides.uid !== undefined ? { uid: overrides.uid } : {}),
      },
      spec: { ...DEPLOYMENT_DATA.spec, replicas },
      status: { readyReplicas: replicas },
    }
  }

  const targetReplacedResponse = (name = 'web') =>
    Response.json(
      { code: 'target_replaced', message: `Deployment prod/${name} was replaced.`, retry: 'none', dispatch: 'not_dispatched' },
      { status: 409 },
    )

  it.each(['late', 'early'] as const)(
    'Retains target_replaced execute guidance across same-target UID refetch (%s order) with zero follow-up previews/executes and closes on target switch',
    async (order) => {
      seedD4()
      let replaced = false
      let resolveExecute!: (response: Response) => void
      const replacedDeployment = deploymentWith({ uid: 'uid-2', replicas: 5 })
      const otherDeployment = deploymentWith({ name: 'api', uid: 'uid-api', replicas: 1 })

      stubFetch(({ url }) => {
        if (url === '/api/resources/deployments/prod/web') {
          return Response.json(replaced ? replacedDeployment : DEPLOYMENT_DATA)
        }
        if (url === '/api/resources/deployments/prod/api') {
          return Response.json(otherDeployment)
        }
        if (url.endsWith('/apps/Deployment/scale/preview')) {
          return Response.json(makePreview('apps/Deployment/scale'))
        }
        if (url.endsWith('/apps/Deployment/scale/execute')) {
          if (order === 'early') {
            return new Promise<Response>((resolve) => { resolveExecute = resolve })
          }
          return targetReplacedResponse()
        }
        return Response.json({})
      })

      await render(<QueryBackedWorkloadHarness namespace="prod" name="web" />)
      await vi.waitFor(() => expect(buttonByText('Scale')).toBeDefined())

      await act(async () => buttonByText('Scale')!.click())
      await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
      await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

      await act(async () => buttonByText('Apply')!.click())

      if (order === 'late') {
        await vi.waitFor(() => {
          expect(document.body.textContent).toContain('Target changed')
          expect(document.body.textContent).toContain('Deployment prod/web was replaced. Close and reselect it before trying again.')
          expect(buttonByText('Apply')!.disabled).toBe(true)
        })
        replaced = true
        await act(async () => {
          await client.invalidateQueries({ queryKey: ['resource', 'deployments', 'prod', 'web'] })
        })
        await vi.waitFor(() => expect(document.body.textContent).toContain('Current: 5 replicas'))
      } else {
        await vi.waitFor(() => expect(buttonByText('Scaling...')!.disabled).toBe(true))
        replaced = true
        await act(async () => {
          await client.invalidateQueries({ queryKey: ['resource', 'deployments', 'prod', 'web'] })
        })
        await vi.waitFor(() => expect(document.body.textContent).toContain('Current: 5 replicas'))
        await act(async () => {
          resolveExecute(targetReplacedResponse())
        })
      }

      await vi.waitFor(() => {
        expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
        expect(document.body.textContent).toContain('Target changed')
        expect(document.body.textContent).toContain('Deployment prod/web was replaced. Close and reselect it before trying again.')
        expect(document.body.textContent).toContain('Reselection required')
        expect(buttonByText('Apply')!.disabled).toBe(true)
      })

      // Stepping replicas after replacement refusal must send zero previews or executes.
      await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(buttonByText('Apply')!.disabled).toBe(true)
      expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(1)
      expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)

      // Switching to a different target must immediately close the terminal dialog without retention.
      await render(<QueryBackedWorkloadHarness namespace="prod" name="api" />)
      await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
      expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(1)
      expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)
    },
  )

  it('Retains target_replaced across same-locator UID change in ResourceActionsBar without crossing targets, connections, or stale previews', async () => {
    seedD4()
    let deferExecute = true
    let resolveExecute!: (response: Response) => void
    stubFetch(({ url }) => {
      if (url.endsWith('/apps/Deployment/pause/preview')) {
        return Response.json(makePreview('apps/Deployment/pause', { summary: 'Pause rollout for Deployment prod/web.' }))
      }
      if (url.endsWith('/apps/Deployment/pause/execute')) {
        if (deferExecute) {
          return new Promise<Response>((resolve) => { resolveExecute = resolve })
        }
        return targetReplacedResponse()
      }
      if (url.endsWith('/apps/Deployment/scale/preview')) {
        return Response.json(makePreview('apps/Deployment/scale'))
      }
      return Response.json({})
    })

    const onPauseDeployment = vi.fn()
    const onResumeDeployment = vi.fn()
    const renderPauseBar = (name: string, data: typeof DEPLOYMENT_DATA) =>
      render(
        <ActionsBarHarness
          resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name }}
          data={data}
          onPauseDeployment={onPauseDeployment}
          onResumeDeployment={onResumeDeployment}
        />,
      )

    const replacedDeployment = deploymentWith({ uid: 'uid-2' })
    const thirdDeployment = deploymentWith({ uid: 'uid-3' })
    const otherDeployment = deploymentWith({ name: 'api', uid: 'uid-api' })

    // Clean autoExecuteIfClean Pause enters execute, rerenders new UID before refusal settles, then rerenders again after refusal.
    await renderPauseBar('web', DEPLOYMENT_DATA)
    await act(async () => buttonByText('Pause rollout')!.click())
    await vi.waitFor(() => expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1))

    await renderPauseBar('web', replacedDeployment)
    await act(async () => { resolveExecute(targetReplacedResponse()) })

    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Target changed')
      expect(document.body.textContent).toContain('Deployment prod/web was replaced. Close and reselect it before trying again.')
      expect(document.body.textContent).toContain('Reselection required')
      expect(buttonByText('Pause rollout')!.disabled).toBe(true)
    })

    // Another UID change on the same locator and connection keeps the terminal guidance open.
    await renderPauseBar('web', thirdDeployment)
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
    expect(document.body.textContent).toContain('Target changed')
    expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(1)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)

    // Navigating to a different resource closes the retained dialog immediately.
    await renderPauseBar('api', otherDeployment)
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(1)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)

    // Switching cluster connection closes a retained target_replaced dialog even at the same locator.
    deferExecute = false
    await renderPauseBar('web', DEPLOYMENT_DATA)
    await act(async () => buttonByText('Pause rollout')!.click())
    await vi.waitFor(() => expect(document.body.textContent).toContain('Target changed'))
    observeConnectionStatus({ connectionId: 'conn-2' })
    await renderPauseBar('web', replacedDeployment)
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))

    // Non-terminal active preview still closes immediately on same-locator UID change (no stale preview carried over).
    calls.length = 0
    await render(<WorkloadHarness kind="deployments" data={DEPLOYMENT_DATA} />)
    await act(async () => buttonByText('Scale')!.click())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(buttonByText('Apply')!.disabled).toBe(false))

    await render(<WorkloadHarness kind="deployments" data={replacedDeployment} />)
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
  })
})
