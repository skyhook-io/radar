# Sveltos Demo Clusters

See [Radar’s Sveltos guide](../../docs/sveltos.md) for the views and API this fixture exercises.

Three `kind` clusters that reproduce the chain Radar's Sveltos integration shows:

```
Flux Kustomization flux-system/platform-addons          (management cluster)
  └─ ClusterProfile / Profile                           (management cluster)
       └─ ClusterSummary per matched cluster            (management cluster, namespace fleet)
            └─ Helm release / objects                   (spoke-a, spoke-b)
```

## Quick start

```bash
# Prerequisites: kind, kubectl, docker, curl, flux CLI
make sveltos-demo            # ~4 minutes on first run
make sveltos-demo-status

kubectl config use-context kind-radar-sveltos-mgmt
./scripts/visual-test-start.sh

make sveltos-demo-down
```

The script keeps your current kubectl context: kind switches it on cluster
creation and the script switches it back.

## Clusters

| Cluster | Context | Role |
|---|---|---|
| `radar-sveltos-mgmt` | `kind-radar-sveltos-mgmt` | Sveltos v1.18.0 (all controllers) + Flux (source + kustomize controllers) |
| `radar-sveltos-spoke-a` | `kind-radar-sveltos-spoke-a` | Registered as SveltosCluster `fleet/spoke-a`, labels `env=demo`, `podinfo-version=6.17.0` |
| `radar-sveltos-spoke-b` | `kind-radar-sveltos-spoke-b` | Registered as SveltosCluster `fleet/spoke-b`, labels `env=demo`, `podinfo-version=99.0.0` |

The kubeconfig Secrets (`fleet/<spoke>-sveltos-kubeconfig`, key `kubeconfig`) use each spoke's
address on the kind docker network (`https://radar-sveltos-<spoke>-control-plane:6443`), which is
what management-cluster Pods can reach. Each spoke publishes the same address in
`kube-public/cluster-info`, which is what a connected Radar reports to Hub as its API server URL,
so Hub can match the two exactly.

Flux reads the profiles from an OCI artifact of `profiles/` in a local registry container
(`radar-sveltos-registry`, `localhost:5011` from the host, `radar-sveltos-registry:5000` on the kind
network). After editing a profile: `./scripts/sveltos-demo.sh publish`.

## Scenarios

| Object | What it shows | Expected state |
|---|---|---|
| ClusterProfile `podinfo` | Helm chart whose version comes from each cluster's `podinfo-version` label | spoke-a **Provisioned** (release deployed); spoke-b **Failed** ("chart podinfo matching 99.0.0 not found"), while its release entry still says **Managing** |
| ClusterProfile `podinfo-rival` | Same release on spoke-a at tier 200 | **Conflict** loser: feature `FailedNonRetriable`, release `Conflict` naming `podinfo-sveltos-spoke-a` |
| ClusterProfile `podinfo-monitoring` | `dependsOn: [podinfo]` | spoke-a Provisioned; spoke-b **Blocked** (its dependency failed there) |
| ClusterProfile `baseline` | Raw YAML from ConfigMap `sveltos-fixtures/baseline-policies` | Provisioned; the objects on each spoke carry `projectsveltos.io/owner-kind/owner-name` annotations |
| ClusterProfile `experimental-flags` | Paused (`profile.projectsveltos.io/paused: "true"`) | **No ClusterSummaries at all**; matchingClusters still lists both spokes |
| ClusterProfile `podinfo-upgrade-preview` | `syncMode: DryRun` | Sveltos reports the Helm feature as `Failed` with "mode is DryRun. Nothing is reconciled" — Radar must show it as a dry run, not a failure |
| Profile `fleet/team-a` | Namespaced Profile, raw YAML | Provisioned on both; ClusterSummaries named `p--team-a-sveltos-<spoke>` |

`./scripts/sveltos-demo.sh spoke-down` stops spoke-b's node container so its SveltosCluster
turns `connectionStatus: Down`; `spoke-up` starts it again.

## Things that look broken but aren't

- **The Sveltos release manifest is filtered.** It includes Prometheus ServiceMonitors, and kind has
  no Prometheus Operator CRDs, so the script drops those documents before applying.
- **Some summaries flip through Provisioning for a minute** after `up`; `status` again after a minute.
- **spoke-b has no Helm release.** The install failed on purpose; that is the scenario.
- **Memory.** Three kind nodes plus Sveltos (7 controllers) and Flux need about 5 GB of Docker memory.

## Radar Hub

To exercise the Hub reverse jump, connect a local Hub to all three contexts with radar-hub's
`scripts/multi-cluster-dev-start.sh --contexts=kind-radar-sveltos-mgmt,kind-radar-sveltos-spoke-a,kind-radar-sveltos-spoke-b`
against `make dev-local` (never `make dev`, which uses production resources).
