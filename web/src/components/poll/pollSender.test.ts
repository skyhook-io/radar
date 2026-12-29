import { describe, expect, it, vi } from 'vitest'
import { createPollSender, type PollSendBody } from './pollSender'

const ID = '0123456789abcdef-0001'

// A submit whose requests the test resolves or fails one at a time.
function controlledSubmit() {
  const sent: PollSendBody[] = []
  const pending: { resolve: () => void; reject: (e: Error) => void }[] = []
  const submit = (body: PollSendBody) => {
    sent.push(body)
    return new Promise<string>((resolve, reject) => pending.push({ resolve: () => resolve('ok'), reject }))
  }
  const settle = async (ok = true) => {
    const p = pending.shift()!
    if (ok) p.resolve()
    else p.reject(new Error('offline'))
    // Microtasks only, so this also works under fake timers.
    for (let i = 0; i < 10; i++) await Promise.resolve()
  }
  return { sent, submit, settle }
}

describe('createPollSender', () => {
  it('sends each step under one id with a rising step number', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ q1: { choices: ['debug'] } })
    await settle()
    sender.progress({ q1: { choices: ['debug'] }, q2: { choices: ['one'] } })
    await settle()
    expect(sent.map((b) => [b.submissionId, b.seq, b.complete])).toEqual([
      [ID, 1, undefined],
      [ID, 2, undefined],
    ])
    expect(sent[1].answers).toEqual({ q1: { choices: ['debug'] }, q2: { choices: ['one'] } })
  })

  it('carries a changed answer after Back as a newer step that replaces the old one', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ q2: { choices: ['one'] } })
    await settle()
    sender.progress({ q2: { choices: ['four_ten'] } })
    await settle()
    expect(sent.at(-1)).toMatchObject({ seq: 2, answers: { q2: { choices: ['four_ten'] } } })
  })

  it('keeps one send in flight and sends only the newest answers after it', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ q1: { choices: ['debug'] } })
    sender.progress({ q2: { choices: ['one'] } })
    sender.progress({ q2: { choices: ['two_three'] } })
    expect(sent).toHaveLength(1)
    await settle()
    expect(sent).toHaveLength(2)
    expect(sent[1]).toMatchObject({ seq: 2, answers: { q2: { choices: ['two_three'] } } })
  })

  it('skips a send when nothing changed since the last one that landed', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ q1: { choices: ['debug'] } })
    await settle()
    sender.progress({ q1: { choices: ['debug'] } })
    expect(sent).toHaveLength(1)
  })

  it('swallows a failed step and lets the next one carry the answers', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ q1: { choices: ['debug'] } })
    await expect(settle(false)).resolves.toBeUndefined()
    sender.progress({ q1: { choices: ['debug'] } })
    expect(sent).toHaveLength(2)
    expect(sent[1]).toMatchObject({ seq: 2, answers: { q1: { choices: ['debug'] } } })
  })

  it('finishes with the email, marked complete, numbered after any step still in flight', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ q1: { choices: ['debug'] } })
    const done = sender.finish({ answers: { q1: { choices: ['debug'] } }, email: 'sam@example.com', wantsCall: true })
    expect(sent[1]).toMatchObject({ seq: 2, complete: true, email: 'sam@example.com', wantsCall: true })
    await settle()
    await settle()
    await expect(done).resolves.toBe('ok')
  })

  it('sends no more steps while a finish is in flight', async () => {
    const { sent, submit } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    void sender.finish({ answers: { q1: { choices: ['debug'] } } })
    sender.progress({ q1: { choices: ['browse'] } })
    expect(sent).toHaveLength(1)
  })

  it('after a failed finish, sends nothing until the person finishes again', async () => {
    vi.useFakeTimers()
    try {
      const { sent, submit, settle } = controlledSubmit()
      const sender = createPollSender(submit, ID)
      const first = sender.finish({ answers: { better: { text: 'internal-name' } } })
      await settle(false)
      await expect(first).rejects.toThrow('offline')
      // Never a partial send after a finish: it could undo one that landed.
      sender.progress({})
      await vi.advanceTimersByTimeAsync(60_000)
      expect(sent).toHaveLength(1)
      const corrected = { better: { text: 'faster logs' } }
      void sender.finish({ answers: corrected })
      expect(sent[1]).toMatchObject({ seq: 2, complete: true, answers: corrected })
    } finally {
      vi.useRealTimers()
    }
  })

  it('resends a withdrawn answer after a send whose reply was lost', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ better: { text: 'internal-name' } })
    await settle(false)
    // The person goes Back and clears it: that empty snapshot must still go out.
    sender.progress({})
    expect(sent[1]).toMatchObject({ seq: 2, answers: {} })
  })

  it('says how far the person got, even when a screen was left blank', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ q1: { choices: ['debug'] } }, 'about_you')
    await settle()
    sender.progress({ q1: { choices: ['debug'] } }, 'work')
    await settle()
    expect(sent.map((b) => [b.seq, b.reached])).toEqual([[1, 'about_you'], [2, 'work']])
  })

  it('sends nothing for someone who moves on without answering', () => {
    const { sent, submit } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({}, 'about_you')
    sender.progress({}, 'work')
    expect(sent).toHaveLength(0)
  })

  it('sends nothing for someone who finishes without answering', async () => {
    const { sent, submit } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({}, 'about_you')
    await expect(sender.finish({ answers: {}, reached: 'call' })).resolves.toBeNull()
    expect(sent).toHaveLength(0)
  })

  it('still sends a request for a call when every question was left blank', () => {
    const { sent, submit } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    void sender.finish({ answers: {}, email: 'sam@example.com', wantsCall: true })
    expect(sent[0]).toMatchObject({ seq: 1, complete: true, email: 'sam@example.com' })
  })

  it('finishes with an empty send when that withdraws answers sent earlier', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ better: { text: 'internal-name' } })
    await settle()
    void sender.finish({ answers: {} })
    expect(sent[1]).toMatchObject({ seq: 2, complete: true, answers: {} })
  })

  it('withdraws answers from a finish whose reply was lost', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    const first = sender.finish({ answers: { better: { text: 'internal-name' } } })
    await settle(false)
    await expect(first).rejects.toThrow('offline')
    void sender.finish({ answers: {} })
    expect(sent[1]).toMatchObject({ seq: 2, complete: true, answers: {} })
  })

  it('never puts an email on a progress step', async () => {
    const { sent, submit, settle } = controlledSubmit()
    const sender = createPollSender(submit, ID)
    sender.progress({ q7: { text: 'faster topology' } })
    await settle()
    expect(sent[0]).not.toHaveProperty('email')
    expect(sent[0]).not.toHaveProperty('wantsCall')
  })
})
