import { useMemo, type ReactNode } from "react";
import { ExternalLink } from "lucide-react";
import {
  commitRepoLabel,
  compareEnvironments,
  envCommitLabel,
  unknownReasonLabel,
  workloadFullyKnown,
  type AppCodeEnv,
  type AppCodeEnvComparison,
  type AppCodeWorkload,
  type AppCodeWorkloadComparison,
  type AppCodeWorkloadRef,
  type AppCommit,
} from "../../utils/app-code";
import { CHIP, CHIP_TONE, HEALTH_META, healthOf } from "../../utils/applications";
import { formatRelativeAgeTime } from "../../utils/format";
import { shortCommitSha } from "../../utils/git-provider-urls";
import { CommitPill } from "../code/CommitPill";
import { useRegistryAccessHowTo } from "../code/RegistryAccessContext";
import { shortRevisionForCommit } from "../gitops/git-source-links";
import { StatusDot, mapHealthToTone } from "../ui/status-tone";
import { Tooltip } from "../ui/Tooltip";

type ReasonLine = { where: string; reason: string; images?: string[] };

function reasonLines(workloads: AppCodeWorkload[], prefix = "", skip?: (w: AppCodeWorkload, container: string) => boolean): ReasonLine[] {
  const multi = workloads.length > 1;
  return workloads.flatMap((w): ReasonLine[] =>
    w.status === "unreadable"
      ? [{ where: `${prefix}${w.workload.name}`, reason: "couldn't be read" }]
      : w.unknownReasons
          .filter((r) => !skip?.(w, r.container))
          .map((r) => ({
            where: `${prefix}${multi || prefix ? `${w.workload.name} › ` : ""}${r.container}`,
            reason: unknownReasonLabel(r.reason),
            ...(r.images ? { images: r.images } : {}),
          })),
  );
}

// A container with no commit on either side that runs the same images in both
// doesn't block the comparison, so it isn't named as the reason.
function sameUnknownImages(a: AppCodeWorkload, b: AppCodeWorkload, container: string): boolean {
  const ua = a.unknownContainers.find((c) => c.container === container);
  const ub = b.unknownContainers.find((c) => c.container === container);
  return !!ua && !!ub && ua.digests.length > 0 && ua.digests.join() === ub.digests.join();
}

function dedupeReasonLines(lines: ReasonLine[]): ReasonLine[] {
  const byKey = new Map<string, ReasonLine>();
  for (const line of lines) {
    const key = `${line.where}\0${line.reason}`;
    const existing = byKey.get(key);
    if (!existing) {
      byKey.set(key, line.images ? { ...line, images: [...new Set(line.images)] } : line);
    } else if (line.images?.length) {
      existing.images = [...new Set([...(existing.images ?? []), ...line.images])];
    }
  }
  return [...byKey.values()];
}

function ReasonList({ lines, fallback }: { lines: ReasonLine[]; fallback: string }) {
  const howToFor = useRegistryAccessHowTo();
  const unique = dedupeReasonLines(lines);
  if (unique.length === 0) return <span>{fallback}</span>;
  // Only when every image that needs access is served by the same fix.
  const needsAccess = unique.filter((l) => l.reason === unknownReasonLabel("registry_auth_required"));
  const howTo = needsAccess.length > 0 && needsAccess.every((l) => l.images?.length) ? howToFor(needsAccess.flatMap((l) => l.images!)) : null;
  const registry = !!howTo;
  return (
    <span className="block space-y-0.5">
      {unique.map((l) => (
        <span key={`${l.where}\0${l.reason}`} className="block">
          <span className="font-mono">{l.where}</span>: {l.reason}
        </span>
      ))}
      {registry && <span data-registry-howto="" className="block pt-1 text-theme-text-tertiary">{howTo}</span>}
    </span>
  );
}

/** A muted cell value whose reason is on hover. With `onOpen`, it opens the
 *  workload (whose Source block has the full reason and fix) or switches to
 *  its environment, as the hint says. */
function Explained({ text, lines, fallback, onOpen }: { text: string; lines: ReasonLine[]; fallback: string; onOpen?: OpenTarget }) {
  const unique = dedupeReasonLines(lines);
  const spoken = unique.length > 0 ? unique.map((l) => `${l.where}: ${l.reason}`).join("; ") : fallback;
  const tip = <ReasonList lines={unique} fallback={fallback} />;
  if (onOpen) {
    return (
      <Tooltip content={<span className="block space-y-1">{tip}<span className="block text-theme-text-tertiary">{onOpen.hint}</span></span>}>
        <button
          type="button"
          onClick={onOpen.run}
          aria-label={`${text}. ${spoken}. ${onOpen.hint}`}
          className="text-left text-theme-text-tertiary underline decoration-dotted underline-offset-2 hover:text-theme-text-secondary"
        >
          {text}
        </button>
      </Tooltip>
    );
  }
  return (
    <Tooltip content={tip}>
      <span tabIndex={0} aria-label={`${text}. ${spoken}`} className="cursor-help text-theme-text-tertiary underline decoration-dotted underline-offset-2">
        {text}
      </span>
    </Tooltip>
  );
}

/** What clicking a cell does, in words: "Open worker" or "Switch to prod". */
type OpenTarget = { run: () => void; hint: string };

/** A muted cell that acts when the host can; `where` names its workload and
 *  environment for a screen reader. */
function MutedOpen({ text, where, onOpen }: { text: string; where: string; onOpen?: OpenTarget }) {
  if (!onOpen) return <span className="text-theme-text-tertiary">{text}</span>;
  return (
    <Tooltip content={onOpen.hint}>
      <button type="button" onClick={onOpen.run} aria-label={`${text}: ${where}. ${onOpen.hint}`} className="text-theme-text-tertiary underline decoration-dotted underline-offset-2 hover:text-theme-text-secondary">
        {text}
      </button>
    </Tooltip>
  );
}

/** "since 3h ago" for an environment's single commit, when the server said. */
function sinceOf(commits: AppCommit[]): string | undefined {
  const since = commits.length === 1 ? commits[0].since : undefined
  return since && Number.isFinite(Date.parse(since)) ? since : undefined
}

function SinceNote({ since }: { since: string }) {
  return (
    <Tooltip content={`Running since ${new Date(since).toLocaleString()}`}>
      <span tabIndex={0} className="cursor-help text-theme-text-tertiary">since {formatRelativeAgeTime(since)}</span>
    </Tooltip>
  );
}

function CommitLink({ commit }: { commit: AppCommit }) {
  return <CommitPill revision={commit.revision} repository={commit.repository} />;
}

function uniqueCommits(commits: AppCommit[]): Array<{ key: string; commit: AppCommit }> {
  const seen = new Set<string>();
  const out: Array<{ key: string; commit: AppCommit }> = [];
  for (const commit of commits) {
    const key = `${commit.repository ?? ""}@${commit.revision}`;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push({ key, commit });
  }
  return out;
}

function Commits({ commits, workloads, onOpen }: { commits: AppCommit[]; workloads: AppCodeWorkload[]; onOpen?: OpenTarget }) {
  const distinct = uniqueCommits(commits);
  if (distinct.length === 0) {
    const lines = reasonLines(workloads);
    const reasons = [...new Set(lines.map((l) => l.reason))];
    const text = reasons.length === 1 ? `commit not known · ${reasons[0]}` : "commit not known";
    return <Explained text={text} lines={lines} fallback="Radar couldn't read this image's commit." onOpen={onOpen} />;
  }
  return (
    <span className="inline-flex flex-wrap items-center gap-1">
      {distinct.map(({ key, commit }) => (
        <CommitLink key={key} commit={commit} />
      ))}
    </span>
  );
}

function deployedBy(env: AppCodeEnv): string | null {
  const d = env.deployment;
  if (!d) return null;
  const tool = d.tool === "argocd" ? "Argo CD" : d.tool === "fluxcd" ? "Flux" : d.tool;
  const rev = d.sources.find((s) => s.revision)?.revision;
  const parts = [`${tool} synced config${rev ? ` ${shortRevisionForCommit(rev)}` : ""}`];
  if (d.syncedAt) parts.push(formatRelativeAgeTime(d.syncedAt, ""));
  return parts.filter(Boolean).join(" · ");
}

function workloadHasNoPods(w: AppCodeWorkload): boolean {
  return (
    w.status === "unknown" &&
    w.containers.length === 0 &&
    w.unknownContainers.length === 0 &&
    w.quietContainers.length === 0 &&
    w.unknownReasons.length === 0
  );
}

const STALE_SOURCE_REASON = "source refresh failed; cached code may be out of date";

/** Why one workload pair can't be compared. */
function unknownPairLines(w: AppCodeWorkloadComparison, viewed: AppCodeEnv, other: AppCodeEnv): ReasonLine[] {
  if (!w.viewed || !w.other) {
    const side = (w.viewed ?? w.other)!;
    return [{ where: `${w.name} (${side.workload.namespace})`, reason: `no single match in ${w.viewed ? other.env : viewed.env}` }];
  }
  const a = w.viewed;
  const b = w.other;
  const lines: ReasonLine[] = [
    ...reasonLines([a], `${viewed.env} › `, (x, c) => sameUnknownImages(x, b, c)),
    ...reasonLines([b], `${other.env} › `, (x, c) => sameUnknownImages(a, x, c)),
  ];
  if (a.stale) lines.push({ where: `${viewed.env} › ${a.workload.name}`, reason: STALE_SOURCE_REASON });
  else if (viewed.stale) lines.push({ where: viewed.env, reason: STALE_SOURCE_REASON });
  if (b.stale) lines.push({ where: `${other.env} › ${b.workload.name}`, reason: STALE_SOURCE_REASON });
  else if (other.stale) lines.push({ where: other.env, reason: STALE_SOURCE_REASON });
  if (workloadHasNoPods(a)) lines.push({ where: `${viewed.env} › ${a.workload.name}`, reason: "no running Pods" });
  if (workloadHasNoPods(b)) lines.push({ where: `${other.env} › ${b.workload.name}`, reason: "no running Pods" });
  if (lines.length > 0) return lines;

  const allIn = (x: AppCodeWorkload) => new Set([
    ...x.containers.map((c) => c.container),
    ...x.unknownContainers.map((c) => c.container),
    ...x.quietContainers.map((c) => c.container),
  ]);
  const inA = allIn(a);
  const inB = allIn(b);
  // Keep quiet (no-metadata sidecar) containers unnamed in reason lines.
  const namedA = new Set([...a.containers.map((c) => c.container), ...a.unknownContainers.map((c) => c.container)]);
  const namedB = new Set([...b.containers.map((c) => c.container), ...b.unknownContainers.map((c) => c.container)]);
  for (const c of namedA) {
    if (!inB.has(c)) lines.push({ where: `${w.name} › ${c}`, reason: `only in ${viewed.env}` });
  }
  for (const c of namedB) {
    if (!inA.has(c)) lines.push({ where: `${w.name} › ${c}`, reason: `only in ${other.env}` });
  }
  for (const c of a.containers) {
    if (c.commits.length > 1 || c.pending || c.unresolved) {
      lines.push({ where: `${viewed.env} › ${w.name} › ${c.container}`, reason: "rollout in progress" });
    }
  }
  for (const c of b.containers) {
    if (c.commits.length > 1 || c.pending || c.unresolved) {
      lines.push({ where: `${other.env} › ${w.name} › ${c.container}`, reason: "rollout in progress" });
    }
  }
  if (lines.length > 0) return lines;

  const quietNames = new Set([...a.quietContainers.map((c) => c.container), ...b.quietContainers.map((c) => c.container)]);
  for (const c of quietNames) {
    const qa = a.quietContainers.find((x) => x.container === c);
    const qb = b.quietContainers.find((x) => x.container === c);
    const same = !!qa && !!qb && qa.digests.length > 0 && qa.digests.length === qb.digests.length && qa.digests.every((d, i) => d === qb.digests[i]);
    if (!same) {
      if (qa && qb && (qa.digests.length === 0 || qb.digests.length === 0)) {
        return [{ where: w.name, reason: "sidecar image can't be compared" }];
      }
      return [{ where: w.name, reason: "sidecar image differs" }];
    }
  }

  return [{ where: w.name, reason: "commits can't be matched (short SHAs without a repository)" }];
}

function verdictText(cmp: AppCodeEnvComparison | undefined, viewed: AppCodeEnv): ReactNode {
  if (!cmp) return null;
  if (cmp.verdict === "same") return "same code";
  if (cmp.verdict === "differs") {
    return cmp.compareUrl ? (
      <a href={cmp.compareUrl} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-0.5 text-accent-text hover:underline">
        differs · compare
        <ExternalLink aria-hidden className="h-3 w-3" />
      </a>
    ) : (
      <span className="text-theme-text-primary">differs</span>
    );
  }
  const sides = [viewed, cmp.env];
  if (sides.some((e) => e.status === "loading")) return "reading…";
  if (sides.some((e) => e.status === "unreadable" || e.commits.length === 0)) return null;
  const staleLines: ReasonLine[] = sides
    .filter((e) => e.stale)
    .map((e) => ({ where: e.env, reason: STALE_SOURCE_REASON }));
  if (staleLines.length > 0) {
    return <Explained text="can't compare" lines={staleLines} fallback="Source refresh failed; cached code may be out of date." />;
  }
  const blocking = cmp.workloads.filter((w) => w.verdict === "unknown");
  const lines: ReasonLine[] = blocking.flatMap((w) => unknownPairLines(w, viewed, cmp.env));
  const fallback = !viewed.complete || !cmp.env.complete
    ? "Not every workload could be read in both environments."
    : "Some workloads have no counterpart, or their commits can't be told apart.";
  return <Explained text="can't compare" lines={lines} fallback={fallback} />;
}

function WorkloadsSummary({ env }: { env: AppCodeEnv }) {
  const total = env.workloads.length;
  if (env.commits.length === 0) {
    return <span className="text-theme-text-secondary">{total} workloads · <Commits commits={[]} workloads={env.workloads} /></span>;
  }
  const lines = reasonLines(env.workloads);
  const partly = env.workloads.some((w) => !workloadFullyKnown(w));
  const unknownText =
    lines.length === 1 ? `${lines[0].where} commit not known` : lines.length > 1 ? `${lines.length} commits not known` : "some commits not known";
  return (
    <span className="text-theme-text-secondary">
      {total} workloads ·{" "}
      {env.commits.length === 1 ? <CommitLink commit={env.commits[0]} /> : envCommitLabel(env)}
      {sinceOf(env.commits) && <>{" "}<SinceNote since={sinceOf(env.commits)!} /></>}
      {partly ? (
        <>
          {" · "}
          <Explained text={unknownText} lines={lines} fallback="Some workloads couldn't be read." />
        </>
      ) : !env.complete ? (
        <span className="text-theme-text-tertiary"> · not every workload read</span>
      ) : null}
    </span>
  );
}

function EnvRow({
  env,
  viewed,
  comparison,
  multiWorkload,
  onSwitch,
  notCompared = false,
}: {
  env: AppCodeEnv;
  viewed: AppCodeEnv;
  comparison?: AppCodeEnvComparison;
  multiWorkload: boolean;
  onSwitch?: (appKey: string) => void;
  notCompared?: boolean;
}) {
  const isViewed = env.appKey === viewed.appKey;
  const by = deployedBy(env);
  const health = env.health ? healthOf(env.health) : undefined;
  const state = [health ? HEALTH_META[health].label : null, env.desired ? `${env.ready ?? 0}/${env.desired} ready` : null]
    .filter(Boolean)
    .join(" · ");
  return (
    <tr className="border-t border-theme-border align-baseline first:border-t-0">
      <td className="py-2.5 pr-4">
        <span className="flex items-center gap-1.5 whitespace-nowrap">
          {health && <StatusDot tone={mapHealthToTone(health)} />}
          <span className="font-medium text-theme-text-primary">{env.env}</span>
          {isViewed && <span className={`${CHIP} ${CHIP_TONE.muted}`}>viewing</span>}
        </span>
      </td>
      <td className="py-2.5 pr-4 text-xs">
        {notCompared ? (
          <span className="text-theme-text-secondary">
            {env.workloadCount !== undefined ? `${env.workloadCount} ${env.workloadCount === 1 ? "workload" : "workloads"}` : null}
          </span>
        ) : env.status === "unreadable" ? (
          <span className="text-theme-text-tertiary">
            {env.denied ? "You can't read this environment's Pods" : "Couldn't read right now"}
          </span>
        ) : env.status === "loading" ? (
          <span className="text-theme-text-tertiary">Reading…</span>
        ) : multiWorkload ? (
          <WorkloadsSummary env={env} />
        ) : (
          <span className="inline-flex flex-wrap items-center gap-x-1.5">
            <Commits commits={env.commits} workloads={env.workloads} />
            {sinceOf(env.commits) && <SinceNote since={sinceOf(env.commits)!} />}
          </span>
        )}
        {env.rolloutNote && (
          <span className="mt-1 block">
            <span className={`${CHIP} ${CHIP_TONE.amber}`}>{env.rolloutNote}</span>
          </span>
        )}
      </td>
      <td className="whitespace-nowrap py-2.5 pr-4 text-xs text-theme-text-secondary">{state}</td>
      <td className="py-2.5 pr-4 text-xs text-theme-text-secondary">{by}</td>
      <td className="whitespace-nowrap py-2.5 text-right text-xs text-theme-text-tertiary">
        {!isViewed && (
          <span className="inline-flex items-baseline gap-3">
            {!notCompared && verdictText(comparison, viewed)}
            {onSwitch && (
              <button type="button" onClick={() => onSwitch(env.appKey)} className="text-accent-text hover:underline">
                Open
              </button>
            )}
          </span>
        )}
      </td>
    </tr>
  );
}

export type OpenEnvWorkload = (env: AppCodeEnv, workload: AppCodeWorkloadRef) => void;

function WorkloadGrid({ envs, viewed, comparisons, onOpenWorkload, onSwitch }: { envs: AppCodeEnv[]; viewed: AppCodeEnv; comparisons: AppCodeEnvComparison[]; onOpenWorkload?: OpenEnvWorkload; onSwitch?: (appKey: string) => void }) {
  // In the viewed environment a cell opens its workload; in another, the host
  // can only switch environments, so that is what the cell offers.
  const openIn = (env: AppCodeEnv, ref: AppCodeWorkloadRef): OpenTarget | undefined => {
    if (env.appKey === viewed.appKey) {
      return onOpenWorkload ? { run: () => onOpenWorkload(env, ref), hint: `Open ${ref.name}` } : undefined;
    }
    return onSwitch ? { run: () => onSwitch(env.appKey), hint: `Switch to ${env.env}` } : undefined;
  };
  const rowKey = (w: AppCodeWorkload) => `${w.workload.namespace}/${w.workload.group ?? ""}/${w.workload.kind}/${w.workload.name}`;
  const rows = useMemo(() => {
    const out = new Map<string, AppCodeWorkload>();
    for (const w of viewed.workloads) out.set(rowKey(w), w);
    const pairedOther = new Set<AppCodeWorkload>();
    for (const c of comparisons) {
      for (const w of c.workloads) {
        if (w.viewed && w.other) pairedOther.add(w.other);
        else if (!w.viewed && w.other && !out.has(rowKey(w.other))) out.set(rowKey(w.other), w.other);
      }
    }
    if (viewed.status === "unreadable") {
      for (const e of envs) {
        if (e.appKey === viewed.appKey) continue;
        for (const w of e.workloads) {
          if (!pairedOther.has(w) && !out.has(rowKey(w))) out.set(rowKey(w), w);
        }
      }
    }
    return [...out.entries()].sort(([, a], [, b]) => a.workload.name.localeCompare(b.workload.name) || a.workload.kind.localeCompare(b.workload.kind));
  }, [envs, viewed, comparisons]);
  const pairFor = (cmp: AppCodeEnvComparison | undefined, key: string) =>
    cmp?.workloads.find((x) => (x.viewed ? rowKey(x.viewed) === key : !!x.other && rowKey(x.other) === key));
  const cell = (env: AppCodeEnv, key: string, row: AppCodeWorkload): ReactNode => {
    const cmp = comparisons.find((c) => c.env.appKey === env.appKey);
    const w =
      env.appKey === viewed.appKey
        ? viewed.workloads.find((x) => rowKey(x) === key)
        : pairFor(cmp, key)?.other ?? env.workloads.find((x) => rowKey(x) === key);
    if (env.status === "unreadable") {
      // Only offer an action when this environment's own workload ref is known;
      // otherwise another environment's ref would be passed on click.
      const ownRef = w?.workload;
      return (
        <MutedOpen
          text="can't read"
          where={`${(ownRef ?? row.workload).name} in ${env.env}`}
          onOpen={ownRef ? openIn(env, ownRef) : undefined}
        />
      );
    }
    if (env.status === "loading") return <span className="text-theme-text-tertiary">Reading…</span>;
    if (!w) return <span className="text-theme-text-tertiary">—</span>;
    if (w.status === "unreadable") return <MutedOpen text="can't read" where={`${w.workload.name} in ${env.env}`} onOpen={openIn(env, w.workload)} />;
    if (w.status === "loading") return <span className="text-theme-text-tertiary">Reading…</span>;
    return <Commits commits={w.containers.flatMap((c) => c.commits)} workloads={[w]} onOpen={openIn(env, w.workload)} />;
  };
  const verdictFor = (key: string): ReactNode => {
    const vs = comparisons.map((c) => pairFor(c, key));
    const differing = comparisons.flatMap((c, k) => (vs[k]?.verdict === "differs" ? [{ env: c.env, url: vs[k]!.compareUrl }] : []));
    if (differing.length > 0) {
      if (comparisons.length === 1) {
        return differing[0].url ? (
          <a href={differing[0].url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-0.5 text-accent-text hover:underline">
            differs · compare
            <ExternalLink aria-hidden className="h-3 w-3" />
          </a>
        ) : "differs";
      }
      // Each differing environment gets its own compare link: one link would
      // hide the other pairs.
      const linked = differing.filter((d) => d.url);
      return (
        <span className="inline-flex flex-wrap items-center gap-x-1">
          <span>{differing.map((d) => d.env.env).join(", ")} {differing.length === 1 ? "differs" : "differ"}</span>
          {linked.map((d, n) => (
            <span key={d.env.appKey} className="inline-flex items-center gap-x-1">
              <span aria-hidden>·</span>
              <a
                href={d.url}
                target="_blank"
                rel="noopener noreferrer"
                aria-label={`Compare ${viewed.env} with ${d.env.env}`}
                className="inline-flex items-center gap-0.5 text-accent-text hover:underline"
              >
                {linked.length === 1 && n === 0 ? `compare ${d.env.env}` : d.env.env}
                <ExternalLink aria-hidden className="h-3 w-3" />
              </a>
            </span>
          ))}
        </span>
      );
    }
    if (vs.length > 0 && vs.every((v) => v?.verdict === "same")) return "same";
    if (comparisons.some((c) => c.env.status === "loading") || viewed.status === "loading") return null;
    // Some pairs match and others can't be told: say so, with why.
    const lines = comparisons.flatMap((c, k): ReasonLine[] => {
      const v = vs[k];
      if (!v) return c.env.status === "unreadable" ? [{ where: c.env.env, reason: "couldn't be read" }] : [];
      return v.verdict === "unknown" ? unknownPairLines(v, viewed, c.env) : [];
    });
    return <Explained text="can't compare" lines={lines} fallback="Not every environment's code for this workload is known." />;
  };
  return (
    <div className="mt-3 overflow-x-auto rounded-md border border-theme-border">
      <table className="w-full text-left text-xs">
        <thead>
          <tr className="text-[10px] uppercase tracking-wide text-theme-text-tertiary">
            <th className="px-3 py-1.5 font-medium">Workload</th>
            {envs.map((e) => (
              <th key={e.appKey} className="px-3 py-1.5 font-medium">{e.env}</th>
            ))}
            <th className="px-3 py-1.5" />
          </tr>
        </thead>
        <tbody>
          {rows.map(([key, w]) => (
            <tr key={key} className="border-t border-theme-border">
              <td className="px-3 py-1.5 font-medium text-theme-text-primary">
                {onOpenWorkload && viewed.workloads.some((x) => rowKey(x) === key) ? (
                  <button type="button" onClick={() => onOpenWorkload(viewed, w.workload)} className="text-left font-medium text-accent-text hover:underline">
                    {w.workload.name}
                  </button>
                ) : (
                  w.workload.name
                )}
              </td>
              {envs.map((e) => (
                <td key={e.appKey} className="px-3 py-1.5">{cell(e, key, w)}</td>
              ))}
              <td className="px-3 py-1.5 text-theme-text-tertiary">{verdictFor(key)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/** What runs in each environment of the application, its state, and whether
 *  its code matches the environment being viewed. Shown on the Overview tab. */
export function AppEnvironmentsPanel({
  envs,
  viewedKey,
  envTokens,
  onSwitch,
  onOpenWorkload,
  notComparedOver,
}: {
  envs: AppCodeEnv[];
  viewedKey: string;
  envTokens: ReadonlySet<string>;
  onSwitch?: (appKey: string) => void;
  /** Open a workload of the viewed environment (the grid's workload names
   *  and its muted cells). Another environment's cells use `onSwitch`. */
  onOpenWorkload?: OpenEnvWorkload;
  /** Set to the host's read limit when the app has more workloads than it:
   *  no code was read, so each environment keeps its state and the panel says
   *  why code isn't compared. */
  notComparedOver?: number;
}) {
  const notCompared = notComparedOver !== undefined;
  const viewed = envs.find((e) => e.appKey === viewedKey);
  const comparisons = useMemo(() => (notCompared ? [] : compareEnvironments(envs, viewedKey, envTokens)), [envs, viewedKey, envTokens, notCompared]);
  if (!viewed || envs.length < 2) return null;
  const multiWorkload = !notCompared && envs.some((e) => e.workloads.length > 1);
  const repos = new Set(envs.flatMap((e) => e.commits.map(commitRepoLabel)).filter(Boolean));
  const differing = comparisons.filter((c) => c.verdict === "differs");
  const allSame = comparisons.length > 0 && comparisons.every((c) => c.verdict === "same");
  const summary =
    differing.length > 0
      ? `${differing.map((c) => c.env.env).join(", ")} ${differing.length === 1 ? "runs" : "run"} different code from ${viewed.env}`
      : allSame
        ? "Same code in every environment"
        : null;
  return (
    <section aria-label="Environments" className="rounded-lg border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
      <div className="mb-1 flex flex-wrap items-baseline gap-x-2">
        <h2 className="text-sm font-semibold text-theme-text-primary">Environments</h2>
        {repos.size === 1 && <span className="text-xs text-theme-text-tertiary">{[...repos][0]}</span>}
        {summary && <span className="ml-auto text-xs text-theme-text-secondary">{summary}</span>}
      </div>
      <div className="overflow-x-auto">
        <table className="w-full text-left text-sm">
          <thead className="sr-only">
            <tr>
              <th>Environment</th>
              <th>Running code</th>
              <th>Status</th>
              <th>Deployed by</th>
              <th>Compared with {viewed.env}</th>
            </tr>
          </thead>
          <tbody>
            {envs.map((env) => (
              <EnvRow
                key={env.appKey}
                env={env}
                viewed={viewed}
                comparison={comparisons.find((c) => c.env.appKey === env.appKey)}
                multiWorkload={multiWorkload}
                onSwitch={onSwitch}
                notCompared={notCompared}
              />
            ))}
          </tbody>
        </table>
      </div>
      {multiWorkload && <WorkloadGrid envs={envs} viewed={viewed} comparisons={comparisons} onOpenWorkload={onOpenWorkload} onSwitch={onSwitch} />}
      {notCompared && (
        <p className="mt-3 text-xs text-theme-text-tertiary">
          Code isn&apos;t compared for apps with more than {notComparedOver} workloads across environments. Open a workload to see its commit.
        </p>
      )}
    </section>
  );
}

/** The Code fact for an application seen in one environment: its commit when
 *  every main container agrees on one. Null otherwise (the Version fact stays). */
/** The verified commits the environment runs: one linked commit, or a count
 *  with each workload's commit on hover. Nothing when no commit is verified. */
export function AppCodeFact({ env }: { env: AppCodeEnv | undefined }) {
  if (!env || env.status === "loading" || env.commits.length === 0) return null;
  const missing = reasonLines(env.workloads);
  const partial = env.status === "partial" ? (
    <>
      <span className="text-theme-text-tertiary">·</span>
      <Explained
        text={missing.length === 1 ? `${missing[0].where} not known` : missing.length > 1 ? `${missing.length} not known` : "partly known"}
        lines={missing}
        fallback="Not every workload could be read."
      />
    </>
  ) : null;
  if (env.commits.length === 1) {
    const commit = env.commits[0];
    const repo = commitRepoLabel(commit);
    const since = sinceOf(env.commits);
    const repoNode = repo ? <span className="truncate text-theme-text-tertiary">{repo}</span> : null;
    return (
      <span className="inline-flex min-w-0 items-center gap-1.5">
        <CommitLink commit={commit} />
        {since ? (
          <Tooltip content={`since ${formatRelativeAgeTime(since)} (${new Date(since).toLocaleString()})`}>
            <span tabIndex={0} aria-label={`${repo ? `${repo}, ` : ""}running since ${formatRelativeAgeTime(since)}`} className="min-w-0 cursor-help truncate text-theme-text-tertiary">
              {repo || `since ${formatRelativeAgeTime(since)}`}
            </span>
          </Tooltip>
        ) : repoNode}
        {partial}
      </span>
    );
  }
  const lines = [
    ...new Set(
      env.workloads.flatMap((w) =>
        w.containers.flatMap((c) => c.commits.map((commit) => `${w.workload.name} › ${c.container} ${shortCommitSha(commit.revision)}`)),
      ),
    ),
  ];
  if (env.commits.length === 2) {
    // Two commits read better than "2 commits"; the hover still says which is which.
    return (
      <span className="inline-flex min-w-0 items-center gap-1.5">
        <Tooltip content={<span className="block space-y-0.5">{lines.map((l) => <span key={l} className="block font-mono">{l}</span>)}</span>}>
          <span className="inline-flex items-center gap-1">
            <CommitLink commit={env.commits[0]} />
            <CommitLink commit={env.commits[1]} />
          </span>
        </Tooltip>
        {partial}
      </span>
    );
  }
  const fact = (
    <Tooltip content={<span className="block space-y-0.5">{lines.map((l) => <span key={l} className="block font-mono">{l}</span>)}</span>}>
      <span tabIndex={0} aria-label={`${env.commits.length} commits: ${lines.join("; ")}`} className="cursor-help font-mono underline decoration-dotted underline-offset-2">
        {env.commits.length} commits
      </span>
    </Tooltip>
  );
  return partial ? <span className="inline-flex min-w-0 items-center gap-1.5">{fact}{partial}</span> : fact;
}

/** A workload's verified commits, for a table cell; empty when none is verified. */
export function WorkloadCommits({ workload }: { workload: AppCodeWorkload | undefined }) {
  if (!workload || workload.status === "loading") return <span className="text-theme-text-tertiary">{workload ? "Reading…" : "—"}</span>;
  if (workload.status === "unreadable") return <span className="text-theme-text-tertiary">can&apos;t read</span>;
  return <Commits commits={workload.containers.flatMap((c) => c.commits)} workloads={[workload]} />;
}
