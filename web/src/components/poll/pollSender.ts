import type { PollAnswers } from './pollDefinition'

export interface PollSendBody {
  submissionId: string
  seq: number
  answers: PollAnswers
  complete?: boolean
  email?: string
  wantsCall?: boolean
}

export interface PollSender<T> {
  /** Sends the answers so far, quietly. A failure is carried by the next send. */
  progress(answers: PollAnswers): void
  /** The last send: the finished answers, plus the email when one was given. */
  finish(body: { answers: PollAnswers; email?: string; wantsCall?: boolean }): Promise<T>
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
  let waiting: PollAnswers | null = null
  // What the receiver is known to hold. Null after a failed send, which may
  // still have landed: the next snapshot then goes out even if it looks the
  // same as an earlier one, so a withdrawn answer can't stay behind.
  let lastSent: string | null = JSON.stringify({})
  let finished = false

  const drain = async () => {
    running = true
    while (waiting && !finished) {
      const answers = waiting
      waiting = null
      const key = JSON.stringify(answers)
      if (key === lastSent) continue
      try {
        await submit({ submissionId, seq: ++seq, answers })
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
    progress(answers) {
      if (finished) return
      waiting = answers
      if (!running) void drain()
    },
    finish(body) {
      // Progress still in flight takes a lower step number, so this one wins.
      // After a finish, only finishes follow: a partial send could undo one
      // that landed. A failed finish is retried only when the person asks;
      // closing sends nothing more.
      finished = true
      waiting = null
      return submit({ submissionId, seq: ++seq, complete: true, ...body })
    },
  }
}
