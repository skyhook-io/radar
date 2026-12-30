import { useEffect, useRef } from 'react'
import type { ResourceActionClientAdapter } from '@skyhook-io/k8s-ui'

export const supports = (adapter: ResourceActionClientAdapter, actionId: string) =>
  adapter.support === 'supported' && adapter.supportsAction(actionId)

// The list names the object it saw by UID; an older Radar doesn't, and then the name alone binds.
export const isReplaced = (expectedUid: string | undefined, uid: string | undefined) => !!expectedUid && !!uid && uid !== expectedUid

// radarRefusal is set when Radar, not the person's own permissions, refuses the action.
export function accessItemState(loading: boolean, access: string | undefined, radarRefusal: string | undefined, loadError: boolean, verb: string, subject = 'this') {
  if (loading) return { pending: true }
  if (loadError) return { disabled: true, disabledReason: `Couldn't read this resource to ${verb} it.` }
  if (access !== 'allowed') {
    return {
      disabled: true,
      disabledReason: radarRefusal ?? (access === 'denied' ? `You don't have permission to ${verb} ${subject}.` : `Couldn't check your permission to ${verb} ${subject}.`),
    }
  }
  return {}
}

/** Starts the session once its target is known, and reports when the dialog has closed. */
export function useDialogLifetime(ready: boolean, open: boolean, onDone: () => void, start: () => void) {
  const started = useRef(false)
  const wasOpen = useRef(false)
  useEffect(() => {
    if (!ready || started.current) return
    started.current = true
    start()
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once, when the target is first known
  }, [ready])
  useEffect(() => {
    if (open) wasOpen.current = true
    else if (wasOpen.current) onDone()
  }, [open, onDone])
}
