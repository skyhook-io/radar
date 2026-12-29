import { useId, useState } from 'react'
import { AlertBanner, ConfirmDialog, Input, pluralize } from '@skyhook-io/k8s-ui'
import { Collapse, CollapseChevron } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { fetchSessionCounts, useContexts, useSetContextProxy } from '../../api/client'
import { useConnection } from '../../context/ConnectionContext'
import { useDock } from '../dock/DockContext'
import { Tooltip } from '../ui/Tooltip'

/** Shown in place of the form: saving is refused until the file is fixed, so nothing in it is overwritten. */
function ProxyStoreError({ error }: { error: string }) {
  return (
    <AlertBanner variant="warning" title="Radar can't read its saved proxies" className="text-left">
      <p className="text-xs break-words">Clusters connect without a saved proxy until this is fixed. {error}</p>
    </AlertBanner>
  )
}

const fieldClass = 'px-3 py-1.5 text-sm bg-theme-elevated border border-theme-border rounded-md text-theme-text-primary placeholder:text-theme-text-tertiary focus:outline-none focus:border-skyhook-500'

function decodePart(part: string): string {
  try {
    return decodeURIComponent(part)
  } catch {
    return part
  }
}

/** Splits `scheme://user:password@host` so the password can leave the visible address field. */
export function splitProxySignIn(url: string): { address: string; user: string; password: string } | null {
  const match = /^([a-z][a-z0-9+.-]*:\/\/)([^/?#]*)@(.*)$/i.exec(url)
  if (!match) return null
  const [, scheme, signIn, rest] = match
  const colon = signIn.indexOf(':')
  return {
    address: scheme + rest,
    user: decodePart(colon < 0 ? signIn : signIn.slice(0, colon)),
    password: colon < 0 ? '' : decodePart(signIn.slice(colon + 1)),
  }
}

/** The single URL the server takes, with the sign-in percent-encoded so `@`, `:` or `/` in it can't break the address. */
export function joinProxySignIn(address: string, user: string, password: string): string {
  if (!user && !password) return address
  const signIn = encodeURIComponent(user) + (password ? ':' + encodeURIComponent(password) : '')
  return address.replace(/^([a-z][a-z0-9+.-]*:\/\/)?/i, (scheme) => `${scheme}${signIn}@`)
}

/**
 * Edits the proxy Radar uses to reach one context's API server, without
 * touching the kubeconfig. The server saves a proxy only after the cluster
 * answered through it; `onSaved` then reconnects.
 */
export function ClusterProxyForm({ context, savedProxyUrl, storeError, onSaved, confirmBeforeSave }: {
  context: string
  /** The saved proxy without credentials, as the context list reports it. */
  savedProxyUrl?: string
  /** Why Radar can't read its saved proxies, as the context list reports it. */
  storeError?: string
  onSaved?: (result: { current: boolean }) => void
  /** Resolves false to cancel the save, e.g. when reconnecting would end open sessions. */
  confirmBeforeSave?: () => Promise<boolean>
}) {
  const inputId = useId()
  const [value, setValue] = useState('')
  const [user, setUser] = useState('')
  const [password, setPassword] = useState('')
  const [signInOpen, setSignInOpen] = useState(false)
  const save = useSetContextProxy()
  // Also while the reconnect confirmation is open, so a second click can't queue another save.
  const [confirming, setConfirming] = useState(false)
  const busy = save.isPending || confirming
  const submit = async (proxyUrl: string) => {
    if (busy) return
    if (confirmBeforeSave) {
      setConfirming(true)
      const confirmed = await confirmBeforeSave().finally(() => setConfirming(false))
      if (!confirmed) return
    }
    save.mutate({ name: context, proxyUrl }, {
      onSuccess: (result) => {
        setValue('')
        setUser('')
        setPassword('')
        onSaved?.(result)
      },
    })
  }
  // A pasted or typed sign-in moves to its own fields, where the password is masked.
  const changeAddress = (next: string) => {
    const split = splitProxySignIn(next)
    if (!split) {
      setValue(next)
      return
    }
    setValue(split.address)
    setUser(split.user)
    setPassword(split.password)
    setSignInOpen(true)
  }

  if (storeError) return <ProxyStoreError error={storeError} />
  return (
    <div className="space-y-2 text-left">
      <label htmlFor={inputId} className="block text-xs text-theme-text-secondary">
        HTTP, HTTPS or SOCKS5 proxy for <span className="inline-code break-all">{context}</span>. Used instead of the kubeconfig's proxy-url; your kubeconfig isn't changed. Radar checks the proxy before saving it, then reconnects.
      </label>
      {savedProxyUrl && (
        <p className="text-xs text-theme-text-secondary">
          Saved: <span className="inline-code break-all">{savedProxyUrl}</span>
        </p>
      )}
      <form
        className="space-y-2"
        onSubmit={(e) => {
          e.preventDefault()
          if (value.trim()) submit(joinProxySignIn(value.trim(), user.trim(), password))
        }}
      >
        <Input
          id={inputId}
          value={value}
          disabled={busy}
          onChange={(e) => changeAddress(e.target.value)}
          placeholder="socks5://127.0.0.1:1080 or http://proxy:3128"
          autoComplete="off"
          spellCheck={false}
          className={`w-full ${fieldClass}`}
        />
        <div>
          <button
            type="button"
            aria-expanded={signInOpen}
            aria-controls={`${inputId}-sign-in`}
            onClick={() => setSignInOpen(!signInOpen)}
            className="flex items-center gap-1 text-xs text-theme-text-secondary hover:text-theme-text-primary"
          >
            <CollapseChevron open={signInOpen} className="h-3 w-3" />
            Proxy needs a sign-in
          </button>
          <Collapse open={signInOpen} id={`${inputId}-sign-in`}>
            <div className="flex flex-wrap items-center gap-2 pt-2">
              <Input
                aria-label="Proxy user"
                value={user}
                disabled={busy}
                onChange={(e) => setUser(e.target.value)}
                placeholder="User"
                autoComplete="off"
                spellCheck={false}
                className={`flex-1 min-w-0 ${fieldClass}`}
              />
              <Input
                aria-label="Proxy password"
                type="password"
                value={password}
                disabled={busy}
                onChange={(e) => setPassword(e.target.value)}
                placeholder="Password"
                autoComplete="new-password"
                spellCheck={false}
                className={`flex-1 min-w-0 ${fieldClass}`}
              />
            </div>
          </Collapse>
        </div>
        <div className="flex items-center gap-2">
          <button type="submit" disabled={busy || !value.trim()} className="btn-brand px-3 py-1.5 text-xs rounded-md">
            {save.isPending ? 'Checking…' : savedProxyUrl ? 'Replace' : 'Save'}
          </button>
          {savedProxyUrl && (
            <button
              type="button"
              disabled={busy}
              onClick={() => submit('')}
              className="btn-secondary px-3 py-1.5 text-xs rounded-md"
            >
              Remove
            </button>
          )}
        </div>
      </form>
    </div>
  )
}

/**
 * Every kubeconfig context with its saved proxy, so a cluster can get one
 * before Radar ever connects to it. Saving for the active context reconnects,
 * which ends port forwards and terminals like a context switch does, so it
 * asks first; other contexts use the proxy on the next switch.
 */
export function ClusterProxyList() {
  const { data: contexts } = useContexts()
  const { retry } = useConnection()
  const { tabs } = useDock()
  const [editing, setEditing] = useState<string | null>(null)
  const [pending, setPending] = useState<{ sessions: string; resolve: (ok: boolean) => void } | null>(null)
  if (!contexts?.length) return null
  const storeError = contexts.find((c) => c.proxyError)?.proxyError
  if (storeError) return <ProxyStoreError error={storeError} />
  const sorted = [...contexts].sort((a, b) => Number(b.isCurrent) - Number(a.isCurrent))

  const confirmBeforeSave = async () => {
    // Best effort, like the context switch: an unknown count doesn't block saving.
    const portForwards = await fetchSessionCounts().then((c) => c.portForwards, () => 0)
    const terminals = tabs.filter((t) => t.type === 'terminal').length
    if (portForwards + terminals === 0) return true
    const sessions = [
      portForwards > 0 && pluralize(portForwards, 'port forward'),
      terminals > 0 && pluralize(terminals, 'terminal session'),
    ].filter(Boolean).join(' and ')
    return new Promise<boolean>((resolve) => setPending({ sessions, resolve }))
  }
  const close = (ok: boolean) => {
    pending?.resolve(ok)
    setPending(null)
  }

  return (
    <>
      <ul className="max-h-96 overflow-y-auto rounded-md border border-theme-border divide-y divide-theme-border">
        {sorted.map((c) => (
          <li key={c.name} className="px-3 py-2">
            <div className="flex items-center gap-2 text-sm">
              <Tooltip content={c.name} wrapperClassName="min-w-0"><span className="block truncate text-theme-text-primary">{c.name}</span></Tooltip>
              {c.isCurrent && <span className="shrink-0 text-xs text-theme-text-tertiary">current</span>}
              <span className="ml-auto min-w-0 truncate text-xs text-theme-text-secondary">
                {c.proxyUrl ? <span className="inline-code">{c.proxyUrl}</span> : 'No proxy saved'}
              </span>
              <button
                type="button"
                aria-expanded={editing === c.name}
                onClick={() => setEditing(editing === c.name ? null : c.name)}
                className="shrink-0 text-xs text-accent-text hover:underline"
              >
                {editing === c.name ? 'Close' : c.proxyUrl ? 'Change' : 'Set proxy'}
              </button>
            </div>
            <Collapse open={editing === c.name}>
              <div className="pt-2">
                <ClusterProxyForm
                  context={c.name}
                  savedProxyUrl={c.proxyUrl}
                  confirmBeforeSave={c.isCurrent ? confirmBeforeSave : undefined}
                  onSaved={({ current }) => {
                    setEditing(null)
                    if (current) retry()
                  }}
                />
              </div>
            </Collapse>
          </li>
        ))}
      </ul>
      <ConfirmDialog
        open={pending != null}
        onClose={() => close(false)}
        onConfirm={() => close(true)}
        title="Reconnect to use the proxy?"
        message={`Radar reconnects to this cluster to use the new proxy, which ends ${pending?.sessions ?? 'open sessions'}.`}
        confirmLabel="Save and reconnect"
        variant="warning"
      />
    </>
  )
}
