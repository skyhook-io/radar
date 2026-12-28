# Kargo

Radar reads [Kargo](https://kargo.io) promotion pipelines (`kargo.akuity.io`, built against Kargo v1.12) and shows, per project, which version each stage holds, whether it is healthy and verified, how its last promotion went, and why the newest version hasn't reached it yet. It can promote the version waiting for a stage, as the signed-in user (see [Actions](#actions)). Approving, aborting, verifying again and refreshing stay in Kargo.

Where it shows up:

- **Pipelines** (`/kargo`), as **Kargo pipelines** in the Resources sidebar's Integrations ("Akuity Kargo" beneath it) and in the Cmd+K palette (typing "kargo" or "pipeline"), both only when Kargo is discovered. The row's count is the number of failing stages across the projects you can read, the same stages each project's page counts as failing. Hover it to also see how many Warehouses have a problem; those are never added to the number.
- **Drawers** for Stage, Freight, Promotion and Warehouse, from the pipelines screen or the ordinary Resources lists. Outside the pipelines screen, Stage, Promotion and Freight drawers open with "Open in pipeline": the object's project, at the Stage (a Promotion's Stage; a Freight's Stage when it is in exactly one).
- **Issues**: a stage's last promotion that failed or errored, and a failed verification of the version a stage holds, both critical. Each has **Open in pipeline**. A failed verification's AnalysisRun and Job keep their own rows, and each says "Verification check for Kargo stage <stage>" and links to the stage. They also show under the namespaces the stage's Argo CD Applications deploy to. See [integrations.md](integrations.md#kargo).
- **Argo CD Applications** carrying `kargo.akuity.io/authorized-stage`, and the workloads and pods they manage, name the Kargo stage that can set their version, linked to it on the pipeline. The annotation is permission, not proof the stage has updated the app, so the copy says "can set".
- **Related Resources**: Promotion to Stage and Freight, Freight to Warehouse, Stage to its upstream stages and Warehouse, and Stage to the Argo CD Applications its last promotion updated.

## The pipelines screen

Pick a project at the top; each entry says how many stages it has and how many are failing ("17 stages, 11 failing"), plus Warehouses with a problem. Radar opens the project named in the URL (`?project=`); else a project whose stages' Argo CD Applications deploy to a namespace in the namespace filter (Applications the caller can read, deploying to this cluster); else a namespace in the filter that is itself a project; else a project with a failing stage or a Warehouse with a problem; else one with stages; else the first. The project that opened stays open while the page refreshes. When the URL names a project that isn't listed, a notice says so and names the project shown instead. The namespace filter doesn't narrow the page: a Kargo project is a namespace, and the picker chooses it. `?stage=` centers the map on that stage (or scrolls the list to its row) and highlights it briefly.

When Kargo is discovered but Radar's own identity can't list Stages, the page says so instead of reading as a cluster without projects. The fix is to upgrade Radar's Helm chart, which grants this access by default. If you turned `rbac.crdGroups.kargo` off, or upgrade with `--reuse-values` from a chart without Kargo support, set it to `true`.

The page reads top to bottom: what needs attention, the pipeline, then where versions come from.

**Needs attention** groups the project's Kargo findings by cause, so three stages whose git clone fails the same way read as one thing to fix. Two findings share a cause when they are the same kind with the same outcome (a promotion that failed, a promotion that errored, a verification that failed, a verification that couldn't run), stopped at the same step, and carry the same error once the stage name, temp paths and ids are set aside. A finding Radar can't tie to its stage's own record stays on its own. The heading counts the causes, the stages they cover and, on their own, the Warehouses with a problem ("7 causes, 11 stages, 1 warehouse"). The first three causes show, largest first; **Show N more causes** opens the rest and **Show fewer** closes them again. Each cause names every stage it covers and the stages waiting on it; a Warehouse's problem names the Warehouse and the stages it feeds. With some stages unreadable, "Nothing needs attention" says it covers only the stages you can read.

**Show in pipeline** on a cause picks out its stages in the pipeline below, and the pipeline scrolls into view. On the map the other stages dim and the fan-outs holding the cause's stages unfold; the list shows only the cause's stages. A line above the pipeline names the cause, and **Show everything** there clears it. The choice is kept in the URL (`?cause=`), so a link can point someone at the same stages; a cause that has since been fixed selects nothing.

A stage **needs attention** (is failing) when its last promotion failed or errored, the verification of the version it holds failed or couldn't run (also after verification was removed from the stage, for as long as Kargo keeps the stage not ready because of it), Kargo reports it Unhealthy, or Kargo marks it failed for another reason such as a reconcile error. These are separate facts: a stage can run a healthy version while the promotion of the next one failed, so each shows on its own line. A stage that takes versions from a stage Radar can't read reads as unknown, not failing. The map, the list, the order and every "N failing" count (the Pipeline heading, the project picker and the sidebar) use this one rule. A Warehouse with a problem is not a failing stage: it is counted next to them ("11 failing, 1 warehouse with a problem").

The Pipeline heading also says how many stages have a version ready to promote ("17 stages, 2 failing, 1 ready to promote"); hover it for their names.

**The pipeline** has two views, Map and List, kept in the URL (`?view=`). A narrow window, or a map that can't load, shows the List.

- Map: Warehouses on the left, then stages in promotion order with their connections. Each stage shows a status dot, its name, the version it holds and one line saying its first problem, else what it is doing ("Promoting now", "Verifying", "Newer version ready to promote", "Moved off the newest version", "Up to date"; "Up to date, as far as Radar can see" when it takes versions from a stage Radar can't read, and the list says the same). Click a stage or a Warehouse to open its drawer; Tab and Enter do the same. Drag to pan. Color means status only. Five or more stages with exactly the same upstream and downstream (six prod regions after canary) fold into one node that counts how many are failing, up to date, ready to promote and anything else, and names up to three of the failing ones ("and N more failing" for the rest). Only a plain "Up to date" counts as up to date; folding never implies a connection a member lacks. Click the node to see each stage, or use **Unfold all** and **Fold large fan-outs** above the map. A fold you close stays closed until you pick another cause or the stages that fold together change. **Find a stage** lists matching stages; picking one (click, or Enter) unfolds it, centers the map on it and rings it. If a refresh later folds that stage into a fan-out, the fan-out unfolds so the ring stays visible; folding it yourself hides the ring until you pick the stage again. Double-clicking a stage opens its drawer and doesn't zoom the map. The name stays in the box and the ring stays until you pick another stage or clear the box. The map is as tall as the pipeline needs, up to most of the window, and opens at the pipeline's top-left corner at a size its cards can be read; a larger pipeline pans. When failing stages are outside the frame, a button above the map, next to the fold button, says how many, and **Show next** centers the next one. With a cause picked it counts and steps through that cause's stages only. Polling doesn't move the map.
- List: one row per stage, those that need attention first, then promotion order. **All** or **Needs attention**, each with its count. With a cause picked, both cover only that cause's stages.

| Column | What it says | Where it comes from | When it can't be read |
|---|---|---|---|
| Version | The Freight the stage holds, one per Warehouse it takes versions from: its alias (such as `singing-octopus`), versions (`nginx:1.31.9`, `app@3f2a9c1`, `podinfo 6.5.0`) and since when | `Stage.status.freightHistory[0].items` for name and versions; the alias from the Freight object (`alias`, else the `kargo.akuity.io/alias` label); since from `Freight.status.currentlyIn[<stage>].since` | Without Freight access the versions still show, the alias reads as the short Freight name and since as "since unknown". Verification and promotion times are never used in its place |
| Status | Each problem on its own line, else what the stage is doing. A failed promotion leads with the step's own error: Kargo's wrappers (`step "<alias>" met error threshold of <n>:`, `error running step "<alias>":` and the like) are dropped, and a long error chain keeps its outer and innermost errors. Kargo's full message is in the tooltip and the promotion drawer | `Stage.status.lastPromotion`, `currentPromotion`, the latest verification of the version it holds, `status.health` | "Kargo recorded no reason" when a promotion failed without a message. A stage without verification is never read as verified or failed (Kargo records arrival as verified) |
| Last promotion | Result and when it finished | `Stage.status.lastPromotion`; a running one from `status.currentPromotion` | "None yet" |
| Argo CD apps | The Applications the last promotion updated, with health and sync as Kargo's health check read them | The stage's `kargo.akuity.io/argocd-context` annotation; health from `status.health.output` | "None recorded" when the annotation is absent |

Click a stage on the map or a row to open its drawer. The Stage drawer adds **Newest version**: the newest version the stage's sources offer that it doesn't hold, and why (below), with links to the Freight and to the AnalysisRun of a failed upstream check.

Below the pipeline: the project's **Warehouses** (status, discovery error, newest version, how much Freight it has) and **Recent Freight** (the newest ten and any older one a stage still holds, saying how many older ones aren't listed, with the stages each is in and the stages it was verified in, from `Freight.status.verifiedIn`).

### Why the newest version isn't here

Radar answers only what the objects establish:

- **Not verified upstream**: the version isn't verified yet in the upstream stage it must pass (any one of them, or all of them when the stage requires all). Per upstream stage, from that stage's verification of this version in its freight history: **failed** ("Failed verification in uat (error-rate). It can't reach prod until it passes there.", in red with a link to the AnalysisRun; the metric comes from the AnalysisRun's message when it names one), **verifying** (pending or running), or **waiting** (no verification recorded, or one that was aborted or inconclusive). It reads as failed when every stage it could pass failed, or, when the stage requires all, when any did. Approving the version for the stage would bypass verification; Radar doesn't suggest it.
- **Soaking**: verified upstream, but it hasn't stayed there for the stage's required soak time. Says how much longer.
- **Ready to promote**: available, and auto-promotion is off or paused for the stage, so it waits for someone to promote it.
- **Last promotion failed**: the last promotion of this version to the stage failed.

While the newest version is held back upstream, an older one can already be good to go: uat verified 1.9, then moved on to checking 2.0. When people promote the stage (auto-promotion is off or paused), the drawer keeps saying what holds 2.0 back, adds "Can be promoted now" with 1.9. That is the newest version available to the stage, only when it is newer than the one the stage holds and isn't one it already ran and moved off.

Anything else reads **Why: unknown**, with what is missing: a promotion is running, the stage has no promotion steps, the stage only promotes what its upstream holds (`MatchUpstream`), Radar can't read the project's Freight or an upstream stage, or the version is available with auto-promotion on and Kargo hasn't promoted it yet. Promotion windows are not read.

When a stage takes versions from several upstream stages and Radar can't read one of them, the answer covers only the others and says so. A stage that holds what the readable ones offer reads "Already here, as far as Radar can see", with the stage Radar couldn't read; a stage that is behind them gets the same note after its reason. The version the stage holds is still shown as it is.

The version a stage waits for is the newest one its upstream stages hold. Once the stage holds that, or holds something newer (a hotfix approved for it, or upstream was rolled back), it is the newest version Kargo makes available to the stage (verified upstream, approved for it, or straight from a Warehouse), in Kargo's order: discovery time, then name. A version someone created by hand can therefore count as newer than one the Warehouse found earlier, and a stage reads "behind" it exactly when Kargo would promote it. A stage without auto-promotion never reads as behind a version older than the one it holds.

A stage without promotion steps (a control-flow stage) holds no version of its own, and reads "Passes versions through". A stage behind one is compared with the stages before it, so its reason names the stage that really holds the version back.

One exception: when that newest version is one the stage already ran and then moved off. That happens two ways: someone made an older build after the stage had moved on, or the stage was rolled back from a newer version. Kargo's objects look the same in both, so Radar calls the stage neither behind nor up to date. The map, the list and the drawer read "Moved off the newest version" with both versions: "test ran gaudy-hog (nginx:1.31.9) before and now holds deadly-grasshopper (nginx:1.31.11)." Compare the two versions to see which case it is. The stage isn't counted as failing, and a folded fan-out doesn't count it as up to date. This comes from the stage's own history (`Stage.status.freightHistory`, behind its first entry). Kargo keeps a limited history, so a version the stage ran too long ago to be listed there reads as behind again.

A stage whose request names neither a Warehouse nor an upstream stage gets only the versions someone approved for it in Kargo. The newest approved one is what it waits for; other versions from that Warehouse never read as ready to promote. Until one is approved, the drawer says "No Freight is available to <stage> yet."

## Actions

### Promote

Open a stage from the map, the list or anywhere else in Radar. Its drawer's header shows **Promote <version>** (the alias, else the short Freight name) when Radar can tell that version can go to the stage now:

- the version is available to the stage, by Kargo's rule: approved for it, straight from a Warehouse, or verified (and soaked) upstream;
- the stage has promotion steps and doesn't select Targets;
- no promotion of the stage is running or waiting to start.

That version is the newest one, or the one under "Can be promoted now" while the newest is held back upstream. Radar promotes only that version. Promoting another available version, such as an older one, is a rollback, which Radar doesn't do; promote it in Kargo.

That covers "Ready to promote" and "Last promotion failed" (trying the same version again). When the button is disabled, its tooltip says why: a permission you're missing, or a promotion of the stage already running or waiting to start. When Radar couldn't check, the button stays enabled and says so; Kubernetes and Kargo decide on submit.

The confirmation shows the version the stage holds and the new one side by side, the Argo CD Applications the stage's last promotion updated, and always: "If auto-promotion is on for prod and this isn't the version it would pick, Kargo pauses auto-promotion for prod." Kargo pauses auto-promotion per Warehouse, so for a stage fed by several Warehouses the line names the one this version comes from ("auto-promotion of versions from <warehouse>"). Radar can't promise it won't: Kargo decides that from the project's live policy and its own pick of the candidate, which can differ from what Radar shows. After Kargo accepts the Promotion, the toast says whether Kargo marked it to pause auto-promotion (`kargo.akuity.io/auto-promotion-hold`) and offers to open it. Radar shows nothing optimistically: the project is read every 3 seconds for 2 minutes after a promotion, and while any promotion runs, so "Promoting now" and then the result appear as Kargo records them.

What Radar writes is what Kargo's own API writes: a Promotion with `spec.stage` and `spec.freight`, created as the signed-in user. Kargo's webhook names it, copies the stage's steps and records the user as the actor (`kargo.akuity.io/create-actor` and the `PromotionCreated` event), so Kargo's UI shows who promoted from Radar.

The confirmation opens only when the version the drawer shows and the facts it sends agree; when they were read at different moments Radar reads both again first. Before writing, Radar reads the project again as the user and refuses (409 `changed`, with the current facts) when the stage is no longer what the confirmation showed: deleted and created again, settings changed (generation), a different version held or waiting, or a promotion started, queued or finished since. After that refusal, Promote stays off and the dialog offers **Review current state**, which shows the stage as Radar now reads it; promote again from there. If Radar can't read the project before writing, it answers 503 `unavailable`: nothing was written, so trying again is safe. A promotion someone creates in the moment between that check and Radar's write still gets through, and Kargo then runs the two one after the other. Two people confirming at the same instant can both create one.

### Permissions

| Needs | Kargo role that has it |
|---|---|
| `create promotions` in the project | `kargo-promoter`, `kargo-admin` |
| `promote` on the stage (`stages/<name>`), checked by Kargo's webhook by name | `kargo-promoter`, `kargo-admin` |
| `list stages`, `freights` and `promotions` in the project, to check the facts | `kargo-viewer` and up |

A Role that grants `promote` on one stage (`resourceNames: [prod]`) is enough for that stage; Radar checks each stage by name.

Radar acts as the identity it uses for the request: the signed-in user (impersonated, or their own token), or the kubeconfig identity with auth off. Radar's own ServiceAccount stays read-only for `kargo.akuity.io`, so in-cluster with auth off nothing can be promoted. Kargo's UI instead maps an SSO user to a ServiceAccount by their claims; Radar never sees that mapping. Someone who can promote in Kargo's UI can therefore be refused in Radar, or the other way around. Error text names the Kubernetes permission you're missing, never "your Kargo role".

When Kargo's webhook refuses the promote permission it answers Kubernetes with an internal error; Radar reads it as a permission refusal (403) because nothing was stored. "Freight is not available to this Stage" (422) and an unreachable Kargo webhook (503) are worded the same way. Any other refusal by a webhook, Kargo's or a policy engine's, shows its own text (409); nothing was stored, so trying again is safe.

In Radar Cloud, the `kargo` Owner grant (on by default for the built-in `admin` and `cluster-admin` Owner roles) gives Owners `get` and `create` on Promotions and `get` and `promote` on Stages. See the [chart guide](../deploy/helm/radar/README.md#cloud-owner-permissions).

## Access

Each kind is authorized on its own, as the caller:

| Caller can read | What they see |
|---|---|
| Stages in the project | The pipeline, versions, health, verification, last promotion |
| Freight in the project | Aliases, "since", Freight-dependent answers to "why", Recent Freight, and the Freight renderer's verification runs |
| Warehouses in the project | The Warehouses table |

Stages readable and Freight not: versions still show (they are recorded on the stage), aliases and "since" don't, and a note says so and why: "You don't have access to Freight in <project>" when the caller is denied, "The account Radar connects to the cluster with can't read Freight in <project>" when Radar's own identity is, and "Freight in <project> is still loading" until it has loaded. A "Why: unknown" answer that needed Freight says the same. Warehouses denied reads "You don't have access to warehouses in <project>", never "no warehouses", and a Warehouse on the map reads "Status not shown". A project appears in the picker when the caller can read Stages in its namespace. A project with no stages yet appears when the caller's access to Stages is granted in that namespace; a caller who can read Stages in every namespace also needs to be able to list Kargo Projects to see it.

In Radar Cloud, the default integration-read baseline grants every Kargo kind the pipelines screen reads, and withholds ProjectConfig and ClusterConfig: their status shows each webhook receiver's URL, which works as that receiver's shared secret (see [cloud-rbac-baseline.md](cloud-rbac-baseline.md#intentional-exceptions)).

Radar's own read access comes from the chart's `rbac.crdGroups.kargo`, on by default. A Radar installed from a chart older than its Kargo support doesn't have it: upgrade the chart. If you turned `rbac.crdGroups.kargo` off, or upgrade with `--reuse-values` from such a chart, set it to `true`.

## Kargo v1.12 fields Radar depends on

Kargo plans to serve these from its API instead of the Freight object. Radar reads them in one place (`pkg/kargo/freight_status.go`), and without them the values read as unknown:

- `Freight.status.currentlyIn`: "since" in the stage list and drawers, and the stages a Freight is in.
- `Freight.status.verifiedIn`: whether a version is verified upstream, and soak time.
- `Freight.status.approvedFor`: whether a version was approved for a stage.

What a stage holds, and whether an upstream verification of a version failed or is running, is read from `Stage.status.freightHistory`, which stays on the Stage. Radar doesn't use Kargo's Kubernetes Events.

## Open in Radar from Kargo's UI

Kargo shows `stageLinks` on each stage. Add one to a `ProjectConfig` (one project) or the `ClusterConfig` (every project) to open the stage in Radar, with the project picked and the stage's drawer open. Replace `https://radar.example.com` with your Radar address.

```yaml
apiVersion: kargo.akuity.io/v1alpha1
kind: ProjectConfig
metadata:
  name: my-project
  namespace: my-project
spec:
  stageLinks:
  - title: Open in Radar
    description: Pods, logs and events behind this stage
    url: https://radar.example.com/kargo?project={{ .stage.metadata.namespace }}&drawer=stages:kargo.akuity.io:{{ .stage.metadata.namespace }}:{{ .stage.metadata.name }}
```

For `ClusterConfig`, put the same `stageLinks` entry under the `ClusterConfig` named `cluster`. In Kargo v1.12 `url` is a Go template rendered against the stage; Kargo expects this syntax to change in v2.0.

## API

`GET /api/kargo/workspace`: the projects the caller can read Stages in, `{installed, projects: [{name, stages, failingStages, failingWarehouses, deployNamespaces?}], coverage: {stages}}`. `failingStages` uses the rule above; `failingWarehouses` counts the Warehouses with a Kargo finding in Issues. `deployNamespaces` are the in-cluster namespaces its stages' Argo CD Applications deploy to, from the Applications the caller can read. `coverage.stages` is `uncached` when Radar's own identity can't list Stages. The namespace picker is not applied; the `--namespace-scope` pin is.

`GET /api/kargo/projects/{project}`: one project, `{name, coverage: {stages, freight, warehouses}, freightRead, stages, warehouses, freight, freightTotal, freightByWarehouse?, verificationRuns?, issues}`. Stages come in pipeline order, each with `depth`, `current` (per origin: `name`, `origin`, `alias?`, `versions`, `since?`), `health`, `verification`, `lastPromotion` and `currentPromotion` (`failedStep`, `failure` and `failureCause` for a failed one), `argoCDApps` and `whyNotHere` (per origin: `state` `current|behind|unknown`, `reason`, `cause?`, `message`, `newest?`, `ready?` for a version that can go now while `newest` can't, `unreadUpstream?` for upstream stages Radar couldn't read, `analysisRuns?` for failed upstream verifications). `freight` is each Warehouse's newest 50 Freight plus any a stage holds, without annotations; `freightByWarehouse` is how many each Warehouse has in all, so a Warehouse drawer lists its newest and counts the rest. Every coverage entry is an `integration.KindCoverage`.

`GET /api/kargo/freight-aliases?namespaces=`: `{aliases: {"<namespace>/<freight>": alias}, coverage}` for the Stage and Promotion lists.

`GET /api/kargo/projects/{project}/capabilities`: per stage, `{name, context, uid, facts, actions: {promote}}`. `facts` (`generation`, `current`, `currentPromotion`, `lastPromotion`, `openPromotions`, and `waiting: [{origin, freight, promotable}]`, the versions each origin waits for) are read live as the caller, and a promote may name only a Freight `waiting` marks promotable; `promote` is an action capability (`allowed`, `reason`, `permission`, `grant`).

`POST /api/kargo/projects/{project}/stages/{stage}/promote`: an action request `{reviewedContext, uid, facts, params: {freight}}`, with `uid` and `facts` sent back from the capabilities entry unchanged. Answers `{promotion, freight, autoPromotionPaused}`. Refusals: 409 `changed` or `blocked`, 403 `rbac_denied`, 422 `freight_not_available`, 503 `unavailable` (Radar couldn't read the project first) or `kargo_webhook_unavailable`.

Both refuse a project outside the `--namespace-scope` pin and are behind the `kargoPromote` capability; the three reads are behind `kargoWorkspace`. Handlers: `internal/server/kargo_workspace.go` and `internal/server/kargo_actions.go`; the checks before a write: `pkg/kargo/actions.go`. Rules: `pkg/kargo`. Screens: `web/src/components/kargo/`; drawer enrichment: `web/src/components/kargo/host.tsx`.
