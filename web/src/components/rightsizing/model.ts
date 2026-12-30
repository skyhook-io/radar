import type { RightsizingScanResponse } from '../../api/client'
import {
  compareScanResults,
  workloadResultRows,
  type RightsizingResultRow,
  isSizingSystemNamespace,
} from '@skyhook-io/k8s-ui/components/rightsizing/results-model'
import { buildWorkloadPath } from '../../utils/navigation'
import { cnpgClusterFullPath } from '../cnpg/paths'

export type { ScanClass } from '@skyhook-io/k8s-ui/components/rightsizing/results-model'

export interface RightsizingScanRow extends RightsizingResultRow {
  system: boolean
  group?: string
}

/** Where a row's recommendation is shown on its workload's own page. */
export function scanRowPath(row: Pick<RightsizingScanRow, 'kind' | 'group' | 'namespace' | 'name'>, ctx?: string): string {
  return row.group === 'postgresql.cnpg.io'
    ? `${cnpgClusterFullPath(row.namespace, row.name, ctx, 'performance')}&section=rightsizing`
    : `${buildWorkloadPath({ kind: row.kind, namespace: row.namespace, name: row.name })}?tab=cost`
}

export function flattenScanResults(scan: RightsizingScanResponse): RightsizingScanRow[] {
  return (scan.workloads ?? [])
    .flatMap((workload) =>
      workloadResultRows(workload).map((row) => ({
        ...row,
        group: workload.group,
        system: isSizingSystemNamespace(row.namespace),
      })),
    )
    .sort(compareScanResults)
}
