import type { KindListProps } from '../../integrations/resourceHost'
import { useSubstrateStatus, useSubstrateWorkspace } from '../../api/substrateWorkspace'
import { ScreenBody } from '../workspace/layout'
import { PoolsTable } from './SubstrateOverview'
import { SubstrateCoverageNotice, SubstrateHeader, SubstrateScreenGate, SubstrateSourceLine } from './shared'

/**
 * The WorkerPool kind's list joins Kubernetes and Substrate across namespaces.
 */
export function SubstratePoolsKindList({ inspected, onInspect }: KindListProps) {
  const query = useSubstrateWorkspace()
  const status = useSubstrateStatus()
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col bg-theme-base">
      <SubstrateScreenGate query={query} discoveryPending={false} discovered>
        {(data) => (
          <div className="flex min-h-0 flex-1 flex-col">
            <SubstrateHeader title="Pools" intro="Cluster-wide" />
            <ScreenBody>
              <SubstrateCoverageNotice coverage={data.coverage} kinds={['workers', 'actors']} />
              <PoolsTable data={data} onInspect={onInspect} inspected={inspected} />
              <SubstrateSourceLine tier={data.apiTier} status={status.data} />
            </ScreenBody>
          </div>
        )}
      </SubstrateScreenGate>
    </div>
  )
}
