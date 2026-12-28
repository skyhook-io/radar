# Kargo

What Radar shows for [Kargo](https://kargo.io) resources is in [integrations.md](integrations.md#kargo). This page covers the project API.

## Kargo v1.12 fields Radar depends on

Kargo plans to serve these from its API instead of the Freight object. Radar reads them in one place (`pkg/kargo/freight_status.go`), and without them the values read as unknown:

- `Freight.status.currentlyIn`: "since" in the stage list and drawers, and the stages a Freight is in.
- `Freight.status.verifiedIn`: whether a version is verified upstream, and soak time.
- `Freight.status.approvedFor`: whether a version was approved for a stage.

What a stage holds, and whether an upstream verification of a version failed or is running, is read from `Stage.status.freightHistory`, which stays on the Stage. Radar doesn't use Kargo's Kubernetes Events.

## API

`GET /api/kargo/workspace`: the projects the caller can read Stages in, `{installed, projects: [{name, stages, failingStages, failingWarehouses, deployNamespaces?}], coverage: {stages}}`. `failingStages` counts the stages whose last promotion failed or errored, whose verification failed or couldn't run, or that Kargo reports unhealthy or failed; `failingWarehouses` counts the Warehouses with a Kargo finding in Issues. `deployNamespaces` are the in-cluster namespaces its stages' Argo CD Applications deploy to, from the Applications the caller can read. `coverage.stages` is `uncached` when Radar's own identity can't list Stages. The namespace picker is not applied; the `--namespace-scope` pin is.

`GET /api/kargo/projects/{project}`: one project, `{name, coverage: {stages, freight, warehouses}, freightRead, stages, warehouses, freight, freightTotal, freightByWarehouse?, verificationRuns?, issues}`. Stages come in pipeline order, each with `depth`, `current` (per origin: `name`, `origin`, `alias?`, `versions`, `since?`), `health`, `verification`, `lastPromotion` and `currentPromotion` (`failedStep`, `failure` and `failureCause` for a failed one), `argoCDApps` and `whyNotHere` (per origin: `state` `current|behind|unknown`, `reason`, `cause?`, `message`, `newest?`, `ready?` for a version that can go now while `newest` can't, `unreadUpstream?` for upstream stages Radar couldn't read, `analysisRuns?` for failed upstream verifications). `freight` is each Warehouse's newest 50 Freight plus any a stage holds, without annotations; `freightByWarehouse` is how many each Warehouse has in all, so a Warehouse drawer lists its newest and counts the rest. Every coverage entry is an `integration.KindCoverage`.

`GET /api/kargo/freight-aliases?namespaces=`: `{aliases: {"<namespace>/<freight>": alias}, coverage}` for the Stage and Promotion lists.

All three are behind the `kargoWorkspace` capability. Handlers: `internal/server/kargo_workspace.go`. Rules: `pkg/kargo`.
