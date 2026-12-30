import type {
  DiagnosisEvidenceItem,
  DiagnosisEvidenceRole,
  DiagnosisEvidenceSubject,
  DiagnosisRuledOut,
} from "../../api/diagnose";
import {
  investigationEvidenceSubjectRef,
  investigationSourceArgs,
  isInvestigationEvidenceRef,
  metricsSelectedPod,
  sameKind,
  type InvestigationEvidenceData,
  type InvestigationEvidenceGroup,
  type InvestigationEvidenceObservation,
  type InvestigationEvidenceProjection,
  type InvestigationEvidenceSource,
} from "./investigationEvidence";

function nonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value !== "";
}

export type InvestigationCasePlacement = "card" | "revision" | "source";

/**
 * One linked item of the agent's case, resolved against the captured
 * evidence. `card` and `revision` items are pinned to exactly one observation;
 * a `source` item could not be pinned and renders only beside its source in
 * Assessment details.
 */
export interface InvestigationCaseItem {
  /** Position in Diagnosis.evidence; ruled-out entries point here. */
  index: number;
  role: DiagnosisEvidenceRole;
  claim: string;
  /** What the agent says this result does not cover. */
  gap?: string;
  subject?: DiagnosisEvidenceSubject;
  source: InvestigationEvidenceSource;
  placement: InvestigationCasePlacement;
  groupId?: string;
  observation?: InvestigationEvidenceObservation;
}

export interface InvestigationCaseRuledOut {
  hypothesis: string;
  /** Always a card- or revision-placed item; unplaceable targets are not rendered. */
  item: InvestigationCaseItem;
}

export interface InvestigationCaseResolution {
  items: InvestigationCaseItem[];
  ruledOut: InvestigationCaseRuledOut[];
}

/**
 * One half of a Go↔TS contract: `Roles` in pkg/investigation/verdict.go and the
 * DiagnosisEvidenceRole union in api/diagnose.ts must list exactly these roles.
 * A role the parser accepts but this set omits is bound server-side and then
 * silently dropped here. Change all three together.
 */
export const EVIDENCE_ROLES: ReadonlySet<string> =
  new Set<DiagnosisEvidenceRole>([
    "cause",
    "symptom",
    "context",
    "benign",
    "demoted",
    "rules_out",
  ]);

export function investigationCaseObservationKey(
  observation: Pick<InvestigationEvidenceObservation, "source" | "revision">,
): string {
  return `${observation.source.id}#${observation.revision}`;
}

/**
 * Resolves the agent's case for one assessment. Refs are re-validated against
 * the run up to and including the assessment turn, exactly like root-cause
 * refs — a revised assessment may rest on a result read in an earlier turn,
 * and the observation it resolves to is that earlier read, never a later one.
 * An item whose ref does not resolve is dropped on its own. Placement follows
 * the observation the (ref, subject) pair names: exactly one match pins the
 * claim to that observation, anything else falls back to the source row.
 */
export function resolveInvestigationCase(
  projection: InvestigationEvidenceProjection,
  diagnosis:
    | { evidence?: DiagnosisEvidenceItem[]; ruledOut?: DiagnosisRuledOut[] }
    | null
    | undefined,
  assessmentTurnIndex: number,
): InvestigationCaseResolution {
  const evidence = diagnosis?.evidence ?? [];
  if (evidence.length === 0) return { items: [], ruledOut: [] };
  const targetPods = new Set(projection.targetPods);
  const byRef = new Map<string, InvestigationEvidenceSource[]>();
  for (const source of projection.evidenceRefSources) {
    if (source.turnIndex > assessmentTurnIndex || !source.evidenceRef) continue;
    const matches = byRef.get(source.evidenceRef) ?? [];
    matches.push(source);
    byRef.set(source.evidenceRef, matches);
  }
  const citableSourceIds = new Set(
    projection.citableSources
      .filter((source) => source.turnIndex <= assessmentTurnIndex)
      .map((source) => source.id),
  );
  const items: InvestigationCaseItem[] = [];
  const byIndex = new Map<number, InvestigationCaseItem>();
  evidence.forEach((entry, index) => {
    if (
      entry.status !== "linked" ||
      !entry.ref ||
      !isInvestigationEvidenceRef(entry.ref) ||
      !entry.role ||
      !EVIDENCE_ROLES.has(entry.role)
    ) {
      return;
    }
    const matches = byRef.get(entry.ref);
    if (matches?.length !== 1 || !citableSourceIds.has(matches[0].id)) return;
    const source = matches[0];
    const subject = validCaseSubject(entry.subject);
    // A subject the agent supplied but got wrong is not the same as one it
    // deliberately omitted. Omission asks Radar to place the note anywhere the
    // cited call produced; a malformed subject asked for something specific
    // that does not resolve, so the note stays beside its source rather than
    // landing on whichever observation happens to be the only one.
    const subjectUnusable = entry.subject !== undefined && !subject;
    const item: InvestigationCaseItem = {
      index,
      role: entry.role,
      claim: typeof entry.claim === "string" ? entry.claim.trim() : "",
      ...(typeof entry.gap === "string" && entry.gap.trim()
        ? { gap: entry.gap.trim() }
        : {}),
      ...(subject ? { subject } : {}),
      source,
      placement: "source",
    };
    const produced = projection.groups.flatMap((group) =>
      group.observations
        .filter((observation) => observation.source.id === source.id)
        .map((observation) => ({ group, observation })),
    );
    const candidates = subjectUnusable
      ? []
      : produced.filter(
          ({ group, observation }) =>
            !subject ||
            observationMatchesSubject(
              group,
              observation,
              subject,
              targetPods,
              produced.length === 1,
            ),
        );
    if (candidates.length === 1) {
      const { group, observation } = candidates[0];
      item.groupId = group.id;
      item.observation = observation;
      // The claim stays bound to the exact observation the agent cited. Only
      // the card's authoritative observation carries it on the card head; a
      // superseded read keeps its own revision row even when it displays the
      // same, because display equivalence ignores counts and times.
      item.placement = observation === group.latest ? "card" : "revision";
    }
    items.push(item);
    byIndex.set(index, item);
  });
  const ruledOut: InvestigationCaseRuledOut[] = [];
  const seenRuledOut = new Set<string>();
  for (const entry of diagnosis?.ruledOut ?? []) {
    if (
      typeof entry.hypothesis !== "string" ||
      !entry.hypothesis.trim() ||
      !Number.isInteger(entry.evidenceIndex)
    ) {
      continue;
    }
    const item = byIndex.get(entry.evidenceIndex);
    if (!item || item.placement === "source") continue;
    const hypothesis = entry.hypothesis.trim();
    const dedupeKey = `${entry.evidenceIndex}\u0000${hypothesis}`;
    if (seenRuledOut.has(dedupeKey)) continue;
    seenRuledOut.add(dedupeKey);
    ruledOut.push({ hypothesis, item });
  }
  return { items, ruledOut };
}

function validCaseSubject(
  value: DiagnosisEvidenceSubject | undefined,
): DiagnosisEvidenceSubject | undefined {
  if (!value || !nonEmptyString(value.kind)) return undefined;
  const optional = (field: unknown) =>
    field === undefined || typeof field === "string";
  if (
    !optional(value.name) ||
    !optional(value.group) ||
    !optional(value.namespace) ||
    !optional(value.container) ||
    !optional(value.observation) ||
    (value.stream !== undefined &&
      value.stream !== "current" &&
      value.stream !== "previous")
  ) {
    return undefined;
  }
  return value;
}

interface ObservationSubjectIdentity {
  kind: string;
  /** Empty string is a known core group; undefined means the producer did not say. */
  group?: string;
  /** Empty string is known cluster scope; undefined means the producer did not say. */
  namespace?: string;
  name: string;
  container?: string;
  stream?: "current" | "previous";
  /** A listing names a kind (and scope) but no single object. */
  listing?: boolean;
}

/**
 * What an observation is about, for placing an agent claim. Observations that
 * state no resource of their own (events, changes without a subject, receipts)
 * inherit the resource their producing call was asked about, so a claim can
 * name "the events of Deployment api" inside a diagnose bundle.
 *
 * A stated resource identity knows its API group and scope: a core resource
 * has group "" and a cluster-scoped one has namespace "". Only args-derived
 * identities leave those undefined, and only then do they act as wildcards.
 */
function observationSubjectIdentity(
  observation: InvestigationEvidenceObservation,
): ObservationSubjectIdentity | undefined {
  const { data } = observation;
  const stated = investigationEvidenceSubjectRef(data);
  if (stated) {
    // Producers that state a resource from its own object, or from the
    // investigation target, know the group exactly; a subject ref copied from
    // another producer's payload may not.
    const groupKnown =
      data.type === "resource" ||
      data.type === "issue" ||
      data.type === "logs" ||
      data.type === "crash" ||
      data.type === "startup" ||
      data.type === "helm" ||
      data.type === "permissions" ||
      data.type === "metrics";
    return {
      kind: stated.kind,
      group: stated.group ?? (groupKnown ? "" : undefined),
      namespace: stated.namespace ?? "",
      name: stated.name,
      ...(data.type === "logs"
        ? {
            container: data.container,
            stream: data.previous ? "previous" : "current",
          }
        : {}),
    };
  }
  if (data.type === "changes" && data.subject?.kind) {
    return {
      kind: data.subject.kind,
      namespace: data.subject.namespace,
      name: data.subject.name,
    };
  }
  const args = investigationSourceArgs(observation.source);
  // A listing whose call names no kind (list_namespaces) is still a listing
  // of the one kind its rows carry.
  // A ranking is a listing of what it ranked; a posture card is a listing of
  // the resources its findings are about.
  if (data.type === "ranking" || data.type === "posture") {
    const rows = data.type === "ranking" ? data.rows : data.findings;
    const kinds = new Set(rows.map((row) => row.kind));
    if (kinds.size !== 1) return undefined;
    return {
      kind: [...kinds][0],
      namespace: nonEmptyString(args?.namespace) ? args.namespace : undefined,
      name: "",
      listing: true,
    };
  }
  if (data.type === "inventory" && !nonEmptyString(args?.kind)) {
    const kinds = new Set(data.resources.map((resource) => resource.kind));
    if (kinds.size !== 1) return undefined;
    return {
      kind: [...kinds][0],
      namespace: nonEmptyString(args?.namespace) ? args.namespace : undefined,
      name: "",
      listing: true,
    };
  }
  if (!args || !nonEmptyString(args.kind)) return undefined;
  return {
    kind: args.kind,
    group: nonEmptyString(args.group) ? args.group : undefined,
    namespace: nonEmptyString(args.namespace) ? args.namespace : undefined,
    name: nonEmptyString(args.name) ? args.name : "",
    ...(nonEmptyString(args.name) ? {} : { listing: true }),
  };
}

// No CRD lives in a built-in API group: the core group under its three
// spellings, the four legacy unsuffixed groups, or any group under k8s.io.
const LEGACY_BUILT_IN_GROUPS = new Set([
  "",
  "core",
  "v1",
  "apps",
  "batch",
  "autoscaling",
  "policy",
]);
function isBuiltInGroup(group: string): boolean {
  return LEGACY_BUILT_IN_GROUPS.has(group) || group.endsWith(".k8s.io");
}

export { sameKind };

/**
 * Whether a listing row is the entry a citation names. A package row carries
 * a kind of Radar's own, so the agent names it by the kind it knows the
 * package as (the Flux HelmRelease, the chart); every other row is named by
 * its kind.
 */
export function listingRowNamesSubject(
  row: { kind: string; name: string },
  subject: { kind: string; name?: string },
): boolean {
  return (
    subject.name !== undefined &&
    row.name === subject.name &&
    (row.kind === "Package" || sameKind(row.kind, subject.kind))
  );
}

// The vocabulary the agent places with names evidence kinds a reader would
// distinguish (logs, events, changes, metrics, alerts, issue); everything a
// call returns about a resource is "resource" to it, whether Radar draws that
// as a resource card, a listing, a ranking, a posture card, a Helm release, a
// permissions check or a neighborhood. The kinds a diagnose bundle yields
// beside its resource (startup, crash, dns, network, receipts) stay out so
// "resource" still picks one observation of that bundle.
const RESOURCE_SHAPED: ReadonlySet<InvestigationEvidenceData["type"]> = new Set<
  InvestigationEvidenceData["type"]
>([
  "resource",
  "inventory",
  "ranking",
  "posture",
  "helm",
  "permissions",
  "topology",
  "relationships",
]);

/**
 * A discriminator the agent omits is a wildcard, and so is one the producer
 * did not state; every discriminator both sides supply must match. Uniqueness
 * of the match, not completeness of the subject, is what places a claim.
 *
 * The evidence word tells observations of one call apart, and a receipt is
 * not a kind of its own: it is what a call of any kind returned when it found
 * nothing (a metric search, a scan with nothing about the target). A call
 * whose only observation is a receipt is not held to the word; what the
 * subject names still has to match.
 */
function observationMatchesSubject(
  group: InvestigationEvidenceGroup,
  observation: InvestigationEvidenceObservation,
  subject: DiagnosisEvidenceSubject,
  targetPods: ReadonlySet<string>,
  sole: boolean,
): boolean {
  const soleReceipt = sole && observation.data.type === "receipt";
  if (subject.observation !== undefined && !soleReceipt) {
    // A diagnose bundle captures several vitals charts for one resource, so
    // "metrics" alone cannot name one; "metrics:<category>" picks the chart
    // whose identity ends in that category. An agent-run query is one chart,
    // so a qualifier on it carries no meaning.
    const [word, qualifier] = subject.observation.toLowerCase().split(":", 2);
    const kind = word === "issues" ? "issue" : word;
    if (
      kind !== observation.data.type &&
      !(kind === "resource" && RESOURCE_SHAPED.has(observation.data.type))
    )
      return false;
    if (
      qualifier !== undefined &&
      observation.data.type === "metrics" &&
      observation.data.origin === "diagnose" &&
      !group.identity.endsWith(`:${qualifier}`)
    ) {
      return false;
    }
  }
  // One rules result holds many rules and none states a resource; the rule's
  // name is the handle that tells them apart.
  if (observation.data.type === "alerts" && subject.name !== undefined)
    return observation.data.rule.name === subject.name;
  const identities = observationIdentities(observation, targetPods);
  // An observation that states no resource of its own (an agent-run query
  // whose selectors do not name the target exactly, a topology summary) can
  // only be named by its evidence kind; the ref and the uniqueness rule do
  // the rest.
  if (identities.length === 0) return subject.observation !== undefined;
  return identities.some((identity) =>
    identityMatchesSubject(identity, observation, subject, targetPods),
  );
}

/**
 * A log stream is identified by its pod, and also by the workload its
 * producing call was asked about: an agent naming "the Deployment's
 * container logs" means the stream a diagnose bundle read for that
 * Deployment, and uniqueness still decides whether that names one.
 */
function observationIdentities(
  observation: InvestigationEvidenceObservation,
  targetPods: ReadonlySet<string>,
): ObservationSubjectIdentity[] {
  const stated = observationSubjectIdentity(observation);
  const identities = stated ? [stated] : [];
  // A ranking is also each row it ranks and the workload each pod belongs
  // to; a posture card each resource its findings name and the workload that
  // owns it: a citation of the workload reaches its pods' rows and the
  // finding on its HPA, and a card of mixed kinds accepts no name it does
  // not hold.
  if (
    observation.data.type === "ranking" ||
    observation.data.type === "posture"
  ) {
    const rows =
      observation.data.type === "ranking"
        ? observation.data.rows.flatMap((row) =>
            row.owner ? [row, row.owner] : [row],
          )
        : observation.data.findings.flatMap((finding) =>
            finding.managedBy ? [finding, finding.managedBy] : [finding],
          );
    const seen = new Set<string>();
    for (const row of rows) {
      const key = `${row.group ?? ""}/${row.kind}/${row.namespace ?? ""}/${row.name}`;
      if (seen.has(key)) continue;
      seen.add(key);
      identities.push({
        kind: row.kind,
        group: "group" in row ? row.group : undefined,
        namespace: row.namespace ?? "",
        name: row.name,
      });
    }
  }
  // A chart about the target that covers exactly one Pod is also that Pod's
  // chart, and only for a Pod established as the target's own. An agent-run
  // query says which Pod in its selectors, and a workload label can make it
  // target-scoped while its pod matcher names a sibling. A diagnose bundle's
  // chart parses no selectors; its own call lists the pods it summed, so it
  // is a Pod's chart only when that list is the one Pod. A multi-pod
  // aggregate never stands in for one of its pods, and a later read of a
  // replacement Pod does not change what an earlier chart covered.
  if (
    observation.data.type === "metrics" &&
    observation.relevance === "target" &&
    stated
  ) {
    const { data } = observation;
    const pod =
      data.origin === "query"
        ? metricsSelectedPod(data.selectors ?? [])
        : data.pods === 1 &&
            data.partial !== true &&
            data.podNames?.length === 1
          ? data.podNames[0]
          : undefined;
    if (pod && targetPods.has(pod))
      identities.push({
        kind: "Pod",
        group: "",
        namespace: stated.namespace,
        name: pod,
      });
  }
  if (observation.data.type === "chaos") {
    const seen = new Set<string>();
    for (const exp of observation.data.chaos.experiments) {
      const refs = exp.scheduled_by ? [exp.ref, exp.scheduled_by] : [exp.ref];
      for (const ref of refs) {
        const group = ref.group ?? "chaos-mesh.org";
        const key = `${group}/${ref.kind}/${ref.namespace ?? ""}/${ref.name}`;
        if (seen.has(key)) continue;
        seen.add(key);
        identities.push({
          kind: ref.kind,
          group,
          namespace: ref.namespace ?? "",
          name: ref.name,
        });
      }
    }
  }
  if (observation.data.type === "logs" && stated) {
    const args = investigationSourceArgs(observation.source);
    if (args && nonEmptyString(args.kind) && nonEmptyString(args.name)) {
      identities.push({
        kind: args.kind,
        group: nonEmptyString(args.group) ? args.group : undefined,
        namespace: nonEmptyString(args.namespace) ? args.namespace : undefined,
        name: args.name,
        container: stated.container,
        stream: stated.stream,
      });
    }
  }
  return identities;
}

// Pod names are DNS subdomains (letters, digits, hyphens, dots), so a name
// is a whole word between characters that cannot be part of one; "api"
// inside "api-other" names another Pod.
function namesPod(text: string, name: string): boolean {
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`(^|[^A-Za-z0-9.-])${escaped}(?![A-Za-z0-9.-])`).test(text);
}

function identityMatchesSubject(
  identity: ObservationSubjectIdentity,
  observation: InvestigationEvidenceObservation,
  subject: DiagnosisEvidenceSubject,
  targetPods: ReadonlySet<string>,
): boolean {
  // "The events of namespace X" names a namespace-scoped read whose
  // observation inherits the resource its call was asked about; the agent
  // naming the namespace instead is not wrong, so a stated evidence kind plus
  // a matching namespace is enough for that shape.
  if (
    subject.observation !== undefined &&
    sameKind(subject.kind, "Namespace") &&
    identity.namespace !== undefined &&
    identity.namespace === subject.name
  )
    return true;
  // A workload read collects its pods' events, so "the events of Pod X" names
  // the events observation a diagnose bundle or workload call inherited from
  // the workload; the ref already fixes the call, uniqueness fixes the card.
  if (
    subject.observation !== undefined &&
    observation.data.type === "events" &&
    sameKind(subject.kind, "Pod") &&
    !sameKind(identity.kind, "Pod") &&
    (identity.namespace === undefined ||
      subject.namespace === undefined ||
      identity.namespace === subject.namespace) &&
    // The Pod has to be the target's own on events the target's read produced,
    // or named whole by an event: a Pod nothing here establishes is not this card.
    (subject.name === undefined ||
      (targetPods.has(subject.name) && observation.relevance !== "broader") ||
      observation.data.events.some((event) =>
        namesPod(event.message, subject.name!),
      ))
  )
    return true;
  // Naming an entry the listing holds is naming the listing, whatever kind
  // the listing itself goes by.
  const namesHeldEntry =
    identity.listing &&
    observation.data.type === "inventory" &&
    observation.data.resources.some((resource) =>
      listingRowNamesSubject(resource, subject),
    );
  if (!namesHeldEntry && !sameKind(identity.kind, subject.kind)) return false;
  // A subject with no name (a listing cited for what it does not contain) is
  // a wildcard that uniqueness still gates. A listing has no name of its own; the agent naming the entry it means
  // ("ConfigMap kube-root-ca.crt" in the ConfigMaps of a namespace) still
  // points at that listing, whether or not the listing holds the entry: an
  // absent entry is often the point, and the card says which it is.
  if (
    !identity.listing &&
    subject.name !== undefined &&
    identity.name !== subject.name
  )
    return false;
  // A built-in group on a core kind ("apps" on a Pod) is the agent
  // misremembering the API, not naming a different object: no CRD lives in a
  // built-in group, so nothing else could be meant. A vendor group on a core
  // kind (a Knative Service) still names a different object.
  if (
    subject.group !== undefined &&
    identity.group !== undefined &&
    subject.group.toLowerCase() !== identity.group.toLowerCase() &&
    !(identity.group === "" && isBuiltInGroup(subject.group.toLowerCase()))
  ) {
    return false;
  }
  // The object declaring a package lives where it lives, not in the
  // listing's scope; every other held entry is named in the scope it has.
  const namesDeclaredPackage =
    namesHeldEntry &&
    !sameKind(subject.kind, "Package") &&
    observation.data.type === "inventory" &&
    observation.data.resources.some(
      (resource) =>
        resource.kind === "Package" &&
        listingRowNamesSubject(resource, subject),
    );
  if (
    !namesDeclaredPackage &&
    subject.namespace !== undefined &&
    identity.namespace !== undefined &&
    subject.namespace !== identity.namespace
  ) {
    return false;
  }
  // Container and stream are log-stream dimensions. Without an observation
  // kind they say "a log stream"; with one stated for another kind (a
  // container-scoped metrics query, say) they are descriptive only.
  const streamDimensions =
    observation.data.type === "logs" || subject.observation === undefined;
  if (
    streamDimensions &&
    subject.container !== undefined &&
    identity.container !== subject.container
  )
    return false;
  if (
    streamDimensions &&
    subject.stream !== undefined &&
    identity.stream !== subject.stream
  )
    return false;
  return true;
}
