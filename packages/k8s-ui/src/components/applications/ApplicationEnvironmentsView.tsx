import { useMemo, type ReactNode } from "react";
import { Activity, ArrowLeft, BarChart3, Boxes, Coins, ExternalLink, FileText, History, Layers, Network, Terminal } from "lucide-react";
import { AppEnvironmentsPanel, type AppEnvIssues } from "./AppCodeAcrossEnvs";
import { historyStatusTone, sourceObjectLabel } from "./ApplicationDeploys";
import { AppGroupContextStrip, EnvSwitcher, type AppIdentityInstance } from "./ApplicationDetail";
import { DetailShell, type DetailShellTab } from "../shared/DetailShell";
import { commitRepoLabel, repoIdentity, type AppCodeChange, type AppCodeEnv } from "../../utils/app-code";
import {
  CHIP,
  CHIP_TONE,
  HEALTH_META,
  healthOf,
  stripEnvAffix,
  worstHealth,
  type AppHealth,
  type AppHistoryAnchor,
  type AppRow,
  type AppSourceRef,
} from "../../utils/applications";
import { formatRelativeAgeTime } from "../../utils/format";
import { buildCommitBrowseUrl, shortCommitSha } from "../../utils/git-provider-urls";
import { shortRevisionForCommit } from "../gitops/git-source-links";
import { issueTitle } from "../issues/severity";
import type { Issue } from "../issues/types";
import { StatusDot, mapHealthToTone } from "../ui/status-tone";
import { Tooltip } from "../ui/Tooltip";

/** One change in one environment: a recorded running-code change, or a GitOps
 *  or Helm delivery from the environment's source history. */
export type AppEnvironmentChange =
  | { kind: "code"; env: string; appKey: string; change: AppCodeChange }
  | { kind: "delivery"; env: string; appKey: string; record: AppHistoryAnchor; source: AppSourceRef };

/** A per-environment tab offered on the all-environments page. Choosing one
 *  opens it in one environment, picked by the host. */
export type AppEnvironmentTab = "deploys" | "topology" | "timeline" | "logs" | "metrics" | "cost" | "yaml";

export interface ApplicationEnvironmentsViewProps {
  /** The application's name across environments (its identity key). */
  name: string;
  /** Switcher entries: the aggregate entry first, then each environment. */
  instances: AppIdentityInstance[];
  /** The aggregate entry's key, which this view shows. */
  aggregateKey: string;
  identityKey?: string;
  /** One entry per environment; code may be unknown, health is always there. */
  envs: AppCodeEnv[];
  /** Current issue counts per environment (by appKey); null while loading. */
  issues?: Map<string, AppEnvIssues | null>;
  /** The issues themselves, per environment, for the grouped Issues section. */
  issueLists?: Map<string, Issue[]>;
  /** Changes in every environment, newest first. */
  changes?: AppEnvironmentChange[];
  changesLoading?: boolean;
  /** What the changes cover (recording window, failed reads). */
  changesNotes?: string[];
  multiWorkload?: boolean;
  /** The app's instances, one per environment, for the facts shared across them. */
  apps?: AppRow[];
  /** The environments' pages offer a Cost tab. */
  costAvailable?: boolean;
  /** Open one environment, optionally on a tab. */
  onSwitch: (appKey: string, tab?: "deploys") => void;
  /** Open a per-environment tab; the host picks which environment. Omit to show
   *  no tab bar. */
  onOpenTab?: (tab: AppEnvironmentTab) => void;
  onBack: () => void;
}

function Section({ title, aside, children }: { title: string; aside?: ReactNode; children: ReactNode }) {
  return (
    <section aria-label={title} className="overflow-hidden rounded-lg border border-theme-border bg-theme-surface shadow-theme-sm">
      <div className="flex flex-wrap items-baseline gap-x-2 border-b border-theme-border px-4 py-3">
        <h2 className="text-sm font-semibold text-theme-text-primary">{title}</h2>
        {aside && <span className="ml-auto text-xs text-theme-text-tertiary">{aside}</span>}
      </div>
      {children}
    </section>
  );
}

function When({ at }: { at: string }) {
  const exact = new Date(at).toLocaleString();
  return (
    <time dateTime={at} title={exact}>
      {formatRelativeAgeTime(at, exact)}
    </time>
  );
}

function EnvChip({ env, onClick, children }: { env: string; onClick?: () => void; children?: ReactNode }) {
  const body = (
    <>
      <span className="font-medium">{env}</span>
      {children}
    </>
  );
  return onClick ? (
    <button type="button" onClick={onClick} className={`${CHIP} ${CHIP_TONE.neutral} cursor-pointer gap-1 hover:bg-theme-elevated`}>
      {body}
    </button>
  ) : (
    <span className={`${CHIP} ${CHIP_TONE.neutral} gap-1`}>{body}</span>
  );
}

// ---------------------------------------------------------------------------
// Issues: the same problem in several environments reads as one row.

interface IssueGroup {
  key: string;
  title: string;
  workload: string;
  critical: boolean;
  /** Per environment: how many issues of this kind, and an example. */
  envs: Array<{ appKey: string; env: string; count: number; example: Issue }>;
}

function groupIssues(
  issueLists: Map<string, Issue[]>,
  envs: AppCodeEnv[],
  envTokens: ReadonlySet<string>,
): IssueGroup[] {
  const groups = new Map<string, IssueGroup>();
  for (const env of envs) {
    for (const issue of issueLists.get(env.appKey) ?? []) {
      const subject = issue.owner?.name ?? issue.name;
      const workload = stripEnvAffix(subject, envTokens);
      const key = `${issue.category}|${issue.reason}|${workload}`;
      const group = groups.get(key) ?? { key, title: issueTitle(issue), workload, critical: false, envs: [] };
      group.critical ||= issue.severity === "critical";
      const entry = group.envs.find((e) => e.appKey === env.appKey);
      if (entry) entry.count += 1;
      else group.envs.push({ appKey: env.appKey, env: env.env, count: 1, example: issue });
      groups.set(key, group);
    }
  }
  return [...groups.values()].sort(
    (a, b) => Number(b.critical) - Number(a.critical) || b.envs.length - a.envs.length || a.title.localeCompare(b.title),
  );
}

const ISSUE_GROUPS_SHOWN = 8;

function IssuesSection({
  envs,
  issues,
  issueLists,
  envTokens,
  onSwitch,
}: {
  envs: AppCodeEnv[];
  issues?: Map<string, AppEnvIssues | null>;
  issueLists?: Map<string, Issue[]>;
  envTokens: ReadonlySet<string>;
  onSwitch: (appKey: string) => void;
}) {
  const groups = useMemo(() => (issueLists ? groupIssues(issueLists, envs, envTokens) : []), [envTokens, envs, issueLists]);
  const states = envs.map((e) => issues?.get(e.appKey));
  const loading = states.some((s) => s === null || s === undefined);
  const failed = envs.filter((_, i) => { const s = states[i]; return !!s && "error" in s; });
  const incomplete = states.find((s): s is { count: number; critical: number; incomplete: string } => !!s && "incomplete" in s && !!s.incomplete)?.incomplete;
  const checked = envs.length - failed.length;
  let aside: ReactNode = null;
  if (groups.length > 0) aside = `${groups.length} problem${groups.length === 1 ? "" : "s"} across ${new Set(groups.flatMap((g) => g.envs.map((e) => e.appKey))).size} of ${envs.length} environments`;
  return (
    <Section title="Current issues" aside={aside}>
      {loading && groups.length === 0 ? (
        <p className="px-4 py-3 text-sm text-theme-text-secondary">Checking each environment…</p>
      ) : groups.length === 0 ? (
        <p className="px-4 py-3 text-sm text-theme-text-secondary">
          {failed.length === envs.length
            ? "Couldn't load issues."
            : `No current issues in ${checked === envs.length ? `all ${envs.length} environments` : `${checked} of ${envs.length} environments`}${incomplete ? " that Radar can see" : ""}.`}
        </p>
      ) : (
        <ul>
          {groups.slice(0, ISSUE_GROUPS_SHOWN).map((g) => (
            <li key={g.key} className="flex flex-wrap items-center gap-x-3 gap-y-1 border-t border-theme-border px-4 py-2.5 text-sm first:border-t-0">
              <span className={`${CHIP} ${g.critical ? CHIP_TONE.rose : CHIP_TONE.amber}`}>{g.critical ? "Critical" : "Warning"}</span>
              <span className="font-medium text-theme-text-primary">{g.title}</span>
              <span className="text-xs text-theme-text-secondary">{g.workload}</span>
              <span className="min-w-0 flex-1 truncate text-xs text-theme-text-tertiary" title={g.envs[0].example.cause ?? g.envs[0].example.message}>
                {g.envs[0].example.cause ?? g.envs[0].example.message}
              </span>
              <span className="flex flex-wrap gap-1">
                {g.envs.map((e) => (
                  <EnvChip key={e.appKey} env={e.env} onClick={() => onSwitch(e.appKey)}>
                    {e.count > 1 ? <span className="text-theme-text-tertiary">×{e.count}</span> : null}
                  </EnvChip>
                ))}
              </span>
            </li>
          ))}
        </ul>
      )}
      {groups.length > ISSUE_GROUPS_SHOWN && (
        <p className="border-t border-theme-border px-4 py-2 text-xs text-theme-text-tertiary">
          {groups.length - ISSUE_GROUPS_SHOWN} more; open an environment to see all of its issues.
        </p>
      )}
      {(incomplete || failed.length > 0) && (
        <p className="border-t border-theme-border px-4 py-2 text-xs text-theme-text-tertiary">
          {[failed.length > 0 ? `Couldn't load issues for ${failed.map((e) => e.env).join(", ")}.` : null, incomplete].filter(Boolean).join(" ")}
        </p>
      )}
    </Section>
  );
}

// ---------------------------------------------------------------------------
// Recent changes: grouped by what changed, showing where it went and when.

interface ChangeGroup {
  key: string;
  latest: string;
  head: ReactNode;
  envs: Array<{ appKey: string; env: string; at: string; note?: string }>;
}

function groupChanges(changes: AppEnvironmentChange[], multiWorkload: boolean): ChangeGroup[] {
  const groups = new Map<string, ChangeGroup>();
  const add = (key: string, head: () => ReactNode, appKey: string, env: string, at: string, note?: string) => {
    const g = groups.get(key) ?? { key, latest: at, head: head(), envs: [] };
    if (Date.parse(at) > Date.parse(g.latest)) g.latest = at;
    const existing = g.envs.find((e) => e.appKey === appKey);
    if (!existing) g.envs.push({ appKey, env, at, note });
    else if (Date.parse(at) > Date.parse(existing.at)) Object.assign(existing, { at, note });
    groups.set(key, g);
  };
  for (const c of changes) {
    if (c.kind === "code") {
      const to = c.change.to;
      const workload = multiWorkload ? c.change.workload.name : "";
      const id = to.revision ? `${repoIdentity(to.repository)}@${to.revision}` : to.digest ?? c.change.id;
      add(
        `code|${workload}|${id}`,
        () => <CodeHead change={c.change} workload={workload} />,
        c.appKey,
        c.env,
        c.change.timestamp,
        c.change.rolledBack ? "rolled back" : undefined,
      );
    } else if (c.record.timestamp) {
      const rev = c.record.revision ?? "";
      add(
        `delivery|${c.source.type}|${c.record.title}|${rev}`,
        () => <DeliveryHead record={c.record} source={c.source} />,
        c.appKey,
        c.env,
        c.record.timestamp,
        c.record.status,
      );
    }
  }
  for (const g of groups.values()) g.envs.sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  return [...groups.values()].sort((a, b) => Date.parse(b.latest) - Date.parse(a.latest));
}

function CodeHead({ change, workload }: { change: AppCodeChange; workload: string }) {
  const to = change.to;
  const href = to.revision ? buildCommitBrowseUrl(to.repository, to.revision) : null;
  const label = to.revision ? shortCommitSha(to.revision) : "image without commit info";
  const repo = to.repository ? commitRepoLabel({ repository: to.repository, revision: to.revision ?? "" }) : "";
  return (
    <>
      <span className={`${CHIP} ${CHIP_TONE.sky}`}>Code</span>
      {workload && <span className="font-medium text-theme-text-primary">{workload}</span>}
      {href ? (
        <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-0.5 font-mono text-accent-text hover:underline">
          {label}
          <ExternalLink aria-hidden className="h-3 w-3" />
        </a>
      ) : (
        <span className="font-mono text-theme-text-secondary">{label}</span>
      )}
      {repo && <span className="text-xs text-theme-text-tertiary">{repo}</span>}
    </>
  );
}

function DeliveryHead({ record, source }: { record: AppHistoryAnchor; source: AppSourceRef }) {
  const rev = record.revision ? shortRevisionForCommit(record.revision) : "";
  return (
    <>
      <span className={`${CHIP} ${CHIP_TONE.violet}`}>Delivery</span>
      <span className="font-medium text-theme-text-primary">{record.title}</span>
      {rev && <span className="font-mono text-xs text-theme-text-secondary">{rev}</span>}
      <span className="text-xs text-theme-text-tertiary">{sourceObjectLabel(source)}</span>
    </>
  );
}

const CHANGE_GROUPS_SHOWN = 10;

function ChangesSection({
  changes,
  loading,
  notes,
  multiWorkload,
  envs,
  onSwitch,
}: {
  changes?: AppEnvironmentChange[];
  loading?: boolean;
  notes?: string[];
  multiWorkload: boolean;
  envs: AppCodeEnv[];
  onSwitch: (appKey: string, tab?: "deploys") => void;
}) {
  const groups = useMemo(() => groupChanges(changes ?? [], multiWorkload), [changes, multiWorkload]);
  return (
    <Section title="Recent changes" aside="Newest first · where each change went, and when">
      {loading && groups.length === 0 ? (
        <p className="px-4 py-3 text-sm text-theme-text-secondary">Loading changes…</p>
      ) : groups.length === 0 ? (
        <p className="px-4 py-3 text-sm text-theme-text-secondary">No deliveries or code changes recorded for these environments.</p>
      ) : (
        <ul>
          {groups.slice(0, CHANGE_GROUPS_SHOWN).map((g) => (
            <li key={g.key} className="flex flex-wrap items-center gap-x-3 gap-y-1.5 border-t border-theme-border px-4 py-2.5 text-sm first:border-t-0">
              <span className="inline-flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">{g.head}</span>
              <span className="ml-auto flex flex-wrap items-center gap-1 text-xs">
                {g.envs.map((e, i) => (
                  <span key={e.appKey} className="inline-flex items-center gap-1">
                    {i > 0 && <span aria-hidden className="text-theme-text-tertiary">→</span>}
                    <EnvChip env={e.env} onClick={() => onSwitch(e.appKey, envs.find((x) => x.appKey === e.appKey)?.deployment ? "deploys" : undefined)}>
                      <span className="text-theme-text-tertiary"><When at={e.at} /></span>
                      {e.note && <span className={`${CHIP} ${historyStatusTone(e.note)} ml-0.5`}>{e.note}</span>}
                    </EnvChip>
                  </span>
                ))}
              </span>
            </li>
          ))}
        </ul>
      )}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-theme-border px-4 py-2 text-xs text-theme-text-tertiary">
        {notes && notes.length > 0 && <span className="min-w-0 flex-1">{notes.join(" ")}</span>}
        <span className="flex flex-wrap gap-x-3">
          {envs.filter((e) => e.deployment).map((e) => (
            <button key={e.appKey} type="button" onClick={() => onSwitch(e.appKey, "deploys")} className="text-accent-text hover:underline">
              {e.env} deploys
            </button>
          ))}
        </span>
      </div>
    </Section>
  );
}

function headerVerdict(instances: AppIdentityInstance[]): { tone: AppHealth; label: string } {
  const healths = instances.map((i) => healthOf(i.health));
  const worst: AppHealth = worstHealth(healths);
  const attention = healths.filter((h) => h !== "healthy" && h !== "neutral").length;
  if (attention === 0) return { tone: worst, label: healths.every((h) => h === "neutral") ? HEALTH_META.neutral.label : "All healthy" };
  return { tone: worst, label: `${attention} of ${healths.length} need attention` };
}

/** An application seen across all its environments: what runs where and how
 *  healthy it is, current issues grouped by problem, and recent changes grouped
 *  by what changed. Every other view of the app shows one environment. */
export function ApplicationEnvironmentsView({
  name,
  instances,
  aggregateKey,
  identityKey,
  envs,
  issues,
  issueLists,
  changes,
  changesLoading,
  changesNotes,
  multiWorkload = false,
  apps,
  costAvailable = false,
  onSwitch,
  onOpenTab,
  onBack,
}: ApplicationEnvironmentsViewProps) {
  // The same tabs, in the same order, as one environment's page shows, so
  // switching between it and this page moves nothing.
  const tabs = useMemo<DetailShellTab<"overview" | AppEnvironmentTab>[]>(() => {
    const deploys = !!apps?.some((a) => a.sourceRef);
    if (multiWorkload) {
      return [
        { id: "overview", label: "Overview" },
        { id: "deploys", label: "Deploys", hidden: !deploys },
        { id: "topology", label: "Topology" },
        { id: "timeline", label: "Timeline" },
        { id: "cost", label: "Cost", icon: <Coins className="h-4 w-4" />, hidden: !costAvailable },
      ];
    }
    return [
      { id: "overview", label: "Overview", icon: <Layers className="h-4 w-4" /> },
      { id: "deploys", label: "Deploys", icon: <History className="h-4 w-4" />, hidden: !deploys },
      { id: "topology", label: "Topology", icon: <Network className="h-4 w-4" /> },
      { id: "timeline", label: "Timeline", icon: <Activity className="h-4 w-4" /> },
      { id: "logs", label: "Logs", icon: <Terminal className="h-4 w-4" /> },
      { id: "metrics", label: "Metrics", icon: <BarChart3 className="h-4 w-4" /> },
      { id: "cost", label: "Cost", icon: <Coins className="h-4 w-4" />, hidden: !costAvailable },
      { id: "yaml", label: "YAML", icon: <FileText className="h-4 w-4" /> },
    ];
  }, [apps, costAvailable, multiWorkload]);
  const actual = instances.filter((i) => !i.aggregate);
  const verdict = headerVerdict(actual);
  const envTokens = useMemo(() => new Set(actual.map((i) => i.env)), [actual]);
  const meta = HEALTH_META[verdict.tone];
  const body = (
      <div className="h-full overflow-auto">
        <div className="grid w-full max-w-[2400px] gap-4 p-4 sm:p-6">
          <AppEnvironmentsPanel envs={envs} envTokens={envTokens} onSwitch={(k) => onSwitch(k)} issues={issues} />
          <IssuesSection envs={envs} issues={issues} issueLists={issueLists} envTokens={envTokens} onSwitch={(k) => onSwitch(k)} />
          <ChangesSection changes={changes} loading={changesLoading} notes={changesNotes} multiWorkload={multiWorkload} envs={envs} onSwitch={onSwitch} />
        </div>
      </div>
  );
  return (
    <div className="flex min-h-0 w-full flex-1 flex-col bg-theme-base">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-theme-border px-4 py-3 sm:px-6">
        <button
          type="button"
          onClick={onBack}
          className="flex shrink-0 items-center gap-1.5 text-xs text-theme-text-tertiary hover:text-theme-text-primary"
        >
          <ArrowLeft className="h-3.5 w-3.5" aria-hidden /> Applications
        </button>
        <span className="hidden h-6 w-px bg-theme-border sm:block" aria-hidden />
        <span className={`flex h-8 w-8 shrink-0 items-center justify-center rounded-md ring-1 ring-inset ${meta.pill}`}>
          <Boxes className="h-4 w-4" aria-hidden />
        </span>
        <div className="flex min-w-0 flex-1 items-center gap-2">
          <h1 className="min-w-0 truncate text-xl font-semibold text-theme-text-primary lg:text-2xl">{name}</h1>
          <EnvSwitcher instances={instances} identityKey={identityKey} activeKey={aggregateKey} onSwitch={(k) => onSwitch(k)} showVersions={false} code={envs} variant="menu" />
        </div>
        <Tooltip content={actual.map((i) => `${i.env}: ${HEALTH_META[healthOf(i.health)].label}`).join(" · ")} delay={150}>
          <span className={`ml-auto inline-flex items-center gap-2 rounded-md px-2.5 py-1 ring-1 ring-inset ${meta.pill}`}>
            <StatusDot tone={mapHealthToTone(verdict.tone)} />
            <span className="text-sm font-semibold">{verdict.label}</span>
          </span>
        </Tooltip>
      </div>
      {apps && apps.length > 0 && <AppGroupContextStrip apps={apps} />}
      <div className="min-h-0 flex-1">
        {onOpenTab && multiWorkload ? (
          // A multi-workload app's own page uses the application view tabs.
          <div className="flex h-full flex-col">
            <div className="flex shrink-0 items-center border-b border-theme-border px-4 sm:px-6" role="tablist" aria-label="Application views">
              <div className="flex min-w-0 gap-1 overflow-x-auto">
                {tabs.filter((t) => !t.hidden).map((t) => {
                  const active = t.id === "overview";
                  return (
                    <button
                      key={t.id}
                      type="button"
                      role="tab"
                      aria-selected={active}
                      onClick={() => t.id !== "overview" && onOpenTab(t.id)}
                      className={`flex items-center gap-1.5 whitespace-nowrap border-b-2 px-3 py-2 text-sm font-medium transition-colors ${
                        active
                          ? "border-skyhook-500 text-theme-text-primary"
                          : "border-transparent text-theme-text-secondary hover:border-theme-border-light hover:text-theme-text-primary"
                      }`}
                    >
                      {t.icon}
                      {t.label}
                    </button>
                  );
                })}
              </div>
            </div>
            <div className="min-h-0 flex-1">{body}</div>
          </div>
        ) : onOpenTab ? (
          <DetailShell
            compactHeader
            identity={null}
            tabs={tabs}
            activeTab="overview"
            onTabChange={(id) => id !== "overview" && onOpenTab(id)}
          >
            {body}
          </DetailShell>
        ) : body}
      </div>
    </div>
  );
}
