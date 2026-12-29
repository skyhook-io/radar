import type { ReactNode } from 'react'
import { Layers } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import { apiVersionToGroup } from '../../../utils/navigation'
import { fluxChart, fluxKinds, isClusterTemplate, sourceExpression, sourceLabel, sourceNamespace, sourceUrl } from '../../gitops/sveltos-source'
import { WithTooltip } from '../../ui/Tooltip'
import { Disclosure } from '../../ui/Disclosure'
import { Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'

type Context = { profileNamespace?: string; onNavigate?: (ref: ResourceRef) => void }
type Source = {
  kind?: string
  apiVersion?: string
  namespace?: string
  name?: string
  optional?: boolean
  remoteURL?: { url: string }
  deploymentType?: string
  path?: string
  components?: string[]
  targetNamespace?: string
  values?: string | Record<string, string>
  valuesFrom?: Source[]
}

export function sourceField(value: string, inButton = false) {
  if (!sourceExpression(value)) return sourceLabel(value)
  return <WithTooltip tip={value}>
    <span tabIndex={inButton ? undefined : 0} aria-label={value} className="cursor-help underline decoration-dotted">{sourceLabel(value)}</span>
  </WithTooltip>
}

function Reference({ source, context }: { source: Source; context: Context }) {
  const { kind, name, apiVersion } = source
  const namespace = sourceNamespace(context.profileNamespace, source.namespace)
  const flux = kind && fluxKinds.includes(kind)
  const group = apiVersion ? apiVersionToGroup(apiVersion) : flux ? 'source.toolkit.fluxcd.io' : ''
  const knownSource = flux ? group === 'source.toolkit.fluxcd.io' : !group && (kind === 'ConfigMap' || kind === 'Secret')
  const canLink = kind && name && namespace && knownSource &&
    !isClusterTemplate(namespace) && !isClusterTemplate(name)
  return <>
    {source.remoteURL ? sourceField(sourceUrl(source.remoteURL.url)) : canLink
      ? <ResourceLink kind={kind} namespace={namespace} name={name} group={group} label={`${kind} ${namespace}/${name}`}
          className="text-left [overflow-wrap:anywhere]" onNavigate={context.onNavigate} />
      : <>{kind} {namespace && <>{sourceField(namespace)}/</>}{name && sourceField(name)}{!namespace && knownSource && ' · In each matching cluster’s namespace'}</>}
    {source.path && <> · {sourceField(source.path)}</>}
    {source.deploymentType === 'Local' && <strong> · Management cluster</strong>}
    {source.optional && <span className="text-theme-text-secondary"> · Optional</span>}
  </>
}

function hasInlineValues(source: Source) {
  return typeof source.values === 'string'
    ? source.values.trim().length > 0
    : !!source.values && Object.keys(source.values).length > 0
}

function Values({ source, context }: { source: Source; context: Context }) {
  const inline = hasInlineValues(source)
  if (!inline && !source.valuesFrom?.length) return null
  return <div className="text-theme-text-secondary">
    {inline && <div>Inline values in YAML</div>}
    {source.valuesFrom?.map((ref, i) => <div key={i}>Values from <Reference source={ref} context={context} /></div>)}
  </div>
}

type HelmChart = Source & {
  chartName?: string
  chartVersion?: string
  releaseName: string
  releaseNamespace: string
  repositoryURL: string
  repositoryName?: string
  helmChartAction?: string
}

function Chart({ chart, context, expanded }: { chart: HelmChart; context: Context; expanded: boolean }) {
  const uninstall = chart.helmChartAction === 'Uninstall'
  const url = sourceUrl(chart.repositoryURL || chart.repositoryName || '')
  const count = Number(hasInlineValues(chart)) + (chart.valuesFrom?.length ?? 0)
  const collapsible = !expanded && !uninstall && !!(url || count)
  const field = (value: string) => sourceField(value, collapsible)
  const release = <>{chart.releaseNamespace && <>{field(chart.releaseNamespace)}/</>}{field(chart.releaseName || '')}</>
  if (uninstall) return <strong>Uninstall release {release}</strong>
  const flux = fluxChart(url)
  const heading = flux ? <>Release {release}{flux.path && <> · {field(flux.path)}</>}</>
    : <>{field(sourceUrl(chart.chartName || ''))} {field(chart.chartVersion || '')} → release {release}</>
  const details = <div className="text-theme-text-secondary">
    {flux ? <Reference source={{ ...flux, path: undefined }} context={context} /> : url && <div>Repository {sourceField(url)}</div>}
    <Values source={chart} context={context} />
  </div>
  if (!collapsible) return <><strong>{heading}</strong>{details}</>
  return <Disclosure summary={<span className="min-w-0 font-medium">
    {heading}
    {count > 0 && <span className="text-xs text-theme-text-secondary"> · Values ({count})</span>}
  </span>}>
    <div className="pl-5">{details}</div>
  </Disclosure>
}

function Group<T>({ label, items, children }: { label?: string; items?: T[]; children: (item: T) => ReactNode }) {
  if (!items?.length) return null
  return <div>
    {label && <h4 className="text-xs font-medium text-theme-text-tertiary">{label} ({items.length})</h4>}
    <ul className="divide-y divide-theme-border">{items.map((item, i) => <li key={i} className="py-1.5">{children(item)}</li>)}</ul>
  </div>
}

export function SveltosContents({ spec, profileNamespace, onNavigate }: Context & { spec: any }) {
  const context = { profileNamespace, onNavigate }
  const helmCharts: HelmChart[] = spec.helmCharts ?? []
  const policyRefs: Source[] = spec.policyRefs ?? []
  const kustomizationRefs: Source[] = spec.kustomizationRefs ?? []
  const templateResourceRefs: { identifier: string; resource: Source; optional?: boolean }[] = spec.templateResourceRefs ?? []
  const patchesFrom: Source[] = spec.patchesFrom ?? []
  const { healthMonitoring } = spec
  const checks = [
    ['Before deployment', spec.preDeployChecks], ['After deployment', spec.validateHealths],
    ['Before deletion', spec.preDeleteChecks], ['After deletion', spec.postDeleteChecks],
  ] as const
  const monitoring = healthMonitoring?.enabled
  const additional = !profileNamespace && healthMonitoring?.healthChecks
  const sections = [
    templateResourceRefs.length && 'Template inputs',
    (patchesFrom.length || spec.patches?.length) && 'Patches',
    (spec.driftExclusions?.length || monitoring || checks.some(([, items]) => items?.length)) && 'Checks',
  ].filter(Boolean)
  const onlyInputs = sections.length === 1 && templateResourceRefs.length > 0
  const title = onlyInputs ? `Template inputs (${templateResourceRefs.length})` : sections.join(' · ')
  return <>
    <Section title="Deployment sources" icon={Layers}>
      <div className="space-y-3 text-sm [overflow-wrap:anywhere]">
        {!helmCharts.length && !policyRefs.length && !kustomizationRefs.length && 'No sources configured'}
        <Group label="Helm charts" items={helmCharts}>{chart =>
          <Chart chart={chart} context={context} expanded={helmCharts.length === 1} />}
        </Group>
        <Group label="Policies" items={policyRefs}>{ref => <Reference source={ref} context={context} />}</Group>
        <Group label="Kustomize" items={kustomizationRefs}>{ref => <>
          <Reference source={ref} context={context} />
          <div className="text-theme-text-secondary">
            {ref.targetNamespace && <div>Target namespace {sourceField(ref.targetNamespace)}</div>}
            {ref.components?.map((component, i) => <div key={i}>Component {sourceField(component)}</div>)}
            <Values source={ref} context={context} />
          </div>
        </>}</Group>
      </div>
    </Section>
    {sections.length > 0 && <Section title={title} icon={Layers}>
      <div className="space-y-2 text-sm [overflow-wrap:anywhere]">
        <Group label={onlyInputs ? undefined : 'Template inputs'} items={templateResourceRefs}>{ref => <>
          {ref.identifier} · <Reference source={{ ...ref.resource, optional: ref.optional }} context={context} />
        </>}</Group>
        <Group label="Patches from" items={patchesFrom}>{ref => <Reference source={ref} context={context} />}</Group>
        <PropertyList>
          {spec.patches?.length > 0 && <Property label="Inline patches" value={spec.patches.length} />}
          {checks.map(([label, items]) => items?.length > 0 && <Property key={label} label={label}
            value={<>{items.length} · {items.map((check: { name: string }, i: number) =>
              <span key={i}>{i > 0 && ', '}{sourceField(check.name)}</span>)}</>} />)}
          {monitoring && <Property label="Health monitoring" value={<>
            {healthMonitoring.defaultChecks !== false ? 'Default checks' : !additional?.length && 'No checks configured'}
            {profileNamespace && healthMonitoring.healthChecks?.length > 0 && <div>Only ClusterProfiles can use additional checks.</div>}
            {additional?.length > 0 && <div>
              Additional checks ({additional.length}) · {additional.join(', ')}
            </div>}
          </>} />}
          {spec.driftExclusions?.length > 0 && <Property label="Drift exclusions" value={spec.driftExclusions.length} />}
        </PropertyList>
      </div>
    </Section>}
  </>
}
