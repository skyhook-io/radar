import { useState } from "react";
import { SchedulingBlockerRow, type IssueResourceRef, type SchedulingBlockerSummary } from "@skyhook-io/k8s-ui";
import { useSchedulingBlockerMembers } from "../../api/client";

export function ClusterSchedulingBlockerRow({
  blocker, namespaces, onResourceClick, isNew,
}: {
  blocker: SchedulingBlockerSummary;
  namespaces: string[];
  onResourceClick: (ref: IssueResourceRef) => void;
  isNew: boolean;
}) {
  const [open, setOpen] = useState(false);
  const query = useSchedulingBlockerMembers(blocker, namespaces, open);
  const pages = query.data?.pages ?? [];
  const incomplete = query.isError || pages.some(page => page.scheduling_node_gap);
  const visibility = pages.find(page => page.visibility?.impact)?.visibility?.impact;
  const workloads = [...new Map(pages.flatMap(page => page.issues).map(issue => [issue.id, issue])).values()];

  return (
    <SchedulingBlockerRow
      blocker={blocker}
      open={open}
      onToggle={() => setOpen(!open)}
      workloads={workloads}
      status={query.isPending ? "loading" : incomplete ? "incomplete" : "ready"}
      visibility={visibility}
      onRetry={() => { void query.refetch(); }}
      loadingMore={query.isFetchingNextPage}
      onLoadMore={query.hasNextPage && !incomplete ? () => { void query.fetchNextPage(); } : undefined}
      onResourceClick={onResourceClick}
      isNew={isNew}
    />
  );
}
