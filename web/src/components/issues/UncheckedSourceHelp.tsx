import { Disclosure } from '@skyhook-io/k8s-ui/components/ui/Disclosure'
import { Tooltip } from '../ui/Tooltip'

const listFormat = new Intl.ListFormat('en', { type: 'conjunction' })

export function UncheckedSourceHelp({
  onRetry,
  isRefreshing,
  loadingKinds = [],
}: {
  onRetry: () => void
  isRefreshing: boolean
  loadingKinds?: string[]
}) {
  return (
    <Disclosure
      summary="Why is this shown?"
      className="mt-2 text-left text-xs text-theme-text-secondary"
      summaryClassName="min-h-9 text-accent-text hover:underline"
    >
      <div className="space-y-2 pt-2 leading-5">
        {loadingKinds.length > 0 && (
          <p>
            Radar is still loading {listFormat.format(loadingKinds)} from the cluster. Their issues appear here once
            they load, without a refresh.
          </p>
        )}
        <p>Some checks didn’t return a usable result. Issues found by other checks are still shown.</p>
        <p>Radar checks again automatically. If this keeps happening, check Radar’s connection and access to Kubernetes.</p>
        <button
          type="button"
          onClick={onRetry}
          disabled={isRefreshing}
          className="btn-secondary min-h-9 min-w-32 px-2.5 py-1 font-medium disabled:cursor-not-allowed"
        >
          {isRefreshing ? 'Checking again…' : 'Check again'}
        </button>
      </div>
    </Disclosure>
  )
}

/** A first load that clears on its own, as one quiet line; the kinds wait in a tooltip. */
export function UncheckedLoadingLine({ kinds }: { kinds: string[] }) {
  const what = kinds.length > 0 ? (
    <Tooltip content={`Still loading ${listFormat.format(kinds)}`}>
      <span
        tabIndex={0}
        className="cursor-help underline decoration-dotted underline-offset-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
      >
        some resources
      </span>
    </Tooltip>
  ) : (
    'some resources'
  )
  return <>Still loading {what}, so their issues may not show yet.</>
}
