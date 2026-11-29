import { useMemo, type ReactNode } from "react";
import { ExternalLink } from "lucide-react";
import {
  commitRepoLabel,
  compareEnvironments,
  envCommitLabel,
  type AppCodeEnv,
  type AppCodeEnvComparison,
  type AppCodeWorkload,
  type AppCommit,
} from "../../utils/app-code";
import { CHIP, CHIP_TONE, HEALTH_META, healthOf } from "../../utils/applications";
import { formatRelativeAgeTime } from "../../utils/format";
import { buildCommitBrowseUrl, shortCommitSha } from "../../utils/git-provider-urls";
import { shortRevisionForCommit } from "../gitops/git-source-links";
import { StatusDot, mapHealthToTone } from "../ui/status-tone";

function CommitLink({ commit }: { commit: AppCommit }) {
  const href = buildCommitBrowseUrl(commit.repository, commit.revision);
  const label = shortCommitSha(commit.revision);
  if (!href) return <span className="font-mono">{label}</span>;
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      className="inline-flex items-center gap-0.5 font-mono text-accent-text hover:underline"
    >
      {label}
      <ExternalLink aria-hidden className="h-3 w-3" />
    </a>
  );
}

function Commits({ commits }: { commits: AppCommit[] }) {
  if (commits.length === 0) {
    return <span className="text-theme-text-tertiary">commit not known</span>;
  }
  return (
    <span className="inline-flex flex-wrap items-center gap-x-1.5">
      {commits.map((c) => (
        <CommitLink key={`${c.repository ?? ""}@${c.revision}`} commit={c} />
      ))}
    </span>
  );
}

function deployedBy(env: AppCodeEnv): string | null {
  const d = env.deployment;
  if (!d) return null;
  const tool = d.tool === "argocd" ? "Argo CD" : d.tool === "fluxcd" ? "Flux" : d.tool;
  const rev = d.sources.find((s) => s.revision)?.revision;
  const parts = [`${tool} synced${rev ? ` ${shortRevisionForCommit(rev)}` : ""}`];
  if (d.syncedAt) parts.push(formatRelativeAgeTime(d.syncedAt, ""));
  return parts.filter(Boolean).join(" · ");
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
  return "can't compare";
}

export interface AppEnvIssues {
  count: number;
  critical: number;
}

function EnvRow({
  env,
  viewed,
  comparison,
  multiWorkload,
  onSwitch,
  issues,
}: {
  env: AppCodeEnv;
  viewed?: AppCodeEnv;
  comparison?: AppCodeEnvComparison;
  multiWorkload: boolean;
  onSwitch?: (appKey: string) => void;
  issues?: AppEnvIssues | null;
}) {
  const isViewed = !!viewed && env.appKey === viewed.appKey;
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
        {env.status === "unreadable" ? (
          <span className="text-theme-text-tertiary">
            {env.denied ? "You can't read this environment's Pods" : "Couldn't read right now"}
          </span>
        ) : env.status === "loading" ? (
          <span className="text-theme-text-tertiary">Reading…</span>
        ) : multiWorkload ? (
          <span className="text-theme-text-secondary">
            {env.workloads.length} workloads{env.commits.length > 0 ? ` · ${envCommitLabel(env)}` : ""}
          </span>
        ) : (
          <Commits commits={env.commits} />
        )}
        {env.rolloutNote && (
          <span className="mt-1 block">
            <span className={`${CHIP} ${CHIP_TONE.amber}`}>{env.rolloutNote}</span>
          </span>
        )}
      </td>
      <td className="whitespace-nowrap py-2.5 pr-4 text-xs text-theme-text-secondary">{state}</td>
      <td className="py-2.5 pr-4 text-xs text-theme-text-secondary">{by}</td>
      {issues !== undefined && (
        <td className="whitespace-nowrap py-2.5 pr-4 text-xs">
          {issues == null ? (
            <span className="text-theme-text-tertiary">—</span>
          ) : issues.count === 0 ? (
            <span className="text-theme-text-tertiary">No issues</span>
          ) : (
            <span className={`${CHIP} ${issues.critical > 0 ? CHIP_TONE.rose : CHIP_TONE.amber}`}>
              {issues.critical > 0 ? `${issues.critical} critical` : `${issues.count} warning${issues.count === 1 ? "" : "s"}`}
              {issues.critical > 0 && issues.count > issues.critical ? ` · ${issues.count - issues.critical} more` : ""}
            </span>
          )}
        </td>
      )}
      <td className="whitespace-nowrap py-2.5 text-right text-xs text-theme-text-tertiary">
        {!isViewed && (
          <span className="inline-flex items-baseline gap-3">
            {viewed && verdictText(comparison, viewed)}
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

function WorkloadGrid({ envs, viewed, comparisons }: { envs: AppCodeEnv[]; viewed: AppCodeEnv; comparisons: AppCodeEnvComparison[] }) {
  const rowKey = (w: AppCodeWorkload) => `${w.workload.namespace}/${w.workload.group ?? ""}/${w.workload.kind}/${w.workload.name}`;
  const rows = useMemo(() => {
    const out = new Map<string, AppCodeWorkload>();
    for (const w of viewed.workloads) out.set(rowKey(w), w);
    for (const c of comparisons) for (const w of c.workloads) if (!w.viewed && w.other && !out.has(rowKey(w.other))) out.set(rowKey(w.other), w.other);
    return [...out.entries()];
  }, [viewed, comparisons]);
  const pairFor = (cmp: AppCodeEnvComparison | undefined, key: string) =>
    cmp?.workloads.find((x) => (x.viewed ? rowKey(x.viewed) === key : !!x.other && rowKey(x.other) === key));
  const cell = (env: AppCodeEnv, key: string): ReactNode => {
    const cmp = comparisons.find((c) => c.env.appKey === env.appKey);
    const w = env.appKey === viewed.appKey ? viewed.workloads.find((x) => rowKey(x) === key) : pairFor(cmp, key)?.other;
    if (!w || w.status === "unreadable") return <span className="text-theme-text-tertiary">—</span>;
    if (w.status === "loading") return <span className="text-theme-text-tertiary">Reading…</span>;
    return <Commits commits={w.containers.flatMap((c) => c.commits)} />;
  };
  const verdictFor = (key: string): ReactNode => {
    const vs = comparisons.map((c) => pairFor(c, key));
    if (vs.some((v) => v?.verdict === "differs")) {
      const url = vs.find((v) => v?.verdict === "differs" && v.compareUrl)?.compareUrl;
      return url ? (
        <a href={url} target="_blank" rel="noopener noreferrer" className="text-accent-text hover:underline">differs · compare</a>
      ) : "differs";
    }
    if (vs.length > 0 && vs.every((v) => v?.verdict === "same")) return "same";
    return null;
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
              <td className="px-3 py-1.5 font-medium text-theme-text-primary">{w.workload.name}</td>
              {envs.map((e) => (
                <td key={e.appKey} className="px-3 py-1.5">{cell(e, key)}</td>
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
  issues,
}: {
  envs: AppCodeEnv[];
  /** The environment the page shows. Omit on an all-environments page: the
   *  rows are then compared with each other, not with one of them. */
  viewedKey?: string;
  envTokens: ReadonlySet<string>;
  onSwitch?: (appKey: string) => void;
  /** Current issues per environment (by appKey); null when unknown. Adds an Issues column. */
  issues?: Map<string, AppEnvIssues | null>;
}) {
  const baseKey = viewedKey ?? envs[0]?.appKey ?? "";
  const viewed = viewedKey ? envs.find((e) => e.appKey === viewedKey) : undefined;
  const base = envs.find((e) => e.appKey === baseKey);
  const comparisons = useMemo(() => compareEnvironments(envs, baseKey, envTokens), [envs, baseKey, envTokens]);
  if (!base || envs.length < 2 || (viewedKey && !viewed)) return null;
  const multiWorkload = envs.some((e) => e.workloads.length > 1);
  const repos = new Set(envs.flatMap((e) => e.commits.map(commitRepoLabel)).filter(Boolean));
  const differing = comparisons.filter((c) => c.verdict === "differs");
  const allSame = comparisons.length > 0 && comparisons.every((c) => c.verdict === "same");
  const summary =
    differing.length > 0
      ? viewed
        ? `${differing.map((c) => c.env.env).join(", ")} ${differing.length === 1 ? "runs" : "run"} different code from ${viewed.env}`
        : envs.length === 2
          ? `${envs[0].env} and ${envs[1].env} run different code`
          : "Environments run different code"
      : allSame
        ? "Same code in every environment"
        : null;
  const pairCompare = !viewed && envs.length === 2 && differing.length === 1 ? differing[0].compareUrl : undefined;
  return (
    <section aria-label="Environments" className="rounded-lg border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
      <div className="mb-1 flex flex-wrap items-baseline gap-x-2">
        <h2 className="text-sm font-semibold text-theme-text-primary">Environments</h2>
        {repos.size === 1 && <span className="text-xs text-theme-text-tertiary">{[...repos][0]}</span>}
        {summary && (
          <span className="ml-auto text-xs text-theme-text-secondary">
            {summary}
            {pairCompare && (
              <>
                {" · "}
                <a href={pairCompare} target="_blank" rel="noopener noreferrer" className="text-accent-text hover:underline">compare</a>
              </>
            )}
          </span>
        )}
      </div>
      <div className="overflow-x-auto">
        <table className="w-full text-left text-sm">
          <thead className="sr-only">
            <tr>
              <th>Environment</th>
              <th>Running code</th>
              <th>Status</th>
              <th>Deployed by</th>
              {issues && <th>Issues</th>}
              <th>{viewed ? `Compared with ${viewed.env}` : "Actions"}</th>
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
                issues={issues ? (issues.get(env.appKey) ?? null) : undefined}
              />
            ))}
          </tbody>
        </table>
      </div>
      {multiWorkload && <WorkloadGrid envs={envs} viewed={base} comparisons={comparisons} />}
    </section>
  );
}

/** The Code fact for an application seen in one environment: its commit when
 *  every main container agrees on one. Null otherwise (the Version fact stays). */
export function AppCodeFact({ env }: { env: AppCodeEnv | undefined }) {
  if (!env || env.status !== "known" || env.commits.length !== 1) return null;
  const commit = env.commits[0];
  const repo = commitRepoLabel(commit);
  return (
    <span className="inline-flex min-w-0 items-baseline gap-1.5">
      <CommitLink commit={commit} />
      {repo && <span className="truncate text-theme-text-tertiary">{repo}</span>}
    </span>
  );
}
