# Sveltos Demo Clusters

Flux applies Sveltos profiles on a management cluster. Sveltos deploys to two managed clusters.

```
Flux Kustomization flux-system/platform-addons          (management cluster)
  └─ ClusterProfile / Profile                           (management cluster)
       └─ ClusterSummary per matched cluster            (management cluster, namespace fleet)
            └─ Helm release / objects                   (spoke-a, spoke-b)
```

## Quick start

```bash
# Prerequisites: kind, kubectl, docker, curl, flux CLI, shasum
make sveltos-demo            # ~4 minutes on first run
make sveltos-demo-status

kubectl --context kind-radar-sveltos-mgmt get clustersummaries -A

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
what management-cluster Pods can reach.

Flux reads the profiles from an OCI artifact of `profiles/` in a local registry container
(`radar-sveltos-registry`, `localhost:5011` from the host, `radar-sveltos-registry:5000` on the kind
network). After editing a profile: `./scripts/sveltos-demo.sh publish`.

## Scenarios

| Object | What it shows | Expected state |
|---|---|---|
| ClusterProfile `podinfo` | Helm chart whose version comes from each cluster's `podinfo-version` label | spoke-a **Provisioned** (release deployed); spoke-b **Failed** ("chart podinfo matching 99.0.0 not found"), while its release entry still says **Managing** |
| ClusterProfile `podinfo-rival` | Same release on spoke-a at tier 200 | Sveltos keeps the original release and marks the rival feature `FailedNonRetriable`, release `Conflict` naming `podinfo-sveltos-spoke-a` |
| ClusterProfile `podinfo-monitoring` | `dependsOn: [podinfo]` | spoke-a Provisioned; spoke-b waits (its dependency failed there) |
| ClusterProfile `baseline` | Raw YAML from ConfigMap `sveltos-fixtures/baseline-policies` | Provisioned; the objects on each spoke carry `projectsveltos.io/owner-kind/owner-name` annotations |
| ClusterProfile `experimental-flags` | Paused (`profile.projectsveltos.io/paused: "true"`) | **No ClusterSummaries at all** and no `matchingClusters`; status has `suspensionReason: ClusterProfile is paused` |
| ClusterProfile `podinfo-upgrade-preview` | `syncMode: DryRun` | Sveltos reports the Helm feature as `Failed` with "mode is DryRun. Nothing is reconciled" and leaves the release unchanged |
| Profile `fleet/team-a` | Namespaced Profile, raw YAML | Provisioned on both; ClusterSummaries named `p--team-a-sveltos-<spoke>` |

`./scripts/sveltos-demo.sh spoke-down` stops spoke-b's node container. Its SveltosCluster
turns `connectionStatus: Down` after three failed checks, about three minutes. `spoke-up` starts it again.

## Setup notes

- **The Sveltos release manifest is filtered.** It includes Prometheus ServiceMonitors, and kind has
  no Prometheus Operator CRDs, so the script drops those documents before applying.
- **Provisioning.** Some summaries take a minute to settle. Run `make sveltos-demo-status` again to check.
- **Memory.** Three kind nodes plus Sveltos (7 controllers) and Flux need about 5 GB of Docker memory.
