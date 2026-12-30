import { useCNPGClusterRightsizing } from '../../api/cnpg-rightsizing'
import { RightsizingSection, useRightsizingSource } from '../resource/RightsizingStrip'

export function CNPGRightsizing({ namespace, name }: { namespace: string; name: string }) {
  const source = useRightsizingSource()
  const query = useCNPGClusterRightsizing(namespace, name, source.connected)
  return (
    <RightsizingSection
      state={{ ...source, ...query }}
      note={
        source.connected && !query.error && query.data?.rows.some((row) => row.recommendedRequest) && (
          <p className="mt-3 text-xs text-theme-text-secondary">
            Requests are set in the Cluster's <span className="font-mono">spec.resources</span>. Applying a change can restart every instance, the primary included, and interrupt database connections.
          </p>
        )
      }
    />
  )
}
