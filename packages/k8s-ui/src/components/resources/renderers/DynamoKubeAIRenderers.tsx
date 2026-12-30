import { Boxes, Cpu, Layers } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, type ConditionTone } from '../../ui/drawer-components'
import type { ResourceRef } from '../../../types'
import {
  getDynamoComponentDeploymentStatus,
  getDynamoComponentReadyReplicas,
  getDynamoGraphDeploymentStatus,
  getKubeAIDesiredReplicas,
  getKubeAIModelStatus,
  isStaleObservedGeneration,
  stripUrlCredentials,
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

function getDeclaredGraphComponents(spec: any): string[] {
  const names: string[] = []
  const seen = new Set<string>()
  // v1beta1: spec.components[]
  if (Array.isArray(spec?.components)) {
    spec.components.forEach((c: any, idx: number) => {
      const name = (typeof c?.name === 'string' && c.name)
        || (typeof c?.type === 'string' && c.type)
        || `component-${idx}`
      if (!seen.has(name)) {
        seen.add(name)
        names.push(name)
      }
    })
  }
  // v1alpha1: spec.services map
  if (spec?.services && typeof spec.services === 'object' && !Array.isArray(spec.services)) {
    for (const name of Object.keys(spec.services)) {
      if (!seen.has(name)) {
        seen.add(name)
        names.push(name)
      }
    }
  }
  return names
}

export function DynamoGraphDeploymentRenderer({ data }: RendererProps) {
  const status = getDynamoGraphDeploymentStatus(data)
  const stale = isStaleObservedGeneration(data)
  const spec = data?.spec ?? {}
  const statusComponents = data?.status?.components && typeof data.status.components === 'object'
    ? data.status.components
    : data?.status?.services && typeof data.status.services === 'object'
      ? data.status.services
      : null
  const declaredNames = getDeclaredGraphComponents(spec)
  const observedNames = statusComponents ? Object.keys(statusComponents) : []
  const allNames = Array.from(new Set([...declaredNames, ...observedNames]))
  const conditions = Array.isArray(data?.status?.conditions) ? data.status.conditions : []

  return (
    <>
      <Section title="Dynamo Graph Deployment" icon={Layers} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={<span className={clsx('badge-sm', status.color)}>{status.text}</span>}
          />
          {stale && (
            <Property
              label="Rollout"
              value={`Observed generation ${data.status.observedGeneration} / ${data.metadata.generation}`}
            />
          )}
          {spec.backendFramework && (
            <Property label="Backend Framework" value={spec.backendFramework} />
          )}
          {spec.pvcs && Array.isArray(spec.pvcs) && spec.pvcs.length > 0 && (
            <Property label="PVCs" value={spec.pvcs.map((p: any) => p?.name || 'pvc').join(', ')} />
          )}
          {declaredNames.length > 0 && (
            <Property label="Declared Components" value={`${declaredNames.length} (${declaredNames.join(', ')})`} />
          )}
          {observedNames.length > 0 && (
            <Property label="Observed Components" value={`${observedNames.length} / ${allNames.length}`} />
          )}
        </PropertyList>
      </Section>

      {allNames.length > 0 && (
        <Section title="Component Status" icon={Boxes} defaultExpanded>
          <div className="space-y-2 text-xs">
            {allNames.map((name) => {
              const info = statusComponents?.[name]
              const readyText = !info
                ? 'Pending (not yet observed)'
                : typeof info?.readyReplicas === 'number' && typeof info?.replicas === 'number'
                  ? `${info.readyReplicas}/${info.replicas} ready`
                  : typeof info?.availableReplicas === 'number' && typeof info?.replicas === 'number'
                    ? `${info.availableReplicas}/${info.replicas} available`
                    : typeof info?.availableReplicas === 'number'
                      ? `${info.availableReplicas} available`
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
  const stale = isStaleObservedGeneration(data)
  const spec = data?.spec ?? {}
  const componentType = spec.type || spec.componentType
  const replicas = spec.replicas
  const readyReplicas = getDynamoComponentReadyReplicas(data)
  const conditions = Array.isArray(data?.status?.conditions) ? data.status.conditions : []

  return (
    <>
      <Section title="Dynamo Component Deployment" icon={Boxes} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={<span className={clsx('badge-sm', status.color)}>{status.text}</span>}
          />
          {stale && (
            <Property
              label="Rollout"
              value={`Observed generation ${data.status.observedGeneration} / ${data.metadata.generation}`}
            />
          )}
          {componentType && <Property label="Component Type" value={componentType} />}
          {spec.dynamoNamespace && <Property label="Dynamo Namespace" value={spec.dynamoNamespace} />}
          {typeof replicas === 'number' && (
            <Property
              label="Replicas"
              value={typeof readyReplicas === 'number' ? `${readyReplicas}/${replicas} ready` : `${replicas} desired`}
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
  const filePaths = Array.isArray(spec.files)
    ? spec.files.map((f: any) => f?.path).filter((p: any): p is string => typeof p === 'string' && p.length > 0)
    : []
  const specDesired = getKubeAIDesiredReplicas(data)
  const hasObservedReplicas = replicas && (typeof replicas.all === 'number' || typeof replicas.ready === 'number')
  const safeUrl = typeof spec.url === 'string' && spec.url ? stripUrlCredentials(spec.url) : ''

  let replicaDisplay: string | null = null
  if (hasObservedReplicas) {
    const ready = replicas.ready ?? 0
    const all = replicas.all ?? 0
    if (specDesired === undefined) {
      replicaDisplay = `${ready}/${all} ready (observed)`
    } else if (all > specDesired) {
      replicaDisplay = `${ready} ready, ${specDesired} desired (${all} created)`
    } else if (all !== specDesired) {
      replicaDisplay = `${ready}/${specDesired} ready (${all} created)`
    } else {
      replicaDisplay = `${ready}/${specDesired} ready`
    }
  } else if (specDesired !== undefined) {
    replicaDisplay = `${specDesired} desired`
  }

  return (
    <Section title="KubeAI Model" icon={Cpu} defaultExpanded>
      <PropertyList>
        <Property
          label="Status"
          value={<span className={clsx('badge-sm', status.color)}>{status.text}</span>}
        />
        {spec.engine && <Property label="Engine" value={spec.engine} />}
        {safeUrl && <Property label="Model URL" value={<span className="font-mono text-xs break-all">{safeUrl}</span>} />}
        {features.length > 0 && <Property label="Features" value={features.join(', ')} />}
        {spec.resourceProfile && <Property label="Resource Profile" value={spec.resourceProfile} />}
        {replicaDisplay && (
          <Property label="Replicas" value={replicaDisplay} />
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
        {filePaths.length > 0 && (
          <Property label="Mounted Files" value={`${filePaths.join(', ')} (content omitted)`} />
        )}
      </PropertyList>
    </Section>
  )
}
