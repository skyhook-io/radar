import { createContext, useContext, useState, type ComponentType, type ReactNode } from "react";
import { commitURLForRepo, compareSyncURL, gitTreeURL, shortRevisionForCommit } from "../gitops/git-source-links";
import { ChevronRight, ExternalLink } from "lucide-react";
import { type AppHistoryAnchor, type AppSourceRef, CHIP, CHIP_TONE } from "../../utils/applications";
import { AlertBanner } from "../ui/drawer-components";
import type { AppCodeChange, AppCodeSetter } from "../../utils/app-code";
import { formatRepoDisplayName } from "../../utils/git-provider-urls";
import { ApproximateTimeMarker, CodeChangeBadge, CodeSetterNote } from "../code/CodeChangeBadge";
import { Tooltip } from "../ui/Tooltip";

// Tooltip's wrapper is inline-flex; a full-width row needs its display overridden inline.
const FULL_WIDTH = { display: "flex", width: "100%" } as const;


/** Where recorded code history starts; a divider is drawn there when older rows are listed. */
export interface DeploysHistoryBoundary {
  atMs: number;
  label: string;
  tooltip: string;
}

export interface ApplicationDeploysProps {
  records: AppHistoryAnchor[];
  source: AppSourceRef;
  onOpenSource?: (source: AppSourceRef) => void;
  unavailable?: boolean;
  loading?: boolean;
  partialSources?: string[];
  /** Running-code changes Radar recorded for the app's workloads, newest first.
   *  Shown between the deliveries by time, never attached to one. */
  codeChanges?: AppCodeChange[];
  /** Prefix code rows with their workload (the app has several). */
  multiWorkload?: boolean;
  /** How far the recorded code changes reach, from the host's timeline. */
  codeChangesNote?: ReactNode;
  historyBoundary?: DeploysHistoryBoundary | null;
  /** The time from which the listed code rows are every running-code change
   *  of the app's workloads. Only a delivery after it can say the running
   *  code didn't change; one before it says the code wasn't recorded. Omit
   *  when the host can't date it: no delivery then says "unchanged". */
  codeRecordedFrom?: number | null;
  /** The current time; tests pass a fixed one. */
  now?: number;
}

export interface ArgoSyncDetailsProps {
  source: AppSourceRef;
  git: NonNullable<AppHistoryAnchor["git"]>;
  revision: string;
}

// The standalone UI package can render Kubernetes records without an Argo API connection.
export const ArgoSyncDetailsContext = createContext<ComponentType<ArgoSyncDetailsProps> | null>(null);

/** What a delivery did to the running code: it shipped the code rows nested
 *  under it; Radar was recording and saw no change once its rollout had time
 *  to settle; or it predates what Radar recorded. */
export type DeliveryCodeNote = "shipped" | "unchanged" | "not_recorded";

const CODE_NOTE_TEXT: Record<DeliveryCodeNote, string> = {
  shipped: "shipped code",
  unchanged: "running code unchanged",
  not_recorded: "code not recorded",
};

function CodeNote({ note }: { note: DeliveryCodeNote }) {
  return (
    <span data-code-note={note} className={note === "shipped" ? "text-xs text-theme-text-secondary" : "text-xs text-theme-text-tertiary"}>
      {CODE_NOTE_TEXT[note]}
    </span>
  );
}

function SourceLink({ href, children }: { href: string; children: string }) {
  return <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 font-medium text-accent-text hover:underline">{children}<ExternalLink aria-hidden className="h-3 w-3" /></a>;
}

export function DeliveryRecord({ record, source, onOpenSource, codeNote }: {
  record: AppHistoryAnchor;
  source: AppSourceRef;
  onOpenSource?: (source: AppSourceRef) => void;
  /** What the delivery did to the running code, as far as Radar knows. */
  codeNote?: DeliveryCodeNote;
}) {
  const [open, setOpen] = useState(false);
  const SyncDetails = useContext(ArgoSyncDetailsContext);
  const git = record.git;
  const revision = record.revision ?? "";
  const commit = git && commitURLForRepo(git.repoURL, revision);
  const compare = git && compareSyncURL(git.repoURL, git.previousRevision, revision);
  const tree = git && git.path && /^[0-9a-f]{40}$/i.test(revision) && gitTreeURL(`${git.repoURL} · ${git.path}`, revision);
  const revisionInTitle = record.type === "helm" && record.title === `Helm revision ${record.revision}`;
  return (
    <details onToggle={event => setOpen(event.currentTarget.open)} className="group border-b border-theme-border last:border-0">
      <summary className="flex cursor-pointer list-none flex-wrap items-center gap-x-3 gap-y-1 px-4 py-3 text-sm hover:bg-theme-hover">
        <ChevronRight aria-hidden className="h-4 w-4 shrink-0 text-theme-text-tertiary group-open:rotate-90" />
        <span className="font-medium text-theme-text-primary">{record.title}</span>
        {!revisionInTitle && <span className="min-w-0 truncate font-mono text-xs text-theme-text-secondary" title={revision}>{git ? shortRevisionForCommit(revision) : revision}</span>}
        {record.status && <span className={`${CHIP} ${historyStatusTone(record.status)}`}>{record.status}</span>}
        {codeNote && <CodeNote note={codeNote} />}
        {record.timestamp && <time dateTime={record.timestamp} className="ml-auto text-xs text-theme-text-tertiary">{new Date(record.timestamp).toLocaleString()}</time>}
      </summary>
      <div className="space-y-2 bg-theme-elevated px-5 py-3 text-sm text-theme-text-secondary">
        {git ? (
          <>
            {open && SyncDetails && <SyncDetails source={source} revision={revision} git={git} />}
            {git.previousRevision && git.previousRevision !== revision && <p>
              Previous sync <code title={git.previousRevision}>{shortRevisionForCommit(git.previousRevision)}</code>
              {" → "}<code title={revision}>{shortRevisionForCommit(revision)}</code>
            </p>}
            {git.previousRevision === revision && <p>Same Git revision as the previous sync.</p>}
            {!commit && <p className="break-all">{git.repoURL}</p>}
            {git.path && <p className="break-all">Source path <code>{git.path}</code></p>}
          </>
        ) : (
          <>
            {record.revision && <p className="break-all font-mono text-xs">Revision {record.revision}</p>}
            {record.source && <p className="break-words">{record.source}</p>}
          </>
        )}
        {record.message && <p className="break-words">{record.message}</p>}
        {record.initiatedBy && <p>{record.initiatedBy === "automated" ? "Automatic sync" : `Initiated by ${record.initiatedBy}`}</p>}
        <div className="flex flex-wrap items-center gap-x-5 gap-y-2">
          {compare && <SourceLink href={compare}>Compare synced revisions</SourceLink>}
          {commit && <SourceLink href={commit}>View commit</SourceLink>}
          {tree && <SourceLink href={tree}>Browse source at this revision</SourceLink>}
          {onOpenSource && <button type="button" className="font-medium text-accent-text hover:underline" onClick={() => onOpenSource(source)}>View {sourceObjectLabel(source)}</button>}
        </div>
      </div>
    </details>
  );
}

export function CodeChangeRow({ change, multiWorkload, showContainer = false, gitops = false, nested = false }: { change: AppCodeChange; multiWorkload?: boolean; showContainer?: boolean; gitops?: boolean; nested?: boolean }) {
  const repo = change.to.repository ? formatRepoDisplayName(change.to.repository) : "";
  return (
    <div className={`flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-theme-border bg-theme-elevated/40 py-3 text-sm last:border-0 ${nested ? "ml-8 border-l-2 pl-3 pr-4" : "px-4"}`}>
      {multiWorkload && <span className="font-medium text-theme-text-primary">{change.workload.name}</span>}
      <CodeChangeBadge from={change.from} omittedFrom={change.omittedFrom} to={change.to} rolledBack={change.rolledBack} />
      {(repo || (change.container && (multiWorkload || showContainer))) && (
        <span className="min-w-0 text-xs text-theme-text-tertiary">
          {repo}
          {change.container && (multiWorkload || showContainer) && `${repo ? " " : ""}· ${change.container}`}
        </span>
      )}
      {change.rolledBack && <span className={`${CHIP} ${CHIP_TONE.neutral}`}>Rolled back</span>}
      {change.reconstructed && <span className={`${CHIP} ${CHIP_TONE.neutral}`}>From ReplicaSet history</span>}
      {change.setBy && <CodeSetterNote setBy={change.setBy} gitops={gitops} />}
      {change.approximateTime && <ApproximateTimeMarker />}
      <time dateTime={change.timestamp} className="ml-auto text-xs text-theme-text-tertiary">
        {change.approximateTime ? "after " : ""}{new Date(change.timestamp).toLocaleString()}
      </time>
    </div>
  );
}

function managerOf(source: AppSourceRef): AppCodeSetter["by"] | undefined {
  if (source.type !== "gitops") return undefined;
  return source.tool === "argocd" ? "argocd" : source.tool === "fluxcd" ? "flux" : undefined;
}

type DeployGroup =
  | { record: Extract<DeployItem, { type: "record" }>; nested: Array<Extract<DeployItem, { type: "code" }>>; code?: undefined }
  | { record?: undefined; nested?: undefined; code: Extract<DeployItem, { type: "code" }> };

const NEST_WINDOW_MS = 30 * 60 * 1000;

// Only terminal successful delivery records can own a code change; in-progress
// or failed states (Running, Terminating, Reconciling, Suspended, Failed,
// Error) are excluded. Empty status covers Argo CD status.history entries.
const QUALIFYING_DELIVERY_STATUSES = new Set([
  "",
  "succeeded",
  "healthy",
  "recorded",
  "deployed",
  "superseded",
]);

function isQualifyingDelivery(record: AppHistoryAnchor): boolean {
  return QUALIFYING_DELIVERY_STATUSES.has((record.status ?? "").trim().toLowerCase());
}

// A code change the app's own GitOps manager set sits under the delivery that
// shipped it: the closest earlier qualifying delivery within NEST_WINDOW_MS,
// falling back to a later one only if none earlier qualifies (Argo CD and Flux
// sometimes stamp a delivery when it finishes, after its Pods started), with
// no other delivery or outside change between them. Everything else stands
// alone, so the list stays in time order.
function groupBySync(items: DeployItem[], manager: AppCodeSetter["by"] | undefined): DeployGroup[] {
  const attachedTo = new Map<number, number>();
  if (manager) {
    items.forEach((item, ci) => {
      // A rebuilt row's time is only a lower bound: it can't place the change
      // next to a delivery.
      if (item.type !== "code" || item.change.setBy?.by !== manager || item.change.approximateTime) return;
      let bestEarlier = -1;
      let bestEarlierGap = Infinity;
      let bestLater = -1;
      let bestLaterGap = Infinity;
      items.forEach((other, ri) => {
        if (other.type !== "record" || !Number.isFinite(other.time) || !isQualifyingDelivery(other.record)) return;
        const gap = Math.abs(item.time - other.time);
        if (gap > NEST_WINDOW_MS) return;
        const [lo, hi] = ci < ri ? [ci, ri] : [ri, ci];
        // Another delivery (failed or in-progress ones too) or a change
        // someone else made in between means this delivery isn't the one that
        // shipped it; the same manager's other changes from one sync are not a
        // barrier.
        if (items.slice(lo + 1, hi).some((x) => x.type === "record" || x.change.setBy?.by !== manager)) return;
        if (other.time <= item.time) {
          if (gap < bestEarlierGap) {
            bestEarlier = ri;
            bestEarlierGap = gap;
          }
        } else if (gap < bestLaterGap) {
          bestLater = ri;
          bestLaterGap = gap;
        }
      });
      const best = bestEarlier >= 0 ? bestEarlier : bestLater;
      if (best >= 0) attachedTo.set(ci, best);
    });
  }
  const out: DeployGroup[] = [];
  items.forEach((item, i) => {
    if (item.type === "code") {
      if (!attachedTo.has(i)) out.push({ code: item });
      return;
    }
    const nested = items.filter((_, ci) => attachedTo.get(ci) === i) as Array<Extract<DeployItem, { type: "code" }>>;
    out.push({ record: item, nested });
  });
  return out;
}

type DeployItem =
  | { type: "record"; key: string; time: number; record: AppHistoryAnchor }
  | { type: "code"; key: string; time: number; change: AppCodeChange };

export function ApplicationDeploys({ records, source, partialSources, unavailable, loading, onOpenSource, codeChanges, multiWorkload, codeChangesNote, historyBoundary, codeRecordedFrom, now = Date.now() }: ApplicationDeploysProps) {
  // Newest first. Deliveries without a time keep their order after timed rows.
  // Keys stay stable as new deliveries arrive (an open row stays open); a
  // repeated record gets its occurrence number.
  // Name the container when one workload's changes span several containers.
  const showContainer = new Set((codeChanges ?? []).map((c) => `${c.workload.namespace}/${c.workload.name}/${c.container}`)).size >
    new Set((codeChanges ?? []).map((c) => `${c.workload.namespace}/${c.workload.name}`)).size;
  const seen = new Map<string, number>();
  const items: DeployItem[] = [
    ...(unavailable ? [] : records).map((record): DeployItem => {
      const base = JSON.stringify([record.type, record.title, record.timestamp, record.revision]);
      const n = seen.get(base) ?? 0;
      seen.set(base, n + 1);
      return {
      type: "record",
      key: n ? `${base}#${n}` : base,
      time: record.timestamp ? Date.parse(record.timestamp) : Number.NEGATIVE_INFINITY,
      record,
      };
    }),
    ...(codeChanges ?? []).map((change): DeployItem => ({ type: "code", key: change.id, time: Date.parse(change.timestamp), change })),
  ].sort((a, b) => (b.time === a.time ? 0 : b.time > a.time ? 1 : -1));
  const manager = managerOf(source);
  const exactCodeTimes = items
    .filter((x) => x.type === "code" && !x.change.approximateTime && Number.isFinite(x.time))
    .map((x) => x.time);
  const recordedFrom = codeRecordedFrom != null && Number.isFinite(codeRecordedFrom) ? codeRecordedFrom : undefined;
  const boundaryAt = historyBoundary && Number.isFinite(historyBoundary.atMs) ? historyBoundary.atMs : undefined;
  const recordingStart = Math.max(boundaryAt ?? -Infinity, recordedFrom ?? -Infinity);
  const recordingBoundary = Number.isFinite(recordingStart) ? recordingStart : undefined;
  // A rebuilt change with an approximate time happened between its lower-bound
  // time and when recording began (or a newer exact code row), so it only
  // blocks "unchanged" within that window.
  const approximateWindows = (codeChanges ?? [])
    .filter((c) => c.approximateTime)
    .map((c) => Date.parse(c.timestamp))
    .filter(Number.isFinite)
    .map((start) => {
      let end = Infinity;
      if (recordingBoundary !== undefined && recordingBoundary > start) end = recordingBoundary;
      for (const ct of exactCodeTimes) {
        if (ct > start && ct < end) end = ct;
      }
      return [start, end] as const;
    });
  const noteFor = (group: DeployGroup): DeliveryCodeNote | undefined => {
    if (!manager || !group.record) return undefined;
    if (group.nested.length > 0) return "shipped";
    const t = group.record.time;
    if (!Number.isFinite(t)) return undefined;
    if ((boundaryAt !== undefined && t < boundaryAt) || (recordedFrom !== undefined && t < recordedFrom)) return "not_recorded";
    if (recordedFrom === undefined || now - t < SETTLE_MS) return undefined;
    if (approximateWindows.some(([start, end]) => t >= start && t < end)) return undefined;
    // A change this delivery may have caused can stand alone (another change
    // came between them): then it isn't a delivery that changed nothing.
    if (exactCodeTimes.some((ct) => Math.abs(ct - t) <= NEST_WINDOW_MS)) return undefined;
    return "unchanged";
  };
  const rows = collapseRuns(groupBySync(items, manager), noteFor, recordingBoundary);
  return (
    <div className="min-h-0 flex-1 overflow-y-auto p-4 sm:p-6">
      <section className="overflow-hidden rounded-lg border border-theme-border bg-theme-surface">
        <header className="border-b border-theme-border px-4 py-3">
          <h2 className="text-sm font-semibold text-theme-text-primary">{sourceObjectLabel(source)} · {source.name}</h2>
          <p className="mt-1 text-xs text-theme-text-secondary">{source.namespace && `${source.namespace} · `}{codeChanges?.length ? "Recorded deliveries and code changes" : "Recorded deliveries"}</p>
        </header>
        {unavailable && <AlertBanner variant="warning" title="Delivery records could not be refreshed" />}
        {!unavailable && !!partialSources?.length && <AlertBanner variant="warning" title="Some delivery records are unavailable" items={partialSources} />}
        {loading && <p role="status" className="p-4 text-sm text-theme-text-secondary">Loading delivery records…</p>}
        {!unavailable && !loading && !items.length && !partialSources?.length && <p className="p-4 text-sm text-theme-text-secondary">This source has no recorded deliveries.</p>}
        {rows.map((row, i) => {
          const time = rowTime(row);
          // One divider, above the first row older than the boundary, and only
          // when such a row exists: a recent-only list says nothing.
          const firstOlder = historyBoundary != null && time < historyBoundary.atMs &&
            rows.findIndex((r) => rowTime(r) < historyBoundary.atMs) === i;
          const node = row.kind === "run" ? (
            <DeliveryRun key={row.groups[0].record.key} groups={row.groups} note={row.note} source={source} onOpenSource={onOpenSource} />
          ) : row.group.record ? (
          <div key={row.group.record.key}>
            <DeliveryRecord record={row.group.record.record} source={source} onOpenSource={onOpenSource} codeNote={row.note} />
            {row.group.nested.map((c) => <CodeChangeRow key={c.key} change={c.change} multiWorkload={multiWorkload} showContainer={showContainer} gitops nested />)}
          </div>
        ) : (
          <CodeChangeRow key={row.group.code!.key} change={row.group.code!.change} multiWorkload={multiWorkload} showContainer={showContainer} gitops={source.type === "gitops"} />
        );
          if (!firstOlder) return node;
          return [
            <Tooltip key={`boundary-${historyBoundary!.atMs}`} content={historyBoundary!.tooltip} wrapperClassName="block" wrapperStyle={FULL_WIDTH}>
              <div role="separator" tabIndex={0} aria-label={historyBoundary!.label} data-history-boundary="" className="flex w-full items-center focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent gap-2 border-b border-theme-border bg-theme-base px-4 py-1 text-xs text-theme-text-tertiary before:flex-1 before:border-t before:border-dashed before:border-theme-border after:flex-1 after:border-t after:border-dashed after:border-theme-border">
                {historyBoundary!.label}
              </div>
            </Tooltip>,
            node,
          ];
        })}
        {codeChangesNote && <div className="border-t border-theme-border px-4 py-2 text-xs text-theme-text-tertiary">{codeChangesNote}</div>}
      </section>
    </div>
  );
}

// A delivery's rollout needs a moment before "unchanged" can be said of it.
const SETTLE_MS = 5 * 60 * 1000;

type RecordGroup = Extract<DeployGroup, { record: object }>;
type DeployRow =
  | { kind: "single"; group: DeployGroup; note?: DeliveryCodeNote }
  | { kind: "run"; groups: RecordGroup[]; note?: DeliveryCodeNote };

function rowTime(row: DeployRow): number {
  if (row.kind === "run") return row.groups[0].record.time;
  return row.group.record ? row.group.record.time : row.group.code!.time;
}

// Consecutive deliveries of one revision that shipped no code (a sync loop, a
// periodic reconcile) read as one row. Rows on either side of the recording
// boundary, or with a different note or status, stay apart.
function collapseRuns(groups: DeployGroup[], noteFor: (g: DeployGroup) => DeliveryCodeNote | undefined, boundary?: number): DeployRow[] {
  const rows: DeployRow[] = [];
  const runKey = (g: DeployGroup): string | null => {
    if (!g.record || g.nested.length > 0 || !g.record.record.revision || !Number.isFinite(g.record.time)) return null;
    const r = g.record.record;
    return JSON.stringify([r.type, r.title, r.revision, r.status ?? "", noteFor(g) ?? "", boundary !== undefined && g.record.time < boundary]);
  };
  let prevKey: string | null = null;
  for (const g of groups) {
    const key = runKey(g);
    const last = rows[rows.length - 1];
    if (key && key === prevKey && last) {
      if (last.kind === "run") last.groups.push(g as RecordGroup);
      else rows[rows.length - 1] = { kind: "run", groups: [last.group as RecordGroup, g as RecordGroup], note: last.note };
    } else {
      rows.push({ kind: "single", group: g, note: noteFor(g) });
    }
    prevKey = key;
  }
  return rows;
}

function DeliveryRun({ groups, note, source, onOpenSource }: { groups: RecordGroup[]; note?: DeliveryCodeNote; source: AppSourceRef; onOpenSource?: (source: AppSourceRef) => void }) {
  const first = groups[0].record.record;
  const newest = first.timestamp!;
  const oldest = groups[groups.length - 1].record.record.timestamp!;
  const revision = first.revision ?? "";
  return (
    <details data-delivery-run={groups.length} className="group/run border-b border-theme-border last:border-0">
      <summary className="flex cursor-pointer list-none flex-wrap items-center gap-x-3 gap-y-1 px-4 py-3 text-sm hover:bg-theme-hover">
        <ChevronRight aria-hidden className="h-4 w-4 shrink-0 text-theme-text-tertiary group-open/run:rotate-90" />
        <span className="font-medium text-theme-text-primary">{first.title}</span>
        <span className="font-mono text-xs text-theme-text-secondary" title={revision}>
          {first.git ? shortRevisionForCommit(revision) : revision} ×{groups.length}
        </span>
        {first.status && <span className={`${CHIP} ${historyStatusTone(first.status)}`}>{first.status}</span>}
        {note && <CodeNote note={note} />}
        <span className="ml-auto text-xs text-theme-text-tertiary">
          <time dateTime={oldest}>{new Date(oldest).toLocaleString()}</time>
          {" – "}
          <time dateTime={newest}>{new Date(newest).toLocaleString()}</time>
        </span>
      </summary>
      <div className="border-t border-theme-border pl-6">
        {groups.map((g) => (
          <DeliveryRecord key={g.record.key} record={g.record.record} source={source} onOpenSource={onOpenSource} codeNote={note} />
        ))}
      </div>
    </details>
  );
}

export function historyStatusTone(status: string): string {
  const s = status.toLowerCase();
  if (s.includes("fail") || s.includes("error")) return CHIP_TONE.rose;
  if (s.includes("running") || s.includes("pending") || s.includes("progress"))
    return CHIP_TONE.amber;
  if (s.includes("succeed") || s.includes("deployed") || s.includes("ready"))
    return CHIP_TONE.emerald;
  return CHIP_TONE.muted;
}

export function sourceObjectLabel(source: AppSourceRef): string {
  if (source.type === "helm") return "Helm release";
  if (source.tool === "argocd" || source.kind.toLowerCase() === "application")
    return "Argo CD application";
  if (source.kind.toLowerCase() === "helmrelease") return "Flux HelmRelease";
  if (source.kind.toLowerCase() === "kustomization")
    return "Flux Kustomization";
  return "GitOps source";
}
