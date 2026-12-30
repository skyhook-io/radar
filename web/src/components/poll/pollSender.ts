import type { PollAnswers } from './pollDefinition'

export interface PollSendBody {
  submissionId: string
  seq: number
  answers: PollAnswers
  /** The furthest screen this person got to. */
  reached?: string
  complete?: boolean
  email?: string
  wantsCall?: boolean
}

export interface PollSender<T> {
  /** Sends the answers so far, quietly. A failure is carried by the next send. */
  progress(answers: PollAnswers, reached?: string): void
  /**
   * The last send: the finished answers, plus the email when one was given.
   * Resolves to null, sending nothing, when the person answered nothing at all.
   */
  finish(body: { answers: PollAnswers; reached?: string; email?: string; wantsCall?: boolean }): Promise<T | null>
}

/**
 * Sends a response as the person moves through the poll, so an unfinished one
 * still counts. Every send carries all the answers so far under one id and a
 * rising step number; the receiver keeps the highest, so a changed or skipped
 * answer replaces the earlier one. One progress send is in flight at a time,
 * and the newest answers wait behind it, so an older send can never land last.
 */
export function createPollSender<T>(
  submit: (body: PollSendBody) => Promise<T>,
  submissionId: string,
  onStepError?: (err: unknown) => void,
): PollSender<T> {
  let seq = 0
  let running = false
  let waiting: { answers: PollAnswers; reached?: string } | null = null
  // What the receiver is known to hold. Null after a failed send, which may
  // still have landed: the next snapshot then goes out even if it looks the
  // same as an earlier one, so a withdrawn answer can't stay behind.
  let lastSent: string | null = null
  // Going through the poll without answering anything sends nothing. Once a
  // send has gone out, an empty one still follows, to withdraw what it held.
  let anySent = false
  let finished = false

  const drain = async () => {
    running = true
    while (waiting && !finished) {
      const body = waiting
      waiting = null
      const key = JSON.stringify(body)
      if (key === lastSent || (!anySent && Object.keys(body.answers).length === 0)) continue
      anySent = true
      try {
        await submit({ submissionId, seq: ++seq, ...body })
        lastSent = key
      } catch (err) {
        lastSent = null
        // The next send carries these answers too; the caller only hears about
        // errors that change what the person should see, such as a closed round.
        onStepError?.(err)
      }
    }
    running = false
  }

  return {
    progress(answers, reached) {
      if (finished) return
      waiting = { answers, ...(reached ? { reached } : {}) }
      if (!running) void drain()
    },
    finish(body) {
      // Progress still in flight takes a lower step number, so this one wins.
      // After a finish, only finishes follow: a partial send could undo one
      // that landed. A failed finish is retried only when the person asks;
      // closing sends nothing more.
      finished = true
      waiting = null
      if (!anySent && !body.wantsCall && Object.keys(body.answers).length === 0) return Promise.resolve(null)
      anySent = true
      return submit({ submissionId, seq: ++seq, complete: true, ...body })
    },
  }
}
