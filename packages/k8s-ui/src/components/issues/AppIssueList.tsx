import { createContext, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type Ref } from 'react';
import { AlertTriangle, ArrowRight, Boxes } from 'lucide-react';
import { Collapse, CollapseChevron, disclosurePanelId } from '../ui/Collapse';
import type { AppRow } from '../../utils/applications';
import { ISSUE_SEVERITY_TEXT_CLASS, issueTitle } from './severity';
import { ISSUE_SEVERITY_RANK, isIssueSeverity, type IssueSeverity } from './types';

export const AppIssuePanelContext = createContext(false);

type IssueApp = Pick<AppRow, 'key' | 'name'> & { summaryOnly?: boolean };
export type AppIssueLinkRenderer<T> = (appKey: string, label: ReactNode, leadIssue: T) => ReactNode;
type AppIssueListProps<T> = {
  /** Already filtered and sorted in triage order. */
  issues: readonly T[];
  issueKey: (issue: T) => string;
  appForIssue?: (issue: T) => IssueApp | undefined;
  /** Wrap the supplied app name and arrow in the host's detail link, or return null when unavailable. */
  renderAppLink?: AppIssueLinkRenderer<T>;
  /** The URL selection. A pinned issue can be outside the list and still reveal its app. */
  linkedIssueKey?: string;
  linkedAppKey?: string;
  /** Keep a manually opened detail visible if a refresh moves it into overflow. */
  openDetailKey?: string | null;
  renderIssue: (issue: T) => ReactNode;
};

type Group<T> = { app?: IssueApp; issues: T[] };
type DisplayIssue = { severity: string; category: string; reason?: string };

// Also used by IssuesView so viewport enrichment and expanded-row requests only
// see rows that the disclosure actually renders.
export function useAppIssueGroups<T>({ issues, issueKey, appForIssue, linkedIssueKey, linkedAppKey, openDetailKey }: Omit<AppIssueListProps<T>, 'renderIssue'>) {
  const ranked = useMemo(() => {
    const ordered: Group<T>[] = [];
    const apps = new Map<string, Group<T>>();
    for (const issue of issues) {
      const app = appForIssue?.(issue);
      const existing = app && apps.get(app.key);
      if (existing) existing.issues.push(issue);
      else {
        const group = { app, issues: [issue] };
        ordered.push(group);
        if (app) apps.set(app.key, group);
      }
    }
    return ordered.map(group => {
      // Four fit without a disclosure. For longer groups show three, so
      // opening a panel always reveals at least two additional issues.
      const preview = group.app?.summaryOnly && group.issues.length > 1
        ? []
        : group.issues.length <= 4 ? group.issues : group.issues.slice(0, 3);
      return { ...group, preview, overflow: group.issues.slice(preview.length) };
    });
  }, [issues, appForIssue]);

  const linkedGroup = linkedAppKey ?? (linkedIssueKey && ranked.find(group =>
    group.issues.some(issue => issueKey(issue) === linkedIssueKey))?.app?.key);
  // Preserve the detail a reader opened before a refresh moved it into overflow.
  const activeGroup = openDetailKey && openDetailKey !== linkedIssueKey
    ? ranked.find(group => group.overflow.some(issue => issueKey(issue) === openDetailKey))?.app?.key
    : undefined;
  const [expanded, setExpanded] = useState(() => new Set<string>(linkedGroup ? [linkedGroup] : []));
  const [previousLink, setPreviousLink] = useState({ linkedIssueKey, linkedGroup });
  const [previousActiveGroup, setPreviousActiveGroup] = useState(activeGroup);
  if (previousActiveGroup !== activeGroup) {
    setPreviousActiveGroup(activeGroup);
    if (activeGroup && !expanded.has(activeGroup)) setExpanded(previous => new Set(previous).add(activeGroup));
  }
  if (previousLink.linkedIssueKey !== linkedIssueKey || (linkedGroup && previousLink.linkedGroup !== linkedGroup)) {
    setPreviousLink({ linkedIssueKey, linkedGroup });
    if (linkedGroup && !expanded.has(linkedGroup)) setExpanded(previous => new Set(previous).add(linkedGroup));
  }
  const groups = ranked.map(group => {
    const open = !!group.app && expanded.has(group.app.key);
    return { ...group, open, visible: open ? group.issues : group.preview };
  });
  const toggle = (key: string) => {
    setExpanded(previous => {
      const next = new Set(previous);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };
  return { groups, toggle };
}

type Layout<T> = ReturnType<typeof useAppIssueGroups<T>>;

// Defer host row rendering until Collapse mounts the content. A closed panel
// can have many overflow rows, each with its own triage controls.
function IssueContent<T>({ panel, issue, renderIssue }: {
  panel: boolean;
  issue: T;
  renderIssue: (issue: T) => ReactNode;
}) {
  return <AppIssuePanelContext.Provider value={panel}>{renderIssue(issue)}</AppIssuePanelContext.Provider>;
}

export function AppIssueRows<T extends DisplayIssue>({ layout, issueKey, renderIssue, renderAppLink, applicationOverview = false, listRef, onCollapse, blockerRows = [] }: {
  layout: Layout<T>;
  applicationOverview?: boolean;
  renderAppLink?: AppIssueLinkRenderer<T>;
  issueKey: (issue: T) => string;
  renderIssue: (issue: T) => ReactNode;
  listRef?: Ref<HTMLOListElement>;
  onCollapse?: (appKey: string, hidden: readonly T[]) => void;
  blockerRows?: readonly { id: string; severity: IssueSeverity; content: ReactNode }[];
}) {
  const id = useId();
  const focusAfterToggle = useRef<string | null>(null);
  useLayoutEffect(() => {
    if (!focusAfterToggle.current) return;
    const element = document.getElementById(focusAfterToggle.current);
    focusAfterToggle.current = null;
    const target = element?.querySelector<HTMLElement>('[aria-expanded]') ?? element;
    target?.focus({ preventScroll: true });
    target?.scrollIntoView?.({ block: 'nearest' });
  });
  const rows: ReactNode[] = [];
  const blockers = [...blockerRows].sort((a, b) => ISSUE_SEVERITY_RANK[b.severity] - ISSUE_SEVERITY_RANK[a.severity]);
  const appendBlocker = ({ id, content }: (typeof blockers)[number]) => {
    rows.push(<li key={`blocker:${id}`} className="mb-2">{content}</li>);
  };
  let blockerIndex = 0;
  for (const { app, issues, preview, overflow, open } of layout.groups) {
    const severity = issues[0].severity;
    const rank = ISSUE_SEVERITY_RANK[isIssueSeverity(severity) ? severity : 'warning'];
    while (blockerIndex < blockers.length && ISSUE_SEVERITY_RANK[blockers[blockerIndex].severity] >= rank) {
      appendBlocker(blockers[blockerIndex++]);
    }
    const panel = !!app && (applicationOverview || issues.length > 1);
    const headerId = panel && !app.summaryOnly ? disclosurePanelId('app-heading-' + id, app.key) : undefined;
    if (panel && !app.summaryOnly) {
      const Icon = applicationOverview ? AlertTriangle : Boxes;
      const link = applicationOverview ? undefined : renderAppLink?.(app.key, (
        <span title={`Open ${app.name} application`} className="inline-flex min-h-6 max-w-full items-center gap-1">
          <span className="min-w-0 break-words"><span className="sr-only">Open </span>{app.name}<span className="sr-only"> application</span></span>
          <ArrowRight aria-hidden className="h-3 w-3 shrink-0 text-theme-text-secondary" />
        </span>
      ), issues[0]);
      rows.push(
        <li key={`header:${app.key}`} role="presentation"
          className="flex min-w-0 items-center gap-2 rounded-t-xl border border-theme-border bg-theme-elevated px-4 py-[5px]">
          <Icon aria-hidden className="h-4 w-4 shrink-0 text-theme-text-secondary" />
          <h2 id={headerId} className="min-w-0 break-words text-sm font-semibold text-theme-text-primary [&_a]:rounded-sm [&_a:hover]:underline [&_a:focus-visible]:outline">{applicationOverview ? 'Issues' : (link ?? app.name)}</h2>
          {applicationOverview ? (
            <span className="badge-sm h-6 shrink-0 py-0 text-theme-text-secondary">{issues.length}<span className="sr-only">{issues.length === 1 ? ' issue' : ' issues'}</span></span>
          ) : (
            <span className="shrink-0 text-xs text-theme-text-secondary">· {issues.length} issues</span>
          )}
        </li>
      );
    }
    const row = (issue: T, shown: boolean) => {
      const key = issueKey(issue);
      const last = !overflow.length && issue === preview[preview.length - 1];
      return (
        <li key={`issue:${key}`} id={disclosurePanelId(id, key)} data-app-issue-row={shown ? key : undefined}
          tabIndex={shown ? -1 : undefined} aria-describedby={headerId}
          className={panel && app.summaryOnly ? 'border-t border-theme-border bg-theme-surface'
            : panel ? `border-x border-b border-theme-border bg-theme-surface ${last ? 'mb-2 overflow-clip rounded-b-xl' : ''}` : 'mb-2'}>
          <IssueContent panel={panel} issue={issue} renderIssue={renderIssue} />
        </li>
      );
    };
    if (app?.summaryOnly && overflow.length) {
      const panelId = disclosurePanelId('issue-summary-' + id, app.key);
      rows.push(
        <li key={app.key} className="mb-2 overflow-clip rounded-xl border border-theme-border bg-theme-surface">
          <button type="button" aria-expanded={open} aria-controls={panelId}
            className="flex w-full items-center gap-2 px-4 py-3 text-left text-sm font-medium text-theme-text-primary hover:bg-theme-hover focus-visible:outline focus-visible:-outline-offset-2"
            onClick={() => {
              if (open) onCollapse?.(app.key, overflow);
              layout.toggle(app.key);
            }}>
            <CollapseChevron open={open} className="h-4 w-4 shrink-0" />
            <AlertTriangle aria-hidden className="h-4 w-4 shrink-0 text-warning-text" />
            {issues.length} {app.name}
          </button>
          <Collapse id={panelId} open={open} unmountOnExit>
            <ol>{overflow.map(issue => row(issue, open))}</ol>
          </Collapse>
        </li>
      );
      continue;
    }
    rows.push(...preview.map(issue => row(issue, true)));
    if (!app || !overflow.length) continue;
    const overflowId = disclosurePanelId('app-overflow-' + id, app.key);
    rows.push(
      <li key={`overflow:${app.key}`} role="presentation">
        <Collapse id={overflowId} open={open} unmountOnExit>
          <ol role="presentation">{overflow.map(issue => row(issue, open))}</ol>
        </Collapse>
      </li>
    );
    const critical = overflow.filter(issue => issue.severity === 'critical');
    const buttonId = disclosurePanelId('app-disclosure-' + id, app.key);
    rows.push(
      <li key={`disclosure:${app.key}`} role="presentation"
        className="mb-2 overflow-clip rounded-b-xl border-x border-b border-theme-border bg-theme-surface">
        <button type="button" id={buttonId} aria-expanded={open}
          aria-controls={overflowId}
          onClick={() => {
            focusAfterToggle.current = open ? buttonId : disclosurePanelId(id, issueKey(overflow[0]));
            if (open) onCollapse?.(app.key, overflow);
            layout.toggle(app.key);
          }}
          className="flex w-full items-center gap-2 px-4 py-2 text-left text-xs font-medium text-theme-text-secondary hover:bg-theme-hover focus-visible:outline focus-visible:-outline-offset-2">
          <CollapseChevron open={open} className="h-3.5 w-3.5" />
          <span>{open ? 'Show fewer issues' : `Show ${overflow.length} more issues`}{!applicationOverview && <span className="sr-only"> for {app.name}</span>}
            {!open && critical.length > 0 && <span className={ISSUE_SEVERITY_TEXT_CLASS.critical}> · {critical.length} critical{critical.length === 1 && `: ${issueTitle(critical[0])}`}</span>}
          </span>
        </button>
      </li>
    );
  }
  for (; blockerIndex < blockers.length; blockerIndex++) appendBlocker(blockers[blockerIndex]);
  return <ol ref={listRef} className="flex flex-col">{rows}</ol>;
}

/** Keep related issues together and disclose overflow only for longer app panels. */
export function AppIssueList<T extends DisplayIssue>(props: AppIssueListProps<T>) {
  const layout = useAppIssueGroups(props);
  return <AppIssueRows layout={layout} issueKey={props.issueKey} renderAppLink={props.renderAppLink} renderIssue={props.renderIssue} />;
}
