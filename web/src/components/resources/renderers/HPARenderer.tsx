import { useEffect } from 'react'
import { focusManager, useQueryClient } from '@tanstack/react-query'
import { HPARenderer as BaseHPARenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/HPARenderer'
import { isNotFoundError } from '../../../api/client'
import { HPACharts } from '../../resource/HPACharts'
import type { HPADiagnosis } from '@skyhook-io/k8s-ui'

interface HPARendererProps {
  data: any
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
  hpaDiagnosis?: HPADiagnosis
}

const REFRESH_MS = 15_000

// The diagnosis reads the target's newest pod, and a new or resized pod sends no
// event for the HPA. The controller itself checks every 15s. The timer lives
// here, not on the query, so the YAML view keeps its search and selection.
function useDiagnosisRefresh(namespace: string, name: string, diagnosed: boolean) {
  const client = useQueryClient()
  useEffect(() => {
    if (!diagnosed) return
    const timer = setInterval(() => {
      if (!focusManager.isFocused()) return
      void client.refetchQueries({
        queryKey: ['resource'],
        type: 'active',
        predicate: ({ queryKey: [, kind, ns, n], state }) =>
          (kind === 'horizontalpodautoscalers' || kind === 'hpas') && ns === namespace && n === name && !isNotFoundError(state.error),
      }, { cancelRefetch: false })
    }, REFRESH_MS)
    return () => clearInterval(timer)
  }, [client, namespace, name, diagnosed])
}

export function HPARenderer({ data, onNavigate, hpaDiagnosis }: HPARendererProps) {
  useDiagnosisRefresh(data.metadata?.namespace, data.metadata?.name, Boolean(hpaDiagnosis))
  return (
    <BaseHPARenderer
      data={data}
      onNavigate={onNavigate}
      hpaDiagnosis={hpaDiagnosis}
      extraSections={<HPACharts data={data} />}
    />
  )
}
