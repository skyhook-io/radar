import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  isIssueDisplayableCrashEvidence,
  issueOccurrence,
  issueRowKey,
  useOptionalOpenLogs,
  type Issue,
  type IssueCrashEvidence,
  type IssueExpansion,
  type PodCrashEvidenceResponse,
} from "@skyhook-io/k8s-ui";
import {
  isSuppressedCrashEvidenceError,
  useIssueCorrelation,
  useIssueRowChanges,
  usePodCrashEvidence,
  useRadarFeature,
  type CorrelatedIssuesResponse,
} from "../../api/client";
import { RadarFeatureUnsupportedError } from "../../api/radarFeatures";
import { useNamespacedCapabilities } from "../../contexts/CapabilitiesContext";
import { useTimelineEventLinks } from "../../context/TimelineNavigation";

interface CorrelationQuery {
  data: CorrelatedIssuesResponse | undefined;
  error: unknown;
  isFetching: boolean;
  dataUpdatedAt: number;
  refetch: () => unknown;
}

export interface IssueCrashTarget {
  namespace: string;
  podName: string;
  preferredContainer?: string;
  expectedRestartCount?: number;
  expectedFinishedAt?: string;
  fingerprint: string;
}

function issueCrashPodName(issue: Issue): string {
  if (issue.kind === "Pod") return issue.name;
  if (issue.representative_pod) return issue.representative_pod;
  if (
    !issue.members_truncated &&
    issue.members?.length === 1 &&
    issue.members[0].kind === "Pod" &&
    (!issue.members[0].namespace || issue.members[0].namespace === issue.namespace)
  ) {
    return issue.members[0].name;
  }
  return "";
}

/**
 * Resolves an unambiguous Pod target for crash-log evidence on an expanded
 * crashloop issue. Never guesses `members[0]` on a multi-pod rollup without
 * `representative_pod`, and skips OOMKilled and non-crashloop categories.
 */
export function resolveIssueCrashTarget(issue: Issue | null): IssueCrashTarget | null {
  if (!issue || !issue.namespace) return null;
  if (issue.category !== "crashloop" || issue.last_terminated_reason === "OOMKilled") {
    return null;
  }
  const podName = issueCrashPodName(issue);
  if (!podName) return null;

  const preferredContainer = issue.restart_loop?.container || undefined;
  // Use only container-specific restart_loop.restart_count for exact matching:
  // issue.restart_count is a pod-wide sum across all main + init containers.
  const expectedRestartCount = issue.restart_loop?.restart_count;
  const expectedFinishedAt = issue.restart_loop?.last_finished_at;
  // Identify previous runs by last_finished_at when present (not restart_count)
  // so Waiting(N) -> Running(N+1) keeps the same cache key while lastState is unchanged.
  const fingerprint = [
    podName,
    preferredContainer ?? "",
    expectedFinishedAt ? expectedFinishedAt : (expectedRestartCount ?? issue.restart_count ?? ""),
    issueOccurrence(issue),
  ].join("|");

  return {
    namespace: issue.namespace,
    podName,
    preferredContainer,
    expectedRestartCount,
    expectedFinishedAt,
    fingerprint,
  };
}

interface CrashEvidenceQueryLike {
  data: PodCrashEvidenceResponse | undefined;
  error: unknown;
  isFetching: boolean;
  refetch: () => unknown;
}

function matchesTargetRun(
  target: IssueCrashTarget,
  entry: PodCrashEvidenceResponse["evidence"][number],
): boolean {
  // A `current` (just-terminated) entry is only valid for that exact restartCount:
  // once restartCount advances to N+1, run N is now `previous`, not `current`.
  if (entry.logSource === "current" && target.expectedRestartCount !== undefined && entry.restartCount !== target.expectedRestartCount) {
    return false;
  }
  if (target.expectedFinishedAt) {
    if (!entry.finishedAt) return false;
    const a = Date.parse(target.expectedFinishedAt);
    const b = Date.parse(entry.finishedAt);
    if (!Number.isFinite(a) || !Number.isFinite(b) || Math.trunc(a / 1000) !== Math.trunc(b / 1000)) {
      return false;
    }
    return true;
  }
  if (target.expectedRestartCount !== undefined && entry.restartCount !== target.expectedRestartCount) {
    return false;
  }
  return true;
}

export function issueCrashEvidenceFromQuery(
  target: IssueCrashTarget | null,
  query: CrashEvidenceQueryLike,
  openLogs?: ReturnType<typeof useOptionalOpenLogs>,
): IssueCrashEvidence | undefined {
  if (!target) return undefined;
  const onRetry = () => { void query.refetch(); };

  // Drop cached excerpts immediately on authorization or missing-resource
  // failures so revoked permissions or deleted pods never keep showing logs.
  if (query.error) {
    if (isSuppressedCrashEvidenceError(query.error)) {
      return undefined;
    }
    if (!query.data) {
      return { status: "error", onRetry, retrying: query.isFetching };
    }
  }

  if (query.data) {
    if (query.data.podName !== target.podName || query.data.namespace !== target.namespace) {
      return undefined;
    }
    const entry = target.preferredContainer
      ? query.data.evidence.find((e) => e.container === target.preferredContainer)
      : query.data.evidence.length === 1 && !query.data.truncated
        ? query.data.evidence[0]
        : undefined;
    if (!entry || !matchesTargetRun(target, entry)) return undefined;
    if (isIssueDisplayableCrashEvidence(entry)) {
      return {
        status: "ok",
        podName: query.data.podName,
        namespace: query.data.namespace,
        containers: query.data.containers,
        initContainers: query.data.initContainers,
        entry,
        ...(openLogs
          ? {
              onOpenLogs: (t) =>
                openLogs({
                  namespace: t.namespace,
                  podName: t.podName,
                  containers: t.containers,
                  containerName: t.containerName,
                  initContainers: t.initContainers,
                  previous: t.previous,
                }),
            }
          : {}),
      };
    }
    if (entry.status === "error") {
      return { status: "error", onRetry, retrying: query.isFetching };
    }
    return undefined;
  }

  return undefined;
}

/** Maps the correlation request for the open issue onto what the row renders.
 *  Data wins over a later refresh error: the row keeps the last answer and says
 *  the refresh failed and when that answer arrived. */
export function issueExpansionFromQuery(issue: Issue, query: CorrelationQuery): IssueExpansion {
  const onRetry = () => { void query.refetch(); };
  const retrying = query.isFetching;
  if (query.data) {
    const status = query.data.correlation_status;
    if (status === "user_forbidden" || status === "read_error") {
      return { recentChanges: { status: "unavailable", reason: status }, onRetry, retrying };
    }
    // An issue Radar doesn't correlate comes back unchanged, with no
    // correlation and no status; the row then shows no Recent changes section.
    const fresh = status === "not_found"
      ? undefined
      : query.data.issues?.find((candidate) => candidate.id === issue.id);
    if (!fresh) return { recentChanges: { status: "not_found" } };
    // An ineligible issue comes back as the list has it. Overriding the row with
    // it would only freeze the row on that copy once later refreshes fail.
    if (!fresh.correlation && !fresh.correlated_changes && !fresh.no_recent_changes) {
      return { recentChanges: { status: "loaded" } };
    }
    return {
      issue: fresh,
      recentChanges: { status: "loaded" },
      onRetry,
      retrying,
      ...(query.error ? { refreshFailed: { fetchedAt: query.dataUpdatedAt } } : {}),
    };
  }
  if (query.error instanceof RadarFeatureUnsupportedError) {
    return { recentChanges: { status: "unsupported", upgrade: query.error.radarUpgrade } };
  }
  if (query.error) return { recentChanges: { status: "failed" }, onRetry, retrying };
  return { recentChanges: { status: "loading" } };
}

export interface UseIssueExpansionOptions {
  /** Skip fetching crash-log evidence (e.g. inside a Pod's own detail drawer,
   *  where PodRenderer's container cards already own Pod crash-log excerpts). */
  disableCrashEvidence?: boolean;
}

function hasCorrelationData(issue: Issue): boolean {
  return Boolean(issue.correlation || issue.correlated_changes || issue.no_recent_changes);
}

function parseTimestampMs(ts: string | undefined): number | null {
  if (!ts) return null;
  const ms = Date.parse(ts);
  return Number.isFinite(ms) ? ms : null;
}

/**
 * Returns true only when the cached correlation copy `fresh` is behind live
 * `openIssue`. A live correlation response that is newer than the 30s-polled
 * list row (e.g. a crash-looping pod ticked a restart before the user clicked
 * to expand) returns false so it is adopted directly without blanking Recent
 * Changes or firing a redundant refetch.
 */
function isCorrelationBehindOpenIssue(fresh: Issue, open: Issue): boolean {
  const samePod = issueCrashPodName(fresh) === issueCrashPodName(open);
  const sameCategory = fresh.category === open.category;
  const sameContainer = (fresh.restart_loop?.container ?? "") === (open.restart_loop?.container ?? "");
  const sameReason = (fresh.last_terminated_reason ?? "") === (open.last_terminated_reason ?? "");
  const freshFinish = parseTimestampMs(fresh.restart_loop?.last_finished_at);
  const openFinish = parseTimestampMs(open.restart_loop?.last_finished_at);
  const freshRestart = fresh.restart_loop?.restart_count ?? fresh.restart_count ?? 0;
  const openRestart = open.restart_loop?.restart_count ?? open.restart_count ?? 0;

  if (samePod && sameCategory && sameContainer && sameReason) {
    if (freshFinish !== null && openFinish !== null) {
      if (openFinish !== freshFinish) return openFinish > freshFinish;
      return openRestart > freshRestart;
    }
    if (openFinish !== null && freshFinish === null) return true;
    if (freshFinish !== null && openFinish === null) return false;
    return openRestart > freshRestart;
  }

  // Pod, category, container, or termination reason diverged: compare server
  // observation time first (LastSeen / correlation.window_to are stamped at
  // server compose time), then fall back to last_finished_at.
  const freshObserved = parseTimestampMs(fresh.correlation?.window_to) ?? parseTimestampMs(fresh.last_seen);
  const openObserved = parseTimestampMs(open.last_seen);
  if (freshObserved !== null && openObserved !== null && freshObserved !== openObserved) {
    return openObserved > freshObserved;
  }
  if (freshFinish !== null && openFinish !== null && freshFinish !== openFinish) {
    return openFinish > freshFinish;
  }
  return true;
}

/**
 * Overlays occurrence-scoped correlation fields from a slightly stale
 * correlation response onto live `openIssue`, keeping pod/restart/diagnosis
 * aligned with live crash evidence without erasing the Recent Changes section
 * or its refresh-failed banner.
 */
function mergeCorrelationOntoLiveIssue(open: Issue, fresh: Issue): Issue {
  return {
    ...open,
    correlation: fresh.correlation,
    correlated_changes: fresh.correlated_changes,
    no_recent_changes: fresh.no_recent_changes,
    correlated_changes_incomplete: fresh.correlated_changes_incomplete,
    correlated_changes_more_not_shown: fresh.correlated_changes_more_not_shown,
    ...(fresh.issue_timing !== undefined ? { issue_timing: fresh.issue_timing } : {}),
    ...(fresh.issue_timing_basis !== undefined ? { issue_timing_basis: fresh.issue_timing_basis } : {}),
    ...(fresh.timing_summary !== undefined ? { timing_summary: fresh.timing_summary } : {}),
  };
}

/**
 * Wires a host's issue list (IssuesView or ResourceIssuesSection) to the
 * correlation request and lazy crash-log evidence fetch: the list reports its
 * open row, this fetches for that one issue, and the open row renders the
 * fresh answer. `onNotFound` refreshes the host's list when the open issue is
 * no longer in the subject's answer.
 */
export function useIssueExpansion(onNotFound?: () => void, options?: UseIssueExpansionOptions) {
  const [openIssue, setOpenIssue] = useState<Issue | null>(null);
  const query = useIssueCorrelation(openIssue, openIssue !== null);
  const { data, error, isFetching, refetch, dataUpdatedAt } = query;

  // Align crash-evidence target with the freshest copy of the open issue:
  // adopt a live correlation copy that is equal to or newer than `openIssue`,
  // and fall back to live `openIssue` only when cached correlation is behind.
  const freshIssueForTarget = useMemo(() => {
    if (!openIssue) return null;
    if (data?.correlation_status === "not_found") return null;
    const fresh = data?.issues?.find((candidate) => candidate.id === openIssue.id);
    if (data && !fresh && !data.correlation_status) return null;
    if (fresh && hasCorrelationData(fresh) && !isCorrelationBehindOpenIssue(fresh, openIssue)) {
      return fresh;
    }
    return openIssue;
  }, [openIssue, data]);

  const { support: crashEvidenceSupport } = useRadarFeature("podCrashEvidence");
  const crashTarget = useMemo(
    () => (options?.disableCrashEvidence ? null : resolveIssueCrashTarget(freshIssueForTarget)),
    [options?.disableCrashEvidence, freshIssueForTarget],
  );
  // Avoid firing /api/capabilities?namespace=<ns> on older Radars that do not
  // advertise podCrashEvidence.
  const nsCaps = useNamespacedCapabilities(
    crashEvidenceSupport === "supported" ? crashTarget?.namespace : undefined,
  );
  const crashEnabled =
    crashEvidenceSupport === "supported" &&
    Boolean(crashTarget) &&
    nsCaps.canViewLogs &&
    !nsCaps.logsUnknown;
  const mayTransitionToPrevious = Boolean(
    freshIssueForTarget?.restart_loop || freshIssueForTarget?.reason === "CrashLoopBackOff",
  );
  const transientPollWindowRef = useRef<{ fingerprint: string; startedAt: number } | null>(null);
  const shouldPollIssueCrashEvidence = useCallback(
    (resp: PodCrashEvidenceResponse | undefined) => {
      if (!resp || !crashTarget) return false;
      const entry = crashTarget.preferredContainer
        ? resp.evidence.find((e) => e.container === crashTarget.preferredContainer)
        : resp.evidence.length === 1 && !resp.truncated
          ? resp.evidence[0]
          : undefined;
      if (!entry) return false;
      const transientCurrent = entry.logSource === "current" && mayTransitionToPrevious;
      const transientUnavailable = entry.status === "unavailable";
      if (!transientCurrent && !transientUnavailable) return false;
      // Bound transient polling to 60s per crash target so permanently
      // unavailable pods (e.g. StartError or deleted spot nodes) never poll forever.
      const now = Date.now();
      if (!transientPollWindowRef.current || transientPollWindowRef.current.fingerprint !== crashTarget.fingerprint) {
        transientPollWindowRef.current = { fingerprint: crashTarget.fingerprint, startedAt: now };
      }
      return now - transientPollWindowRef.current.startedAt < 60_000;
    },
    [crashTarget, mayTransitionToPrevious],
  );
  const crashQuery = usePodCrashEvidence(
    crashTarget?.namespace ?? "",
    crashTarget?.podName ?? "",
    crashTarget?.fingerprint ?? "",
    crashEnabled,
    crashEnabled ? 15_000 : undefined,
    crashEnabled ? shouldPollIssueCrashEvidence : undefined,
  );
  const {
    data: crashData,
    error: crashError,
    isFetching: crashFetching,
    refetch: refetchCrashEvidence,
  } = crashQuery;
  // If a cached `current` entry becomes obsolete because restartCount advanced
  // (Terminated(N) -> Running(N+1) with unchanged last_finished_at), refetch
  // immediately to flip the entry and open-logs action to `previous`.
  const currentEntryObsolete = useMemo(() => {
    if (!crashEnabled || !crashTarget || !crashData || crashTarget.expectedRestartCount === undefined) {
      return false;
    }
    const entry = crashTarget.preferredContainer
      ? crashData.evidence.find((e) => e.container === crashTarget.preferredContainer)
      : crashData.evidence.length === 1 && !crashData.truncated
        ? crashData.evidence[0]
        : undefined;
    return Boolean(entry && entry.logSource === "current" && entry.restartCount !== crashTarget.expectedRestartCount);
  }, [crashEnabled, crashTarget, crashData]);
  const lastRefetchedObsoleteRef = useRef<string | null>(null);
  useEffect(() => {
    if (!currentEntryObsolete || !crashTarget) {
      lastRefetchedObsoleteRef.current = null;
      return;
    }
    const key = `${crashTarget.podName}|${crashTarget.expectedRestartCount}`;
    if (lastRefetchedObsoleteRef.current === key) return;
    lastRefetchedObsoleteRef.current = key;
    void refetchCrashEvidence();
  }, [currentEntryObsolete, crashTarget, refetchCrashEvidence]);
  const openLogs = useOptionalOpenLogs();

  const crashEvidence = useMemo(
    () =>
      crashEnabled
        ? issueCrashEvidenceFromQuery(
            crashTarget,
            {
              data: crashData,
              error: crashError,
              isFetching: crashFetching,
              refetch: refetchCrashEvidence,
            },
            openLogs,
          )
        : undefined,
    [
      crashEnabled,
      crashTarget,
      crashData,
      crashError,
      crashFetching,
      refetchCrashEvidence,
      openLogs,
    ],
  );

  const expansion = useMemo(() => {
    if (!openIssue) return undefined;
    const base = issueExpansionFromQuery(openIssue, { data, error, isFetching, dataUpdatedAt, refetch });
    // Keep diagnosis and crash excerpt on the same crash identity: when the
    // 60s-cached correlation copy is behind live `openIssue`, overlay its
    // occurrence-scoped correlation fields onto `openIssue` instead of dropping
    // `base.issue` (which would blank out Recent Changes and `refreshFailed`).
    const alignedBase =
      base.issue && isCorrelationBehindOpenIssue(base.issue, openIssue)
        ? { ...base, issue: mergeCorrelationOntoLiveIssue(openIssue, base.issue) }
        : base;
    return crashEvidence ? { ...alignedBase, crashEvidence } : alignedBase;
  }, [openIssue, data, error, isFetching, dataUpdatedAt, refetch, crashEvidence]);

  // Trigger one correlation refresh when the live row's crash identity moves
  // ahead of the cached correlation copy so both converge without waiting 60s.
  const staleCorrelationKey = useMemo(() => {
    if (!openIssue || !data?.issues) return null;
    const fresh = data.issues.find((candidate) => candidate.id === openIssue.id);
    if (!fresh || !hasCorrelationData(fresh) || !isCorrelationBehindOpenIssue(fresh, openIssue)) {
      return null;
    }
    return [
      openIssue.id,
      issueCrashPodName(openIssue),
      openIssue.category,
      openIssue.last_terminated_reason ?? "",
      openIssue.restart_loop?.container ?? "",
      openIssue.restart_loop?.last_finished_at ?? "",
      openIssue.restart_loop?.restart_count ?? openIssue.restart_count ?? "",
    ].join("|");
  }, [openIssue, data]);
  const lastRefetchedCorrelationRef = useRef<string | null>(null);
  useEffect(() => {
    if (!staleCorrelationKey) {
      lastRefetchedCorrelationRef.current = null;
      return;
    }
    if (lastRefetchedCorrelationRef.current === staleCorrelationKey) return;
    lastRefetchedCorrelationRef.current = staleCorrelationKey;
    void refetch();
  }, [staleCorrelationKey, refetch]);

  const notFoundRef = useRef(onNotFound);
  notFoundRef.current = onNotFound;
  const notFound = expansion?.recentChanges.status === "not_found";
  useEffect(() => {
    if (notFound) notFoundRef.current?.();
  }, [notFound, dataUpdatedAt]);

  const openKey = openIssue ? issueRowKey(openIssue) : null;
  const expandedIssue = useCallback(
    (issue: Issue) => (openKey !== null && issueRowKey(issue) === openKey ? expansion : undefined),
    [openKey, expansion],
  );
  const timelineLinks = useTimelineEventLinks();
  return { onOpenIssueChange: setOpenIssue, expandedIssue, timelineLinks };
}

/**
 * Wires a host's issue list to the batched row lookup: the list reports the
 * rows on screen, this fetches the one change each of them names.
 */
export function useIssueRowNotes() {
  const [visible, setVisible] = useState<Issue[]>([]);
  const rowChanges = useIssueRowChanges(visible);
  return { rowChanges, onVisibleIssuesChange: setVisible };
}
