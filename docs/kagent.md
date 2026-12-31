# kagent workspace

Radar reads kagent 1.x (`api.kagent.dev`) configuration and, separately,
Substrate's runtime. The workspace connects configuration findings, their Agent consumers and the
revision new sessions run, with Substrate runtime evidence shown separately.

Clusters serving the older `kagent.dev` Agent API also get a kagent entry in
the Resources sidebar. Its only destination, **Upgrade required**, explains
that the workspace requires kagent 1.x. It does not offer legacy Agents,
MCP servers or Models destinations. Ordinary generic CRD browsing remains
available through Other kinds, with the existing read permissions.
The upgrade notice does not contribute an attention count or make other
Agent integrations' counts incomplete. When both Agent APIs are served,
the workspace uses `api.kagent.dev`.

## Screens and navigation

The Resources sidebar's **Agents** row contains a **kagent** section:
**Overview**, **Agents**, **MCP servers**, and **Models**. The
badge counts atomic configuration findings before folding (≥ over partial
reads); runtime crashes and pool capacity remain in Substrate's badge.

| Screen | Route | What it shows |
|---|---|---|
| Overview | `/kagent` | Agent totals and latest-change states, failing MCP servers and models with credential problems against their inventory totals when those totals are exact, separate Substrate session context, folded Needs attention groups, then the Agents table. Each finding names its object, Radar's reading, observed affected Agents and their effects, the first line of kagent's redacted message, and a next step. Longer messages have a disclosure. Unused broken dependencies follow findings with observed consumers in a folded, lower-priority section. |
| Agents | `/kagent/agents` | Description from the latest change’s root template (inline or read AgentTemplate), latest-change state, the 12-hex new-sessions revision, model and its reading, MCP declarations/failures, sessions/crashes or the unavailable tier, and namespace. |
| Agent page | `/kagent/agents/<namespace>/<name>?ctx=` | Its own and folded dependency callouts; At a glance verdicts linking to their details; Configuration of the latest change, explicitly qualified when blocked or unprocessed; About and folded kagent conditions. The compact configuration rows show model/credential, tools, subagents, Harness/worker-pool, Harness-model and egress chains, with provenance only for indirect references. Placement describes the prepared template, never a blocked edit's new declarations. Sessions and Revisions tables supplement Spec & status and the generic history/events. |
| MCP servers | `/kagent/mcpservers` | Controller discovery state, known offered tools, consumers, requested tools not offered, and namespace. Unknown discovery never reads as zero tools. |
| MCP server page | `/kagent/remotemcpservers/<namespace>/<name>?ctx=` | Problem callouts and At a glance verdicts, About with the redacted URL and header source coordinates, Used by with each Agent's tools and latest-change state, then folded conditions. The offered-tools disclosure lists names and has a filter for more than 20 tools. |
| Models | `/kagent/models` | Resolution or credential failure, provider/model, Secret/key coordinates, consumers and roles, namespace, then ModelProviderConfigs (status not reported in kagent 1.0.1). |
| Model page | `/kagent/modelconfigs/<namespace>/<name>?ctx=` | Problem callouts and At a glance verdicts, About with provider/model and namespace, Used by with roles and effects, then folded conditions. Credential coordinates never include values. |

The namespace picker narrows inventory and findings, while reference and consumer
evidence may come from outside that selection. Every object page pins `ctx`:
a changed context cannot silently open a namesake. The three main kinds open
their own pages; other declared objects open in the ordinary drawer. The drawer
also leads with the workspace summary. The Agent page’s **Spec & status** contains its declared
spec and conditions; the drawer retains the full renderer and individual
get-authorized dependency reads, including against older Radars. Get-only access remains
useful when the workspace's list reads cannot compose a chain.

Below 1280px tables move secondary facts beneath the name or the fact they
qualify rather than clipping columns. The Agents, MCP servers and Models lists
search the inventory already read, and All and Problems count the matching rows.
Loading, not-installed, partial, denied
and failed reads remain distinct. Denied dependencies name the missing list or
get grant. `kagentWorkspace` advertises the workspace, runtime summary and `kagent=sessions` filter.
`kagentAttribution` advertises per-Agent sessions and the original attribution filters.
Older Radars keep the generic Agents destination, tables and drawer.

The Overview’s session and crash counts open the attributed sessions in
**Agent Substrate → Actors**. The separate **All kagent sessions** link includes
unattributed kagent-shaped actors and excludes standalone sandboxes. Both carry
the selected namespaces into a removable Atespaces filter. Clearing that
filter preserves the tab’s namespace selection. Substrate’s Actors entry is
highlighted on both lists.

The Agent Sessions tab pages attributed actors and retains unattributed hints
without adding them to counts. **List its sessions in Agent Substrate →** opens
Actors filtered to that Agent. A session opens its Substrate actor page with an
**Agent: <name>** return link. Recover through kagent, never by moving or reverting
its actor directly. Revisions distinguish desired, new-sessions, earlier and
ambiguous/unprovable attribution; template creation and golden-snapshot state are
labelled as Substrate facts, with no invented preparation age. A template named
for exactly one readable Agent can count as its earlier revision if Substrate
created the template or a session actor on it at least two seconds after the
Agent’s creation timestamp. The template name must also pass the prefix rule
described in [Which Agent a session belongs to](substrate.md#which-agent-a-session-belongs-to).
A checkpoint forked after its Agent is deleted and recreated under the same name
starts a new actor on the original revision, which can count toward the replacement
([kagent’s checkpoint fork](https://github.com/kagent-dev/kagent/blob/v1.0.1/go/core/internal/service/checkpoint/service.go#L332-L383)).

Spec & status and the projected chains redact credential literals. The YAML
view shows the object as stored to whoever may read it, under the exact-kind
read policy for ModelConfigs, RemoteMCPServers, Harnesses and SandboxTemplates.
**Conversation outcomes: not visible to Radar.** No Prometheus outcome panel is
included here.

## Three evidence layers

| Layer | Source | Meaning and limits |
|---|---|---|
| Latest change | Agent conditions, current `spec`, `status.desiredRevision` | Prepared, preparing, blocked, failed, not ready, not processed, not reported or deleting. Compilation can clear desiredRevision; an empty digest does not imply there was never a good revision. References describe this change, including when it is blocked. |
| What new sessions run | `status.latestSuccessfulRevision` | The revision new sessions start on. A blocked edit can leave a previous good revision serving. Its old configuration is not reconstructed from today's Harness or AgentTemplate. There is no promotion timestamp; template creation time is not preparation time. |
| Runtime | Substrate actors, templates and workers | Session actors by state, their pinned revisions, crash messages and worker bookings. A suspended actor can follow a failed model call. Conversation outcomes are not visible to Radar. |

`pkg/kagent` owns configuration readings, declared reference resolution, impact,
folding and counts. `pkg/substrate.KagentIndex` owns runtime attribution, including
earlier revisions and unattributed hints; see [substrate.md](substrate.md#which-agent-a-session-belongs-to).

## Configuration API

`GET /api/kagent/workspace?namespaces=team-a,team-b` is advertised by
`kagentWorkspace`. The single-namespace `namespace` spelling also works.

The response has `context`, `installed`, `namespaces`, optional
`forcedNamespace`, `coverage`, `referenceCoverage`, `agents`, `models`,
`mcpServers`, `modelProviders`, atomic `findings`, folded `groups` and `counts`.
Coverage keys are `agents`, `agentTemplates`, `harnesses`, `models`, `mcpServers`,
`egressPolicies`, `modelProviders` and `sandboxTemplates`.

Every kind is listed as the caller through `readWorkspaceKind`; coverage uses
`full`, `partial`, `denied`, `notInstalled`, `syncing`, `uncached` and `error`.
`coverage` describes the selected inventory. `referenceCoverage` describes the
broader read used for references and consumers: the namespace picker narrows
lists, findings and their counts, while references and observed consumers may
lie outside it, within the caller's RBAC and Radar's `--namespace-scope` pin.
Pending CRD discovery returns 503 `kind_sync_pending`. A connection switch
discards the whole answer with 503. Composition refuses an inventory above 10,000
distinct objects with 503.

| Value | Source | Unknown / partial / denied |
|---|---|---|
| Agent reading and latest change | Agent conditions and observed generation | Old status is not current success. A latest change without a reported condition stays not reported. |
| New sessions revision | Agent `status.latestSuccessfulRevision` | Omitted when no revision was prepared; no preparation age is invented. |
| Model / MCP summary | Current template, recursively resolved subagents, Harness | An unread intermediate marks `incomplete`; traversal stops at 32 templates or depth 4 and detects cycles. These declarations do not reconstruct a previous prepared revision. |
| Reference | Declared coordinate and caller's per-kind list | `present` with a reading where the kind reports status; `absent` only when fully read in that namespace; otherwise `unread` with the coverage state or `outside_namespace_pin` reason. A readable sharing policy can produce `notPermitted`. Namespace-label selectors stay `policyUnknown` if namespace metadata cannot be read. |
| Credential and prompt references | Spec coordinates | Names and keys only. Secrets and ConfigMaps are never read. Their missing status comes from kagent's own conditions. |
| Tools offered | RemoteMCPServer's successful controller discovery | `toolsOfferedKnown:false` when discovery failed, was disabled, or is unreported; an empty list then is not zero tools. Asked-for tools are compared only with known offered tools. |
| Used by | Distinct Agents' current declared reference paths | Capped at 500 displayed Agents with an uncapped total. Partial inventory or traversal yields a lower bound. `none` means no Agent uses it within the read scope; `noneSeen` means no Agent consumers seen in a partial read. |
| Model provider | ModelConfig provider/model fields; ModelProviderConfig type | No ModelConfig-to-ModelProviderConfig relationship is inferred. kagent 1.0.1 reports no ModelProviderConfig status. |

Template models and MCP servers default to their declaring template's namespace;
only RemoteMCPServer references in `api.kagent.dev` enter the MCP inventory and impact.
Harness summarizer and embedding models default to the Harness namespace. A
summarizer without its own model falls back to the Agent model. A WorkerPool
reference is absent only where the caller can list WorkerPools and Radar read
its namespace in full. The Agent row uses Kubernetes readiness from the
Substrate workspace when the API is disconnected. Secret and ConfigMap
references are coordinates (`declared`).
RemoteMCPServer headers expose their name and source coordinate or `inline:true`,
never a literal value. URLs and quoted condition messages use `pkg/kagent`'s
credential redaction; no default headers, environment or secretHash is projected.

## Findings, effects and counts

An atomic finding has a stable object coordinate and reason, severity, message,
action, optional cause and optional `affects`. The next step stays in `action`.
An affected Agent is counted once across paths and roles:

- `blocked`: that Agent's own finding matches a bounded recognizer of kagent's
  literal compiler/runtime message forms naming this dependency. It is the
  **first reported cause**; fixing it may reveal another.
- `mayRunWithoutTools`: a failing RemoteMCPServer is bound by an Agent whose
  latest change is prepared. kagent's controller cannot discover its tools;
  sessions may run without them. Runtime discovery is separate and unobserved.
- `usesIt`: the Agent declares the dependency; no stronger effect is observed.

A sharing-policy finding affects only Agents with a refused reference. **Used by** lists all observed declarations.

Folding is presentation over the findings this caller receives, after the
namespace filter. A matched Agent finding folds under its dependency finding;
when that row is denied or outside the view it stays separate. Independent Agent
findings (such as egress grants) stay separate. ModelConfigs reporting the same
missing API-key Secret group by that Secret coordinate. A group keeps its worst
severity, including a critical Agent that cannot start any session.

`counts.findings` and `counts.critical` count atomic findings before folding.
`counts.groups` counts displayed groups, with `incomplete` rather than a
mathematical lower bound: more evidence can merge groups. `agentsAffected` counts
distinct Agents in the selected view, without the 500-link presentation cap;
dependency details retain observed consumers outside that selection. Counts carry
`lowerBound:true` when their supporting inventory or traversal is incomplete.
Runtime crashes and pool capacity are not added to this configuration badge;
Substrate already counts them.

For an Agent’s related Issues, REST and MCP look up declared ModelConfigs and RemoteMCPServers in other namespaces by coordinate in the current cache. The caller must be able to read the dependency and the declaration path, within the namespace pin.

Issues and MCP Issues keep each object's independent Issue, never workspace
folding. A multi-object enrichment adds positively observed Agents through
uncapped `AffectedRefs` and capped diagnostic links. It checks exact inventory
reads before composing paths and retains them in `RequiredReads`. If impact
cannot be read, the original dependency Issue, action and onset remain. A shared
memo projected to a caller missing any retained impact read conservatively drops
that Issue's entire optional impact; it does not hide the underlying Issue or
match it through withheld Agent membership. Fresh per-caller composition can
retain the readable subset. The existing related-reference redactor also removes unreadable Agent links and
their counts.

Shared vectors in `pkg/kagent/testdata/impact.json` cover blocked edits with a
previous revision (including an empty desiredRevision), shared missing Secrets,
independent findings, sharing refusal, Harness namespace defaulting, missing
subagents, MCP discovery failures, unavailable requested tools, unread models and
cycles.

## Runtime summary and Sessions filter

`GET /api/substrate/kagent/summary?namespaces=team-a` is advertised by
`kagentWorkspace`, alongside the `GET /api/substrate/actors?kagent=sessions`
filter. Older `agentSession`, `sandbox` and `unattributed` values keep their
semantics under `kagentAttribution`.

The summary uses exactly the per-Agent sessions endpoint's Substrate API-tier
gate plus the caller's Agents list. It returns `apiTier`, `coverage` (actors,
templates, workers, atespaces), `rows`, `total`, `lowerBound`, `limit`
and `offset`. Rows are sorted by namespace/name. The default and maximum page
size is 1,000; the snapshot is bounded at 50,000 actors and 10,000 of each other
Substrate kind. No per-Agent fan-out or log reads run at list time.

Each row carries the existing `KagentAgentSessions` shape (`agent`, `revisions`,
`sessions` by state, `onEarlierRevisions`, `complete`, `needAttention`, first five
`attention` rows, `hintedEarlierRevisions`, `hintShared`) plus `crashed`,
`onNewSessionsRevision`, `onOtherRevisions` and `placement`. Crash explanations
come only from recorded actor crash messages. Revision counts exclude hints.
`onOtherRevisions` includes attributed earlier revisions and a distinct desired
revision; `onEarlierRevisions` keeps the attribution contract's narrower meaning.

A row’s `complete:false` means its counts are lower bounds. The summary’s overall `lowerBound` also covers requested namespaces excluded by Radar’s namespace gate. A failed namespace access check returns 503. Entirely unread
actors return 503 rather than a fabricated zero. Coverage and `apiTier` timestamps
explain the snapshot's age and refresh failures separately from the fresh
Kubernetes Agent read. When neither a template nor its sessions provide the
creation-time evidence, those earlier-revision hints stay out of the counts.

`placement` uses the **latest successful revision's actual Substrate template**
and active workers' unbooked resources through `HasRoomFor`. It returns `unknown`,
`mayFit`, `noActiveWorkers`, `full` or `noRoom`, the template coordinate, matching
observed pools and completeness. `mayFit` never promises capacity for N sessions:
runtime memory overhead, snapshot and runtime compatibility can still prevent
placement. A negative verdict requires a complete worker read. Missing prepared
templates and no prepared revision read as unknown. A partial worker read can
return `mayFit` with `complete:false` when an observed worker has room; without
that positive evidence it returns `unknown`.

The Sessions filter includes attributed Agent sessions and unattributed
kagent-shaped actors, excluding standalone sandboxes. In `kagent=sessions`
and `kagent=agentSession` queries, `namespace` / `namespaces` narrow the actor's
**atespace** before counts and paging. An explicit `atespace` intersects that
selection. The process namespace pin also applies. `agent=ns/name` requires
proven attribution and defaults `atespace` to the Agent’s namespace, so the filtered
list and the per-Agent summary can both fall back to the direct atespace read.

## Run modes

| Mode | Configuration workspace | Runtime summary / Sessions |
|---|---|---|
| Local, auth off | Lists with the kubeconfig identity; redacted projection | Private listener only, using the saved Substrate connection |
| In-cluster with auth | Every kind listed as the signed-in caller; exact-kind ModelConfig, RemoteMCPServer, Harness and SandboxTemplate access | Caller mints `ate-system/ate-client` with their own impersonated access; no Radar-ServiceAccount mint |
| Radar Hub | Same caller gates through the cluster proxy; the frontend checks `kagentWorkspace` and `kagentAttribution` for the routes and filters each advertises | Same signed-in API-tier gate; unsupported endpoints/filters require a newer Radar |
| Shared without auth | Anyone reaching Radar sees the redacted configuration its Kubernetes identity can list; no host access, Secret/ConfigMap reads or Substrate dial | 403 `sharedRadar`, exactly as the existing API-tier routes |

The generic drawer reads the template and Harness through ordinary resource GETs as the caller. Radar Hub’s UI gets status from the resource itself, including against older Radars. Exact-kind authorization is enforced by the server. On Radars that predate the exact-kind policy, the UI still redacts literals in its rendered views.

`rbac.crdGroups.kagent`, on by default like the other agent runtimes, grants `get/list/watch` on Agents, AgentTemplates, ModelProviderConfigs and EgressPolicies; RemoteMCPServers, ModelConfigs, Harnesses and SandboxTemplates come with the Secrets grant (`rbac.secrets`, `rbac.helm`, authentication or cloud mode), as MetalLB BGPPeers do. Without the grant, the drawer still shows declared references and says which ones it could not read. Issues for uncollected kinds are unavailable. Radar Cloud's caller baseline grants Agents, AgentTemplates, EgressPolicies and ModelProviderConfigs and withholds the rest ([cloud-rbac-baseline.md](cloud-rbac-baseline.md)).

The API middleware refuses browser cross-site reads in every mode. No write,
controller mutation, connection change or cluster fixture is required by either
endpoint. The existing chart's credential-sensitive collection split is retained.

## Status rules and Issues

One reading per kind in `pkg/kagent` serves Issues and AI summaries; k8s-ui's `resource-utils-kagent.ts` mirrors it for the table's status column, its filters, the drawer header and the generic renderer, and `pkg/kagent/testdata/status.json` pins both. Every check matches the exact `api.kagent.dev` group: Elastic's `Agent` (`agent.k8s.elastic.co`) and Agent Sandbox's `SandboxTemplate` (`extensions.agents.x-k8s.io`) keep their own handling.

**Agent and SandboxTemplate.** kagent marks every condition after a failed stage `Blocked` (`ResolvedRefs` → `Compatible` → `Ready`), so Radar reads the stage that failed:

| Facts | Radar says | Issue |
|---|---|---|
| `deletionTimestamp` set | Deleting | None (a stuck finalizer is the generic stuck-deletion finding) |
| No `Ready` condition | Not reported | Warning `NotReported` 30 minutes after creation |
| Status written for an older generation | Updating: "Status not yet updated for the latest change", with what it last said | None; a failure it last reported stays an Issue, as a warning qualified with the generations, since a spec edit is not a recovery |
| `Ready=True` | Ready (to start sessions / sandboxes) | None |
| `Ready=False`, `ActorTemplatePending` (a SandboxTemplate's `Preparing` too) | Preparing revision X; with a prior revision, "new sessions still start on revision Y", else "no session can start until it is ready" | None, and no duration claimed: Kubernetes keeps Ready's transition time across a reason change, so an Agent blocked for an hour and then fixed would otherwise read "preparing for 1h" |
| `Ready=False`, `ActorTemplateRetrying`: a golden build failed and kagent retries it | Retrying a failed build of revision X (orange) | Warning at once |
| `ResolvedRefs=False` (`ReferenceResolutionFailed`, `WorkerPoolNotFound`, `InvalidKind`); `Ready` then reads `Blocked`, "blocked by ResolvedRefs" | "Latest change blocked: " and kagent's message naming the reference; "new sessions still start on revision Y" when `latestSuccessfulRevision` is set, else "no session can start". kagent clears `desiredRevision` and `workloadImage` on a blocked edit and keeps `latestSuccessfulRevision`; existing and new sessions run on it (observed on 1.0.1), so the reading depends on that field alone | Warning with a prior revision, critical without; the next step names the missing object when kagent's message does ("Create ModelConfig agents/gpt-4o or point the agent at an existing one") |
| `Compatible=False`, or `Ready=False` with `ActorTemplateRejected`, `ActorTemplateConflict` or `RuntimePreparationFailed` | Failed: kagent's message, then "new sessions still start on revision Y" or "no session can start" | As for Blocked: warning with a prior revision (kagent retries `RuntimePreparationFailed`, and a broken edit leaves new sessions on the last good revision), critical without |
| SandboxTemplate `WorkerPoolNotFound` | Blocked: WorkerPool ns/name not found. For an edited template (`metadata.generation > 1`), the latest change is blocked and an earlier prepared revision may still serve new sandboxes | Critical on generation 1, warning after edits |
| SandboxTemplate `PreparationFailed` | Failed: kagent's message, with the same qualification for an edited template. kagent retains its last successful revision, but the Kubernetes status names no revision | Critical on generation 1, warning after edits |
| Any other `Ready=False` reason | The reason (orange) | Warning |
| `EgressPoliciesApplied=False` (`EgressPolicyNotFound`, `InvalidEgressPolicy`, `EgressGrantConflict`) | Egress not applied: kagent's message, which names the policy. On a Ready object the badge says so | Warning, its own Issue beside any other: kagent reports grants apart from readiness and the runtime runs without them |

Each Issue's `message` is the cause, in kagent's words; its one next step is in `action`. Issues use Radar's own reasons (`pkg/kagent.Reason*`), titled by what they mean for sessions ("No session can start", "Latest change blocked", "Latest change failed", "API key Secret or key missing", "Tool discovery failed", "Egress grants not applied"…), in the `agent_configuration` category (Configuration); kagent's own reason stays on the condition. The generic Ready-condition walk leaves these five kinds to these rules, so one problem is one Issue and a Preparing agent inside its window raises none. The drawer, REST and MCP keep every condition as kagent wrote it.

**ModelConfig, ModelProviderConfig, RemoteMCPServer.** Their Issues are warnings: an Agent that uses a broken one reports its own blocked reference, with the severity its sessions warrant.

- ModelConfig: Accepted (healthy) when both conditions are True. The workspace labels this “References resolved”. Provider authentication is untested. The reading is Rejected for `Accepted=False` (for example `ModelConfigMissing`) and Blocked for `ResolvedRefs=False` (`APIKeySecretNotFound`, `APIKeySecretKeyNotFound` and the other Secret and ConfigMap reasons). The next step names the Secret and identifies a missing key when applicable.
- ModelProviderConfig: Ready, or the `Ready=False` reason, should a controller write it; kagent 1.0.1 leaves `status` empty (observed), which reads **No status**: "kagent doesn't report status for this kind".
- RemoteMCPServer: its only condition is `Accepted`. Ready with "Discovered N tools"; **Discovery off** (neutral, not a failure) for `DiscoveryDisabled`, set by the `kagent.dev/discovery` label or `actorJwt`, when each runtime discovers tools itself; Discovery failed for `DiscoveryFailed` (unreachable or not an MCP server, observed) and `InvalidDiscovery` (in the source). An Agent that binds a server whose discovery failed, or a tool name the server doesn't offer, still reads Ready (observed on 1.0.1). That status is the controller's discovery; each agent runtime discovers tools again on every invocation and omits a server's tools when its own attempt fails (`failed to discover MCP tools; omitting toolset for this invocation` in its log), which Radar can't see. The server's Issue says so, and the Agent's drawer shows each bound server's status (below); Radar raises no Issue on the Agent for it.

## Agent drawer (generic view)

The reading with kagent's words leads. Then the revisions: which one new sessions start on (`latestSuccessfulRevision`, 12-hex, full value on hover) and the latest change (`desiredRevision`, absent while kagent can't compile it), the workload image, kagent's warnings (first 10), and **Conversation outcomes: not visible to Radar**: Ready means kagent can start sessions, not that conversations succeed. If kagent's controller could not discover a bound RemoteMCPServer's tools, a banner says since when, and that the runtime omits a server's tools when its own discovery fails. When the drawer shows the Agent's Issues, the reading's banner is left to the Issue card, and the Reading row shows only for a Ready agent. Then the dependencies the current spec declares, each a link: the template (inline or the AgentTemplate), its model, the Harness with its type, WorkerPool (`ate.dev`), image override, summarizer and memory models, egress policies, MCP servers with each one's own status, their selected tools (and any kagent's controller didn't discover) and whether approval is required, subagents and skills; lists stop at 8 with "+N more". The drawer reads the AgentTemplate, the Harness, the ModelConfigs they name (each with its status badge; a missing one is named, not linked) and up to 8 RemoteMCPServers as the caller, through the ordinary resource GET, and a row it couldn't read says so (not read, not found, or not readable) rather than showing nothing. A reference to another group's kind is shown with its group and not linked. These rows say what is declared, not that each object exists: kagent's status names what it couldn't resolve. The renderer takes a `sessions` slot, filled by the host with the existing per-Agent session summary. The Agent workspace page’s **Spec & status** tab uses the `specOnly` view. It shows the template, Harness and egress names, inline template and conditions. The full declaration renderer and Sessions summary stay in the generic drawer, which also serves older Radars. Code: `packages/k8s-ui/src/components/resources/renderers/KagentAgentRenderer.tsx`, host wrapper `web/src/components/kagent/`.

## Credentials and redaction

Credential audit of the eight kinds’ Go types in kagent v1.0.1 and main.

| Kind | Where a credential can sit as a literal | Read policy |
|---|---|---|
| RemoteMCPServer | `spec.headersFrom[].value` (request headers; `valueFrom` names a Secret or ConfigMap instead); `spec.url` (no pattern: user info or a query token); discovery errors quoted in `status.conditions[].message` | Exact kind access |
| ModelConfig | `spec.defaultHeaders` values; `spec.azureOpenAI.azureAdToken` (v1.0.1 only); the provider URLs `spec.{openAI,anthropic,mistral,gemini}.baseUrl`, `azureOpenAI.azureEndpoint`, `ollama.host` (may be scheme-less), `sapAICore.{baseUrl,authUrl}`, `foundry.endpoint`. API keys are Secret references (`apiKeySecret`). `status.secretHash` is an unsalted SHA-256 of the referenced Secrets' bytes, which confirms a guessed key | Exact kind access |
| Harness | `spec.env[].value`: literal runtime environment, which kagent has no Secret reference for yet; `spec.workload.{command,args}`; `spec.substrate.snapshotPolicy.location` | Exact kind access |
| SandboxTemplate | `spec.env[].value`, as Harness; `spec.substrate.snapshotPolicy.location` | Exact kind access |
| AgentTemplate (and an Agent's inline template) | Skill and plugin sources' `git.url` and `bucket.s3.endpoint` (user info, a presigned query); free text in `systemPrompt` and descriptions | Namespace visibility |
| ModelProviderConfig | None by field: credentials are Secret references and `spec.endpoint`'s pattern forbids user info and a query | Namespace visibility |
| EgressPolicy | None by field: `authentication.secretKeyRef` names a Secret; `prefix` is meant for `Bearer ` | Namespace visibility |
| Agent | None beyond its inline template | Namespace visibility |

RemoteMCPServers, ModelConfigs, Harnesses and SandboxTemplates in `api.kagent.dev` use the exact-kind read policy (`internal/k8s/kagent_credentials.go`). With authentication on, lists, details, counts, search, AI context, MCP and Issues need the caller's own `list` or `get` permission on the kind in the namespace. Topology omits these kinds because its frames are authorized by namespace. Agent Sandbox's `extensions.agents.x-k8s.io` SandboxTemplate keeps namespace visibility.

Redaction is structural, not by key name, and runs before the generic pass in backend redaction (`pkg/redaction/redact_kagent.go`) and in the generic drawer (`redactKagentLiterals` in k8s-ui): literal header, token and environment values are blanked ("Set inline (not shown)" in the drawer); the URL fields above lose their user info, query and fragment; any other URL in spec or status text, condition messages and kagent's warnings included, loses its user info and the entire query and fragment, including values under parameter names such as `code`; the user info is also blanked in a scheme-less `user:password@host` (an Ollama host can be written so; an e-mail address or image digest is left alone); a Harness's (or SandboxTemplate's) workload command and args are redacted element by element, without parsing shell text: an element that mentions a credential (token, secret, password, api key, authorization, bearer, cookie, private or access key) or holds a URL with user info reads "[redacted: may hold a credential]", so does the element after a bare credential flag (`--token x`), and any other element keeps its text with its URLs' user info and query removed. A `sh -c` payload is one element, so a nested or chained command is covered without parsing it; a harmless `--key-file=/x` is over-redacted, which is accepted since the YAML still shows it; curated URL cells and server-provided printer-column cells use the same rule; `status.secretHash` and the last-applied annotation are dropped. Names, Secret references and digests stay. The URL and argument rules live in `pkg/kagent/redact.go`, mirrored in k8s-ui, and `pkg/kagent/testdata/redaction.json` pins both. Issues and AI summaries quote condition messages with the same URL rule. This is presentation: the YAML tab shows the object to whoever may read it.
