import type { ReactNode } from "react";
import { ArrowLeft, Boxes } from "lucide-react";
import { AppEnvironmentsPanel, type AppEnvIssues } from "./AppCodeAcrossEnvs";
import { CodeChangeRow } from "./ApplicationDeploys";
import { EnvSwitcher, type AppIdentityInstance } from "./ApplicationDetail";
import type { AppCodeChange, AppCodeEnv } from "../../utils/app-code";
import { HEALTH_META, healthOf, worstHealth, type AppHealth } from "../../utils/applications";
import { StatusDot, mapHealthToTone } from "../ui/status-tone";

export interface ApplicationEnvironmentsViewProps {
  /** The application's name across environments (its identity key). */
  name: string;
  /** Switcher entries: the aggregate entry first, then each environment. */
  instances: AppIdentityInstance[];
  /** The aggregate entry's key, which this view shows. */
  aggregateKey: string;
  identityKey?: string;
  envs: AppCodeEnv[] | null;
  /** Current issues per environment, by appKey; null while unknown. */
  issues?: Map<string, AppEnvIssues | null>;
  /** Recent running-code changes, each with its environment's name. */
  changes?: Array<{ env: string; change: AppCodeChange }>;
  changesNote?: ReactNode;
  multiWorkload?: boolean;
  onSwitch: (appKey: string) => void;
  onBack: () => void;
}

/** An application seen across all its environments: what runs where, each
 *  environment's state and problems, and recent code changes in any of them.
 *  Every other view of the app shows one environment. */
export function ApplicationEnvironmentsView({
  name,
  instances,
  aggregateKey,
  identityKey,
  envs,
  issues,
  changes,
  changesNote,
  multiWorkload,
  onSwitch,
  onBack,
}: ApplicationEnvironmentsViewProps) {
  const actual = instances.filter((i) => !i.aggregate);
  const healths = actual.map((i) => i.health);
  const worst: AppHealth = healthOf(worstHealth(healths));
  const unhealthy = actual.filter((i) => i.health !== "healthy" && i.health !== "neutral").length;
  const verdict = unhealthy === 0 ? HEALTH_META[worst].label : `${unhealthy} of ${actual.length} ${HEALTH_META[worst].label.toLowerCase()}`;
  const envTokens = new Set(actual.map((i) => i.env));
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
        <span className={`flex h-8 w-8 shrink-0 items-center justify-center rounded-md ring-1 ring-inset ${HEALTH_META[worst].pill}`}>
          <Boxes className="h-4 w-4" aria-hidden />
        </span>
        <h1 className="min-w-0 flex-1 truncate text-xl font-semibold text-theme-text-primary lg:text-2xl">{name}</h1>
        <span className={`ml-auto inline-flex items-center gap-2 rounded-md px-2.5 py-1 ring-1 ring-inset ${HEALTH_META[worst].pill}`}>
          <StatusDot tone={mapHealthToTone(worst)} />
          <span className="text-sm font-semibold">{verdict}</span>
        </span>
      </div>
      <div className="flex flex-wrap items-center gap-x-5 gap-y-2 border-b border-theme-border px-4 py-2 sm:px-6">
        <div className="flex min-w-0 items-center gap-1.5">
          <span className="text-[10px] uppercase tracking-wide text-theme-text-tertiary">Environment</span>
          <EnvSwitcher instances={instances} identityKey={identityKey} activeKey={aggregateKey} onSwitch={onSwitch} showVersions={false} code={envs ?? undefined} />
        </div>
      </div>
      <div className="flex border-b border-theme-border px-4 sm:px-6" role="tablist">
        <span role="tab" aria-selected="true" className="border-b-2 border-accent px-1 py-2 text-sm font-medium text-theme-text-primary">
          Overview
        </span>
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        <div className="grid w-full max-w-[2400px] gap-4 p-4 sm:p-6">
          {envs ? (
            <AppEnvironmentsPanel envs={envs} envTokens={envTokens} onSwitch={onSwitch} issues={issues} />
          ) : (
            <p className="text-sm text-theme-text-secondary">This Radar can't read workload source, so it can't show what runs in each environment.</p>
          )}
          <section aria-label="Recent code changes" className="overflow-hidden rounded-lg border border-theme-border bg-theme-surface shadow-theme-sm">
            <h2 className="border-b border-theme-border px-4 py-3 text-sm font-semibold text-theme-text-primary">Recent code changes across environments</h2>
            {changes && changes.length > 0 ? (
              changes.slice(0, 20).map(({ env, change }) => (
                <CodeChangeRow key={change.id} change={change} label={env} multiWorkload={multiWorkload} />
              ))
            ) : (
              <p className="px-4 py-3 text-sm text-theme-text-secondary">No code changes recorded yet.</p>
            )}
            {changesNote && <div className="border-t border-theme-border px-4 py-2 text-xs text-theme-text-tertiary">{changesNote}</div>}
          </section>
        </div>
      </div>
    </div>
  );
}
