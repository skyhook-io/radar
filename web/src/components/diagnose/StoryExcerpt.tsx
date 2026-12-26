import { clsx } from "clsx";
import {
  Collapse,
  TerminalBlock,
  TerminalBlockLabel,
} from "@skyhook-io/k8s-ui";
import {
  InventoryRow,
  type NamedInventoryRow,
} from "./investigationEvidence/bodies/inventory";
import { RankingRow } from "./investigationEvidence/bodies/ranking";
import { PostureFindingRow } from "./investigationEvidence/bodies/posture";
import { ChaosExperimentRow } from "./investigationEvidence/bodies/network";
import { MetricsBody } from "./investigationEvidence/bodies/metrics";
import type { StoryExcerpt as Excerpt } from "./investigationEvidence/excerpt";
import type { InvestigationEvidenceData } from "./investigationEvidence";
import type { MetricsChangeCoverage } from "./investigationMetrics";

// A name a partial or label-filtered listing lacks is not proven absent:
// either the listing did not look there, or the resource did not match the
// selector.
const unread = (entry: NamedInventoryRow) =>
  entry.notRead !== undefined ||
  entry.readOnlyIn !== undefined ||
  entry.readUnnamed !== undefined ||
  entry.labelSelector !== undefined;

/** The inline slice of a placed card, rendered from Radar's record. */
export function StoryExcerpt({
  excerpt,
  data,
  prominence,
  open,
  canExpand,
  changeCoverage,
  chartId,
}: {
  excerpt: Excerpt;
  data: InvestigationEvidenceData;
  prominence: "primary" | "supporting" | "secondary";
  open: boolean;
  canExpand: boolean;
  changeCoverage?: MetricsChangeCoverage;
  /** Panel id for the card header's aria-controls when the chart folds. */
  chartId?: string;
}) {
  const padding = prominence === "primary" ? "px-3 pb-2.5" : "px-2.5 pb-2";
  switch (excerpt.kind) {
    case "lines":
      return (
        <div data-story-log-lines className={padding}>
          <TerminalBlock
            footer={
              excerpt.rest.length > 0 || (excerpt.tail?.length ?? 0) > 0 ? (
                <Collapse open={open && canExpand}>
                  {excerpt.rest.length > 0 ? (
                    <>
                      <TerminalBlockLabel divider>
                        Earlier lines
                      </TerminalBlockLabel>
                      <pre className="overflow-x-auto whitespace-pre-wrap break-words px-3 pb-2.5 font-mono text-xs leading-relaxed text-[var(--terminal-text)]">
                        {excerpt.rest.join("\n")}
                      </pre>
                    </>
                  ) : null}
                  {excerpt.tail && excerpt.tail.length > 0 ? (
                    <>
                      <TerminalBlockLabel divider>
                        Trailing log lines
                      </TerminalBlockLabel>
                      <pre className="overflow-x-auto whitespace-pre-wrap break-words px-3 pb-2.5 font-mono text-xs leading-relaxed text-[var(--terminal-text)]">
                        {excerpt.tail.join("\n")}
                      </pre>
                    </>
                  ) : null}
                </Collapse>
              ) : null
            }
          >
            {excerpt.head.join("\n")}
          </TerminalBlock>
        </div>
      );
    case "rows":
      return (
        <div data-story-inventory-rows className={padding}>
          <div className="rounded-md border border-theme-border">
            {excerpt.entries.map((entry, index) =>
              entry.row ? (
                <InventoryRow
                  key={entry.key}
                  resource={entry.row}
                  divider={index > 0}
                />
              ) : (
                <p
                  key={entry.key}
                  data-story-inventory-absent={
                    entry.matches === 0 && !unread(entry) ? "" : undefined
                  }
                  data-story-inventory-unread={unread(entry) ? "" : undefined}
                  className={clsx(
                    "px-2.5 py-1.5 font-mono text-xs text-theme-text-secondary",
                    index > 0 && "border-t border-theme-border/60",
                  )}
                >
                  {entry.readUnnamed
                    ? entry.readUnnamed.namespace
                      ? entry.labelSelector
                        ? `${entry.label}: not among rows matching "${entry.labelSelector}" in this listing, which read ${entry.readUnnamed.count} namespaces without naming them all; ${entry.readUnnamed.namespace} may not have been one`
                        : `${entry.label}: not in this listing, which read ${entry.readUnnamed.count} namespaces without naming them all; ${entry.readUnnamed.namespace} may not have been one`
                      : entry.labelSelector
                        ? `${entry.label}: not among rows matching "${entry.labelSelector}" in the ${entry.readUnnamed.count} namespaces read`
                        : `${entry.label}: not in the ${entry.readUnnamed.count} namespaces read`
                    : entry.notRead
                      ? `${entry.label}: ${entry.notRead} was not read`
                      : entry.readOnlyIn
                        ? entry.labelSelector
                          ? `${entry.label}: not among rows matching "${entry.labelSelector}" in the namespaces read (${entry.readOnlyIn.slice(0, 3).join(", ")}${entry.readOnlyIn.length > 3 ? ` and ${entry.readOnlyIn.length - 3} more` : ""})`
                          : `${entry.label}: not in the namespaces read (${entry.readOnlyIn.slice(0, 3).join(", ")}${entry.readOnlyIn.length > 3 ? ` and ${entry.readOnlyIn.length - 3} more` : ""})`
                        : entry.matches === 0
                          ? entry.labelSelector
                            ? `${entry.label}: not among rows matching "${entry.labelSelector}"`
                            : `Not in this listing: ${entry.label}`
                          : `${entry.label}: ${entry.matches} entries match in this listing`}
                </p>
              ),
            )}
          </div>
        </div>
      );
    case "ranking":
      return (
        <div data-story-ranking-rows className={padding}>
          <div className="rounded-md border border-theme-border">
            {excerpt.rows.map((row, index) => (
              <RankingRow
                key={`${row.namespace ?? ""}/${row.name}`}
                row={row}
                divider={index > 0}
              />
            ))}
          </div>
        </div>
      );
    case "posture":
      return (
        <div data-story-posture-findings className={padding}>
          <div className="rounded-md border border-theme-border">
            {excerpt.findings.map((finding, index) => (
              <PostureFindingRow
                key={`${finding.name}-${finding.check}`}
                finding={finding}
                divider={index > 0}
              />
            ))}
          </div>
        </div>
      );
    case "chaos":
      return (
        <div data-story-chaos-experiments className={padding}>
          <div className="space-y-1.5">
            {excerpt.experiments.map((exp) => (
              <ChaosExperimentRow
                key={`${exp.ref.kind}-${exp.ref.namespace ?? ""}-${exp.ref.name}`}
                experiment={exp}
              />
            ))}
            {(excerpt.omitted ?? 0) > 0 ? (
              <p className="text-xs text-theme-text-tertiary">
                {excerpt.omitted} more{" "}
                {excerpt.omitted === 1 ? "experiment is" : "experiments are"}{" "}
                not shown.
              </p>
            ) : null}
          </div>
        </div>
      );
    case "chart":
      return data.type === "metrics" ? (
        <Collapse open={open} mountLazily id={chartId}>
          <div data-story-metrics className={padding}>
            <MetricsBody
              data={data}
              changeCoverage={changeCoverage}
              size={excerpt.size}
            />
          </div>
        </Collapse>
      ) : null;
  }
}
