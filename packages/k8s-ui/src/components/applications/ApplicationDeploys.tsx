import { createContext, useContext, useState, type ComponentType, type ReactNode } from "react";
import { commitURLForRepo, compareSyncURL, gitTreeURL, shortRevisionForCommit } from "../gitops/git-source-links";
import { ChevronRight, ExternalLink } from "lucide-react";
import { type AppHistoryAnchor, type AppSourceRef, CHIP, CHIP_TONE } from "../../utils/applications";
import { AlertBanner } from "../ui/drawer-components";
import { buildCommitCompareUrl, repoIdentity, type AppCodeChange, type AppCodeSetter, type AppCodeSide } from "../../utils/app-code";
import { buildCommitBrowseUrl, formatRepoDisplayName, shortCommitSha } from "../../utils/git-provider-urls";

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
}

export interface ArgoSyncDetailsProps {
  source: AppSourceRef;
  git: NonNullable<AppHistoryAnchor["git"]>;
  revision: string;
}

// The standalone UI package can render Kubernetes records without an Argo API connection.
export const ArgoSyncDetailsContext = createContext<ComponentType<ArgoSyncDetailsProps> | null>(null);

function SourceLink({ href, children }: { href: string; children: string }) {
  return <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 font-medium text-accent-text hover:underline">{children}<ExternalLink aria-hidden className="h-3 w-3" /></a>;
}

export function DeliveryRecord({ record, source, onOpenSource }: {
  record: AppHistoryAnchor;
  source: AppSourceRef;
  onOpenSource?: (source: AppSourceRef) => void;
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

function CodeSideLabel({ side }: { side: AppCodeSide }) {
  if (side.revision) {
    const href = buildCommitBrowseUrl(side.repository, side.revision);
    const label = shortCommitSha(side.revision);
    return href ? (
      <a href={href} target="_blank" rel="noopener noreferrer" className="font-mono text-accent-text hover:underline">{label}</a>
    ) : (
      <span className="font-mono">{label}</span>
    );
  }
  const digest = side.digest?.split("@").pop()?.replace(/^sha256:/, "").slice(0, 12);
  const imageName = !digest && side.image ? side.image.split("/").pop() : undefined;
  return <span className="text-theme-text-tertiary" title={side.digest || side.image}>{digest ? `image ${digest}` : imageName ?? "image"} (commit not known)</span>;
}

const SETTER_NAME: Record<string, string> = { argocd: "Argo CD", flux: "Flux", helm: "Helm" };

function SetterNote({ setBy, gitops }: { setBy: AppCodeSetter; gitops: boolean }) {
  if (setBy.by === "kubectl") {
    return (
      <span className={gitops ? `${CHIP} ${CHIP_TONE.amber}` : "text-xs text-theme-text-tertiary"}>
        image set with kubectl{gitops ? ", not from Git" : ""}
      </span>
    );
  }
  return <span className="text-xs text-theme-text-tertiary">image set by {SETTER_NAME[setBy.by] ?? setBy.manager}</span>;
}

export function CodeChangeRow({ change, multiWorkload, showContainer = false, gitops = false, nested = false }: { change: AppCodeChange; multiWorkload?: boolean; showContainer?: boolean; gitops?: boolean; nested?: boolean }) {
  const to = change.to;
  const single = change.from.length === 1 ? change.from[0] : undefined;
  const compare = single?.revision && to.revision && single.repository && to.repository &&
    repoIdentity(single.repository) === repoIdentity(to.repository)
    ? buildCommitCompareUrl(to.repository, single.revision, to.revision)
    : undefined;
  const repo = to.repository ? formatRepoDisplayName(to.repository) : "";
  return (
    <div className={`flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-theme-border bg-theme-elevated/40 py-3 text-sm last:border-0 ${nested ? "ml-8 border-l-2 pl-3 pr-4" : "px-4"}`}>
      <span className={`${CHIP} ${CHIP_TONE.sky}`}>Code</span>
      {multiWorkload && <span className="font-medium text-theme-text-primary">{change.workload.name}</span>}
      <span className="inline-flex min-w-0 flex-wrap items-center gap-x-1.5 text-theme-text-secondary">
        {change.from.length === 0 ? (
          <span className="text-theme-text-tertiary">started</span>
        ) : (
          change.from.map((side, i) => (
            <span key={`${side.digest ?? ""}${i}`} className="inline-flex items-center gap-1">
              {i > 0 && ", "}
              <CodeSideLabel side={side} />
            </span>
          ))
        )}
        {change.omittedFrom > 0 && <span className="text-theme-text-tertiary">+{change.omittedFrom} more</span>}
        <span aria-hidden>→</span>
        <CodeSideLabel side={to} />
        {repo && <span className="text-theme-text-tertiary">{repo}</span>}
        {change.container && (multiWorkload || showContainer) && <span className="text-theme-text-tertiary">· {change.container}</span>}
      </span>
      {change.rolledBack && <span className={`${CHIP} ${CHIP_TONE.neutral}`}>Rolled back</span>}
      {change.reconstructed && <span className={`${CHIP} ${CHIP_TONE.neutral}`}>From ReplicaSet history</span>}
      {change.setBy && <SetterNote setBy={change.setBy} gitops={gitops} />}
      {compare && <SourceLink href={compare}>Compare</SourceLink>}
      <time dateTime={change.timestamp} className="ml-auto text-xs text-theme-text-tertiary">{new Date(change.timestamp).toLocaleString()}</time>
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

// A code change the app's own GitOps manager set sits under the delivery that
// shipped it: the nearest successful delivery within NEST_WINDOW_MS on either
// side (Argo CD and Flux stamp a delivery when it finishes, often after its
// Pods started), with no other delivery or outside change between them. Everything else
// stands alone, so the list stays in time order.
function groupBySync(items: DeployItem[], manager: AppCodeSetter["by"] | undefined): DeployGroup[] {
  const attachedTo = new Map<number, number>();
  if (manager) {
    items.forEach((item, ci) => {
      if (item.type !== "code" || item.change.setBy?.by !== manager) return;
      let best = -1;
      let bestGap = Infinity;
      items.forEach((other, ri) => {
        if (other.type !== "record" || !Number.isFinite(other.time) || /fail|error/i.test(other.record.status ?? "")) return;
        const gap = Math.abs(item.time - other.time);
        if (gap > NEST_WINDOW_MS || gap >= bestGap) return;
        const [lo, hi] = ci < ri ? [ci, ri] : [ri, ci];
        // Another delivery (failed ones too) or a change someone else made in
        // between means this delivery isn't the one that shipped it; the same
        // manager's other changes from one sync are not a barrier.
        if (items.slice(lo + 1, hi).some((x) => x.type === "record" || x.change.setBy?.by !== manager)) return;
        best = ri;
        bestGap = gap;
      });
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

export function ApplicationDeploys({ records, source, partialSources, unavailable, loading, onOpenSource, codeChanges, multiWorkload, codeChangesNote }: ApplicationDeploysProps) {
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
        {groupBySync(items, managerOf(source)).map((group) => group.record ? (
          <div key={group.record.key}>
            <DeliveryRecord record={group.record.record} source={source} onOpenSource={onOpenSource} />
            {group.nested.map((c) => <CodeChangeRow key={c.key} change={c.change} multiWorkload={multiWorkload} showContainer={showContainer} gitops nested />)}
          </div>
        ) : (
          <CodeChangeRow key={group.code!.key} change={group.code!.change} multiWorkload={multiWorkload} showContainer={showContainer} gitops={source.type === "gitops"} />
        ))}
        {codeChangesNote && <div className="border-t border-theme-border px-4 py-2 text-xs text-theme-text-tertiary">{codeChangesNote}</div>}
      </section>
    </div>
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
