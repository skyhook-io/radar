// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourceActionsBar } from './ResourceActionsBar'
import { getJobSuspendActionState } from './JobSuspendAction'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

function makeJob(overrides: Record<string, any> = {}) {
  return {
    apiVersion: 'batch/v1',
    kind: 'Job',
    metadata: {
      name: 'nightly-etl',
      namespace: 'batch-ns',
      uid: 'job-uid-1',
      ...overrides.metadata,
    },
    spec: {
      suspend: false,
      ...overrides.spec,
    },
    status: {
      active: 2,
      ...overrides.status,
    },
  }
}

describe('getJobSuspendActionState', () => {
  it('classifies running, suspended, managed, terminal, and terminating Jobs', () => {
    expect(getJobSuspendActionState(makeJob())).toEqual({ state: 'suspend', activePods: 2 })
    expect(getJobSuspendActionState(makeJob({ spec: { suspend: true } }))).toEqual({ state: 'resume', activePods: 2 })
    expect(getJobSuspendActionState(makeJob({ metadata: { labels: { 'kueue.x-k8s.io/queue-name': 'gpu' } } }))).toMatchObject({
      state: 'managed',
      suspended: false,
    })
    expect(getJobSuspendActionState(makeJob(), true)).toMatchObject({ state: 'managed', suspended: false })
    expect(getJobSuspendActionState(makeJob({
      metadata: {
        ownerReferences: [{ apiVersion: 'jobset.x-k8s.io/v1alpha2', kind: 'JobSet', name: 'train', uid: 'js-1', controller: true }],
      },
    }))).toEqual({
      state: 'managed',
      suspended: false,
      reason: 'Managed by JobSet train — suspend or resume the JobSet instead.',
    })
    // CronJob-owned, forged-label, and foreign-group Jobs remain directly controllable.
    expect(getJobSuspendActionState(makeJob({
      metadata: {
        ownerReferences: [{ apiVersion: 'batch/v1', kind: 'CronJob', name: 'nightly', uid: 'cj-1', controller: true }],
      },
    }))).toEqual({ state: 'suspend', activePods: 2 })
    expect(getJobSuspendActionState(makeJob({
      metadata: {
        labels: { 'jobset.sigs.k8s.io/jobset-name': 'train' },
        ownerReferences: [{ apiVersion: 'jobset.example.com/v1', kind: 'JobSet', name: 'train', uid: 'js-1', controller: true }],
      },
    }))).toEqual({ state: 'suspend', activePods: 2 })
    expect(getJobSuspendActionState(makeJob({ status: { completionTime: '2026-11-28T10:00:00Z' } }))).toEqual({ state: 'none' })
    expect(getJobSuspendActionState(makeJob({ status: { conditions: [{ type: 'Failed', status: 'True' }] } }))).toEqual({ state: 'none' })
    expect(getJobSuspendActionState(makeJob({ metadata: { deletionTimestamp: '2026-11-28T10:00:00Z' } }))).toEqual({ state: 'none' })
  })
})

describe('JobSuspendAction in ResourceActionsBar', () => {
  let host: HTMLDivElement | null = null
  let root: ReturnType<typeof createRoot> | null = null

  afterEach(() => {
    if (root) {
      act(() => root!.unmount())
      root = null
    }
    if (host) {
      host.remove()
      host = null
    }
    document.body.innerHTML = ''
  })

  function mount(element: React.ReactElement) {
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    act(() => root!.render(element))
    return host
  }

  const openDialog = () => document.querySelector('[role="dialog"]:not([inert] *)')

  it('opens a confirmation dialog explaining active Pods terminate and submits UID on confirm', async () => {
    let resolveSuspend!: () => void
    const onSuspendJob = vi.fn(() => new Promise<void>((resolve) => { resolveSuspend = resolve }))
    mount(
      <ResourceActionsBar
        resource={{ kind: 'jobs', group: 'batch', namespace: 'batch-ns', name: 'nightly-etl' }}
        data={makeJob()}
        onSuspendJob={onSuspendJob}
        onResumeJob={vi.fn()}
      />,
    )

    const trigger = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Suspend'))
    expect(trigger).toBeTruthy()
    act(() => { trigger!.click() })

    const dialogText = openDialog()?.textContent ?? ''
    expect(dialogText).toContain('Suspend Job')
    expect(dialogText).toContain('terminates its 2 active Pods')
    expect(dialogText).toContain('In-progress work in those Pods may be lost.')
    expect(dialogText.toLowerCase()).not.toContain('immediately')

    const confirmBtn = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Suspend Job')
    expect(confirmBtn).toBeTruthy()
    act(() => { confirmBtn!.click() })

    expect(onSuspendJob).toHaveBeenCalledWith({ namespace: 'batch-ns', name: 'nightly-etl', uid: 'job-uid-1' })
    // Dialog stays open and disables confirm while in flight.
    expect(openDialog()).not.toBeNull()
    expect(confirmBtn!.disabled).toBe(true)

    await act(async () => { resolveSuspend() })
    // Immediately becomes inert/closed to the user, then finishes unmounting after exit transition.
    expect(openDialog()).toBeNull()
    await vi.waitFor(() => {
      expect(document.querySelector('[role="dialog"]')).toBeNull()
    })
    expect(document.body.textContent).not.toContain('In-progress work in those Pods may be lost.')
  })

  it('omits the in-progress-work warning when the Job has no active Pods', () => {
    mount(
      <ResourceActionsBar
        resource={{ kind: 'jobs', group: 'batch', namespace: 'batch-ns', name: 'nightly-etl' }}
        data={makeJob({ status: { active: 0 } })}
        onSuspendJob={vi.fn()}
        onResumeJob={vi.fn()}
      />,
    )

    const trigger = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Suspend'))
    act(() => { trigger!.click() })

    const dialogText = openDialog()?.textContent ?? ''
    expect(dialogText).toContain('Suspending this Job terminates any active Pods')
    expect(dialogText).not.toContain('In-progress work')
    expect(dialogText.toLowerCase()).not.toContain('immediately')
  })

  it('keeps the Suspend dialog open with a comprehensible refusal when declined', async () => {
    const onSuspendJob = vi.fn().mockRejectedValue(
      new Error('This Job is managed by Kueue, which controls its suspension state. Manage it through Kueue instead.'),
    )
    mount(
      <ResourceActionsBar
        resource={{ kind: 'jobs', group: 'batch', namespace: 'batch-ns', name: 'nightly-etl' }}
        data={makeJob()}
        onSuspendJob={onSuspendJob}
        onResumeJob={vi.fn()}
      />,
    )

    const trigger = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Suspend'))
    act(() => { trigger!.click() })

    const confirmBtn = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Suspend Job')
    await act(async () => { confirmBtn!.click() })

    expect(openDialog()?.textContent).toContain('Could not suspend Job')
    expect(openDialog()?.textContent).toContain('managed by Kueue')
  })

  it('resumes a suspended Job with in-flight feedback and recovers cleanly on error', async () => {
    let resolveResume!: () => void
    const onResumeJob = vi.fn()
      .mockImplementationOnce(() => new Promise<void>((resolve) => { resolveResume = resolve }))
      .mockRejectedValueOnce(new Error('This Job is managed by Kueue'))
    mount(
      <ResourceActionsBar
        resource={{ kind: 'jobs', group: 'batch', namespace: 'batch-ns', name: 'nightly-etl' }}
        data={makeJob({ spec: { suspend: true }, status: { active: 0 } })}
        onSuspendJob={vi.fn()}
        onResumeJob={onResumeJob}
      />,
    )

    const resumeBtn = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Resume'))
    expect(resumeBtn).toBeTruthy()
    act(() => { resumeBtn!.click() })

    expect(onResumeJob).toHaveBeenCalledWith({ namespace: 'batch-ns', name: 'nightly-etl', uid: 'job-uid-1' })
    expect(resumeBtn!.disabled).toBe(true)
    expect(resumeBtn!.textContent).toContain('Resuming')

    await act(async () => { resolveResume() })
    expect(resumeBtn!.disabled).toBe(false)

    // Rejection is reported by the host mutation handler without leaving the button stuck or leaking an unhandled rejection.
    const unhandled = vi.fn()
    process.on('unhandledRejection', unhandled)
    await act(async () => { resumeBtn!.click() })
    await new Promise((resolve) => setTimeout(resolve, 10))
    process.off('unhandledRejection', unhandled)
    expect(unhandled).not.toHaveBeenCalled()
    expect(resumeBtn!.disabled).toBe(false)
    expect(resumeBtn!.textContent).toContain('Resume')
  })

  it('renders disabled affordance for Kueue-managed Jobs and omits action when callbacks are withheld', () => {
    mount(
      <ResourceActionsBar
        resource={{ kind: 'jobs', group: 'batch', namespace: 'batch-ns', name: 'nightly-etl' }}
        data={makeJob({ metadata: { labels: { 'kueue.x-k8s.io/queue-name': 'gpu' } } })}
        onSuspendJob={vi.fn()}
        onResumeJob={vi.fn()}
      />,
    )
    const managedBtn = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Suspend'))
    expect(managedBtn).toBeTruthy()
    expect(managedBtn!.disabled).toBe(true)

    act(() => root!.render(
      <ResourceActionsBar
        resource={{ kind: 'jobs', group: 'batch', namespace: 'batch-ns', name: 'nightly-etl' }}
        data={makeJob()}
      />,
    ))
    const hiddenBtn = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Suspend'))
    expect(hiddenBtn).toBeUndefined()
  })
})
