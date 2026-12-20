import { Boxes, Cpu, Layers } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, type ConditionTone } from '../../ui/drawer-components'
import type { ResourceRef } from '../../../types'
import {
  getDynamoComponentDeploymentStatus,
  getDynamoGraphDeploymentStatus,
  getKubeAIModelStatus,
} from '../resource-utils-dynamo-kubeai'

interface RendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

function standardConditionTone(condition: any): ConditionTone {
  const status = String(condition?.status ?? '')
  if (status === 'True') return 'ok'
  if (status === 'False') return 'fail'
  return 'unknown'
}

export function DynamoGraphDeploymentRenderer({ data }: RendererProps) {
  const status = getDynamoGraphDeploymentStatus(data)
  const spec = data?.spec ?? {}
  const statusComponents = data?.status?.components && typeof data.status.components === 'object'
    ? data.status.components
    : data?.status?.services && typeof data.status.services === 'object'
      ? data.status.services
      : null
  const specServices = spec.services && typeof spec.services === 'object' ? Object.keys(spec.services) : []
  const componentNames = statusComponents ? Object.keys(statusComponents) : specServices
  const conditions = Array.isArray(data?.status?.conditions) ? data.status.conditions : []

  return (
    <>
      <Section title="Dynamo Graph Deployment" icon={Layers} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={<span className={clsx('badge-sm', status.color)}>{status.text}</span>}
          />
          {spec.backendFramework && (
            <Property label="Backend Framework" value={spec.backendFramework} />
          )}
          {spec.pvcs && Array.isArray(spec.pvcs) && spec.pvcs.length > 0 && (
            <Property label="PVCs" value={spec.pvcs.map((p: any) => p?.name || 'pvc').join(', ')} />
          )}
          {componentNames.length > 0 && (
            <Property label="Components" value={`${componentNames.length} (${componentNames.join(', ')})`} />
          )}
        </PropertyList>
      </Section>

      {statusComponents && Object.keys(statusComponents).length > 0 && (
        <Section title="Component Status" icon={Boxes} defaultExpanded>
          <div className="space-y-2 text-xs">
            {Object.entries(statusComponents).map(([name, info]: [string, any]) => {
              const readyText = typeof info?.readyReplicas === 'number' && typeof info?.replicas === 'number'
                ? `${info.readyReplicas}/${info.replicas} ready`
                : info?.state || (info?.ready === true ? 'Ready' : info?.ready === false ? 'Not ready' : 'Observed')
              return (
                <div
                  key={name}
                  className="flex items-center justify-between rounded border border-theme-border bg-theme-surface/50 px-2.5 py-1.5"
                >
                  <span className="font-medium text-theme-text-primary">{name}</span>
                  <span className="font-mono text-theme-text-secondary">{readyText}</span>
                </div>
              )
            })}
          </div>
        </Section>
      )}

      {conditions.length > 0 && (
        <ConditionsSection conditions={conditions} getConditionTone={standardConditionTone} />
      )}
    </>
  )
}

export function DynamoComponentDeploymentRenderer({ data }: RendererProps) {
  const status = getDynamoComponentDeploymentStatus(data)
  const spec = data?.spec ?? {}
  const replicas = spec.replicas
  const readyReplicas = data?.status?.readyReplicas
  const conditions = Array.isArray(data?.status?.conditions) ? data.status.conditions : []

  return (
    <>
      <Section title="Dynamo Component Deployment" icon={Boxes} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={<span className={clsx('badge-sm', status.color)}>{status.text}</span>}
          />
          {spec.componentType && <Property label="Component Type" value={spec.componentType} />}
          {spec.dynamoNamespace && <Property label="Dynamo Namespace" value={spec.dynamoNamespace} />}
          {typeof replicas === 'number' && (
            <Property
              label="Replicas"
              value={typeof readyReplicas === 'number' ? `${readyReplicas}/${replicas} ready` : String(replicas)}
            />
          )}
        </PropertyList>
      </Section>

      {conditions.length > 0 && (
        <ConditionsSection conditions={conditions} getConditionTone={standardConditionTone} />
      )}
    </>
  )
}

export function KubeAIModelRenderer({ data }: RendererProps) {
  const status = getKubeAIModelStatus(data)
  const spec = data?.spec ?? {}
  const replicas = data?.status?.replicas
  const cacheLoaded = data?.status?.cache?.loaded
  const features = Array.isArray(spec.features) ? spec.features : []
  const envNames = spec.env && typeof spec.env === 'object' ? Object.keys(spec.env) : []

  return (
    <Section title="KubeAI Model" icon={Cpu} defaultExpanded>
      <PropertyList>
        <Property
          label="Status"
          value={<span className={clsx('badge-sm', status.color)}>{status.text}</span>}
        />
        {spec.engine && <Property label="Engine" value={spec.engine} />}
        {spec.url && <Property label="Model URL" value={<span className="font-mono text-xs break-all">{spec.url}</span>} />}
        {features.length > 0 && <Property label="Features" value={features.join(', ')} />}
        {spec.resourceProfile && <Property label="Resource Profile" value={spec.resourceProfile} />}
        {replicas && (
          <Property label="Replicas" value={`${replicas.ready ?? 0}/${replicas.all ?? 0} ready`} />
        )}
        {(spec.minReplicas !== undefined || spec.maxReplicas !== undefined) && (
          <Property
            label="Autoscaling Bounds"
            value={`min ${spec.minReplicas ?? 0} · max ${spec.maxReplicas ?? 'unbounded'}`}
          />
        )}
        {typeof cacheLoaded === 'boolean' && (
          <Property label="Model Cache" value={cacheLoaded ? 'Loaded' : 'Not loaded'} />
        )}
        {envNames.length > 0 && (
          <Property label="Environment Keys" value={`${envNames.join(', ')} (values omitted)`} />
        )}
      </PropertyList>
    </Section>
  )
}
