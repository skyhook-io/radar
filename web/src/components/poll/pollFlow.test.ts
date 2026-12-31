import { describe, expect, it } from 'vitest'
import { CURRENT_ROUND, POLL_COPY, type PollAnswers, type PollQuestion } from './pollDefinition'
import { REACHED_CALL, closingLine, furthestScreen, looksLikeEmail, newSubmissionId, orderedOptions, pollScreens, pruneAnswers, toggleChoice } from './pollFlow'

const q = (id: string) => CURRENT_ROUND.questions.find((x) => x.id === id) as PollQuestion
const screenIds = (answers = {}) => pollScreens(answers).map((s) => s.questions.map((x) => x.id))

describe('screens', () => {
  it('asks seven screens, with the shared ones grouped', () => {
    expect(screenIds()).toEqual([['q1'], ['role', 'clusters'], ['company', 'others'], ['pains'], ['discover'], ['cloud'], ['better']])
  })

  it('adds the blocker question to the Radar Cloud screen for people who know Radar Cloud but do not use it', () => {
    for (const status of ['heard', 'looked', 'tried']) {
      expect(screenIds({ cloud: { choices: [status] } }).at(-2)).toEqual(['cloud', 'cloud_blocker'])
    }
    for (const status of ['first_heard', 'use']) {
      expect(screenIds({ cloud: { choices: [status] } }).at(-2)).toEqual(['cloud'])
    }
  })

  it('asks about running it in their own network, on its own screen, only after a hosting objection', () => {
    expect(screenIds({ cloud: { choices: ['heard'] }, cloud_blocker: { choices: ['cant_connect'] } }).slice(-3)).toEqual([
      ['cloud', 'cloud_blocker'],
      ['self_hosted'],
      ['better'],
    ])
    const asked = (blocker: string, status = 'heard') =>
      screenIds({ cloud: { choices: [status] }, cloud_blocker: { choices: [blocker] } }).some((s) => s.includes('self_hosted'))
    expect(asked('cant_connect')).toBe(true)
    expect(asked('not_comfortable')).toBe(true)
    expect(asked('price')).toBe(false)
    expect(asked('cant_connect', 'use')).toBe(false)
  })

  it('leaves out checking clusters one by one for people with one cluster', () => {
    const offered = (clusters?: string) =>
      pollScreens(clusters ? { clusters: { choices: [clusters] } } : {})
        .flatMap((s) => s.questions)
        .find((x) => x.id === 'pains')!
        .options.some((o) => o.id === 'one_by_one')
    expect(offered('one')).toBe(false)
    expect(offered('two_three')).toBe(true)
    expect(offered()).toBe(true)
  })

  it('titles the grouped screens', () => {
    const screens = pollScreens({})
    expect(screens[1].title).toBe('A bit about you')
    expect(screens[2].title).toBe('About where you work')
  })
})

describe('furthestScreen', () => {
  const objects: PollAnswers = { cloud: { choices: ['heard'] }, cloud_blocker: { choices: ['cant_connect'] } }
  const doesNot: PollAnswers = { cloud: { choices: ['heard'] }, cloud_blocker: { choices: ['price'] } }
  // Presses Next on every screen from one to another, as the dialog does.
  const walk = (answers: PollAnswers, from: string, until: string, reached: string | null = null) => {
    const path = [...pollScreens(answers).map((s) => s.id), REACHED_CALL]
    return path.slice(path.indexOf(from) + 1, path.indexOf(until) + 1).reduce<string | null>((r, id) => furthestScreen(r, id), reached)
  }

  it('follows the person forward and ignores going over earlier screens again', () => {
    expect(walk({}, 'q1', 'pains')).toBe('pains')
    expect(walk({}, 'q1', 'about_you', 'pains')).toBe('pains')
    expect(walk({}, 'q1', REACHED_CALL)).toBe(REACHED_CALL)
  })

  it('stays at the call when a changed answer then adds the self-hosting screen', () => {
    const reached = walk(doesNot, 'q1', REACHED_CALL)
    expect(walk(objects, 'cloud', 'self_hosted', reached)).toBe(REACHED_CALL)
  })

  it('does not jump to the call when a changed answer then removes the self-hosting screen', () => {
    const reached = walk(objects, 'q1', 'better')
    expect(walk(doesNot, 'cloud', 'better', reached)).toBe('better')
  })

  it('keeps the self-hosting screen as reached once it is off the path, until a later one opens', () => {
    const reached = walk(objects, 'q1', 'self_hosted')
    expect(walk(doesNot, 'discover', 'cloud', reached)).toBe('self_hosted')
    expect(walk(doesNot, 'cloud', 'better', reached)).toBe('better')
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

  it('shuffles what held people back but keeps the free-text option last', () => {
    const orders = [1, 42, 99_999].map((seed) => orderedOptions(q('cloud_blocker'), seed).map((o) => o.id))
    for (const order of orders) {
      expect(order.at(-1)).toBe('missing')
      expect([...order].sort()).toEqual(q('cloud_blocker').options.map((o) => o.id).sort())
    }
    expect(new Set(orders.map((o) => o[0])).size).toBeGreaterThan(1)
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

  it('drops a pick that a later change of the cluster count hides', () => {
    expect(pruneAnswers({ clusters: { choices: ['one'] }, pains: { choices: ['one_by_one', 'slow'] } })).toEqual({
      clusters: { choices: ['one'] },
      pains: { choices: ['slow'] },
    })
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
    expect(closingLine({ cloud: { choices: ['tried'] }, cloud_blocker: { choices: ['price', 'cant_connect'] } }, true)).toEqual({ kind: 'self_host', interested: false })
    expect(closingLine({ cloud: { choices: ['looked'] }, cloud_blocker: { choices: ['not_comfortable'] } }, true)).toEqual({ kind: 'self_host', interested: false })
  })

  it('still offers self-hosting when open-source Radar is also enough', () => {
    for (const objection of ['cant_connect', 'not_comfortable']) {
      const answers = { cloud: { choices: ['heard'] }, cloud_blocker: { choices: ['oss_enough', objection] } }
      expect(closingLine(answers, true)).toEqual({ kind: 'self_host', interested: false })
      expect(closingLine(answers, false)).toEqual({ kind: 'enough' })
    }
  })

  it('follows the answer on self-hosting: the way to set it up for yes or maybe, no offer for no', () => {
    const said = (selfHosted: string[], ...blockers: string[]) =>
      closingLine({ cloud: { choices: ['heard'] }, cloud_blocker: { choices: blockers }, self_hosted: { choices: selfHosted } }, true)
    expect(said(['yes'], 'cant_connect')).toEqual({ kind: 'self_host', interested: true })
    expect(said(['maybe'], 'not_comfortable')).toEqual({ kind: 'self_host', interested: true })
    expect(said(['yes'], 'cant_connect', 'oss_enough')).toEqual({ kind: 'self_host', interested: true })
    expect(said([], 'cant_connect')).toEqual({ kind: 'self_host', interested: false })
    expect(said(['no'], 'cant_connect', 'price')).toBeNull()
    expect(said(['no'], 'cant_connect', 'oss_enough')).toEqual({ kind: 'enough' })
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
