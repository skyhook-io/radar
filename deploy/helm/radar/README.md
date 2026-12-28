# Radar Helm Chart

Deploy Radar to your Kubernetes cluster for web-based cluster visualization and management.

> **Maintainers**: this directory is the canonical source for the chart. The published copy at [`skyhook-io/helm-charts`](https://github.com/skyhook-io/helm-charts) is auto-synced by the `helm` job in [`.github/workflows/release.yml`](../../../.github/workflows/release.yml) on every Radar release — it overwrites `charts/radar/` there with the contents of this directory. Do not edit `helm-charts/charts/radar/` by hand; changes will be clobbered on the next release.

> **See also:** [In-Cluster Deployment Guide](../../../docs/in-cluster.md) for ingress and DNS setup.

## Prerequisites

- Kubernetes 1.21+
- Helm 3.10+

## Installation

### Quick Start

To check the chart's signature before installing, install from OCI instead.
Only OCI charts are signed, from version 1.20.3; the `helm repo add`
repository below is unsigned. Steps:
[Install from OCI and verify the signature](../../../docs/in-cluster.md#install-from-oci-and-verify-the-signature).

```bash
helm repo add skyhook https://skyhook-io.github.io/helm-charts
helm repo update skyhook
helm upgrade --install radar skyhook/radar -n radar --create-namespace
```

Access via port-forward:
```bash
kubectl port-forward svc/radar 9280:9280 -n radar
open http://localhost:9280
```

Each install or upgrade prints how to open Radar for the values you set. To see
it again, run `helm get notes radar -n radar`.

### With Ingress

```bash
helm upgrade --install radar skyhook/radar \
  -n radar --create-namespace \
  --set ingress.enabled=true \
  --set ingress.className=nginx \
  --set ingress.hosts[0].host=radar.example.com \
  --set ingress.hosts[0].paths[0].path=/ \
  --set ingress.hosts[0].paths[0].pathType=Prefix
```

### With TLS

```bash
helm upgrade --install radar skyhook/radar \
  -n radar --create-namespace \
  --set ingress.enabled=true \
  --set ingress.className=nginx \
  --set ingress.hosts[0].host=radar.example.com \
  --set ingress.hosts[0].paths[0].path=/ \
  --set ingress.hosts[0].paths[0].pathType=Prefix \
  --set ingress.tls[0].secretName=radar-tls \
  --set ingress.tls[0].hosts[0]=radar.example.com
```

### With Gateway API HTTPRoute

HTTPRoute is disabled by default. Empty `httpRoute.rules` creates a `/`
`PathPrefix` route to Radar's Service. The generated rule has no timeout by
default, so the Gateway deployment's default timeout applies. Set
`httpRoute.defaultTimeout` to add an explicit request timeout, or set it to
`0s` to explicitly disable timeout. Set `rules` for multiple prefixes,
timeouts, filters, or custom backends; supplied rules replace that default and
pass through unchanged.

```yaml
httpRoute:
  enabled: true
  parentRefs:
    - name: public-gateway
  hostnames: []
  # Optional timeout for chart-generated default rule.
  # defaultTimeout: 30s
  rules:
    - matches:
        - path:
            type: PathPrefix
            value: /api
      timeouts:
        request: 30s
        backendRequest: 20s
      backendRefs:
        - name: radar
          port: 9280
    - matches:
        - path:
            type: PathPrefix
            value: /admin
      timeouts:
        request: 2m
      backendRefs:
        - name: radar
          port: 9280
```

Override `httpRoute.apiVersion` when cluster Gateway API support requires a
different version, for example `gateway.networking.k8s.io/v1beta1`. Custom
rules can define their own `timeouts` independently.

`httpRoute` and `ingress` are mutually exclusive - enabling both fails the
render. `httpRoute.enabled` requires at least one `parentRefs` entry (the
Gateway to attach to), otherwise the render fails rather than emit a route
bound to no Gateway.

### Limiting who can reach Radar

`networkPolicy` creates a NetworkPolicy so only the pods you list can connect to
Radar. With `auth.mode: proxy`, list the pods of the auth proxy that sits in
front of Radar (see [Proxy Mode](../../../docs/authentication.md#proxy-mode)),
for example oauth2-proxy running as a reverse proxy:

```yaml
networkPolicy:
  enabled: true
  from:
    # The auth proxy's pods, which sit between the ingress and Radar.
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: oauth2-proxy
      podSelector:
        matchLabels:
          app.kubernetes.io/name: oauth2-proxy
```

If sign-in happens inside your ingress controller instead (an auth annotation
or forward-auth middleware on Radar's route), list the controller's pods. The
controller then still forwards every route defined on it, including routes
other people create to reach Radar, so it must strip the user and groups
headers on every route, not only on Radar's.

The policy needs a network plugin that enforces NetworkPolicy, such as Calico
or Cilium. Without one, Kubernetes accepts it and nothing is blocked.

Another NetworkPolicy that selects Radar's pods can let more clients in, so
check for those too. The policy limits connections to Radar only, not
Radar's own calls out. `kubectl port-forward` keeps working for anyone with
`pods/portforward` on Radar's namespace.

### Connecting to Radar Cloud

To connect Radar to Radar Cloud (hosted SaaS), follow the install wizard at
[radarhq.io](https://radarhq.io) — it generates the full command with your
cluster's bearer token. The wizard's command follows this shape:

```bash
kubectl create namespace radar --dry-run=client -o yaml | kubectl apply -f -
kubectl create secret generic radar-cloud-config -n radar \
  --from-literal=token=$TOKEN \
  --dry-run=client -o yaml | kubectl apply -f -
helm upgrade --install radar skyhook/radar -n radar \
  --set cloud.enabled=true \
  --set cloud.url=wss://api.radarhq.io/agent \
  --set cloud.clusterName=$CLUSTER_NAME \
  --set cloud.existingSecret=radar-cloud-config
```

The `radar-cloud-config` Secret is managed independently of Helm, so token
rotation is one `kubectl apply` — no `helm upgrade` required. The same
applies to GitOps users: manage the Secret with SealedSecrets / SOPS /
External Secrets and reference it via `cloud.existingSecret`; Helm never
touches its contents.

### Protecting Radar's namespace

Radar Cloud agents using their in-cluster ServiceAccount always protect the
namespace they run in. Install Radar in a dedicated namespace. The same
restrictions apply to every application there.

- Members, viewers and owners can still inspect workloads, logs and events as
  their permissions allow. Radar refuses changes, shells, port-forwards, Pod
  and Service proxy requests, and Secret reads in that namespace.
- Radar refuses a reviewed node drain that would evict a Pod from its protected namespace.
- This also applies to background identities such as `radar:system`. Helm
  storage there is unchecked. Inventory can still show releases inferred from
  readable objects. Owners can still upgrade Radar through Radar Cloud.
- Only Cloud owners can open **Debug Shell** on a node, subject to Kubernetes permissions.
  Namespace protection does not limit privileged workloads in other namespaces,
  GitOps controllers or external clients. Enforce Pod Security at admission to
  restrict privileged Pods.

The rule takes effect when the upgraded agent starts, including after an
image-only upgrade. Before upgrading, check for other workloads in the same
namespace and make sure you can manage them outside Radar. The agent logs
`Protecting Radar's namespace` at startup. Standalone installs and agents
reading a remote cluster leave namespaces unchanged.

### Joining a Radar Hub with an enrollment key

For a fleet, give every cluster the same enrollment key instead of a token per
cluster. Every Radar installed with the same values shows up in the Hub as its
own cluster, so the values can be the same for every cluster in a GitOps
repository.

An owner creates the key in Radar Hub under **Settings > Enrollment keys**. The
Hub shows it once. On a self-hosted Hub, the install key from the Hub's config
works too. If the key is set to wait for approval, a new cluster waits until an
owner approves it on the Hub's Clusters page.

The key is a password for all these clusters. Anyone who holds it can add a
cluster to your Hub, or show up as one of the clusters that joined with it.
Keep it in a Secret, not in values committed to Git.

The key also decides which organization a cluster joins. A cluster that
switches to another organization's key joins that organization as a new
cluster; its entry in the first organization stays, offline, until an owner
there removes it.

1. Store the key in a Secret. The commands are safe to run again, for example
   to put a new key in place:

   ```bash
   kubectl create namespace radar --dry-run=client -o yaml | kubectl apply -f -
   kubectl create secret generic radar-hub-enrollment -n radar \
     --from-literal=key="$ENROLLMENT_KEY" \
     --dry-run=client -o yaml | kubectl apply -f -
   ```

   With GitOps, manage this Secret with SealedSecrets, SOPS or External
   Secrets instead.

2. Install Radar with these values, using your Hub's address:

   ```yaml
   cloud:
     enabled: true
     hubURL: https://hub.example.com
     enrollment:
       existingSecret: radar-hub-enrollment
   auth:
     mode: proxy
   rbac:
     helm: true
     portForward: true
     metrics: true
     selfUpgrade: true
   ```

   ```bash
   helm upgrade --install radar skyhook/radar -n radar -f values.yaml
   ```

   The `auth` and `rbac` values are the ones a single-cluster install from the
   Hub uses, so a cluster that joins with the key gets the same features.

   If the Hub's certificate is self-signed or signed by a private CA, Radar
   can't verify it and keeps retrying with a certificate error in its log.
   Add the CA to the values:

   ```yaml
   cloud:
     caBundle: |
       -----BEGIN CERTIFICATE-----
       ...
       -----END CERTIFICATE-----
   ```

   When the Hub serves its own self-signed certificate, the many-clusters
   steps in Radar Hub include it. Otherwise use the CA of whatever serves the
   Hub's address, such as your ingress or load balancer.

3. Check that it joined. Radar's log says whether it joined and, if not,
   why:

   ```bash
   kubectl -n radar logs deploy/radar
   ```

| Value | Meaning |
| --- | --- |
| `cloud.hubURL` | The Hub's address, with its path when the Hub is served under one (`https://example.com/hub`). `https://`, or `http://` for localhost only. |
| `cloud.enrollment.existingSecret` / `existingSecretKey` | The Secret holding the key (key `key` by default). |
| `cloud.enrollment.key` | The key (`rhe_...`) inline, for trials. It ends up in the Helm release; prefer `existingSecret`. |
| `cloud.enrollment.serviceAccountToken.enabled` | Join with Radar's own ServiceAccount token instead of a key. Only for Cluster API workload clusters on a Hub with Cluster API join turned on. Needs Radar 1.25.1 or later. See [docs/service-account-token-enrollment.md](../../../docs/service-account-token-enrollment.md). |
| `cloud.clusterName` | The exact name shown in the Hub. |
| `cloud.clusterNamePrefix` / `clusterNameSuffix` | Text put before or after the name Radar picks. Ignored when `clusterName` is set. |
| `cloud.caBundle` | Extra CA certificates (PEM) for a Hub with a self-signed or private certificate. Used for joining and for the tunnel. Read once at startup; a `helm upgrade` with a new bundle restarts Radar. |

#### Cluster names

With no name set, Radar uses the API server host from
`kube-public/cluster-info`, or `cluster-<first 8 characters of the kube-system
namespace UID>` when that is not available. To choose the name, set
`cloud.clusterName` per cluster, for example
`--set cloud.clusterName=prod-eu`. To keep the picked name but mark where it
runs, set a prefix or suffix shared by a group of clusters, for example
`cloud.clusterNamePrefix: eu-`. The latest change wins: a cluster renamed in
the Hub keeps the Hub's name across restarts, until the name Radar sends
changes (a new `clusterName`, prefix or suffix, or a new API server host).

#### How it behaves

- Radar joins with the key every time it starts and gets a new token. The
  token lives only in Radar's memory; nothing is stored in the cluster. A
  restart lands on the same cluster entry in the Hub, with its name and
  history, because the Hub matches the kube-system namespace UID, the
  namespace and the Helm release.
- When the Hub stops accepting the token, for example because another start of
  the same cluster joined, Radar joins again on its own.
- When the Hub refuses to add the cluster, Radar keeps trying, and its log
  says why it isn't joining.
- The Hub keeps one connection per cluster. Another Radar with the same
  identity waits until that connection ends. After a pod dies without
  shutting down cleanly, its replacement can wait up to about 90 seconds for
  the Hub to notice.
- After you change the key in the Secret, restart Radar so it joins with the
  new key.
- A configured `cloud.token` or `cloud.existingSecret` wins. The key is then
  ignored, and the install renders exactly as a token install.
- `replicaCount` must be 1, and the Deployment uses the `Recreate` strategy.
- `cloud.insecureSkipVerify` is refused: use `cloud.caBundle` instead.
- It needs Radar 1.18.2 or later.

#### If the key leaks

1. In Radar Hub, delete the key under **Settings > Enrollment keys** and create
   a new one. For a self-hosted Hub's install key, change it in the Hub's
   config.
2. Put the new key in the Secret on every cluster, with the command from step 1
   above.
3. Restart Radar on every cluster, so each one joins with the new key and gets
   a new token:

   ```bash
   kubectl -n radar rollout restart deployment/radar
   ```

Clusters that are connected keep working after the key is deleted. A cluster
that restarts without the new key stays offline until it gets it.

#### Removed clusters

A cluster removed in Radar Hub stays out, even if Radar keeps running there, for
example because GitOps keeps it installed. Radar's log says it was removed. An
owner can let it back in under **Settings > Enrollment keys**, and it comes
back as a new cluster with no history. To stop it trying, uninstall Radar from
that cluster.

### Radar Cloud default integration reads

Radar Cloud's default viewer/member/owner bindings receive explicit `get/list/watch`
grants for Radar's curated integrations, in addition to their existing roles.
These are full-object Kubernetes permissions: inline configuration in specs and
status is visible, not just Radar's summaries. The baseline adds no writes,
Secret grants, RBAC-object grants, or wildcard resources/groups.

```yaml
cloud:
  defaultRbac:
    integrationRead:
      viewer: true
      member: true
      owner: true
    clusterScopedRead:
      viewer: false  # retains namespaced integration reads, not cluster kinds
```

Each integration follows its `rbac.crdGroups` collection flag; `all=true` enables
only the reviewed finite baseline, not arbitrary caller access. Custom base
roles (`viewerClusterRole`, etc.) do **not** disable these separate bindings.
`integrationRead.<tier>=false` removes only the new add-on; existing cluster-read,
base roles, vendor aggregation and customer bindings can still grant access.
For entirely customer-managed user RBAC, set `cloud.defaultRbac.create=false`
and supply your own bindings. Kubernetes permissions are additive, not denies.

The [permission table](files/integration-read-baseline.yaml) records exact tuples
and intentional exceptions. See [the policy and upgrade guide](../../../docs/cloud-rbac-baseline.md)
for sensitive-resource exclusions, enterprise group bindings and rollout details.
An **installed chart upgrade** is needed to apply these grants; updating only the
Radar binary (including Radar Cloud self-upgrade) does not update RBAC. Missing new keys
on an older `--reuse-values` installation default to enabled; set explicit false
before upgrading if the added visibility is unwanted.

### Reviewing cluster access in Cloud

Open **Manage access** on a cluster row to review how that install is
configured, including the namespace limit and whether Radar disables pod
exec. Configure these through the Radar install. For an install managed by
GitOps, update the values or manifests in Git.

**Radar’s Secret access** automatically asks Kubernetes whether the Radar
ServiceAccount can list or watch Secrets across all namespaces, or get any
Secret. It reads no Secret objects. Namespace-specific and named-Secret grants
can still apply. People and background jobs use their own Kubernetes
permissions. Older Radar installs can still use supported managed grants
while the installed settings and Secret checks show as unavailable.

### Cloud Owner permissions

Helm approves the grants available on each cluster. Organization Owners turn
the approved permissions for each integration on or off from **Clusters → Manage access**.
Changes apply on the next
request without a Helm upgrade. Access verifies the permissions of each grant
in its reported scope. **Check my access** previews the effect for the signed-in
Owner. Turning a grant off leaves access from other Kubernetes role bindings
in place. These switches apply only to Owners. Access reports whether Kubernetes
serves the Velero API separately from whether the install approves Velero grants.

| Grant | Active by default | What it allows |
|---|---|---|
| Argo CD (`argocd`) | On | Refresh, sync and edit Argo CD Applications |
| CloudNativePG (`cnpg`) | On for built-in Owners | Administer existing clusters, backups, schedules and poolers. Creating a cluster for a restore requires separate permission |
| Kargo (`kargo`) | On for built-in Owners | Promote a waiting version to a Kargo stage. Kargo's own webhook still checks `promote` on the stage |
| KEDA (`keda`) | On for built-in Owners | Pause, resume and edit ScaledObjects and ScaledJobs, and set the replicas of a paused ScaledObject |
| Sveltos (`sveltos`) | On for built-in Owners | Pause, resume and edit Profiles and ClusterProfiles. Owners can choose what Sveltos installs with its own credentials on every target cluster and on the management cluster (`deploymentType: Local`). Set `cloud.defaultRbac.integrationWrite.sveltos.owner=false` to leave this out. |
| Velero backups and schedules (`velero`) | On for cluster-wide built-in Owners | Start backups and manage schedules |
| Velero backup data (`velero-download`) | Helm opt-in | Read logs and full backup archives, which can include Secrets |

**Approve or remove a grant.** Set
`cloud.defaultRbac.integrationWrite.<grant>.owner` to `true` or `false` and
apply the chart. The Velero switch controls both backups and schedules and any
approved backup data access. If the switch is already on, approving
`velero-download` lets Owners read backup archives after the Helm update.
To allow stored backup deletion, grant `get` on `backups.velero.io`
and `list` and `create` on `deletebackuprequests.velero.io` in the
Velero namespace. Bind the role to the users or identity provider groups who
should be able to delete backups.
If Access says the cluster does not accept a
permission, check that chart-managed Owner RBAC and the matching collection
(`rbac.crdGroups.argo`, `rbac.crdGroups.cloudnativePg`, `rbac.crdGroups.kargo`,
`rbac.crdGroups.keda`, `rbac.crdGroups.sveltos` or `rbac.crdGroups.velero`) are enabled.
`rbac.crdGroups.all=true` also enables them.

If Access can change a grant but cannot verify it on an older Radar version,
update Radar. If the cluster already approves the grant and Kubernetes
reports missing permissions, check the installed Radar role bindings.
You can also give people access directly through Kubernetes role bindings.
Access switches apply only to the managed grants.

**Check the scope.** Argo CD defaults on for chart-managed Owner roles,
including custom roles. CloudNativePG, Kargo, KEDA and Sveltos default on for the built-in
`admin` and `cluster-admin` Owner roles. For a custom Owner role, approve them
with `cloud.defaultRbac.integrationWrite.cnpg.owner=true`,
`cloud.defaultRbac.integrationWrite.kargo.owner=true`,
`cloud.defaultRbac.integrationWrite.keda.owner=true` or
`cloud.defaultRbac.integrationWrite.sveltos.owner=true`. With `rbac.namespaces` set,
the Sveltos grant and its access check cover only Profiles in those namespaces.
A Profile can still deploy outside its namespace. `rbac.namespaces` limits
the objects these grants can change. The grants apply to whole Kubernetes objects,
including writes through the resource editor and direct MCP. Argo CD deploys
with its controller’s credentials and can reach other namespaces or clusters. See
[how Argo CD actions are authorized](../../../docs/gitops.md#how-radar-performs-argo-actions).
The Kargo grant is `get` and `create` on Promotions and `get` and `promote` on
Stages. A Promotion runs the stage's promotion steps with Kargo's credentials,
which can push to Git and update Argo CD Applications in other namespaces.
See [Kargo actions](../../../docs/kargo.md#actions).

All managed Velero grants require leaving `rbac.namespaces` unset and using
the built-in `admin` or `cluster-admin` Owner role. Velero can act across namespaces.
Supply your own bindings for scoped or custom Velero access. Set
`cloud.defaultRbac.create=false` to manage all tier bindings yourself. In
Kubernetes user-token mode, access comes from the caller’s own Kubernetes
permissions. Hub forwards managed grants only on direct Owner cluster requests,
including MCP. See the [exact grant rules](files/integration-write-baseline.yaml).

**Upgrading.** Older values that omit these settings inherit the table defaults,
including with `--reuse-values`. Set unwanted grants to `false` before applying
the chart. For self-managed deployments, upgrade Hub to a version with
per-cluster **Manage access** controls first. Upgrading the chart before Hub interrupts the
chart-managed Argo CD grant until Hub can send its dedicated group.

### Sending people's calls through an OIDC proxy

In user-token mode (`auth.kubernetesCredentials: user-token`), Radar makes each
person's Kubernetes calls with their own token. If your API server accepts
those tokens only through a proxy in front of it, such as kube-oidc-proxy,
point Radar at the proxy:

```yaml
auth:
  kubernetesCredentials: user-token
  userTokenServer:
    url: https://kube-oidc-proxy.auth.svc.cluster.local
    caBundle: |
      -----BEGIN CERTIFICATE-----
      ...
      -----END CERTIFICATE-----
    # tlsServerName: kube-oidc-proxy.auth.svc   # only when the certificate names another host
```

Every call made with a person's token then goes to the proxy, including the
token check, logs, terminals, Helm and MCP tools. Radar's own calls stay on the
API server with its ServiceAccount. Without a CA, Radar trusts the system
roots for the proxy.

For a CA that rotates, such as one cert-manager issues, use
`caBundleExistingSecret` (or `caBundleExistingConfigMap`) instead of
`caBundle`, with `caBundleExistingKey` when the PEM isn't under `ca.crt`.
Radar reads the mounted file again when the kubelet updates it, so a renewed
CA needs no restart.

The proxy must pass requests on as the person, forwarding the token or
impersonating them, with no access rules of its own. If the proxy is down or
its certificate doesn't check out, the call fails; Radar never retries it on
the API server. Needs Radar 1.25.0 or later. Details: [API servers that accept the token only through a
proxy](../../../docs/authentication.md#user-token-mode).

### Radar Cloud background services (`radar:system`)

Radar Cloud's alerts worker and timeline puller read as `radar:system`.
`cloud.systemRbac` (default `true`) creates the chart's default read grant:
a chart-owned role aggregated to match `view`, the cluster-read and
integration-read add-ons, and cluster-wide `get/list/watch` on Secrets.
Helm release alerts and Secret changes in the timeline need Secret read;
Helm stores releases as Secrets. The grant includes no writes.

### Radar Cloud automatic Diagnose (`radar:ai:reader`)

Manual Diagnose turns use the person’s Kubernetes identity and usual groups.
The managed Owner groups are reserved for direct Owner cluster requests.

Automatic (alert-triggered) Diagnose runs use username `radar:ai:<org>` and
group `radar:ai:reader` only, a permanent read-only background diagnostic reader.
Never grant this group write permissions; a future write-capable AI identity
needs a separate opt-in group (e.g. `radar:ai:operator`).
`cloud.aiRbac` (default `true`) creates the chart's default grant: a chart-owned
role aggregated to match `view` plus the cluster-read and integration-read
add-ons. With the standard `view` role this grant includes no Kubernetes Secret
permission; it also inherits anything your cluster adds to `view` (ClusterRoles
labelled `rbac.authorization.k8s.io/aggregate-to-view`). It does include pod
logs and ConfigMaps, which may contain sensitive data.

Both values are independent of `cloud.defaultRbac`. They control only the
chart's default grants, not whether features run; Radar Cloud controls whether
Diagnose runs. False or absent creates no default grant and does not remove
customer-created bindings. To narrow the default grants, set the matching value
to false and supply your own read-only bindings for that group. With no grant,
the group has no cluster access; automatic Diagnose has no viewer fallback.

A plain `--reuse-values` upgrade from a chart predating these keys leaves them
absent and creates neither default grant. Set `cloud.aiRbac=true` and/or
`cloud.systemRbac=true` explicitly to create them. Changes made directly to
chart-managed bindings are restored on the next Helm upgrade.

Creating or updating these aggregated roles requires cluster-admin-equivalent
authority or `escalate` on ClusterRoles, in addition to normal chart installation
permissions. Restricted installers can set `cloud.aiRbac=false` and
`cloud.systemRbac=false` and supply their own read-only group bindings.

### Connecting to Argo CD (GitOps deep diff)

Radar's GitOps pages show a Git-rendered desired-vs-live diff when connected to
Argo CD's API. A self-hosted / in-cluster Radar can be given the token
declaratively so it survives pod restarts and needs no interactive Settings paste:

```bash
# A read-only Argo CD account token is enough:
#   argocd account generate-token --account radar
kubectl create secret generic radar-argocd-token -n radar \
  --from-literal=token=$ARGOCD_TOKEN \
  --dry-run=client -o yaml | kubectl apply -f -
helm upgrade --install radar skyhook/radar -n radar \
  --set argocd.url=https://argocd.example.com \
  --set argocd.existingSecret=radar-argocd-token
```

Set `argocd.url` whenever you supply a token, including on upgrade. Providing a token makes the integration
**environment-managed**: read-only in the Settings UI, never written to disk.
Prefer `argocd.existingSecret` over the inline `argocd.token` so the token never
lands in the Helm release state. Rotation requires a pod restart.
If you mount a token file yourself, set both `RADAR_ARGOCD_TOKEN_FILE` and
`RADAR_ARGOCD_URL` in `env`. The chart only emits `argocd.url` and
`argocd.insecureTls` alongside a chart-managed token. See
[docs/gitops.md](../../../docs/gitops.md#provisioning-the-token-per-deployment-shape).

### Connecting to Kubecost 3

Auto mode uses working OpenCost-compatible Prometheus metrics first, then a
Kubecost 3 Aggregator in the connected cluster. Radar tries the Aggregator's
named `tcp-api` port 9004 first. Without an API key, an authentication rejection
can fall back to the same Service's `tcp-api-rbac` port 9008 for SAML/OIDC-enabled
Kubecost. An API key requires an explicit URL. For a federated cluster, configure
the central endpoint and cluster ID as shown below.
Before upgrading, supply `cost.kubecost.url` or remove an unused Secret
reference. This includes deployments pinned to OpenCost metrics. An image-only
upgrade with `RADAR_COST_SOURCE=prometheus` ignores an unpaired key and logs
a warning. Automatic mode stops on an unpaired key before checking OpenCost.
Keep explicit URLs paired with credentials during rollback too. Older images
can resume credentialed discovery if you restore the previous values.

```bash
kubectl create secret generic radar-kubecost -n radar \
  --from-literal=api-key="$KUBECOST_API_KEY" \
  --dry-run=client -o yaml | kubectl apply -f -
helm upgrade --install radar skyhook/radar -n radar \
  --set cost.source=kubecost \
  --set cost.kubecost.url=https://kubecost.example.com/model \
  --set cost.kubecost.clusterId=production-a \
  --set cost.kubecost.existingSecret=radar-kubecost
```

The API key is optional; omit the Secret for an endpoint that intentionally
allows unauthenticated allocation reads. These values are environment-managed
and read-only in Settings. Radar reads current allocation and node costs plus
the retained cluster allocation trend from Kubecost. Workload and application
trend charts remain unavailable for Kubecost.

### Reading another cluster

A Radar Cloud agent can run in one cluster and read another. Add the following
settings to the agent's [Cloud installation](#radar-reading-another-cluster).
Store the target kubeconfig in a Secret in the agent's namespace.

```yaml
cloud:
  enabled: true
  defaultRbac:
    create: false
remoteCluster:
  kubeconfigSecret:
    name: other-cluster-kubeconfig   # Secret in Radar's namespace
    key: config                      # key in the Secret that holds the kubeconfig
disableSelfUpgrade: true      # an upgrade would patch a Deployment in the other cluster
rbac:
  create: false               # Radar does not use its ServiceAccount in this cluster
```

The kubeconfig's server address must work from inside this cluster, and its
identity, such as a ServiceAccount token, needs Radar's permissions in the
cluster it reads.

The pod's `/api/health` probe returns only `status` (`healthy` or `degraded`).
Radar Cloud can request detailed runtime and cluster diagnostics over the tunnel.

Discovery uses the remote cluster's API server. Explicit integration URLs
are dialed directly from the Radar pod. For credentialed Argo CD and Kubecost,
use a trusted endpoint reachable from that pod for the intended cluster.
If no such route exists, remove the credential to use anonymous discovery.

- Discovery never dials the other cluster's Service names, ClusterIPs or Pod IPs. From
  this pod those names resolve in this cluster, so they would reach the wrong
  cluster. Discovered Prometheus, Argo CD, Hubble, Kubecost, Caretta and Calico are reached
  by port-forward, the sealed-secrets certificate through the API server's
  Service proxy, and the Agent Substrate API by port-forward when
  `substrate.api.endpoint` keeps its default. Network traces reach Services
  and Pods through the API server, and skip Ingress, Gateway and ExternalName
  targets that are cluster names or private addresses.
- The identity in the kubeconfig needs Radar's permissions in the other
  cluster, plus `pods/portforward` there for metrics, Argo CD, Kubecost and
  live traffic, the rule `rbac.portForward: true` grants. Without it those
  integrations cannot connect through discovery. Grant all of this with RBAC in the other
  cluster: `rbac.portForward` on this release grants it in this cluster, not
  the one Radar reads.
- Network trace probes of Services and Pods go through the API server's proxy.
  The signed-in person needs `get` on `services/proxy` and `pods/proxy` in the
  other cluster. The chart grants neither by default.
- Port forwarding, the local terminal and context switching are off.
- Don't set `traffic.prometheusUrl`, `argocd.url` or `cost.kubecost.url` to a
  `.svc` address: from this pod it names a Service in this cluster, not the
  one Radar reads. Radar refuses a `substrate.api.endpoint` that names any
  other `.svc` Service.

The Secret is mounted as a directory, so when it is rewritten the new
kubeconfig reaches Radar without a restart. After the API server rejects
Radar's token (HTTP 401), Radar reads the file again each time it retries,
backing off to once every 5 minutes. If the ServiceAccount the kubeconfig logs
in as is deleted and recreated, Radar recovers once the Secret holds a token
for the new one. A rewritten kubeconfig that names another API server is
refused; restart Radar to read a different cluster. Don't set `--kubeconfig`,
`--kubeconfig-dir` or `--remote-cluster` in `extraArgs` as well; the chart
refuses to render.

## Configuration

| Parameter | Description | Default |
|-----------|-------------|---------|
| `replicaCount` | Number of replicas | `1` |
| `mcp.oauth.enabled` | Enable MCP OAuth for a single-replica standalone OIDC deployment. Needs `auth.oidc.redirectURL` as the full `https://` address of `<basePath>/auth/callback` | `false` |
| `image.repository` | Image repository | `ghcr.io/skyhook-io/radar` |
| `image.tag` | Image tag | Chart appVersion |
| `service.type` | Service type | `ClusterIP` |
| `service.port` | Service port | `9280` |
| `basePath` | URL prefix Radar serves under, e.g. `/radar` for no-strip-prefix subpath ingress | `""` |
| `allowedHosts` | Hostnames Radar answers when `auth.mode` is `none`, besides `localhost`, IP addresses and Kubernetes Service names. `<service>.<namespace>`, `ingress.hosts`, `httpRoute.hostnames` and the hosts of `trustedOrigins` are added automatically; list others, such as a custom cluster domain. `*` turns the check off | `[]` |
| `trustedOrigins` | Origins besides Radar's own address that may use Radar's API, including changes and pod terminals, e.g. `http://radar.internal`. Set only if changes fail with "Radar refused this request" because a proxy rewrites `Host` | `[]` |
| `auth.userTokenServer.url` | User-token mode only: `https://` address of an OIDC proxy that gets every call Radar makes with a person's token, instead of the API server. See [Sending people's calls through an OIDC proxy](#sending-peoples-calls-through-an-oidc-proxy) | `""` |
| `auth.userTokenServer.caBundle` | PEM CA certificates Radar trusts for that proxy. Set at most one of `caBundle`, `caBundleExistingConfigMap` and `caBundleExistingSecret`; none uses the system roots | `""` |
| `auth.userTokenServer.caBundleExistingConfigMap` | ConfigMap in Radar's namespace holding those CA certificates. Radar picks up a changed CA without a restart | `""` |
| `auth.userTokenServer.caBundleExistingSecret` | Secret holding those CA certificates, such as a cert-manager one. Radar picks up a changed CA without a restart (within a minute when it's in another namespace) | `""` |
| `auth.userTokenServer.caBundleExistingSecretNamespace` | Namespace of `caBundleExistingSecret` when it isn't Radar's own, such as the proxy's namespace. The chart adds a Role there that lets Radar read only that Secret | `""` |
| `auth.userTokenServer.caBundleExistingKey` | Key holding the PEM in that ConfigMap or Secret | `""` (`ca.crt`) |
| `auth.userTokenServer.tlsServerName` | Name to check the proxy's certificate against, when it differs from the host in `url` | `""` |
| `remoteCluster.kubeconfigSecret.name` | Radar Cloud only. Secret in Radar's namespace holding a kubeconfig for another cluster. See [Reading another cluster](#reading-another-cluster) | `""` |
| `remoteCluster.kubeconfigSecret.key` | Key in that Secret holding the kubeconfig | `config` |
| `debug.image` | Image for ephemeral debug containers and node debug pods. In built-in restricted PodSecurity namespaces, pod debug containers may retry as the target/pod non-root UID, or UID `65532` by default; point at a compatible mirror for air-gapped / private-registry clusters. | `""` (busybox:latest) |
| `listPageSize` | Paginate the initial LIST of high-cardinality kinds (Pods, ReplicaSets) on very large clusters; `0` = off, try `2000`. Only used when the apiserver lacks WatchList streaming. | `0` |
| `ingress.enabled` | Enable ingress | `false` |
| `ingress.className` | Ingress class name | `""` |
| `networkPolicy.enabled` | Create a NetworkPolicy so only the pods in `networkPolicy.from` can connect to Radar; see [Limiting who can reach Radar](#limiting-who-can-reach-radar) | `false` |
| `networkPolicy.from` | NetworkPolicy `from` entries allowed to connect to Radar's port. Empty: nothing can connect | `[]` |
| `httpRoute.enabled` | Enable Gateway API HTTPRoute | `false` |
| `httpRoute.apiVersion` | HTTPRoute API version override | `gateway.networking.k8s.io/v1` |
| `httpRoute.hostnames` | HTTPRoute hostnames | `[]` |
| `httpRoute.defaultTimeout` | Optional request timeout for generated default rule; empty uses Gateway deployment default | `""` |
| `httpRoute.rules` | HTTPRoute rules, passed through unchanged | `[]` |
| `timeline.storage` | Timeline storage (memory/sqlite/postgres) | `memory` |
| `timeline.historyLimit` | Events kept in the timeline with `memory` storage | `10000` |
| `timeline.retention` | Retention (Go duration; `0` disables). Applies to sqlite and postgres. | `168h` |
| `timeline.maxSize` | SQLite max DB + WAL size before oldest events are pruned (`0` disables). Not used for postgres. | `800Mi` |
| `timeline.postgres.existingSecret` | Name of a Secret holding the PostgreSQL DSN (required when `storage=postgres`) | `""` |
| `timeline.postgres.secretKey` | Key within the Secret holding the DSN | `dsn` |
| `persistence.enabled` | Enable PVC for SQLite | `false` |
| `cost.source` | Cost source: `auto`, `prometheus`, or `kubecost`; controls stay editable only when this and the Kubecost URL, cluster ID, and Secret are empty | `""` |
| `cost.currency` | Optional ISO 4217 override for OpenCost/Kubecost values; empty auto-detects, then uses USD | `""` |
| `cost.kubecost.url` | Kubecost 3 Aggregator URL (required with an API key). Blank discovers local `tcp-api:9004` and may fall back to `tcp-api-rbac:9008` without a key; clusters without a local Aggregator need the central URL | `""` |
| `cost.kubecost.clusterId` | Cluster ID filter; blank detects literal `CLUSTER_ID` from the local FinOps Agent/Aggregator | `""` |
| `cost.kubecost.existingSecret` | Secret holding an optional Kubecost service-account API key; setting it disables automatic port-9008 auth bypass | `""` |
| `cost.kubecost.existingSecretKey` | Key within `cost.kubecost.existingSecret`; sent as `X-API-KEY` | `api-key` |
| `traffic.prometheusUrl` | Manual Prometheus/VictoriaMetrics URL (skips auto-discovery) | `""` |
| `traffic.prometheusHeaders` | HTTP headers sent with every Prometheus request (auth-protected backends). Requires `traffic.prometheusUrl` — credentials are never sent to auto-discovered endpoints | `{}` |
| `traffic.prometheusHeadersFromEnv` | Prometheus headers sourced from environment variables, for secret-backed auth headers. Requires `traffic.prometheusUrl` | `{}` |
| `traffic.prometheusSingleCluster` | Assert that the backend is dedicated to this cluster for workload metrics, rightsizing and PVC usage. Replaces automatic matching. [Scope limits](../../../docs/workload-metrics.md#optional-operator-override) | `false` |
| `traffic.prometheusClusterLabels` | Exact cluster label/value constraints for workload metrics, rightsizing, PVC usage and, when `prometheusUrl` is set, the Caretta/Beyla/Istio traffic map, combined with AND. Labels must exist on each affected metric source. Alternative to `prometheusSingleCluster`; leave both unset for automatic matching | `{}` |
| `traffic.beylaJobSelector` | Beyla Live Traffic matcher fragment. Workload charts use it only with an explicit scope override and accept one `job` equality or regex matcher; custom workload jobs are normally discovered automatically | `""` |
| `argocd.existingSecret` | Name of a Secret holding the Argo CD API token (recommended — keeps it out of the release) | `""` |
| `argocd.existingSecretKey` | Key within `argocd.existingSecret` holding the token | `token` |
| `argocd.token` | Inline Argo CD API token (dev only — lands in the release state) | `""` |
| `argocd.url` | Explicit `argocd-server` URL, required with either token source | `""` |
| `argocd.insecureTls` | Skip TLS verification for a self-signed `argocd-server` | `false` |
| `auth.impersonation.mode` | `legacy` or `constrained`: whether Kubernetes holds Radar to a ceiling when it acts as a signed-in person. See [Constrained impersonation](#constrained-impersonation) for `grants` | `legacy` |
| `showSecretsInLogs` | Show logs as they are, without hiding the passwords, keys and tokens Radar recognizes in them. What AI agents read, Helm hook evidence and reports made for sharing are redacted either way | `false` |
| `disableExec` | Turn off pod exec through Radar for everyone on this cluster. See [Turning exec off](#turning-exec-off) | `false` |
| `disableHelmWrite` | Turn off Helm release install, upgrade, rollback and uninstall through Radar for everyone on this cluster (`--disable-helm-write`). Refuses to render with `rbac.helm: true` | `false` |
| `disableSelfUpgrade` | Turn off upgrading Radar from Radar Cloud on this cluster, whatever Radar's RBAC allows (`--disable-self-upgrade`). Radar Cloud offers no one-click upgrade; upgrade with Helm. Refuses to render with `rbac.selfUpgrade: true` | `false` |
| `rbac.secretAccess` | `none` and `manual` remove every Secret read this chart gives Radar's ServiceAccount and `radar:system`, and the reads that share it on objects that can hold credentials inline (VictoriaMetrics, MetalLB BGPPeers, kagent, Kargo ProjectConfigs and ClusterConfigs, External Secrets generators, Logging operator outputs, ClickHouse and Sveltos ClusterReports), and the `rbac.traffic` rule. With `none` Radar never reads Secrets, and signed-in people's Secrets list and Secret pages are read from Kubernetes as them on each request; with `manual` it reads them wherever you grant its ServiceAccount access yourself, for example only in its own and cert-manager's namespaces. See [Hardening Radar's permissions](../../../docs/security-hardening.md#choosing-who-grants-radars-secret-access) | `auto` |
| `rbacOnly` | Install only Radar's RBAC: its ServiceAccount, ClusterRoles and bindings, and the Radar Cloud bindings for people, alerts and AI. No Radar pod, Service or Secret. See [Radar reading another cluster](#radar-reading-another-cluster). Requires `rbac.create: true` | `false` |
| `rbac.create` | `false` renders no Role, ClusterRole or binding, for Radar or for people; you supply them (see Hardening Radar's permissions in the docs). Requires `cloud.defaultRbac.create: false` and `rbac.selfUpgrade: false` | `true` |
| `mcp.execTools` | Opt in to `exec_pod` (`--mcp-exec-tools`); requires pods/exec. With auth off, every reachable client shares Radar’s ServiceAccount permissions. Ignored with `--disable-exec` or `--mcp-read-only` | `false` |
| `mcp.httpTools` | Opt in to in-cluster `curl_service` (`--mcp-http-tools`); requires get services/proxy. With auth off, every reachable client shares Radar’s ServiceAccount permissions. Ignored with disabled or read-only MCP; independent of exec | `false` |
| `usageReporting.enabled` | Anonymous daily usage stats: views, actions and MCP tools used, plus this cluster's version, platform, node-count range and known integrations. Off unless `true`; Radar never asks in a cluster ([what is sent](https://radarhq.io/docs/configuration/usage-stats)) | unset |
| `hideCloudHints` | Hide Radar Cloud tips in the UI. The Radar Cloud button stays | `false` |
| `resources.requests.cpu` | CPU request | `200m` |
| `resources.requests.memory` | Memory request | `256Mi` |
| `resources.limits.cpu` | CPU limit | `2` |
| `resources.limits.memory` | Memory limit. Radar sets `GOMEMLIMIT` to 85% of the container's cgroup limit at startup, so the GC collects harder as it approaches the limit; set `GOMEMLIMIT` under `env` to override. Memory use scales with the namespaces Radar watches (see `rbac.namespaces`) and, for `memory` timeline storage, `timeline.historyLimit` | `1Gi` |
| `env` | Extra environment variables for the Radar container | `[]` |
| `initContainers` | Init containers for the Radar pod. A native sidecar (`restartPolicy: Always`, Kubernetes 1.29+) can go here too | `[]` |

See `values.yaml` for all configuration options.

### Installation-owned settings (OSS)

Shared OSS Settings is read-only. Configure integrations through the values above,
audit policy through `audit.ignoredNamespaces` / `audit.disabledChecks`, and OCI
chart prefixes through `helm.ociSources`. `audit: null` preserves the default system
namespace exclusions; explicitly empty lists include all namespaces and checks.
The chart mounts a versioned, non-secret operator settings ConfigMap read-only and
rolls Radar when it changes. No runtime ConfigMap/Secret writes or extra RBAC are
required. External Secret rotation requires a restart.

Before upgrading, resupply any old UI-written integration settings as Helm values;
Pod-local files are not adopted as deployment configuration. Use matching chart
and image versions. Cloud keeps its existing settings path and does not mount the
OSS operator file. See [installation settings](../../../docs/in-cluster.md#installation-settings)
for examples and run-mode behavior.

### Timeline storage: memory vs sqlite vs postgres

Radar's timeline records every cluster change so you can scrub backwards through "what happened, when." Three backends:

- **`memory`** (default): events live in-process. Lost on pod restart. Lower memory footprint per retention window than SQLite (no indexes, no WAL). Pick this if you only need recent activity (last few hours), don't care about losing history when a pod cycles, or want the simplest setup.
- **`sqlite`**: events persist to a PVC across restarts. Pick this if you want a multi-day audit trail, need to inspect changes that happened while you weren't looking, or run Radar in-cluster long-term. Adds operational concerns: the PVC will fill if retention is unbounded; restarting on a multi-GB DB is slower (more rows to load). Requires `persistence.enabled=true`.
- **`postgres`**: events persist in an externally managed PostgreSQL database. Pick this when you want history to survive pod restarts and rolling updates without attaching a PVC. It does not make Radar multi-replica — informer caches, SSE streams, and exec/port-forward sessions remain per-pod, so `replicaCount` must stay 1. Use a dedicated database per Radar deployment. The DSN must be provided via an existing Kubernetes Secret; Helm never touches the credential.

**Provider-agnostic PostgreSQL setup**:

The chart does not install, configure, or upgrade PostgreSQL. It creates no
PostgreSQL workload, Service, PVC, CRD, or credential Secret. Use any managed
database, PostgreSQL operator, or secret manager. The only requirement is a
Secret in Radar's namespace containing a PostgreSQL DSN under the key selected
by `timeline.postgres.secretKey`.

```bash
kubectl create secret generic radar-postgres -n radar \
  --from-literal=dsn='postgres://radar:password@postgres.example:5432/radar?sslmode=require' \
  --dry-run=client -o yaml | kubectl apply -f -
helm upgrade --install radar skyhook/radar -n radar \
  --set timeline.storage=postgres \
  --set timeline.postgres.existingSecret=radar-postgres \
  --set timeline.retention=720h
```

For an operator or secret manager that supplies a different key, reference that
key instead:

```yaml
timeline:
  storage: postgres
  postgres:
    existingSecret: app-db-credentials
    secretKey: uri
```

The Secret is managed independently of Helm, so credential rotation does not require a Helm upgrade. Restart the Radar Deployment after updating the Secret because Kubernetes does not refresh environment variables in running containers. The same applies to GitOps users: manage the Secret with SealedSecrets / SOPS / External Secrets and reference it via `timeline.postgres.existingSecret`.

**Sizing**: timeline volume depends on cluster size and controller churn. For sqlite, tune `timeline.retention`, `timeline.maxSize`, and `persistence.size` together. Set `timeline.retention=0` to disable age cleanup; keep `timeline.maxSize` enabled for in-cluster SQLite deployments so Radar prunes oldest events before the PVC fills. `maxSize` is ignored for postgres and memory.

`/api/diagnostics` surfaces `timeline.retentionAge`, `timeline.maxStorageBytes`, `timeline.lastCleanupAt`, `timeline.lastCleanupDeletedRows`, `timeline.lastCleanupError`, and `timeline.storageBytes` so you can confirm cleanup is keeping up without tailing logs.

## RBAC

The chart creates a ClusterRole with read-only access to common Kubernetes resources.

Grant changes take effect when the Radar pod restarts: Radar decides what it can
read at startup and keeps serving objects it already cached after a grant is
removed. `helm upgrade` rolls the pod whenever `rbac` values change. If you change
Radar's RBAC outside Helm, restart Radar.

### Sveltos registration Secrets

Anyone who sees a registration in Radar’s resource list can see its API host, path hash and CA
fingerprints. Without sign-in this includes anyone who can reach Radar.
Registration editors can point Radar at any Secret it can read in the same namespace.
Lookup results can reveal whether a Secret has several keys, whether a selected key
contains a kubeconfig and which certificates a CA bundle contains. Limit Radar’s
Secret grants in namespaces where editors should have no such access.
`rbac.secretAccess: none` stops these lookups along with every other Secret read by
Radar itself.
See [registration destinations](../../../docs/integrations.md#which-cluster-a-registration-points-to).

With `rbac.secretAccess: manual`, bind a Role like this one to Radar's
ServiceAccount in each registration namespace. Use the actual Secret names.
Radar can fetch each by name without list or watch permission. A named grant
allows Radar to read the entire Secret. Keep these grants outside the chart.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: radar-registration-reader
  namespace: fleet
rules:
  - apiGroups: [""]
    resources: ["secrets"]
    verbs: ["get"]
    resourceNames: ["spoke-a-sveltos-kubeconfig", "spoke-b-kubeconfig", "spoke-c-ca"]
```

### What each access setting grants

<!-- Radar Hub links to this heading's anchor; keep the heading or update the link there. -->

Most access settings mean one thing without authentication and another with
it, because with `auth.mode` other than `none`, or with Radar Cloud, Radar acts
as each signed-in person. `helm install` prints the settings in your values
that don't do what they would without it, under "Access settings to review".

| Setting | Without auth or Radar Cloud | With auth or Radar Cloud |
|---------|-----------------------------|--------------------------|
| `rbac.secrets` | Radar's ServiceAccount reads Secrets in every namespace, for the Secrets list and the Helm releases view | Does nothing. Under `rbac.secretAccess: auto` the ServiceAccount reads Secrets anyway, so its cache can hold them, and each person sees only what their own RBAC allows. Use `rbac.secretAccess` to change it |
| `rbac.helm` | Radar's ServiceAccount gets create, update, patch and delete on every resource type, plus Secret read, because Helm runs as it. Anyone who can reach Radar can use this | Radar's ServiceAccount gets no write grant. The chart publishes the `radar-helm` ClusterRole, which can create CRDs, Namespaces and other cluster-scoped objects, and `radar-helm-admin`, which can change RBAC, admission webhooks and APIServices, so it amounts to cluster admin. People use them as themselves. With Radar Cloud's bindings (`cloud.defaultRbac.create`), Owners and Members get `radar-helm` and Owners `radar-helm-admin`, per `cloud.defaultRbac.helm`; otherwise bind them yourself. Charts with only namespaced objects need neither, only namespaced write access |
| `rbac.podExec` | Radar's ServiceAccount gets `pods/exec`, for terminals, file browsing, database sessions and MCP `exec_pod` | Grants the ServiceAccount `pods/exec`, which Radar doesn't use: shells run as each person. Does nothing in user-token mode or with `disableExec: true` |
| `rbac.portForward` | Radar's ServiceAccount gets `pods/portforward`, for Radar's own tunnels to services it reads. Radar running in a pod tunnels only to Hubble and Calico Goldmane, when it can't reach their Service; it reaches Prometheus, Argo CD, Kubecost, Caretta and Agent Substrate through their Service only, so a blocked path to those needs the network fixed or a configured address, not this. A Radar reading this cluster through a kubeconfig (`rbacOnly`) tunnels to all of them. People can't port-forward through Radar running in a pod | The same, for Radar's own tunnels. Does nothing in user-token mode. Radar Cloud's commands set it to `true` there too, and an existing release keeps its stored value, so switching the release to `impersonate` grants `pods/portforward` whenever the stored value is `true` |
| `rbac.traffic` | Reads the `hubble-relay-client-certs` and `whisker-backend-key-pair` Secrets, for Hubble and Calico Goldmane over TLS. Dropped under `rbac.secretAccess: none` or `manual`. Setting it `false` doesn't remove Secret read other settings grant | The same |
| `rbac.viewRBAC`, `rbac.viewWebhooks`, `rbac.viewAdmissionPolicies` | Let Radar read RBAC objects, webhook configurations, or admission policies, for everyone who reaches Radar | Do nothing: these reads are granted anyway, and each person sees what their own RBAC allows |
| `rbac.viewNodeRuntime` | Radar's ServiceAccount gets `nodes/proxy`, and upgrade-impact checks read kubelet metrics and configuration through it | Grants the ServiceAccount `nodes/proxy`, which Radar doesn't read through: each person needs it on their own identity |
| `rbac.selfUpgrade` | Grants a Role that only upgrades from Radar Cloud use | With Radar Cloud, lets Radar Cloud owners upgrade Radar from Radar Cloud. With auth alone, grants a Role nothing uses. In an `rbacOnly` install it does nothing: no Radar runs there to upgrade |

With `rbac.create: false` the chart creates no roles or bindings: Radar has
only the access you grant its ServiceAccount, and Radar Cloud people only what
you bind to their groups. With `rbac.namespaces`, the grants above are bound
with RoleBindings in the listed namespaces, which grant only namespaced
resources, so their cluster-scoped part falls away: `rbac.viewNodeRuntime` does
nothing (`nodes/proxy`), `rbac.viewWebhooks` and `rbac.viewAdmissionPolicies`
grant nothing (their objects are cluster-scoped), `rbac.viewRBAC` covers Roles
and RoleBindings but not ClusterRoles and ClusterRoleBindings, and the Helm roles
can't create CRDs, Namespaces or other cluster-scoped objects, so a chart that
brings any fails. `rbac.selfUpgrade` still grants its Role, but upgrading also
needs `list` on Secrets in Radar's own namespace, which isn't one of the listed
namespaces with auth or Radar Cloud. Grant that yourself to keep upgrades from
Radar Cloud; the same holds under `rbac.secretAccess: manual`.

Radar Cloud also reads as two background identities: `radar:system`, for alerts
and the timeline, with Secret read under `rbac.secretAccess: auto`, and
`radar:ai:reader`, for automatic Diagnose. `cloud.systemRbac: false` and
`cloud.aiRbac: false` remove the chart's bindings for them. See
[Radar Cloud background services](#radar-cloud-background-services-radarsystem).

### Values the chart refuses

The application deployment requires `argocd.url` with either `argocd.token` or
`argocd.existingSecret`, and `cost.kubecost.url` with `cost.kubecost.existingSecret`.
Custom environment variables are validated by Radar at startup.

The chart refuses to render values it can't honour, and lists every problem in
one message. The checks for `auth.impersonation.mode: constrained` (see
"Constrained impersonation" below) run separately, after these, and stop at
the first problem. The chart checks values even when schema validation is skipped
(`--skip-schema-validation`, or a GitOps tool set to skip it):

- A boolean given as a string, such as `--set-string rbac.helm=false`, where
  the chart reads it (an RBAC switch only with `rbac.create`). With schema
  validation on, the schema refuses most such strings anywhere first. Parts of
  the chart read any non-empty string as `true`. A release whose stored values
  hold such a string fails its next upgrade until the value is a real `true`
  or `false`, such as `helm upgrade --reuse-values --set rbac.viewRBAC=false`
  for a stored `"false"`, or fix
  the values file your GitOps tool applies.
- A misspelled key in a block of switches, such as
  `cloud.defaultRbac.helm.owneradmin`: the switch it meant would keep its
  default. So is a key at the top level or under `rbac` or `cloud` that
  differs from a setting only by case or a trailing "s", such as
  `rbac.secret` or `rbac.namespace`, or that belongs in the other of `rbac`
  and `cloud`; the error names the setting it probably meant. A release whose
  stored values hold such a typo fails its next upgrade until the key is
  fixed. Other unknown keys still pass, since stored values can hold keys of
  older charts.
- An `rbac.secretAccess`, `auth.mode`, `auth.kubernetesCredentials`,
  `auth.impersonation.mode` or `timeline.storage` the chart doesn't know (the chart would read an
  unknown impersonation mode as `legacy`), a `basePath` that isn't a string, and `rbac.namespaces` entries that aren't namespace names or are
  listed twice.
- Settings that contradict each other, such as `rbac.secrets: true` with
  `rbac.secretAccess: none`, or `auth.mode: oidc` with Radar Cloud, which Radar
  refuses at startup.
- A flag in `extraArgs` that decides what one of the chart's settings decides
  about access, sign-in or Radar Cloud, whatever value it gives, even the one
  the chart already uses: the setting is the one place to change it. The error
  says what to change: remove the flag, and if Radar reads a different value
  from it now, give the setting that value in the same upgrade, so Radar ends
  up doing what it does today. The chart checks every entry, wherever it
  stands. An entry whose flag name comes from a `$(VAR)`, which Kubernetes
  fills in, is refused, and so is a `$(VAR)` as an entry of its own, since
  either could expand into one of these flags; a flag's value can still come
  from one, as in `--prometheus-url=$(PROMETHEUS_URL)`, or as the entry right
  after a flag written without its value. The flags, and where
  each is refused:
  - `--disable-exec`, `--disable-helm-write`, `--disable-self-upgrade`, where
    the setting turns them on. Where it doesn't, they only turn more off and
    aren't checked.
  - `--secret-access`, where `rbac.secretAccess` is `none` or `manual`.
  - `--auth-k8s-credentials`, always: `auth.kubernetesCredentials` also
    decides the RBAC the chart renders.
  - `--auth-k8s-user-token-server`, `--auth-k8s-user-token-ca-file` and
    `--auth-k8s-user-token-tls-server-name`, always: `auth.userTokenServer`
    decides where people's tokens go.
  - `--auth-mode`, with Radar Cloud, where the flag changes nothing or, with
    `oidc`, stops Radar at startup. Without Radar Cloud it is refused where the
    chart renders RBAC (`rbac.create`), since that RBAC follows `auth.mode`, and
    where `auth.mode` isn't `none`, since the chart then passes the flag itself:
    set `auth.mode` to the mode Radar should use and remove the flag in the
    same upgrade. With neither, sign-in set through `extraArgs` isn't checked.
  - `--cloud-url`, except with an enrollment key, and `--cloud-hub-url` and
    `--cloud-enrollment-key-file`, except with Radar Cloud and a token: Radar
    ignores the other mode's address and key file (with a token, only while
    the token isn't empty), and otherwise sends its credential wherever they
    point. These are refused without
    `cloud.enabled` too, since Radar connects without it.
  - `--cloud-token` and `--cloud-insecure-skip-verify`, with Radar Cloud on.
    Without an address Radar reads no token.
  - `--cluster-name` with Radar Cloud and a token, where it is the ID Radar
    Cloud knows the cluster by. Move the value Radar gets, as Helm renders it:
    `cloud.clusterName` doesn't fill in `{{ }}`, so
    `--cluster-name={{ .Release.Name }}` becomes the release name itself.
  - `--namespace-scope` and `--rbac-namespaces` where `rbac.namespaces` is
    set, and `--kubeconfig`, `--kubeconfig-dir` and `--remote-cluster` where
    `remoteCluster.kubeconfigSecret` is.
- The same through `env`, where Radar reads a variable as its flag's default:
  `RADAR_AUTH_K8S_CREDENTIALS`, `RADAR_AUTH_K8S_USER_TOKEN_SERVER`,
  `RADAR_AUTH_K8S_USER_TOKEN_CA_FILE`, `RADAR_AUTH_K8S_USER_TOKEN_TLS_SERVER_NAME`,
  `RADAR_CLOUD_URL`, `RADAR_CLOUD_HUB_URL`,
  `RADAR_CLOUD_TOKEN`, `RADAR_CLOUD_ENROLLMENT_KEY_FILE` and
  `RADAR_CLOUD_INSECURE_SKIP_VERIFY` are refused where their flag is, whatever
  their value, except where the chart passes that flag itself, which Radar
  reads over the variable: with Radar Cloud on, the address and key-file
  flags, and `--cloud-insecure-skip-verify` where `cloud.insecureSkipVerify`
  skips. An empty value sets no default and is accepted, except where the
  chart sets that variable itself and the empty one would replace it:
  `RADAR_CLOUD_TOKEN` with a token, `RADAR_AUTH_K8S_CREDENTIALS` in
  user-token mode, and the `RADAR_AUTH_K8S_USER_TOKEN_*` variables
  `auth.userTokenServer` sets.
  `RADAR_CLOUD_MODE`, `RADAR_IMPERSONATION_MODE`, `RADAR_CLOUD_OWNER_ACCESS`
  and `RADAR_CLOUD_OWNER_ACCESS_SETUP` are refused: the chart sets them along
  with the RBAC they need.
- A `cloud.url` or `cloud.hubURL` that is plainly not the address Radar needs:
  another scheme or no host, and for `cloud.hubURL` credentials, a query or a
  fragment, a path that ends in `/api` or holds anything but plain parts, or
  `http://` to a host that isn't loopback.
  Radar checks the rest, such as the port, before connecting. An address that
  contains a `$(VAR)`, which Kubernetes fills in before Radar starts, is left
  to Radar's own check. To keep the address in a Secret, set
  `cloud.url: $(TUNNEL_URL)` and add `TUNNEL_URL` to `env` with
  `valueFrom.secretKeyRef`.
- A block Radar's templates read, such as `service`, set to null or missing
  from values Helm reused from an older chart, or set to something other than
  a block. A block no template reads with your values, such as `probes` in an
  `rbacOnly` install, `auth.oidc` with `auth.mode=none` or
  `rbac.additionalRules` with `rbac.create=false`, isn't checked by the chart
  (the schema still checks a block that is present). Add the block from this chart's
  `values.yaml`. `--reset-then-reuse-values` would add it too, but would also
  turn on settings newer charts added, such as `cloud.systemRbac`.
- A value in the wrong place that could be a credential is never repeated in
  the chart's own errors: they quote only words a setting itself uses, such as
  `false` or `proxy`, name a flag without its value, and otherwise name the
  type. The release a release-style `image.tag` starts with is repeated. The
  constrained impersonation checks name the grants, namespaces and rules they
  refuse, and the whole `image.tag`.
  Helm's own errors can quote a value: its schema check, `tpl`, which
  reads `extraArgs` and quotes an argument with an unclosed `{{`, and, with
  the schema skipped, a string where a list belongs, such as `allowedHosts`. Helm's schema check runs first and can quote a value that doesn't
  match a pattern, such as an `rbac.namespaces` entry.

Problems with a value's type or shape are listed first, on their own: the
other checks read values the way the templates do. Fix those, and the chart
then checks how the settings fit together.

### Radar reading another cluster

When Radar runs in one cluster and reads another through
`remoteCluster.kubeconfigSecret` (see [Reading another cluster](#reading-another-cluster)),
Radar's own access and every Radar Cloud person's access are then checked by the
cluster it reads, so the RBAC has to exist there, not where the Radar pod runs.

Install the chart twice:

- In the cluster Radar reads, with `rbacOnly: true`, `cloud.enabled: true` and the
  `rbac` and `cloud.defaultRbac` choices you want people to get. No Radar Cloud
  key or token goes here. Point the kubeconfig at the ServiceAccount this
  creates, or at an identity bound to the same ClusterRole.
- Where the Radar pod runs, with `remoteCluster.kubeconfigSecret`,
  `cloud.enabled: true` and your usual Radar Cloud connection settings, so this
  pod joins Radar Cloud. Keep the key or token in a Secret here through
  `existingSecret`: the chart refuses them in the `rbacOnly` install. Also set `rbac.create: false` and
  `cloud.defaultRbac.create: false`, so the people bindings aren't also created
  in the cluster Radar doesn't read. Leave `rbac.selfUpgrade` at `false`: Radar
  turns upgrades from Radar Cloud off while it reads another cluster, so the
  Role would go unused.

Set `rbac.namespaces` and `rbac.secretAccess` to the same values in both
installs: the first install turns them into permissions, the second into Radar's
own settings.

Radar reaches discovered Prometheus, Argo CD and Kubecost services by
port-forwarding through that cluster's API server, so set `rbac.portForward: true`
on the `rbacOnly` install. Without it, metrics show "port-forward denied". The
install where the pod runs creates no RBAC, so setting it there does nothing.

For constrained impersonation, set `auth.impersonation.mode: constrained` on
both installs: the `rbacOnly` install creates the ceiling, and the install where
the pod runs tells Radar to use it. Put the grants on the `rbacOnly` install
only. Constrained mode refuses `rbac.portForward: true`, so set it to `false` on
the `rbacOnly` install. The integrations Radar reaches by port-forward then
don't connect through discovery.

### Limit Radar to selected namespaces

Set `rbac.namespaces` to keep Radar inside a list of namespaces:

```yaml
rbac:
  namespaces: [app, billing]
```

Radar's ClusterRole is then bound by a RoleBinding in each listed namespace instead of cluster-wide, so its ServiceAccount can read only there. Radar never caches anything outside the list, so nothing from other namespaces reaches the UI, MCP or Radar Cloud. With `cloud.enabled`, every Radar Cloud binding (the owner, member and viewer tiers, `radar:system` and `radar:ai:reader`) also becomes a RoleBinding in the same namespaces: people keep their usual role inside the list and get none outside it.

What else changes:

- Nodes, PersistentVolumes, StorageClasses, CRDs and other cluster-scoped views show no access. A CRD installed after Radar starts is picked up when Radar restarts.
- One ClusterRole stays cluster-wide, named after the release with a `-cluster` suffix (`radar-cluster` for a release named `radar`): access reviews, and with auth or Radar Cloud, impersonation. Impersonation cannot be limited to namespaces; each impersonated request is still bounded by that person's RBAC.
- Cluster-scoped rules in `rbac.additionalRules` have no effect, because that ClusterRole is bound per namespace.
- `rbac.selfUpgrade` still grants get and patch on Radar's own Deployment in its namespace.

Limits:

- RBAC grants add up. A binding created outside the chart for `radar:member`, a `radar:user:<id>` group or an identity-provider group still applies to writes made through Radar.
- `edit` and `admin` in a listed namespace let people run pods as any ServiceAccount there, so a privileged ServiceAccount in a listed namespace reaches beyond the list.
- Prometheus, OpenCost, Kubecost and Hubble are not limited by RBAC. Radar shows what those backends return, which can cover the whole cluster.
- Set the list at install. Narrowing an install that already reported to Radar Cloud does not remove what Radar Cloud holds: people with access to every listed namespace can still see history from namespaces that left the list, and alerts there resolve.
- If Radar's ServiceAccount cannot read a listed namespace when Radar starts (its RoleBinding is missing, say), or cannot read a kind there that it reads in the other listed namespaces, Radar reports its view as incomplete and Radar Cloud stops evaluating alerts for the cluster. As with any grant change, Radar notices a removed grant only when it restarts.
- Radar's ServiceAccount must not be able to list namespaces cluster-wide. If a binding added outside the chart lets it, Radar logs a warning and is not limited.

The chart refuses Radar's own namespace in the list when auth or Radar Cloud is on, since people with access there could use Radar's ServiceAccount, which can impersonate anyone. It also refuses an empty list, `cloud.defaultRbac.nodeOps`, and `--namespace-scope` or `--rbac-namespaces` in `extraArgs`.

### Constrained impersonation

With sign-in on (`auth.mode` proxy or oidc) or Radar Cloud, Radar acts as each person by impersonating them. By default (`auth.impersonation.mode: legacy`) Radar may impersonate anyone and do anything that person can, up to cluster-admin.

In constrained mode you set a ceiling and Kubernetes enforces it: every request Radar sends as a person must pass both the ceiling and that person's own permissions. Radar can't go past the ceiling, even for an admin. An admin who can delete namespaces with their own credentials can't delete one through Radar unless the ceiling names it.

Requirements: Kubernetes 1.36 or later (or 1.35 with the `ConstrainedImpersonation` feature gate on), Radar 1.24.0 or later, and `auth.kubernetesCredentials: impersonate`.

Reading is always on. Everything else is a grant: a capability allowed in a list of namespaces. Grants are a map keyed by a name you pick, so values files merge grant by grant.

```yaml
auth:
  mode: oidc
  impersonation:
    mode: constrained
    grants:
      prod:
        allow: [operate]
        namespaces: [shop, payments]
      staging:
        allow: [edit, secrets]
        namespaces: [staging]
      gitops:
        allow: [operate]
        namespaces: [argocd]
      platform:
        allow: [nodes]            # no namespaces: cluster-wide
```

Grant in the namespace where the object you act on lives: `argocd` for Argo CD Applications, `velero` for Velero schedules and backups. The ceiling checks only Radar's request; what the controller then does, it does with its own account (see [What it doesn't promise](#what-it-doesnt-promise)).

#### Capabilities

| Capability | What Radar may do as a person | Risk it carries |
|---|---|---|
| read (always on) | The reads Radar makes as the person: logs, Helm lists, revisions, metrics, upgrade impact, node details, permission checks, discovery and API schema. Never Secret values, and never "read everything" | Reads what the person can read, within that list |
| `operate` | Restart, scale, roll back, set image, pause and resume, CronJob trigger and suspend, pod evict, network-trace probes, the actions of Argo CD, Flux, Argo Rollouts, Argo Workflows, Velero, CloudNativePG and Kargo, cert-manager Renew now, Kueue Workload stop and resume, KEDA pause and resume, External Secrets Sync now, Velero backup details (logs, resource list, volumes), and the Agent Substrate token for people who may mint it | Code runs in those namespaces as any ServiceAccount there (pod template patches, Jobs, Workflows). Network-trace probes go through the service and pod proxy and can reach any HTTP endpoint in the namespace. In Velero's namespace, downloading whole backups, Secrets included; in Substrate's namespace, Substrate's full power |
| `edit` | `operate`, plus YAML apply, edit, delete and dry-run on the built-in catalogue (below) and on the CRD groups of the `rbac.crdGroups` collections that are on, except the [kinds that can hold credentials](#kinds-that-can-hold-credentials) | Creating objects, including Pods with any ServiceAccount there |
| `shell` | Pod terminals, the file browser, pod debug containers, CloudNativePG sessions | Code runs in any pod there |
| `secrets` | Secret values: the Secret page and YAML, pod environment values from Secrets, Helm values, status and history, the Cluster API kubeconfig, CloudNativePG certificate expiry. With `edit`, also changing the [kinds that can hold credentials](#kinds-that-can-hold-credentials), such as MetalLB BGPPeers. Off unless granted | Reads every Secret, and every object of those kinds, the person can read there |
| `nodes` | Cordon, uncordon and drain. Cluster-wide: list no namespaces | Can disrupt the cluster |
| `node-debug` | Node debug pods in `default`. Radar Cloud also requires the owner role. Cluster-wide: list no namespaces | Root on every node |

Helm install, upgrade, rollback and uninstall need `edit` and `secrets` in the same namespace: Helm stores releases in Secrets, so the chart adds create, update and delete on Secrets (`<release>-ceiling-helm`) where both meet. That can create Secrets of any type, including ServiceAccount token Secrets, which gives no more than `edit` already does. Charts that create ServiceAccounts or RBAC are refused: neither is in the catalogue. Destroying a CloudNativePG instance deletes or detaches its PVCs, so it needs `edit`. Port-forward stays off in constrained mode.

<a id="kinds-that-can-hold-credentials"></a>
Some custom resources can hold a password, token or key in their own spec, so changing one through Radar takes more than `edit`. Creating, changing or deleting one needs `edit` and `secrets` in the same namespace, through the same `<release>-ceiling-helm` role. `edit` alone reaches none of them. Viewing is not limited the way Secret values are: Radar's lists, detail pages and YAML show these objects, values included, to anyone whose own Kubernetes permissions can read that kind, with or without `secrets`. Each is covered only while its `rbac.crdGroups` collection is on:

| Collection | Kinds that need `secrets` | Kinds `edit` covers in the same API group |
|---|---|---|
| `metallb` | `bgppeers` (`metallb.io`) | `ipaddresspools`, `l2advertisements`, `bgpadvertisements`, `configurationstates`, `servicel2statuses`, `servicebgpstatuses` |
| `kagent` | `remotemcpservers`, `modelconfigs`, `harnesses`, `sandboxtemplates` (`api.kagent.dev`) | `agents`, `agenttemplates`, `modelproviderconfigs`, `egresspolicies` |
| `externalSecrets` | `fakes`, `generatorstates`, `webhooks`, `clustergenerators` (`generators.external-secrets.io`) | The other generators Radar reads, such as `passwords` and `ecrauthorizationtokens` |
| `loggingOperator` | `outputs`, `clusteroutputs`, `syslogngoutputs`, `syslogngclusteroutputs` (`logging.banzaicloud.io`) | `loggings`, the flow kinds, `fluentbitagents`, `fluentdconfigs`, `syslogngconfigs`, `axosyslogs`, `loggingroutes` |
| `clickhouse` | `clickhouseinstallations`, `clickhouseinstallationtemplates`, `clickhouseoperatorconfigurations` (`clickhouse.altinity.com`) | `clickhousebackups`, `clickhousebackupschedules`, `clickhouserestores` |
| `sveltos` | `clusterreports`, `clusterconfigurations` (`config.projectsveltos.io`), `configurationbundles`, `healthcheckreports`, `eventreports` (`lib.projectsveltos.io`) | `clusterprofiles`, `profiles`, `clustersummaries` (config), `sveltosclusters`, `sets`, `clustersets`, `classifiers`, `managementclusterclassifiers`, `classifierreports`, `managementclusterclassifierreports` (lib) |
| `kargo` | `projectconfigs`, `clusterconfigs` (`kargo.akuity.io`) | `stages`, `freights`, `promotions`, `warehouses`, `projects`, `promotiontasks`, `clusterpromotiontasks`, `promotionrequests`, `targets` |
| `trivy` | `exposedsecretreports` (`aquasecurity.github.io`) | Every other Trivy report |

Sveltos `clusterconfigurations` need the same protection because they list other teams’ deployments. The collector gets single ClusterConfigurations with the Sveltos group enabled and reads ClusterReports only with the Secrets grant. Signed-in viewers need their own access to each kind.

In these API groups `edit` covers only the kinds in the last column, not every kind in the group: Kubernetes RBAC can't allow a whole group and leave one kind out. A kind in neither column, such as a MetalLB `Community`, can't be changed through Radar in constrained mode unless you add it with `extraRules`, which apply in every namespace. Their subresources, such as `/status`, are left out too. `clustergenerators`, and Kargo's `clusterconfigs`, `projects` and `clusterpromotiontasks`, are cluster-scoped, so a grant in a namespace doesn't reach them. The other API groups of these collections, such as `external-secrets.io`, are covered by `edit` as a whole.

The catalogue: `configmaps`, `endpoints`, `persistentvolumeclaims`, `pods`, `replicationcontrollers`, `services`; `deployments`, `daemonsets`, `replicasets`, `statefulsets` (apps); `horizontalpodautoscalers` (autoscaling); `jobs`, `cronjobs` (batch); `poddisruptionbudgets` (policy); `ingresses`, `networkpolicies` (networking.k8s.io). RBAC, ServiceAccounts, Secrets, webhooks, CRDs and terminal or proxy access are never in it, and neither are built-in groups a collection names (`resource.k8s.io`, `apiregistration.k8s.io`).

#### What each page needs

| Page or feature | Needs | When refused |
|---|---|---|
| Restart, scale, rollback, set image, pause | `operate` | Disabled, naming `operate` and the namespace |
| YAML edit, apply, delete | `edit` | Same |
| Helm install, upgrade, rollback, uninstall | `edit` + `secrets` | Same, naming what is missing |
| Argo CD, Flux, Rollouts, Velero, CloudNativePG, Kargo actions | `operate`, where the object lives | Same |
| cert-manager Renew now | `operate` | Disabled, saying it is not enabled for Radar on this cluster |
| Kueue Workload stop and resume, KEDA pause and resume | `operate` | Disabled, saying it is not enabled for Radar on this cluster |
| External Secrets Sync now | `operate` | Same |
| Velero backup details (logs, resource list, volumes) | `operate` in Velero's namespace | Refused, naming `operate` and the namespace |
| Agent Substrate actors, templates, worker status and actor logs (from Substrate's API) | `operate` in `ate-system` | Same. WorkerPools come from Kubernetes and need nothing |
| Terminals, pod debug | `shell` | Same |
| Cordon, drain | `nodes` | Same |
| Node debug | `node-debug` and, in Radar Cloud, the owner role | **Debug Shell** is hidden |
| YAML edit, apply, delete of a [kind that can hold credentials](#kinds-that-can-hold-credentials) | `edit` + `secrets` | Refused, naming what is missing |
| Secret detail page and YAML | `secrets` | Values hidden, with the reason |
| Pod environment values from Secrets | `secrets` | Secret and key shown, not the value |
| Helm values, status, history | `secrets` | The Helm list comes from object labels, as [without access to Secrets](../../../docs/helm.md#without-access-to-secrets) |
| Cluster API kubeconfig download | `secrets` | Withheld, with the reason |
| Logs, upgrade impact (except the two rows below), node details | read | Never refused by the ceiling |
| Upgrade impact's kubelet checks (kubelet metrics and configuration) | Not collected in constrained mode | Not collected, with the reason |
| Upgrade impact's Helm manifest check (stored Helm release manifests) | `secrets` in each release's namespace, since Helm stores releases in Secrets | That check reads unknown, naming `secrets` and the namespaces |
| Topology, timeline, issues, search, audit, resource lists (the Secrets list included) | none | Unchanged: these read Radar's own cache |

#### Use cases

| Use case | `grants:` |
|---|---|
| Look but don't touch: people browse, read logs and Helm lists; nobody changes anything through Radar | `{}` |
| Day-to-day operations in production: restart, scale and roll back in shop and payments, no YAML edits | `prod: {allow: [operate], namespaces: [shop, payments]}` |
| Full editing in staging, operations only in production | `staging: {allow: [edit, secrets], namespaces: [staging]}` · `prod: {allow: [operate], namespaces: [shop, payments]}` |
| Terminals only where debugging is allowed | `prod: {allow: [operate], namespaces: [shop, payments]}` · `debug: {allow: [shell], namespaces: [shop]}` |
| Sync Argo CD apps. `operate` in `argocd` can also change Argo CD's own workloads, so treat it as Argo CD's full power | `gitops: {allow: [operate], namespaces: [argocd]}` |
| Teams run Helm in their own namespaces | `team-a: {allow: [edit, secrets], namespaces: [team-a]}` |
| Trigger Velero backups and read their logs and resource lists | `backups: {allow: [operate], namespaces: [velero]}` |
| Read Agent Substrate's actors and templates | `substrate: {allow: [operate], namespaces: [ate-system]}` |
| Platform team drains and cordons nodes | `platform: {allow: [nodes]}` |
| Platform team also debugs nodes as root | `platform: {allow: [nodes, node-debug]}` |
| Radar Cloud: Hub users operate a customer cluster, and Hub can never go past what the customer allowed | The same grants, in the agent's values next to `cloud.enabled: true` |

#### Namespaces that come and go

Each namespace in a grant gets a RoleBinding, so it must exist when you install or upgrade; a missing one fails with Kubernetes' `namespaces "x" not found`. RBAC can't say "every namespace except kube-system", and Radar can't create bindings for new namespaces itself without the power to write RBAC, which is what the ceiling takes away.

For namespaces created on the fly, bind them with your platform's own tools. The capability roles have stable names, `<release>-ceiling-operate`, `-edit`, `-shell`, `-secrets` and `-helm`, and are rendered even when no grant uses them. A RoleBinding in the new namespace to one of them, for Radar's ServiceAccount, is all a grant does:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: radar-ceiling-operate
  namespace: team-b             # the new namespace
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: radar-ceiling-operate   # <release>-ceiling-<capability>
subjects:
  - kind: ServiceAccount
    name: radar                 # Radar's ServiceAccount
    namespace: radar            # Radar's namespace
```

A Kyverno generate rule or your namespace provisioning can create it. `-edit` already includes everything in `-operate`; for Helm, or to change the kinds that can hold credentials, bind `-edit`, `-secrets` and `-helm`.

#### What the chart renders

- No plain `impersonate` grant anywhere: Kubernetes falls back to it when the ceiling refuses, which would bypass the ceiling. Upgrading from legacy rewrites the same ClusterRoles without it.
- `<release>-ceiling-cluster` (ClusterRole and ClusterRoleBinding): who Radar may act as (`impersonate:user-info` on users and groups), discovery and API schema, the startup check (a SelfSubjectReview as `radar:impersonation-probe`), cluster-scoped reads, `/metrics`, `clusterScoped` and `extraRules`.
- `<release>-ceiling-read`: namespaced reads, bound like Radar's own role (cluster-wide, or in `rbac.namespaces`). The rule data, with the code each entry comes from, is in [`files/impersonation-ceiling.yaml`](files/impersonation-ceiling.yaml).
- One ClusterRole per capability: `-operate`, `-edit`, `-shell`, `-secrets`, `-helm`, `-nodes` and `-node-debug`.
- One RoleBinding per namespace and capability, however many grants list it. A namespace with `edit` gets no `-operate` binding; one with `edit` and `secrets` also gets `-helm`.
- `-secrets` also holds get and list on the [kinds that can hold credentials](#kinds-that-can-hold-credentials), and `-helm` their writes.
- `nodes`: a ClusterRoleBinding to `-nodes`.
- `node-debug`: a RoleBinding to `-node-debug` in `default`, where Radar creates node debug pods.
- Every write rule also allows `get` on the same types: Radar reads an object before it changes or deletes it.
- The Radar container gets `RADAR_IMPERSONATION_MODE=constrained`. Legacy renders exactly as before.
- With `rbac.create: false` none of this is rendered: you create the ceiling's roles and bindings yourself, and without them every request Radar makes as a person is refused. The chart refuses `grants`, `extraRules` and `clusterScoped` there, since it can't create them. Render the ceiling with your grants and apply it your way, then render it again on every Radar upgrade, since what Radar reads as a person changes between versions:

  ```bash
  helm template radar skyhook/radar -n radar -f values.yaml \
    --set rbac.create=true --show-only templates/clusterrole-impersonation.yaml > radar-ceiling.yaml
  ```

#### What the chart refuses in constrained mode

- `auth.kubernetesCredentials: user-token`, or no sign-in and no Radar Cloud.
- A grant with an unknown capability, with `read` (always on), or with nothing in `allow`.
- `nodes` or `node-debug` with namespaces, or a namespaced capability (`operate`, `edit`, `shell`, `secrets`) with none.
- `shell` or `node-debug` in a grant when `disableExec` is true.
- A namespace that is Radar's own, or outside `rbac.namespaces` when that is set; `node-debug` when Radar runs in `default`, where node debug pods are created, or when `rbac.namespaces` is set without `default`.
- A rule with the verb `impersonate` or a wildcard verb in `rbac.additionalRules` or `extraRules`; any other `impersonate…` verb in `rbac.additionalRules`; an `extraRules` verb that isn't `impersonate-on:user-info:<verb>`.
- An `rbac.additionalRules` rule in the core group or every group on an `exec`, `attach`, `portforward` or `proxy` subresource, or on every resource. Other `rbac.additionalRules` are Radar's own access and sit outside the ceiling.
- A `clusterScoped` entry naming a built-in namespaced type or a subresource of one.
- ServiceAccount grants that would get around the ceiling: `rbac.podExec`, `rbac.portForward`, `rbac.selfUpgrade`, `rbac.viewNodeRuntime`, `rbac.crdGroups.all`, and an empty or wildcard `rbac.additionalCrdGroups` entry.
- An `image.tag` older than 1.24.0.

Every refusal says how to fix it.

#### Experts: `clusterScoped` and `extraRules`

- `auth.impersonation.clusterScoped`: cluster-level actions, empty by default, so deleting a namespace is impossible unless named, e.g. `{resource: namespaces, verbs: [delete]}`. Built-in namespaced types are refused, but the chart can't tell a namespaced CRD apart: one named here would be allowed in every namespace.
- `auth.impersonation.extraRules`: raw ceiling rules, bound cluster-wide, with verbs written as `impersonate-on:user-info:<verb>`. The MCP `wait_for` tool reads any kind it's given as the person, so waiting on a kind outside the read list is refused; add a rule here if you need one.

#### Kubelet metrics and configuration

Upgrade impact reads each kubelet's `/metrics` and `/configz` through `nodes/proxy`, which also opens a terminal in every pod on the node. So constrained mode never grants it, and Radar doesn't collect kubelet metrics and configuration there: the checks that need them read as not collected, with that reason.

#### Example: Velero backups

Reading a backup's log, resource list or volume details creates a download request in Velero's namespace. A download request can also fetch the full backup, including its Secrets. This is true with or without Radar; the Velero CLI works the same way.

So these screens need `operate` in Velero's namespace. Grant it only to people who may fetch whole backups, or turn off the Velero integration (`rbac.crdGroups.velero: false`) to keep Velero out of Radar's reach entirely.

#### What it doesn't promise

- Radar's own reads are outside the ceiling, including every Secret in the cluster when sign-in is on. The `secrets` capability decides which Secret values Radar shows people, not what Radar's cache holds. It doesn't hide the [kinds that can hold credentials](#kinds-that-can-hold-credentials).
- Allowing workload changes in a namespace allows code to run there, as any ServiceAccount in that namespace.
- Patch can create: server-side apply makes an object that doesn't exist yet, so `operate` and `edit` can create the types they may change.
- GitOps objects act with the controller's power. An Argo CD Application or Flux object that `operate` or `edit` may change in a namespace, including team namespaces under Argo CD apps-in-any-namespace or Flux tenants, deploys with the controller's account, cluster-admin by default. Lock the controller down to change that: Flux's multi-tenancy flags such as `--no-cross-namespace-refs` and `--default-service-account`, or Argo CD AppProjects that limit sources, destinations and kinds. Prune can delete namespaces.
- External Secrets objects act with the operator's access to your secret provider. Whoever may change an ExternalSecret or PushSecret in a namespace, through `operate` or `edit`, can bring into it, or write, whatever the stores available there reach. `rbac.crdGroups.externalSecrets: false` keeps both out of the ceiling.
- Constrained mode doesn't limit who Radar can act as; user-token mode does that. People in `system:masters` can't be impersonated in this mode, and Radar refuses ServiceAccount users.
- Kubernetes takes up to 10 seconds to apply a tightened ceiling. Agent Substrate reads are the exception: a person who proved access keeps reading for up to 50 minutes after `operate` in Substrate's namespace is removed (see [docs/substrate.md](../../../docs/substrate.md)).
- Permissions granted outside this chart can undo the ceiling. Constrained mode only holds if nothing else grants Radar's service account impersonation or admin rights. Check:

  ```bash
  kubectl auth can-i impersonate users --as=system:serviceaccount:<namespace>:<serviceaccount>
  ```

  The answer must be `no`.

### Default Permissions (Core K8s Resources)

Always granted (required for basic functionality):

| API Group | Resources |
|-----------|-----------|
| Core (`""`) | pods, services, configmaps, events, namespaces, nodes, persistentvolumes, pvcs, serviceaccounts, podtemplates, endpoints, limitranges, resourcequotas |
| `discovery.k8s.io` | endpointslices |
| `policy` | poddisruptionbudgets |
| `storage.k8s.io` | storageclasses, volumeattachments |
| `apps` | deployments, daemonsets, statefulsets, replicasets, controllerrevisions |
| `networking.k8s.io` | ingresses, networkpolicies |
| `batch` | jobs, cronjobs |
| `autoscaling` | horizontalpodautoscalers |
| `scheduling.k8s.io` | priorityclasses; feature-gated workloads, podgroups, compositepodgroups when served |
| `certificates.k8s.io` | podcertificaterequests, clustertrustbundles (stable in Kubernetes 1.37) |
| `apiextensions.k8s.io` | customresourcedefinitions (for CRD discovery) |

Upgrade impact also gets list-only access to CSIStorageCapacities, FlowSchemas, PriorityLevelConfigurations, and PodSecurityPolicies on clusters where those kinds are served. These reads inspect source-manifest evidence and do not add the kinds to Radar's resource browser.

Some storage drivers put a connection password in a VolumeAttachment's `status.attachmentMetadata`. Radar's lists, pages, search and AI reads hide those values when Radar connects with its own ServiceAccount or through `remoteCluster.kubeconfigSecret` (`--remote-cluster`). A Radar started with a kubeconfig in any other way shows them, also in a Pod (for example with `--kubeconfig-dir` in `extraArgs`) or on a shared address. Where Radar hides them, they can still be seen in these cases:

- Without sign-in or Radar Cloud, reviewing or saving YAML, an AI tool's apply or patch, and a chart template's `lookup` can return them. These work only if Radar's ServiceAccount may write attachments or, for `lookup`, Helm releases: with `rbac.helm: true`, where everyone who can open Radar can already read every Secret, or with write rules you added yourself. With sign-in or Radar Cloud, they use the person's own Kubernetes permission.
- Radar 1.24.2 and older don't hide them. That matters for an `image.tag` pinned to such a version, and during the upgrade to this chart: an old Pod can have the new permission until it has stopped.
- If your Prometheus collects `kube_volumeattachment_status_attachment_metadata` from kube-state-metrics, Radar's Prometheus queries can return them.
- Anyone who can act as Radar's ServiceAccount can read them with `kubectl`. In Radar Cloud without `rbac.namespaces`, that includes owners and members by default (see Helm Write below).

Radar Cloud's default roles don't include `volumeattachments`, because that grant would let everyone, viewers included, read the values with `kubectl`; the optional `radar-helm` role (`rbac.helm: true`) does include it.

### Privileged Permissions (Opt-in)

Disabled by default for security:

| Feature | Value | Description |
|---------|-------|-------------|
| Secrets | `rbac.secrets: true` | View secrets in resource list without auth or Radar Cloud. Also granted by `rbac.helm` (Helm stores releases in Secrets). With auth or Radar Cloud this setting does nothing: under `rbac.secretAccess: auto` the ServiceAccount gets cluster-wide `get/list/watch` on all Secrets anyway, and every Secret read is re-checked against the requesting user's own RBAC, except the connection facts Radar reports for Argo CD clusters and [Sveltos registrations](#sveltos-registration-secrets). `rbac.secretAccess: none` or `manual` removes it. |
| Terminal | `rbac.podExec: true` | Shell access to pods without auth. With auth or Radar Cloud on, shells run as each signed-in person and need their own `pods/exec`, not this |
| Pod Debug | A namespaced grant to `update` core `pods/ephemeralcontainers`, in addition to terminal access and `get pods` | Add an ephemeral toolbox container and open its terminal, as root with process tracing if Radar has sign-in, the person chooses it and no policy refuses |
| Port Forward | `rbac.portForward: true` | Radar's own tunnels to services it reads. Radar running in a pod tunnels only to Hubble and Calico Goldmane, when a NetworkPolicy or routing blocks their Service; a Radar reading this cluster through a kubeconfig (`rbacOnly`) also tunnels to Prometheus, Caretta, Argo CD, Kubecost and Agent Substrate. People can't port-forward through Radar running in a pod |
| Logs | `rbac.podLogs: true` | View pod logs (**enabled by default**) |
| Helm Write | `rbac.helm: true` | Install/upgrade/rollback/uninstall Helm releases. Installs with auth and Cloud off: grants Radar's ServiceAccount create/update/patch/delete on all resource types, since Helm runs as it. Under auth or cloud-mode Helm runs as the signed-in user, so the ServiceAccount gets no write grant; instead two ClusterRoles are emitted for people, which Radar Cloud binds through `cloud.defaultRbac` (cluster-wide, or per namespace with `rbac.namespaces`): `radar-helm`, bound to owner and member, with create/update/patch/delete on CRDs, Namespaces, StorageClasses, CSIDrivers, VolumeAttachments, PriorityClasses, RuntimeClasses and PodDisruptionBudgets (deleting a CRD deletes every object of that kind); and `radar-helm-admin`, bound to owner only, with the same verbs on RBAC objects, webhook configurations, ValidatingAdmissionPolicies and their bindings, and APIServices. It has no `bind` or `escalate`, so RBAC writes can't grant what the owner lacks, but a mutating webhook can rewrite Pods as they are created, kube-system too unless the provider protects it, and validating webhook and policy writes can remove those admission controls, so treat owners as cluster administrators. Separately, without `rbac.namespaces` the default `edit` binding lets members (and owners) act as Radar's own ServiceAccount, which can impersonate any user or group |
| RBAC view | `rbac.viewRBAC: true` | Show ClusterRoles, ClusterRoleBindings, Roles, RoleBindings and CertificateSigningRequests in the resource browser. Off by default — cache-served reads bypass per-user RBAC, so without auth this exposes the cluster's authorization graph to anyone who can reach Radar. Auto-enabled under auth or cloud mode (every read is re-checked per user there). |
| Webhooks view | `rbac.viewWebhooks: true` | Show MutatingWebhookConfigurations and ValidatingWebhookConfigurations in the resource browser. Off by default — the configurations reveal which admission controls are enforced (Gatekeeper / Kyverno policies, image scanners, DLP) and where the gaps are, which is recon value for a low-trust viewer. Auto-enabled under auth or cloud mode. |
| Admission policies view | `rbac.viewAdmissionPolicies: true` | Show native validating and mutating admission policies and bindings in the resource browser. Off by default for no-auth installs because the declarations expose admission-control coverage and gaps. Auto-enabled under auth or cloud mode, where reads are re-checked per user. |
| Node runtime evidence | `rbac.viewNodeRuntime: true` | Let upgrade-impact checks inspect kubelet metrics and effective configuration through `nodes/proxy`. Off by default because this exposes node-level runtime and configuration details to anyone who can reach a no-auth Radar install. Under auth, grant `get` on `nodes/proxy` to each Kubernetes identity that should inspect this evidence. Not collected with [constrained impersonation](#kubelet-metrics-and-configuration). |

For Pod Debug, bind the extra `pods/ephemeralcontainers` permission in the target namespace. With authentication off, bind Radar’s ServiceAccount. With per-user authentication, grant the signed-in user or their group. Pod Debug is available in standalone and in-cluster Radar. The Radar Hub UI omits both the Pod action and the missing-shell recovery action.

For example, add the separate grant for an existing per-user group in one namespace:

```sh
kubectl -n payments create role pod-debugger --verb=update --resource=pods/ephemeralcontainers
kubectl -n payments create rolebinding pod-debugger --role=pod-debugger --group=payments-oncall
```

With authentication off, use `--serviceaccount=<radar-namespace>:<radar-serviceaccount>` in place of `--group`. These commands add only the ephemeral-container permission.

### MCP container commands

`mcp.execTools` registers `exec_pod`, and `mcp.httpTools` independently registers
`curl_service`; both default off. `rbac.podExec` grants Radar's ServiceAccount exec
permission, but not the `get services/proxy` that Service GETs need on the target
Service (as the signed-in caller, or as Radar's ServiceAccount without auth). The
chart doesn't grant that by default; see
[the scoped Service HTTP grant](#granting-service-http-access-without-authentication).
The table below covers exec only:

| `mcp.execTools` | `rbac.podExec` | Result |
|---|---|---|
| false | false | MCP exec unavailable; chart grants no SA exec access. |
| false | true | MCP exec unavailable; SA exec grant supports the existing terminal. |
| true | false | MCP exec registered; no SA exec grant from this option. It works only if the executing identity has permission from another grant. |
| true | true | MCP exec registered; SA exec grant present except in user-token mode. |

With auth off, execution uses the ServiceAccount, shared by every reachable
client. With proxy/OIDC impersonation, it uses the caller's Kubernetes permissions;
the SA grant does not grant the caller exec. In user-token mode, the chart emits
no SA exec rule and execution uses the forwarded caller token. The chart's SA
rule grants `create pods/exec` (SPDY); WebSocket also needs `get pods/exec`.
`disableExec` (`--disable-exec`), read-only mode and disabled MCP suppress registration regardless
of either value. See [the exec contract](../../../docs/mcp.md#exec_pod).

### Granting Service HTTP access without authentication

For a no-auth Radar listener, enable `mcp.httpTools` and explicitly grant Radar's
ServiceAccount `get services/proxy` on the intended target. For example, this
namespace Role permits only the Service named `app` in `team-a`. Replace the
ServiceAccount name and namespace with those used by your Radar installation.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: radar-service-http
  namespace: team-a
rules:
  - apiGroups: [""]
    resources: ["services/proxy"]
    resourceNames: ["app"]
    verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: radar-service-http
  namespace: team-a
subjects:
  - kind: ServiceAccount
    name: radar
    namespace: radar
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: radar-service-http
```

Radar checks the grant for the Service's name, so `resourceNames: ["app"]` covers
every port of `app`; a name with a port, such as `app:8080`, isn't accepted.
Every reachable unauthenticated MCP client shares this access; with
authentication, each signed-in caller needs the grant instead. Prefer a namespace
Role to `rbac.additionalRules`: those rules extend a ClusterRole, so a
`resourceNames` restriction there matches that name in every namespace. The grant
delegates Radar-to-Service network access; it doesn't control where a Service
routes. On a shared cluster, constrain who can change EndpointSlices, directly or
through GitOps controllers, and use network policy.

For a Java4Shell check that reports **Registry authentication required**, see [workload pull secrets and private ECR setup for in-cluster Radar](../../../docs/authentication.md#java4shell-registry-access).

### Turning exec off

`disableExec: true` turns off pod exec through Radar for everyone on this cluster,
Owners included. It passes `--disable-exec` and removes the `pods/exec` rule from
Radar's ServiceAccount, even if `rbac.podExec` is `true`. With authentication off and
Cloud off, `rbac.helm: true` separately gives the ServiceAccount write access to all
resources, including exec. Setting `rbac.helm: false` removes that grant, but Radar can
then no longer install, upgrade, roll back or uninstall Helm releases. Without
`rbac.secrets: true` the Helm view also can't read Helm's own records, so it lists
releases from the Helm labels and annotations on deployed objects, with no status or
history. Set `disableExec` per
cluster, for example in production values only. To keep exec for some people, leave it off and
control exec with Kubernetes RBAC instead.

With exec off:

- The pod terminal, debug containers and node debug shells are unavailable.
- Pod file browsing and transfers are unavailable.
- The MCP `exec_pod` tool is not registered, even with `mcp.execTools: true`.
- CloudNativePG loses live sessions, cancel and terminate, PgBouncer state,
  per-instance parameters and the restored-database read.
- For signed-in users, inspecting a private image needs `get` on its pull Secret,
  and Radar's own registry credentials are no longer used. Without authentication,
  image inspection doesn't change.

Logs, port-forward, workload actions, Helm and alerts don't depend on exec. This
setting only affects Radar: anyone Kubernetes RBAC allows can still use
`kubectl exec`.

### In-app Radar upgrades (opt-in, for Radar Cloud users)

Image-only upgrades keep the existing manifest. Before upgrading, use Helm
or GitOps to pair any Argo CD token and Kubecost key with their respective URLs.
Chart validation does not run during an image-only upgrade.

`rbac.selfUpgrade: true` lets a Radar Cloud organization owner trigger one-click upgrades from the web UI — no terminal or cloud credentials needed. It does not upgrade anything automatically. Disabled by default; only needed when connecting to Radar Cloud (the install wizard sets this automatically).

It creates a namespace-scoped Role (not a ClusterRole) with `get` + `patch` on this Deployment only, enforced via `resourceNames`. The endpoint requires an explicitly attributed Cloud `owner` role and validates the requested Radar tag. It preserves the repository already configured on the live container, including private mirrors.

```bash
--set rbac.selfUpgrade=true
```

Radar Cloud offers one-click upgrades only when the Deployment identifies a Helm release in its namespace and Radar can find its release Secret. If the Deployment carries Argo CD or Flux tracking metadata, Radar skips one-click upgrades even when a Helm release exists. Update the version in Git and sync or reconcile it there. For `helm template`, update and reapply your rendered manifests.

One-click upgrades accept newer stable releases. Requesting the running version makes no change. Radar refuses a target older than the running binary or a newer release already set on the Deployment. If the Deployment uses a digest or a custom tag with no comparable version, Radar waits until the rollout is complete and then uses the running version. Use Helm or GitOps to roll back or to replace a build whose version Radar cannot compare.

For test installations only, setting `RADAR_SELF_UPGRADE_ALLOW_TEST_BUILDS=true` in the chart's `env` also allows owners to select numbered alpha, beta and release candidate versions and pinned `dev-<sha>` images. Pinning a commit lets you switch between test builds and return to a stable release. Commits have no release ordering, so these transitions cannot guarantee a newer build. Downgrades between numbered releases remain refused. Floating tags such as `dev` and `latest` are never upgrade targets.

To keep in-app upgrades off even where Radar's ServiceAccount could patch its own Deployment, for example with RBAC you manage yourself, set `disableSelfUpgrade: true` (with `rbac.selfUpgrade: false`).

### CRD Access

Radar discovers CRDs in your cluster. Common CRD groups are enabled by default; Flagger, the k3s Helm controller and system-upgrade-controller are explicitly opt-in. Granting RBAC for CRDs that don't exist has no effect.

**Wildcard option:** Grant the collector service account read access to every API group and resource:
```bash
--set rbac.crdGroups.all=true
```
This grants `get/list/watch` on `*/*`, including **core Secrets** and all
credential-bearing CRDs. It overrides individual flags and resource exclusions,
including VictoriaMetrics exclusions. Kubernetes RBAC cannot express wildcard
reads minus Secrets. These are collector permissions; the Cloud caller roles
retain their finite grants.

| Option | API Groups |
|--------|------------|
| `agentSandbox` | `agents.x-k8s.io`, `extensions.agents.x-k8s.io`. Sandboxes and SandboxTemplates carry Pod templates, whose environment values can be inline |
| `agentSubstrate` | `ate.dev` |
| `antrea` | `crd.antrea.io` (`networkpolicies`, `clusternetworkpolicies`) |
| `apiRegistration` | `apiregistration.k8s.io` |
| `argo` | `argoproj.io` |
| `awsNetworkPolicy` | `networking.k8s.aws` (`applicationnetworkpolicies`, `clusternetworkpolicies`) |
| `awx` | `awx.ansible.com` |
| `calico` | `projectcalico.org`, `crd.projectcalico.org` |
| `certManager` | `cert-manager.io`, `acme.cert-manager.io` |
| `chaosMesh` | `chaos-mesh.org` (`podchaos`, `networkchaos`, `stresschaos`, `dnschaos`, `httpchaos`, `iochaos`, `timechaos`, `schedules`) |
| `cilium` | `cilium.io` |
| `cloudnativePg` | `postgresql.cnpg.io`, `barmancloud.cnpg.io` |
| `clickhouse` | `clickhouse-keeper.altinity.com`; `clickhouseinstallations`, `clickhouseinstallationtemplates` and `clickhouseoperatorconfigurations` in `clickhouse.altinity.com` only when Secrets are granted, see below |
| `clusterApi` | `cluster.x-k8s.io`, `infrastructure.cluster.x-k8s.io`, `controlplane.cluster.x-k8s.io`, `bootstrap.cluster.x-k8s.io`, `addons.cluster.x-k8s.io`, `ipam.cluster.x-k8s.io`, `runtime.cluster.x-k8s.io`, `clusterctl.cluster.x-k8s.io`, `operator.cluster.x-k8s.io` |
| `contour` | `projectcontour.io` |
| `cosi` | `objectstorage.k8s.io` |
| `crossplane` | `crossplane.io`, `pkg.crossplane.io`, `apiextensions.crossplane.io`, `helm.crossplane.io`, `kubernetes.crossplane.io`. For Upbound provider groups (e.g. `s3.aws.upbound.io`, `compute.gcp.upbound.io`) use `additionalCrdGroups` — K8s RBAC has no apiGroup wildcards. |
| `descheduler` | `descheduler.alpha.kubernetes.io` |
| `envoyAiGateway` | `aigateway.envoyproxy.io` |
| `envoyGateway` | `gateway.envoyproxy.io` |
| `externalDns` | `externaldns.k8s.io` |
| `externalSecrets` | `external-secrets.io`; `generators.external-secrets.io` (every generator except `fakes`, `generatorstates`, `clustergenerators` and `webhooks`, which are granted only when Secrets are granted, see below) |
| `flagger` | `flagger.app` (`canaries`, `metrictemplates` only); **off by default**. Enable `rbac.crdGroups.flagger=true` for native browsing and failed-rollout Issues. |
| `flux` | `*.toolkit.fluxcd.io`, `source.extensions.fluxcd.io` (ArtifactGenerator) |
| `fluxOperator` | `fluxcd.controlplane.io` (FluxInstance, FluxReport, ResourceSet, ResourceSetInputProvider) |
| `k3sHelm` | `helm.cattle.io` (`helmcharts`, `helmchartconfigs` only); **off by default**, because `spec.valuesContent` and `spec.set` can carry credentials. Enable `rbac.crdGroups.k3sHelm=true` on k3s/RKE2 for the HelmChart drawers and the `k3s` badge on the releases they manage. |
| `gatekeeper` | `templates.gatekeeper.sh`, `constraints.gatekeeper.sh`, `mutations.gatekeeper.sh`, `expansion.gatekeeper.sh`, `externaldata.gatekeeper.sh`, `config.gatekeeper.sh`, `status.gatekeeper.sh`, `syncset.gatekeeper.sh`, `connection.gatekeeper.sh` |
| `gatewayApi` | `gateway.networking.k8s.io`, `gateway.networking.x-k8s.io` |
| `gcpMonitoring` | `monitoring.googleapis.com` |
| `grafana` | `monitoring.grafana.com`, `tempo.grafana.com`, `loki.grafana.com`, `grafana.integreatly.org` |
| `istio` | `networking.istio.io`, `security.istio.io` |
| `kagent` | `api.kagent.dev` (`agents`, `agenttemplates`, `modelproviderconfigs`, `egresspolicies`; `remotemcpservers`, `modelconfigs`, `harnesses` and `sandboxtemplates` only when Secrets are granted, see below). On by default like the other agent runtimes; kagent 0.x's `kagent.dev` is not granted |
| `kargo` | `kargo.akuity.io` (`projects`, `warehouses`, `freights`, `stages`, `promotions`, `promotionrequests`, `promotiontasks`, `clusterpromotiontasks`, `targets`; `projectconfigs` and `clusterconfigs` only when Secrets are granted, see below). A values tree without the key, as after `--reuse-values` from an older release, counts as on; only `false` turns it off. |
| `karpenter` | `karpenter.sh`, `karpenter.k8s.aws`, `karpenter.azure.com`, `karpenter.k8s.gcp`, `eks.amazonaws.com` |
| `keda` | `keda.sh` |
| `knative` | `serving.knative.dev`, `eventing.knative.dev`, `sources.knative.dev`, `messaging.knative.dev`, `flows.knative.dev`, `networking.internal.knative.dev`, and `jobsinks` in `sinks.knative.dev` |
| `kubeshark` | `kubeshark.io` |
| `kured` | `kured.io` |
| `kyverno` | `kyverno.io`, `policies.kyverno.io`, `wgpolicyk8s.io`, `reports.kyverno.io`, `openreports.io` |
| `loggingOperator` | `logging.banzaicloud.io` (every kind except `outputs`, `clusteroutputs`, `syslogngoutputs` and `syslogngclusteroutputs`, which are granted only when Secrets are granted, see below), `logging-extensions.banzaicloud.io` |
| `longhorn` | `longhorn.io` (`volumes`, `engines`, `replicas`), read-only volume health; on by default. |
| `mariadb` | `mariadb.mmontes.io` |
| `metallb` | `metallb.io` (`ipaddresspools`, `l2advertisements`, `bgpadvertisements`, `configurationstates`, `servicel2statuses`, `servicebgpstatuses` only; `bgppeers` only when Secrets are granted, see below) |
| `multus` | `k8s.cni.cncf.io` (`network-attachment-definitions`) |
| `networkPolicyApi` | `policy.networking.k8s.io` |
| `nginx` | `nginx.org` |
| `nodeFeatureDiscovery` | `nfd.k8s-sigs.io` |
| `nvidia` | `nvidia.com`, `resource.nvidia.com` |
| `objectBucket` | `objectbucket.io` |
| `openshift` | `observability.openshift.io` |
| `opentelemetry` | `opentelemetry.io` |
| `prometheus` | `monitoring.coreos.com` |
| `reflector` | `reflector.v1.k8s.emberstack.com` |
| `reloader` | `reloader.stakater.com` |
| `rook` | `ceph.rook.io` |
| `sealedSecrets` | `bitnami.com` |
| `secretsStoreCsi` | `secrets-store.csi.x-k8s.io` (`secretproviderclasses`, `secretproviderclasspodstatuses` only) |
| `strimzi` | `strimzi.io`, `kafka.strimzi.io`, `core.strimzi.io` (`strimzipodsets` only) |
| `sveltos` | `config.projectsveltos.io` (ClusterProfile, Profile, ClusterSummary, ClusterConfiguration (get only), plus ClusterReport when Secrets are granted), `lib.projectsveltos.io` (SveltosCluster, Set, ClusterSet). Read-only, on by default. |
| `systemUpgrade` | `upgrade.cattle.io` (`plans` only); **off by default**, because Plan env can carry values. Enable `rbac.crdGroups.systemUpgrade=true` on Rancher/k3s/RKE2 for the Plan drawer and per-node upgrade progress. |
| `tekton` | `tekton.dev` |
| `traefik` | `traefik.io`, `traefik.containo.us` |
| `trivy` | `aquasecurity.github.io` |
| `velero` | `velero.io` |
| `verticalPodAutoscaler` | `autoscaling.k8s.io` |
| `volumeSnapshots` | `snapshot.storage.k8s.io` (`volumesnapshots`, `volumesnapshotcontents`, `volumesnapshotclasses` only), `groupsnapshot.storage.k8s.io` |

**VictoriaMetrics collection:** the chart grants Radar cluster-wide `get/list/watch`
on VMAgent, VMCluster and VMSingle (`vmagents`, `vmclusters`, `vmsingles` in
`operator.victoriametrics.com`) whenever it grants cluster-wide Secrets reads:
`rbac.secrets: true`, `rbac.helm: true`, auth enabled (`auth.mode != none`), or
cloud mode. These objects can carry inline credentials, so they share the same
grant decision as Secrets, and `rbac.secretAccess: none` or `manual` removes them with it.
There is no separate VictoriaMetrics setting.

This rule excludes all other VictoriaMetrics operator kinds, including
VMUser/VMAuth, alerting and scrape/probe resources, and the Logs, Traces,
Distributed and Anomaly families. `crdGroups.all=true` or adding
`operator.victoriametrics.com` to `additionalCrdGroups` grants them anyway;
permissions are additive, and these exclusions are not deny rules.

**MetalLB BGPPeers** (`bgppeers` in `metallb.io`) follow the same rule when
`rbac.crdGroups.metallb` is on: `spec.password` can hold the BGP session
password inline, so Radar reads BGPPeers only when the chart grants Secrets.

**kagent RemoteMCPServers, ModelConfigs, Harnesses and SandboxTemplates**
(`api.kagent.dev`) follow the same rule when `rbac.crdGroups.kagent` is on.
Their request headers and runtime environment values can hold inline
credentials, so Radar reads these kinds only when the chart grants Secrets,
and `rbac.secretAccess: none` or `manual` removes them with it. Without that grant the Agent drawer shows declared references and says which
ones could not be read. Issues for uncollected kinds are unavailable.

**External Secrets Fakes, GeneratorStates, ClusterGenerators and Webhooks**
(`generators.external-secrets.io`), **Logging operator Outputs, ClusterOutputs,
SyslogNGOutputs and SyslogNGClusterOutputs** (`logging.banzaicloud.io`) and
**ClickHouse installations, installation templates and operator
configurations** (`clickhouse.altinity.com`) follow the same rule when their
`rbac.crdGroups` option is on. A Fake returns its literal `spec.data`, a
GeneratorState stores the value a generator produced, a Webhook can send
literal credentials in its request headers, and a ClusterGenerator can embed
any of them. Logging outputs take a literal `value` for every credential
field, and ClickHouse takes plaintext user passwords. With authentication on,
a signed-in person reads these kinds only where their own RBAC allows that
kind, as with Secrets.

**Sveltos ClusterReports** (`config.projectsveltos.io`) can include Secret diffs. The ServiceAccount can read them with the Secrets grant when `rbac.crdGroups.sveltos` is enabled. Signed-in users need their own access to ClusterReports.
**ConfigurationBundles, HealthCheckReports and EventReports** (`lib.projectsveltos.io`)
can include rendered manifests or collected objects with Secret data.
`rbac.secretAccess=none` rejects both groups in `additionalCrdGroups` and rules
granting access to these four kinds in `additionalRules`.

**Kargo ProjectConfigs and ClusterConfigs** (`projectconfigs`, `clusterconfigs` in
`kargo.akuity.io`) follow the same rule when `rbac.crdGroups.kargo` is on:
`status.webhookReceivers` lists each webhook receiver's URL, which works as
that receiver's shared secret, so `rbac.secretAccess: none` or `manual` removes
them with it.

**Disable groups:** `--set rbac.crdGroups.calico=false`

**Add unlisted CRDs:**
```yaml
rbac:
  additionalCrdGroups:
    - mycompany.io
```

### Troubleshooting: "Failed to list resource" Warnings

If you see these warnings, Radar discovered a CRD but doesn't have RBAC access. This is **not an error** — add the API group to `additionalCrdGroups` if you need it.

### Advanced: Custom Rules

For fine-grained control, use `additionalRules` to add arbitrary RBAC rules:
```yaml
rbac:
  additionalRules:
    - apiGroups: ["custom.example.com"]
      resources: ["myresources"]
      verbs: ["get", "list", "watch"]
    - apiGroups: [""]
      resources: ["pods"]
      verbs: ["delete"]  # Dangerous - use with caution
```

### Capability Detection

Without auth, Radar uses its ServiceAccount permissions to access the Kubernetes API. The UI automatically detects which features are available based on RBAC and hides unavailable features (e.g., the terminal button won't appear unless the ServiceAccount can create `pods/exec`, from `rbac.podExec` or another grant such as `rbac.helm`; `disableExec: true` turns it off regardless). With auth or Radar Cloud on, it checks each signed-in person's own permissions instead.

## Uninstalling

```bash
helm uninstall radar -n radar
kubectl delete namespace radar
```

## Agent Substrate API

With sign-in (OSS proxy/OIDC or Radar Hub), Radar reads Substrate as
`system:serviceaccount:ate-system:ate-client` only after each person's own
Kubernetes client successfully mints its token. Hub owners, members and viewers
follow the same rule. Radar never falls back to its own ServiceAccount to mint.
Without sign-in on a shared listener, API reads are disabled (`sharedRadar`).
Kubernetes WorkerPools and Prometheus metrics retain their own access gates.
Settings → Agent Substrate shows effective installation values and the caller's
access outcome. Operators change them through Helm and roll out Radar; there are
no shared/Cloud settings writes or operator token Secrets.

| Value | Default | Meaning |
|---|---|---|
| `substrate.api.enabled` | `true` | `false` disables managed API reads for everyone (`apiDisabled`) |
| `substrate.api.endpoint` | `api.ate-system.svc:443` | Direct host:port dial. May be blank when API access is disabled |
| `substrate.api.serverName` | `api.ate-system.svc` | TLS server name |
| `substrate.api.atespaces` | `[]` | Up to 64 unique DNS-1123 labels, used only when listing is denied; does not restrict the identity's access |
| `substrate.api.caConfigMap.name` | `""` | Public PEM CA ConfigMap, mounted read-only when API access is enabled. Unset uses Substrate's live ClusterTrustBundle |
| `substrate.api.caConfigMap.key` | `ca.crt` | ConfigMap key containing the PEM certificates |

The values map to `RADAR_SUBSTRATE_API_ENABLED` (`true`/`false`),
`RADAR_SUBSTRATE_ENDPOINT`, `RADAR_SUBSTRATE_SERVER_NAME`,
`RADAR_SUBSTRATE_ATESPACES` (comma list) and, when mounted,
`RADAR_SUBSTRATE_CA_FILE=/etc/radar/substrate-ca/ca.crt`. The volume is optional so Radar starts if the ConfigMap or key is missing. An eligible caller sees `invalidSettings` for the missing CA file.
The gate reports `apiDisabled` when the operator turns reads off, or
`sharedRadar` when a shared installation has no sign-in, before it checks the
installation's endpoint and trust settings.


Kubernetes's built-in `edit` role includes `create serviceaccounts/token`, and
`admin` inherits it. With Radar Hub's default role bindings, members and owners
therefore already qualify wherever those bindings cover `ate-system`; a
separate Role is needed only for people without that existing grant. The default
`view` role does not grant token creation. Operators can disable the integration
with `substrate.api.enabled=false`. Check the intended person's actual access:

```bash
kubectl auth can-i create serviceaccounts/ate-client --subresource=token \
  -n ate-system --as=alice --as-group=radar:member --as-group=system:authenticated
```

With [constrained impersonation](#constrained-impersonation), these reads also need `operate` in `ate-system`.

These Substrate values add **no token-mint RBAC** for Radar's ServiceAccount or its users.
A cluster operator can apply this Role and bind it to the intended team:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: substrate-client-token
  namespace: ate-system
rules:
  - apiGroups: [""]
    resources: [serviceaccounts/token]
    resourceNames: [ate-client]
    verbs: [create]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: substrate-readers
  namespace: ate-system
subjects:
  - kind: Group
    name: platform-team # The group Radar impersonates for these people.
    apiGroup: rbac.authorization.k8s.io
roleRef:
  kind: Role
  name: substrate-client-token
  apiGroup: rbac.authorization.k8s.io
```

This permission lets those people obtain `ate-client` themselves. It is usually a
global owner in Substrate; Radar uses only its read RPCs. Each person's proof lasts
at most 50 minutes and is checked before warm-cache access; background reads do
not mint tokens. For a private local CLI/Desktop connection, use **Settings →
Agent Substrate** and `~/.radar/substrate.json` instead of installation values.
