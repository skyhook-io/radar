import { englishPlural } from "@skyhook-io/k8s-ui/utils/pluralize";
import { isProtectedReason } from "@skyhook-io/k8s-ui/utils/resource-coverage";
import type { IssuesResponse, UncheckedSource } from "../../api/client";

// The line each issue source gets wherever Radar's issues would otherwise read
// as complete, when nothing more specific can be said about the gap.
const SOURCE_LINES: Record<string, string> = {
  helm: "Helm releases couldn't be checked, so failed or stuck releases may be missing.",
  resources: "Some resources couldn't be checked, so their issues may be missing.",
  custom_resources: "Custom resources couldn't be checked, so failing ones may be missing.",
  karpenter: "Karpenter resources couldn't be checked, so NodePool and NodeClaim issues may be missing.",
  kueue: "Kueue resources couldn't be checked, so blocked runs and broken queues may be missing.",
};

// For a source this version doesn't know, sent by a newer Radar.
export const UNKNOWN_SOURCE_LINE = "Some issue checks couldn't run, so issues may be missing.";

const NAMED_LIMIT = 3;

/** "A", "A and B", "A, B and C", "A, B and 4 more". */
function nameList(names: string[]): string {
  if (names.length <= NAMED_LIMIT) {
    return names.length === 1 ? names[0] : `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
  }
  return `${names.slice(0, NAMED_LIMIT - 1).join(", ")} and ${names.length - (NAMED_LIMIT - 1)} more`;
}

// An older Radar leaves the namespace unnamed, and then the entry can also
// stand for namespaces the caller was denied.
function isOwnNamespaceOnly({ source, reason, namespaces }: UncheckedSource): boolean {
  return source === "helm" && isProtectedReason(reason) && !!namespaces?.length;
}

function helmLine(source: UncheckedSource): string {
  const { reason, namespaces } = source;
  const where = namespaces?.length
    ? namespaces.length === 1
      ? `in ${namespaces[0]} `
      : `in ${namespaces.length} namespaces (${nameList(namespaces)}) `
    : "";
  if (isOwnNamespaceOnly(source)) return `Radar skips Helm checks in its protected namespace (${nameList(namespaces ?? [])}).`;
  const missing = where ? "failed or stuck releases there may be missing" : "failed or stuck releases may be missing";
  if (reason === "collector_access_denied") {
    return `Helm releases ${where}couldn't be checked because Radar's service account isn't allowed to impersonate users, so ${missing}.`;
  }
  if (reason === "collection_disabled_by_policy") {
    return `Helm releases ${where}weren't checked because Secrets aren't collected on this cluster (rbac.secretAccess: none), so ${missing}.`;
  }
  if (reason === "caller_access_denied") {
    return `Radar can't read Helm's release Secrets ${where ? where.trim() : "here"}, so ${missing}.`;
  }
  return `Helm releases ${where}couldn't be checked, so ${missing}.`;
}

function kindsLine(source: UncheckedSource): string | undefined {
  const kinds = [...new Set((source.kinds ?? []).map((k) => englishPlural(k.kind)))];
  if (kinds.length === 0) {
    if (source.source === "custom_resources" && source.reason === "kind_sync_pending") {
      return "Custom resources are still loading, so failing ones may be missing.";
    }
    return undefined;
  }
  const names = nameList(kinds);
  switch (source.reason) {
    case "caller_access_denied":
      if (source.source === "kueue") {
        return `You can't read ${names}, so Radar can't tell you whether a queue your runs wait on is stopped on purpose or broken.`;
      }
      return `You can't read ${names}, so Radar didn't check the issues that depend on them.`;
    case "kind_sync_pending":
      return `Still loading ${names}, so their issues may be missing.`;
    case "kind_sync_failed":
      return `${names} couldn't be loaded, so their issues may be missing.`;
    default:
      return `${names} couldn't be checked, so their issues may be missing.`;
  }
}

function lineFor(source: UncheckedSource): string | undefined {
  if (!Object.hasOwn(SOURCE_LINES, source.source)) return undefined;
  if (source.source === "helm") return helmLine(source);
  return kindsLine(source) ?? SOURCE_LINES[source.source];
}

/** One line per unchecked source, known sources first, without repeats. */
export function uncheckedSourceLines(sources: IssuesResponse["unchecked_sources"]): string[] {
  const known = new Set<string>();
  let unknown = false;
  for (const source of sources ?? []) {
    const line = lineFor(source);
    if (line) known.add(line);
    else unknown = true;
  }
  return unknown ? [...known, UNKNOWN_SOURCE_LINE] : [...known];
}

// What a source with no named kinds is called while it loads.
const LOADING_NAMES: Record<string, string> = {
  custom_resources: "custom resources",
  karpenter: "Karpenter resources",
  kueue: "Kueue resources",
};

export const LOADING_LINE = "Still loading some resources, so their issues may not show yet.";

export interface UncheckedNotice {
  /** One line for everything still loading, then one per other gap. */
  lines: string[];
  /** What is still loading, for the notice's explanation. */
  loadingKinds: string[];
  /** Every gap is a first load, which clears on its own. */
  onlyLoading: boolean;
  /** The namespace Radar protects, when it went unchecked; for comparing visits, never shown. */
  protectedScope?: string;
}

/** The unchecked-sources notice: loading gaps fold into one short line, and Radar's own protected namespace gets none. */
export function uncheckedSourceNotice(sources: IssuesResponse["unchecked_sources"]): UncheckedNotice {
  const loading = (sources ?? []).filter(
    (source) => source.reason === "kind_sync_pending" && source.source !== "helm" && Object.hasOwn(SOURCE_LINES, source.source),
  );
  const protection = sources?.find(isOwnNamespaceOnly);
  const rest = (sources ?? []).filter((source) => !loading.includes(source) && !isOwnNamespaceOnly(source));
  const loadingKinds = [
    ...new Set(
      loading.flatMap((source) => {
        const kinds = (source.kinds ?? []).map((k) => englishPlural(k.kind));
        return kinds.length > 0 ? kinds : LOADING_NAMES[source.source] ? [LOADING_NAMES[source.source]] : [];
      }),
    ),
  ];
  const restLines = uncheckedSourceLines(rest);
  return {
    lines: loading.length > 0 ? [LOADING_LINE, ...restLines] : restLines,
    ...(protection && { protectedScope: protection.namespaces?.[0] }),
    loadingKinds,
    onlyLoading: loading.length > 0 && restLines.length === 0,
  };
}

/** Why an empty per-resource answer can't be read as "none", for the gaps that name the resource. */
export function uncheckedSubjectWhy(sources: UncheckedSource[] | undefined): string | undefined {
  const first = sources?.[0];
  if (!first) return undefined;
  const plural = [...new Set((first.kinds ?? []).map((k) => englishPlural(k.kind)))];
  const kinds = plural.length > 0 ? nameList(plural) : undefined;
  if (isProtectedReason(first.reason)) return "Radar skips Helm checks in its protected namespace";
  if (first.reason === "caller_access_denied") {
    return kinds ? `you can't read ${kinds}, which this check needs` : "you can't read what this check needs";
  }
  return kinds ? `${kinds} couldn't be checked` : "some checks couldn't run";
}
