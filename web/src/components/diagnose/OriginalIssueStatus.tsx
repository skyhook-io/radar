import { useSyncExternalStore } from "react";
import { focusManager, useQuery } from "@tanstack/react-query";
import { ArrowRight, Check, CircleHelp, Clock3, TriangleAlert } from "lucide-react";
import { categoryLabel } from "@skyhook-io/k8s-ui";
import { getApiBase } from "../../api/config";
import { useCurrentConnectionId } from "../../api/connectionBinding";
import { DiagnoseError, getOriginalIssue, type OriginalIssueObservation, type RunSummary } from "../../api/diagnose";
import { Tooltip } from "../ui/Tooltip";
import { formatVisitTime } from "../issues/sinceLastVisit";
import type { DiagnosisResourceRef } from "./diagnoseEvidenceTypes";

// Only the reasons that say more than the status beside the title.
const explanations: Partial<Record<OriginalIssueObservation['reason'], string>> = {
  detected_again: 'The latest detection has a newer onset.',
  unverified_origin: 'Radar could not verify which issue started this investigation.',
  incomplete_read: 'Radar received a partial list of issues for this resource.',
  unconfirmed_health: 'The issue was absent from the latest check. Resource health is still unconfirmed.',
  recently_stable: 'Containers have been stable during the latest check. Check for recurrence.',
  target_changed: 'Radar could not confirm that this is the same resource that opened the issue.',
  different_occurrence: 'Radar found a different occurrence of this issue.',
  read_unavailable: 'Radar could not read the current resource state.',
};
const neutralTone = 'bg-theme-hover text-theme-text-secondary';
const states = {
  active: { label: 'Detected', Icon: TriangleAlert, tone: 'bg-amber-50 text-amber-700 dark:bg-amber-950/50 dark:text-amber-300' },
  cleared: { label: 'Cleared', Icon: Check, tone: 'bg-emerald-50 text-emerald-700 dark:bg-emerald-950/50 dark:text-emerald-300' },
  unknown: { label: 'Unconfirmed', Icon: CircleHelp, tone: neutralTone },
  checking: { label: 'Checking', Icon: Clock3, tone: neutralTone },
};
const pollInterval = 30_000;
const pageFocused = () => focusManager.isFocused();
const cannotRead = (error: unknown) => error instanceof DiagnoseError && [401, 403, 404].includes(error.status);

export function useOriginalIssueStatus(runId: string, enabled: boolean) {
  const base = getApiBase();
  const connection = useCurrentConnectionId(base);
  const foreground = useSyncExternalStore(focusManager.subscribe, pageFocused);
  return useQuery({
    queryKey: ["original-issue", base, connection, runId],
    queryFn: ({ signal }) => getOriginalIssue(runId, signal),
    enabled: enabled && foreground,
    staleTime: pollInterval,
    retry: false,
    refetchInterval: current => cannotRead(current.state.error) ? false : pollInterval,
    refetchIntervalInBackground: false,
  });
}

export function OriginalIssueStatus({ run, query, onOpenResource }: {
  run: RunSummary;
  query: ReturnType<typeof useOriginalIssueStatus>;
  onOpenResource?: (resource: DiagnosisResourceRef) => void;
}) {
  if (cannotRead(query.error)) return null;
  const observation = query.isError ? undefined : query.data;
  const { label, Icon, tone } = states[observation?.status ?? (query.isPending ? 'checking' : 'unknown')];
  const statusLabel = observation?.reason === 'recently_stable' ? 'Currently stable' : label;
  const description = observation
    ? observation.evidence || explanations[observation.reason]
    : query.isPending ? undefined : 'Radar could not confirm the current state of this issue.';
  return (
    <section aria-label="Original issue" className="rounded-lg border border-theme-border bg-theme-surface px-3 py-1.5">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <h3 className="text-sm font-semibold text-theme-text-primary">
          {observation?.category ? `Original issue · ${categoryLabel(observation.category)}` : "Original issue"}
        </h3>
        <span role="status" className={"inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-xs font-medium " + tone}>
          <Icon size={13} aria-hidden />{statusLabel}
        </span>
        {observation?.checkedAt && (
          <Tooltip content={new Date(observation.checkedAt).toLocaleString()}>
            <time dateTime={observation.checkedAt} tabIndex={0} className="rounded text-xs text-theme-text-tertiary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/50">
              Checked {formatVisitTime(Date.parse(observation.checkedAt), Date.now())}
              <span className="sr-only"> ({new Date(observation.checkedAt).toLocaleString()})</span>
            </time>
          </Tooltip>
        )}
        {run.kind && run.name && onOpenResource && (
          <button type="button" className="ml-auto inline-flex min-h-8 items-center gap-1 text-xs font-medium text-accent-text hover:underline"
            onClick={() => onOpenResource({ kind: run.kind, group: run.group, namespace: run.namespace, name: run.name })}>
            {observation?.reason === "target_changed" ? "View current " : "View "}{run.kind}<ArrowRight size={13} aria-hidden />
          </button>
        )}
        {query.isError && <button type="button" className="min-h-8 text-xs font-medium text-accent-text hover:underline" onClick={() => void query.refetch()}>Retry</button>}
      </div>
      {description && (
        <p className="pb-1 text-xs text-theme-text-secondary">
          {description}{observation?.reason === 'recently_stable' && observation.evidence && ' Check for recurrence before closing the incident.'}
        </p>
      )}
    </section>
  );
}
