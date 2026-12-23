import { CORE_RESOURCES, canonicalResourceGroup } from './api-resources'
import { skeletonTemplates } from './skeleton-templates'

export interface SkeletonOptions {
  /** The version the cluster serves, such as `v1`. Without it: the starter's or built-in kind's own. */
  version?: string
  /** Whether the kind is namespaced, from discovery. Without it: as built in, else true. Starters have their own scope. */
  namespaced?: boolean
  /** The namespace to create in, and of a binding's service account. Without it: the starter's own, else `default`. */
  namespace?: string
}

// Namespace names that YAML would otherwise read as a number, boolean or null.
const NEEDS_QUOTES = /^(\d.*|true|false|yes|no|on|off|y|n|null)$/

/**
 * Starter YAML for a kind. Pass what discovery says about it: a starter is only
 * used at the version it was written for. Any other kind gets a bare manifest
 * with `<group>` and `<version>` for what is not known, and `spec: <spec>`,
 * because some policy kinds read a missing spec as "deny everything".
 */
export function getSkeletonYaml(kind: string, group?: string, { version, namespaced, namespace }: SkeletonOptions = {}): string {
  // An empty group with a version is a core kind outside the built-in table.
  const resolvedGroup = canonicalResourceGroup(kind, group) ?? (group === '' && version ? '' : '<group>')
  const template = skeletonTemplates[`${resolvedGroup}/${kind}`]
  if (template && (!version || template.startsWith(`apiVersion: ${apiVersionOf(resolvedGroup, version)}\n`))) {
    if (!namespace) return template
    return template.replace(/^( +)namespace: .*$/gm, (_, indent) => `${indent}namespace: ${yamlNamespace(namespace)}`)
  }

  const builtin = CORE_RESOURCES.find(r => r.kind === kind && r.group === resolvedGroup)
  const apiVersion = apiVersionOf(resolvedGroup, version ?? builtin?.version ?? (resolvedGroup ? '<version>' : 'v1'))
  const manifest = `apiVersion: ${apiVersion}
kind: ${kind}
metadata:
  name: my-${kind.toLowerCase()}`
  const scope = (namespaced ?? builtin?.namespaced ?? true) ? `\n  namespace: ${yamlNamespace(namespace || 'default')}` : ''
  return `${manifest}${scope}
# Put this kind's own fields here. Not every kind has a spec.
spec: <spec>`
}

function apiVersionOf(group: string, version: string): string {
  return group ? `${group}/${version}` : version
}

function yamlNamespace(namespace: string): string {
  return NEEDS_QUOTES.test(namespace) ? JSON.stringify(namespace) : namespace
}

// Strips cluster-managed metadata from a resource YAML for duplication.
export function cleanYamlForDuplicate(yamlContent: string): string {
  const lines = yamlContent.split('\n')
  const result: string[] = []
  let skipUntilDedent = false
  let skipIndent = 0

  const stripTopLevelKeys = new Set([
    'status:',
  ])

  const stripMetadataKeys = new Set([
    'resourceVersion:',
    'uid:',
    'creationTimestamp:',
    'generation:',
    'managedFields:',
    'selfLink:',
  ])

  const stripAnnotationKeys = [
    'kubectl.kubernetes.io/last-applied-configuration:',
  ]

  let inMetadata = false
  let inAnnotations = false
  let metadataIndent = 0
  let annotationsIndent = 0

  for (const line of lines) {
    const trimmed = line.trimStart()
    const indent = line.length - trimmed.length

    // Handle skip mode (for multi-line values like managedFields or status)
    if (skipUntilDedent) {
      if (indent > skipIndent || trimmed === '' || trimmed.startsWith('-')) {
        continue
      }
      skipUntilDedent = false
    }

    // Track metadata section
    if (trimmed === 'metadata:') {
      inMetadata = true
      metadataIndent = indent
      result.push(line)
      continue
    }

    if (inMetadata && indent <= metadataIndent && trimmed !== '' && trimmed !== 'metadata:') {
      inMetadata = false
      inAnnotations = false
    }

    // Track annotations within metadata
    if (inMetadata && trimmed === 'annotations:') {
      inAnnotations = true
      annotationsIndent = indent
      result.push(line)
      continue
    }

    if (inAnnotations && indent <= annotationsIndent && trimmed !== '' && trimmed !== 'annotations:') {
      inAnnotations = false
    }

    // Strip top-level keys (status)
    if (indent === 0 && stripTopLevelKeys.has(trimmed.split(' ')[0])) {
      skipUntilDedent = true
      skipIndent = indent
      continue
    }

    // Strip metadata keys
    if (inMetadata && !inAnnotations) {
      const key = trimmed.split(' ')[0]
      if (stripMetadataKeys.has(key)) {
        if (key === 'managedFields:') {
          skipUntilDedent = true
          skipIndent = indent
        }
        continue
      }
      // Clear the name value (user needs to provide a new one)
      if (trimmed.startsWith('name:')) {
        result.push(line.replace(/name:.*/, 'name: '))
        continue
      }
    }

    // Strip specific annotations
    if (inAnnotations) {
      const shouldStrip = stripAnnotationKeys.some(key => trimmed.startsWith(key))
      if (shouldStrip) {
        continue
      }
    }

    result.push(line)
  }

  return result.join('\n')
}
