import roundJSON from './round.json'

export type QuestionKind = 'single' | 'multi' | 'text'

/** Met when an earlier question was answered with one of `anyOf`. */
export interface PollCondition {
  question: string
  anyOf: string[]
}

export interface PollOption {
  id: string
  label: string
  /** Leaves the option out for people it can't apply to. */
  hideIf?: PollCondition
}

export interface PollQuestion {
  id: string
  kind: QuestionKind
  title: string
  hint?: string
  /** The option that opens a free-text box when picked. */
  textOption?: string
  textPlaceholder?: string
  /** An option that can't be combined with the others, such as "None of these". */
  exclusive?: string
  showIf?: PollCondition
  /** Questions sharing a screen id are asked together, on one screen. */
  screen?: string
  /** The heading of a shared screen, set on its first question. */
  screenTitle?: string
  /** Options are shown in a per-person order; the exclusive and free-text options stay last. */
  shuffle?: boolean
  options: PollOption[]
}

export interface PollRound {
  id: string
  /** When the round stops being offered; the server enforces it. */
  endsAt: string
  questions: PollQuestion[]
}

export interface PollAnswer {
  choices?: string[]
  text?: string
}

export type PollAnswers = Record<string, PollAnswer>

// The file is shared with the Go server, which validates answers against it.
export const CURRENT_ROUND = roundJSON as PollRound

export const POLL_COPY = {
  cardTitle: 'Got two minutes to help us improve Radar OSS?',
  cardBody: 'A few quick questions about how you use it. Anonymous.',
  cardAccept: 'Sure',
  cardLater: 'Not now',
  cardNever: "Don't ask again",
  intro: 'Every question is optional. Answers are anonymous, and Radar never sends cluster data.',
  otherPlaceholder: 'Tell us more',
  contactAsk: "Could one of Radar's founders set up a 20-minute call with you?",
  contactYouWrote: 'You wrote:',
  contactMore: "We'd love to hear more.",
  contactNotSales: 'Not a sales call, just product feedback.',
  almostDone: 'Almost done',
  contactBody: "We'd love to hear how you use Radar and what gets in your way. Not a sales call.",
  emailLabel: 'Your email',
  emailPlaceholder: 'you@example.com',
  emailHelp: "We'll see it next to your answers. Used only to reach you. No newsletter.",
  contactYes: 'Sure, get in touch',
  contactNo: 'No thanks',
  emailNeeded: 'Add your email so we can reach you.',
  sending: 'Sending…',
  thanks: 'Thanks. This goes straight into what we build next.',
  enough: 'Good to hear. Thanks for using Radar.',
  selfHost: "If a hosted service isn't for you, Radar Cloud also runs inside your own network, including air-gapped ones.",
  selfHostSetUp: 'You can set up Radar Cloud in your own network yourself.',
  selfHostSteps: 'See the steps',
  freeTier: 'You mentioned price. Radar Cloud has a free tier, so you can start using it without paying.',
  // One sentence, then a pointer at the header's Radar Cloud button.
  pointerLeadFirstHeard: "You hadn't heard of it, so in short:",
  pointerLeadHeard: 'In case you want a quick look:',
  pointerLeadLooked: "In case it's been a while since you looked:",
  pointerWhat: "Radar Cloud is Radar for your team, hosted by us or run in your own network. You get alerts, AI root cause and every cluster in one place, and there's a free tier.",
  pointerWhere: "It's the cloud button in the top bar, whenever you want a look.",
  sendFailed: "Couldn't send your answers. Try again in a moment.",
  closed: 'This poll has closed. Thanks for taking the time.',
  contactFailed: "Your answers arrived, but your email didn't go through.",
  contactRetry: 'Send the email again',
  tooLong: 'Your answers are too long to send. Shorten the longest one and try again.',
  back: 'Back',
  next: 'Next',
  finish: 'Finish',
  done: 'Done',
} as const
