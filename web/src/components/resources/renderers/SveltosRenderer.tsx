import { useQuery } from '@tanstack/react-query'
import { SveltosRenderer as Base, type SveltosProps } from '@skyhook-io/k8s-ui/components/resources/renderers/SveltosRenderers'
import { SVELTOS_CLUSTER_GROUP, configurationName, summaryOwner, SVELTOS_CONFIG_GROUP } from '@skyhook-io/k8s-ui/components/resources/resource-utils-sveltos'
import { goneRecheckInterval, isForbiddenError, isNotFoundError, resourceQueryOptions, useRadarFeature } from '../../../api/client'
import { installations, type RecordStatus } from '@skyhook-io/k8s-ui/components/resources/renderers/SveltosInstalled'

export function SveltosRenderer(props: SveltosProps) {
  if (props.data.kind === 'ClusterSummary' || props.data.kind === 'SveltosCluster' || props.data.kind === 'Cluster') return <WithInventory {...props} />
  return <Base {...props} />
}

function WithInventory(props: SveltosProps) {
  const { data, active = true } = props
  const summary = data.kind === 'ClusterSummary'
  const namespace = summary ? data.spec?.clusterNamespace : data.metadata.namespace
  const name = summary ? data.spec?.clusterName : data.metadata.name
  const type = summary ? data.spec?.clusterType : data.kind === 'Cluster' ? 'Capi' : 'Sveltos'
  const owner = summary && summaryOwner(data)
  const enabled = active && !!namespace && !!name && (summary
    ? !!owner && (type === 'Capi' || type === 'Sveltos')
    : !!props.facts?.results && !props.facts.results.unavailable)
  const { support, blockedReason } = useRadarFeature('sveltosInventory')
  const pull = data.kind === 'SveltosCluster' && data.spec?.pullMode
  const readable = enabled && !pull && support === 'supported' && !blockedReason
  const record = useQuery({
    ...resourceQueryOptions<{ status?: RecordStatus }>('clusterconfigurations', namespace, name && type && configurationName(type, name), SVELTOS_CONFIG_GROUP),
    enabled: readable, retry: false, refetchInterval: inventoryInterval,
  })
  const entries = !readable || record.error ? [] : installations(record.data?.resource.status)
  const matches = summary ? entries.filter(e => e.kind === owner?.kind && e.name === owner.name) : entries
  const checkMode = readable && summary && type === 'Sveltos' && !matches.length && (record.isSuccess || isNotFoundError(record.error))
  const cluster = useQuery({
    ...resourceQueryOptions<{ spec?: { pullMode?: boolean } }>('sveltosclusters', namespace, name, SVELTOS_CLUSTER_GROUP),
    enabled: checkMode, retry: false, refetchInterval: inventoryInterval,
  })
  if (!enabled) return <Base {...props} inventory={active && summary ? { notice: 'Couldn’t identify the profile or cluster.' } : undefined} />
  const notice = pull || (checkMode && cluster.isSuccess && cluster.data.resource.spec?.pullMode) ? 'Sveltos keeps no installation list in pull mode.'
    : blockedReason ? blockedReason
    : support === 'unsupported' ? 'Upgrade Radar to see Sveltos installation records.'
    : isForbiddenError(record.error) ? 'No permission to see what Sveltos installed here.'
    : record.error && !isNotFoundError(record.error) ? 'Couldn’t load the installation record.'
    : record.isPending || (checkMode && cluster.isPending) ? 'Loading installation record…' : undefined
  return <Base {...props} inventory={{ notice, entries: matches }} />
}

function inventoryInterval(query: { state: { error: unknown } }) {
  return goneRecheckInterval(query, query.state.error ? false : 30_000)
}
