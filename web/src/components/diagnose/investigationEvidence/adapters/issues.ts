import { type Issue, type IssueRecentChange } from "@skyhook-io/k8s-ui";
import { type UncheckedSource } from "../../../../api/client";
import {
  type DiagnosisDNSContext,
  activeChaosSummary,
  dnsSignalReportsFailure,
  coreDNSRulesSummary,
} from "../../diagnoseEvidenceTypes";
import {
  ProjectionBuilder,
  addChanges,
  addIssueObservation,
  addNarrowHint,
  addUncheckedIssueLimitations,
  evidenceTierForRelevance,
  invalidPayload,
  scopeFromArgs,
  sourceArgsRelevance,
} from "../observations";
import {
  chaosContext,
  issue,
  nonEmptyString,
  parseJSON,
  recentChange,
  record,
  stringArray,
} from "../parse";
import { type InvestigationEvidenceSource } from "../types";
import { addClusterScopedChanges } from "./changes";

export function adaptIssues(
  builder: ProjectionBuilder,
  source: InvestigationEvidenceSource,
  payload: unknown,
): void {
  const value = record(payload);
  const raw = value?.issues;
  if (
    !value ||
    !Array.isArray(raw) ||
    typeof value.total !== "number" ||
    typeof value.total_matched !== "number"
  ) {
    invalidPayload(builder, source);
    return;
  }
  const issues = raw.map(issue).filter((item): item is Issue => Boolean(item));
  if (issues.length !== raw.length) {
    invalidPayload(builder, source);
    return;
  }
  addNarrowHint(builder, source, value);
  if (Array.isArray(value.unchecked_sources)) {
    addUncheckedIssueLimitations(
      builder,
      source,
      value.unchecked_sources as UncheckedSource[],
    );
  }
  if (
    value.total_matched > issues.length &&
    !nonEmptyString(value.narrowHint)
  ) {
    builder.limit(
      source,
      "Issues",
      `The query returned ${issues.length} of ${value.total_matched} matching issues.`,
      "truncated",
    );
  }
  if (typeof value.filter_errors === "number" && value.filter_errors > 0) {
    builder.limit(
      source,
      "Issues filter",
      nonEmptyString(value.filter_error_sample)
        ? value.filter_error_sample
        : `${value.filter_errors} issue rows could not be evaluated by the filter.`,
      "error",
    );
  }
  const historyIncomplete =
    record(value.recent_changes_history_coverage)?.incomplete === true;
  const visibility = record(value.visibility);
  if (
    visibility &&
    nonEmptyString(visibility.state) &&
    visibility.state !== "ok"
  ) {
    builder.limit(
      source,
      "Issue visibility",
      nonEmptyString(visibility.impact)
        ? visibility.impact
        : `Radar reported ${visibility.state} visibility for this issue query.`,
      "unknown",
    );
  }
  const issueChangesRaw = value.recent_changes;
  if (Array.isArray(issueChangesRaw)) {
    const changes = issueChangesRaw
      .map(recentChange)
      .filter((item): item is IssueRecentChange => Boolean(item));
    if (changes.length === issueChangesRaw.length) {
      addChanges(
        builder,
        source,
        changes,
        `changes:issues:${source.args ?? scopeFromArgs(source)}`,
        undefined,
        value.recent_changes_truncated !== true && !historyIncomplete,
      );
    } else {
      invalidPayload(builder, source, "Issue-related changes");
    }
  } else if (issueChangesRaw !== undefined) {
    invalidPayload(builder, source, "Issue-related changes");
  }
  addClusterScopedChanges(builder, source, value.cluster_scoped_changes);
  // `dns_config` holds `rules`. A response may carry `dns` instead, whose
  // `findings` are verdicts on a CoreDNS ConfigMap.
  const clusterContext = record(value.cluster_context);
  const clusterDNS =
    record(clusterContext?.dns_config) ?? record(clusterContext?.dns);
  if (clusterDNS) {
    const signals = stringArray(clusterDNS.signals) ?? [];
    const rules = Array.isArray(clusterDNS.rules) ? clusterDNS.rules : [];
    const findings = Array.isArray(clusterDNS.findings)
      ? clusterDNS.findings
      : [];
    if (signals.length > 0 || rules.length > 0 || findings.length > 0) {
      builder.observe(`dns:issues:${scopeFromArgs(source)}`, "dns", source, {
        tier: "context",
        relevance: "broader",
        // A CoreDNS rollout or config change with stored rules is context.
        // Only a reported failure is a warning.
        tone: signals.some(dnsSignalReportsFailure) ? "warning" : "info",
        title: "Cluster DNS signals",
        summary:
          signals[0] ||
          coreDNSRulesSummary(rules.length + findings.length),
        data: {
          type: "dns",
          dns: {
            signals,
            coreDNSRules: rules as DiagnosisDNSContext["coreDNSRules"],
            coreDNSFindings: findings as DiagnosisDNSContext["coreDNSFindings"],
            omittedCoreDNSRules:
              typeof clusterDNS.omitted_rules === "number"
                ? clusterDNS.omitted_rules
                : undefined,
          },
        },
      });
    }
  }
  const clusterChaosRaw = clusterContext?.active_chaos;
  if (clusterChaosRaw !== undefined) {
    const chaos = chaosContext(clusterChaosRaw);
    if (!chaos) {
      invalidPayload(builder, source, "Chaos context");
    } else if (chaos.experiments.length > 0) {
      const hasInjecting = chaos.experiments.some(
        (exp) => exp.state === "injecting",
      );
      builder.observe(
        `chaos:issues:${scopeFromArgs(source)}`,
        "chaos",
        source,
        {
          tier: "context",
          relevance: "broader",
          tone: hasInjecting ? "warning" : "info",
          title: hasInjecting
            ? "Active chaos injection"
            : "Chaos Mesh experiments",
          summary: activeChaosSummary(chaos),
          data: { type: "chaos", chaos },
        },
      );
    }
  }
  if (issues.length === 0) {
    addNoIssuesReceipt(builder, source);
  } else {
    for (const item of issues) addIssueObservation(builder, source, item);
  }
  // Added last: these limit the change feed only, so they must not withhold
  // the live-issue receipt above.
  if (value.recent_changes_truncated === true) {
    builder.limit(
      source,
      "Issue-related changes",
      "The issue response omitted some recent changes.",
      "truncated",
    );
  }
  if (historyIncomplete) {
    builder.limit(
      source,
      "Issue-related changes",
      "Radar's change history is incomplete for part of the window, so earlier changes may be missing.",
      "unknown",
      "history",
    );
  }
  if (nonEmptyString(value.recent_changes_error)) {
    builder.limit(
      source,
      "Issue-related changes",
      value.recent_changes_error,
      "error",
    );
  }
  if (value.correlation_truncated === true) {
    builder.limit(
      source,
      "Issue change correlation",
      "Change correlation was not evaluated for every returned issue.",
      "truncated",
    );
  }
}

// The receipt for a scan that found nothing, unless the scan itself was
// limited or covered only the caller's namespaces.
function addNoIssuesReceipt(
  builder: ProjectionBuilder,
  source: InvestigationEvidenceSource,
): void {
  if (!source.confirmedSuccess || builder.limitedSources.has(source.id)) return;
  const args = record(source.args ? parseJSON(source.args) : undefined);
  if (!nonEmptyString(args?.namespace)) {
    builder.limit(
      source,
      "Issues",
      "Radar found no matching issues, but the search covered only namespaces the current user can access.",
      "unknown",
    );
    return;
  }
  const scope = scopeFromArgs(source);
  const relevance = sourceArgsRelevance(builder, source);
  builder.observe(`issues:${source.args ?? scope}`, "receipt", source, {
    tier: evidenceTierForRelevance("checked", relevance),
    relevance,
    tone: "neutral",
    title: "No live issues matched this search",
    summary: scope,
    data: {
      type: "receipt",
      checked: "issues",
      scope,
    },
  });
}
