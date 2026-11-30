import { useMemo, type ReactNode } from "react";
import { ExternalLink } from "lucide-react";
import {
  baselineEnv,
  commitRepoLabel,
  compareEnvironments,
  envCommitLabel,
  type AppCodeEnv,
  type AppCodeEnvComparison,
  type AppCodeWorkload,
  type AppCommit,
} from "../../utils/app-code";
import { CHIP, CHIP_TONE, HEALTH_META, envRank, healthOf } from "../../utils/applications";
import { formatRelativeAgeTime } from "../../utils/format";
import { buildCommitBrowseUrl, shortCommitSha } from "../../utils/git-provider-urls";
import { shortRevisionForCommit } from "../gitops/git-source-links";
import { StatusDot, mapHealthToTone } from "../ui/status-tone";
import { Tooltip } from "../ui/Tooltip";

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

function Commits({ commits, note, version }: { commits: AppCommit[]; note?: string; version?: string }) {
  if (commits.length === 0 && version) {
    return (
      <Tooltip content={note ?? "The image doesn't say which commit it was built from."} delay={150}>
        <span className="font-mono text-theme-text-secondary">{version}</span>
      </Tooltip>
    );
  }
  if (commits.length === 0) {
    return <span className="text-theme-text-tertiary">{note ?? "commit not known"}</span>;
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

function CompareLink({ url, children }: { url: string; children: ReactNode }) {
  return (
    <a href={url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-0.5 text-accent-text hover:underline">
      {children}
      <ExternalLink aria-hidden className="h-3 w-3" />
    </a>
  );
}

function verdictText(cmp: AppCodeEnvComparison | undefined, base: AppCodeEnv, relative: boolean): ReactNode {
  if (!cmp) return null;
  const against = relative ? "" : ` ${base.env}`;
  if (cmp.verdict === "same") return relative ? "same code" : `same as${against}`;
  if (cmp.verdict === "differs") {
    const label = relative ? "differs" : `differs from${against}`;
    return cmp.compareUrl ? (
      <CompareLink url={cmp.compareUrl}>{label} · compare</CompareLink>
    ) : (
      <span className="text-theme-text-primary">{label}</span>
    );
  }
  const sides = [base, cmp.env];
  if (sides.some((e) => e.status === "loading")) return "reading…";
  if (sides.some((e) => e.status === "unreadable" || e.commits.length === 0)) return null;
  return "can't compare";
}

/** An environment's current issues as the page knows them. `incomplete` names
 *  why the count may be low (limited visibility, a capped result, a stale
 *  refresh); an error replaces the count. */
export type AppEnvIssues =
  | { count: number; critical: number; incomplete?: string }
  | { error: string };

function IssuesCell({ issues, onOpen }: { issues: AppEnvIssues | null; onOpen?: () => void }) {
  if (issues == null) return <span className="text-theme-text-tertiary">…</span>;
  if ("error" in issues) {
    return (
      <Tooltip content={issues.error} delay={150}>
        <span className="text-theme-text-tertiary">Couldn&apos;t load</span>
      </Tooltip>
    );
  }
  const { count, critical, incomplete } = issues;
  const body =
    count === 0 ? (
      <span className="text-theme-text-tertiary">{incomplete ? "None visible" : "No issues"}</span>
    ) : (
      <button type="button" onClick={onOpen} className={`${CHIP} ${critical > 0 ? CHIP_TONE.rose : CHIP_TONE.amber} cursor-pointer`}>
        {critical > 0 ? `${critical} critical` : `${count} warning${count === 1 ? "" : "s"}`}
        {critical > 0 && count > critical ? ` · ${count - critical} warning${count - critical === 1 ? "" : "s"}` : ""}
        {incomplete ? "+" : ""}
      </button>
    );
  return incomplete ? <Tooltip content={incomplete} delay={150}>{body}</Tooltip> : body;
}

function EnvRow({
  env,
  base,
  relative,
  comparison,
  multiWorkload,
  onSwitch,
  issues,
}: {
  env: AppCodeEnv;
  base: AppCodeEnv;
  /** Compared with the environment the page shows (vs. a baseline on an all-environments page). */
  relative: boolean;
  comparison?: AppCodeEnvComparison;
  multiWorkload: boolean;
  onSwitch?: (appKey: string) => void;
  issues?: AppEnvIssues | null;
}) {
  const isBase = env.appKey === base.appKey;
  const by = deployedBy(env);
  const health = env.health ? healthOf(env.health) : undefined;
  const state = [health ? HEALTH_META[health].label : null, env.desired ? `${env.ready ?? 0}/${env.desired} ready` : null]
    .filter(Boolean)
    .join(" · ");
  const name = (
    <>
      {health && <StatusDot tone={mapHealthToTone(health)} />}
      <span className="font-medium text-theme-text-primary">{env.env}</span>
    </>
  );
  return (
    <tr className="border-t border-theme-border align-baseline">
      <td className="py-2.5 pr-4">
        <span className="flex items-center gap-1.5 whitespace-nowrap">
          {onSwitch && !(relative && isBase) ? (
            <button type="button" onClick={() => onSwitch(env.appKey)} className="inline-flex items-center gap-1.5 hover:underline">
              {name}
            </button>
          ) : (
            name
          )}
          {relative && isBase && <span className={`${CHIP} ${CHIP_TONE.muted}`}>viewing</span>}
        </span>
      </td>
      <td className="py-2.5 pr-4 text-xs">
        {env.status === "unreadable" ? (
          <span className="text-theme-text-tertiary">
            {env.denied ? "You can't read this environment's Pods" : "Couldn't read right now"}
          </span>
        ) : env.status === "loading" ? (
          <span className="text-theme-text-tertiary">Reading…</span>
        ) : multiWorkload && env.workloads.length > 0 ? (
          <span className="text-theme-text-secondary">
            {env.workloads.length} workloads{env.commits.length > 0 ? ` · ${envCommitLabel(env)}` : ""}
          </span>
        ) : (
          <Commits commits={env.commits} note={env.codeNote} version={env.version} />
        )}
        {env.rolloutNote && (
          <span className="mt-1 block">
            <span className={`${CHIP} ${CHIP_TONE.amber}`}>{env.rolloutNote}</span>
          </span>
        )}
      </td>
      <td className="whitespace-nowrap py-2.5 pr-4 text-xs text-theme-text-secondary">{state}</td>
      <td className="py-2.5 pr-4 text-xs text-theme-text-secondary">{by ?? <span className="text-theme-text-tertiary">{env.deliveryNote ?? "—"}</span>}</td>
      {issues !== undefined && (
        <td className="whitespace-nowrap py-2.5 pr-4 text-xs">
          <IssuesCell issues={issues} onOpen={onSwitch ? () => onSwitch(env.appKey) : undefined} />
        </td>
      )}
      <td className="whitespace-nowrap py-2.5 text-right text-xs text-theme-text-tertiary">
        {isBase ? (relative ? null : <span>baseline</span>) : verdictText(comparison, base, relative)}
      </td>
    </tr>
  );
}

function WorkloadGrid({ envs, base, comparisons }: { envs: AppCodeEnv[]; base: AppCodeEnv; comparisons: AppCodeEnvComparison[] }) {
  const rowKey = (w: AppCodeWorkload) => `${w.workload.namespace}/${w.workload.group ?? ""}/${w.workload.kind}/${w.workload.name}`;
  const rows = useMemo(() => {
    const out = new Map<string, AppCodeWorkload>();
    for (const w of base.workloads) out.set(rowKey(w), w);
    for (const c of comparisons) for (const w of c.workloads) if (!w.viewed && w.other && !out.has(rowKey(w.other))) out.set(rowKey(w.other), w.other);
    return [...out.entries()];
  }, [base, comparisons]);
  const pairFor = (cmp: AppCodeEnvComparison | undefined, key: string) =>
    cmp?.workloads.find((x) => (x.viewed ? rowKey(x.viewed) === key : !!x.other && rowKey(x.other) === key));
  const cell = (env: AppCodeEnv, key: string): ReactNode => {
    const cmp = comparisons.find((c) => c.env.appKey === env.appKey);
    const w = env.appKey === base.appKey ? base.workloads.find((x) => rowKey(x) === key) : pairFor(cmp, key)?.other;
    if (!w || w.status === "unreadable") return <span className="text-theme-text-tertiary">—</span>;
    if (w.status === "loading") return <span className="text-theme-text-tertiary">Reading…</span>;
    return <Commits commits={w.containers.flatMap((c) => c.commits)} />;
  };
  const verdictFor = (key: string): ReactNode => {
    const vs = comparisons.map((c) => pairFor(c, key));
    if (vs.some((v) => v?.verdict === "differs")) {
      const url = vs.find((v) => v?.verdict === "differs" && v.compareUrl)?.compareUrl;
      return url ? <CompareLink url={url}>differs · compare</CompareLink> : "differs";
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

function summaryLine(base: AppCodeEnv, comparisons: AppCodeEnvComparison[], relative: boolean): ReactNode {
  const same = comparisons.filter((c) => c.verdict === "same").map((c) => c.env.env);
  const differing = comparisons.filter((c) => c.verdict === "differs");
  if (differing.length === 0) return comparisons.length > 0 && same.length === comparisons.length ? "Same code in every environment" : null;
  if (relative) {
    return `${differing.map((c) => c.env.env).join(", ")} ${differing.length === 1 ? "runs" : "run"} different code from ${base.env}`;
  }
  const matching = [base.env, ...same];
  const link = differing.length === 1 ? differing[0].compareUrl : undefined;
  return (
    <>
      {matching.length > 1 ? `${matching.join(" and ")} match; ` : ""}
      {differing.map((c) => c.env.env).join(", ")} {differing.length === 1 ? "differs" : "differ"} from {base.env}
      {link && (
        <>
          {" · "}
          <CompareLink url={link}>compare</CompareLink>
        </>
      )}
    </>
  );
}

/** What runs in each environment of the application, its state, and whether
 *  its code matches. With `viewedKey` (a page showing one environment), rows
 *  compare with that environment; without it (the all-environments page), with
 *  a baseline: prod when its code is known, else the first environment known. */
export function AppEnvironmentsPanel({
  envs,
  viewedKey,
  envTokens,
  onSwitch,
  issues,
}: {
  envs: AppCodeEnv[];
  viewedKey?: string;
  envTokens: ReadonlySet<string>;
  onSwitch?: (appKey: string) => void;
  /** Current issues per environment (by appKey); null while loading. Adds an Issues column. */
  issues?: Map<string, AppEnvIssues | null>;
}) {
  const relative = viewedKey !== undefined;
  const base = relative ? envs.find((e) => e.appKey === viewedKey) : baselineEnv(envs, envRank);
  const comparisons = useMemo(
    () => (base ? compareEnvironments(envs, base.appKey, envTokens) : []),
    [envs, base, envTokens],
  );
  if (!base || envs.length < 2) return null;
  const multiWorkload = envs.some((e) => e.workloads.length > 1);
  const repos = new Set(envs.flatMap((e) => e.commits.map(commitRepoLabel)).filter(Boolean));
  const summary = summaryLine(base, comparisons, relative);
  const th = "pb-1.5 pr-4 text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary";
  return (
    <section aria-label="Environments" className="rounded-lg border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
      <div className="mb-2 flex flex-wrap items-baseline gap-x-2">
        <h2 className="text-sm font-semibold text-theme-text-primary">Environments</h2>
        {repos.size === 1 && <span className="text-xs text-theme-text-tertiary">{[...repos][0]}</span>}
        {summary && <span className="ml-auto text-xs text-theme-text-secondary">{summary}</span>}
      </div>
      <div className="overflow-x-auto">
        <table className="w-full text-left text-sm">
          <thead>
            <tr>
              <th className={th}>Environment</th>
              <th className={th}>Running code</th>
              <th className={th}>Health</th>
              <th className={th}>Delivery</th>
              {issues && <th className={th}>Issues</th>}
              <th className={`${th} pr-0 text-right`}>{relative ? "" : "Compared"}</th>
            </tr>
          </thead>
          <tbody>
            {envs.map((env) => (
              <EnvRow
                key={env.appKey}
                env={env}
                base={base}
                relative={relative}
                comparison={comparisons.find((c) => c.env.appKey === env.appKey)}
                multiWorkload={multiWorkload}
                onSwitch={onSwitch}
                issues={issues ? (issues.get(env.appKey) ?? null) : undefined}
              />
            ))}
          </tbody>
        </table>
      </div>
      {multiWorkload && <WorkloadGrid envs={envs} base={base} comparisons={comparisons} />}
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
