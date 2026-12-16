import { createContext, useContext, useEffect, useRef, useState } from 'react'
import { isFetchError, isUserTokenRequiredError } from '../../types/fetch-error'

type SecretRef = { namespace: string; name: string; uid: string; resourceVersion: string }
type Scope = { key: string } | { all: true }
export type RevealSecret = (target: SecretRef, scope: Scope, signal: AbortSignal) => Promise<Record<string, string>>

const SecretRevealContext = createContext<RevealSecret | null>(null)
export const SecretRevealProvider = SecretRevealContext.Provider

// The shared UI also runs in hosts that supply full objects. Radar marks
// withheld values with null, including empty strings and binary values.
export function hasMaskedSecretData(resource: any): boolean {
  return resource?.kind === 'Secret' && resource.apiVersion === 'v1' &&
    Object.values(resource.data ?? {}).some(value => value === null)
}

export function secretRevisionKey(resource: any): string {
  const meta = resource?.metadata
  return JSON.stringify([meta?.namespace, meta?.name, meta?.uid, meta?.resourceVersion])
}

// Call from a component keyed by the Secret revision. Never place a reveal
// in a query cache or act on a late response after switching resources.
export function useSecretReveal() {
  const reveal = useContext(SecretRevealContext)
  const request = useRef<AbortController | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => () => request.current?.abort(), [])

  async function load(target: SecretRef, scope: Scope) {
    if (!reveal) {
      setError('This view cannot reveal Secret values.')
      return
    }
    if (request.current) return
    const controller = new AbortController()
    request.current = controller
    setBusy(true)
    setError('')
    try {
      const values = await reveal(target, scope, controller.signal)
      if (!controller.signal.aborted) return values
    } catch (e) {
      if (!controller.signal.aborted) {
        const status = isFetchError(e) ? e.status : undefined
        setError(status === 401 || isUserTokenRequiredError(e) ? 'Sign in again to reveal Secret values.'
          : status === 429 ? 'Too many requests. Wait a moment and try again.'
          : status === 409 ? 'This Secret changed. Refresh before revealing values.'
          : status === 403 ? 'You do not have permission to reveal this Secret.'
          : 'Could not load Secret values. Refresh and try again.')
      }
    } finally {
      request.current = null
      setBusy(false)
    }
  }

  return { load, busy, error }
}
