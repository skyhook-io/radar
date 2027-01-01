import { Section } from '../../ui/drawer-components'

interface FluxIgnoreRulesProps {
  title: string
  note: string
  // How to show the path "", which means the whole object only to helm-controller.
  emptyPath?: string
  rules?: Array<{ paths?: string[]; target?: Record<string, string> }>
}

export function FluxIgnoreRules({ title, note, emptyPath = '""', rules }: FluxIgnoreRulesProps) {
  if (!rules?.length) return null
  return (
    <Section title={`${title} (${rules.length})`} defaultExpanded={true}>
      <p className="mb-2 text-xs text-theme-text-tertiary">{note}</p>
      <div className="space-y-2">
        {rules.map((rule, idx) => (
          <div key={idx} className="card-inner text-sm">
            <div className="break-words text-theme-text-primary">
              {Object.entries(rule.target ?? {}).map(([field, value]) => `${field}: ${value}`).join(' · ') || 'All objects'}
            </div>
            {rule.paths?.map((path) => (
              <code key={path} className="mt-0.5 block break-all font-mono text-xs text-theme-text-secondary">{path || emptyPath}</code>
            ))}
          </div>
        ))}
      </div>
    </Section>
  )
}
