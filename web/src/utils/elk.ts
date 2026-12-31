import type { ELK } from 'elkjs/lib/elk.bundled.js'

// ELK is 1.5 MB; load it with the first graph layout, not with the app.
let elkPromise: Promise<ELK> | null = null
export function loadElk(): Promise<ELK> {
  elkPromise ??= import('elkjs/lib/elk.bundled.js')
    .then(({ default: ELKImpl }) => new ELKImpl({ algorithms: ['layered'] }))
    .catch((err) => {
      // Let a later layout try again where the browser refetches failed
      // modules. Chromium caches the failure until reload, so there the
      // graph stays unavailable until the user reloads.
      elkPromise = null
      throw err
    })
  return elkPromise
}
