# Hardening Radar's permissions

This page lists what the Helm chart lets Radar and its users do in a cluster, why, and which value removes each grant. It ends with checks that show what a running install can actually do.

Kubernetes RBAC only adds permissions. Turning off a grant here removes the chart's grant, not one that another role or binding in the cluster gives the same identity. Check the effective result with the commands in [Check the result](#check-the-result).

## Who acts in the cluster

| Identity | Used for |
|---|---|
| Radar's ServiceAccount | Collecting resources into Radar's cache, access reviews, traffic sources, and acting as a signed-in person (impersonation) when auth or Radar Cloud is on |
| A signed-in person | Every read and action they start, checked against their own RBAC. With auth or Radar Cloud on, Radar's ServiceAccount impersonates them, or forwards their token with `auth.kubernetesCredentials: user-token` |
| `radar:system` (Radar Cloud) | Background alerts and timeline collection |
| `radar:ai:reader` (Radar Cloud) | Automatic Diagnose runs. Manual runs act as the person who started them |

## What the default Radar Cloud tiers can do

Radar Cloud binds each tier cluster-wide: owners to `admin`, members to `edit`, viewers to `view`. `edit` lets a member create Pods in any namespace, including Radar's own and `kube-system`. A Pod in Radar's namespace can run as Radar's ServiceAccount, which can act as any user. Treat a member with the default binding as close to a cluster administrator.

Each of these settings narrows something different:

| Setting | What it limits | Applies to | What it doesn't do |
|---|---|---|---|
| [`namespaceProtection`](#namespace-protection) | Changes, shells, port-forwards and Secrets in Radar's namespace and the ones you list, for people outside `exemptGroups` | What people do through Radar | Argo CD, Flux, Helm or kubectl that people run themselves |
| `rbac.namespaces` | Radar and every tier work only in the listed namespaces | Radar's ServiceAccount and the tier bindings | Cluster-scoped views (Nodes, PersistentVolumes, CRDs) show no access. A namespace created later isn't included until you add it |
| `cloud.defaultRbac.<tier>ClusterRole`, `cloud.defaultRbac.helm.*` | Which role each tier gets, and whether tiers get the Helm add-on roles | The tier bindings | Bindings you or other tools create |
| [`rbac.secretAccess`](#choosing-who-grants-radars-secret-access) | Which Secrets Radar itself reads | Radar's ServiceAccount and `radar:system` | What people read as themselves |
| `rbac.selfUpgrade`, `disableSelfUpgrade` | Whether Radar can upgrade itself from Radar Cloud | Radar itself | |

## Grants and the value that removes them

| Grant | Identity | Why | Remove with | What stops working |
|---|---|---|---|---|
| Secrets get/list/watch, cluster-wide. Also VictoriaMetrics CRs and the CRD kinds that can hold credentials inline (MetalLB BGPPeers; kagent RemoteMCPServers, ModelConfigs, Harnesses and SandboxTemplates; External Secrets Fakes, GeneratorStates, ClusterGenerators and Webhooks; Logging operator outputs; ClickHouse installations, templates and operator configurations) | ServiceAccount | Secrets list, certificates found in TLS Secrets, image pull Secret checks, Helm release storage. On whenever auth or Radar Cloud is on, whatever `rbac.secrets` says | `rbac.secretAccess: none`, or `manual` to grant it yourself where you choose (see [below](#choosing-who-grants-radars-secret-access)) | With `none`, Radar no longer collects Secrets. A signed-in person's Secrets list and Secret pages are read from Kubernetes as them each time they open one, so they see what their own access allows; the list doesn't update by itself. Without sign-in, and for Radar's background identities, those views show "Secrets aren't collected on this cluster", as do search, counts, change history and the Certificates page for everyone. People who can read Secrets themselves still read other Secret-backed views as themselves, for example Helm release details. With `manual`, people see the Secrets Radar collected where you granted it, filtered by their own access. Without auth or Radar Cloud, Helm release and repository changes are off. Radar Cloud can't upgrade Radar; upgrade it with Helm |
| `get` on Secrets named `hubble-relay-client-certs` and `whisker-backend-key-pair`, in any namespace | ServiceAccount | TLS client certificates for the Hubble and Calico traffic sources | `rbac.traffic: false`. `rbac.secretAccess: none` or `manual` also drops it | Live traffic from Hubble and Calico |
| Secrets get/list/watch, cluster-wide | `radar:system` | Helm release alerts and Secret changes in the timeline | `rbac.secretAccess: none` or `manual` (or `cloud.systemRbac: false` to drop all of its grants) | Helm release alerts report the release as unchecked instead of resolving it. Secret changes leave the timeline |
| Impersonate any user and group | ServiceAccount | Acting as each signed-in person, so their own RBAC decides what they see and do | `auth.kubernetesCredentials: user-token` (Radar Cloud with a token-capable hub and an API server that trusts your identity provider) | Nothing for people, but each cluster must accept their tokens |
| What Radar may do while acting as a person | ServiceAccount | Without a limit, Radar can do anything the person can, up to cluster-admin | Limit it with `auth.impersonation.mode: constrained` (Kubernetes 1.36+): a ceiling Kubernetes enforces, granted per namespace. See the chart README's [Constrained impersonation](../deploy/helm/radar/README.md#constrained-impersonation) | Anything beyond the grants, even for admins. It doesn't limit Radar's own reads, which [Secret access](#choosing-who-grants-radars-secret-access) covers, and it promises nothing about a compromised Radar pod |
| `create` on `pods/exec` | ServiceAccount | Only with `rbac.podExec: true`. Used only while auth and Radar Cloud are off: with either on, terminals, file browsing and database sessions run as each signed-in person. New Radar Cloud installs don't set it; an existing release keeps a stored `true` through upgrades that reuse its values | `rbac.podExec: false` (default). Without auth and Radar Cloud, also `rbac.helm: false` (see the Helm row) | Without auth or Radar Cloud: terminals, debug shells, file browsing, database sessions and MCP `exec_pod`. With either on: nothing |
| `create` on `pods/portforward` | ServiceAccount | Only with `rbac.portForward: true` | `rbac.portForward: false` (default), and `rbac.helm: false` (see the Helm row) | |
| Create, change and delete any resource, exec and port-forward included | ServiceAccount | Only with `rbac.helm: true` while auth and Radar Cloud are off: Radar installs Helm releases as itself | `rbac.helm: false` | Helm release install, upgrade, rollback and uninstall |
| Terminals, debug shells, file copy, database sessions, for everyone | Radar itself | | `disableExec: true` | Those features, for every role, whatever their RBAC |
| Helm release install, upgrade, rollback, uninstall | Radar itself and the Helm add-on roles | | `disableHelmWrite: true`. Also needs `rbac.helm: false` | Those Helm actions. Without auth, Helm repository changes too; signed-in people still manage repositories. Release status and history stay readable for signed-in people who can read Secrets, and without auth only with `rbac.secrets: true`; otherwise the Helm view lists releases from labels on deployed objects |
| Writes on CRDs, Namespaces, StorageClasses, CSIDrivers, VolumeAttachments, PriorityClasses and RuntimeClasses, cluster-wide, beyond what `edit` and `admin` give (`<release>-helm`, which also reads them and covers PodDisruptionBudgets) | Radar Cloud owners and members | Only with `rbac.helm: true`: charts that ship CRDs or create their namespace. Deleting a CRD or a Namespace deletes everything in it, `kube-system` included. With `rbac.namespaces` it covers only PodDisruptionBudgets and the listed Namespace objects | `cloud.defaultRbac.helm.member: false`, `cloud.defaultRbac.helm.owner: false` | Installing, upgrading, rolling back and uninstalling releases as that tier wherever that changes those kinds. Charts with only namespaced objects keep working where the tier's role covers them; `edit` has no Roles or RoleBindings |
| Writes on ClusterRoles, ClusterRoleBindings, webhook configurations, ValidatingAdmissionPolicies and their bindings, and APIServices (`<release>-helm-admin`, which also reads them and covers namespaced Roles and RoleBindings) | Radar Cloud owners | Only with `rbac.helm: true`: charts that ship cluster RBAC, webhooks or APIServices. Kubernetes' escalation checks bound the RBAC writes, but a mutating webhook can change Pods as they are created, so owners are cluster administrators in effect. With `rbac.namespaces` it covers only Roles and RoleBindings in the listed namespaces | `cloud.defaultRbac.helm.ownerAdmin: false`, or `cloud.defaultRbac.helm.owner: false`, which removes both owner bindings | The same release operations for owners, wherever they change those kinds |
| Upgrading Radar from Radar Cloud | Radar itself | Only with `rbac.selfUpgrade: true`, or `auto` with Radar Cloud on and `namespaceProtection` off | `rbac.selfUpgrade: false`, or `auto` with `namespaceProtection` on. To refuse it even where other RBAC allows it: `disableSelfUpgrade: true`, which also needs `rbac.selfUpgrade: false` | One-click upgrades from Radar Cloud. Upgrade Radar with Helm |
| Wildcard read of every API group | ServiceAccount | Only with `rbac.crdGroups.all: true` | `rbac.crdGroups.all: false` (default) | Collection of CRDs outside the named groups |
| `admin`, `edit`, `view` for the owner, member and viewer tiers | Radar Cloud people | Default access by role | `cloud.defaultRbac.<tier>ClusterRole`, or `cloud.defaultRbac.<tier>: false`, or `cloud.defaultRbac.create: false` | A tier bound to another role gets a binding named after that role, such as `radar-cloud-owner-role-view`, so changing the role replaces the binding in the same upgrade without a gap |
| Argo CD, Velero, CloudNativePG write actions | Radar Cloud owners | Integration actions | `cloud.defaultRbac.integrationWrite.<name>.owner: false` | Those actions for owners |
| Node cordon and drain | Radar Cloud owners | Only with `cloud.defaultRbac.nodeOps: true` | `cloud.defaultRbac.nodeOps: false` (default) | |
| Cluster-scoped and integration reads | Radar Cloud people | Nodes, PVs, CRDs and curated integrations that `view` doesn't cover. See [the default read policy](cloud-rbac-baseline.md) | `cloud.defaultRbac.clusterScopedRead.<tier>`, `cloud.defaultRbac.integrationRead.<tier>` | Those views for that tier |
| `view` plus the read add-ons | `radar:ai:reader` | Automatic Diagnose | `cloud.aiRbac: false` | Automatic Diagnose reads |

`rbac.secretAccess: none` drops the `rbac.traffic` rule and refuses to render while any other value would grant Secrets back: `rbac.secrets`, `rbac.helm` without auth or Radar Cloud (with them, it only grants people Helm roles they use as themselves), `rbac.crdGroups.all`, an `rbac.additionalRules` rule covering Secrets, every resource in the core group or one of the credential-bearing kinds above, or an `rbac.additionalCrdGroups` entry for `*`, the core group, `operator.victoriametrics.com`, `metallb.io`, `api.kagent.dev`, `generators.external-secrets.io`, `logging.banzaicloud.io` or `clickhouse.altinity.com`. It also refuses `rbac.selfUpgrade`: upgrading from Radar Cloud reads the Helm release, which is stored in a Secret.

A Helm toggle turned off removes its binding at the next `helm upgrade`. Three things keep it or bring it back: upgrading Radar from Radar Cloud re-applies only Radar's Deployment from its Helm release, with the new image; Argo CD syncs without pruning keep objects the chart no longer renders; and `helm rollback` or a GitOps revert to an earlier revision applies that revision's bindings again. To remove one yourself, find the bindings that name the role, for example `kubectl get clusterrolebindings,rolebindings -A | grep cloud-member-helm`, and delete each. With `rbac.namespaces` there is a RoleBinding in each listed namespace.

The typed values above can't be undone through `extraArgs` or `env`: the chart refuses to render where an `extraArgs` entry, wherever it stands, would set a flag the chart decides (sign-in where the chart renders RBAC or passes the flag, Secret access, exec, Helm writes, self-upgrade, the credential mode, and Radar Cloud's connection), whatever value it gives, as would an entry whose flag name, or the whole entry, is a `$(VAR)`. An `env` variable Radar reads as such a flag's default is refused too, unless the chart passes the flag itself, which Radar reads over the variable, or the variable is empty and replaces nothing the chart sets. Where a setting leaves a flag off, such as `--disable-exec` without `disableExec`, the flag only turns more off and is accepted. Other flags in `extraArgs` still win over the chart's own, since they come last. The exact rules are in the chart README, under "Values the chart refuses".

## Choosing who grants Radar's Secret access

`rbac.secretAccess` decides who grants Radar's own identities access to Secrets, and whether Radar refuses to use access it has.

| `rbac.secretAccess` | What the chart grants Radar's ServiceAccount and `radar:system` | Does Radar refuse to read Secrets? | What people see |
|---|---|---|---|
| `auto` (default) | Secrets get/list/watch cluster-wide whenever `rbac.secrets`, `rbac.helm`, auth or Radar Cloud is on, plus the credential-bearing reads of VictoriaMetrics, BGPPeer, kagent, External Secrets generators, Logging operator outputs and ClickHouse | No | Secrets, certificates from TLS Secrets and Helm release checks in every namespace, filtered by each person's own access |
| `manual` | No Secret read and none of those credential-bearing reads. You grant what you choose with your own Role, ClusterRole or `rbac.additionalRules` | No: Radar reads Secrets wherever your grant allows | The same views, from the namespaces you granted. They name every other namespace as not collected, so a missing Secret or certificate there isn't read as absent |
| `none` | No Secret read and none of those credential-bearing reads | Yes: Radar's own identities never read Secrets, even where other RBAC allows it | Signed-in people read the Secrets list and Secret pages live, as themselves (see [below](#radar-with-no-secret-access)). Without sign-in, and in search, counts, change history and the Certificates page, those views say Secrets aren't collected on this cluster |

Under `manual`, the Secrets list and certificates show what Radar collected, filtered by each person's own access. A person who can read Secrets in a namespace you didn't grant Radar doesn't see them there in those views. What Radar does as the person, such as reading Helm release details with auth or Radar Cloud on, uses their own access, as in every mode.

Radar checks every namespace, however many the cluster has. It checks again every 5 minutes and whenever a namespace is created, so a grant you add or remove is picked up within 5 minutes, with no restart: Radar reloads its caches, and stops serving Secrets from a namespace whose grant you removed.

For example, to let Radar read Secrets only in its own namespace (`radar` here) and in `cert-manager`:

```yaml
rbac:
  secretAccess: manual
  traffic: false
```

```yaml
# Apply once per namespace: radar and cert-manager.
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: radar-secrets-read
  namespace: cert-manager
rules:
  - apiGroups: [""]
    resources: ["secrets"]
    verbs: ["get", "list", "watch"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: radar-secrets-read
  namespace: cert-manager
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: radar-secrets-read
subjects:
  - kind: ServiceAccount
    name: radar       # Radar's ServiceAccount: kubectl -n radar get deploy radar -o jsonpath='{.spec.template.spec.serviceAccountName}'
    namespace: radar
```

With `manual`, the chart drops the `rbac.traffic` rule (grant those two Secrets yourself if you want Hubble and Calico traffic) and refuses to render with `rbac.secrets` or `rbac.crdGroups.all`, which would grant Secrets back cluster-wide, and with `rbac.helm` without auth or Radar Cloud, whose write grant covers Secrets in every namespace. `rbac.additionalRules`, `rbac.additionalCrdGroups` and `rbac.selfUpgrade` stay allowed: they are ways to grant Radar what you choose. Upgrades from Radar Cloud also need `list` on Secrets in Radar's namespace, which the example above grants.

## Namespace protection

Before you turn it on for an existing install:

- Check what else runs in Radar's namespace. Once this is on, people signed in to Radar can't change it through Radar. If they need to, move Radar to a namespace of its own first.
- Make sure you can manage Radar without Radar: your own kubectl, `helm upgrade` or your GitOps tool. That is also how you turn it off again.
- Decide who is exempt (`exemptGroups`, see [Who is allowed](#who-is-allowed)) and whether owners may still upgrade Radar from Radar Cloud (`rbac.selfUpgrade`, see [Upgrading Radar](#upgrading-radar-while-namespace-protection-is-on)).
- Turn it on in one non-production cluster first, and [check that it's on](#check-that-its-on) there.

```yaml
namespaceProtection:
  enabled: true
  additionalNamespaces: [kube-system]
```

With `namespaceProtection.enabled`, people signed in to Radar can't do these, through Radar, in the namespace Radar runs in or in the namespaces in `additionalNamespaces`:

- create, change or delete anything, including evicting a Pod or installing a Helm release there
- open a terminal, debug shell or file browser, forward a port, or reach a Service or Pod through Radar's proxy, including the AI assistant's requests to a Service
- see Secrets: the Secrets list, Secret pages, search, certificates, Argo CD destinations and the AI assistant leave them out, names included

They still see workloads, logs and events in those namespaces, and everything outside them works as before. The Terminal and Forward buttons don't appear. A request made anyway, for example over MCP, is refused with a message that starts "Blocked in Radar" and names the namespace.

It works with any sign-in: Radar Cloud, OIDC or an auth proxy. Without sign-in everyone using Radar acts as Radar itself, so there is nobody to block: the chart refuses `namespaceProtection.enabled: true` with `auth.mode: none` and no Radar Cloud, and Radar started by hand with `--namespace-protection` logs a warning. It needs Radar 1.25.0 or later; the chart refuses to render if `image.tag` pins an older version.

### Who is allowed

Namespace protection applies to everyone signed in to Radar, Radar Cloud owners included. Radar Cloud is what tells Radar who is an owner, so if an owner's session were stolen, or Radar Cloud itself were compromised, an owner exemption would let that request past both Radar's check and the admission policy. Owners can still upgrade Radar from Radar Cloud when `rbac.selfUpgrade` is `true` (see [below](#upgrading-radar-while-namespace-protection-is-on)), and change these namespaces with their own kubectl, Helm or GitOps.

To exempt a group, list it in `exemptGroups`. `[radar:owner]` exempts Radar Cloud owners; with OIDC or an auth proxy, use your provider's group names, for example `platform-admins`.

If owners also get the Helm admin role cluster-wide (`rbac.helm` and `cloud.defaultRbac.helm.ownerAdmin`, both on in Radar Cloud's install command, without `rbac.namespaces`), they can change admission policies through Radar, so they can remove namespaceProtection's policy. Radar's own check still refuses them. To keep the policy out of their reach too, set `cloud.defaultRbac.helm.ownerAdmin: false`. The install notes of the install that holds the policy say so when owners are blocked and that role is bound.

### The admission policy

`namespaceProtection.admissionPolicy` adds a ValidatingAdmissionPolicy, so Kubernetes itself also refuses blocked changes, shells and port-forwards. It catches a change even if Radar's own check misses one.

| Value | Result |
|---|---|
| `auto` (default) | On with Kubernetes 1.30 and later, off before |
| `true` | Required. The chart refuses to render before Kubernetes 1.30 |
| `false` | Radar's own check only |

While namespace protection is on, Radar adds the group `radar:through-radar` to every request it sends to Kubernetes for a person. The policy matches only requests that carry that group and none of `exemptGroups`, so Helm, Argo CD, Flux, CI and people's own kubectl aren't affected. The group isn't bound to any role, so it grants nothing. Changes to other cluster-scoped objects, such as cordoning a node or creating a CRD, aren't blocked. The blocked Namespace objects themselves are: they can't be changed or deleted through Radar.

The policy doesn't cover reads. Secrets in blocked namespaces are hidden by Radar's own check only.

With `auth.kubernetesCredentials: user-token`, Radar sends each person's own token and can't add the group, so only Radar's own check applies.

### Upgrading Radar while namespace protection is on

While namespace protection is on, Radar doesn't upgrade itself from Radar Cloud unless `rbac.selfUpgrade` is `true`. Upgrade with `helm upgrade` instead.

| `rbac.selfUpgrade` | Protection off | Protection on |
|---|---|---|
| `false` (default) | The chart doesn't grant upgrades. Another role that grants Radar's ServiceAccount the same access still allows them; set `disableSelfUpgrade: true` to refuse them whatever RBAC allows | No upgrades from Radar Cloud |
| `auto` | Upgrades from Radar Cloud when Radar Cloud is on | No upgrades from Radar Cloud |
| `true` | Upgrades from Radar Cloud | Upgrades from Radar Cloud. Where the admission policy renders, Radar's own changes to its Deployment are limited to the image tag or digest |

With namespace protection on and `false` or `auto`, Radar refuses the upgrade even if another role grants it the permission.

Kubernetes RBAC can't limit `patch` to one field, so the permission an upgrade needs lets Radar's ServiceAccount change any part of its own Deployment: command, environment, volumes, the ServiceAccount it runs as. With namespace protection on and `true`, a second admission policy closes that where namespaceProtection's admission policy renders (Kubernetes 1.30 and later, `admissionPolicy` not `false`). It lets Radar's ServiceAccount change only container images on its own Deployment, to another tag, a `sha256` digest, or both, in the same repository. Every other change it makes to that Deployment is refused: any other field, including owner references, labels, finalizers and annotations, except Helm's two release annotations for this release. So are deleting the Deployment, scaling it and changing its status, in case another rule grants them. With sign-in or Radar Cloud on, the chart gives Radar no other access to its Deployment, unless you add it with `rbac.additionalRules`. Without either, `rbac.helm` gives Radar's ServiceAccount write access to everything, and there is nobody signed in for namespace protection to apply to. It doesn't limit Radar's token in general: outside `auth.impersonation.mode: constrained`, Radar's ServiceAccount may impersonate any user, which is why namespace protection keeps people from reaching the token through Radar. Changes from Helm, kubectl and anyone else are untouched. An upgrade re-applies the Deployment as Helm last installed it, with only the image swapped. If someone changed a field Helm sets, such as a memory limit, that would revert it, so the policy refuses the upgrade; upgrade with `helm upgrade` instead. Fields Helm doesn't set, such as an added environment variable, stay in place.

Where the policy doesn't render, the install notes warn that Radar can still change any part of its own Deployment, not only the image, and that setting `rbac.selfUpgrade=auto` turns upgrades off while namespace protection is on.

Whichever version Radar Cloud asks for, Radar upgrades itself only to a newer stable release. It refuses an older version: going back is a rollback, for `helm rollback`. It also refuses a pre-release, such as `1.25.0-rc.1`, or a development build, unless `selfUpgradeAllowPrerelease: true`. Asking for the version Radar already runs changes nothing.

### Radar reading another cluster

When Radar reads another cluster through `remoteCluster.kubeconfigSecret`, you have two installs: Radar itself, and the `rbacOnly` install that gives it access in the cluster it reads. Turn namespace protection on in both, with the same `exemptGroups`.

On the Radar install, list the namespace the `rbacOnly` install is in:

```yaml
namespaceProtection:
  enabled: true
  additionalNamespaces: [radar]
```

On the `rbacOnly` install:

```yaml
namespaceProtection:
  enabled: true
```

Radar's own check comes from the first install, and the admission policy from the second. If only one has it on, or their `exemptGroups` differ, Kubernetes and Radar disagree about who is blocked.

### What it doesn't cover

- Changes made by Argo CD, Flux or other controllers on someone's behalf. A member who can create an Argo CD Application can still deploy into a blocked namespace through Argo CD.
- People's own kubectl or other credentials.
- Groups you list in `exemptGroups`.
- Privileged pods elsewhere in the cluster, including Radar's own node debug shell. Someone who can run a privileged pod on the node Radar runs on can read Radar's token from that node. To close this, enforce [Pod Security](https://kubernetes.io/docs/concepts/security/pod-security-admission/) `baseline` or `restricted` on the namespaces people can deploy to.
- Owners with the Helm admin role. They can create their own credentials through Radar and use them outside it. Set `cloud.defaultRbac.helm.ownerAdmin: false` to take that role away.

### Check that it's on

Radar doesn't show whether Kubernetes enforces namespace protection, so check after the upgrade.

Radar runs with namespace protection on when the rollout has finished and the args include `--namespace-protection`:

```bash
kubectl -n radar rollout status deploy/radar
kubectl -n radar get deploy radar -o jsonpath='{.spec.template.spec.containers[?(@.name=="radar")].args}'
```

On Kubernetes 1.30 and later, the admission policy and its binding exist. With release `radar` in namespace `radar` they are named `radar-radar-namespace-protection`, and with `rbac.selfUpgrade: true` there is a second pair, `radar-radar-self-upgrade-image-only`. Before 1.30, or with `admissionPolicy: false`, there are none and only Radar's own check applies.

```bash
kubectl get validatingadmissionpolicy,validatingadmissionpolicybinding | grep -e namespace-protection -e self-upgrade-image-only
```

Then sign in to Radar as someone outside `exemptGroups` and try to change something in Radar's namespace, for example scale a Deployment there. Radar refuses with a message that starts "Blocked in Radar". Use your release name and namespace.

### Check that the policy refuses

`kubectl auth can-i` doesn't see Radar's own check or the admission policy. To check the policy, send a dry-run request the way Radar would for a member:

```bash
kubectl run probe -n radar --image=busybox --dry-run=server \
  --as=someone --as-group=radar:member --as-group=radar:through-radar
```

Kubernetes refuses it with a message that starts "Blocked in Radar". Use your Radar namespace.

## Recipes

### Radar with no Secret access

```yaml
rbac:
  secretAccess: none
  traffic: false
```

On a cluster connected to Radar Cloud, also set `selfUpgrade: false`, and `secrets: false` if the cluster was connected by an install command that set it. The chart names any value it refuses.

Signed-in people still browse Secrets. Their Secrets list and Secret pages (and `list_resources` / `get_resource` over MCP) go to Kubernetes as them on each request: impersonating them, or with their own token under `auth.kubernetesCredentials: user-token`. Radar keeps nothing it reads this way. A list reads at most 25,000 Secrets, or fewer with `maxItems`, and a namespace Kubernetes refuses is reported as a gap rather than dropped. The page doesn't refresh itself; use Refresh. The list's Expires column is read the same way. Search, counts, the change timeline and the Certificates page still come from what Radar collects, so they have no Secrets. Under `manual` nothing is read live: people see what Radar collected, filtered by their own access.

### Protect Radar's namespace and kube-system

```yaml
namespaceProtection:
  enabled: true
  additionalNamespaces: [kube-system]
rbac:
  selfUpgrade: auto
```

Nobody signed in, owners included, can change anything, open shells or see Secrets in Radar's namespace and `kube-system` through Radar. To exempt owners, add `exemptGroups: [radar:owner]`. Upgrades from Radar Cloud turn off; upgrade with Helm, or set `selfUpgrade: true` to keep them.

On a cluster already connected to Radar Cloud, add this to the values the cluster runs with:

```bash
helm upgrade radar skyhook/radar -n radar --reset-then-reuse-values \
  --set namespaceProtection.enabled=true \
  --set 'namespaceProtection.additionalNamespaces={kube-system}' \
  --set rbac.selfUpgrade=auto
```

Use your release name and namespace. Clusters connected by Radar Cloud's install command have `rbac.selfUpgrade=true` stored, which would keep upgrades on.

### Read-only for everyone in Radar Cloud

```yaml
disableExec: true
disableHelmWrite: true
rbac:
  secretAccess: none
  traffic: false
  secrets: false
  selfUpgrade: false
  helm: false
  podExec: false
  portForward: false
cloud:
  defaultRbac:
    ownerClusterRole: view
    memberClusterRole: view
    viewerClusterRole: view
    nodeOps: false
    integrationWrite:
      argocd: {owner: false}
      velero: {owner: false}
      cnpg: {owner: false}
      velero-download: {owner: false}
```

Mapping the tiers to `view` alone leaves the owner integration-write grants in place. `secretAccess: none` keeps Radar from reading Secrets, and `view` keeps people from reading them. If Radar may keep reading Secrets, drop only the `secretAccess: none` line. `secretAccess: none` also drops `traffic`, the read of the two Secrets live traffic from Hubble and Calico needs, and `traffic: false` says so; without `secretAccess: none`, Radar Cloud reads those Secrets anyway. Radar Cloud's install command turns on `selfUpgrade` and `helm`, and earlier versions of it also turned on `secrets`. The chart refuses them together with `secretAccess: none` and `disableHelmWrite`, so the recipe turns them off. `secrets` grants nothing more in Radar Cloud, which reads Secrets whenever `secretAccess` is `auto`. The install command also turns on `portForward`, which lets the ServiceAccount port-forward to any pod. Radar running in a pod uses it only for its own fallback tunnels to Hubble and Calico Goldmane, and people can't port-forward through it, so the recipe turns it off. `disableExec` already drops the ServiceAccount's exec grant, and `podExec: false` clears a `true` that an earlier install stored.

On Kubernetes 1.36 or later, also set `auth.impersonation.mode: constrained` with no grants. Then nobody can change anything through Radar, not even cluster admins, and Kubernetes enforces it. Constrained mode refuses to render with `rbac.portForward: true` or `rbac.selfUpgrade: true`, and the install command sets both. `rbac.selfUpgrade: auto` renders and turns upgrades off in this mode. The recipe above turns both off and clears a stored `podExec: true`, so apply it first or in the same upgrade. See the chart README's [Constrained impersonation](../deploy/helm/radar/README.md#constrained-impersonation).

Add these to the values the cluster already runs with, or the cluster loses its name and token and disconnects from Radar Cloud. You don't need the original install command:

```bash
helm get values radar -n radar          # what the cluster runs with now
helm upgrade radar skyhook/radar -n radar --reset-then-reuse-values -f read-only.yaml
```

Use your release name and namespace. If the chart refuses to render, nothing has changed on the cluster yet; fix the value it names and run the upgrade again.

### Only some people on this cluster

Turn off the tier bindings on this cluster and bind the people or groups you choose. With the default `auth.kubernetesCredentials: impersonate`, Radar Cloud sends each person to Kubernetes as these groups. With `user-token`, Kubernetes sees the identity in each person's token instead, so bind the usernames and groups your API server accepts from your identity provider.

| Group | Example |
|---|---|
| `radar:email:<email in lowercase>` | `radar:email:alice@example.com` |
| `radar:user:<user id>` | the `user_id` from the organization members API |
| `radar:idp:<group>` | a group from your identity provider, when it sends groups. Google sends none at sign-in: on a self-hosted Radar Hub, turn on `auth.oidc.googleGroups` ([setup](https://radarhq.io/docs/cloud/self-hosted/auth#google-workspace-groups)), and groups arrive as `radar:idp:<group email>` |

Do it in this order, so nobody loses access in between:

1. Check that the group arrives. A member of the group opens Settings → Sessions and finds it under Directory groups.
2. Bind the group. `view` covers workloads, logs and events. The chart's own read roles add what `view` doesn't: `<release>-cluster-read` for Nodes, PersistentVolumes, StorageClasses and CRDs, and `<release>-integration-read-cluster` and `<release>-integration-read-namespaced` for the integrations Radar shows. None of them grants Secrets, changes or exec. Find their names with `kubectl get clusterrole | grep -E 'cluster-read|integration-read'`. They exist while `cloud.systemRbac` or `cloud.aiRbac` is on, as it is by default.

   ```yaml
   apiVersion: rbac.authorization.k8s.io/v1
   kind: ClusterRoleBinding
   metadata:
     name: radar-prod-readers
   roleRef:
     apiGroup: rbac.authorization.k8s.io
     kind: ClusterRole
     name: view
   subjects:
     - apiGroup: rbac.authorization.k8s.io
       kind: Group
       name: radar:idp:prod-team@example.com
   ```

   Repeat for `radar-cluster-read` and the two integration read roles, using your release's names. With `rbac.namespaces`, use a RoleBinding to `view` and to `radar-integration-read-namespaced` in each listed namespace instead, so the group gets nothing outside the list.
3. Check the binding: `kubectl auth can-i --list --as=someone --as-group=radar:idp:prod-team@example.com`.
4. Upgrade with the tier bindings off, keeping the values the cluster runs with (`--reset-then-reuse-values`):

   ```yaml
   cloud:
     defaultRbac:
       create: false
   ```

Kubernetes permissions only add up. While the tier bindings exist, everyone in the organization keeps their tier's access, and a group binding adds to it rather than limiting it.

This controls what those people can read and do in this cluster. Radar Cloud still lists the cluster for everyone in the organization. Clusters connected later keep the tier bindings unless the organization's cluster access for new clusters is set to IdP groups (`auth.oidc.clusterAccess: idp` on a self-hosted Radar Hub). For the whole path, see [Read-only clusters](https://radarhq.io/docs/cloud/read-only-clusters) and [Switching an existing cluster to IdP groups](https://radarhq.io/docs/cloud/idp-groups#switching-an-existing-cluster-to-idp-groups).

Bind only specific groups your own organization owns. An identity provider can send every group a person is in, including all-staff groups and groups another organization owns. Those grant nothing until you bind them.

An email binding follows the address: if it is renamed or given to someone else, update the binding. A `radar:user:` binding follows the person. A group email can be renamed too; update the binding when it is.

### Bring your own RBAC

```yaml
rbac:
  create: false
  selfUpgrade: false
cloud:
  defaultRbac:
    create: false
```

With `rbac.create: false` the chart creates no Role, ClusterRole or binding of any kind, for Radar or for people. The chart refuses to render while `cloud.defaultRbac.create` or `rbac.selfUpgrade` still asks for one. You then supply everything below. A missing grant doesn't stop Radar from starting; the feature that needs it stops working.

| Who | What to grant | Without it |
|---|---|---|
| Radar's ServiceAccount: collection | `get`, `list`, `watch` on each kind you want Radar to show, cluster-wide or per namespace. Render the chart with `rbac.create: true` and your other values to see the full list for your version. The built-in `view` role is not enough: it leaves out nodes, other cluster-scoped kinds and CRDs | Those kinds are missing from every view |
| Radar's ServiceAccount: access checks | `create` on `selfsubjectaccessreviews`; with auth or Radar Cloud, also `create` on `subjectaccessreviews`. Cluster-wide: a namespace RoleBinding can't grant these | Radar can't tell what each person may do, and refuses |
| Radar's ServiceAccount: acting as people | `impersonate` on `users` and `groups`, with auth or Radar Cloud; with constrained impersonation, the chart's ceiling roles instead. Not needed with `auth.kubernetesCredentials: user-token` | Every read and action made for a person fails |
| Radar Cloud people | Bindings for the groups `radar:owner`, `radar:member` and `radar:viewer` (the chart uses `admin`, `edit` and `view`), or per person as shown in [Only some people on this cluster](#only-some-people-on-this-cluster). Nodes, CRDs and add-on kinds need separate read rules for the same groups | People see the cluster in Radar Cloud but can read nothing in it |
| `radar:system` (Radar Cloud) | `view` or an equivalent read role for this group, plus Secret `get`, `list`, `watch` for Helm release alerts unless `rbac.secretAccess: none` | Background alerts and timeline collection lose coverage |
| `radar:ai:reader` (Radar Cloud) | Read-only workload and log access for this group, no Secrets | Automatic Diagnose can't read the cluster. Manual runs act as the person who starts them |
| Upgrades from Radar Cloud | `get` and `patch` on Radar's own Deployment (`resourceNames`), and `list` on Secrets in Radar's namespace, for Radar's ServiceAccount. Radar checks for these at startup. Not possible with `rbac.secretAccess: none` | Radar Cloud doesn't offer to upgrade this Radar; upgrade it with Helm |

Moving an existing install to your own RBAC: create your grants under different names, check them with the commands below, then upgrade with the values above. The upgrade deletes the chart's ClusterRoles and bindings, so doing it the other way round leaves Radar and people without access in between.

## Check the result

Each command proves one thing. Run them against the live cluster, not the rendered chart.

| Command | What it shows | What it doesn't |
|---|---|---|
| `kubectl auth can-i --list --as=system:serviceaccount:<namespace>:<serviceaccount>` | Every permission Radar's ServiceAccount holds directly, from any binding | What it can reach by impersonating someone |
| `kubectl auth can-i get secret hubble-relay-client-certs -n kube-system --as=system:serviceaccount:<namespace>:<serviceaccount>` | Whether a named Secret get remains. `can-i list secrets -A` doesn't cover it | |
| `kubectl auth can-i --list --as=radar:system --as-group=radar:system` | What background collection can read | |
| `kubectl auth can-i patch deployments.apps -n <namespace> --as=<user id> --as-group=radar:viewer --as-group=radar:email:<email> --as-group=system:authenticated` (add every group the person has) | What one person's Kubernetes RBAC allows through Radar | Radar's own refusals, such as [blocked namespaces](#namespace-protection), and admission policies. What other bindings give the same groups later |

After removing a grant, restart Radar. It keeps serving what it already cached until the cache is rebuilt.
