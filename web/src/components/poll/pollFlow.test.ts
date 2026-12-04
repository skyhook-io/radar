import { describe, expect, it } from 'vitest'
import { CURRENT_ROUND, POLL_COPY, type PollQuestion } from './pollDefinition'
import { closingLine, looksLikeEmail, newSubmissionId, orderedOptions, pollScreens, pruneAnswers, toggleChoice } from './pollFlow'

const q = (id: string) => CURRENT_ROUND.questions.find((x) => x.id === id) as PollQuestion
const screenIds = (answers = {}) => pollScreens(answers).map((s) => s.questions.map((x) => x.id))

describe('screens', () => {
  it('asks seven screens, with the shared ones grouped', () => {
    expect(screenIds()).toEqual([['q1'], ['role', 'clusters'], ['company', 'others'], ['better'], ['pains'], ['discover'], ['cloud']])
  })

  it('adds the blocker question to the last screen for people who know Radar Cloud but do not use it', () => {
    for (const status of ['heard', 'looked', 'tried']) {
      expect(screenIds({ cloud: { choices: [status] } }).at(-1)).toEqual(['cloud', 'cloud_blocker'])
    }
    for (const status of ['first_heard', 'use']) {
      expect(screenIds({ cloud: { choices: [status] } }).at(-1)).toEqual(['cloud'])
    }
  })

  it('titles the grouped screens', () => {
    const screens = pollScreens({})
    expect(screens[1].title).toBe('A bit about you')
    expect(screens[2].title).toBe('About where you work')
  })
})

describe('orderedOptions', () => {
  it('shuffles per person but keeps the exclusive option last', () => {
    for (const seed of [1, 42, 99_999]) {
      for (const id of ['pains', 'discover']) {
        const got = orderedOptions(q(id), seed).map((o) => o.id)
        expect(got.at(-1)).toBe(q(id).exclusive)
        expect([...got].sort()).toEqual(q(id).options.map((o) => o.id).sort())
      }
    }
  })

  it('keeps one order for the same person', () => {
    expect(orderedOptions(q('discover'), 7)).toEqual(orderedOptions(q('discover'), 7))
  })

  it('leaves unshuffled questions in their written order', () => {
    expect(orderedOptions(q('q1'), 7)).toEqual(q('q1').options)
  })
})

describe('pruneAnswers', () => {
  it('drops blockers stranded by changing the Radar Cloud answer after going Back', () => {
    expect(pruneAnswers({ cloud: { choices: ['use'] }, cloud_blocker: { choices: ['price'] } })).toEqual({ cloud: { choices: ['use'] } })
  })

  it('keeps "other" text only while "other" is picked', () => {
    expect(pruneAnswers({ q1: { choices: ['debug'], text: 'stale' } })).toEqual({ q1: { choices: ['debug'] } })
    expect(pruneAnswers({ q1: { choices: ['other'], text: ' ops ' } })).toEqual({ q1: { choices: ['other'], text: 'ops' } })
  })
})

describe('toggleChoice', () => {
  it('keeps "None of these" exclusive', () => {
    expect(toggleChoice(q('pains'), ['screenshots'], 'none')).toEqual(['none'])
    expect(toggleChoice(q('pains'), ['none'], 'screenshots')).toEqual(['screenshots'])
  })
  it('keeps "I knew all of these" exclusive', () => {
    expect(toggleChoice(q('discover'), ['mcp', 'rbac'], 'knew_all')).toEqual(['knew_all'])
    expect(toggleChoice(q('discover'), ['knew_all'], 'mcp')).toEqual(['mcp'])
  })
  it('toggles a single-choice answer off when clicked again', () => {
    expect(toggleChoice(q('clusters'), ['one'], 'one')).toEqual([])
    expect(toggleChoice(q('clusters'), ['one'], 'four_ten')).toEqual(['four_ten'])
  })
})

describe('closingLine', () => {
  it('thanks Radar Cloud users and people for whom open-source Radar is enough, with no Radar Cloud line', () => {
    expect(closingLine({ cloud: { choices: ['use'] } }, true)).toEqual({ kind: 'enough' })
    expect(closingLine({ cloud: { choices: ['looked'] }, cloud_blocker: { choices: ['oss_enough', 'price'] } }, true)).toEqual({ kind: 'enough' })
    expect(closingLine({ cloud: { choices: ['use'] } }, false)).toEqual({ kind: 'enough' })
  })

  it('answers hosted-service objections with the self-hosted edition, ahead of price', () => {
    expect(closingLine({ cloud: { choices: ['tried'] }, cloud_blocker: { choices: ['price', 'cant_connect'] } }, true)).toEqual({ kind: 'self_host' })
    expect(closingLine({ cloud: { choices: ['looked'] }, cloud_blocker: { choices: ['not_comfortable'] } }, true)).toEqual({ kind: 'self_host' })
  })

  it('answers price with the free tier', () => {
    expect(closingLine({ cloud: { choices: ['heard'] }, cloud_blocker: { choices: ['price'] } }, true)).toEqual({ kind: 'free_tier' })
  })

  it('gives everyone else the short version, with a lead-in that matches their answer', () => {
    expect(closingLine({ cloud: { choices: ['first_heard'] } }, true)).toEqual({ kind: 'short', lead: 'first_heard' })
    expect(closingLine({ cloud: { choices: ['heard'] } }, true)).toEqual({ kind: 'short', lead: 'heard' })
    expect(closingLine({ cloud: { choices: ['looked'] }, cloud_blocker: { choices: ['no_time'] } }, true)).toEqual({ kind: 'short', lead: 'looked' })
    expect(closingLine({ cloud: { choices: ['tried'] } }, true)).toEqual({ kind: 'short', lead: 'looked' })
    expect(closingLine({}, true)).toEqual({ kind: 'short', lead: null })
  })

  it('never reads the other answers', () => {
    const others = { pains: { choices: ['screenshots', 'kubeconfig'] }, clusters: { choices: ['more_ten'] } }
    expect(closingLine({ ...others, cloud: { choices: ['heard'] } }, true)).toEqual(closingLine({ cloud: { choices: ['heard'] } }, true))
  })

  it('shows no Radar Cloud line where its hints are off', () => {
    expect(closingLine({ cloud: { choices: ['first_heard'] } }, false)).toBeNull()
    expect(closingLine({ cloud: { choices: ['looked'] }, cloud_blocker: { choices: ['cant_connect'] } }, false)).toBeNull()
  })
})

describe('ids and email', () => {
  it('makes submission ids the server accepts', () => {
    const id = newSubmissionId()
    expect(id).toMatch(/^[A-Za-z0-9-]{16,64}$/)
    expect(newSubmissionId()).not.toBe(id)
  })
  it('accepts only email-shaped addresses for a call', () => {
    expect(looksLikeEmail(' a@b.io ')).toBe(true)
    expect(looksLikeEmail('a@b')).toBe(false)
    expect(looksLikeEmail('')).toBe(false)
  })
})

describe('copy', () => {
  it('states the real length on the card', () => {
    expect(POLL_COPY.cardBody).toBe('Seven quick questions about how you use it. Anonymous.')
    expect(pollScreens({})).toHaveLength(7)
  })
  it('says "Last one" on the last screen only', () => {
    const screens = pollScreens({})
    expect(screens.at(-1)!.questions[0].title.startsWith('Last one.')).toBe(true)
    expect(screens.slice(0, -1).some((s) => s.questions.some((x) => x.title.includes('Last one')))).toBe(false)
  })
  it('uses no em dashes anywhere', () => {
    const all = JSON.stringify(CURRENT_ROUND) + JSON.stringify(POLL_COPY)
    expect(all).not.toContain('—')
  })
  it('compiles in no Radar Cloud prices or limits', () => {
    expect(JSON.stringify(POLL_COPY)).not.toMatch(/\$|\b\d+ clusters\b|\b\d+ investigations\b|trial/i)
  })
})
