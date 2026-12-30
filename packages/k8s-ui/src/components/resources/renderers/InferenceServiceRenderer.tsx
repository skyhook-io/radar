import { Activity, Boxes, GitBranch, Layers } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { healthToSeverity } from '../../../utils/badge-colors'
import { Badge } from '../../ui/Badge'
import {
  AlertBanner,
  ConditionsSection,
  type ConditionTone,
  Property,
  PropertyList,
  ResourceLink,
  Section,
} from '../../ui/drawer-components'
import {
  getInferenceServiceDeploymentMode,
  getInferenceServiceModelFormat,
  getInferenceServiceStatus,
  isInferenceServiceStopped,
  isInferenceServiceStopRequested,
} from '../resource-utils-kserve'

export interface InferenceServiceRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function inferenceServiceConditionTone(resource: any, condition: any): ConditionTone {
  if (condition.type === 'Stopped') {
    if (condition.status === 'False') return 'unknown'
    if (condition.status === 'True') {
      return isInferenceServiceStopRequested(resource) ? 'unknown' : 'warning'
    }
    return 'unknown'
  }
  if (condition.status === 'False' && condition.reason === 'Stopped' && isInferenceServiceStopRequested(resource)) {
    return 'unknown'
  }
  if (condition.status === 'True') return 'ok'
  if (condition.status === 'False') return 'warning'
  return 'unknown'
}

export function InferenceServiceRenderer({ data, onNavigate }: InferenceServiceRendererProps) {
  const status = data.status ?? {}
  const spec = data.spec ?? {}
  const conditions = Array.isArray(status.conditions) ? status.conditions : []
  const badge = getInferenceServiceStatus(data)
  const deploymentMode = getInferenceServiceDeploymentMode(data)
  const isModelMesh = deploymentMode === 'ModelMesh'
  const stopped = isInferenceServiceStopped(data)
  const stopRequested = isInferenceServiceStopRequested(data)

  const namespace = data.metadata?.namespace
  const modelFormat = getInferenceServiceModelFormat(data)
  const storageUri = spec.predictor?.model?.storageUri
  const servingRuntimeName = status.servingRuntimeName
  const clusterServingRuntimeName = status.clusterServingRuntimeName
  const declaredRuntime = !servingRuntimeName && !clusterServingRuntimeName ? spec.predictor?.model?.runtime : undefined

  const modelStatus = !isModelMesh ? status.modelStatus : undefined
  const transitionStatus = modelStatus?.transitionStatus
  const targetModelState = modelStatus?.states?.targetModelState
  const lastFailure = modelStatus?.lastFailureInfo

  const components = !isModelMesh ? status.components : undefined
  const componentEntries = (['predictor', 'transformer', 'explainer'] as const)
    .map((key) => ({ key, value: components?.[key] }))
    .filter((entry) => entry.value && typeof entry.value === 'object')

  const canaries: any[] = !isModelMesh && Array.isArray(status.canaryStatuses) ? status.canaryStatuses : []

  // NOTE: InferenceService.status.observedGeneration is copied by KServe from
  // whichever child Deployment or Knative Service reconciled last — NEVER compare
  // it against metadata.generation to emit a lag banner.

  return (
    <>
      {stopped && (
        <AlertBanner
          variant="info"
          title="Serving stopped by request"
          message="Annotation serving.kserve.io/stop=true is set and KServe reports the service stopped."
        />
      )}

      {!stopped && transitionStatus === 'BlockedByFailedLoad' && (
        <AlertBanner
          variant="error"
          title="Model failed to load"
          message={
            lastFailure?.reason
              ? `KServe reported BlockedByFailedLoad (${lastFailure.reason}). See Predictor Model State below for details.`
              : 'KServe reported transitionStatus BlockedByFailedLoad.'
          }
        />
      )}

      {!stopped && transitionStatus === 'InvalidSpec' && (
        <AlertBanner
          variant="error"
          title="Invalid model specification"
          message="KServe reported transitionStatus InvalidSpec; check the model format, storage URI, and runtime configuration."
        />
      )}

      <Section title="Serving Overview" icon={Activity} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={<Badge severity={healthToSeverity(badge.level)} size="sm">{badge.text}</Badge>}
          />
          <Property label="Deployment Mode" value={deploymentMode} />
          {status.url && <Property label="URL" value={status.url} />}
          {modelFormat !== '-' && <Property label="Model Format" value={modelFormat} />}
          {storageUri && <Property label="Storage URI" value={storageUri} />}
          {servingRuntimeName && (
            <Property
              label="Serving Runtime"
              value={
                <ResourceLink
                  kind="servingruntimes"
                  group="serving.kserve.io"
                  namespace={namespace}
                  name={servingRuntimeName}
                  onNavigate={onNavigate}
                />
              }
            />
          )}
          {clusterServingRuntimeName && (
            <Property
              label="Cluster Serving Runtime"
              value={
                <ResourceLink
                  kind="clusterservingruntimes"
                  group="serving.kserve.io"
                  name={clusterServingRuntimeName}
                  onNavigate={onNavigate}
                />
              }
            />
          )}
          {declaredRuntime && (
            <Property label="Declared Runtime" value={declaredRuntime} />
          )}
          {stopRequested && (
            <Property label="Stop Annotation" value="serving.kserve.io/stop=true" />
          )}
        </PropertyList>
        {isModelMesh && (
          <p className="mt-2 text-xs text-theme-text-tertiary">
            ModelMesh status is managed by a separate controller; KServe predictor model state and revision splits do not apply.
          </p>
        )}
      </Section>

      {modelStatus && (transitionStatus || targetModelState || lastFailure) && (
        <Section title="Predictor Model State" icon={Boxes} defaultExpanded>
          <PropertyList>
            {transitionStatus && (
              <Property
                label="Transition Status"
                value={
                  <Badge
                    severity={
                      transitionStatus === 'UpToDate'
                        ? 'success'
                        : transitionStatus === 'BlockedByFailedLoad' || transitionStatus === 'InvalidSpec'
                          ? 'error'
                          : 'warning'
                    }
                    size="sm"
                  >
                    {transitionStatus}
                  </Badge>
                }
              />
            )}
            {targetModelState && (
              <Property label="Target Model State" value={targetModelState} />
            )}
          </PropertyList>
          {lastFailure && (lastFailure.reason || lastFailure.message || lastFailure.exitCode != null) && (
            <div className="mt-3 rounded border border-theme-border bg-theme-elevated/40 p-2.5 text-xs space-y-1">
              <div className="font-medium text-theme-text-primary">
                Last recorded load failure{lastFailure.reason ? `: ${lastFailure.reason}` : ''}
                {lastFailure.exitCode != null ? ` (exit ${lastFailure.exitCode})` : ''}
              </div>
              {lastFailure.message && (
                <p className="whitespace-pre-wrap break-words text-theme-text-secondary">
                  {lastFailure.message}
                </p>
              )}
              <p className="text-[11px] text-theme-text-tertiary">
                Retained by KServe across recovery and later transitions (cleared only on stop); this may describe an earlier attempt rather than the current revision.
              </p>
            </div>
          )}
        </Section>
      )}

      {componentEntries.length > 0 && (
        <Section title="Components & Revisions" icon={GitBranch} defaultExpanded>
          <div className="space-y-3">
            {componentEntries.map(({ key, value }) => {
              const traffic: any[] = Array.isArray(value.traffic) ? value.traffic : []
              return (
                <div key={key} className="rounded border border-theme-border bg-theme-elevated/40 p-2.5 space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-xs font-semibold capitalize text-theme-text-primary">{key}</span>
                    {value.url && <span className="truncate font-mono text-[11px] text-theme-text-tertiary">{value.url}</span>}
                  </div>
                  <PropertyList>
                    {value.latestReadyRevision && (
                      <Property label="Last Ready Revision" value={value.latestReadyRevision} />
                    )}
                    {value.latestCreatedRevision && (
                      <Property label="Latest Created Revision" value={value.latestCreatedRevision} />
                    )}
                    {value.latestRolledoutRevision && (
                      <Property label="Latest Rolled-Out Revision" value={value.latestRolledoutRevision} />
                    )}
                    {value.previousRolledoutRevision && (
                      <Property label="Previous Rolled-Out Revision" value={value.previousRolledoutRevision} />
                    )}
                  </PropertyList>
                  {traffic.length > 0 && (
                    <div className="space-y-1">
                      <div className="text-[11px] font-medium text-theme-text-tertiary">
                        Configured Traffic Split (declared route weights, not measured requests)
                      </div>
                      <div className="space-y-1">
                        {traffic.slice(0, 8).map((t: any, idx: number) => (
                          <div key={`${t.revisionName || t.tag || idx}`} className="flex items-center justify-between gap-2 text-xs">
                            <span className="truncate font-mono text-theme-text-secondary">
                              {t.revisionName || (t.latestRevision ? 'latestReadyRevision' : 'revision')}
                              {t.tag ? ` (${t.tag})` : ''}
                            </span>
                            <span className="shrink-0 font-mono text-theme-text-primary">
                              {t.percent != null ? `${t.percent}%` : '—'}
                            </span>
                          </div>
                        ))}
                      </div>
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        </Section>
      )}

      {canaries.length > 0 && (
        <Section title="Standard-Mode Canaries" icon={Layers} defaultExpanded>
          <div className="space-y-1.5">
            {canaries.slice(0, 8).map((c: any) => (
              <div key={c.name} className="flex items-center justify-between gap-2 rounded border border-theme-border bg-theme-elevated/40 px-2.5 py-1.5 text-xs">
                <span className="font-mono text-theme-text-primary">{c.name}</span>
                <div className="flex items-center gap-2">
                  {c.trafficPercent != null && (
                    <span className="font-mono text-theme-text-secondary">{c.trafficPercent}% configured</span>
                  )}
                  <Badge severity={c.ready === true ? 'success' : c.ready === false ? 'warning' : 'neutral'} size="sm">
                    {c.ready === true ? 'Ready' : c.ready === false ? 'Not Ready' : 'Unknown'}
                  </Badge>
                </div>
              </div>
            ))}
          </div>
          <p className="mt-2 text-xs text-theme-text-tertiary">
            Canary readiness reflects an available canary Deployment replica; traffic percentage is declared spec intent, not measured requests.
          </p>
        </Section>
      )}

      <ConditionsSection
        conditions={conditions}
        getConditionTone={(c) => inferenceServiceConditionTone(data, c)}
        defaultExpanded
      />
    </>
  )
}
