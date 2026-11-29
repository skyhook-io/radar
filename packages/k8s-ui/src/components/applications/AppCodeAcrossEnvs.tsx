import { useMemo, useRef, useState, type ReactNode } from "react";
import { clsx } from "clsx";
import { ChevronDown, ExternalLink } from "lucide-react";
import { useAnimatedUnmount } from "../../hooks/useAnimatedUnmount";
import { useDismissablePopover } from "../../hooks/useDismissablePopover";
import { useKeepInViewport } from "../../hooks/useKeepInViewport";
import {
  TRANSITION_MENU,
  overlayExitMs,
  overlayTransitionStyle,
} from "../../utils/animation";
import {
  codeChipLabel,
  commitRepoLabel,
  compareEnvironments,
  type AppCodeEnv,
  type AppCodeEnvComparison,
  type AppCodeVerdict,
  type AppCodeWorkload,
  type AppCommit,
} from "../../utils/app-code";
import { CHIP, CHIP_TONE } from "../../utils/applications";
import { formatRelativeAgeTime } from "../../utils/format";
import {
  buildCommitBrowseUrl,
  shortCommitSha,
} from "../../utils/git-provider-urls";
import { shortRevisionForCommit } from "../gitops/git-source-links";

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

const VERDICT_TEXT: Record<AppCodeVerdict, string> = {
  same: "same",
  differs: "differs",
  unknown: "",
};

function unknownReason(cmp: AppCodeEnvComparison, viewed: AppCodeEnv): string {
  const sides = [viewed, cmp.env];
  if (sides.some((e) => e.status === "loading")) return "reading…";
  if (sides.some((e) => e.status === "unreadable")) return sides.some((e) => e.denied) ? "can't read" : "couldn't read";
  if (sides.some((e) => e.commits.length === 0)) return "commit not known";
  return "can't compare";
}

function EnvRow({
  env,
  viewed,
  comparison,
  multiWorkload,
  onSwitch,
}: {
  env: AppCodeEnv;
  viewed: AppCodeEnv;
  comparison?: AppCodeEnvComparison;
  multiWorkload: boolean;
  onSwitch?: (appKey: string) => void;
}) {
  const isViewed = env.appKey === viewed.appKey;
  const by = deployedBy(env);
  const verdict = comparison?.verdict;
  return (
    <div className="border-b border-theme-border px-3 py-2 last:border-0">
      <div className="grid grid-cols-[minmax(0,8rem)_minmax(0,auto)_minmax(0,1fr)_auto] items-baseline gap-x-3">
        <span className="truncate font-medium text-theme-text-primary" title={env.env}>
          {env.env}
        </span>
        <span className="min-w-0">
          {env.status === "unreadable" ? (
            <span className="text-theme-text-tertiary">—</span>
          ) : env.status === "loading" ? (
            <span className="text-theme-text-tertiary">Reading…</span>
          ) : multiWorkload ? (
            <span className="text-theme-text-tertiary">{env.workloads.length} workloads</span>
          ) : (
            <Commits commits={env.commits} />
          )}
        </span>
        <span className="min-w-0 truncate text-theme-text-secondary" title={by ?? undefined}>{by}</span>
        <span className="flex shrink-0 items-baseline justify-end gap-2 text-theme-text-tertiary">
          {isViewed ? (
            "viewing"
          ) : verdict && verdict !== "unknown" ? (
            <span className={verdict === "differs" ? "text-theme-text-primary" : undefined}>{VERDICT_TEXT[verdict]}</span>
          ) : comparison ? (
            unknownReason(comparison, viewed)
          ) : null}
          {!isViewed && onSwitch && (
            <button
              type="button"
              onClick={() => onSwitch(env.appKey)}
              className="text-accent-text hover:underline"
            >
              Switch
            </button>
          )}
        </span>
      </div>
      {env.status === "unreadable" && (
        <p className="mt-1 text-theme-text-tertiary">
          {env.denied ? "You can't read this environment's workloads or Pods." : "Radar couldn't read this environment's workloads right now."}
        </p>
      )}
      {env.rolloutNote && (
        <p className="mt-1">
          <span className={`${CHIP} ${CHIP_TONE.amber}`}>{env.rolloutNote}</span>
        </p>
      )}
    </div>
  );
}

function WorkloadGrid({ envs, viewed, comparisons }: { envs: AppCodeEnv[]; viewed: AppCodeEnv; comparisons: AppCodeEnvComparison[] }) {
  // Rows: the viewed environment's workloads, then workloads only other
  // environments have. Cells: each environment's commits for the paired workload.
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
    const w = env.appKey === viewed.appKey
      ? viewed.workloads.find((x) => rowKey(x) === key)
      : pairFor(cmp, key)?.other;
    if (!w) return <span className="text-theme-text-tertiary">—</span>;
    if (w.status === "loading") return <span className="text-theme-text-tertiary">Reading…</span>;
    if (w.status === "unreadable") return <span className="text-theme-text-tertiary">—</span>;
    const commits: AppCommit[] = w.containers.flatMap((c) => c.commits);
    return <Commits commits={commits} />;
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
    <div className="overflow-x-auto border-b border-theme-border">
      <table className="w-full text-left">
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

function summaryLine(viewed: AppCodeEnv, comparisons: AppCodeEnvComparison[]): ReactNode {
  const differing = comparisons.filter((c) => c.verdict === "differs");
  if (differing.length > 0) {
    return (
      <>
        {differing.map((c) => (
          <span key={c.env.appKey} className="block">
            {viewed.env} and {c.env.env} run different commits
            {c.compareUrl && (
              <>
                {" · "}
                <a href={c.compareUrl} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-0.5 text-accent-text hover:underline">
                  Compare {c.env.env}…{viewed.env}
                  <ExternalLink aria-hidden className="h-3 w-3" />
                </a>
              </>
            )}
          </span>
        ))}
      </>
    );
  }
  if (comparisons.every((c) => c.verdict === "same")) {
    return comparisons.length === 1
      ? `${viewed.env} and ${comparisons[0].env.env} run the same commits.`
      : `All ${comparisons.length + 1} environments run the same commits.`;
  }
  return null;
}

/** The chip beside the environment pills and its comparison popover. Renders
 *  nothing until some environment's code is known. */
export function AppCodeAcrossEnvs({
  envs,
  viewedKey,
  envTokens,
  onSwitch,
}: {
  envs: AppCodeEnv[];
  viewedKey: string;
  envTokens: ReadonlySet<string>;
  onSwitch?: (appKey: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const { shouldRender, isOpen } = useAnimatedUnmount(open, overlayExitMs("menu"));
  const rootRef = useDismissablePopover<HTMLDivElement>(open, setOpen);
  const panelRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  useKeepInViewport(panelRef, shouldRender);
  const viewed = envs.find((e) => e.appKey === viewedKey);
  const comparisons = useMemo(() => compareEnvironments(envs, viewedKey, envTokens), [envs, viewedKey, envTokens]);
  const multiWorkload = envs.some((e) => e.workloads.length > 1);
  const chip = codeChipLabel(comparisons, multiWorkload, viewed);
  if (!viewed || !chip) return null;
  const repos = new Set(envs.flatMap((e) => e.commits.map(commitRepoLabel)).filter(Boolean));
  const ordered = [viewed, ...envs.filter((e) => e.appKey !== viewedKey)];
  const summary = summaryLine(viewed, comparisons);
  return (
    <div
      ref={rootRef}
      className="relative"
      onKeyDown={(e) => {
        // The panel turns inert as it closes; keep focus on the chip.
        if (e.key === "Escape" && open) triggerRef.current?.focus();
      }}
    >
      <button
        ref={triggerRef}
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        aria-haspopup="dialog"
        className={clsx(
          CHIP,
          CHIP_TONE.neutral,
          "cursor-pointer gap-1 hover:bg-theme-elevated",
          chip.verdict === "same" && "text-theme-text-tertiary",
        )}
      >
        {chip.label}
        <ChevronDown aria-hidden className={clsx("h-3 w-3 transition-transform", open && "rotate-180")} />
      </button>
      {shouldRender && (
        <div ref={panelRef} className="absolute left-0 top-full z-50 mt-1 w-[min(36rem,calc(100vw-2rem))]">
        <div
          role="dialog"
          aria-label="Code across environments"
          inert={!open}
          className={clsx(
            "max-h-[min(32rem,70vh)] origin-top-left overflow-y-auto rounded-md border border-theme-border bg-theme-surface text-xs shadow-theme-md",
            TRANSITION_MENU,
            isOpen ? "opacity-100 translate-y-0 scale-100" : "opacity-0 -translate-y-1 scale-[0.97]",
            !open && "pointer-events-none",
          )}
          style={overlayTransitionStyle(isOpen, "menu")}
        >
          <div className="border-b border-theme-border px-3 py-2 font-semibold text-theme-text-primary">
            Code across environments
            {repos.size === 1 && <span className="font-normal text-theme-text-tertiary"> · {[...repos][0]}</span>}
          </div>
          {ordered.map((env) => (
            <EnvRow
              key={env.appKey}
              env={env}
              viewed={viewed}
              comparison={comparisons.find((c) => c.env.appKey === env.appKey)}
              multiWorkload={multiWorkload}
              onSwitch={onSwitch ? (key) => { setOpen(false); onSwitch(key); } : undefined}
            />
          ))}
          {multiWorkload && <WorkloadGrid envs={ordered} viewed={viewed} comparisons={comparisons} />}
          {summary && <div className="bg-theme-elevated px-3 py-2 text-theme-text-secondary">{summary}</div>}
          <div className="px-3 py-2 text-[11px] text-theme-text-tertiary">
            From the commits images record about themselves. "Same" needs a verified commit for every workload listed here, in both environments.
          </div>
        </div>
        </div>
      )}
    </div>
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
