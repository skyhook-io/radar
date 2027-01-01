# @skyhook-io/k8s-ui

Shared, source-distributed Kubernetes UI components used by Radar.

## Sveltos resource details

A fleet host can pass delivered workload health as the third argument to
`normalizeSveltosProfile`. It sets `GitOpsRow.workloadHealth` (status, cluster and
workload counts, optional worst workload with its destination href) and the
Health filter value. Omit it for single-cluster lists.

Pass `ResourceWithRelationships.sveltos` through the optional `sveltos` prop on
`WorkloadView` or `ResourceRendererDispatch` and as the third argument to
`getResourceStatus` for Sveltos profile, summary and registration details.
Without it these kinds use the generic view. Set and ClusterSet read the object directly.

## Workload rightsizing

`components/rightsizing/RightsizingEvidence` renders per-container measurements, request guidance, and the evidence behind each recommendation. `components/rightsizing/DatadogRightsizingEvidence` adds the lookback and current replica count. Both consume the response types in `types/rightsizing`. The host owns data fetching, authorization, and error states.

`components/rightsizing/RightsizingResultsTable` displays container rows from
`workloadResultRows` in `components/rightsizing/results-model`. Pass the cluster
identity and optional evaluation timestamp for fleet results. Each row identifies the metrics source and its observation coverage. Both sources
use the shared sizing decision. Current Datadog rows always include it, while
older Prometheus agents can return evidence from an earlier policy.


## Toast updates

`useToast().showToast(message, { id })` updates an existing toast with that ID
in place and restarts its dismiss timer. Omit `id` for independent toasts.
Set `duration: 0` to keep a progress toast visible until its result replaces it;
omit `duration` on the result to use the normal dismiss time.

## Local terminal metadata

`LocalTerminalTab` accepts optional `onSessionInfo` and `toolbarExtra` props.
`onSessionInfo` reports the server's `session` frame (`context` and
`kubeconfigIsolated`), and receives `null` when a connection attempt starts.
This describes the supplied kubeconfig, not a shell's live command target.
`toolbarExtra` lets the host render that information in the terminal toolbar.
Hosts can update a dock tab's label and optional full-name tooltip with
`useDock().setTabTitle(id, title, titleTooltip)`.
The optional `DockTab.localTerminalContext` field lets a host retain the full
context selected when a local terminal was requested. An empty string records
no active context; an omitted field records no intent. The shared terminal and
open hook do not interpret it; Radar's host wrapper checks it on open/reconnect.
`canConnect` is a predicate evaluated during rendering to disable Reconnect/Retry,
and before an attempt to preserve the existing terminal when refused.
`onConnectionError` lets a host refresh connection state after a failed WebSocket
handshake.

`initialCommand` is sent once per mounted terminal. Reconnect does not repeat a
command that was already sent; if the connection closes before delivery, the
command remains pending for the next connection.

## YAML editor bundling

`YamlEditor` and `YamlDiffEditor` bundle Monaco, its editor worker, and the YAML language worker into the consuming application. They make no runtime CDN or internet requests, so they work in air-gapped environments.

Consumers must use a bundler that supports module workers created with `new Worker(new URL(..., import.meta.url), { type: 'module' })`. The source package is compatible with Vite and webpack 5. Monaco and `monaco-yaml` are intentionally pinned as a compatible pair because their worker-factory APIs must move together. The package declares that exact Monaco version as a peer so the host and YAML runtime share one Monaco instance.

The YAML language worker comes from `monaco-yaml`, which imports Monaco's worker entry as `monaco-editor/esm/vs/editor/editor.worker.js`. Monaco's `exports` map does not serve that path, so the host bundler must alias it to the path Monaco does export. In Vite:

```ts
resolve: {
  alias: {
    'monaco-editor/esm/vs/editor/editor.worker.js': 'monaco-editor/editor/editor.worker.js',
  },
},
```

webpack 5 hosts need the same mapping in `resolve.alias`. Without it the build fails to resolve the worker import.

## Resource read coverage

`ResourceReadCoverage` describes the scope an answer covers (and `narrowedBy`, when the caller's access, Radar's pin or what Radar collects narrowed it), what Radar read of it, and coded gaps naming what it did not read and why. `READ_ACTIONS` / `readActionFor` say what resolves each code. `ResourceCoverage` additionally permits `unknown` in UI adapters for older Radar instances. It does not describe object freshness or count truncation.

Pass list coverage through `ResourceQueryResult.coverage`, and per-kind count coverage through `ResourcesView.resourceCoverage` / `ResourcesSidebar.resourceCoverage`. Counts stay useful for sizing; a partial count displays as a lower bound and a partial zero does not hide a kind as empty; a category total is a lower bound when any of its kinds is partial or narrowed by what Radar collects. A complete list whose scope Radar's collection narrowed (`narrowedBy: ["namespace_collection"]`) gets a neutral note naming the collected namespaces. Unknown or absent coverage keeps the presentation that predates coverage. Both components also take `onlyProtectedSecretsUnread` from `/api/resource-counts`: when it is true and Radar's own namespace is the only gap in Secret, the Secret count isn't shown as a lower bound, nor is its category's total unless another kind there wasn't fully counted. A zero still keeps Secret listed. Partial list notices name the affected namespaces when the gap names at most three; larger or unnamed sets keep the compact wording. Loaded list counts retain their coverage when cached. `GitOpsTableView` accepts an aggregate `coverageStatus`; hosts must combine coverage across every cluster/source contributing to the view, and a host that passes no `coverageStatus` gets the unqualified view. Keep source-specific metadata in the host rather than repeating it on every row.

## Resource kind views and certainty

`ResourcesView.renderKindView(kind)` optionally replaces a kind's table while
keeping the sidebar and resource drawer. Return `null` or `false` to use the table. Hosts
own data fetching; row/search/bulk shortcuts and column preferences are inactive
while a replacement is shown. Sidebar kind navigation remains available.

`CertaintyGlyph` displays `=`, `≥`, `≤` or `?` for an exact, lower-bound,
upper-bound or unknown value, with an accessible label and optional evidence
tooltip. `certaintyGlyph` and `certaintyValueLabel` expose the same vocabulary.

## Optional flow controls

`CreateResourceDialog` defaults to Apply. Guided flows can set `initialMode="create"` and `lockMode` to require creation, and use `onBack(draftYaml)` to retain edits when returning to setup. Cancel closes the dialog. After a successful write, `onCreated(result, submittedYaml)` receives the first result and the exact submitted manifest; dry runs do not invoke it. `result.uid`, when supplied by Radar, identifies the persisted object. Partial creates name the objects already created. Unlocked flows switch to Apply for review when preview is available; direct creation keeps Create selected so a retry cannot silently update existing objects.

`getSkeletonYaml(kind, group, { version, namespaced, namespace })` returns the starter manifest for a Create editor. Pass `version` and `namespaced` from API discovery. A kind without a starter, or served at another version than its starter's, gets a bare manifest with `spec: <spec>`, plus `<group>` or `<version>` where those are neither passed nor built in. With `rejectPlaceholders`, `CreateResourceDialog` does not submit while a `<placeholder>` from `initialYaml` is still in the manifest. An imported file is not checked. It switches a dialog opened with `initialMode="create"` to Apply, and says so, unless the user picked a mode or `lockMode` is set.

`useOpenTerminal` accepts `shell` (one executable name, without arguments), `title`, and `sessionNote`. Dock hosts must forward these fields to their terminal renderer; Radar does so. The shared `TerminalTab` accepts `command` to describe that executable, pin the container, and suppress shell debug advice, plus `note` for session context. `createSession` remains responsible for launching the command. Omitted options retain the normal shell session.

`AreaChart` supports optional `shadedRanges`, controlled `selection`, and `onSelectRange`. Range timestamps use Unix seconds. Dragging selects a range; with positive `stepSeconds`, clicking selects a step-wide window centered on the pointer, clipped at the chart edges. Arrow keys plus Enter select a window from the keyboard. Shaded range labels appear on hover. `AlertBanner.action` places a host-supplied control alongside the title. Omitting these props preserves existing charts and banners.

## Facts, problems and reviewed actions

`FactValue`, `FactSource`, `FactGrid` and `FactRow` show an observed value and its source. Hosts supply explicit unknown or partial text; these components never infer completeness. `at` is a past event by default; `atMeaning="since"` describes a continuing state. `FoldSection` opens when its `attention` becomes true. `RefLink` is navigable only when the host supplies `onNavigate`; `ManagedByText` reuses the GitOps owner mapper for a plain relationship label.

`WorkspaceProblemCallout`, `ProblemList` and `ProblemMeta` show host-classified findings using non-healthy `HealthLevel` tones. `source` selects issue, audit or measurement provenance; source-specific fields cannot be combined. `rootKind` identifies the workspace's root; `subjectIsSelf` suppresses a link back to the current object. The host supplies `OpenIssueContext` only when it can open the matching Issues entry. CNPG maps its critical, warning and posture classifications to shared tones. `formatGrant` formats a permission for display; it performs no authorization.

`ActionConfirmDialog` adds context, reviewed writes and optional typed acknowledgement to the simpler `ConfirmDialog`. Hosts own loading, permission checks, stale-fact validation and result classification. Its `result` binds the state (`error`, `unknown` or `partial`), message and optional heading; unknown and partial results lock another submit. Retain that result outside the dialog across dismissal and remount, and clear it only after explicitly reviewing current state. The component does not infer outcomes from HTTP status. Remount it when changing the reviewed target or action, so acknowledgement and disclosure state start fresh. The default error heading makes no claim about whether a write occurred; use a stronger result title only when the producer proves it.

Existing CNPG primitive exports remain available and delegate to these shared implementations.

`PrinterColumnDef.jsonPath` optionally carries source provenance from newer Radar servers. The UI does not evaluate it: values still come from the server's table converter. Without it, printer-cell tones stay generic. Crossplane pause qualification only recognizes exact Ready/Synced condition paths and corroborated annotation/condition evidence; same-named unrelated columns retain their normal tones. `ConditionTone` also supports opt-in `neutral`; `defaultConditionTone` retains its original return vocabulary. `ComposedRefStatus.pauseState` optionally supplies recorded Crossplane pause context for a composed-resource row.

`ForceDeleteConfirmDialog.resourceData` optionally supplies the current object for Crossplane pause context. Paused MR/XR/Claim shapes holding a known Crossplane finalizer receive a cleanup warning; the prop does not change confirmation or force-delete behavior. YAML operation context uses the existing baseline and predicted manifests; removing a pause annotation requests resumption rather than proving it.

`YamlReview.mode` distinguishes Apply, strict Create and Update (default: `apply`). Hosts using strict creation should pass `create` so an unpreviewable new document does not imply unknown live pause state. Crossplane operation context reports what the server preview actually keeps or clears; unsupported dry-run documents retain conditional uncertainty rather than treating submitted YAML as a live baseline.

For a single editor target, `YamlReview.resourceData` may retain its raw condition evidence when the review YAML intentionally omits status. `EditableYamlView` binds that snapshot to its preview. It is not used to classify unrelated documents in a batch. Generic Apply with neither a known Crossplane shape nor raw acknowledged pause does not infer a resource’s controller from the annotation alone.
