import { useState } from 'react'
import { Bell, X } from 'lucide-react'
import { CardSection, categoryLabel, type Issue } from '@skyhook-io/k8s-ui'
import {
  dismissCloudHint,
  hideIssueHint,
  isCloudHintDismissed,
  isIssueHintHidden,
  issueHintKey,
  openCloudFunnel,
} from './cloudHints'
import { Tooltip } from '../ui/Tooltip'

// The last section of an expanded issue: an offer to be alerted next time.
// Alerts need something watching the cluster while Radar is closed, which is
// Radar Cloud, and the prompt says so up front. Two ways out: the X hides it on
// this issue for the tab, "Don't show again" hides it on every issue for good.
// Callers gate on useCloudHintsEnabled.
//
// It is a CardSection like every other section of the issue body, so its icon,
// eyebrow and sentence take the same gutter and the same spacing from the
// section above.
export function CloudAlertPrompt({ issue, context }: { issue: Issue; context?: string }) {
  const key = issueHintKey(context, issue.id)
  const [hidden, setHidden] = useState(() => isCloudHintDismissed('alert-issue') || isIssueHintHidden(key))
  if (hidden) return null
  return (
    <CardSection icon={Bell} label="Alerts">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
        <p className="min-w-0 text-sm text-theme-text-secondary">
          Get alerted when this happens again with Radar Cloud.
        </p>
        <div className="ml-auto flex shrink-0 items-center gap-1">
          <button
            type="button"
            onClick={() =>
              openCloudFunnel('alert-issue', {
                intent: 'alert',
                category: categoryLabel(issue.category),
                categoryRaw: issue.category,
                issueId: issue.id,
                kind: issue.kind,
                group: issue.group,
                name: issue.name,
                namespace: issue.namespace,
                context,
              })
            }
            className="whitespace-nowrap rounded-md border border-theme-border px-2.5 py-1 text-xs font-medium text-accent-text transition-colors hover:bg-theme-hover"
          >
            Set up alert
          </button>
          <button
            type="button"
            onClick={() => {
              dismissCloudHint('alert-issue')
              setHidden(true)
            }}
            className="whitespace-nowrap rounded-md px-2 py-1 text-xs text-theme-text-tertiary transition-colors hover:bg-theme-hover hover:text-theme-text-primary"
          >
            Don't show again
          </button>
          <Tooltip content="Hide for this issue" delay={100} wrapperClassName="shrink-0">
            <button
              type="button"
              aria-label="Hide for this issue"
              onClick={() => {
                hideIssueHint(key)
                setHidden(true)
              }}
              className="rounded-md p-1 text-theme-text-tertiary transition-colors hover:bg-theme-hover hover:text-theme-text-primary"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </Tooltip>
        </div>
      </div>
    </CardSection>
  )
}
