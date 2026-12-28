import { ReactNode, useId } from 'react'
import { AlertTriangle, X } from 'lucide-react'
import { clsx } from 'clsx'
import { SEVERITY_TEXT, SEVERITY_BADGE_BORDERED } from '../../utils/badge-colors'
import { DialogPortal } from './DialogPortal'


interface ConfirmDialogProps {
  open: boolean
  onClose: () => void
  onConfirm: () => void
  title: string
  message: string
  details?: string
  confirmLabel?: string
  cancelLabel?: string
  /** default: an ordinary action (no warning icon, the brand button). */
  variant?: 'danger' | 'warning' | 'default'
  isLoading?: boolean
  isClosable?: boolean // Allow closing even when isLoading (e.g., for long-running ops the user can dismiss)
  confirmDisabled?: boolean // Block the confirm action while custom content is invalid (e.g., bad YAML)
  showWarning?: boolean
  className?: string
  children?: ReactNode // Optional custom content (e.g., checkboxes)
}

export function ConfirmDialog({
  open,
  onClose,
  onConfirm,
  title,
  message,
  details,
  confirmLabel = 'Confirm',
  cancelLabel = 'Cancel',
  variant = 'danger',
  isLoading = false,
  isClosable = false,
  confirmDisabled = false,
  showWarning = true,
  className,
  children,
}: ConfirmDialogProps) {
  const canClose = !isLoading || isClosable
  const isDanger = variant === 'danger'
  const severity = isDanger ? 'error' : 'warning'
  const titleId = useId()

  return (
    <DialogPortal open={open} onClose={onClose} closable={canClose} className={clsx('w-full', className ?? 'max-w-md')} ariaLabelledBy={titleId}>
      {/* Header */}
      <div className="flex shrink-0 items-start gap-3 p-4 border-b border-theme-border">
        {variant !== 'default' && (
          <div
            className={clsx(
              'flex items-center justify-center w-10 h-10 rounded-full shrink-0',
              isDanger ? 'bg-red-500/20' : 'bg-amber-500/20'
            )}
          >
            <AlertTriangle className={clsx('w-5 h-5', SEVERITY_TEXT[severity])} />
          </div>
        )}
        <div className="flex-1 min-w-0">
          <h3 id={titleId} className="text-lg font-semibold text-theme-text-primary [overflow-wrap:anywhere]">{title}</h3>
          <p className="text-sm text-theme-text-secondary mt-1 [overflow-wrap:anywhere]">{message}</p>
        </div>
        <button
          onClick={onClose}
          disabled={!canClose}
          aria-label="Close"
          className="p-1 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded disabled:opacity-50"
        >
          <X className="w-5 h-5" />
        </button>
      </div>

      {/* Details */}
      {details && (
        <div className="p-4 border-b border-theme-border">
          <pre className="text-xs text-theme-text-secondary bg-theme-well/50 rounded p-3 overflow-auto max-h-32 whitespace-pre-wrap font-mono">
            {details}
          </pre>
        </div>
      )}

      {/* Custom content */}
      {children && (
        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
          {children}
        </div>
      )}

      {/* Warning message — hidden once the action is in progress */}
      {showWarning && variant !== 'default' && !isLoading && !children && (
        <div className="p-4">
          <div
            className={clsx(
              'flex items-start gap-2 p-3 rounded text-sm',
              SEVERITY_BADGE_BORDERED[severity]
            )}
          >
            <AlertTriangle className="w-4 h-4 mt-0.5 shrink-0" />
            <span>
              {isDanger
                ? 'This action cannot be undone. Please make sure you want to proceed.'
                : 'Please confirm you want to proceed with this action.'}
            </span>
          </div>
        </div>
      )}

      {/* Actions */}
      <div className="flex shrink-0 items-center justify-end gap-3 p-4 border-t border-theme-border">
        <button
          onClick={onClose}
          disabled={!canClose}
          className="px-4 py-2 text-sm font-medium text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded-lg transition-colors disabled:opacity-50"
        >
          {cancelLabel}
        </button>
        <button
          onClick={onConfirm}
          disabled={isLoading || confirmDisabled}
          className={clsx(
            'px-4 py-2 text-sm font-medium rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed flex items-center gap-2',
            variant === 'default'
              ? 'btn-brand'
              : isDanger
                ? 'bg-red-600 hover:bg-red-700 text-theme-text-primary'
                : 'bg-amber-600 hover:bg-amber-700 text-theme-text-primary'
          )}
        >
          {isLoading && (
            <svg className="animate-spin h-4 w-4" viewBox="0 0 24 24">
              <circle
                className="opacity-25"
                cx="12"
                cy="12"
                r="10"
                stroke="currentColor"
                strokeWidth="4"
                fill="none"
              />
              <path
                className="opacity-75"
                fill="currentColor"
                d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"
              />
            </svg>
          )}
          {confirmLabel}
        </button>
      </div>
    </DialogPortal>
  )
}
