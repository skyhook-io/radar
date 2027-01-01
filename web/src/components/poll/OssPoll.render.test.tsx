// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { getApiBase } from '../../api/config'
import { OssPoll } from './OssPoll'
import { CURRENT_ROUND, POLL_COPY } from './pollDefinition'
import { readPollState, writePollState } from './pollStorage'

const recordPollShown = vi.hoisted(() => vi.fn())
const submitPoll = vi.hoisted(() => vi.fn<(body: { answers: Record<string, unknown> }) => Promise<object>>(async () => ({})))
vi.mock('../../api/client', () => ({ useCapabilities: () => ({ data: { deployment: { mode: 'local' } } }) }))
vi.mock('../../api/usage-data', () => ({ recordUsageEvent: vi.fn() }))
vi.mock('../cloudHints/cloudHints', () => ({ useCloudHintsEnabled: () => false }))
vi.mock('./pollCloud', () => ({ openCloudFromPoll: vi.fn() }))
vi.mock('../../api/poll', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/poll')>()),
  recordPollShown,
  submitPoll,
  usePollStatus: () => ({ data: { eligible: true, round: CURRENT_ROUND.id, mode: 'local', contactAllowed: true } }),
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let visibility: DocumentVisibilityState
let root: Root
let host: HTMLElement

const setVisibility = (next: DocumentVisibilityState) =>
  act(async () => {
    visibility = next
    document.dispatchEvent(new Event('visibilitychange'))
  })
const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
const cardShown = () => document.body.textContent?.includes(POLL_COPY.cardTitle) ?? false

beforeEach(async () => {
  vi.useFakeTimers({ now: Date.parse(CURRENT_ROUND.endsAt) - 30 * 24 * 60 * 60 * 1000 })
  vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility)
  recordPollShown.mockClear()
  localStorage.clear()
  writePollState(localStorage, getApiBase(), { activeDays: 9 })
  visibility = 'hidden'
  host = document.body.appendChild(document.createElement('div'))
  root = createRoot(host)
  await act(async () => root.render(<MemoryRouter><OssPoll /></MemoryRouter>))
})

afterEach(async () => {
  await act(async () => root.unmount())
  host.remove()
  vi.restoreAllMocks()
  vi.useRealTimers()
})

// In this order: a card that shows marks its nudge as seen for the whole load.
describe('the poll card in a background tab', () => {
  it('stays away when another tab showed the poll meanwhile', async () => {
    await wait(120_000)
    writePollState(localStorage, getApiBase(), { activeDays: 9, lastShownAt: Date.now() })
    await setVisibility('visible')
    await wait(1_000)
    expect(cardShown()).toBe(false)
    expect(recordPollShown).not.toHaveBeenCalled()
  })

  it('waits for the tab to come into view, then counts one showing', async () => {
    await wait(120_000)
    expect(cardShown()).toBe(false)
    expect(recordPollShown).not.toHaveBeenCalled()
    expect(readPollState(localStorage, getApiBase())?.lastShownAt).toBeUndefined()

    await setVisibility('visible')
    await wait(1_000)
    expect(cardShown()).toBe(true)
    expect(recordPollShown).toHaveBeenCalledTimes(1)

    await setVisibility('hidden')
    await setVisibility('visible')
    expect(recordPollShown).toHaveBeenCalledTimes(1)
  })
})

describe('answers sent while moving through the poll', () => {
  const button = (label: string) =>
    [...document.querySelectorAll('button')].find((b) => b.textContent?.trim() === label && !b.closest('[inert]'))!
  const click = (el: HTMLElement) => act(async () => { el.click() })
  const pick = (question: string, index: number) =>
    click(document.querySelectorAll<HTMLInputElement>(`input[name="${question}"]`)[index])
  const lastSent = () => submitPoll.mock.lastCall![0].answers

  it('leaves out a screen the person backed out of, until they press Next on it', async () => {
    submitPoll.mockClear()
    await wait(120_000)
    await setVisibility('visible')
    await wait(1_000)
    await click(button(POLL_COPY.cardAccept))
    await wait(500)

    await pick('q1', 0)
    await click(button(POLL_COPY.next))
    expect(Object.keys(lastSent())).toEqual(['q1'])

    await pick('role', 0)
    await click(button(POLL_COPY.back))
    await pick('q1', 1)
    await click(button(POLL_COPY.next))
    expect(submitPoll).toHaveBeenCalledTimes(2)
    expect(Object.keys(lastSent())).toEqual(['q1'])

    // The answer is still there, and goes out once they move past it.
    await click(button(POLL_COPY.next))
    expect(Object.keys(lastSent())).toEqual(['q1', 'role'])

    // Changed, then left with Back: what they last confirmed stands.
    const confirmed = lastSent().role
    await click(button(POLL_COPY.back))
    await pick('role', 1)
    await click(button(POLL_COPY.back))
    await pick('q1', 2)
    await click(button(POLL_COPY.next))
    expect(lastSent().role).toEqual(confirmed)
  })
})
