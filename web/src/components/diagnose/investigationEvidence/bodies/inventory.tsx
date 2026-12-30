import { clsx } from "clsx";
import { Badge, StatusDot, mapHealthToTone } from "@skyhook-io/k8s-ui";
import type { DiagnosisEvidenceSubject } from "../../../../api/diagnose";
import {
  investigationSourceArgs,
  type InvestigationResourceSummary,
  type InvestigationEvidenceSource,
} from "..";
import { listingRowNamesSubject, sameKind } from "../../investigationCase";
import type { EvidenceDataOf } from "../cardParts";

export function listingScopeNamespace(
  source: InvestigationEvidenceSource,
): string | undefined {
  const namespace = investigationSourceArgs(source)?.namespace;
  return typeof namespace === "string" && namespace ? namespace : undefined;
}

export interface NamedInventoryRow {
  key: string;
  label: string;
  matches: number;
  row?: InvestigationResourceSummary;
  /** No row matches, and the subject's namespace is one the listing did not read. */
  notRead?: string;
  /**
   * No row matches, on a listing that read `count` namespaces without naming
   * them. With a `namespace`, the subject's namespace may not have been one
   * of them; without, the subject is only known to be absent from those.
   */
  readUnnamed?: { count: number; namespace?: string };
  /**
   * No row matches a subject that names no namespace, on a listing that read
   * only these namespaces.
   */
  readOnlyIn?: readonly string[];
  /**
   * No row matches, on a listing filtered by this label selector: a missing
   * entry may still exist without matching the selector.
   */
  labelSelector?: string;
}

// The rows the citations on a card name, in citation order: one row when the
// name picks exactly one entry, otherwise a line saying the entry is absent,
// that where it would be was not read, or which entries the name could mean.
export function namedInventoryRows(
  resources: InvestigationResourceSummary[],
  items: readonly { subject?: DiagnosisEvidenceSubject }[],
  /** The namespace the listing call was scoped to; rows omit it then. */
  scopeNamespace?: string,
  /** Set when Radar's collector read the listed kind only in these namespaces. */
  namespacesRead?: readonly string[],
  namespacesReadOmitted = 0,
  /** Set when the listing was filtered by a Kubernetes label selector. */
  labelSelector?: string,
): NamedInventoryRow[] {
  const observedNamespaces = new Set(
    resources
      .map((resource) => resource.namespace ?? scopeNamespace)
      .filter(Boolean),
  );
  const seen = new Set<string>();
  const out: NamedInventoryRow[] = [];
  for (const item of items) {
    const subject = item.subject;
    if (!subject?.name) continue;
    // Agents write namespace "" for a cluster-scoped kind; that states none.
    const namespace = subject.namespace || undefined;
    // Kind is part of what a subject names once a package can be named by
    // its declaring object: "Package staging/podinfo" and "HelmRelease
    // staging/podinfo" ask different questions of the same listing.
    const key = `${subject.kind}/${namespace ?? ""}/${subject.name}`;
    if (seen.has(key)) continue;
    seen.add(key);
    // A row without a namespace lives in the listing's scope, or in none
    // (a cluster-scoped kind); neither satisfies a namespace the citation
    // states unless it is the scope itself. A package row's namespace is
    // where the package runs, while the object the agent names as declaring
    // it (a Flux HelmRelease in flux-system) lives elsewhere, so that
    // namespace is not held against a package; a subject that names the
    // package as a Package means the namespace it says.
    const declaringObject = (resource: InvestigationResourceSummary) =>
      resource.kind === "Package" && !sameKind(subject.kind, "Package");
    const matches = resources.filter(
      (resource) =>
        listingRowNamesSubject(resource, subject) &&
        (namespace === undefined ||
          declaringObject(resource) ||
          (resource.namespace ?? scopeNamespace) === namespace),
    );
    // A name the rows lack is absent only where the listing looked.
    const unread = namespacesRead && matches.length === 0;
    out.push({
      key,
      label: namespace ? `${namespace}/${subject.name}` : subject.name,
      matches: matches.length,
      row: matches.length === 1 ? matches[0] : undefined,
      notRead:
        unread &&
        namespace &&
        namespacesReadOmitted === 0 &&
        !namespacesRead.includes(namespace) &&
        !observedNamespaces.has(namespace)
          ? namespace
          : undefined,
      readOnlyIn:
        unread && !namespace && namespacesReadOmitted === 0
          ? namespacesRead
          : undefined,
      readUnnamed:
        unread &&
        namespacesReadOmitted > 0 &&
        (!namespace ||
          (!namespacesRead.includes(namespace) &&
            !observedNamespaces.has(namespace)))
          ? {
              count: namespacesRead.length + namespacesReadOmitted,
              namespace,
            }
          : undefined,
      labelSelector:
        matches.length === 0 && labelSelector ? labelSelector : undefined,
    });
  }
  return out;
}

export function InventoryRow({
  resource,
  divider = false,
  cited = false,
}: {
  resource: InvestigationResourceSummary;
  divider?: boolean;
  cited?: boolean;
}) {
  return (
    <div
      data-inventory-row={cited ? "cited" : undefined}
      className={clsx(
        "flex min-w-0 items-center gap-2 px-2.5 py-1.5",
        divider && "border-t border-theme-border/60",
        cited && "bg-theme-hover/40",
      )}
    >
      <StatusDot
        tone={mapHealthToTone(resource.summaryContext?.health ?? "")}
        className="shrink-0"
      />
      <Badge tone="structural" size="sm">
        {resource.kind}
      </Badge>
      <span className="min-w-0 flex-1">
        <span className="block truncate font-mono text-xs text-theme-text-secondary">
          {resource.namespace ? `${resource.namespace}/` : ""}
          {resource.name}
        </span>
        {resource.issue ? (
          <span className="block truncate text-xs text-warning-text">
            {resource.issue}
          </span>
        ) : null}
        {resource.match ? (
          <span className="block truncate font-mono text-[11px] text-theme-text-tertiary">
            {resource.match}
          </span>
        ) : null}
      </span>
      {resource.ready || resource.status ? (
        <span className="ml-auto shrink-0 font-mono text-xs text-theme-text-tertiary">
          {resource.ready || resource.status}
        </span>
      ) : null}
      {(resource.summaryContext?.issueCount ?? 0) > 0 ? (
        <Badge severity="warning" size="sm">
          {resource.summaryContext?.issueCount} issues
        </Badge>
      ) : null}
    </div>
  );
}

// The rows the card's citations name lead the listing, so the entry a claim
// is about is in view without scrolling a long inventory for it.
export function InventoryBody({
  data,
  cited = [],
}: {
  data: EvidenceDataOf<"inventory">;
  cited?: readonly InvestigationResourceSummary[];
}) {
  const lead = [...new Set(cited)];
  const rows = [
    ...lead,
    ...data.resources.filter((resource) => !lead.includes(resource)),
  ];
  const list = (
    <div className="max-h-72 overflow-y-auto rounded-md border border-theme-border">
      {rows.map((resource, index) => (
        <InventoryRow
          key={`${resource.kind}-${resource.namespace ?? ""}-${resource.name}`}
          resource={resource}
          divider={index > 0}
          cited={lead.includes(resource)}
        />
      ))}
    </div>
  );
  if (!data.coverageNote) return list;
  return (
    <div className="flex flex-col gap-2">
      <p className="text-xs text-theme-text-secondary">{data.coverageNote}</p>
      {list}
    </div>
  );
}
