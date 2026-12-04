import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore, type KeyboardEvent as ReactKeyboardEvent } from 'react'
import { createPortal } from 'react-dom'
import { useHref } from 'react-router-dom'
import { clsx } from 'clsx'
import { Check, ExternalLink, Link as LinkIcon, X } from 'lucide-react'
import { copyText } from '@skyhook-io/k8s-ui/utils/clipboard'
import { useCapabilities, useClusterInfo, useCloudInstallDiscover } from '../../api/client'
import { recordUsageEvent } from '../../api/usage-data'
import { useConnection } from '../../context/ConnectionContext'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { Tooltip } from '../ui/Tooltip'
import { TRANSITION_MENU, overlayExitMs, overlayTransitionStyle } from '../../utils/animation'
import { useCloudHintsEnabled } from '../cloudHints/cloudHints'
import { openShareInCloud } from './openShareInCloud'
import { isDesktopApp } from '../../utils/desktop-download'
import { openExternal } from '../../utils/navigation'
import {
  CLOUD_SHARE_SHOWS,
  cloudShareShows,
  cloudViewUrl,
  hideCloudShare,
  isCloudShareHidden,
  isLoopbackHostname,
  noteCloudShareShown,
  subscribeCloudShareHidden,
  type ShareSubject,
} from './shareLink'

const COPIED_MS = 1500
const MENU_WIDTH = 288

/**
 * Whether the share menu offers Radar Cloud. Only where a copied link can't
 * reach a teammate: Radar runs on this computer and the browser opened it on a
 * loopback name. A shared install's link already works for the team, so it gets
 * no Radar Cloud option. The server still decides whether there is anything to
 * point at (the cloudConnect capability), embedded hosts never show it, and a
 * person who hid it never sees it again.
 */
export function useShareCloudOption(): { available: boolean; hide: () => void } {
  const hintsEnabled = useCloudHintsEnabled()
  const capabilities = useCapabilities()
  const hidden = useSyncExternalStore(subscribeCloudShareHidden, isCloudShareHidden, () => false)
  const available =
    hintsEnabled &&
    !hidden &&
    capabilities.data?.deployment?.mode === 'local' &&
    typeof window !== 'undefined' &&
    isLoopbackHostname(window.location.hostname)
  return { available, hide: hideCloudShare }
}

interface ShareLinkButtonProps {
  /** Router-relative path and query this link opens. */
  path: string
  /** What the link points at, for the Radar Cloud dialog. */
  subject: ShareSubject | null
  /** Icon size: 'md' matches the drawer's header icons, 'sm' an issue row. */
  size?: 'sm' | 'md'
}

/**
 * Copies a link to what's on screen in one click. Where that link only works on
 * this computer, the first few copies also open a small popup that confirms the
 * copy, says the link is local, and offers Radar Cloud for a link the team can
 * open. Nothing here shows until the person clicks it.
 */
export function ShareLinkButton({ path, subject, size = 'md' }: ShareLinkButtonProps) {
  const href = useHref(path)
  const url = typeof window === 'undefined' ? href : new URL(href, window.location.origin).toString()
  const cloud = useShareCloudOption()
  // The menu keeps clicks from the issue row, which also keeps them from the
  // desktop app's window handler that sends links to the system browser, so
  // the Cloud link does that itself. Asked when the button renders, long
  // before anyone can click inside the menu.
  const [desktop, setDesktop] = useState<boolean | undefined>(undefined)
  useEffect(() => {
    if (!cloud.available) return
    let live = true
    void isDesktopApp().then((d) => live && setDesktop(d))
    return () => {
      live = false
    }
  }, [cloud.available])
  const [open, setOpen] = useState(false)
  // Whether this popup carries the Radar Cloud option, decided at the click so
  // the count it uses up can't remove it from under the person.
  const [withCloud, setWithCloud] = useState(false)
  const [copyFailed, setCopyFailed] = useState(false)
  const [copied, setCopied] = useState(false)
  const [anchor, setAnchor] = useState<{ top: number; right: number } | null>(null)
  const placed = anchor !== null
  const triggerRef = useRef<HTMLButtonElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  // One copy at a time, and nothing after this control is gone: a late answer
  // from the clipboard must not reopen a popup or use up a Radar Cloud offer.
  const copying = useRef(false)
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])
  const menuId = useId()
  const { shouldRender, isOpen } = useAnimatedUnmount(open, overlayExitMs('menu'))

  useEffect(() => {
    if (!copied) return
    const t = setTimeout(() => setCopied(false), COPIED_MS)
    return () => clearTimeout(t)
  }, [copied])

  const close = useCallback((restoreFocus: boolean) => {
    setOpen(false)
    setCopyFailed(false)
    if (restoreFocus) triggerRef.current?.focus({ preventScroll: true })
  }, [])

  useLayoutEffect(() => {
    if (!open) return
    const place = () => {
      const rect = triggerRef.current?.getBoundingClientRect()
      if (!rect) return
      // Below the icon, or above it when the popup would run off the bottom.
      const height = menuRef.current?.offsetHeight ?? 0
      const below = rect.bottom + 4
      const top = height && below + height > window.innerHeight - 8 ? Math.max(8, rect.top - 4 - height) : below
      setAnchor({ top, right: Math.max(8, window.innerWidth - rect.right) })
    }
    place()
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    return () => {
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
    }
    // Placed again once the popup is in the page and its height is known.
  }, [open, shouldRender, placed, withCloud, copyFailed])

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      const target = e.target as Node
      if (menuRef.current?.contains(target) || triggerRef.current?.contains(target)) return
      close(false)
    }
    // Capture phase, consumed: the Escape that closes this menu must not also
    // close the drawer underneath.
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.preventDefault()
      e.stopPropagation()
      close(true)
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey, true)
    }
  }, [open, close])

  // The menu is inert until its entrance starts, and an inert element refuses
  // focus, so the first item is focused once it is live.
  useEffect(() => {
    if (!open || !isOpen) return
    // The first action, or the popup itself while the Radar Cloud item is still
    // checking, so keyboard focus is inside it either way.
    const first = menuRef.current?.querySelector<HTMLElement>('a[role="menuitem"], button[role="menuitem"], input')
    ;(first ?? menuRef.current)?.focus({ preventScroll: true })
  }, [open, isOpen])

  const copy = async () => {
    if (copying.current) return
    copying.current = true
    let ok: boolean
    try {
      ok = await copyText(url)
    } finally {
      copying.current = false
    }
    if (!mounted.current) return
    const offerCloud = cloud.available && cloudShareShows() < CLOUD_SHARE_SHOWS
    if (ok) {
      recordUsageEvent({ type: 'ui', name: 'share:copy-link' })
      setCopied(true)
    }
    if (ok && !offerCloud) return
    if (offerCloud) noteCloudShareShown()
    setWithCloud(offerCloud)
    // A refused clipboard shows the link to copy by hand.
    setCopyFailed(!ok)
    setOpen(true)
  }

  const onTrigger = () => {
    if (open) {
      close(false)
      return
    }
    void copy()
  }

  const onMenuKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return
    const items = Array.from(menuRef.current?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])
    if (!items.length) return
    e.preventDefault()
    const at = items.indexOf(document.activeElement as HTMLElement)
    const next = e.key === 'ArrowDown' ? (at + 1) % items.length : (at - 1 + items.length) % items.length
    items[next]?.focus()
  }

  const label = 'Copy link'
  const iconClass = size === 'sm' ? 'h-3.5 w-3.5' : 'h-4 w-4'

  return (
    <>
      <Tooltip content={copied ? 'Link copied' : label} delay={150} position="bottom">
        <button
          ref={triggerRef}
          type="button"
          aria-label={label}
          aria-controls={open ? menuId : undefined}
          onClick={(e) => {
            // Inside an issue row the header toggles on click.
            e.stopPropagation()
            onTrigger()
          }}
          className={clsx(
            'rounded text-theme-text-secondary hover:bg-theme-elevated hover:text-theme-text-primary',
            size === 'sm' ? 'p-1' : 'p-1.5',
          )}
        >
          {copied ? <Check className={clsx(iconClass, 'text-green-400')} /> : <LinkIcon className={iconClass} />}
        </button>
      </Tooltip>
      <span className="sr-only" aria-live="polite">{copied ? 'Link copied' : ''}</span>
      {shouldRender && anchor && createPortal(
        <div
          ref={menuRef}
          id={menuId}
          role="dialog"
          tabIndex={-1}
          aria-label={copyFailed ? "Couldn't copy the link" : 'Link copied'}
          inert={!isOpen || undefined}
          // React events bubble through the portal to the issue row header.
          onClick={(e) => e.stopPropagation()}
          onKeyDown={onMenuKeyDown}
          style={{ position: 'fixed', top: anchor.top, right: anchor.right, width: MENU_WIDTH, ...overlayTransitionStyle(isOpen, 'menu') }}
          className={clsx(
            'z-[130] origin-top-right rounded-lg border border-theme-border bg-theme-surface p-1 shadow-theme-lg',
            TRANSITION_MENU,
            isOpen ? 'scale-100 opacity-100' : 'pointer-events-none scale-95 opacity-0',
          )}
        >
          {copyFailed ? (
            <div className="px-2.5 py-2">
              <p className="text-xs text-theme-text-secondary">Radar couldn't copy the link. Copy it here:</p>
              <input
                readOnly
                value={url}
                aria-label="Link"
                onFocus={(e) => e.currentTarget.select()}
                className="mt-1.5 w-full rounded-md border border-theme-border bg-theme-elevated px-2 py-1 font-mono text-xs text-theme-text-primary"
              />
            </div>
          ) : (
            <div className="flex items-start gap-2 px-2.5 py-2">
              <Check className="mt-0.5 h-4 w-4 shrink-0 text-green-500" aria-hidden />
              <div>
                <span className="block text-sm font-medium text-theme-text-primary">Local link copied</span>
                <span className="block text-xs text-theme-text-tertiary">Works on this computer only ({window.location.host})</span>
              </div>
            </div>
          )}
          {withCloud && cloud.available && (
            <CloudShareItem
              path={path}
              desktop={desktop}
              onOpenCloud={() => {
                recordUsageEvent({ type: 'ui', name: 'share:cloud' })
                close(false)
              }}
              onConnect={(context) => openShareInCloud(subject, context)}
              onHide={() => {
                cloud.hide()
                close(true)
              }}
            />
          )}
        </div>,
        document.body,
      )}
    </>
  )
}

/**
 * The Radar Cloud item. Mounted only inside the open menu, so the lookup below
 * runs when someone opens it: the same one the Radar Cloud dialog makes, which
 * lets a cluster that is already connected open this view there directly.
 */
function CloudShareItem({ path, desktop, onOpenCloud, onConnect, onHide }: { path: string; desktop: boolean | undefined; onOpenCloud: () => void; onConnect: (context?: string) => void; onHide: () => void }) {
  const capabilities = useCapabilities()
  const clusterInfo = useClusterInfo()
  const clusterConnected = useConnection().connection.state === 'connected'
  const lookup = capabilities.data?.cloudConnect?.lane === 'driver' && clusterConnected
  const discovered = useCloudInstallDiscover(lookup, clusterInfo.data?.context)
  const connected = discovered.isError ? undefined : discovered.data?.connected[0]
  const cloudHref = connected?.clusterUrl ? cloudViewUrl(connected.clusterUrl, path) : null
  // A failed lookup, or a partial one that found nothing, can't tell whether
  // the cluster is connected, so the item doesn't ask to connect it.
  const unknown = discovered.isError || (!connected && !!discovered.data?.partialScan)

  return (
    <div className="relative">
      {(lookup && (discovered.isPending || discovered.isFetching)) || desktop === undefined ? (
        // Held still until the lookup answers, so the item a click lands on
        // is the one that was read.
        <div role="menuitem" aria-disabled="true" className={clsx(ITEM_CLASS, 'pr-9 cursor-default hover:bg-transparent')}>
          <span className="block text-sm font-medium text-theme-text-tertiary">Radar Cloud</span>
          <span className="block text-xs text-theme-text-tertiary">Checking whether this cluster is connected…</span>
        </div>
      ) : cloudHref ? (
        <a
          role="menuitem"
          href={cloudHref}
          target="_blank"
          rel="noopener noreferrer"
          onClick={(e) => {
            if (desktop) {
              e.preventDefault()
              openExternal(cloudHref)
            }
            onOpenCloud()
          }}
          className={clsx(ITEM_CLASS, 'pr-9')}
        >
          <span className="flex items-center gap-1.5 text-sm font-medium text-theme-text-primary">
            Open in Radar Cloud <ExternalLink className="h-3 w-3 text-theme-text-tertiary" aria-hidden />
          </span>
          <span className="block text-xs text-theme-text-tertiary">This view, where your team can open it</span>
        </a>
      ) : (
        <button
          type="button"
          role="menuitem"
          onClick={() => {
            onOpenCloud()
            onConnect(clusterInfo.data?.context)
          }}
          className={clsx(ITEM_CLASS, 'pr-9')}
        >
          {unknown ? (
            <>
              <span className="block text-sm font-medium text-theme-text-primary">Share with Radar Cloud</span>
              <span className="block text-xs text-theme-text-tertiary">See how this cluster can share views with your team</span>
            </>
          ) : connected ? (
            // Connected, but Radar has no page link for it (another Radar
            // Cloud, or an id it can't read): the dialog says where to go.
            <>
              <span className="block text-sm font-medium text-theme-text-primary">Share from Radar Cloud</span>
              <span className="block text-xs text-theme-text-tertiary">This cluster is already connected to Radar Cloud</span>
            </>
          ) : (
            <>
              <span className="block text-sm font-medium text-theme-text-primary">Get a team link</span>
              <span className="block text-xs text-theme-text-tertiary">Connect this cluster to Radar Cloud to share any view</span>
            </>
          )}
        </button>
      )}
      <Tooltip content="Don't show this again" delay={150} position="left" wrapperClassName="absolute right-1.5 top-2">
        <button
          type="button"
          aria-label="Don't show Radar Cloud here again"
          onClick={onHide}
          className="rounded p-1 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-secondary"
        >
          <X className="h-3.5 w-3.5" />
        </button>
      </Tooltip>
    </div>
  )
}

const ITEM_CLASS =
  'block w-full rounded-md px-2.5 py-2 text-left transition-colors hover:bg-theme-hover focus-visible:bg-theme-hover focus-visible:outline-none'
