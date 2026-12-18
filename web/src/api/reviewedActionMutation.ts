import { useCallback, useSyncExternalStore } from 'react'
import { useMutation, useQueryClient, type MutationFunction, type QueryClient, type UseMutationOptions } from '@tanstack/react-query'
import { actionOutcomeLocked } from './actions'
import { ApiError } from './client'

export interface ReviewedActionOutcome {
  pending: boolean
  error: Error | null
}

const EMPTY: ReviewedActionOutcome = { pending: false, error: null }

export interface ReviewedActionOutcomeStore {
  get: (key: string) => ReviewedActionOutcome
  set: (key: string, value: ReviewedActionOutcome) => void
  subscribe: (listener: () => void) => () => void
  getVersion: () => number
}

const stores = new WeakMap<QueryClient, ReviewedActionOutcomeStore>()

/**
 * QueryClient-scoped outcome memory shared across reviewed-action flows so
 * closing/remounting a dialog or connection-recovery cache purges cannot unlock
 * a second write while a request is in flight or after an uncertain outcome.
 */
export function getReviewedActionOutcomeStore(client: QueryClient): ReviewedActionOutcomeStore {
  let store = stores.get(client)
  if (!store) {
    const entries = new Map<string, ReviewedActionOutcome>()
    const listeners = new Set<() => void>()
    let version = 0
    store = {
      get: (key) => entries.get(key) ?? EMPTY,
      set: (key, value) => {
        if (value.pending || value.error) entries.set(key, value)
        else entries.delete(key)
        version += 1
        for (const listener of listeners) listener()
      },
      subscribe: (listener) => {
        listeners.add(listener)
        return () => { listeners.delete(listener) }
      },
      getVersion: () => version,
    }
    stores.set(client, store)
  }
  return store
}

export const DEFAULT_OUTCOME_RECOVERY_INSTRUCTION =
  'Inspect the current state in Kubernetes first, then reload this page and review the action again.'

/** Result memory belongs to the host, so dismissing a dialog cannot unlock a second write. */
export function useReviewedActionMutation<Data, Variables extends { request: { reviewedContext: string } }>(
  target: string,
  reviewedContext: string | undefined,
  options: Omit<UseMutationOptions<Data, Error, Variables>, 'mutationFn' | 'mutationKey'> & { mutationFn: MutationFunction<Data, Variables> },
  recoveryInstruction = DEFAULT_OUTCOME_RECOVERY_INSTRUCTION,
) {
  const client = useQueryClient()
  const outcomes = getReviewedActionOutcomeStore(client)
  const keyFor = (context: string | undefined) => JSON.stringify([target, context])
  const key = keyFor(reviewedContext)
  const snapshot = useCallback(() => outcomes.get(key), [outcomes, key])
  // Connection recovery purges query/mutation caches. It must not forget a
  // request still in flight or a result that may already have changed the target.
  const retained = useSyncExternalStore(outcomes.subscribe, snapshot, () => EMPTY)
  const mutation = useMutation<Data, Error, Variables>({
    ...options,
    mutationKey: ['reviewed-action', target, reviewedContext],
    mutationFn: async (variables, context) => {
      const boundKey = keyFor(variables.request.reviewedContext)
      const previous = outcomes.get(boundKey)
      if (previous.error) throw previous.error
      if (previous.pending) throw new ApiError('A write to this target is still in progress. Wait for its result.', 409, { code: 'blocked' })
      outcomes.set(boundKey, { pending: true, error: null })
      let retainedError: Error | null = null
      try {
        return await options.mutationFn(variables, context)
      } catch (error) {
        if (actionOutcomeLocked(error)) {
          const failure = error as Error
          const message = [failure.message, recoveryInstruction].filter(Boolean).join(' ')
          retainedError = failure instanceof ApiError ? new ApiError(message, failure.status, failure.data) : new Error(message)
        }
        throw error
      } finally {
        outcomes.set(boundKey, { pending: false, error: retainedError })
      }
    },
  })
  const acknowledgeOutcome = () => {
    if (outcomes.get(key).error) {
      outcomes.set(key, EMPTY)
      mutation.reset()
    }
  }
  return { ...mutation, isPending: mutation.isPending || retained.pending, outcomeError: retained.error, acknowledgeOutcome }
}
