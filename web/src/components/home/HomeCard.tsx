import { useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { ChevronRight } from 'lucide-react'
import { clsx } from 'clsx'
import { Drawing } from '../drawings/Drawing'
import { CARD_DRAWINGS, type CardArtId } from '../drawings/cardDrawings'
import { Tooltip } from '../ui/Tooltip'
import { MiddleEllipsis } from '@skyhook-io/k8s-ui/components/ui/MiddleEllipsis'
import { CARD_HOVER_CHEVRON, CARD_HOVER_LIFT } from '../../utils/animation'
import { useUnreadArea } from './homeUnread'

export type CardTone = 'ok' | 'info' | 'warn' | 'alert' | 'crit' | 'quiet'

// Status text takes colour only for a problem; a calm or informational
// status (a count, a source) stays grey so colour keeps meaning something.
export const TONE_TEXT: Record<CardTone, string> = {
  ok: 'text-theme-text-tertiary',
  info: 'text-theme-text-tertiary',
  warn: 'text-amber-600 dark:text-amber-400',
  alert: 'text-orange-600 dark:text-orange-400',
  crit: 'text-red-600 dark:text-red-400',
  quiet: 'text-theme-text-tertiary',
}

export const TONE_FILL: Record<CardTone, string> = {
  ok: 'bg-emerald-500',
  info: 'bg-sky-500',
  warn: 'bg-amber-500',
  alert: 'bg-orange-500',
  crit: 'bg-red-500',
  quiet: 'bg-theme-text-tertiary/40',
}

const TONE_BORDER: Record<CardTone, string> = {
  ok: 'border-theme-border',
  info: 'border-theme-border',
  quiet: 'border-theme-border',
  warn: 'border-amber-500/40',
  alert: 'border-orange-500/45',
  crit: 'border-red-500/45',
}

// The same tone, stronger, while the pointer is on a card that opens a page.
const TONE_BORDER_HOVER: Record<CardTone, string> = {
  ok: 'hover:border-accent/45',
  info: 'hover:border-accent/45',
  quiet: 'hover:border-accent/45',
  warn: 'hover:border-amber-500/70',
  alert: 'hover:border-orange-500/70',
  crit: 'hover:border-red-500/70',
}

// Every Home card shares this frame, in one of three states:
// - attention: figures and the named things to act on;
// - calm: everything it covers was read and nothing needs acting on. It says so
//   in one sentence, with any context the card passes as children;
// - partial: some of what it covers wasn't read. It never goes calm, and says
//   what it couldn't check.
export function HomeCard({
  title,
  art,
  tone,
  status,
  calm,
  calmText,
  partial,
  partialDetail,
  onNavigate,
  span = 1,
  children,
  footer,
  linkedBody,
  compact,
  hero,
  className,
}: {
  title: string
  art?: CardArtId
  tone: CardTone
  status?: ReactNode
  calm?: boolean
  calmText?: ReactNode
  partial?: ReactNode
  /** Shown on hover over the partial line: where the gap is, e.g. the namespaces that weren't read. */
  partialDetail?: ReactNode
  onNavigate?: () => void
  span?: 1 | 2
  children?: ReactNode
  footer?: ReactNode
  /** The body has its own links, so only the header opens the page. */
  linkedBody?: boolean
  /** A short card: no minimum height and no calm layout. */
  compact?: boolean
  /** The drawing is an illustration of the place the card opens, drawn large beside the body instead of beside the title. */
  hero?: boolean
  className?: string
}) {
  const isCalm = !!calm && !partial && !compact
  const showArt = !!art
  const Frame = linkedBody ? 'div' : 'button'
  const Head = linkedBody ? 'button' : 'div'
  return (
    <Frame
      {...(linkedBody ? {} : { type: 'button' as const, onClick: onNavigate })}
      className={clsx(
        'home-card @container/card flex w-full flex-col rounded-xl border bg-theme-surface text-left shadow-theme-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent',
        compact ? 'min-h-0' : 'min-h-[172px]',
        span === 2 && 'sm:col-span-2',
        isCalm ? 'border-theme-border' : TONE_BORDER[tone],
        // Only a card that is one link rises; one whose body holds its own links marks just its header.
        !linkedBody && ['group', CARD_HOVER_LIFT, TONE_BORDER_HOVER[isCalm ? 'ok' : tone]],
        className,
      )}
    >
      <Head {...(linkedBody ? { type: 'button' as const, onClick: onNavigate } : {})} className={clsx('flex w-full items-center gap-3 px-4 pt-3 text-left', linkedBody && 'group rounded-t-xl focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent')}>
        {showArt && (
          <span className={clsx('shrink-0', hero && '@[340px]/card:hidden')}>
            <Drawing drawing={CARD_DRAWINGS[art!]} tone={isCalm ? 'ok' : tone} size={36} />
          </span>
        )}
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm font-semibold text-theme-text-primary">{title}</span>
          {status && <span className={clsx('block truncate text-xs font-medium', TONE_TEXT[tone])}>{status}</span>}
        </span>
        <ChevronRight className={clsx('h-3.5 w-3.5 shrink-0 self-start text-theme-text-tertiary', CARD_HOVER_CHEVRON)} />
      </Head>
      {isCalm ? (
        <div className="flex flex-1 flex-col gap-2.5 px-4 pb-3 pt-2">
          <div className="text-[13px] leading-snug text-theme-text-secondary">{calmText}</div>
          {children}
        </div>
      ) : (
        <div className={clsx('flex min-h-0 flex-1 px-4 pb-3 pt-2', hero ? 'items-center gap-3' : 'flex-col')}>
          {hero ? <div className="flex min-w-0 flex-1 flex-col">{children}</div> : children}
          {/* Beside the text only when the card is wide enough; a narrow card keeps the small drawing by its title. */}
          {hero && showArt && (
            <span className="hidden shrink-0 opacity-90 @[340px]/card:block">
              <Drawing drawing={CARD_DRAWINGS[art!]} tone="ok" size={92} />
            </span>
          )}
        </div>
      )}
      {!isCalm && (partial || footer) && (
        <div className="border-t border-theme-border/50 px-4 py-2 text-xs text-theme-text-tertiary">
          {partial ? (
            <Tooltip content={partialDetail}>
              <span className={clsx('text-amber-600 dark:text-amber-400', partialDetail && 'underline decoration-dotted underline-offset-2')}>Partly checked: {partial}</span>
            </Tooltip>
          ) : footer}
        </div>
      )}
    </Frame>
  )
}

const COMPACT = new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 1 })

/** A count with thousands separators: 10,234. */
export const formatCount = (n: number) => n.toLocaleString('en-US')

/** A count short enough for a narrow column: by default 1,945 stays and 34,567 becomes 34.6K; pass from to shorten sooner. */
export const formatCompactCount = (n: number, from = 10_000) => (Math.abs(n) < from ? formatCount(n) : COMPACT.format(n))
const COMPACT_FLOOR = new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 1, roundingMode: 'trunc' } as Intl.NumberFormatOptions)
/** formatCompactCount for a lower bound: truncates, so "≥" never shows more than was counted. */
export const formatCompactFloor = (n: number, from = 10_000) => (Math.abs(n) < from ? formatCount(Math.floor(n)) : COMPACT_FLOOR.format(n))

/** A headline figure with its label under it. Large counts are shortened, with the exact one on hover. */
export function Figure({ value, label, tone, tip }: { value: ReactNode; label: string; tone?: CardTone; tip?: ReactNode }) {
  return (
    <div className="shrink-0">
      <Tooltip content={tip ?? (typeof value === 'number' && Math.abs(value) >= 10_000 ? formatCount(value) : undefined)} wrapperClassName="!block">
        <div className={clsx('num text-2xl font-semibold leading-none tabular-nums @max-[300px]/card:text-xl', tone && tone !== 'ok' && tone !== 'quiet' ? TONE_TEXT[tone] : 'text-theme-text-primary')}>
          {typeof value === 'number' ? formatCompactCount(value) : value}
        </div>
      </Tooltip>
      <div className="mt-1 whitespace-nowrap text-[11px] text-theme-text-tertiary">{label}</div>
    </div>
  )
}

/** A bar split into parts, each a share of the total; a 2px gap separates parts. */
export function SplitBar({ parts, className, onClick }: { parts: { value: number; tone: CardTone }[]; className?: string; onClick?: () => void }) {
  // The server leaves zero counts out of its answers.
  parts = parts.map((part) => ({ ...part, value: Number.isFinite(part.value) ? Math.max(0, part.value) : 0 }))
  const total = parts.reduce((sum, part) => sum + part.value, 0)
  return (
    <div onClick={onClick} className={clsx('flex h-2 w-full gap-[2px] overflow-hidden rounded-full bg-theme-elevated', className)}>
      {total > 0 &&
        parts
          .filter((part) => part.value > 0)
          .map((part, index) => (
            // Any non-healthy share stays visible however small: one failing pod among
            // hundreds is the point of the bar, and its exact count sits beside it.
            <div key={index} className={clsx('h-full', TONE_FILL[part.tone])} style={{ flex: `${part.value} 1 0`, minWidth: part.tone === 'ok' ? undefined : 6 }} />
          ))}
    </div>
  )
}

/** "1 needs attention", "3 need attention"; `atLeast` marks a lower bound. */
export function needAttention(n: number, atLeast = false): string {
  return `${atLeast ? '≥' : ''}${formatCount(n)} ${n === 1 && !atLeast ? 'needs' : 'need'} attention`
}

/** One named thing that needs attention, with its reason. */
export function AttentionLine({ tone, name, reason, age, keepReason, tip }: { tone: CardTone; name: ReactNode; reason: ReactNode; age?: string; keepReason?: boolean; tip?: ReactNode }) {
  const line = (
    <div className="flex min-w-0 items-baseline gap-2 text-xs">
      <span className={clsx('relative top-[-1px] h-1.5 w-1.5 shrink-0 rounded-full', TONE_FILL[tone])} />
      {/* Generated names repeat in the middle, so they give way there. A short
          reason (a version, a status word) stays whole; a long one gives way first. */}
      <span className="min-w-0 max-w-[65%] shrink-0 truncate font-medium text-theme-text-primary">{typeof name === 'string' ? <TrimmedName text={name} /> : name}</span>
      <span className={clsx('min-w-0 truncate text-theme-text-secondary', keepReason ? 'shrink-0' : 'flex-1')}>{reason}</span>
      {age && <span className="ml-auto shrink-0 tabular-nums text-theme-text-tertiary">{age}</span>}
    </div>
  )
  return tip ? <Tooltip content={tip} wrapperClassName="!block w-full min-w-0">{line}</Tooltip> : line
}

function TrimmedName({ text }: { text: string }) {
  const [trimmed, setTrimmed] = useState(false)
  return (
    <Tooltip content={trimmed ? text : undefined}>
      <span className="block min-w-0"><MiddleEllipsis text={text} onTruncatedChange={setTrimmed} /></span>
    </Tooltip>
  )
}

const FIT_GAP = 4

/**
 * As many rows as the card has room for, and a count of the rest. The rows
 * don't size the card: cards in a row stretch to the tallest one, and the list
 * fills what that leaves, never less than minRows.
 */
export function FitList({ rows, minRows = 3, more }: { rows: ReactNode[]; minRows?: number; more: (hidden: number) => ReactNode }) {
  const box = useRef<HTMLDivElement>(null)
  const [rowHeight, setRowHeight] = useState(18)
  const [capacity, setCapacity] = useState(minRows)
  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const measure = () => {
      const first = el.firstElementChild as HTMLElement | null
      // A row not laid out yet measures 0; the last known height stands in.
      const measured = first ? Math.ceil(first.getBoundingClientRect().height) : 0
      const h = measured > 0 ? measured : rowHeight
      if (h > 0 && h !== rowHeight) setRowHeight(h)
      setCapacity(Math.max(minRows, Math.floor((el.clientHeight + FIT_GAP) / (h + FIT_GAP))))
    }
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(el)
    return () => observer.disconnect()
  }, [minRows, rowHeight, rows.length])
  const overflow = rows.length > capacity
  const shown = overflow ? rows.slice(0, capacity - 1) : rows
  return (
    <div className="relative flex-1" style={{ minHeight: Math.min(rows.length, minRows) * (rowHeight + FIT_GAP) - FIT_GAP }}>
      <div ref={box} className="absolute inset-0 space-y-1 overflow-hidden">
        {shown}
        {overflow && <div className="text-xs text-theme-text-tertiary">{more(rows.length - shown.length)}</div>}
      </div>
    </div>
  )
}

/** An integration whose objects Radar couldn't read: it says so instead of disappearing. A failed read says only that, with the server's reason when there is one. */
export function UncheckedCard({ title, art, what, detail, failed, reason, keepCard, onNavigate }: { title: string; art: Parameters<typeof HomeCard>[0]['art']; what: string; detail?: string; failed?: boolean; reason?: string; keepCard?: boolean; onNavigate: () => void }) {
  // Nothing readable is what this user's access, or Radar's, allows; it stays
  // that way between visits, so it's named in one line rather than a card.
  // A failed read can clear on retry, so it keeps its card, as does a partial
  // read whose readable part was simply empty.
  const inLine = useUnreadArea(failed || keepCard ? undefined : { title, why: `Radar couldn’t read ${what} everywhere, and found none where it could, so this isn’t a health verdict.${detail ? ` ${detail}.` : ''}` })
  if (inLine) return null
  if (failed) {
    return (
      <HomeCard title={title} art={art} tone="quiet" status="Couldn't check" onNavigate={onNavigate}>
        <div className="text-xs text-theme-text-secondary">Radar couldn’t read {what}, so this isn’t a health verdict.</div>
        {reason && <div className="mt-2 line-clamp-2 break-all font-mono text-[11px] text-theme-text-tertiary">{reason}</div>}
      </HomeCard>
    )
  }
  return (
    <HomeCard title={title} art={art} tone="quiet" status="Couldn't check" partial="some namespaces weren’t read" partialDetail={detail} onNavigate={onNavigate}>
      <div className="text-xs text-theme-text-secondary">{keepCard ? `Radar has found no ${what} so far, and not everything was read, so this isn’t a health verdict.` : `Radar couldn’t read ${what} everywhere, and none were readable, so this isn’t a health verdict.`}</div>
    </HomeCard>
  )
}
