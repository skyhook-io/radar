import { Suspense } from 'react'
import { Braces } from 'lucide-react'
import { PaneLoader } from '@skyhook-io/k8s-ui'
import type { ResourceHost } from '../../../integrations/resourceHost'
import { lazyNamed } from '../../../utils/lazyNamed'
import { CustomResourceDefinitionRenderer } from '../renderers/CustomResourceDefinitionRenderer'

const LazyCRDSchemaTab = lazyNamed(() => import('./CRDSchemaTab'), 'CRDSchemaTab')

export const crdResourceHost: ResourceHost = {
  id: 'crd',
  resources: [{ name: 'customresourcedefinitions', group: 'apiextensions.k8s.io' }],
  renderers: { CustomResourceDefinitionRenderer },
  detailSlots: resource => ({ extraTabs: [{
    id: 'schema', label: 'Schema', icon: <Braces className="h-4 w-4" />, after: 'overview',
    render: () => (
      <Suspense fallback={<PaneLoader label="Loading…" className="flex-1" />}>
        <LazyCRDSchemaTab name={resource.name} />
      </Suspense>
    ),
  }] }),
}
