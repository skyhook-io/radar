import { AppIssuePanelContext, AppIssueRows, useAppIssueGroups, type AppIssueLinkRenderer } from './AppIssueList';
import type { AppRow } from '../../utils/applications';
import { IssueGuidance, issueGuidanceSummary } from './IssueGuidance'
import { summarizeSchedulerMessage } from '../resources/resource-primitives'
import { issueRowKey } from './issue-row-key'
export { issueRowKey } from './issue-row-key'
import { Fragment, useContext, useEffect, useMemo, useRef, useState, type ComponentType, type ReactNode } from 'react';
import { AlertOctagon, AlertTriangle, ArrowRight, CircleCheck, Clock, Eraser, ExternalLink, FileText, History, Layers, Terminal, Workflow, Zap } from 'lucide-react';
import { CardSection, ClusterName, Disclosure, EmptyState, KIND_CHIP_CLASS, TerminalBlock } from '../ui';
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse';
import { Tooltip } from '../ui/Tooltip';
import { formatCompactAge, formatRelativeAgeTime } from '../../utils/format';
import { issueReasonLabel } from '../../utils/issue-reason-labels';
import { diagnosticRoleLabel, diagnosticFactLabel, confidenceTitle, incidentParentLabel } from './diagnostic';
import { issueFirstSeenTitle, issueResourceCreatedTitle, issueTimingForDisplay } from './issue-timing';
import {
  ISSUE_SEVERITY_BADGE_CLASS,
  ISSUE_SEVERITY_COMPACT_SURFACE_CLASS,
  ISSUE_SEVERITY_HEADER_BAND_CLASS,
  ISSUE_SEVERITY_LABEL,
  ISSUE_SEVERITY_RAIL_CLASS,
  ISSUE_SEVERITY_ROW_HOVER_CLASS,
  ISSUE_SEVERITY_SOLID_CLASS,
  ISSUE_SEVERITY_TEXT_CLASS,
  issueTitle,
  groupBadgeClass,
  groupLabel,
} from './severity';
import {
  compareIssues,
  issueMessageParts,
  issueOccurrence,
  memberRef,
  subjectRef,
  type Issue,
  type IssueAffected,
  type IssueConditionalCleanup,
  type IssueResourceRef,
  type IssueRowChange,
  type IssueSeverity,
} from './types';
import { SEVERITY_RAIL_HEADER_INSET_CLASS, SeverityRail } from '../ui/SeverityRail';
import { ResourceLine } from './ResourceLine';
import { IssueRecentChanges, changeAgo, recentChangesReplaceChangeContext, type IssueCrashEvidence, type IssueExpansion, type IssueTimelineLinks } from './IssueRecentChanges';
import { crashLogsActionLabel, crashRunLabel, crashSelectionHeading } from '../resources/renderers/CrashLogExcerpt';
import { rowChangeVerb } from './change-verb';

// Leading severity glyph — the at-a-glance severity cue on every row: critical =
// octagon (stop), warning = triangle.
const ISSUE_SEVERITY_ICON: Record<IssueSeverity, ComponentType<{ className?: string }>> = {
  critical: AlertOctagon,
  warning: AlertTriangle,
};

// An out-of-contract severity the backend might emit is coerced to this tier
// once, up front (normalizeIssueSeverity), so the icon AND every color map
// (text/rail/band/pill) resolve together — a raw miss would crash the icon and
// silently drop the tint everywhere else.
const ISSUE_SEVERITY_FALLBACK: IssueSeverity = 'warning';
// Object.hasOwn (not `in`) so inherited keys like "toString" don't slip past.
const normalizeIssueSeverity = (s: IssueSeverity): IssueSeverity =>
  Object.hasOwn(ISSUE_SEVERITY_ICON, s) ? s : ISSUE_SEVERITY_FALLBACK;

export interface IssuesViewProps {
  /** Grouped live issues — one row per subject+category. Typically flattened
   *  across the fleet by the host (the hub) or a single cluster (OSS). */
  issues: Issue[];
  /** Shared scheduling blockers in the same queue, with host-owned drilldown. */
  blockerRows?: readonly { id: string; severity: IssueSeverity; content: ReactNode }[];
  /** Optional application ownership for the cluster-wide queue. */
  appForIssue?: (issue: Issue) => Pick<AppRow, 'key' | 'name'> | undefined;
  /** A single app's already-scoped issues, shown under an Issues heading. */
  application?: Pick<AppRow, 'key' | 'name'>;
  /** Application detail navigation supplied by the host router. */
  renderAppLink?: AppIssueLinkRenderer<Issue>;
  /** A single-cluster URL's issue ID. Open both its disclosure and its detail. */
  linkedIssueId?: string;
  /** Dismiss the URL selection when the reader chooses a row or closes its group. */
  onManualIssueToggle?: () => void;
  /** True when at least one source returned issue data — distinguishes "clean"
   *  from "nothing connected / everything errored". */
  anyData: boolean;
  /** Resolve a deep-link href for a resource (host-specific routing). Omit to
   *  render non-link text. */
  resourceHref?: (ref: IssueResourceRef) => string;
  /** In-app resource navigation. When set, resource lines call this (no reload)
   *  instead of following resourceHref — OSS opens its own drawer this way.
   *  Takes precedence over resourceHref. */
  onResourceClick?: (ref: IssueResourceRef) => void;
  /** Display label for an issue's source cluster. Omit (or return falsy) to
   *  hide the cluster line — e.g. single-cluster OSS. */
  clusterLabel?: (issue: Issue) => string | undefined;
  /** Empty-state CTA shown when there's no data. */
  emptyAction?: ReactNode;
  /** Per-row trailing action, rendered after the severity badge — e.g. the
   *  "Investigate with AI" button in OSS. Omit to render no per-row action. */
  renderActions?: (ctx: IssueRowSlotContext) => ReactNode;
  /** Badges after the row's category, such as a host's "New" marker. */
  renderBadges?: (ctx: IssueRowSlotContext) => ReactNode;
  /** Told which row is open (list copy) or that none is, so the host can fetch
   *  for that one issue. Fires when the open row changes or leaves the list. */
  onOpenIssueChange?: (issue: Issue | null) => void;
  /** The host's fresher data for the open row (see IssueExpansion). Called only
   *  for the open row; return undefined to render it as the list has it. */
  expandedIssue?: (issue: Issue) => IssueExpansion | undefined;
  /** The one change each row names, keyed by issueRowKey. A row shows its
   *  entry only when the entry's occurrence matches the row's issue. Omit to
   *  render rows without it. */
  rowChanges?: ReadonlyMap<string, IssueRowChange>;
  /** Told which rows are on screen, in list order, whenever that set changes,
   *  so the host can fetch rowChanges for them. Without IntersectionObserver
   *  every row counts as on screen. */
  onVisibleIssuesChange?: (issues: Issue[]) => void;
  /** How a change in an open row's Recent changes opens its timeline event. */
  timelineLinks?: IssueTimelineLinks;
}

// The queue list. Filtering/faceting is the host page's job (FleetPageShell on
// the hub, a thin wrapper in OSS) — this renders the rows + the healthy /
// no-data terminal states only.
export function IssuesView({ issues, blockerRows, appForIssue: resolveAppForIssue, application, renderAppLink, linkedIssueId, onManualIssueToggle, anyData, resourceHref, onResourceClick, clusterLabel, emptyAction, renderActions, renderBadges, onOpenIssueChange, expandedIssue, rowChanges, onVisibleIssuesChange, timelineLinks }: IssuesViewProps) {
  // Single-open accordion: opening a row collapses the previous one, so the
  // queue stays scannable and you never lose your place to a wall of expansions.
  const [openId, setOpenId] = useState<string | null>(null);

  // Stable order keyed on severity → observed age → identity (see compareIssues), so
  // the queue doesn't reshuffle under the host's auto-refresh.
  const sorted = useMemo(() => [...issues].sort(compareIssues), [issues]);
  const linked = linkedIssueId && sorted.find(issue => issue.id === linkedIssueId);
  const resolvedKey = linked ? issueRowKey(linked) : undefined;
  // Resolve a URL once, including when the first poll arrives later. Changing a
  // filter and restoring it must not take the reader back to the linked issue.
  const [selection, setSelection] = useState<{ id?: string; key?: string }>({});
  if (selection.id !== linkedIssueId || (resolvedKey && resolvedKey !== selection.key)) {
    setSelection({ id: linkedIssueId, key: resolvedKey });
    if (resolvedKey) setOpenId(resolvedKey);
  }
  const linkedKey = selection.id === linkedIssueId ? selection.key : undefined;
  const appForIssue = useMemo(() => (issue: Issue) => {
    if (application) return application;
    if (issue.category === 'secret_refresh_overdue') {
      const cluster = clusterLabel?.(issue);
      return {
        key: 'secret_refresh_overdue:' + (issue.cluster_id ?? ''),
        name: 'ExternalSecret refreshes overdue' + (cluster ? ' · ' + cluster : ''),
        summaryOnly: true,
      };
    }
    return resolveAppForIssue?.(issue);
  }, [application, resolveAppForIssue, clusterLabel]);
  const layout = useAppIssueGroups({ issues: sorted, issueKey: issueRowKey, appForIssue, linkedIssueKey: linkedKey, openDetailKey: openId });
  const displayed = layout.groups.flatMap(group => group.visible);
  useOpenIssueNotice(displayed, openId, issueRowKey, onOpenIssueChange);
  const listRef = useVisibleIssues(displayed, onVisibleIssuesChange, '[data-app-issue-row]');
  const linkedApp = linked ? appForIssue?.(linked)?.key : undefined;
  const scrolled = useRef<{ key?: string; app?: string }>({});
  useEffect(() => {
    if (!linkedKey) { scrolled.current = {}; return; }
    if (scrolled.current.key === linkedKey && (!linkedApp || scrolled.current.app === linkedApp)) return;
    const element = Array.from(listRef.current?.querySelectorAll<HTMLElement>('[data-app-issue-row]') ?? [])
      .find(row => row.dataset.appIssueRow === linkedKey);
    if (element) {
      element.scrollIntoView?.({ block: 'nearest' });
      scrolled.current = { key: linkedKey, app: linkedApp };
    }
  }, [linkedKey, linkedApp, listRef]);

  if (sorted.length === 0 && !blockerRows?.length) {
    return anyData ? (
      <EmptyState
        tone="healthy"
        variant="card"
        icon={CircleCheck}
        headline="No issues detected"
        body="Radar's checks found nothing broken in the selected scope. They don't cover every failure, and Audit lists configuration that can still break things."
      />
    ) : (
      <EmptyState headline="No issue data yet" body="Connect a cluster to populate the issue queue." action={emptyAction} />
    );
  }

  return (
    <AppIssueRows layout={layout} applicationOverview={!!application} renderAppLink={renderAppLink} listRef={listRef} issueKey={issueRowKey} blockerRows={blockerRows}
      onCollapse={(appKey, hidden) => {
        if (hidden.some(issue => issueRowKey(issue) === openId)) setOpenId(null);
        if (linkedApp === appKey) onManualIssueToggle?.();
      }}
      renderIssue={(issue) => {
        const rowKey = issueRowKey(issue);
        const open = openId === rowKey;
        return (
          <IssueRow
            as="div"
            issue={issue}
            expandedIssue={open ? expandedIssue?.(issue) : undefined}
            clusterLabel={clusterLabel}
            open={open}
            onToggle={() => {
              setOpenId((cur) => (cur === rowKey ? null : rowKey));
              onManualIssueToggle?.();
            }}
            resourceHref={resourceHref}
            onResourceClick={onResourceClick}
            renderActions={renderActions}
            renderBadges={renderBadges}
            rowChange={rowChanges?.get(rowKey)}
            timelineLinks={timelineLinks}
          />
        );
      }} />
  );
}

/** Reports which rows of an <ol> of issue rows are on screen (each row element
 *  corresponds to rows[index]), in list order, whenever that set changes. Rows a
 *  little below the fold count, so a short scroll finds them ready. */
export function useVisibleIssues(rows: Issue[], onVisibleIssuesChange?: (issues: Issue[]) => void, rowSelector?: string) {
  const listRef = useRef<HTMLOListElement>(null);
  const notify = useRef(onVisibleIssuesChange);
  notify.current = onVisibleIssuesChange;
  const rowsRef = useRef(rows);
  rowsRef.current = rows;
  const enabled = Boolean(onVisibleIssuesChange);
  const rowsKey = rows.map((issue) => `${issueRowKey(issue)}#${issueOccurrence(issue)}`).join(',');
  useEffect(() => {
    const list = listRef.current;
    if (!enabled) return;
    // Null, not '', so an empty list is reported too: the host must stop
    // fetching for the rows that left.
    let reported: string | null = null;
    const report = (visible: Issue[]) => {
      const key = visible.map((issue) => `${issueRowKey(issue)}#${issueOccurrence(issue)}`).join(',');
      if (key === reported) return;
      reported = key;
      notify.current?.(visible);
    };
    if (!list || typeof IntersectionObserver === 'undefined') {
      report(rowsRef.current);
      return;
    }
    const children = Array.from(rowSelector ? list.querySelectorAll(rowSelector) : list.children);
    const onScreen = new Set<Element>();
    const observer = new IntersectionObserver((entries) => {
      for (const entry of entries) {
        if (entry.isIntersecting) onScreen.add(entry.target);
        else onScreen.delete(entry.target);
      }
      report(rowsRef.current.filter((_, index) => children[index] && onScreen.has(children[index])));
    }, { rootMargin: '0px 0px 400px 0px' });
    children.forEach((child) => observer.observe(child));
    return () => observer.disconnect();
  }, [enabled, rowsKey, rowSelector]);
  useEffect(() => () => notify.current?.([]), []);
  return listRef;
}

/** Tells the host which issue is open. Keyed on row identity and occurrence,
 *  not the object: a list refresh hands over new objects for the same open
 *  row, while a new occurrence under the same id must reach the host. */
export function useOpenIssueNotice(
  rows: Issue[],
  openKey: string | null,
  rowKey: (issue: Issue) => string,
  onOpenIssueChange?: (issue: Issue | null) => void,
) {
  const open = openKey === null ? null : rows.find((issue) => rowKey(issue) === openKey) ?? null;
  const openRef = useRef(open);
  openRef.current = open;
  const notify = useRef(onOpenIssueChange);
  notify.current = onOpenIssueChange;
  // The subject and representative crash target are part of the key: a grouped
  // issue can move to another member (a Job series when its oldest run is
  // deleted) or advance to a newer pod/restart while the row stays open.
  const soleMember =
    open?.members?.length === 1
      ? `${open.members[0].kind}/${open.members[0].namespace ?? ''}/${open.members[0].name}`
      : String(open?.members?.length ?? 0);
  const noticeKey = open
    ? [
        rowKey(open),
        issueOccurrence(open),
        `${open.kind}/${open.namespace}/${open.name}`,
        open.representative_pod ?? '',
        open.members_truncated ? '1' : '0',
        soleMember,
        open.last_terminated_reason ?? '',
        open.restart_count ?? '',
        open.restart_loop?.container ?? '',
        open.restart_loop?.restart_count ?? '',
        open.restart_loop?.last_finished_at ?? '',
      ].join('#')
    : null;
  useEffect(() => {
    notify.current?.(openRef.current);
    // Covers the list unmounting with a row open (a filter that empties it,
    // a host swapping views), so the host stops fetching for that row.
    return () => notify.current?.(null);
  }, [noticeKey]);
}

export interface IssueRowSlotContext {
  issue: Issue;
  open: boolean;
}

/** Substitutes the SOURCE of the diagnosis prose in the expanded body.
 *
 *  For hosts that can diagnose an issue better than the detectors can — today
 *  that means an AI investigation that actually read the logs and cross-checked
 *  the resource, where `issue.action` is a static template keyed off the reason
 *  code ("Open the resource drawer for events, logs, and YAML."). Showing both
 *  makes the reader arbitrate between navigation and an answer.
 *
 *  Only the PROSE is the host's. The meta line (restarts, timing, change
 *  context), the raw detector text, the reason-code eyebrow, tone and spacing
 *  stay here — a host that rebuilt those would have to re-implement
 *  `issueTiming` and `changeContextText` and would drift from this file.
 *
 *  Raw error is deliberately not overridable: it is the verbatim
 *  kubelet/containerd string operators grep for, and a summary is not a
 *  substitute for it.
 *
 *  Pass a field as undefined to leave that section alone — an override with
 *  nothing to say is not an improvement over the detector's own text. */
export interface IssueDiagnosisSource {
  /** Replaces the prose under "What's wrong". The meta line still follows it. */
  cause?: ReactNode;
  /** Replaces the body of "Next step", and makes the section render even when
   *  the detector supplied no `action` of its own. */
  nextStep?: ReactNode;
  /** Provenance — who is talking and how stale they are. Rendered once, in the
   *  header of the first overridden section, because it is a fact about the
   *  source rather than about either section. Name the source in words a reader
   *  already knows from elsewhere in the product; an initialism sitting beside a
   *  reason code reads as one more terse token, not as a claim about authorship. */
  attribution?: ReactNode;
  /** Section icon for the overridden sections. Usually leave unset: the stock
   *  icons carry the section's TONE (warn / fix), which the source doesn't
   *  change, and `attribution` is the better place to say who wrote the prose. */
  icon?: ComponentType<{ className?: string }>;
}

export interface IssueRowProps {
  issue: Issue;
  clusterLabel?: (issue: Issue) => string | undefined;
  open: boolean;
  onToggle: () => void;
  resourceHref?: (ref: IssueResourceRef) => string;
  onResourceClick?: (ref: IssueResourceRef) => void;
  as?: 'li' | 'div';
  compact?: boolean;
  className?: string;
  dimmed?: boolean;
  /** Set by hosts that embed the row under the very resource that IS the
   *  subject (the drawer header already names it): the collapsed row leaves out
   *  its kind and name, and the expanded body its "Subject" deep-link. */
  hideSubject?: boolean;
  renderBadges?: (ctx: IssueRowSlotContext) => ReactNode;
  renderMeta?: (ctx: IssueRowSlotContext) => ReactNode;
  renderActions?: (ctx: IssueRowSlotContext) => ReactNode;
  /** See IssueDiagnosisSource — replaces the diagnosis prose, not its framing. */
  diagnosisSource?: IssueDiagnosisSource;
  /** Appends a section to the end of the expanded body's stack. Unlike
   *  `diagnosisSource` this only adds: it lands after Affected resources and
   *  inherits the stack's dividers and rhythm, so the host section needs no
   *  chrome of its own. */
  renderDetailSection?: (ctx: IssueRowSlotContext) => ReactNode;
  /** The host's fresher copy of this issue and its recent changes, used while
   *  the row is open: header timing, diagnosis, context and the Recent changes
   *  section all read from it. Omit to render exactly from `issue`. */
  expandedIssue?: IssueExpansion;
  /** The one change the collapsed row names (from the host's batched lookup).
   *  Shown only when its occurrence matches `issue`. */
  rowChange?: IssueRowChange;
  /** How a change in Recent changes opens its timeline event. */
  timelineLinks?: IssueTimelineLinks;
  ResourceLinkIcon?: ComponentType<{ className?: string }>;
}

export function IssueRow({
  issue: listIssue,
  expandedIssue,
  clusterLabel,
  open,
  onToggle,
  resourceHref,
  onResourceClick,
  as = 'li',
  compact = false,
  className,
  dimmed,
  hideSubject,
  renderBadges,
  renderMeta,
  renderActions,
  diagnosisSource,
  renderDetailSection,
  rowChange,
  timelineLinks,
  ResourceLinkIcon = ExternalLink,
}: IssueRowProps) {
  const inAppPanel = useContext(AppIssuePanelContext);
  const issue = open && expandedIssue?.issue ? expandedIssue.issue : listIssue;
  // An answer read for an earlier occurrence of this issue id describes
  // another window, so it isn't shown.
  const rowNote = rowChange && issueOccurrence(rowChange) === issueOccurrence(listIssue) ? rowChange.change : undefined;
  const cluster = clusterLabel?.(issue);
  const affected = affectedSummary(issue.affected);
  const { headline } = issueMessageParts(issue);
  const schedulingCause = compact && issue.reason === 'Unschedulable' ? summarizeSchedulerMessage(issue.cause || issue.message || headline || '', { plain: true }) : undefined;
  const reasonLabel = issue.reason ? issueReasonLabel(issue.reason) : undefined;
  const collapsedHeadline = (() => {
    if (!headline) return null;
    if (reasonLabel && headline.startsWith(`${reasonLabel}: `)) {
      return <span> — {headline.slice(reasonLabel.length + 2)}</span>;
    }
    if (reasonLabel && headline.startsWith(`${reasonLabel} `)) {
      return <span> {headline.slice(reasonLabel.length + 1)}</span>;
    }
    return <span> — {headline}</span>;
  })();
  const { panelId, buttonProps } = useDisclosure(open);
  const Container = as;
  const severity = normalizeIssueSeverity(issue.severity);
  const SeverityIcon = ISSUE_SEVERITY_ICON[severity];
  const slotCtx = { issue, open };
  const partialUnknown = issue.onset_coverage?.unknown ?? 0;
  const partialOnset = Boolean(issue.first_seen && partialUnknown > 0);
  const timing = issueTimingForDisplay(issue);

  // Severity pill + age + timing chip. Rendered in two positions the container
  // query toggles: inline at the row's right edge on a wide container, and on a
  // line of its own below the resource line once the row is too narrow to hold
  // it beside the title — so the title never has to truncate to make room.
  const nodeCorroboration = issue.diagnostic_context?.facts?.find(fact => fact.type === 'node_startup_corroboration');
  const chaosFact = issue.diagnostic_context?.facts?.find(fact => fact.type === 'active_chaos_experiment');
  const chaosChip = chaosFact ? (
    <Tooltip content={chaosFact.message} delay={200}>
      <span
        className={
          chaosFact.confidence === 'low'
            ? 'badge-sm inline-flex items-center gap-1 border border-theme-border text-[10px] text-theme-text-secondary'
            : 'badge-sm inline-flex items-center gap-1 border border-amber-500/40 bg-amber-500/10 text-[10px] font-medium text-amber-700 dark:text-amber-300'
        }
      >
        <Zap className="h-3 w-3 shrink-0" aria-hidden />
        {chaosFact.confidence === 'low' ? 'Chaos match' : 'Chaos active'}
      </span>
    </Tooltip>
  ) : null;
  const metaChips = (wrapperClass: string) => (
    <div className={`items-center gap-3 ${wrapperClass}`}>
      <span className={`badge-sm shrink-0 px-2.5 py-0.5 text-xs font-semibold ${open ? ISSUE_SEVERITY_SOLID_CLASS[severity] : ISSUE_SEVERITY_BADGE_CLASS[severity]}`}>
        {ISSUE_SEVERITY_LABEL[severity]}
      </span>
      {issue.first_seen ? (
        <Tooltip content={ageTitle(issue)} delay={200} wrapperClassName="shrink-0">
          <time
            dateTime={issue.first_seen}
            className="flex items-center gap-1 text-xs tabular-nums text-theme-text-tertiary"
          >
            <Clock className="h-3 w-3" aria-hidden />
            {partialOnset ? '≥' : ''}{formatCompactAge(issue.first_seen)}
          </time>
        </Tooltip>
      ) : null}
      {chaosChip}
      {nodeCorroboration ? (
        <Tooltip content={nodeCorroboration.message} delay={200}>
          <span className="badge-sm inline-flex items-center gap-1 border border-theme-border text-[10px] text-theme-text-secondary"><Workflow className="h-3 w-3 shrink-0" aria-hidden />Same-node evidence</span>
        </Tooltip>
      ) : null}
      {timing ? (
        <Tooltip content={timing.tooltip} delay={200}>
          <span className="badge-sm text-[10px] text-theme-text-secondary">{timing.chip}</span>
        </Tooltip>
      ) : null}
    </div>
  );

  // The resource line under the title. Embedded under the resource that is
  // the issue's subject, it leaves out the kind and name the drawer header
  // already shows, and says what the rest is.
  const meta = renderMeta?.(slotCtx);
  const resourceLine: ReactNode[] = [];
  if (!hideSubject) {
    resourceLine.push(
      <>
        <span className={KIND_CHIP_CLASS}>{issue.kind}</span>
        <span className="min-w-0 truncate font-medium text-theme-text-secondary">
          {issue.namespace ? `${issue.namespace} / ` : ''}
          {issue.name}
        </span>
      </>,
    );
  }
  if (cluster) {
    resourceLine.push(
      <span className="max-w-[160px] shrink-0 truncate">
        <ClusterName name={cluster} />
      </span>,
    );
  }
  if (affected) {
    resourceLine.push(
      <span className={compact ? 'min-w-0 break-words tabular-nums' : 'shrink-0 tabular-nums'}>
        {hideSubject ? `Affects ${affected}` : affected}
      </span>,
    );
  }
  if (rowNote) {
    const object = rowNote.namespace && rowNote.namespace !== issue.namespace ? `${rowNote.namespace} / ${rowNote.name}` : rowNote.name;
    resourceLine.push(
      <Tooltip content={`${rowNote.kind} ${object}, ${new Date(rowNote.timestamp).toLocaleString()}`} delay={200} wrapperClassName="min-w-0">
        <span className="flex min-w-0 items-center gap-1" data-row-change>
          <History className="h-3 w-3 shrink-0" aria-hidden />
          <span className="truncate">{rowChangeVerb(rowNote)} {changeAgo(rowNote)}</span>
        </span>
      </Tooltip>,
    );
  }
  if (issue.incident_parent) {
    const parent = issue.incident_parent;
    resourceLine.push(
      // Non-interactive signal (the header is the toggle — a nested button
      // would be invalid); the clickable link lives in the body.
      <Tooltip content={confidenceTitle(parent.confidence ?? '')} delay={200} wrapperClassName="min-w-0">
        <span className="truncate text-theme-text-tertiary">
          ↳ {incidentParentLabel(parent.fact_type, parent.confidence)}{' '}
          <span className="font-medium text-theme-text-secondary">{parent.ref.kind} / {parent.ref.name}</span>
        </span>
      </Tooltip>,
    );
  }

  const compactCard = compact && !inAppPanel;

  return (
    <Container
      className={[
        'relative isolate',
        compactCard && !open ? ISSUE_SEVERITY_COMPACT_SURFACE_CLASS[severity] : 'bg-theme-surface',
        !inAppPanel && (compact ? 'rounded-lg border transition-[border-color,box-shadow] duration-200' : 'rounded-xl border transition-[border-color,box-shadow] duration-200'),
        // The open card lifts via elevation — heavier shadow + a bright
        // emphasis edge that clearly separates it from sibling cards. Severity
        // stays rationed to the rail, band + pill; separation is depth, not more color.
        // ring-1 widens the edge to 2px without the layout shift a border-2
        // swap would cause on expand.
        !inAppPanel && (open
          ? 'border-[var(--border-emphasis)] ring-1 ring-[var(--border-emphasis)] shadow-theme-md'
          : (compact ? '' : 'border-theme-border shadow-theme-sm')),
        dimmed ? 'opacity-60' : '',
        className ?? '',
      ].filter(Boolean).join(' ')}
    >
      {!inAppPanel && <SeverityRail open={open} radius={compact ? 'lg' : 'xl'} className={ISSUE_SEVERITY_RAIL_CLASS[severity]} />}
      {/* A panel reveals rows at their measured height. An offscreen size estimate would shift the rows as the clip passes them. */}
      <div className={inAppPanel ? 'overflow-hidden' : (compact ? 'overflow-hidden rounded-[calc(var(--radius-lg,0.5rem)-1px)]' : 'overflow-hidden rounded-[11px]')} style={inAppPanel ? undefined : { contentVisibility: 'auto', containIntrinsicSize: 'auto 70px' }}>
        {/* The whole header is the single toggle target. The leading severity
            icon is the at-a-glance cue; a trailing chevron shows open/closed.
            Deep-links live in the expanded body (a link nested in a button would
            be invalid). Collapsed: neutral row + rail (or subtle severity wash
            in compact drawer mode). Expanded: severity-tinted band + solid pill. */}
        <div
          {...buttonProps}
          role="button"
          tabIndex={0}
          onClick={onToggle}
          onKeyDown={(e) => {
            if (e.target !== e.currentTarget) return;
            if (e.key === 'Enter' || e.key === ' ') {
              e.preventDefault();
              onToggle();
            }
          }}
          className={`group @container/issue flex cursor-pointer ${compact ? 'items-start gap-2.5 py-2.5 pr-3' : 'items-center gap-3 phone:flex-wrap phone:gap-y-2 py-3 pr-4'} ${SEVERITY_RAIL_HEADER_INSET_CLASS} transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--color-radar-accent,var(--accent))]/40 ${open ? ISSUE_SEVERITY_HEADER_BAND_CLASS[severity] : ISSUE_SEVERITY_ROW_HOVER_CLASS[severity]}`}
        >
          <SeverityIcon className={`${compact ? 'mt-0.5 h-4 w-4' : 'h-[18px] w-[18px]'} shrink-0 ${ISSUE_SEVERITY_TEXT_CLASS[severity]}`} aria-hidden />

          {compact ? (
            <div className="flex min-w-0 flex-1 flex-col">
              {/* Row 1: Title + compact severity pill + muted category & age */}
              <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                <span className="text-sm font-medium text-theme-text-primary">{issueTitle(issue)}</span>
                <span className={`badge-sm shrink-0 px-2 py-px text-[11px] font-semibold ${open ? ISSUE_SEVERITY_SOLID_CLASS[severity] : ISSUE_SEVERITY_BADGE_CLASS[severity]}`}>
                  {ISSUE_SEVERITY_LABEL[severity]}
                </span>
                {renderBadges?.(slotCtx)}
                <span className="flex items-center gap-1.5 text-xs text-theme-text-tertiary">
                  <span>{groupLabel(issue.category_group)}</span>
                  {issue.first_seen ? (
                    <>
                      <span aria-hidden>·</span>
                      <Tooltip content={ageTitle(issue)} delay={200} wrapperClassName="shrink-0">
                        <time dateTime={issue.first_seen} className="tabular-nums">
                          {partialOnset ? '≥' : ''}{formatCompactAge(issue.first_seen)}
                        </time>
                      </Tooltip>
                    </>
                  ) : null}
                </span>
              </div>
              {/* Row 2: Full-width scheduling summary or reason + headline */}
              {schedulingCause ? (
                <div className="mt-1">
                  <div className="break-words text-xs text-theme-text-secondary">{schedulingCause}</div>
                </div>
              ) : issue.reason ? (
                <Collapse open={!open} unmountOnExit>
                  <div className="pt-1 line-clamp-2 text-xs leading-relaxed text-theme-text-tertiary">
                    <span
                      title={reasonLabel !== issue.reason ? issue.reason : undefined}
                      className="font-medium text-theme-text-secondary"
                    >
                      {reasonLabel}
                    </span>
                    {collapsedHeadline}
                  </div>
                </Collapse>
              ) : null}
              {/* Row 3: Subject / affected / corroboration / timing metadata when present */}
              {resourceLine.length > 0 || meta || chaosFact || nodeCorroboration || timing ? (
                <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 text-xs text-theme-text-tertiary">
                  {resourceLine.map((part, i) => (
                    <Fragment key={i}>
                      {i > 0 && <span aria-hidden>·</span>}
                      {part}
                    </Fragment>
                  ))}
                  {meta}
                  {chaosChip}
                  {nodeCorroboration ? (
                    <Tooltip content={nodeCorroboration.message} delay={200}>
                      <span className="badge-sm inline-flex items-center gap-1 border border-theme-border text-[10px] text-theme-text-secondary"><Workflow className="h-3 w-3 shrink-0" aria-hidden />Same-node evidence</span>
                    </Tooltip>
                  ) : null}
                  {timing ? (
                    <Tooltip content={timing.tooltip} delay={200}>
                      <span className="badge-sm text-[10px] text-theme-text-secondary">{timing.chip}</span>
                    </Tooltip>
                  ) : null}
                </div>
              ) : null}
            </div>
          ) : (
            /* Phones: the title takes its own line with the badge and reason
               under it, and the severity, actions and chevron get a last line
               (the right cluster below wraps under the text). */
            <div className="flex min-w-0 flex-1 flex-col gap-1 phone:basis-[calc(100%-30px)]">
              <div className="flex min-w-0 items-baseline gap-2 phone:flex-wrap phone:gap-y-1">
                <span className="min-w-0 truncate text-sm font-medium text-theme-text-primary phone:basis-full">{issueTitle(issue)}</span>
                <span className={`shrink-0 self-center ${groupBadgeClass(issue.category_group)}`}>{groupLabel(issue.category_group)}</span>
                {renderBadges?.(slotCtx)}
                {/* The detector reason rides the title row while COLLAPSED so the
                    key triage signal shows without expanding. When open, the full
                    cause lives in the WHAT'S WRONG section below, so it fades out
                    here (stays mounted — it's the flex-1 filler, so unmounting
                    wouldn't reflow anything, but fading avoids the pop). */}
                {issue.reason && !schedulingCause ? (
                  <span
                    aria-hidden={open || undefined}
                    className={`min-w-0 flex-1 truncate text-xs text-theme-text-tertiary transition-opacity duration-200 ${open ? 'opacity-0' : 'opacity-100'}`}
                  >
                    <span
                      title={reasonLabel !== issue.reason ? issue.reason : undefined}
                      className="font-medium text-theme-text-secondary"
                    >
                      {reasonLabel}
                    </span>
                    {collapsedHeadline}
                  </span>
                ) : null}
              </div>
              {schedulingCause && <div className="break-words text-xs text-theme-text-secondary">{schedulingCause}</div>}
              {resourceLine.length > 0 || meta ? (
                <div className="flex min-w-0 items-center gap-1.5 text-xs text-theme-text-tertiary">
                  {resourceLine.map((part, i) => (
                    <Fragment key={i}>
                      {i > 0 && <span aria-hidden>·</span>}
                      {part}
                    </Fragment>
                  ))}
                  {meta}
                </div>
              ) : null}
              {/* Narrow container: the meta chips drop to their own line here rather
                  than stealing width from the title on the row above. Hidden once the
                  row is wide enough to hold them inline in the right cluster. */}
              {metaChips('flex @2xl/issue:hidden phone:hidden')}
            </div>
          )}

          {/* Right cluster — the always-visible affordances (per-row action +
              chevron) plus, on a wide container, the inline meta chips. */}
          <div className={compact ? 'mt-0.5 flex shrink-0 items-center gap-2' : 'flex shrink-0 items-center gap-3 phone:basis-full phone:pl-[30px]'}>
            {!compact && metaChips('hidden @2xl/issue:flex phone:flex')}
            <div className={compact ? 'flex items-center gap-2' : 'contents phone:ml-auto phone:flex phone:items-center phone:gap-3'}>
              {renderActions?.(slotCtx)}
              <CollapseChevron open={open} className="h-4 w-4" />
            </div>
          </div>
        </div>

        {(issue.action_primary || issue.hazard) && (
          <Collapse open={!open} unmountOnExit>
            <div className="px-4 pb-3 pl-6 text-xs">
              {issue.cause && <p className="mb-1 text-theme-text-primary">{issue.cause}</p>}
              <IssueGuidance hazard={issue.hazard} action={issue.action_primary ? issueGuidanceSummary(issue.action, issue.action_primary, issue.hazard) : undefined} secondaryTitle={issue.action_secondary_title} secondary={issue.action_secondary} ordered={issue.reason === 'SharedResourceWarning'} className="text-theme-text-tertiary" />
            </div>
          </Collapse>
        )}

        {/* Details unmount after the close transition: a list can hold hundreds
            of rows and the body is the expensive part, so closed rows stay light. */}
        <Collapse open={open} unmountOnExit id={panelId}>
          {/* Body sits on the card surface (not a recessed grey panel) so its
              text keeps enough contrast. */}
          <div className="border-t border-theme-border bg-theme-surface py-4 pl-6 pr-4">
            <div className="flex flex-col divide-y divide-theme-border/70 [&>*]:py-4 [&>*:first-child]:pt-0 [&>*:last-child]:pb-0">
              <Diagnosis
                issue={issue}
                source={diagnosisSource}
                hideChangeContext={recentChangesReplaceChangeContext(issue, expandedIssue)}
                crashEvidence={expandedIssue?.crashEvidence ? (
                  <IssueCrashEvidenceSection
                    issue={issue}
                    crashEvidence={expandedIssue.crashEvidence}
                    diagnosisOverridden={Boolean(diagnosisSource?.cause)}
                  />
                ) : null}
                recentChanges={expandedIssue ? (
                  <IssueRecentChanges issue={issue} expansion={expandedIssue} resourceHref={resourceHref} onResourceClick={onResourceClick} {...timelineLinks} />
                ) : null}
                resourceHref={resourceHref}
                onResourceClick={onResourceClick}
                ResourceLinkIcon={ResourceLinkIcon}
              />
              {issue.incident_parent ? (
                <section className="flex flex-col gap-1">
                  <h4 className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
                    {incidentParentLabel(issue.incident_parent.fact_type, issue.incident_parent.confidence)}
                    {issue.incident_parent.confidence ? (
                      <Tooltip content={confidenceTitle(issue.incident_parent.confidence)} delay={200}>
                        <span className="ml-2 badge-sm text-[10px] font-normal text-theme-text-tertiary">
                          {issue.incident_parent.confidence} confidence
                        </span>
                      </Tooltip>
                    ) : null}
                  </h4>
                  <ul className="flex flex-col gap-px">
                    <ResourceLine refForLink={memberRef(issue, issue.incident_parent.ref)} resourceHref={resourceHref} onResourceClick={onResourceClick} ResourceLinkIcon={ResourceLinkIcon} />
                  </ul>
                </section>
              ) : null}
              <DiagnosticContext issue={issue} resourceHref={resourceHref} onResourceClick={onResourceClick} ResourceLinkIcon={ResourceLinkIcon} />
              <AffectedResources issue={issue} hideSubject={hideSubject} resourceHref={resourceHref} onResourceClick={onResourceClick} ResourceLinkIcon={ResourceLinkIcon} />
              {renderDetailSection?.(slotCtx)}
            </div>
          </div>
        </Collapse>
      </div>
    </Container>
  );
}

// Diagnosis: WHAT'S WRONG (amber) → RECENT CHANGES (when the host supplies
// them) → NEXT STEP (emerald) → RAW ERROR (monochrome
// terminal block). Status/timing facts share one muted meta line under the
// diagnosis so the body reads as three beats rather than a stack of one-liners.
//
// `source` lets a host supply the prose of the first two beats (see
// IssueDiagnosisSource). It is a swap of WORDS ONLY: the meta line, the raw
// error, the reason-code eyebrow and the tones are computed here either way, so
// an overridden card loses none of the facts an un-overridden one shows.
function Diagnosis({
  issue,
  source,
  crashEvidence,
  recentChanges,
  hideChangeContext,
  resourceHref,
  onResourceClick,
  ResourceLinkIcon,
}: {
  issue: Issue;
  source?: IssueDiagnosisSource;
  /** Optional crash-log evidence section, placed right under What's wrong. */
  crashEvidence?: ReactNode;
  /** The Recent changes section, placed right under What's wrong (and crash log). */
  recentChanges?: ReactNode;
  /** Leaves change_context out of the meta line: Recent changes states it. */
  hideChangeContext?: boolean;
  resourceHref?: (ref: IssueResourceRef) => string;
  onResourceClick?: (ref: IssueResourceRef) => void;
  ResourceLinkIcon: ComponentType<{ className?: string }>;
}) {
  const loop = issue.restart_loop;
  const loopExitCode = loop?.last_exit_code;
  const exitCodeAlreadyInProse =
    loopExitCode !== undefined &&
    !source?.cause &&
    issue.reason === 'CrashLoopBackOff' &&
    causeMentionsExitCode(issue.cause, loopExitCode);
  // When restart_loop is present, keep restart count, reason, and exit code
  // paired from the same looping container rather than mixing pod-wide counts
  // or termination reasons (which on multi-container structural probe issues
  // can belong to another container).
  const displayRestarts = loop ? loop.restart_count : issue.restart_count;
  const lastReason = loop ? loop.last_reason : issue.last_terminated_reason;
  const lastExitMeta = lastReason
    ? loopExitCode !== undefined && !exitCodeAlreadyInProse
      ? `last exit: ${lastReason} (exit ${loopExitCode})`
      : `last exit: ${lastReason}`
    : loopExitCode !== undefined && !exitCodeAlreadyInProse
      ? `last exit code ${loopExitCode}`
      : null;
  const crash =
    displayRestarts || lastExitMeta
      ? [
          loop?.container && (source?.cause || issue.reason !== 'CrashLoopBackOff')
            ? `container ${loop.container}`
            : null,
          displayRestarts ? `${displayRestarts} restart${displayRestarts === 1 ? '' : 's'}` : null,
          lastExitMeta,
          loop?.workload_pods && loop.workload_pods > 1
            ? `${loop.looping_pods} of ${loop.workload_pods} pods looping`
            : null,
          loop?.startup_probe_failure ? 'startup probe failures seen' : null,
          loop?.liveness_probe_failure ? 'liveness probe failures seen' : null,
          loop?.readiness_probe_failure ? 'readiness probe failures seen' : null,
        ]
          .filter(Boolean)
          .join(' · ')
      : null;
  const { headline, detail } = issueMessageParts(issue);
  // Raw detector text → terminal block. Two independent sources: the explicit
  // raw_message (or, for a derived cause, the original message it came from) and
  // the precise kubelet/containerd `detail` a short image-pull headline replaced
  // — both surface when distinct, so setting raw_message never hides the CRI
  // detail. Each is kept only when it adds something the prose above doesn't
  // already show, compared against what's actually rendered (the cause when
  // present, else headline+detail) rather than a string that may never appear.
  const visibleMessage = [headline, detail].filter(Boolean).join(' ');
  const shownText = issue.cause ?? visibleMessage;
  const partialUnknown = issue.onset_coverage?.unknown ?? 0;
  const partialOnset = Boolean(issue.first_seen && partialUnknown > 0);
  const timing = issueTimingForDisplay(issue);
  // A message Radar wrote itself is not raw output, so it never lands in the
  // terminal block; its cause carries the same facts.
  const messageIsRaw = issue.message_source !== 'radar';
  const rawError = [
    ...new Set(
      [issue.raw_message ?? (issue.cause && messageIsRaw ? issue.message : undefined), detail].filter(
        (s): s is string => !!s && s !== shownText,
      ),
    ),
  ].join('\n');

  // One muted line — stuck/retry · crash · timing · change. A retrying-but-not-
  // yet-stuck operation leads with "Retrying"; once it's declared stuck, "Stuck"
  // takes over.
  const meta: string[] = [];
  if (issue.stuck) meta.push('Stuck');
  else if (issue.operation_retry_count) meta.push('Retrying');
  if (issue.operation_retry_count) meta.push(`retried ${issue.operation_retry_count}×`);
  if (crash) meta.push(crash);
  if (timing) {
    if (partialOnset && issue.first_seen) {
      meta.push(`some signals active at least ${formatRelativeAgeTime(issue.first_seen)}`);
    }
    meta.push(timing.meta);
    if (!partialOnset && timing.kind === 'regression' && issue.first_seen) {
      meta.push(`active at least ${formatRelativeAgeTime(issue.first_seen)}`);
    }
  } else if (partialOnset && issue.first_seen) {
    const total = (issue.onset_coverage?.known ?? 0) + partialUnknown;
    meta.push(`some signals active at least ${formatRelativeAgeTime(issue.first_seen)}; timing unknown for ${partialUnknown} of ${total} signals`);
  } else if (issue.first_seen) {
    meta.push(`active at least ${formatRelativeAgeTime(issue.first_seen)}`);
  }
  if (issue.onset_unknown && !timing && !partialOnset) {
    meta.push('exact onset unknown');
  }
  if (issue.first_seen) {
    if (issue.last_seen && (timing?.kind !== 'creation' || partialOnset)) meta.push(`last seen ${formatRelativeAgeTime(issue.last_seen)}`);
  }
  if (issue.change_context && !hideChangeContext) meta.push(changeContextText(issue.change_context));

  // A host's prose, when it has better. Each section falls back independently:
  // supplying a cause and no next step leaves the detector's own action standing,
  // which is the honest outcome when the host found a cause but no fix.
  const sourceCause = source?.cause;
  const sourceNextStep = source?.nextStep;
  const SourceIcon = source?.icon;

  // Stated once, on whichever overridden section comes first. Marking every
  // overridden section reads as repetition rather than emphasis, and hosts tend
  // to hang a control off the attribution — one that appeared twice in a single
  // card would be a choice the reader has to make between identical options.
  const attributionOn = sourceCause ? 'cause' : sourceNextStep ? 'nextStep' : null;
  const causeAttribution = attributionOn === 'cause' ? source?.attribution : null;
  const nextStepAttribution = attributionOn === 'nextStep' ? source?.attribution : null;

  // The reason code rides the eyebrow whenever the prose above it isn't the
  // detector's own — true for a parsed cause, a host's, or a humanized label,
  // since in those cases the greppable token is otherwise nowhere on an open row.
  const reasonLabel = issue.reason ? issueReasonLabel(issue.reason) : undefined;
  const reasonHumanized = Boolean(issue.reason && reasonLabel && reasonLabel !== issue.reason);
  const reasonEyebrow = (issue.cause || sourceCause || reasonHumanized) && issue.reason ? `· ${issue.reason}` : null;
  const causeLabelExtra =
    reasonEyebrow || causeAttribution ? (
      <>
        {reasonEyebrow}
        {reasonEyebrow && causeAttribution ? ' ' : null}
        {causeAttribution}
      </>
    ) : undefined;

  const chaosFact = issue.diagnostic_context?.facts?.find(
    (fact) => fact.type === 'active_chaos_experiment' && (fact.message || fact.refs?.length),
  );
  const guidanceSummary = issueGuidanceSummary(issue.action, issue.action_primary, issue.hazard);
  const hasNextStep =
    !!guidanceSummary || !!issue.action_secondary?.length || !!sourceNextStep || (issue.remediation_kind === 'create-namespace' && !!issue.remediation_target);

  return (
    <div className="flex flex-col divide-y divide-theme-border/70 [&>*]:py-4 [&>*:first-child]:pt-0 [&>*:last-child]:pb-0">
      <IssueGuidance hazard={issue.hazard} className="text-sm leading-relaxed" />
      {/* When a parsed cause replaces the detector text, the terse reason code
          (CrashLoopBackOff, FailedMount…) rides the eyebrow — it's the greppable
          identifier operators anchor on, and the collapsed header drops it while
          open. The non-cause branch already leads with it in the prose. */}
      <CardSection
        icon={sourceCause && SourceIcon ? SourceIcon : AlertTriangle}
        label="What's wrong"
        tone="warn"
        labelExtra={causeLabelExtra}
      >
        {sourceCause ? (
          <div className="text-sm leading-relaxed text-theme-text-primary">{sourceCause}</div>
        ) : issue.cause ? (
          <p className="text-sm leading-relaxed text-theme-text-primary">{issue.cause}</p>
        ) : (
          <p className="text-sm leading-relaxed text-theme-text-primary">
            <span title={reasonHumanized ? issue.reason : undefined} className="font-medium">{reasonLabel}</span>
            {headline ? <span className="text-theme-text-secondary"> — {headline}</span> : null}
          </p>
        )}
        {/* Always the detector's, never the host's: restarts, timing and change
            context are measurements, and a narrative account of the issue is not
            a substitute for them. */}
        {meta.length > 0 ? <p className="text-xs leading-relaxed text-theme-text-tertiary tabular-nums">{meta.join(' · ')}</p> : null}
      </CardSection>

      {crashEvidence}

      {recentChanges}

      {chaosFact ? (
        <CardSection
          icon={Zap}
          label="Active chaos experiment"
          tone="warn"
          labelExtra={chaosFact.confidence ? `${chaosFact.confidence} confidence` : undefined}
        >
          {chaosFact.message ? (
            <p className="text-sm leading-relaxed text-theme-text-primary">{chaosFact.message}</p>
          ) : null}
          {chaosFact.refs?.length ? (
            <ul className="flex flex-col gap-px">
              {chaosFact.refs.map((ref, refIdx) => (
                <ResourceLine
                  key={`${ref.group ?? ''}/${ref.kind}/${ref.namespace ?? ''}/${ref.name}#${refIdx}`}
                  refForLink={memberRef(issue, ref)}
                  resourceHref={resourceHref}
                  onResourceClick={onResourceClick}
                  ResourceLinkIcon={ResourceLinkIcon}
                />
              ))}
            </ul>
          ) : null}
        </CardSection>
      ) : null}

      {hasNextStep ? (
        <CardSection
          icon={sourceNextStep && SourceIcon ? SourceIcon : ArrowRight}
          label="Next step"
          tone="fix"
          labelExtra={nextStepAttribution ?? undefined}
        >
          {sourceNextStep ?? <IssueGuidance action={guidanceSummary} secondaryTitle={issue.action_secondary_title} secondary={issue.action_secondary} ordered={issue.reason === 'SharedResourceWarning'} className="text-sm leading-relaxed text-theme-text-secondary" />}
          {/* Survives an override: this is a structured one-click fix with an
              apply path, not advice competing with the host's. */}
          {issue.remediation_kind === 'create-namespace' && issue.remediation_target ? (
            <p className="text-xs text-theme-text-tertiary">
              Suggested fix: create namespace <code className="inline-code">{issue.remediation_target}</code> — apply it from the GitOps detail page.
            </p>
          ) : null}
        </CardSection>
      ) : null}

      {issue.conditional_cleanup ? <ConditionalCleanup cleanup={issue.conditional_cleanup} /> : null}

      {rawError ? (
        <CardSection icon={Terminal} label="Raw error">
          <TerminalBlock>{rawError}</TerminalBlock>
        </CardSection>
      ) : null}
    </div>
  );
}

// Older Radar backends (e.g. v1.25.0 under Radar Hub) sent one shared caution
// referencing both kubectl and the hidden MCP patch_resource command. Keep the
// browser caution aligned with the kubectl-only view without dropping any risk
// or re-read warnings.
const BROWSER_CLEANUP_CAUTION =
  "Removing a finalizer skips its controller's cleanup, so Kubernetes or external resources can remain and dependents with their own finalizers can stay stuck deleting. Each kubectl command is a dry run — review its output, then re-run without --dry-run=server. If removing multiple finalizers, re-check the object between removals because finalizer positions shift.";

function browserCleanupCaution(caution: string | undefined): string | null {
  if (!caution) return null;
  if (caution.includes('dry_run=') || caution.includes('Both commands')) {
    return BROWSER_CLEANUP_CAUTION;
  }
  return caution;
}

// A step that is right only under its condition. It stays closed behind the
// condition so the row's next step remains the default path, and it is not
// toned as a fix.
function ConditionalCleanup({ cleanup }: { cleanup: IssueConditionalCleanup }) {
  const caution = browserCleanupCaution(cleanup.caution);
  return (
    <CardSection icon={Eraser} label="Conditional cleanup">
      <Disclosure
        summary={<span className="text-sm leading-relaxed">{cleanup.condition}</span>}
        summaryClassName="items-baseline text-theme-text-primary hover:text-theme-text-secondary"
      >
        <div className="flex flex-col gap-2 pt-2">
          {caution ? <p className="text-xs leading-relaxed text-theme-text-secondary">{caution}</p> : null}
          {cleanup.removals.map((removal) => (
            <div key={removal.finalizer} className="flex flex-col gap-1.5">
              <p className="text-xs text-theme-text-tertiary">
                Finalizer <code className="inline-code">{removal.finalizer}</code>
              </p>
              <TerminalBlock label="kubectl · server dry run">{removal.kubectl}</TerminalBlock>
            </div>
          ))}
        </div>
      </Disclosure>
    </CardSection>
  );
}

function causeMentionsExitCode(cause: string | undefined, code: number): boolean {
  if (!cause) return false;
  return new RegExp(`\\bexit code ${code}\\b`).test(cause);
}

function IssueCrashEvidenceSection({
  issue,
  crashEvidence,
  diagnosisOverridden,
}: {
  issue: Issue;
  crashEvidence: IssueCrashEvidence;
  diagnosisOverridden?: boolean;
}) {
  if (crashEvidence.status === 'error') {
    return (
      <CardSection icon={FileText} label="Log excerpt">
        <p className="text-xs leading-relaxed text-theme-text-secondary" data-crash-evidence="error">
          {"Couldn't read container log."}
          {crashEvidence.onRetry ? (
            <button
              type="button"
              className="ml-1 text-xs font-medium text-accent-text hover:underline disabled:opacity-60"
              onClick={crashEvidence.onRetry}
              disabled={crashEvidence.retrying}
            >
              Retry
            </button>
          ) : null}
        </p>
      </CardSection>
    );
  }

  const { entry, podName, namespace, containers, initContainers, onOpenLogs } = crashEvidence;
  const probeTriggered = Boolean(
    issue.restart_loop?.liveness_probe_failure || issue.restart_loop?.startup_probe_failure,
  );
  const neutral = probeTriggered || entry.exitCode === 0;
  const heading = crashSelectionHeading(entry.logLineSelection, neutral);
  const run = crashRunLabel(entry.logSource);
  const isWorkloadRollup = issue.kind !== 'Pod' || issue.name !== podName;
  const isSidecar = Boolean(issue.restart_loop?.sidecar && issue.restart_loop.container === entry.container);
  const isInit = !isSidecar && (initContainers?.includes(entry.container) ?? false);
  // Only omit container name / exit code when WHAT'S WRONG directly above is
  // Radar's own CrashLoopBackOff loop diagnosis naming the exact same container
  // and exit code; otherwise keep them explicit so non-loop failures, mismatched
  // containers/exit codes, structural probe diagnoses, and host overrides never
  // drop attribution.
  const loopDiagnosisShown = Boolean(
    issue.restart_loop && issue.cause && !diagnosisOverridden && issue.reason === 'CrashLoopBackOff',
  );
  const alreadyNamedContainer = loopDiagnosisShown && issue.restart_loop?.container === entry.container;
  const alreadyNamedExitCode =
    alreadyNamedContainer &&
    entry.exitCode !== undefined &&
    issue.restart_loop?.last_exit_code === entry.exitCode &&
    causeMentionsExitCode(issue.cause, entry.exitCode);
  const containerLabel = isSidecar
    ? `sidecar container ${entry.container}`
    : isInit
      ? `init container ${entry.container}`
      : `container ${entry.container}`;
  const eyebrowParts: string[] = [];
  if (isWorkloadRollup) eyebrowParts.push(podName);
  if (!alreadyNamedContainer || isInit || isSidecar) eyebrowParts.push(containerLabel);
  eyebrowParts.push(run);
  if (entry.exitCode !== undefined && !alreadyNamedExitCode) {
    eyebrowParts.push(`exit ${entry.exitCode}`);
  }
  const attribution = `· ${eyebrowParts.join(' · ')}`;

  const openLogsAction = onOpenLogs ? (
    <button
      type="button"
      onClick={() =>
        onOpenLogs({
          namespace,
          podName,
          containerName: entry.container,
          containers,
          initContainers,
          previous: entry.logSource === 'previous',
        })
      }
      className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline"
      data-crash-open-logs={entry.logSource}
    >
      {crashLogsActionLabel(entry.logSource)}
      <ArrowRight className="h-3 w-3 shrink-0" aria-hidden />
    </button>
  ) : null;

  return (
    <CardSection
      icon={FileText}
      label={heading}
      labelExtra={attribution}
      action={openLogsAction}
      tone={entry.logLineSelection === 'fatal_pattern' && !neutral ? 'warn' : 'neutral'}
    >
      <div data-crash-evidence={entry.logLineSelection}>
        <TerminalBlock>{entry.logLine}</TerminalBlock>
      </div>
    </CardSection>
  );
}

function changeContextText(change: NonNullable<Issue['change_context']>): string {
  const parts = [change.when ? `Changed ${change.when} ago` : 'Changed', change.what ? change.what.replace(/_/g, ' ') : null, change.evidence].filter(Boolean);
  return parts.join(' · ');
}

function DiagnosticContext({
  issue,
  resourceHref,
  onResourceClick,
  ResourceLinkIcon,
}: {
  issue: Issue;
  resourceHref?: (ref: IssueResourceRef) => string;
  onResourceClick?: (ref: IssueResourceRef) => void;
  ResourceLinkIcon: ComponentType<{ className?: string }>;
}) {
  const ctx = issue.diagnostic_context;
  const facts =
    ctx?.facts?.filter(
      (fact) =>
        fact.type !== 'active_chaos_experiment' &&
        (fact.message || fact.refs?.length || fact.related_issues?.length),
    ) ?? [];
  if (!ctx || facts.length === 0) return null;

  return (
    <CardSection
      icon={Workflow}
      label="Context"
      labelExtra={ctx.role ? diagnosticRoleLabel(ctx.role) : undefined}
    >
      <ul className="flex flex-col gap-2">
        {facts.map((fact, idx) => (
          <li key={`${fact.type}-${idx}`} className="flex flex-col gap-1.5 rounded-md border border-theme-border/70 px-2.5 py-2">
            <div className="flex min-w-0 items-baseline gap-2">
              <span className="shrink-0 text-xs font-medium text-theme-text-secondary">{diagnosticFactLabel(fact.type)}</span>
              {fact.confidence ? (
                <Tooltip content={confidenceTitle(fact.confidence)} delay={200}>
                  <span className="shrink-0 badge-sm text-[10px] text-theme-text-tertiary">
                    {fact.confidence} confidence
                  </span>
                </Tooltip>
              ) : null}
              {fact.message ? <span className="min-w-0 break-words text-xs leading-relaxed text-theme-text-tertiary">{fact.message}</span> : null}
            </div>
            {fact.related_issues?.length ? (
              <ul className="flex flex-col gap-px">
                {fact.related_issues.map((related, relIdx) => (
                  <ResourceLine
                    key={`${related.ref.group ?? ''}/${related.ref.kind}/${related.ref.namespace ?? ''}/${related.ref.name}#${relIdx}`}
                    label="Related"
                    refForLink={memberRef(issue, related.ref)}
                    count={related.count}
                    resourceHref={resourceHref}
                    onResourceClick={onResourceClick}
                    ResourceLinkIcon={ResourceLinkIcon}
                  />
                ))}
              </ul>
            ) : null}
            {fact.refs?.length ? (
              <ul className="flex flex-col gap-px">
                {fact.refs.map((ref, refIdx) => (
                  <ResourceLine
                    key={`${ref.group ?? ''}/${ref.kind}/${ref.namespace ?? ''}/${ref.name}#${refIdx}`}
                    refForLink={memberRef(issue, ref)}
                    resourceHref={resourceHref}
                    onResourceClick={onResourceClick}
                    ResourceLinkIcon={ResourceLinkIcon}
                  />
                ))}
              </ul>
            ) : null}
          </li>
        ))}
      </ul>
    </CardSection>
  );
}

// Native-tooltip detail for the collapsed-row age chip: absolute first-seen + last-seen
// freshness, the two facts the compact "2h" hides.
function ageTitle(issue: Issue): string {
  const parts: string[] = [];
  const timing = issueTimingForDisplay(issue);
  const partialUnknown = issue.onset_coverage?.unknown ?? 0;
  if (timing && partialUnknown === 0) parts.push(timing.tooltip);
  const firstSeenTitle = issueFirstSeenTitle(issue);
  if (firstSeenTitle) parts.push(firstSeenTitle);
  const resourceContext = issueResourceCreatedTitle(issue);
  if (resourceContext) parts.push(resourceContext);
  if (issue.last_seen) parts.push(`Last seen ${formatRelativeAgeTime(issue.last_seen)}`);
  return parts.join('\n');
}

function AffectedResources({
  issue,
  hideSubject,
  resourceHref,
  onResourceClick,
  ResourceLinkIcon,
}: {
  issue: Issue;
  hideSubject?: boolean;
  resourceHref?: (ref: IssueResourceRef) => string;
  onResourceClick?: (ref: IssueResourceRef) => void;
  ResourceLinkIcon: ComponentType<{ className?: string }>;
}) {
  const members = issue.members ?? [];
  // count is the backend fan-out size (members, subject excluded — see
  // grouping.go); fall back to the inline member count, not +1.
  const total = issue.count ?? members.length;
  // With the subject suppressed and no fanned-out members, this section has
  // nothing to show — return null so the divider row above it doesn't render empty.
  if (hideSubject && members.length === 0) return null;
  return (
    <section className="flex flex-col gap-3">
      {/* The subject (the grouped thing — e.g. the Deployment) is always the
          first deep-link; members (the folded pods) follow. ResourceLine emits
          an <li>, so it needs a list parent of its own. */}
      {!hideSubject && (
        <ul className="flex flex-col gap-px">
          <ResourceLine label="Subject" compact refForLink={subjectRef(issue)} resourceHref={resourceHref} onResourceClick={onResourceClick} ResourceLinkIcon={ResourceLinkIcon} />
        </ul>
      )}
      {members.length > 0 && (
        <CardSection icon={Layers} label="Affected resources" labelExtra={`· ${total}`}>
          <ul className="flex flex-col gap-px">
            {members.map((m, i) => (
              <ResourceLine
                key={`${m.group}/${m.kind}/${m.namespace}/${m.name}#${i}`}
                refForLink={memberRef(issue, m)}
                resourceHref={resourceHref}
                onResourceClick={onResourceClick}
                ResourceLinkIcon={ResourceLinkIcon}
              />
            ))}
          </ul>
          {issue.members_truncated && (
            <p className="text-xs text-theme-text-tertiary">
              Showing {members.length} of {total} — open the subject to see the rest.
            </p>
          )}
        </CardSection>
      )}
    </section>
  );
}

// "3 pods · 1 service" from the affected rollup; null when there's no fan-out
// (single-resource issue — the subject line already says everything).
function affectedSummary(a?: IssueAffected): string | null {
  if (!a) return null;
  const parts: string[] = [];
  const add = (n: number | undefined, singular: string, plural: string) => {
    if (n && n > 0) parts.push(`${n} ${n === 1 ? singular : plural}`);
  };
  add(a.pods, 'pod', 'pods');
  add(a.workloads, 'workload', 'workloads');
  add(a.services, 'service', 'services');
  add(a.pvcs, 'PVC', 'PVCs');
  add(a.nodes, 'node', 'nodes');
  return parts.length > 0 ? parts.join(' · ') : null;
}
