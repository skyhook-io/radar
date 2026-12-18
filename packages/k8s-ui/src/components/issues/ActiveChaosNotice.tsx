import { Zap } from 'lucide-react';
import { Badge, ResourceLink } from '../ui';
import { formatCompactAge } from '../../utils/format';
import type {
  ChaosExperimentState,
  ChaosExperimentSummary,
  ClusterChaosContext,
  IssueResourceRef,
} from './types';

export function chaosStateLabel(state: ChaosExperimentState): string {
  switch (state) {
    case 'injecting':
      return 'injecting';
    case 'recovering':
      return 'recovering';
    case 'recently_injected':
      return 'recently injected';
    case 'selected':
      return 'selected';
    case 'scheduled':
      return 'scheduled';
  }
}

export function formatChaosTarget(exp: Pick<ChaosExperimentSummary, 'namespaces' | 'selector'>): string {
  const parts: string[] = [];
  if (exp.namespaces?.length) {
    parts.push(`namespaces=${exp.namespaces.join(',')}`);
  }
  if (exp.selector) {
    parts.push(exp.selector);
  }
  return parts.join(' · ');
}

export function formatChaosDetails(
  exp: Pick<ChaosExperimentSummary, 'action' | 'mode' | 'injected_pods' | 'schedule' | 'last_run' | 'duration'>,
): string {
  const parts: string[] = [];
  if (exp.action) parts.push(exp.action);
  if (exp.mode) parts.push(`mode ${exp.mode}`);
  if (exp.injected_pods && exp.injected_pods > 0) {
    parts.push(`${exp.injected_pods} ${exp.injected_pods === 1 ? 'pod' : 'pods'} injected`);
  }
  if (exp.schedule) parts.push(`cron ${exp.schedule}`);
  if (exp.last_run) {
    const age = formatCompactAge(exp.last_run);
    if (age) parts.push(`last run ${age} ago`);
  }
  if (exp.duration) parts.push(`duration ${exp.duration}`);
  return parts.join(' · ');
}

/**
 * Compact contextual strip showing active or recent Chaos Mesh experiments
 * targeting the current Issues queue scope or a single resource drawer.
 * Renders nothing when no experiments are present.
 */
export function ActiveChaosNotice({
  chaos,
  onResourceClick,
  variant = 'strip',
}: {
  chaos: ClusterChaosContext | undefined;
  onResourceClick?: (ref: IssueResourceRef) => void;
  variant?: 'strip' | 'drawer';
}) {
  const experiments = chaos?.experiments ?? [];
  if (experiments.length === 0) return null;

  const hasInjecting = experiments.some((exp) => exp.state === 'injecting');
  const total = experiments.length + (chaos?.omitted ?? 0);
  const visible = variant === 'strip' ? experiments.slice(0, 3) : experiments;
  const remaining = total - visible.length;

  const openRef = (ref: IssueResourceRef) =>
    onResourceClick
      ? () =>
          onResourceClick({
            kind: ref.kind,
            group: ref.group ?? 'chaos-mesh.org',
            namespace: ref.namespace,
            name: ref.name,
          })
      : undefined;

  return (
    <div
      data-active-chaos-notice={variant}
      className={
        hasInjecting
          ? 'rounded-lg border border-amber-500/40 bg-amber-500/5 px-3 py-2 text-xs'
          : 'rounded-lg border border-theme-border bg-theme-elevated px-3 py-2 text-xs'
      }
    >
      <div className="flex items-start gap-2">
        <Zap
          className={`mt-0.5 h-4 w-4 shrink-0 ${hasInjecting ? 'text-amber-500' : 'text-theme-text-tertiary'}`}
          aria-hidden
        />
        <div className="min-w-0 flex-1 space-y-1.5">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="font-medium text-theme-text-primary">
              {hasInjecting ? 'Active Chaos Mesh fault injection' : 'Chaos Mesh experiment in scope'}
            </span>
            <span className="text-theme-text-tertiary">
              ({total} {total === 1 ? 'experiment' : 'experiments'})
            </span>
          </div>
          <ul className="space-y-1">
            {visible.map((exp) => {
              const label = exp.ref.namespace ? `${exp.ref.namespace}/${exp.ref.name}` : exp.ref.name;
              const details = formatChaosDetails(exp);
              return (
                <li
                  key={`${exp.ref.kind}-${exp.ref.namespace ?? ''}-${exp.ref.name}`}
                  className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-theme-text-secondary"
                >
                  <Badge tone="structural" size="sm">{exp.ref.kind}</Badge>
                  <span className="font-mono">
                    <ResourceLink
                      name={exp.ref.name}
                      kind={exp.ref.kind}
                      namespace={exp.ref.namespace}
                      group={exp.ref.group ?? 'chaos-mesh.org'}
                      label={label}
                      onNavigate={openRef(exp.ref)}
                    />
                  </span>
                  {exp.ref.kind === 'Schedule' && exp.chaos_kind ? (
                    <Badge tone="structural" size="sm">{exp.chaos_kind}</Badge>
                  ) : null}
                  {exp.state === 'injecting' ? (
                    <Badge severity="warning" size="sm">{chaosStateLabel(exp.state)}</Badge>
                  ) : (
                    <Badge tone="structural" size="sm">{chaosStateLabel(exp.state)}</Badge>
                  )}
                  {details ? <span className="text-theme-text-tertiary">· {details}</span> : null}
                  {exp.scheduled_by ? (
                    <span className="text-theme-text-tertiary">
                      · scheduled by{' '}
                      <span className="font-mono">
                        <ResourceLink
                          name={exp.scheduled_by.name}
                          kind={exp.scheduled_by.kind}
                          namespace={exp.scheduled_by.namespace}
                          group={exp.scheduled_by.group ?? 'chaos-mesh.org'}
                          label={
                            exp.scheduled_by.namespace
                              ? `${exp.scheduled_by.namespace}/${exp.scheduled_by.name}`
                              : exp.scheduled_by.name
                          }
                          onNavigate={openRef(exp.scheduled_by)}
                        />
                      </span>
                    </span>
                  ) : null}
                </li>
              );
            })}
          </ul>
          {remaining > 0 ? (
            <p className="text-theme-text-tertiary">
              +{remaining} more {remaining === 1 ? 'experiment' : 'experiments'} in scope.
            </p>
          ) : null}
        </div>
      </div>
    </div>
  );
}
