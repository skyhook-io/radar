import { useEffect, useMemo, useState } from "react";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router-dom";
import { useApplications, useIssues, useSubjectIssues, type SubjectIssuesResponse } from "../../api/client";
import {
  useAPIResources,
  karpenterCapacityAvailable,
} from "../../api/apiResources";
import { useCapabilitiesContext } from "../../contexts/CapabilitiesContext";
import { useConnection } from "../../context/ConnectionContext";
import { useIsFeatureDisabled } from "../../context/NavCustomization";
import type { SelectedResource } from "../../types";
import {
  ActiveChaosNotice,
  Badge,
  EmptyState,
  IssuesView,
  PaneLoader,
  PageHeader,
  SummaryTile,
  FreshnessControl,
  ISSUE_SEVERITIES,
  ISSUE_SEVERITY_LABEL,
  type Issue,
  type IssueResourceRef,
  type IssueSeverity,
  type SchedulingBlockerSummary,
  type SummaryTone,
  formatRelativeAgeTime,
} from "@skyhook-io/k8s-ui";
import { Tooltip } from "../ui/Tooltip";
import { buildIssueAppIndex } from "@skyhook-io/k8s-ui/components/issues";
import { gapReasonText } from "@skyhook-io/k8s-ui/utils/read-actions";
import { builtinGroupForKind } from "@skyhook-io/k8s-ui/utils/api-resources";
import { AlertTriangle } from "lucide-react";
import { IssueDiagnoseButton } from "../diagnose/LocalDiagnoseAction";
import { SharedInstallAiLine } from "../cloudHints/SharedInstallAiLine";
import { useDiagnose } from "../diagnose/DiagnoseContext";
import { useCloudHintsEnabled } from "../cloudHints/cloudHints";
import { recordUsageEvent } from "../../api/usage-data";
import { uncheckedSourceNotice, uncheckedSubjectWhy } from "./uncheckedSources";
import { UncheckedLoadingLine, UncheckedSourceHelp } from "./UncheckedSourceHelp";
import { useClearLinkedIssue } from "../../utils/page-links";
import { useIssueExpansion, useIssueRowNotes } from "./useIssueExpansion";
import {
  advanceVisit,
  formatVisitTime,
  lastLookAt,
  noteListed,
  sinceRowShowsCloudLine,
  startedSince,
  turnSinceRowOff,
  cloudSentenceAllowed,
  noteCloudSentence,
  updateVisit,
  useSinceLastVisit,
  useTrackVisit,
  visibilityKey,
} from "./sinceLastVisit";
import { ClusterSchedulingBlockerRow } from "./ClusterSchedulingBlockerRow";
import { SinceLastVisitRow } from "./SinceLastVisitRow";
import { ShareLinkButton } from "../share/ShareLinkButton";
import { issueSharePath } from "../share/shareLink";
import { KARGO_GROUP, kargoPipelinePath } from "../kargo/routes";
import { withCrossViewParams } from "../../utils/navigation";

// A capacity-relevant issue links to its Karpenter diagnosis. Karpenter is
// always single-cluster (unlike Argo hub-and-spoke), so the issue and the
// Capacity view are guaranteed to be the same cluster — the deep link is
// unambiguous.
//
// Fail closed: return null unless the issue is *definitely* Karpenter's, so the
// link can't mislead. Only two signals qualify — (1) the subject IS a Karpenter
// NodePool, or (2) the backend has flagged an unschedulable pod as requiring a
// Karpenter NodePool (issue.capacity_relevant — a structural pod-spec check
// server-side, not message parsing). A generic scheduling failure (insufficient
// cpu, node-pinned, zonal PVC, a non-Karpenter managed node group) is NOT
// Karpenter's to solve and gets no link, even in a Karpenter cluster. Clusters
// without Karpenter never reach the signal checks (hasKarpenter is false).
export interface CapacityIssueAction {
  href: string;
  label: string;
}

export function capacityActionForIssue(
  issue: Issue,
  hasKarpenter: boolean,
  canViewActivity = true,
): CapacityIssueAction | null {
  if (!hasKarpenter) return null;
  // (1) A NodePool-subject issue (not ready, limit pressure, …) → its pool detail.
  if (issue.kind === "NodePool" && issue.group === "karpenter.sh") {
    return {
      href: `/capacity/pools/${encodeURIComponent(issue.name)}`,
      label: "View in Capacity →",
    };
  }
  // (2) An unschedulable pod/workload waiting on Ready Karpenter NodePool(s) →
  // Capacity Activity filtered to that pool so launch failures are one click away.
  // Activity requires node visibility; when denied, omit the Activity shortcut
  // without hiding Pool detail or Demand links.
  if (canViewActivity) {
    const provisioningFact = issue.diagnostic_context?.facts?.find(
      (fact) => fact.type === "karpenter_pool_provisioning",
    );
    if (provisioningFact) {
      const pools = (provisioningFact.refs ?? []).filter(
        (ref) => ref.kind === "NodePool" && ref.group === "karpenter.sh" && ref.name,
      );
      if (pools.length === 1) {
        return {
          href: `/capacity/activity?pool=${encodeURIComponent(pools[0].name)}`,
          label: "View pool activity →",
        };
      }
      if (pools.length > 1) {
        return {
          href: "/capacity/activity",
          label: "View pool activity →",
        };
      }
    }
  }
  // (3) A pod the backend flagged as requiring a Karpenter NodePool → the Demand
  // queue, which groups pending pods by scheduling signature and shows which
  // pools can (or can't) take them. The link carries its subject (?owner=) so
  // Demand lands filtered server-side: grouped scheduling issues have the
  // workload AS their subject (grouping promotes the owner); flat pod rows
  // carry issue.owner. Fail closed to the unfiltered link when no complete
  // subject exists. No STATE filter on purpose — the issue doesn't map cleanly
  // to a single demand state (blocked vs awaiting capacity), and a state filter
  // could hide the very group being investigated. Capacity is deliberately
  // cluster-wide — no namespace view-filter forwarding.
  if (issue.capacity_relevant) {
    const owner =
      issue.owner?.kind && issue.owner.name
        ? {
            kind: issue.owner.kind,
            namespace: issue.owner.namespace ?? issue.namespace,
            name: issue.owner.name,
          }
        : issue.kind && issue.kind !== "Pod" && issue.name
          ? { kind: issue.kind, namespace: issue.namespace, name: issue.name }
          : undefined;
    if (owner?.namespace) {
      return {
        href: `/capacity/demand?owner=${encodeURIComponent(`${owner.namespace}/${owner.kind}/${owner.name}`)}`,
        label: "View in Capacity →",
      };
    }
    return { href: "/capacity/demand", label: "View in Capacity →" };
  }
  return null;
}

/**
 * The Kargo pipeline page for a Kargo finding: a Stage's at that Stage's card,
 * a Promotion's at its project, since the row doesn't name the Promotion's
 * Stage, and a Warehouse's at its project, which lists it. Null for any other issue.
 */
export function kargoPipelineHrefForIssue(issue: Issue): string | null {
  if (issue.group !== KARGO_GROUP || !issue.namespace) return null;
  if (issue.kind === "Stage") return kargoPipelinePath(issue.namespace, issue.name);
  if (issue.kind === "Promotion" || issue.kind === "Warehouse") return kargoPipelinePath(issue.namespace);
  return null;
}

/**
 * The subject a link into Issues narrows to (?kind=&apiGroup=&resource=ns/name),
 * or null. The group is `apiGroup`, as in resource links: App's URL sync owns
 * `group` (topology grouping) and drops it on every other view.
 */
export function issueSubjectFromParams(params: URLSearchParams): IssueSubject | null {
  const kind = params.get("kind");
  const resource = params.get("resource");
  if (!kind || !resource) return null;
  const group = params.get("apiGroup") ?? "";
  const slash = resource.indexOf("/");
  if (slash < 0) return { kind, group, namespace: "", name: resource };
  const name = resource.slice(slash + 1);
  return name ? { kind, group, namespace: resource.slice(0, slash), name } : null;
}

export interface IssueSubject {
  kind: string;
  /** The API group; "" for the core group. Tells a CNPG Cluster from a CAPI one. */
  group: string;
  namespace: string;
  name: string;
}

/** The subject's kind, with its API group when that isn't the built-in kind's (a Knative Service). */
export function issueSubjectKindLabel(subject: IssueSubject): string {
  return subject.group && subject.group !== builtinGroupForKind(subject.kind)
    ? `${subject.kind} (${subject.group})`
    : subject.kind;
}

export type IssueSubjectState =
  | { state: "hidden" }
  | { state: "checking" }
  | { state: "unconfirmed"; why: string }
  | { state: "found"; issues: Issue[]; withheld: number; uncheckedWhy?: string }
  | { state: "none" };

/**
 * What can be said about the subject's issues. They come from the per-resource
 * lookup, which matches every grouped member (the list's inline members are
 * capped) by exact API group; an empty answer is "none" only when Radar reads
 * the subject's kind, nothing kept it from the evidence, and RBAC withheld no
 * issue about it.
 */
export function issueSubjectState(
  subject: IssueSubject,
  viewNamespaces: string[],
  related: { isLoading: boolean; error: unknown; data: SubjectIssuesResponse | undefined },
): IssueSubjectState {
  if (subject.namespace && viewNamespaces.length > 0 && !viewNamespaces.includes(subject.namespace)) {
    return { state: "hidden" };
  }
  if (related.error) {
    return { state: "unconfirmed", why: related.error instanceof Error ? related.error.message : String(related.error) };
  }
  const data = related.data;
  if (related.isLoading || !data) return { state: "checking" };
  const uncheckedWhy = uncheckedSubjectWhy(data.unchecked_sources);
  if (data.issues.length > 0) return { state: "found", issues: data.issues, withheld: data.withheld?.issues ?? 0, ...(uncheckedWhy ? { uncheckedWhy } : {}) };
  if (data.coverage === "unknownKind") return { state: "unconfirmed", why: "this cluster has no such kind" };
  if (data.coverage === "notWatched") return { state: "unconfirmed", why: `Radar isn't watching ${subject.kind}` };
  if (data.coverage === "syncing") return { state: "unconfirmed", why: `Radar is still loading ${subject.kind}` };
  const withheld = data.withheld?.issues ?? 0;
  if (withheld > 0) {
    return { state: "unconfirmed", why: `your permissions withhold ${withheld} ${withheld === 1 ? "issue" : "issues"} about it` };
  }
  if (uncheckedWhy) return { state: "unconfirmed", why: uncheckedWhy };
  const visibility = data.visibility;
  if (visibility?.state === "degraded" || visibility?.state === "limited") {
    return {
      state: "unconfirmed",
      why: `some evidence isn't readable${visibility.impact ? ` (${visibility.impact.replace(/\.$/, "")})` : ""}`,
    };
  }
  return { state: "none" };
}

const SEVERITY_TONE: Record<IssueSeverity, SummaryTone> = {
  critical: "error",
  warning: "warning",
};

interface IssuesPaneProps {
  namespaces: string[];
  onNavigateToResource: (resource: SelectedResource) => void;
  /** Brings a namespace into the view filter: added to it, or (where Radar's scope allows only one) switched to it. */
  showNamespace?: { mode: "add" | "switch"; show: (namespace: string) => void };
}

const NO_BLOCKERS: readonly SchedulingBlockerSummary[] = [];

// The per-cluster Issues surface. Renders the same shared triage queue
// (IssuesView) the Hub fleet view uses — single cluster here, so no cluster
// label and in-app (client-side) resource navigation. Classification +
// owner-grouping come pre-computed from radar's /api/issues
// (internal/issues.Compose → Classify → Group). Filtering is the host's job
// (IssuesView is a pure list); single-cluster gets a light severity filter via
// the header status tiles (clickable → filter), matching the Applications /
// GitOps header-tile pattern rather than Hub's fleet facet sidebar.
export function IssuesPane({
  namespaces,
  onNavigateToResource,
  showNamespace,
}: IssuesPaneProps) {
  const [searchParams, setSearchParams] = useSearchParams();
  const clearLinkedIssue = useClearLinkedIssue();
  const linkedIssueId = searchParams.get("issue") || undefined;
  const subject = useMemo(() => issueSubjectFromParams(searchParams), [searchParams]);
  // A subjectless issue link addresses a workload issue ID the blocker view may have folded.
  const view = linkedIssueId ? undefined : "blockers";
  const { data, isLoading, isFetching, error, dataUpdatedAt, refetch } =
    useIssues(namespaces, !subject, undefined, view);
  const canGroup = !subject && (data?.issues.length ?? 0) > 1;
  const { data: inventory } = useApplications(namespaces, { enabled: canGroup });
  const appForIssue = useMemo(() => canGroup && inventory
    ? buildIssueAppIndex(inventory.applications, { complete: namespaces.length === 0 && inventory.access?.restricted === false })
    : undefined, [canGroup, inventory, namespaces.length]);
  const { connection } = useConnection();
  const navigate = useNavigate();
  const location = useLocation();
  const cloudHints = useCloudHintsEnabled();
  const diagnose = useDiagnose();
  const sharedInstallAi =
    cloudHints &&
    diagnose.setupState === "off" &&
    diagnose.unavailableReason === "shared";
  const apiResources = useAPIResources();
  const capacityDisabled = useIsFeatureDisabled("capacity");
  const capabilities = useCapabilitiesContext();
  const canListNodes = capabilities.resources?.nodes !== false;
  const hasKarpenter =
    !capacityDisabled &&
    karpenterCapacityAvailable(capabilities.karpenter, apiResources.data);
  const [severityFilter, setSeverityFilter] = useState<Set<IssueSeverity>>(
    new Set(),
  );

  // A new link reveals its target even if the last view filtered its severity.
  // Removing the link after a click keeps the user's new choice intact.
  const [previousLink, setPreviousLink] = useState(linkedIssueId);
  if (previousLink !== linkedIssueId) {
    setPreviousLink(linkedIssueId);
    if (linkedIssueId && severityFilter.size) setSeverityFilter(new Set());
  }

  const subjectHidden =
    !!subject?.namespace && namespaces.length > 0 && !namespaces.includes(subject.namespace);
  const related = useSubjectIssues(subject, !subjectHidden);
  const expansion = useIssueExpansion(() => {
    if (subject) void related.refetch();
    else void refetch();
  });
  const rowNotes = useIssueRowNotes();
  const subjectState = subject
    ? issueSubjectState(subject, namespaces, related)
    : null;
  const visibility = subject
    ? subjectHidden ? undefined : related.data?.visibility
    : data?.visibility;
  const pageIssues = useMemo(() => data?.issues ?? [], [data]);
  const blockers = subject ? NO_BLOCKERS : data?.scheduling_blockers ?? NO_BLOCKERS;
  const pageRowCount = pageIssues.length + blockers.length;
  const capped = data?.total_matched != null && data.total_matched > pageRowCount;
  const singleNamespace = namespaces.length === 1 ? namespaces[0] : undefined;
  const visitRows = useMemo(() => [...pageIssues, ...blockers.map(blocker => ({
    id: blocker.id,
    first_seen: blocker.first_seen,
    namespace: singleNamespace,
  }))], [pageIssues, blockers, singleNamespace]);

  // Issues that started since this person last looked at this list. Counted
  // from the list this page shows, so the namespace filter and the caller's
  // RBAC already apply.
  const since = useSinceLastVisit();
  useTrackVisit(subject ? null : since.key);
  // Each refresh the person is shown counts as a look at this list; one that
  // lands in a hidden tab counts once the tab is back.
  const namespaceKey = namespaces.join(",");
  const uncheckedNotice = uncheckedSourceNotice(subject ? [] : data?.unchecked_sources);
  const currentVisibility = visibilityKey(data?.visibility, uncheckedNotice.protection?.scope);
  const complete = !capped && uncheckedNotice.lines.length === 0;
  useEffect(() => {
    if (!since.key || subject || !data || document.visibilityState !== "visible") return;
    const listed = { namespaces: namespaceKey ? namespaceKey.split(",") : [], complete, visibility: currentVisibility };
    const ids = visitRows.map((i) => i.id);
    const now = Date.now();
    updateVisit(since.key, (r) => noteListed(advanceVisit(r, now), ids, Math.min(dataUpdatedAt || now, now), listed));
    // dataUpdatedAt too: an unchanged refresh keeps the same data object.
    // since.now moves when the tab comes back into view.
  }, [since.key, subject, data, dataUpdatedAt, namespaceKey, since.now, complete, currentVisibility, visitRows]);
  const anchor = subject ? undefined : since.record?.anchor;
  const previouslyListed = since.record?.prev;
  const previousCover = since.record?.prevCover;
  const newIds = useMemo(() => {
    if (anchor === undefined) return new Set<string>();
    const last = { listed: new Set(previouslyListed ?? []), cover: previousCover, visibility: currentVisibility };
    return new Set(visitRows.filter((i) => startedSince(i, last)).map((i) => i.id));
  }, [anchor, previouslyListed, previousCover, currentVisibility, visitRows]);
  // The row's time holds for every issue it counts: the earliest of their last looks.
  const lookedAt = (issue: Pick<Issue, "namespace">) => lastLookAt(issue, previousCover, currentVisibility);
  const rowLookAt = Math.min(...visitRows.filter((i) => newIds.has(i.id)).map((i) => lookedAt(i) ?? Infinity));
  const lastVisit = Number.isFinite(rowLookAt) ? formatVisitTime(rowLookAt, since.now) : "";
  const sinceRowVisible =
    anchor !== undefined && newIds.size > 0 && !since.turnedOff && since.record?.closedAnchor !== anchor;
  // At most one Radar Cloud line on this page: while this row shows its
  // sentence, the shared-install AI line waits.
  const cloudLine =
    sinceRowShowsCloudLine({ rowVisible: sinceRowVisible, cloudEnabled: cloudHints }) &&
    anchor !== undefined &&
    cloudSentenceAllowed(since.user, anchor);
  useEffect(() => {
    if (cloudLine && anchor !== undefined) noteCloudSentence(since.user, anchor);
  }, [cloudLine, anchor, since.user]);
  const [onlyNew, setOnlyNew] = useState(false);
  // The filter lives in the row: once the row is gone, so is the filter.
  const filterNew = onlyNew && sinceRowVisible;
  const uncheckedLines = uncheckedNotice.lines;
  // With a subject set, the tiles and the list both describe the subject.
  const scopeIssues = subjectState
    ? subjectState.state === "found" ? subjectState.issues : []
    : pageIssues;
  const issueCount = scopeIssues.length + blockers.length;
  const totals: Record<IssueSeverity, number> = { critical: 0, warning: 0 };
  for (const i of scopeIssues) totals[i.severity] = (totals[i.severity] ?? 0) + 1;
  for (const blocker of blockers) totals[blocker.severity]++;
  const matchesFilters = (i: { severity: IssueSeverity; id: string }) =>
    (!severityFilter.size || severityFilter.has(i.severity)) && (!filterNew || newIds.has(i.id));
  const shown = scopeIssues.filter(matchesFilters);
  const shownBlockers = blockers.filter(matchesFilters);
  const shownCount = shown.length + shownBlockers.length;
  const clearSubject = () =>
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete("issue");
        next.delete("kind");
        next.delete("apiGroup");
        next.delete("resource");
        return next;
      },
      { replace: true },
    );

  const toggleSeverity = (s: IssueSeverity) => {
    clearLinkedIssue();
    setSeverityFilter((prev) => {
      const next = new Set(prev);
      if (next.has(s)) next.delete(s);
      else next.add(s);
      return next;
    });
  };

  const onResourceClick = (ref: IssueResourceRef) => {
    recordUsageEvent({ type: "ui", name: "issue_action:open" });
    onNavigateToResource({
      kind: ref.kind,
      namespace: ref.namespace ?? "",
      name: ref.name,
      group: ref.group ?? "",
    });
  };

  if (!subject && isLoading) {
    return <PaneLoader label="Loading issues…" className="flex-1" />;
  }

  if (!subject && error && !data) {
    return (
      <div className="flex-1 flex items-center justify-center text-theme-text-secondary">
        <p>Failed to load issues</p>
      </div>
    );
  }

  return (
    <div className="flex-1 flex flex-col min-h-0 p-4 gap-4 overflow-auto">
      <PageHeader
        page="issues"
        icon={AlertTriangle}
        title="Issues"
        description="Live cluster problems, with critical issues first."
        actions={
          <>
            {subjectHidden ? null : <FreshnessControl
              mode="auto"
              dataUpdatedAt={subject ? related.dataUpdatedAt : dataUpdatedAt}
              onRefresh={() => {
                if (subject) related.refetch();
                else refetch();
              }}
              connectionState={connection.state}
            />}
            {issueCount > 0 && (
              <>
                <SummaryTile
                  label={issueCount === 1 ? "issue" : "issues"}
                  value={issueCount}
                />
                {ISSUE_SEVERITIES.map((s) =>
                  totals[s] > 0 || severityFilter.has(s) ? (
                    <SummaryTile
                      key={s}
                      label={ISSUE_SEVERITY_LABEL[s]}
                      value={totals[s]}
                      tone={SEVERITY_TONE[s]}
                      active={severityFilter.has(s)}
                      onClick={() => toggleSeverity(s)}
                    />
                  ) : null,
                )}
              </>
            )}
          </>
        }
      />

      {sinceRowVisible && anchor !== undefined && (
        <SinceLastVisitRow
          count={newIds.size}
          atLeast={capped}
          lastVisit={lastVisit}
          showingOnlyNew={filterNew}
          onToggleOnlyNew={() => {
            clearLinkedIssue();
            setOnlyNew(!filterNew);
          }}
          cloud={cloudLine}
          onClose={() => {
            setOnlyNew(false);
            if (since.key) updateVisit(since.key, (r) => ({ ...advanceVisit(r, Date.now()), closedAnchor: anchor }));
          }}
          onTurnOff={() => {
            setOnlyNew(false);
            turnSinceRowOff(since.user);
          }}
        />
      )}
      {sharedInstallAi && !cloudLine && <SharedInstallAiLine />}

      {!subject && linkedIssueId && data && !pageIssues.some((issue) => issue.id === linkedIssueId) && (
        <p className="text-sm text-theme-text-secondary">The linked issue is outside the current results.</p>
      )}

      {!subject && error && (
        <div className="flex items-start gap-2 rounded-lg border border-theme-border bg-theme-elevated px-3 py-2 text-xs text-theme-text-secondary">
          <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-500" aria-hidden />
          <span>Issue refresh failed. Showing the last successful result.</span>
        </div>
      )}

      {(subject ? !subjectHidden && !related.error ? related.data?.active_chaos : undefined : data?.cluster_context?.active_chaos)?.experiments?.length ? (
        <ActiveChaosNotice
          chaos={subject ? related.data?.active_chaos : data?.cluster_context?.active_chaos}
          onResourceClick={onResourceClick}
          variant="strip"
        />
      ) : null}

      {/* Visibility honesty: when RBAC reads are incomplete, an empty queue may
          mean "can't see" rather than "nothing broken" — say so up front so the
          empty state isn't mistaken for a clean bill of health. */}
      {visibility?.impact && (
        <div className="flex items-start gap-2 rounded-lg border border-theme-border bg-theme-elevated px-3 py-2 text-xs text-theme-text-secondary">
          <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-500" />
          <span>
            Limited visibility — {visibility.impact} Results may be
            incomplete.
          </span>
        </div>
      )}

      {uncheckedNotice.protection && (
        <p className="text-xs text-theme-text-secondary">{uncheckedNotice.protection.note}</p>
      )}
      {/* Unchecked-source honesty: the rows can't include issues from a
          source Radar couldn't check. With no rows the empty state below says
          it instead. */}
      {issueCount > 0 && uncheckedNotice.onlyLoading && (
        <p className="loading-border relative rounded-lg border border-theme-border px-3 py-1.5 text-xs text-theme-text-tertiary">
          <UncheckedLoadingLine kinds={uncheckedNotice.loadingKinds} />
        </p>
      )}
      {issueCount > 0 && uncheckedLines.length > 0 && !uncheckedNotice.onlyLoading && (
        <div className="flex items-start gap-2 rounded-lg border border-theme-border bg-theme-elevated px-3 py-2 text-xs text-theme-text-secondary">
          <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-500" />
          <div className="min-w-0 flex-1">
            {uncheckedLines.map((line) => <p key={line}>{line}</p>)}
            <UncheckedSourceHelp onRetry={() => { void refetch({ cancelRefetch: false }); }} isRefreshing={isFetching} loadingKinds={uncheckedNotice.loadingKinds} />
          </div>
        </div>
      )}

      {/* Truncation honesty: when more issues matched than were returned, say
          so — don't present a capped list as the complete picture. */}
      {!subject && data?.scheduling_node_gap && (
        <p className="text-xs text-theme-text-secondary">
          Node inventory unavailable ({gapReasonText(data.scheduling_node_gap)}). Scheduling issues are shown by workload.
        </p>
      )}
      {!subject && capped && (
        <p className="text-xs text-theme-text-tertiary">
          Showing {pageRowCount} of {data?.total_matched} issues
          (capped) — narrow by namespace to see the rest.
        </p>
      )}

      {subject && subjectState && (
        <div className="flex flex-wrap items-center gap-2 text-xs text-theme-text-secondary">
          {subjectState.state === "hidden" ? (
            <>
              <span>
                {issueSubjectKindLabel(subject)}{" "}
                <span className="font-mono">{subject.namespace}/{subject.name}</span>{" "}
                is in namespace <span className="font-mono">{subject.namespace}</span>, which your
                namespace filter hides.
              </span>
              {showNamespace && (
                <button
                  type="button"
                  onClick={() => { clearLinkedIssue(); showNamespace.show(subject.namespace); }}
                  className="text-accent-text hover:underline"
                >
                  {showNamespace.mode === "add" ? "Add" : "Switch to"}{" "}
                  <span className="font-mono">{subject.namespace}</span>
                  {showNamespace.mode === "add" ? " to the view" : ""}
                </button>
              )}
            </>
          ) : (
            <span>
              {subjectState.state === "checking" ? "Checking issues about" : "Showing issues about"}{" "}
              {issueSubjectKindLabel(subject)}{" "}
              <span className="font-mono">
                {subject.namespace ? `${subject.namespace}/` : ""}
                {subject.name}
              </span>
              {subjectState.state === "none" && " — none now"}
              {subjectState.state === "unconfirmed" && ` — can't confirm: ${subjectState.why}`}
              {subjectState.state === "found" && subjectState.withheld > 0 &&
                ` — your permissions withhold ${subjectState.withheld} more`}
              {subjectState.state === "found" && subjectState.uncheckedWhy &&
                ` — some checks are unconfirmed: ${subjectState.uncheckedWhy}`}
            </span>
          )}
          <button type="button" onClick={clearSubject} className="text-accent-text hover:underline">
            Show all issues
          </button>
        </div>
      )}

      {/* Filtered-empty is NOT the healthy empty state: when a severity filter
          hides every row but issues still exist, say "no matches" rather than
          letting IssuesView render its "nothing broken" terminal state. */}
      {subject && issueCount === 0 ? null : (severityFilter.size > 0 || filterNew) && issueCount > 0 && shownCount === 0 ? (
        <div className="flex flex-col items-center gap-2 py-12 text-center text-sm text-theme-text-secondary">
          <p>{filterNew ? "No issue that started since your last visit has the selected severity." : "No issues match the selected severity."}</p>
          <button
            type="button"
            onClick={() => { clearLinkedIssue(); setSeverityFilter(new Set()); setOnlyNew(false); }}
            className="text-xs text-skyhook-600 hover:text-skyhook-500 dark:text-skyhook-400"
          >
            Clear filter
          </button>
        </div>
      ) : uncheckedLines.length > 0 && issueCount === 0 ? (
        <EmptyState
          tone="neutral"
          variant="card"
          headline={uncheckedNotice.onlyLoading ? "No issues found yet" : "No issues found"}
          body={uncheckedNotice.onlyLoading ? <UncheckedLoadingLine kinds={uncheckedNotice.loadingKinds} /> : uncheckedLines.join(" ")}
          action={uncheckedNotice.onlyLoading ? undefined : <UncheckedSourceHelp onRetry={() => { void refetch({ cancelRefetch: false }); }} isRefreshing={isFetching} />}
        />
      ) : !subject && error && issueCount === 0 ? (
        <EmptyState
          tone="neutral"
          variant="card"
          headline="No issues in the last successful result"
          body="Current issues could not be checked."
        />
      ) : uncheckedNotice.protection && issueCount === 0 ? (
        <EmptyState tone="neutral" variant="card" headline="No visible active issues" />
      ) : (
        /* anyData = the query resolved, i.e. the cluster is reachable; an empty
           list then means "nothing broken" rather than "not connected". */
        <IssuesView
          issues={shown}
          blockerRows={shownBlockers.map((blocker) => ({
            id: blocker.id,
            severity: blocker.severity,
            content: (
              <ClusterSchedulingBlockerRow
                key={`${connection.connectionId ?? connection.context ?? ""}:${namespaceKey}`}
                blocker={blocker}
                namespaces={namespaces}
                onResourceClick={onResourceClick}
                isNew={newIds.has(blocker.id)}
              />
            ),
          }))}
          appForIssue={appForIssue}
          renderAppLink={(key, label) => {
            const params = new URLSearchParams({ app: key });
            if (namespaces.length) params.set("namespaces", namespaces.join(","));
            return <Link to={{ pathname: "/applications", search: params.toString() }}>{label}</Link>;
          }}
          linkedIssueId={linkedIssueId}
          onManualIssueToggle={clearLinkedIssue}
          anyData={subject ? !!related.data : !!data}
          onResourceClick={onResourceClick}
          onOpenIssueChange={expansion.onOpenIssueChange}
          expandedIssue={expansion.expandedIssue}
          timelineLinks={expansion.timelineLinks}
          rowChanges={rowNotes.rowChanges}
          renderBadges={({ issue }) =>
            newIds.has(issue.id) ? (
              <Tooltip
                content={`Started ${formatRelativeAgeTime(issue.first_seen)}, after you last checked (${formatVisitTime(lookedAt(issue) ?? 0, since.now)})`}
                delay={200}
                wrapperClassName="shrink-0 self-center"
              >
                <Badge tone="note" size="sm">New</Badge>
              </Tooltip>
            ) : null
          }
          onVisibleIssuesChange={rowNotes.onVisibleIssuesChange}
          renderActions={({ issue, open }) => {
            const capacityAction = capacityActionForIssue(issue, hasKarpenter, canListNodes);
            const pipelineHref = kargoPipelineHrefForIssue(issue);
            return (
              <div className="flex items-center gap-2">
                {/* Only on the open issue: a link icon on every row would be noise. */}
                {open && issue.id && (
                  <ShareLinkButton
                    path={issueSharePath(issue.id, location, issue)}
                    subject={{ kind: issue.kind, group: issue.group, namespace: issue.namespace, name: issue.name }}
                    size="sm"
                  />
                )}
                {pipelineHref && (
                  <button
                    type="button"
                    onClick={() => {
                      recordUsageEvent({ type: "ui", name: "issue_action:pipeline" });
                      navigate(withCrossViewParams(pipelineHref, location.search));
                    }}
                    className="rounded-md border border-theme-border px-2 py-1 text-xs font-medium text-accent-text transition-colors hover:bg-theme-hover"
                  >
                    Open in pipeline →
                  </button>
                )}
                {capacityAction && (
                  <button
                    type="button"
                    onClick={() => {
                      recordUsageEvent({ type: "ui", name: "issue_action:capacity" });
                      navigate(capacityAction.href);
                    }}
                    className="rounded-md border border-theme-border px-2 py-1 text-xs font-medium text-accent-text transition-colors hover:bg-theme-hover"
                  >
                    {capacityAction.label}
                  </button>
                )}
                <IssueDiagnoseButton
                  issueId={issue.id}
                  kind={issue.kind}
                  group={issue.group}
                  namespace={issue.namespace ?? ""}
                  name={issue.name}
                />
              </div>
            );
          }}
        />
      )}
    </div>
  );
}
