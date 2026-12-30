import { builtinGroupForKind } from "@skyhook-io/k8s-ui/utils/api-resources";
import { clsx } from "clsx";
import { Badge } from "@skyhook-io/k8s-ui";
import type { EvidenceDataOf } from "../cardParts";
import type { InvestigationRankingRow } from "../types";

export function RankingRow({
  row,
  divider = false,
}: {
  row: InvestigationRankingRow;
  divider?: boolean;
}) {
  const customGroup =
    row.group !== builtinGroupForKind(row.kind) ? row.group : undefined;
  const detail = [customGroup, row.sampling].filter(Boolean).join(" · ");
  return (
    <div
      data-ranking-row={row.target ? "target" : undefined}
      className={clsx(
        "flex min-w-0 items-center gap-2 px-2.5 py-1.5 font-mono text-xs",
        detail && "flex-wrap",
        divider && "border-t border-theme-border/60",
        row.target && "bg-theme-hover/40",
      )}
    >
      <Badge tone="structural" size="sm">
        {row.kind}
      </Badge>
      <span className="min-w-0 flex-1 truncate text-theme-text-secondary">
        {row.namespace ? `${row.namespace}/` : ""}
        <span className={row.target ? "text-theme-text-primary" : undefined}>
          {row.name}
        </span>
      </span>
      <span className="shrink-0 text-right tabular-nums text-theme-text-primary">
        {row.cpuShare ? `${row.cpuShare} ` : null}
        <span className={row.cpuShare && "text-theme-text-tertiary"}>
          {row.cpu}
        </span>
        {row.cpuLimit ? (
          <span className="text-theme-text-tertiary">/{row.cpuLimit}</span>
        ) : null}
        <UnlimitedNote text={row.cpuUnlimited} />
      </span>
      <span className="shrink-0 text-right tabular-nums text-theme-text-primary">
        {row.memoryShare ? `${row.memoryShare} ` : null}
        <span className={row.memoryShare && "text-theme-text-tertiary"}>
          {row.memory}
        </span>
        {row.memoryLimit ? (
          <span className="text-theme-text-tertiary">/{row.memoryLimit}</span>
        ) : null}
        <UnlimitedNote text={row.memoryUnlimited} />
      </span>
      {row.restarts ? (
        <Badge severity="warning" size="sm">
          {row.restarts} restarts
        </Badge>
      ) : null}
      {row.target ? (
        <Badge tone="note" size="sm">
          this workload
        </Badge>
      ) : null}
      {detail && (
        <div className="min-w-0 basis-full break-words font-sans text-theme-text-secondary">
          {detail}
        </div>
      )}
    </div>
  );
}

function UnlimitedNote({ text }: { text?: string }) {
  if (!text) return null;
  return (
    <span className="block text-[10px] leading-tight text-theme-text-tertiary">
      {text}
    </span>
  );
}

export function RankingBody({ data }: { data: EvidenceDataOf<"ranking"> }) {
  return (
    <div className="space-y-1.5">
      <div className="flex gap-2 px-2.5 text-[11px] text-theme-text-tertiary">
        <span className="min-w-0 flex-1">
          ranked by {data.sort.replace(/_/g, " ")}
          {data.rows.some((row) => row.cpuShare || row.memoryShare)
            ? ", as a share of the node"
            : ""}
        </span>
        <span className="shrink-0">cpu</span>
        <span className="shrink-0">memory</span>
      </div>
      <div className="max-h-72 overflow-y-auto rounded-md border border-theme-border">
        {data.rows.map((row, index) => (
          <RankingRow
            key={`${row.group ?? ""}/${row.kind}/${row.namespace ?? ""}/${row.name}`}
            row={row}
            divider={index > 0}
          />
        ))}
      </div>
    </div>
  );
}
