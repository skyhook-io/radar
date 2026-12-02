// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  OPEN_CLOUD_FUNNEL_EVENT,
  dismissCloudHint,
  isCloudHintDismissed,
  isCloudHintEntry,
  readOpenRequest,
  withCloudHintEntry,
} from './cloudHints'
import { clearHintMemory } from './hintStorage'

beforeEach(() => {
  window.localStorage.clear()
  clearHintMemory()
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('open request', () => {
  it('accepts a known entry and its subject', () => {
    const event = new CustomEvent(OPEN_CLOUD_FUNNEL_EVENT, {
      detail: { entry: 'share', subject: { intent: 'share', kind: 'Pod', name: 'api-1', namespace: 'shop', context: 'prod' } },
    })
    expect(readOpenRequest(event)).toEqual({
      entry: 'share',
      subject: { intent: 'share', kind: 'Pod', name: 'api-1', namespace: 'shop', context: 'prod' },
      view: 'pitch',
    })
  })

  it('drops a forged entry, and a subject that arrives without a valid entry', () => {
    const forged = new CustomEvent(OPEN_CLOUD_FUNNEL_EVENT, {
      detail: { entry: '"><script>', subject: { kind: 'Pod', name: 'x' } },
    })
    expect(readOpenRequest(forged)).toEqual({ entry: null, subject: null, view: 'pitch' })
  })

  it('drops a malformed subject but keeps the entry', () => {
    const event = new CustomEvent(OPEN_CLOUD_FUNNEL_EVENT, { detail: { entry: 'share', subject: { kind: 3 } } })
    expect(readOpenRequest(event)).toEqual({ entry: 'share', subject: null, view: 'pitch' })
  })

  it('drops a subject that names no cluster, or comes with another entry', () => {
    const read = (detail: unknown) => readOpenRequest(new CustomEvent(OPEN_CLOUD_FUNNEL_EVENT, { detail }))
    const pod = { intent: 'share', kind: 'Pod', name: 'api-1', namespace: 'shop' }
    expect(read({ entry: 'share', subject: pod }).subject).toBeNull()
    expect(read({ entry: 'share', subject: { ...pod, context: '' } }).subject).toBeNull()
    expect(read({ entry: 'ai-setup', subject: { ...pod, context: 'prod' } })).toEqual({ entry: 'ai-setup', subject: null, view: 'pitch' })
  })

  it('drops a subject with an intent it does not know', () => {
    const event = new CustomEvent(OPEN_CLOUD_FUNNEL_EVENT, {
      detail: { entry: 'share', subject: { intent: 'alert', kind: 'Pod', name: 'api-1' } },
    })
    expect(readOpenRequest(event).subject).toBeNull()
  })

  it('treats a plain event (the globe button) as no entry', () => {
    expect(readOpenRequest(new Event(OPEN_CLOUD_FUNNEL_EVENT))).toEqual({ entry: null, subject: null, view: 'pitch' })
  })

  it('knows only the listed entries', () => {
    expect(isCloudHintEntry('ai-setup')).toBe(true)
    expect(isCloudHintEntry('alert-issue')).toBe(false)
    expect(isCloudHintEntry(undefined)).toBe(false)
  })
})

describe('link tagging', () => {
  it('adds utm_term and keeps the existing campaign parameters', () => {
    const tagged = withCloudHintEntry(
      'https://app.radarhq.io/signup?utm_source=radar-oss&utm_content=wizard-signup-button',
      'ai-setup',
    )
    const url = new URL(tagged)
    expect(url.searchParams.get('utm_term')).toBe('ai-setup')
    expect(url.searchParams.get('utm_content')).toBe('wizard-signup-button')
  })

  it('leaves the link alone without an entry, and never breaks an unparsable one', () => {
    expect(withCloudHintEntry('https://app.radarhq.io/signup', null)).toBe('https://app.radarhq.io/signup')
    expect(withCloudHintEntry('not a url', 'settings-ai')).toBe('not a url')
  })
})

describe('dismissal', () => {
  it('persists', () => {
    expect(isCloudHintDismissed('ai-shared')).toBe(false)
    dismissCloudHint('ai-shared')
    expect(isCloudHintDismissed('ai-shared')).toBe(true)
  })

  it('still works when storage throws', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new DOMException('denied', 'SecurityError')
    })
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('denied', 'SecurityError')
    })
    expect(isCloudHintDismissed('ai-shared')).toBe(false)
    expect(() => dismissCloudHint('ai-shared')).not.toThrow()
    // Holds until reload even though storage refused it.
    expect(isCloudHintDismissed('ai-shared')).toBe(true)
  })
})

describe('poll entry', () => {
  it('reads the view, defaulting to the pitch and ignoring anything else', () => {
    const read = (detail: unknown) => readOpenRequest(new CustomEvent(OPEN_CLOUD_FUNNEL_EVENT, { detail }))
    expect(read({ entry: 'oss-poll', view: 'self-managed' }).view).toBe('self-managed')
    expect(read({ entry: 'oss-poll' }).view).toBe('pitch')
    expect(read({ entry: 'oss-poll', view: 'admin' }).view).toBe('pitch')
  })

  it('replaces the campaign for the poll only', () => {
    const url = 'https://app.example/signup?utm_source=radar-oss&utm_medium=app&utm_campaign=cloud-modal&utm_content=x'
    const poll = new URL(withCloudHintEntry(url, 'oss-poll')).searchParams
    expect(poll.get('utm_campaign')).toBe('oss-poll')
    expect(poll.get('utm_term')).toBe('oss-poll')
    expect(poll.get('utm_content')).toBe('x')
    expect(new URL(withCloudHintEntry(url, 'share')).searchParams.get('utm_campaign')).toBe('cloud-modal')
  })
})
