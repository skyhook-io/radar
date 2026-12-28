import { Fragment, type ReactNode } from "react";
import { diffArrays } from "diff";
import { ExternalLink, Info } from "lucide-react";
import { Badge, Disclosure as UiDisclosure, Tooltip } from "@skyhook-io/k8s-ui";
import type { RenderedFieldChange, RenderedResourceChange, RenderedSyncDiff } from "../../api/client";

const RENDERED_CHANGES_METHODOLOGY =
  "Compares Git manifests rendered by Argo CD with the Application's current source settings — not live cluster state or a rollback preview.";

const deploymentAnnotations = new Set(["build.run.url", "deployment-id", "deployment-timestamp"]);
const rolloutWorkloads = new Set(["apps/Deployment", "apps/StatefulSet", "apps/DaemonSet", "argoproj.io/Rollout"]);
const workloadTemplates = new Set([...rolloutWorkloads, "apps/ReplicaSet", "batch/Job", "/ReplicationController"]);

function podTemplate(resource: RenderedResourceChange): string[] | undefined {
  const type = `${resource.group ?? ""}/${resource.kind}`;
  if (type === "/Pod") return [];
  if (type === "batch/CronJob") return ["spec", "jobTemplate", "spec", "template"];
  if (workloadTemplates.has(type)) return ["spec", "template"];
}

function matchesPath(path: string[], expected: string[]) {
  return path.length === expected.length && expected.every((part, i) => part === path[i]);
}

function isResourceMetadata(path: string[], section: "labels" | "annotations", resource: RenderedResourceChange, template: string[] | undefined): boolean {
  if (path.at(-2) !== section || path.at(-3) !== "metadata") return false;
  const prefix = path.slice(0, -3);
  return prefix.length === 0 || (template !== undefined && matchesPath(prefix, template)) ||
    (resource.group === "batch" && resource.kind === "CronJob" && matchesPath(prefix, ["spec", "jobTemplate"]));
}

function isContainerImage(path: string[], template: string[] | undefined): boolean {
  return template !== undefined && path.at(-1) === "image" && /^\[name=.+\]$/.test(path.at(-2) ?? "") &&
    ["containers", "initContainers", "ephemeralContainers"].includes(path.at(-3) ?? "") &&
    matchesPath(path.slice(0, -3), [...template, "spec"]);
}

function fieldPath(path: string[]) {
  return path.map((part, i) => {
    if (part === "[order]" || /^\[(name|mountPath)=.+\]$/.test(part)) return part;
    if (/^\d+$/.test(part)) return `[${part}]`;
    if (!/^[A-Za-z_][A-Za-z_0-9]*$/.test(part)) return `[${JSON.stringify(part)}]`;
    return i ? `.${part}` : part;
  }).join("");
}

function buildURL(value: unknown) {
  if (typeof value !== "string") return;
  try {
    const url = new URL(value);
    if (url.protocol === "https:" && !url.username && !url.password) return url.href;
  } catch { /* Annotation values can be arbitrary strings. */ }
}

function displayValue(value: unknown, other: unknown): string | undefined {
  if (value === undefined) return undefined;
  // Quote strings on a type change so "3" → 3 and "null" → null remain distinguishable.
  if (typeof value === "string" && value !== "" && (other === undefined || typeof other === "string")) return value;
  return JSON.stringify(value, null, 2);
}

function ValueDiff({
  before,
  after,
  inline = false,
  fromLabel = "Previous sync",
  toLabel = "Selected sync",
}: {
  before: unknown;
  after: unknown;
  inline?: boolean;
  fromLabel?: string;
  toLabel?: string;
}) {
  const previous = displayValue(before, after);
  const selected = displayValue(after, before);
  // Keep numeric runs together: the useful units in image tags and build URLs are version components and IDs.
  const tokens = /\p{L}+|\p{N}+|\s+|[^\s]/gu;
  const parts = typeof before === "string" && typeof after === "string" && previous !== undefined && selected !== undefined &&
    previous.length + selected.length <= 4096
    ? diffArrays(previous.match(tokens) ?? [], selected.match(tokens) ?? [], { maxEditLength: 64 })
    : undefined;

  function side(text: string | undefined, added: boolean) {
    if (text === undefined) return null;
    const Mark = added ? "ins" : "del";
    const highlight = added ? "bg-[var(--color-success)]/20" : "bg-semantic-error/20";
    const markClass = `${highlight} rounded-sm font-semibold text-theme-text-primary no-underline`;
    const value = <code className="min-w-0 whitespace-pre-wrap break-all text-theme-text-secondary">{parts ? parts.map((part, i) => {
      if (added ? part.removed : part.added) return null;
      const content = part.value.join("");
      return (added ? part.added : part.removed) ? <Mark className={markClass} key={i}>{content}</Mark> : content;
    }) : <Mark className={markClass}>{text}</Mark>}</code>;
    const label = <span className="sr-only">{added ? `${toLabel}: ` : `${fromLabel}: `}</span>;
    if (inline) return <>{label}{value}</>;
    return <span className="flex items-baseline gap-2">
      <span aria-hidden="true" className={`w-3 shrink-0 select-none text-center font-mono font-bold ${added ? "text-green-700 dark:text-green-300" : "text-red-700 dark:text-red-300"}`}>{added ? "+" : "−"}</span>
      {label}{value}
    </span>;
  }

  if (inline) return <>{side(previous, false)} → {side(selected, true)}</>;
  return <div className="space-y-0.5">{side(previous, false)}{side(selected, true)}</div>;
}

function FieldPath({ path }: { path: string[] }) {
  const segments = path.map((part, i) => {
    if (part === "[order]" || /^\[(name|mountPath)=.+\]$/.test(part)) return part;
    if (/^\d+$/.test(part)) return `[${part}]`;
    if (!/^[A-Za-z_][A-Za-z_0-9]*$/.test(part)) return `[${JSON.stringify(part)}]`;
    return i ? `.${part}` : part;
  });
  return <>
    {segments.map((seg, i) => (
      <Fragment key={i}>
        {i > 0 && <wbr />}
        {seg}
      </Fragment>
    ))}
  </>;
}

function ChangeValues({
  fields,
  images = false,
  fromLabel,
  toLabel,
}: {
  fields: RenderedFieldChange[];
  images?: boolean;
  fromLabel?: string;
  toLabel?: string;
}) {
  return <div className="overflow-x-auto rounded-md border border-theme-border-subtle bg-theme-surface">
    <table className="w-full table-fixed text-left text-xs">
      <thead className="border-b border-theme-border-subtle bg-theme-base/30 text-[11px] text-theme-text-tertiary">
        <tr>
          <th scope="col" className={images ? "w-1/3 px-3 py-1.5 font-medium sm:w-56" : "w-[42%] px-3 py-1.5 font-medium sm:w-[44%]"}>{images ? "Container" : "Field"}</th>
          <th scope="col" className="px-3 py-1.5 font-medium">{images ? "Image change" : "Change"}</th>
        </tr>
      </thead>
      <tbody className="divide-y divide-theme-border-subtle">{fields.map(field => <tr key={JSON.stringify(field.path)} className="align-top">
        <th scope="row" className="break-words [overflow-wrap:anywhere] px-3 py-2 text-left font-mono font-normal text-theme-text-primary" aria-label={images ? fieldPath(field.path) : undefined}>
          {images ? <>
            {field.path.at(-2)!.slice("[name=".length, -1)}
            <span className="block font-sans text-theme-text-secondary">
              {field.path.at(-3) === "initContainers" && "Init container "}
              {field.path.at(-3) === "ephemeralContainers" && "Ephemeral container "}
              {field.before === undefined && "Image added"}{field.after === undefined && "Image removed"}
            </span>
          </> : <FieldPath path={field.path} />}
        </th>
        <td className="px-3 py-2"><ValueDiff before={field.before} after={field.after} fromLabel={fromLabel} toLabel={toLabel} /></td>
      </tr>)}</tbody>
    </table>
  </div>;
}

function Disclosure({ label, children }: { label: ReactNode; children: ReactNode }) {
  return <UiDisclosure
    mountLazily
    summary={<span className="min-w-0">{label}</span>}
    chevronClassName="h-3 w-3 shrink-0"
    summaryClassName="py-1 text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary"
  >
    <div className="mt-1 space-y-2">{children}</div>
  </UiDisclosure>;
}

function resourceName(resource: RenderedResourceChange) {
  return [resource.namespace, resource.name].filter(Boolean).join("/");
}

function ResourceTitle({ resource }: { resource: RenderedResourceChange }) {
  return <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
    <Badge kind={resource.kind} size="sm">{resource.kind}</Badge>
    <span className="break-all font-mono text-xs font-medium text-theme-text-primary">{resourceName(resource)}</span>
    {resource.group && <span className="text-[11px] text-theme-text-tertiary">{resource.group}</span>}
    {resource.operation === "added" && <Badge severity="success" size="sm">Added</Badge>}
    {resource.operation === "removed" && <Badge severity="error" size="sm">Removed</Badge>}
  </div>;
}

export function RenderedChanges({
  diff,
  fromLabel,
  toLabel,
  embedded = false,
}: {
  diff: RenderedSyncDiff;
  fromLabel?: string;
  toLabel?: string;
  embedded?: boolean;
}) {
  type VersionChange = { resource: RenderedResourceChange; field: RenderedFieldChange };
  const versions = new Map<string, VersionChange[]>();
  for (const resource of diff.changes) {
    if (resource.operation !== "modified") continue;
    const template = podTemplate(resource);
    for (const field of resource.fields) {
      if (field.path.at(-1) !== "app.kubernetes.io/version" || typeof field.before !== "string" || typeof field.after !== "string" ||
          !isResourceMetadata(field.path, "labels", resource, template)) continue;
      const key = JSON.stringify([field.before, field.after]);
      const entry = { resource, field };
      const changes = versions.get(key);
      if (changes) changes.push(entry);
      else versions.set(key, [entry]);
    }
  }
  const repeatedVersions = [...versions.values()].filter(entries => entries.length > 1);
  const groupedFields = new Set(repeatedVersions.flatMap(entries => entries.map(entry => entry.field)));
  const groups = diff.changes.map(resource => {
    const template = podTemplate(resource);
    const metadata: RenderedFieldChange[] = [], images: RenderedFieldChange[] = [], fields: RenderedFieldChange[] = [];
    for (const field of resource.fields) {
      if (groupedFields.has(field)) continue;
      if (deploymentAnnotations.has(field.path.at(-1) ?? "") && isResourceMetadata(field.path, "annotations", resource, template)) metadata.push(field);
      else if (isContainerImage(field.path, template)) images.push(field);
      else fields.push(field);
    }
    // Show spec/config changes above repeated labels and resource identity fields.
    fields.sort((a, b) => Number(["metadata", "apiVersion", "kind"].includes(a.path[0])) -
      Number(["metadata", "apiVersion", "kind"].includes(b.path[0])));
    return { resource, images, fields, metadata, key: JSON.stringify([resource.group, resource.kind, resource.namespace, resource.name]) };
  });
  const substantive = groups.filter(g => g.fields.length || g.images.length).sort((a, b) => Number(!!b.images.length) - Number(!!a.images.length));
  const metadataOnlyOrEmpty = substantive.length === 0 && repeatedVersions.length === 0;
  const metadataGroups = groups.filter(g => g.metadata.length);
  const metaCount = metadataGroups.reduce((n, g) => n + g.metadata.length, 0);
  const rolloutTemplateChanged = metadataGroups.some(({ resource, metadata }) =>
    rolloutWorkloads.has(`${resource.group}/${resource.kind}`) &&
    metadata.some(field => matchesPath(field.path.slice(0, -3), ["spec", "template"])));
  const builds = new Set<string>();
  for (const group of metadataGroups) for (const field of group.metadata) {
    if (field.path.at(-1) === "build.run.url") {
      const url = buildURL(field.after);
      if (url) builds.add(url);
    }
  }
  const opCounts = { modified: 0, added: 0, removed: 0 };
  for (const { resource } of substantive) {
    if (resource.operation === "added") opCounts.added++;
    else if (resource.operation === "removed") opCounts.removed++;
    else opCounts.modified++;
  }
  const metadataOnlyCount = groups.length - substantive.length;
  const changeSummaryParts = [
    opCounts.modified ? `${opCounts.modified} modified` : "",
    opCounts.added ? `${opCounts.added} added` : "",
    opCounts.removed ? `${opCounts.removed} removed` : "",
    metadataOnlyCount ? `${metadataOnlyCount} metadata-only` : "",
  ].filter(Boolean);
  const changeSummary = changeSummaryParts.length
    ? `${diff.partial ? "Showing " : ""}${changeSummaryParts.join(" · ")}`
    : "";
  const buildLinkRevision = toLabel?.match(/Revision #\d+/)?.[0];
  const content = <>
    {embedded ? (
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] text-theme-text-tertiary">
        {changeSummary && !metadataOnlyOrEmpty && (
          <span className="font-medium text-theme-text-secondary">{changeSummary}</span>
        )}
        <span className="inline-flex items-center gap-1">
          <span>Rendered with current settings</span>
          <Tooltip content={RENDERED_CHANGES_METHODOLOGY} delay={200}>
            <span
              role="img"
              tabIndex={0}
              aria-label={RENDERED_CHANGES_METHODOLOGY}
              className="inline-flex cursor-help items-center text-theme-text-tertiary hover:text-theme-text-secondary"
            >
              <Info className="h-3.5 w-3.5" aria-hidden="true" />
            </span>
          </Tooltip>
        </span>
      </div>
    ) : (
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
        <h3 className="font-semibold text-theme-text-primary">Rendered changes</h3>
        {changeSummary && !metadataOnlyOrEmpty && (
          <span className="text-[11px] font-medium text-theme-text-secondary">{changeSummary}</span>
        )}
        <span className="text-[11px] text-theme-text-tertiary">Rendered with current settings</span>
        <Tooltip content={RENDERED_CHANGES_METHODOLOGY} delay={200}>
          <span
            role="img"
            tabIndex={0}
            aria-label={RENDERED_CHANGES_METHODOLOGY}
            className="inline-flex cursor-help items-center text-theme-text-tertiary hover:text-theme-text-secondary"
          >
            <Info className="h-3.5 w-3.5" aria-hidden="true" />
          </span>
        </Tooltip>
      </div>
    )}
    {diff.partial && <p className="text-xs text-amber-700 dark:text-amber-300">Partial comparison — some resources could not be included (for example, due to permissions, namespace scope, or unsupported resource types).</p>}
    {diff.secretsMasked && <p className="text-xs text-theme-text-secondary">Secret values are masked. Changes to those values may be unavailable.</p>}
    {metadataOnlyOrEmpty && <p className="text-xs text-theme-text-secondary">{metaCount
      ? (diff.partial || diff.secretsMasked ? "The visible changes are deployment metadata." : "Only deployment metadata changed.")
      : (diff.partial || diff.secretsMasked ? "No visible field changes." : "No rendered resource changes.")}</p>}
    {metadataOnlyOrEmpty && rolloutTemplateChanged && <p className="text-xs text-theme-text-secondary">
      Pod template annotations changed and can trigger a rollout.
    </p>}
    {substantive.map(({ resource, fields, images, key }, index) => {
      const wholeResource = resource.operation !== "modified";
      const basePreview = wholeResource ? 0 : (index < 4 ? Math.min(fields.length, 2) : 0);
      // Avoid hiding a single leftover row behind a "1 more field change" click.
      const previewCount = !wholeResource && basePreview > 0 && fields.length - basePreview === 1
        ? fields.length
        : basePreview;
      const remaining = fields.length - previewCount;
      const disclosureLabel = wholeResource
        ? `Show ${remaining} ${resource.operation === "added" ? "added" : "removed"} ${remaining === 1 ? "field" : "fields"}`
        : `${remaining} ${previewCount || images.length ? "more " : ""}field ${remaining === 1 ? "change" : "changes"}`;
      return <div key={key} className="space-y-1.5">
        <ResourceTitle resource={resource} />
        {!!images.length && <ChangeValues fields={images} images fromLabel={fromLabel} toLabel={toLabel} />}
        {previewCount > 0 && <ChangeValues fields={fields.slice(0, previewCount)} fromLabel={fromLabel} toLabel={toLabel} />}
        {remaining > 0 && <Disclosure label={disclosureLabel}>
          <ChangeValues fields={fields.slice(previewCount)} fromLabel={fromLabel} toLabel={toLabel} />
        </Disclosure>}
      </div>;
    })}
    {repeatedVersions.map(entries => {
      const { before, after } = entries[0].field;
      const resources = new Set(entries.map(entry => entry.resource)).size;
      return <Disclosure key={JSON.stringify([before, after])} label={<>
        Version label <ValueDiff before={before} after={after} inline fromLabel={fromLabel} toLabel={toLabel} /> on {resources} {resources === 1 ? "resource" : "resources"}
      </>}>
        <ul className="space-y-1">
          {entries.map(({ resource, field }) => <li key={JSON.stringify([resource.kind, resource.group, resource.namespace, resource.name, field.path])} className="text-xs">
            <span className="font-medium">{resource.kind} {resourceName(resource)}{resource.group && ` (${resource.group})`}</span>
            {" · "}<code className="break-words [overflow-wrap:anywhere]"><FieldPath path={field.path} /></code>
          </li>)}
        </ul>
      </Disclosure>;
    })}
    {!!metaCount && <div className="space-y-1.5 border-t border-theme-border-subtle pt-2">
      <Disclosure label={`Deployment metadata (${metaCount} ${metaCount === 1 ? "change" : "changes"})`}>
        {metadataGroups.map(({ resource, metadata, key }) => <div className="space-y-1" key={key}>
          <ResourceTitle resource={resource} />
          <ChangeValues fields={metadata} fromLabel={fromLabel} toLabel={toLabel} />
        </div>)}
      </Disclosure>
      {builds.size > 0 && <div className="flex flex-wrap gap-x-3 gap-y-1">
        {[...builds].map(url => <a key={url} href={url} target="_blank" rel="noopener noreferrer" className="inline-flex min-w-0 items-center gap-1 break-all text-xs font-medium text-accent-text hover:underline">
          {builds.size === 1 ? (buildLinkRevision ? `View build run (${buildLinkRevision})` : "View build run") : url} <ExternalLink aria-hidden className="h-3 w-3 shrink-0" />
        </a>)}
      </div>}
    </div>}
  </>;
  return <section
    aria-label="Rendered changes"
    className={embedded ? "space-y-3" : "space-y-3 rounded-lg border border-theme-border bg-theme-surface p-3"}
  >{content}</section>;
}
