import { useId, useState } from 'react'
import { AlertBanner, ConfirmDialog, Input, pluralize, type ContextInfo } from '@skyhook-io/k8s-ui'
import { Collapse, CollapseChevron } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { ApiError, fetchSessionCounts, useContexts, useRemoveUnusedClusterProxy, useSetContextProxy, useUnusedClusterProxies, type UnusedClusterProxy } from '../../api/client'
import { useConnection } from '../../context/ConnectionContext'
import { useToast } from '../ui/Toast'
import { Tooltip } from '../ui/Tooltip'
import { FormSaveActions } from './FormSaveActions'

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

type ProxyIssue = NonNullable<ContextInfo['proxyIssue']>

/** Why Radar isn't using a saved proxy, and what to do about it. */
export function proxyIssueText(issue: ProxyIssue): string {
  const why = {
    invalid: "its saved address isn't valid",
    server_changed: "this cluster's server address changed since it was saved",
    insecure_tls: 'this cluster stopped verifying its certificate since it was saved',
  }[issue]
  return `Radar isn't using this proxy: ${why}. Save it again or remove it.`
}

/**
 * Edits the proxy Radar uses to reach one context's API server, without
 * touching the kubeconfig. The server saves a proxy only after the cluster
 * answered through it; `onSaved` then reconnects.
 */
export function ClusterProxyForm({ context, savedProxyUrl, issue, storeError, onSaved, confirmBeforeSave }: {
  context: string
  /** The saved proxy without credentials, as the context list reports it. */
  savedProxyUrl?: string
  /** Why Radar doesn't use the saved proxy, where the caller doesn't say so itself. */
  issue?: ProxyIssue
  /** Why Radar can't read its saved proxies, as the context list reports it. */
  storeError?: string
  onSaved?: (result: { current: boolean }) => void
  /** Resolves false to cancel the save or removal, e.g. when reconnecting would end open sessions. */
  confirmBeforeSave?: (removing: boolean) => Promise<boolean>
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
  const [confirmingRemove, setConfirmingRemove] = useState(false)
  const [done, setDone] = useState<string>()
  // The address waiting for the user to accept a cluster that doesn't verify its certificate.
  const [unverified, setUnverified] = useState<string | null>(null)
  const dirty = !!(value.trim() || user || password)
  const clear = () => {
    setValue('')
    setUser('')
    setPassword('')
  }
  const submit = async (proxyUrl: string) => {
    if (busy) return
    setDone(undefined)
    if (confirmBeforeSave) {
      setConfirming(true)
      const confirmed = await confirmBeforeSave(!proxyUrl).finally(() => setConfirming(false))
      if (!confirmed) return
    }
    await send(proxyUrl, false)
  }
  // Awaited here, not in the mutation's per-call callbacks: those are dropped
  // when Settings closes mid-save, and the reconnect in onSaved must still run.
  const send = async (proxyUrl: string, acknowledgeInsecureTls: boolean) => {
    let result
    try {
      result = await save.mutateAsync({ name: context, proxyUrl, acknowledgeInsecureTls })
    } catch (err) {
      if (err instanceof ApiError && err.data?.error_code === 'insecure_tls_unconfirmed') setUnverified(proxyUrl)
      return
    }
    clear()
    setDone(!proxyUrl ? 'Removed' : result.current ? 'Saved' : 'Saved. Radar uses it the next time it connects to this cluster.')
    onSaved?.(result)
  }
  // A pasted or typed sign-in moves to its own fields, where the password is masked.
  const changeAddress = (next: string) => {
    setDone(undefined)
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
      {issue && <p role="alert" className="text-xs text-warning-text">{proxyIssueText(issue)}</p>}
      {savedProxyUrl && (
        <p className="text-xs text-theme-text-secondary">
          Saved: <span className="inline-code break-all">{savedProxyUrl}</span>
        </p>
      )}
      <label htmlFor={inputId} className="block text-sm font-medium text-theme-text-primary">Proxy address</label>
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
        <p className="text-xs text-theme-text-tertiary">
          HTTP, HTTPS or SOCKS5. Radar uses it to reach <span className="inline-code break-all">{context}</span> instead of any proxy in your kubeconfig, which isn't changed.
        </p>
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
                onChange={(e) => { setDone(undefined); setUser(e.target.value) }}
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
                onChange={(e) => { setDone(undefined); setPassword(e.target.value) }}
                placeholder="Password"
                autoComplete="new-password"
                spellCheck={false}
                className={`flex-1 min-w-0 ${fieldClass}`}
              />
            </div>
          </Collapse>
        </div>
        <FormSaveActions
          dirty={dirty}
          busy={busy}
          canSave={!!value.trim()}
          onSave={() => submit(joinProxySignIn(value.trim(), user.trim(), password))}
          onDiscard={() => {
            clear()
            save.reset()
          }}
          feedback={done ? { tone: 'success', message: done } : undefined}
          error={unverified == null ? save.error?.message : undefined}
        />
        {savedProxyUrl && (
          <button type="button" disabled={busy} onClick={() => setConfirmingRemove(true)} className="text-xs text-accent-text hover:underline">
            Remove saved proxy
          </button>
        )}
      </form>
      <ConfirmDialog
        open={confirmingRemove}
        onClose={() => setConfirmingRemove(false)}
        onConfirm={() => {
          setConfirmingRemove(false)
          submit('')
        }}
        title="Remove the saved proxy?"
        message={`Radar will reach ${context} without a saved proxy. Your kubeconfig isn't changed.`}
        confirmLabel="Remove proxy"
        showWarning={false}
      />
      <ConfirmDialog
        open={unverified != null}
        onClose={() => {
          setUnverified(null)
          save.reset()
        }}
        onConfirm={() => {
          const proxyUrl = unverified
          setUnverified(null)
          if (proxyUrl != null) send(proxyUrl, true)
        }}
        title="This cluster doesn't verify its certificate"
        message={`${context} skips certificate checks, so this proxy can read what Radar sends to it, including a sign-in token. Radar tests the proxy before saving, which already sends it.`}
        confirmLabel="Test and save"
        variant="warning"
        showWarning={false}
      />
    </div>
  )
}

type ReconnectAction = 'save' | 'remove' | 'reconnect'

const reconnectCopy: Record<ReconnectAction, { title: string; how: string; confirm: string; anyway: string }> = {
  save: { title: 'Reconnect to use the proxy?', how: 'to use the new proxy', confirm: 'Save and reconnect', anyway: 'Saving' },
  remove: { title: 'Reconnect without the proxy?', how: 'without the proxy', confirm: 'Remove and reconnect', anyway: 'Removing' },
  reconnect: { title: 'Reconnect now?', how: 'to use what is saved', confirm: 'Reconnect', anyway: 'Reconnecting' },
}

/**
 * Every kubeconfig context with its saved proxy, so a cluster can get one
 * before Radar ever connects to it. Saving for the active context reconnects,
 * which ends port forwards and terminals like a context switch does, so it
 * asks first; other contexts use the proxy on the next switch. A row also says
 * when Radar doesn't use what is saved, or when the connection hasn't picked
 * it up. Saved proxies whose context is gone are listed below, since they can
 * only be removed.
 */
export function ClusterProxyList() {
  const { data: contexts } = useContexts()
  const { retry, connection, isRetrying } = useConnection()
  const { showError } = useToast()
  const [editing, setEditing] = useState<string | null>(null)
  const [pending, setPending] = useState<{ sessions: string; action: ReconnectAction; resolve: (ok: boolean) => void } | null>(null)
  // A leftover can outlive every context, so it stays removable with none left.
  if (!contexts?.length) return contexts ? <UnusedClusterProxies /> : null
  const storeError = contexts.find((c) => c.proxyError)?.proxyError
  if (storeError) return <ProxyStoreError error={storeError} />
  const sorted = [...contexts].sort((a, b) => Number(b.isCurrent) - Number(a.isCurrent))

  const confirmReconnect = async (action: ReconnectAction) => {
    // Like the context switch: the server's counts cover every tab, and an
    // unknown count doesn't block saving but is never read as "nothing open".
    let counts
    try {
      counts = await fetchSessionCounts()
    } catch {
      showError('Could not check active sessions', `${reconnectCopy[action].anyway} anyway. Reconnecting ends any open port forwards or terminals.`)
      return true
    }
    if (counts.portForwards + counts.execSessions === 0) return true
    const sessions = [
      counts.portForwards > 0 && pluralize(counts.portForwards, 'port forward'),
      counts.execSessions > 0 && pluralize(counts.execSessions, 'terminal session'),
    ].filter(Boolean).join(' and ')
    return new Promise<boolean>((resolve) => setPending({ sessions, action, resolve }))
  }
  const close = (ok: boolean) => {
    pending?.resolve(ok)
    setPending(null)
  }
  const copy = reconnectCopy[pending?.action ?? 'save']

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
            {c.proxyIssue && <p role="alert" className="pt-1 text-xs text-warning-text">{proxyIssueText(c.proxyIssue)}</p>}
            {/* Hidden while Radar reconnects: a save for this cluster is briefly pending by design. */}
            {c.isCurrent && c.proxyPending && connection.state === 'connected' && !isRetrying && (
              <p className="pt-1 text-xs text-warning-text">
                The current connection still uses the previous setting.{' '}
                <button
                  type="button"
                  onClick={async () => {
                    if (await confirmReconnect('reconnect')) retry()
                  }}
                  className="text-accent-text hover:underline"
                >
                  Reconnect
                </button>
              </p>
            )}
            <Collapse open={editing === c.name}>
              <div className="pt-2">
                <ClusterProxyForm
                  context={c.name}
                  savedProxyUrl={c.proxyUrl}
                  confirmBeforeSave={c.isCurrent ? (removing) => confirmReconnect(removing ? 'remove' : 'save') : undefined}
                  onSaved={({ current }) => {
                    if (current) retry()
                  }}
                />
              </div>
            </Collapse>
          </li>
        ))}
      </ul>
      <UnusedClusterProxies />
      <ConfirmDialog
        open={pending != null}
        onClose={() => close(false)}
        onConfirm={() => close(true)}
        title={copy.title}
        message={`Radar reconnects to this cluster ${copy.how}, which ends ${pending?.sessions ?? 'open sessions'}.`}
        confirmLabel={copy.confirm}
        variant="warning"
      />
    </>
  )
}

/** Saved proxies no kubeconfig context would use: a leftover can hold a password, so it must be removable. */
function UnusedClusterProxies() {
  const { data: unused } = useUnusedClusterProxies()
  const remove = useRemoveUnusedClusterProxy()
  const [selected, setSelected] = useState<UnusedClusterProxy | null>(null)
  if (!unused?.length) return null
  return (
    <div className="space-y-1 pt-2">
      <p className="text-xs text-theme-text-secondary">
        Saved for a kubeconfig entry Radar doesn't see now.
      </p>
      <ul className="rounded-md border border-theme-border divide-y divide-theme-border">
        {unused.map((entry) => (
          <li key={entry.id} className="flex items-center gap-2 px-3 py-2 text-xs">
            <span className="min-w-0 truncate inline-code">{entry.proxyUrl || 'No address'}</span>
            <button
              type="button"
              disabled={remove.isPending}
              aria-label={`Remove saved proxy ${entry.proxyUrl}`}
              onClick={() => { remove.reset(); setSelected(entry) }}
              className="ml-auto shrink-0 text-accent-text hover:underline disabled:opacity-50"
            >
              Remove
            </button>
          </li>
        ))}
      </ul>
      {remove.error && <p role="alert" className="text-xs text-semantic-error">{remove.error.message}</p>}
      <ConfirmDialog
        open={!!selected}
        onClose={() => setSelected(null)}
        onConfirm={() => {
          if (selected) remove.mutate(selected.id)
          setSelected(null)
        }}
        title="Remove the saved proxy?"
        message={`Removes ${selected?.proxyUrl || 'this entry'} and any password saved with it. A cluster in a kubeconfig Radar isn't using now may still need it.`}
        confirmLabel="Remove proxy"
        showWarning={false}
      />
    </div>
  )
}
