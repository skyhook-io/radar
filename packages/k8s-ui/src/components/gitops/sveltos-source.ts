import { redactKagentURLsInText } from '../resources/resource-utils-kagent'
import { stripUrlCredentials } from '../resources/resource-utils-dynamo-kubeai'

export const fluxKinds = ['GitRepository', 'OCIRepository', 'Bucket']

// Any part of a templated URL can hold credentials, but they always need one of these characters.
function mayHoldCredentials(value: string) {
  return isClusterTemplate(value) && /[@?#]/.test(value)
}

export function sourceExpression(value: string) {
  if (isClusterTemplate(value) && !mayHoldCredentials(value)) return value
}

// Sveltos quotes the whole template or patch it failed on, which can be inline Helm values.
export function controllerText(message: string) {
  const text = message
    .replace(/(error executing template )"(?:[^"\\]|\\.)*"/g, '$1(input hidden)')
    .replace(/(failed to unmarshal patch )[\s\S]*/, '$1(input hidden)')
  return mayHoldCredentials(text) ? 'Message hidden because it may contain credentials.' : redactKagentURLsInText(text)
}

export function sourceUrl(url: string) {
  if (mayHoldCredentials(url)) return 'Set per cluster'
  return isClusterTemplate(url) ? url : stripUrlCredentials(url)
}

export function fluxChart(url: string) {
  // A template can contain slashes that don't separate the parts of the reference.
  const expressions: string[] = []
  const pieces = url.split('}}')
  const rest = pieces.pop()
  const masked = pieces.map(piece => {
    const start = piece.indexOf('{{')
    return start < 0 ? piece + '}}' : `${piece.slice(0, start)}{{${expressions.push(piece.slice(start) + '}}') - 1}}}`
  }).join('') + rest
  const restore = (part: string) => part.replace(/{{(\d+)}}/g, (_, index) => expressions[index])
  const match = /^([a-z]+):\/\/([^/]*)\/([^/]+)(?:\/(.*))?$/is.exec(masked)
  if (!match) return
  const kind = fluxKinds.find(kind => kind.toLowerCase() === match[1].toLowerCase())
  if (kind) return { kind, namespace: restore(match[2]), name: restore(match[3]), path: match[4] && restore(match[4]) }
}

export function sourceNamespace(profileNamespace: string | undefined, namespace?: string) {
  return profileNamespace ?? namespace
}

export function isClusterTemplate(value: string) {
  return value.includes('{{')
}

export function sourceLabel(value: string) {
  return isClusterTemplate(value) ? 'Set per cluster' : value
}

export function profileSource(spec: any, profileNamespace?: string) {
  const chart = spec.helmCharts?.[0]
  const ref = spec.policyRefs?.[0] ?? spec.kustomizationRefs?.[0]
  const url = sourceUrl(chart ? chart.repositoryURL || chart.repositoryName || '' : ref?.remoteURL?.url || '')
  const flux = chart ? fluxChart(url) : undefined
  const sources = [spec.helmCharts, spec.policyRefs, spec.kustomizationRefs]
    .reduce((n, refs) => n + (refs?.length ?? 0), 0)
  if (!sources) return { repository: '', path: '' }
  let repository = ''
  let parts: string[]
  let separator = ' · '
  if (chart?.helmChartAction === 'Uninstall') {
    repository = 'Uninstall'
    parts = [chart.releaseNamespace, chart.releaseName]
    separator = '/'
  } else if (chart && !flux) {
    repository = url
    parts = [sourceUrl(chart.chartName || ''), chart.chartVersion]
  } else {
    const source = flux ?? ref
    repository = flux ? flux.name : url || ref?.name || ''
    const namespace = sourceNamespace(profileNamespace, source?.namespace)
    parts = url && !flux ? [] : [source?.kind, namespace || 'Each cluster’s namespace']
    if (source?.path) parts.push(source.path)
  }
  const details = parts.filter(Boolean)
  function path(display: (value: string) => string) {
    const first = details.map(display).join(separator)
    return [first, sources > 1 && `+${sources - 1} more`].filter(Boolean).join(' · ')
  }
  const title = (value: string) => sourceExpression(value) || sourceLabel(value)
  return {
    repository: sourceLabel(repository), path: path(sourceLabel),
    repositoryTitle: title(repository), pathTitle: path(title),
  }
}
