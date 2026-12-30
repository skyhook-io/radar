import React from 'react'
import { clsx } from 'clsx'
import { AlertTriangle, CheckCircle } from 'lucide-react'

// The message line is 12px body text, so it uses the neutral secondary tone:
// the variants' tinted tones fall below 4.5:1 on their light backgrounds.
const ALERT_COLORS = {
  alert:   { bg: 'status-alert', border: '', title: '', message: 'text-theme-text-secondary', list: '', bullet: '' },
  unknown: { bg: 'status-unknown', border: '', title: '', message: '', list: '', bullet: '' },
  error:   { bg: 'bg-red-50 dark:bg-red-950/30', border: 'border-red-200 dark:border-red-800/30', title: 'text-red-700 dark:text-red-300', message: 'text-theme-text-secondary', list: 'text-red-600 dark:text-red-400', bullet: 'text-red-400/60 dark:text-red-400/50' },
  warning: { bg: 'bg-amber-50 dark:bg-amber-950/30', border: 'border-amber-200 dark:border-amber-800/30', title: 'text-amber-700 dark:text-amber-300', message: 'text-theme-text-secondary', list: 'text-amber-600 dark:text-amber-400', bullet: 'text-amber-400/60 dark:text-amber-400/50' },
  info:    { bg: 'bg-sky-50 dark:bg-sky-950/30', border: 'border-sky-200 dark:border-sky-800/30', title: 'text-sky-700 dark:text-sky-300', message: 'text-theme-text-secondary', list: 'text-sky-600 dark:text-sky-400', bullet: 'text-sky-400/60 dark:text-sky-400/50' },
  success: { bg: 'bg-emerald-50 dark:bg-emerald-950/30', border: 'border-emerald-200 dark:border-emerald-800/30', title: 'text-emerald-700 dark:text-emerald-300', message: 'text-theme-text-secondary', list: 'text-emerald-600 dark:text-emerald-400', bullet: 'text-emerald-400/60 dark:text-emerald-400/50' },
} as const

const DEFAULT_ICONS: Record<string, React.ComponentType<{ className?: string }>> = {
  alert: AlertTriangle,
  unknown: AlertTriangle,
  error: AlertTriangle,
  warning: AlertTriangle,
  info: AlertTriangle,
  success: CheckCircle,
}

export interface AlertBannerProps {
  variant: keyof typeof ALERT_COLORS
  icon?: React.ComponentType<{ className?: string }>
  title: React.ReactNode
  message?: React.ReactNode
  items?: React.ReactNode[]
  children?: React.ReactNode
  /** A control at the end of the title line, e.g. a link to where the problem is handled. */
  action?: React.ReactNode
  /** Replaces the default bottom margin (`mb-4`). */
  className?: string
}

export function AlertBanner({ variant, icon, title, message, items, children, action, className }: AlertBannerProps) {
  const colors = ALERT_COLORS[variant]
  const Icon = icon || DEFAULT_ICONS[variant]
  const hasBody = message || items || children

  return (
    <div className={clsx('p-3 border rounded-lg', className ?? 'mb-4', colors.bg, colors.border)}>
      <div className={clsx('flex gap-2', hasBody ? 'items-start' : 'items-center')}>
        <Icon className={clsx('w-4 h-4 shrink-0', colors.title, hasBody && 'mt-0.5')} />
        {hasBody ? (
          <div className="flex-1 min-w-0">
            {action ? (
              <div className={clsx('flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1', items && 'mb-1')}>
                <div className={clsx('min-w-0 text-sm font-medium', colors.title)}>{title}</div>
                <div className="shrink-0">{action}</div>
              </div>
            ) : (
              <div className={clsx('text-sm font-medium', colors.title, items && 'mb-1')}>{title}</div>
            )}
            {message && <div className={clsx('text-xs mt-1 break-words', colors.message)}>{message}</div>}
            {items && items.length > 0 && (
              <ul className={clsx('text-xs space-y-1', colors.list)}>
                {items.map((item, i) => (
                  <li key={i} className="flex items-start gap-1.5">
                    <span className={clsx(colors.bullet, 'mt-0.5')}>•</span>
                    <span>{item}</span>
                  </li>
                ))}
              </ul>
            )}
            {children}
          </div>
        ) : action ? (
          <div className="flex min-w-0 flex-1 flex-wrap items-center justify-between gap-x-3 gap-y-1">
            <div className={clsx('min-w-0 text-sm font-medium', colors.title)}>{title}</div>
            <div className="shrink-0">{action}</div>
          </div>
        ) : (
          <div className={clsx('text-sm font-medium', colors.title)}>{title}</div>
        )}
      </div>
    </div>
  )
}
