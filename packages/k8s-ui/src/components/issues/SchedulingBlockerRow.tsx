import { AlertOctagon, AlertTriangle, ArrowRight } from 'lucide-react';
import { Badge } from '../ui/Badge';
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse';
import { SeverityRail } from '../ui/SeverityRail';
import { ResourceLine } from './ResourceLine';
import { ISSUE_SEVERITY_BADGE_CLASS, ISSUE_SEVERITY_LABEL, ISSUE_SEVERITY_RAIL_CLASS, ISSUE_SEVERITY_TEXT_CLASS } from './severity';
import { subjectRef, type Issue, type IssueResourceRef, type SchedulingBlockerSummary } from './types';

export function SchedulingBlockerRow({
  blocker, clusterLabel, open, onToggle, workloads, status, visibility, onRetry,
  loadingMore, onLoadMore, resourceHref, onResourceClick, isNew,
}: {
  blocker: SchedulingBlockerSummary;
  clusterLabel?: string;
  open: boolean;
  onToggle: () => void;
  workloads: readonly Issue[];
  status: 'loading' | 'incomplete' | 'ready';
  visibility?: string;
  onRetry: () => void;
  loadingMore: boolean;
  onLoadMore?: () => void;
  resourceHref?: (ref: IssueResourceRef) => string;
  onResourceClick?: (ref: IssueResourceRef) => void;
  isNew?: boolean;
}) {
  const disclosure = useDisclosure(open);
  const { severity, affected_workloads: count } = blocker;
  const Icon = severity === 'critical' ? AlertOctagon : AlertTriangle;
  return (
    <article className="relative isolate rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
      <SeverityRail open={false} className={ISSUE_SEVERITY_RAIL_CLASS[severity]} />
      <div className="overflow-hidden rounded-[11px]">
        <button type="button" {...disclosure.buttonProps} onClick={onToggle}
          className="flex w-full items-center gap-3 px-3 py-2.5 text-left hover:bg-theme-hover focus-visible:outline focus-visible:-outline-offset-2">
          <Icon aria-hidden className={`h-4 w-4 shrink-0 ${ISSUE_SEVERITY_TEXT_CLASS[severity]}`} />
          <span className="min-w-0 flex-1">
            <span className="block break-words text-sm font-semibold text-theme-text-primary">
              No node has <code>{blocker.blocker.key}={blocker.blocker.value || '""'}</code>
            </span>
            <span className="block text-xs text-theme-text-secondary">
              Scheduling blocker · {count.toLocaleString()} {count === 1 ? 'workload' : 'workloads'} affected{clusterLabel ? ` · ${clusterLabel}` : ''}
            </span>
          </span>
          {isNew && <Badge tone="note" size="sm">New</Badge>}
          <span className={`badge-sm shrink-0 ${ISSUE_SEVERITY_BADGE_CLASS[severity]}`}>{ISSUE_SEVERITY_LABEL[severity]}</span>
          <CollapseChevron open={open} className="h-4 w-4" />
        </button>
        <Collapse id={disclosure.panelId} open={open} mountLazily>
          <div className="border-t border-theme-border px-3 py-2 text-sm">
            <h3 className="mb-1 px-2 text-xs font-semibold text-theme-text-secondary">Affected workloads</h3>
            {status === 'loading' ? (
              <p role="status" className="px-2 py-1 text-xs text-theme-text-secondary">Loading workloads…</p>
            ) : status === 'incomplete' ? (
              <div className="flex flex-wrap items-center gap-2 px-2 py-1 text-xs text-theme-text-secondary">
                <p>The workload list could not be verified.</p>
                <button type="button" onClick={onRetry} className="text-accent-text underline">Retry workloads</button>
              </div>
            ) : workloads.length === 0 ? (
              <p className="px-2 py-1 text-xs text-theme-text-secondary">No matching workloads in the latest read.</p>
            ) : null}
            {visibility && <p className="px-2 py-1 text-xs text-theme-text-secondary">Limited visibility — {visibility}</p>}
            <ul className="divide-y divide-theme-border">
              {workloads.map(issue => (
                <ResourceLine key={issue.id} compact refForLink={subjectRef(issue)}
                  resourceHref={resourceHref} onResourceClick={onResourceClick} ResourceLinkIcon={ArrowRight} />
              ))}
            </ul>
            {onLoadMore && (
              <div className="mt-2 flex items-center gap-2 px-2 text-xs text-theme-text-secondary">
                <button type="button" disabled={loadingMore} onClick={onLoadMore}
                  className="rounded-md border border-theme-border px-2 py-1 font-medium text-accent-text hover:bg-theme-hover disabled:opacity-50">
                  {loadingMore ? 'Loading workloads…' : 'Load more workloads'}
                </button>
                <span>{workloads.length.toLocaleString()} loaded</span>
              </div>
            )}
          </div>
        </Collapse>
      </div>
    </article>
  );
}
