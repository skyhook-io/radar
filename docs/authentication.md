# Authentication & Authorization

Radar supports optional user authentication with per-user authorization powered by Kubernetes RBAC. When enabled, each user sees only the namespaces they have access to, and write operations (restart, scale, exec, Helm, etc.) are executed with the user's identity — so K8s RBAC controls what each user can do.

> **No auth by default.** When running locally or without `--auth-mode`, everything works exactly as before — no login, no restrictions. What that exposes depends on where Radar listens: see [Without authentication](#without-authentication).

## How It Works

```
User → [Auth Layer] → Radar Backend → K8s API (as user, via impersonation)
```

1. **Authentication** identifies the user (proxy headers or OIDC login)
2. **Reads** are filtered by namespace — Radar discovers which namespaces the user can access via `SubjectAccessReview` and only returns resources from those namespaces. Cluster-scoped resources (Nodes, PersistentVolumes, StorageClasses, ClusterRoles when `rbac.viewRBAC` is on, cluster-scoped CRDs, etc.) have no namespace to filter on, so they are gated per-kind via `SubjectAccessReview`: a user sees them only if their own RBAC permits listing that kind. Cluster-wide pod visibility does **not** imply Node/PV visibility — each cluster-scoped read goes through its own check.
3. **Writes** use K8s impersonation — Radar makes the K8s API call as the authenticated user, so K8s RBAC decides whether it's allowed
4. **UI adapts** — capability checks run per-user, so buttons (exec, restart, scale, Helm) only appear if the user has permission. Radar normally caches capability checks for a minute. If a check fails or Kubernetes reports an evaluation error without an explicit decision, Radar caches the incomplete result for five seconds and the UI retries with backoff. An explicit allow or deny still stands.

Radar doesn't have its own role/permission system. It delegates everything to K8s RBAC, which means permissions are managed with standard K8s tooling (`kubectl`, Terraform, GitOps, etc.).

### Read granularity: namespace-level

For **namespaced** resources, reads are authorized at **namespace granularity**: if your RBAC lets you access a namespace, Radar shows the namespaced resources in it. Radar does **not** additionally check per-resource-kind RBAC for most namespaced kinds — so a user who can read Pods in a namespace also sees ConfigMaps, Services, etc. in that namespace through Radar, even if their RBAC wouldn't allow `kubectl get configmaps` directly.

This is a deliberate tradeoff that follows from how Radar reads the cluster. Rather than calling the Kubernetes API on every request, Radar watches each resource kind once under its own ServiceAccount and serves reads from an in-memory cache shared by all users — that's what makes it fast on large clusters and able to render topology and real-time views. Because the cache is populated by Radar's identity, not yours, per-user access has to be re-derived by asking Kubernetes "is this user allowed?" via `SubjectAccessReview`. Doing that at namespace granularity is one such check per namespace; doing it per-resource-kind would be a check for *every kind in every namespace* on *every* read — many times the API-server load, and worst exactly on the large, multi-namespace clusters where the shared cache matters most. So namespace membership is the per-user filter, and per-kind checks are reserved for the cases below where the exposure is highest.

These kinds are gated more tightly, per-resource-kind, because the shared cache can hold data the user's own RBAC wouldn't grant:

- **Secrets** (and Secret-derived data such as TLS certificate metadata) — shown only if the user can list Secrets in that namespace.
  [Sveltos destinations](integrations.md#which-cluster-a-registration-points-to) are an exception.
  Namespace visibility lets you see connection facts and lookup results without Secret access.
  Registration editors can probe Secret names and keys in the same namespace, including whether a Secret has multiple keys. Radar uses its own Secret permissions.
- **Roles, RoleBindings and LimitRanges** — lists, detail pages, counts, search and MCP reads require the caller’s exact permission on that kind in the namespace (`list` for inventories, `get` for a single object).
- **Trivy Operator reports** (the `aquasecurity.github.io` group: VulnerabilityReports, ExposedSecretReports, ConfigAuditReports, SbomReports and the rest): shown only if the user can list that report kind in that namespace, and across all namespaces at once only with a cluster-wide grant. An ExposedSecretReport holds the secret Trivy found in an image, so reports are treated like Secrets in lists, detail pages, counts, search and the MCP tools.
- **MetalLB BGPPeers** (`metallb.io`) — a peer can hold its BGP session password inline, so lists, detail pages, counts, search and MCP reads require the caller's exact permission on BGPPeers in the namespace, as for Roles. Calico's BGPPeer, in another API group, uses namespace visibility.
- **kagent RemoteMCPServers, ModelConfigs, Harnesses and SandboxTemplates** (`api.kagent.dev`) — their specs can hold inline credentials in request headers or runtime environment values, so lists, detail pages, counts, search, AI context, MCP reads and their Issues require the caller's exact permission on that kind in the namespace, as for Roles; they are never drawn in topology. kagent's other kinds use namespace visibility.
- **External Secrets Fakes, GeneratorStates, ClusterGenerators and Webhooks** (`generators.external-secrets.io`), **Logging operator Outputs, ClusterOutputs, SyslogNGOutputs and SyslogNGClusterOutputs** (`logging.banzaicloud.io`) and **ClickHouse installations, installation templates and operator configurations** (`clickhouse.altinity.com`): a Fake returns its literal values, a GeneratorState stores what a generator produced, a Webhook can send literal credentials in its request headers, a ClusterGenerator can embed any of them, logging outputs take literal credential values and ClickHouse takes plaintext user passwords, so lists, detail pages, counts, search, AI context, MCP reads and their Issues require the caller's exact permission on that kind in the namespace, as for Roles; they are never drawn in topology. The other kinds in these groups use namespace visibility.
- **Sveltos ClusterReports** (`config.projectsveltos.io`) can include Secret values in dry-run diffs. You need `list` on ClusterReports to browse them and `get` to open one in the report’s namespace.
- **Cluster-scoped resources** (Nodes, PersistentVolumes, ClusterRoles, cluster-scoped CRDs, etc.) — shown only if the user's RBAC permits listing that kind.

Issues follow the same rule: you see an issue only if you could open its resource. A namespaced resource needs namespace access, the tightly gated namespaced kinds above also need exact kind access, and a cluster-scoped resource needs list on its kind. A cluster-scoped resource's issues are composed across namespaces, so a Node's issues can draw on Pods anywhere, but only rows from namespaces you can access feed them: another namespace's Pods never appear among its members or in its blast radius. Issues roll up to a resource's owner, such as a Pod's Deployment, only if you could open the owner; otherwise the issue stays on the resource. A finding drawn from a Secret's history reaches you without that history if you can't read the Secret: a Pod still running with environment values from a Secret that changed is flagged, with the restart it needs, but not which Secret or keys changed, or when. A finding that something your resource names does not exist (an Ingress's TLS Secret or IngressClass, a PVC's StorageClass, a RoleBinding's ClusterRole) is shown with namespace access: it says only that a name you can already read is missing, and Kubernetes reports a missing StorageClass in the PVC's events too. The Home dashboard's problem list and the MCP tools follow the same rules. The per-resource Issues view says when something was withheld, rather than showing an empty list as "none".

Search uses the same exact list permissions as resource reads for Secrets, Roles, RoleBindings, LimitRanges, Trivy reports, Sveltos ClusterReports, MetalLB BGPPeers, kagent RemoteMCPServers, ModelConfigs, Harnesses and SandboxTemplates, External Secrets Fakes, GeneratorStates, ClusterGenerators and Webhooks, Logging operator Outputs, ClusterOutputs, SyslogNGOutputs and SyslogNGClusterOutputs, and ClickHouse installations, installation templates and operator configurations. Ordinary namespaced kinds, including ServiceAccounts, NetworkPolicies, ResourceQuotas and dynamic CRDs, use namespace visibility, as resource lists do. Sensitive-kind checks try a cluster-wide SAR first and fan out over visible namespaces only after a denial. Your own access is the scope of a search, so its coverage response reports a denial only for a kind or namespace the query names, keeping caller denial, failed permission checks and collector limitations apart; see [Search coverage](mcp.md#search-coverage-and-cel-object-filters).

**If namespace-level isn't tight enough for you**, scope the boundary at the cache instead of at read time: run a Radar instance per trust boundary and give each one a **namespace-scoped ServiceAccount** (a `Role`/`RoleBinding`, no `ClusterRole`) limited to that boundary's namespaces. Radar detects the restricted permissions at startup and only watches and caches what its ServiceAccount can list — so the instance simply never holds another team's data, and there's nothing to over-expose. Point each team at their own instance (an ingress or auth proxy can route them). With the Helm chart, set `rbac.namespaces` to that boundary's namespaces; see [In-Cluster Deployment → namespace-scoped RBAC](in-cluster.md) for this and for the `rbac.create: false` + custom `Role` setup.

Ownership answers (owners, children, and which GitOps manager manages an object) follow the same namespace rule in the UI.
REST AI context and MCP additionally require exact-kind `get` access for ownership and manager references, so their
answers can be narrower than the UI's. A manager the caller can't read contributes no evidence; a name in the object's
own metadata stays as a `withheld` claim, and the answer says it is `narrowed`. These reference checks do not support
`resourceNames`-only grants. See the [ownership contract](ownership.md#what-manages-an-object). The object's own
relationships (what it routes to, declares or selects) need only the access that opened it: its kind in its namespace
counts as readable for them, so a route you read through namespace access lists its readable backends even without a
`get` grant on its kind. Every reference the answer emits still needs its own `get` check.

Related Resources, the AI resource context and MCP `get_resource` name the ConfigMaps, Secrets, PVCs and ServiceAccount
a readable object's pod template references, a Pod's Node, an Ingress's TLS Secrets and a ServiceAccount's Secrets, and
Related Resources also the ResourceClaims a Pod's spec names and a Calico HostEndpoint's Node, even when you
can't read them, since the object's own YAML already shows those names. Such a reference carries `state: "denied"` (or `"access_unverified"` when Radar couldn't check your access), says
nothing about whether the object exists or its state, and opens nothing. Workload history never follows it. Objects
Radar finds by searching, such as a policy or monitor elsewhere that selects the object, are still withheld when you
can't read them; the answer says only that something related was withheld.

Relationship answers (what uses a ConfigMap, what a selector matches, what routes to a Service) follow the same
namespace rule. A search that spans namespaces, such as a ServiceMonitor's with `namespaceSelector: any`, matches
against Radar's cache first and then drops what you may not read, and the answer says it is `narrowed`. It never
returns the identities or bodies of what it dropped, but because you can write your own selectors, the mark can
reveal whether hidden cached objects match one: whether something in a namespace you can't see carries those labels.
A `narrowed` mark is not proof of a match, since a namespace Radar couldn't read also narrows the answer. If that is
too much for your setup, run a Radar instance per trust boundary, as described above.

Deletion-impact previews fetch the root as the caller and use caller-readable ownership data. Permission and collection gaps make the result partial; remote or unknown GitOps destinations expose no local inventory. See [Shared deletion preview](mcp.md#shared-deletion-preview). Policy coverage metadata is filtered alongside its referenced workloads; it does not reveal names from hidden namespaces.

### Image inspection

Authenticated requests (proxy, OIDC, or Radar Cloud) to `/api/images/metadata`,
`/api/images/inspect`, and `/api/images/file` must name a `pod` and `namespace`
(400 otherwise), so Radar only contacts the registry of an image a Pod runs. The
caller must have `get pods` in that namespace, and the image must match a
regular, init, or ephemeral container's spec image or status imageID digest reference.
Authorization failures deny access; an unavailable authorization check returns 503.
Registry credentials come from that Pod's `spec.imagePullSecrets`, each used only
if the caller can `get` that exact Secret or `create pods/exec` in the namespace.
Radar's own registry credentials (its Docker config and Google application default
credentials) are used only for callers with `create pods/exec`, and only to fetch
the digest the kubelet recorded as pulled for one of the Pod's containers. This
covers images pulled with the node's cloud identity and no pull secret, such as
Artifact Registry on GKE. Denied or non-authoritative checks drop the credential,
with anonymous fallback. The `pullSecrets` query parameter and ServiceAccount pull
secrets are ignored. Every registry request, including redirects and token
endpoints, is checked before Radar connects: link-local addresses (cloud metadata)
are refused, and loopback is refused in-cluster (locally it is allowed only for the
registry the Pod's image names). Private addresses are allowed, because self-hosted
registries often serve tokens or layers from a second internal host. Credentials
are sent only over HTTPS, as the node's container runtime does by default; a
registry that needs credentials over plain HTTP can't be inspected. Behind an HTTP
proxy, a request Radar can't pin to an address it has checked is refused rather
than left to the proxy. A refused request returns 403. Downloaded layers are cached
for a few minutes and shared by all users, keyed by the image's repository and
digest, so a cached image is only served after the caller has read its manifest
from that same repository.
Without an authenticated user, local image inspection keeps its existing
credential discovery and network behavior.

### Java4Shell registry access

[Workload source](workload-source.md) lookups (`GET /api/workloads/{kind}/{namespace}/{name}/source`) use Radar's guarded registry transport with always-blocked metadata/NAT64/`0.0.0.0/8` addresses and allow a second private token or blob host only when authenticated against a private named registry (public registries cannot pivot into private/CGNAT space). Java4Shell reads only the image manifest and config and keeps its existing credential rule unchanged. Because workload source lookups return only repository and commit values, their credential rule is looser for signed-in users: anyone who can `get` the Pod may use Radar's own credentials and the Pod's cached pull Secrets for it, without `get` on the Secret or `create pods/exec`. Upgrading an installation that already configures `RADAR_ECR_REGISTRIES` (or `RADAR_JAVA4SHELL_ECR_REGISTRIES`) or GKE Workload Identity ADC therefore extends that ambient metadata access to signed-in Pod readers for workload source lookups.

A running Pod tells Radar which image the node pulled. To check its Java version,
Radar makes a separate request to the registry for the manifest and image config.
A node can pull an image with its own IAM role even when Radar has no access to
that repository. If the report says **Registry authentication required**, that
image's Java version is still unknown.

| Where you run the check | How Radar can read private images |
| --- | --- |
| In-cluster UI, default Helm install (`auth.mode: none`) | Radar can use a Docker config Secret named in the workload Pod's `spec.imagePullSecrets` if Radar's ServiceAccount can read it into the cache. The default chart grants no Secret reads. Radar's own cloud and Docker credentials are disabled in this mode. |
| In-cluster UI, signed in | You need to list and get Pods in the workload namespace. Radar can use the Pod's pull Secret if it is in Radar's cache and you can `get` that Secret or `create pods/exec` there. With exec access, Radar can also use its own registry credentials. The check itself never executes a command in a Pod. |
| CLI or local loopback UI with auth off | Radar can use readable workload pull secrets and registry credentials on the machine running Radar. For private ECR, configure the registry host and a local AWS identity with pull access. [CLI setup and example](configuration.md#java4shell-cli) |

**Private ECR on EKS.** If the workload already names a usable pull secret,
Radar can use it as described above. For workloads pulled with node IAM and
no pull secret, choose where to run the check. If you use the default Helm
install, the quickest option is the [CLI with your AWS profile](configuration.md#java4shell-cli).
To run the check in a signed-in Radar UI, configure the installation once.

1. Associate a dedicated IAM role with **Radar's ServiceAccount** using EKS Pod Identity or IRSA.
   Allow `ecr:GetAuthorizationToken` on `*` and `ecr:BatchGetImage` and
   `ecr:GetDownloadUrlForLayer` on the repositories Radar should read.
   [Configure AWS access for a Kubernetes ServiceAccount](https://docs.aws.amazon.com/eks/latest/userguide/service-accounts.html)
2. Add the exact registry host from the report to Radar's Helm values and apply
   them to the release. Use a comma-separated value for multiple hosts.

   ```yaml
   env:
     - name: RADAR_ECR_REGISTRIES
       value: "123456789012.dkr.ecr.us-east-1.amazonaws.com"
   ```

   Radar also reads this setting's earlier name, `RADAR_JAVA4SHELL_ECR_REGISTRIES`,
   when `RADAR_ECR_REGISTRIES` is unset (setting `RADAR_ECR_REGISTRIES=""`
   explicitly overrides the earlier name). The same hosts also let Radar read
   private ECR images for a workload's [Source](workload-source.md) (for any
   signed-in Pod reader).

3. Once the updated Radar Pod is running, rerun the check as a signed-in user
   with the Pod read and exec permissions above.

Radar tries anonymous reads first and disables EC2 instance metadata credential
discovery. It checks private access on every scan. Only Pods with matching
credential access share a private result within a scan. Credentials travel over
HTTPS, and Radar pins registry connections to checked addresses and refuses
loopback and link-local addresses.

### Prometheus metrics

Charts of a specific resource are gated like the resource itself: you see them only if you can read what they chart. The surfaces that can't be tied to one resource — raw PromQL, metric discovery, alert rules and the cluster-wide aggregate — are gated on listing Pods in **every** namespace, because a PromQL expression can't be namespace-filtered by inspecting it. Kubernetes' built-in `view` ClusterRole meets that bar, so binding `view` also grants read access to everything the Prometheus backend holds, `kube-system` and node-level series included.

Two consequences worth knowing before you deploy:

- A Role scoped with `resourceNames` doesn't pass the check, which needs the whole kind. It fails closed, so the user sees less rather than more.
- Radar queries Prometheus with its own credentials; only the *authorization* is per user. If several tenants share one Prometheus, that backend needs its own isolation — Radar's gate isn't what separates them.

## Agent Substrate API

Agent Substrate's actors, templates and workers come from Substrate's own API,
which authorizes by its own roles. With sign-in, Radar reads it as
`ate-system/ate-client`, and only for a person whose own Kubernetes access can
create a token for that ServiceAccount. Radar creates the token as that person
(impersonated, or with their own token in user-token mode) and never falls back
to its own ServiceAccount, so the chart grants Radar no token permission.
Radar Hub roles don't decide this access; Kubernetes RBAC does.

`ate-client` is usually a global owner in Substrate. Radar calls only
Substrate's read APIs, but anyone who can create its token can also use it
directly with `kubectl ate`, so grant that access accordingly.

Kubernetes's built-in `edit` role includes `create serviceaccounts/token`, and
`admin` inherits it, so people with either role in `ate-system` already qualify.
Under Radar Hub's default role bindings that includes members and owners,
wherever those bindings cover `ate-system`. The `view` role does not. To let
someone read without `edit`, bind a Role in `ate-system` granting `create` on
`serviceaccounts/token` with `resourceNames: [ate-client]`. Check a person's
access, adding `--as-group` for each of their groups:

```bash
kubectl auth can-i create serviceaccounts/ate-client --subresource=token \
  -n ate-system --as=alice --as-group=radar:member --as-group=system:authenticated
```

With [constrained impersonation](#constrained-impersonation), these reads also need
`operate` in `ate-system`.

To turn Substrate API reads off for everyone on an in-cluster Radar or Radar Hub,
set `substrate.api.enabled=false`. A private local Radar's saved connection is not
affected.

## Without authentication

Radar runs without authentication unless you configure it. Where it listens
decides who can use it:

- **Loopback** (the CLI and Desktop default, `127.0.0.1`): only programs on the
  same machine reach Radar, and they act as your kubeconfig user, as `kubectl`
  would.
- **Shared** (any other `--listen-address`, including the `0.0.0.0` the Docker
  image and Helm chart set): **anyone who can reach Radar's address is a full
  user**, acting with Radar's ServiceAccount or kubeconfig identity. Keep such a
  listener inside a network where everyone is trusted with that identity, or
  enable authentication.

Two things still hold on a shared listener without authentication:

1. **A web page cannot use Radar.** A site open in a user's browser cannot act
   through it: Radar answers only hostnames a page cannot point at Radar's
   address (see [HTTP Listener](configuration.md#http-listener)), refuses
   changes a browser started from another site (the browser itself keeps that
   site from reading Radar's answers), and checks the origin of pod terminal
   connections and `/mcp`.
2. **Radar grants no more than its Kubernetes identity.** It gives no access to
   the machine or process it runs in:
   - Agent Substrate API reads are off: without sign-in, Radar cannot tell who is asking, and it never lends its own access;
   - renewing a cert-manager Certificate is off: anyone who reaches Radar could use up a certificate authority's rate limit;
   - Velero downloads open no port-forward to a store inside the cluster;
   - the host local terminal is unavailable;
   - a cluster proxy can't be saved, so no one can send Radar's Kubernetes
     traffic through a proxy of their choosing;
   - profiling is off unless `RADAR_PPROF` turns it on;
   - in a cluster, integration settings are set by the operator (Helm values or
     flags), not from the UI;
   - saved Prometheus credentials are sent only to the server they were
     configured for;
   - connecting the cluster to Radar Cloud, which outlasts the request, needs an
     explicit acknowledgement.

On a Sveltos management cluster, anyone who reaches this listener can read
[registration destinations](integrations.md#which-cluster-a-registration-points-to).
Radar uses its own Secret permissions to report API hosts, path hashes and CA
fingerprints. `rbac.secretAccess: none` stops these lookups.

**Pod Debug** needs `create pods/exec` and `update pods/ephemeralcontainers`.
The chart's default values don't give them to Radar's ServiceAccount; binding
them, or `rbac.helm: true`, does, and a kubeconfig identity may already have
them. Everyone who reaches Radar can then start a debug container, with the
Automatic or Restricted profile only: Radar refuses General here, since in a Pod
with `hostPID` it can read the node's files and trace its processes. Everyone
who can open a terminal in a running debug container can also stop it, whoever
started it. Radar refuses to start node debug here too. `--disable-exec` turns
all of this off. Removing a node debug Pod works in every case.

**Before turning sign-in off**, or disconnecting a release from Radar Cloud,
check two Helm values. With sign-in and Radar Cloud off, everyone who reaches
Radar acts as its ServiceAccount, and `rbac.helm: true` then gives that account
create, change and delete on every resource, while `rbac.podExec: true` lets it
open a shell in any pod. Turn them off first unless everyone on that network
should have that access. Disconnecting Radar Cloud while keeping `auth.mode: proxy`
keeps sign-in only if your own auth proxy is then the only path to Radar: Radar
accepts the user headers from any client that reaches it (see
[Proxy Mode](#proxy-mode)).

The browser request guard also covers `/metrics` and `/debug/pprof/*`. It refuses
`Sec-Fetch-Site: cross-site` and `same-site`. Headerless requests still pass that
guard, including browser requests over plain HTTP to non-localhost addresses;
the listener's authentication and profiling policy still apply. See
[Profiling](configuration.md#profiling) for diagnostic access.

## Auth Modes

| Mode | Flag | When to Use |
|------|------|-------------|
| `none` | `--auth-mode=none` | Local use, single-user, no restrictions needed (default) |
| `proxy` | `--auth-mode=proxy` | You already have an auth proxy (oauth2-proxy, Pomerium, Cloudflare Access, etc.) in front of your ingress |
| `oidc` | `--auth-mode=oidc` | You want Radar to handle login directly — no separate auth proxy needed |

**How to choose:** If your organization already routes internal tools through an auth proxy or SSO gateway, use **proxy** mode — it's zero config on the Radar side. If you want a standalone deployment with built-in login, use **OIDC** mode.

### Proxy Mode

Use this when you already have (or plan to deploy) an auth proxy like [oauth2-proxy](https://oauth2-proxy.github.io/oauth2-proxy/), Pomerium, Authelia, or similar. The proxy authenticates users and forwards their identity to Radar via HTTP headers.

**Flow:**
```
Browser → Auth Proxy → Radar
           sets X-Forwarded-User: alice@company.com
           sets X-Forwarded-Groups: sre-team,platform-eng
```

**Helm values:**
```yaml
auth:
  mode: proxy
  # Optional: customize header names (these are the defaults)
  # proxy:
  #   userHeader: X-Forwarded-User
  #   groupsHeader: X-Forwarded-Groups
```

**CLI flags:**
```bash
radar --auth-mode=proxy \
      --auth-user-header=X-Forwarded-User \
      --auth-groups-header=X-Forwarded-Groups
```

Groups can arrive as one comma-separated header or as one header per group, as proxies that forward Kubernetes impersonation headers send them (`groupsHeader: Impersonate-Group`). Radar refuses Kubernetes-reserved `system:` users and groups, except the group `system:authenticated`, which every signed-in user has.

In proxy mode, Radar reads identity headers on every request and ignores old Radar session cookies. Forward the current user and groups on API requests, WebSocket upgrades and event streams. A missing user returns HTTP 401 on protected routes. Missing groups can leave users signed in without group-based access.

> **Security:** Radar accepts these headers from any client that can reach it. Your ingress must strip the user and groups headers Radar reads (`X-Forwarded-User` and `X-Forwarded-Groups` unless you set `userHeader` / `groupsHeader`) from external requests, and the auth proxy must replace them with its own values, to prevent spoofing. The auth proxy should be the **only** path to Radar: with the Helm chart, set `networkPolicy` so only the proxy's pods can connect (see [Limiting who can reach Radar](../deploy/helm/radar/README.md#limiting-who-can-reach-radar)). Radar logs a warning at startup as a reminder.

> **Proxies:** Preserve the browser-facing `Host` header when proxying Radar. Radar accepts changes and pod exec sessions only from its own page, and it recognizes that page by comparing the browser's `Origin` with `Host` (or by `Sec-Fetch-Site`, which browsers send over HTTPS). If your proxy must rewrite `Host`, list the address users open Radar at in `trustedOrigins` (Helm) or `RADAR_TRUSTED_ORIGINS`. See [Changes fail with "Radar refused this request"](in-cluster.md#changes-fail-with-radar-refused-this-request).

> **Local terminal:** The host-level local terminal requires both a loopback-bound Radar listener and a loopback URL, and is unavailable when authentication is enabled. Unlike pod exec, it runs as the Radar process's operating-system user and cannot be safely impersonated per caller.

#### Check your proxy before upgrading

1. Sign in with group-only access. Verify your user and groups in `/api/auth/me`, then test a live view and a pod terminal.
2. Change group membership. Once the proxy refreshes its headers, reload open tabs and reconnect terminals to verify the new permissions. Existing streams keep their original identity.
3. If you configured proxy sign-out, confirm **Logout** ends the upstream session.

**Logout behavior:**

**Logout** clears any leftover Radar session cookie. If the upstream session stays active, the proxy signs the same user back in on the next request.

To make logout actually switch users, use one or both of these:

- **The proxy's sign-out URL:** `--auth-proxy-logout-url` (or `auth.proxy.logoutURL` in Helm), e.g. oauth2-proxy's `/oauth2/sign_out`. Radar redirects the browser there so the proxy ends its session.
- **The proxy's session cookies:** `--auth-proxy-logout-cookies` (or `auth.proxy.logoutCookies` in Helm), a list of cookie names where `*` matches any characters, e.g. `_oauth2_proxy*`. Logout deletes every matching cookie the browser sends, whether it was set for Radar's host or a parent domain, at `/` or on a path down to Radar's base path. The next request then goes back through the proxy's sign-in. Use it when the proxy has no sign-out URL, or when its sign-out URL leaves cookies behind on Radar's host. Each matching cookie adds one `Set-Cookie` header per parent domain and path, so list only the proxy's session cookies: behind nginx, a long hostname, a deep base path and many matches can exceed its default 4 KB response header buffer. Radar can only delete cookies the browser sends to Radar's address, and deleting them doesn't revoke them on the proxy: a copy taken from the browser keeps working until it expires.

If the proxy signs people in through a single sign-on provider that remembers them, the next sign-in can still happen without a password. Only that provider's own sign-out changes that.

When neither is set, the menu shows a note that the proxy may sign the user back in automatically.

> **Note:** HTTP Basic Auth has no reliable logout mechanism — browsers cache credentials and resend them. If you need user-switching, prefer a proxy with a real sign-out endpoint (oauth2-proxy, Authelia) over plain Basic Auth.

### OIDC Mode

Use this when you want Radar to handle login directly — no separate auth proxy needed. Radar redirects to your identity provider (Google, Okta, Dex, Keycloak, etc.), validates the token, and creates a session cookie.

We recommend registering a dedicated OIDC client for Radar rather than reusing the client ID your Kubernetes API server trusts. Radar's session holds the user's ID token for logout, so with a shared client a leaked Radar session could also be used against the API server.

**Flow:**
```
Browser → Radar → redirects to IdP → user logs in → callback → session cookie
```

**Helm values:**
```yaml
auth:
  mode: oidc
  secret: ""  # HMAC key for session cookies (auto-generated if empty, but sessions won't survive pod restarts)
  oidc:
    issuerURL: https://accounts.google.com    # Your OIDC provider
    clientID: your-client-id
    clientSecret: your-client-secret
    redirectURL: https://radar.example.com/auth/callback
    # usernameClaim: preferred_username        # Default: email, falling back to sub
    # displayNameClaim: name                   # Optional UI-only name; never used for RBAC
    groupsClaim: groups                        # JWT claim containing group membership
    # scopes: ["openid", "profile", "email", "groups"]  # Default — uncomment to override (e.g., drop "groups" for Google)
```

**Open Radar at the redirect URL's host.** Sign-in sets a cookie on the address you opened Radar at, and your identity provider sends you back to `redirectURL`, which must be registered with it exactly, including any base path. When the two hosts differ, for example Radar opened through a port-forward to `localhost` while `redirectURL` names `radar.example.com`, the callback has no cookie and sign-in fails with "missing state cookie".

**Scopes:** by default Radar requests `openid profile email groups` at the authorization endpoint. The `groups` scope is required by Dex, Keycloak, and most IdPs to actually include the groups claim in the ID token. If your IdP rejects unknown scopes (Google in particular doesn't define `groups`), override via `auth.oidc.scopes` / `--auth-oidc-scopes` to drop it or substitute the provider-specific equivalent.

**Username claim:** by default Radar uses the token's `email` claim as the Kubernetes username, falling back to `sub`. If your API server authenticates the same users with OIDC, set `auth.oidc.usernameClaim` / `--auth-oidc-username-claim` to the claim it maps (`--oidc-username-claim` or `claimMappings.username.claim`), and `usernamePrefix` to its prefix. Otherwise RBAC bindings that work in `kubectl` won't match in Radar. When the claim is set and missing from a token, Radar refuses the login rather than falling back to another claim.

**Display name:** the Kubernetes username can be a stable identifier such as `sub` that is unfriendly in the UI. Set `auth.oidc.displayNameClaim` / `--auth-oidc-display-name-claim` to show a different claim, such as `name`, in the signed-in user menu. It is presentation only: impersonation, RBAC, audit, and permissions views still use `usernameClaim`. Leave it empty to show the Kubernetes username, or to fall back to it when the display claim is missing, empty, non-string, or longer than 128 characters.

**Unverified email:** when the username comes from `email` and the token's `email_verified` claim is `false`, Radar refuses the login, the same way kube-apiserver rejects such a token. Tokens without `email_verified` are accepted. If your users' addresses are not verified at the IdP, verify them there or set `usernameClaim` to a claim that doesn't depend on email, such as `sub`. Radar checks this only at sign-in. If you set a fixed `auth.secret` or `auth.existingSecret`, sessions from before the upgrade keep working as long as they stay active; change the secret to sign everyone out.

**Split public/internal provider URLs:** Kubernetes deployments sometimes need the browser to use the canonical issuer URL while the Radar pod talks to the IdP through service DNS. Keep `issuerURL` set to the canonical browser-facing issuer; Radar still validates the token `iss` claim against that value. Set `internalIssuerURL` when the internal endpoint has the same path layout, and Radar will fetch discovery internally while deriving server-side token, userinfo, and JWKS URLs from the internal base:

```yaml
auth:
  mode: oidc
  oidc:
    issuerURL: http://authentik.example.com/application/o/radar/
    internalIssuerURL: http://authentik-server.authentik.svc.cluster.local/application/o/radar/
    clientID: radar
    redirectURL: https://radar.example.com/auth/callback
```

If the endpoints cannot be derived from the two issuer bases, override them explicitly. `authorizationURL` is browser-facing; `tokenURL`, `userInfoURL`, and `jwksURL` are server-side URLs used by the Radar process:

```yaml
auth:
  mode: oidc
  oidc:
    issuerURL: http://authentik.example.com/application/o/radar/
    authorizationURL: http://authentik.example.com/application/o/radar/authorize/
    tokenURL: http://authentik-server.authentik.svc.cluster.local/application/o/radar/token/
    userInfoURL: http://authentik-server.authentik.svc.cluster.local/application/o/radar/userinfo/
    jwksURL: http://authentik-server.authentik.svc.cluster.local/application/o/radar/jwks/
```

**Logout behavior:**

When a user clicks logout, Radar clears the local session cookie and — if the identity provider supports it — redirects the browser to the provider's logout endpoint ([RP-Initiated Logout](https://openid.net/specs/openid-connect-rpinitiated-1_0.html)) to terminate the SSO session as well. This prevents the common issue where the user appears to log out but is silently re-authenticated on the next visit.

Radar discovers the provider's `end_session_endpoint` automatically from the OIDC discovery document at startup. If the provider supports it (Okta, Keycloak, Azure AD), Radar redirects the browser there to terminate the SSO session. If the provider doesn't advertise `end_session_endpoint` (e.g., Google), Radar uses `prompt=login` on the next authorization request to force the IdP to show a login screen instead of silently re-authenticating. Check the startup logs for confirmation:

```
[oidc] RP-Initiated Logout enabled (end_session_endpoint discovered)
# or
[oidc] IdP does not advertise end_session_endpoint — will use prompt=login on next auth after logout
```

To redirect users back to Radar after IdP logout, set `--auth-oidc-post-logout-redirect-url` (or `auth.oidc.postLogoutRedirectURL` in Helm). This URL **must be registered** with your identity provider as a valid post-logout redirect URI.

**Back-Channel Logout (IdP-initiated session revocation):**

When an admin disables a user at the IdP level (e.g., disables an Okta account), Radar has no way to know — the existing session cookie remains valid until it expires. Back-Channel Logout ([spec](https://openid.net/specs/openid-connect-backchannel-1_0.html)) solves this: the IdP POSTs a signed `logout_token` to Radar's `/auth/backchannel-logout` endpoint, and Radar immediately revokes the matching session.

To enable, set `--auth-oidc-backchannel-logout` (or `auth.oidc.backchannelLogout: true` in Helm), then register `https://radar.example.com/auth/backchannel-logout` as the Back-Channel Logout URI in your IdP.

If Radar is served under a base path, the route sits at `{basePath}/auth/backchannel-logout` — register that. An unprefixed URI is not routed to Radar, and the IdP's POST is silently lost: disabling a user leaves their Radar session live until the cookie expires, which is the exact failure this feature exists to prevent.

```yaml
auth:
  mode: oidc
  oidc:
    issuerURL: https://your-idp.example.com
    clientID: radar
    backchannelLogout: true
```

Check the startup logs to confirm IdP support:
```
[oidc] Backchannel Logout enabled (sid-based revocation)
# or
[oidc] WARNING: --auth-oidc-backchannel-logout is set, but IdP does not advertise backchannel_logout_supported.
```

**Limitations:**
- **Single-replica only.** Revocations are stored in memory and not shared across pods. If Radar runs multiple replicas behind a load balancer, a revocation hitting one pod won't affect sessions on other pods.
- **Lost on restart.** If Radar restarts, all pending revocations are lost. The session will expire naturally at cookie TTL (4h default).
- **`sid` required for targeted revocation.** If the IdP's logout_token contains only `sub` (no `sid`), Radar cannot target the specific session — it logs a warning and the session expires at cookie TTL. Most major IdPs (Okta, Keycloak, Auth0, Azure AD) include `sid`.
- **Google does not support back-channel logout.** For Google, session exposure is bounded by cookie TTL only.

**Using K8s Secrets for sensitive values:**

For production, use K8s Secrets instead of storing credentials in Helm values (which are visible in Helm release history):

```yaml
auth:
  mode: oidc
  # Session signing key from a K8s Secret
  existingSecret: radar-auth-secret        # K8s Secret containing the HMAC key
  existingSecretKey: auth-secret            # Key within the Secret (default)
  oidc:
    issuerURL: https://accounts.google.com
    clientID: your-client-id
    # OIDC client secret from a K8s Secret
    existingSecret: radar-oidc-credentials  # K8s Secret containing the client secret
    clientSecretKey: client-secret           # Key within the Secret (default)
    redirectURL: https://radar.example.com/auth/callback
```

You can also mix approaches — use `existingSecret` for the client secret but pass `clientID` as a plain value (it's not sensitive).

**TLS configuration for self-signed certificates:**

If your OIDC provider uses a self-signed or internal CA certificate (e.g., on-prem Keycloak), use one of:

```yaml
auth:
  oidc:
    caCert: /etc/radar/oidc-ca.crt          # Path to CA certificate file (secure)
    # insecureSkipVerify: true              # Skip TLS verification (dev/test only)
```

When using `caCert` in Kubernetes, mount the CA certificate into the pod via a ConfigMap or Secret volume.

### MCP clients with OIDC

Enable `--mcp-oauth` (Helm: `mcp.oauth.enabled: true`) to let compatible remote MCP clients authenticate through Radar's existing OIDC browser login. Radar acts as the MCP authorization server: it supports discovery, public client registration, authorization code flow with mandatory S256 PKCE, explicit browser consent, and access/refresh tokens bound to the requested MCP endpoint. The identity provider's tokens remain inside Radar; MCP clients receive separate Radar credentials and use the same per-user Kubernetes RBAC boundary.

This option requires standalone OIDC mode, MCP enabled, exactly one replica, and an HTTPS `auth.oidc.redirectURL` whose path is `{basePath}/auth/callback`. It is unavailable in proxy, unauthenticated or Radar Cloud modes. Existing browser-session authentication continues to work.

MCP access tokens last 10 minutes; refresh tokens rotate with an absolute 24-hour grant limit. OAuth state is held in memory, so pod restarts require client re-registration and authorization even when `auth.existingSecret` preserves browser sessions. The chart uses `Recreate` rollouts when this option is enabled. See [Remote MCP authentication](mcp.md#remote-authentication-with-oidc) for deployment, client setup, discovery checks and ingress requirements.

### Radar Cloud mode

A workload cluster created by Cluster API can join a self-hosted Hub with no key
at all: see [joining with Radar's ServiceAccount token](service-account-token-enrollment.md).

If you see `RADAR_CLOUD_MODE` or `cloud.*` values in the chart, they control a specialized deployment mode used by [Radar Cloud](https://radarhq.io) — a hosted SaaS that lets a single Cloud frontend manage many in-cluster Radar instances over an outbound tunnel. You don't need to use it to run Radar standalone; leave `cloud.enabled: false` (the default).

Under cloud-mode (`RADAR_CLOUD_MODE=true`, set automatically by the chart when `cloud.enabled=true`), Radar:

- Forces `--auth-mode=proxy` with pinned `X-Forwarded-User` / `X-Forwarded-Groups` headers. Radar accepts those headers only on requests marked in-process by its authenticated Cloud tunnel; the ordinary pod TCP listener cannot assert Cloud identity.
- [Protects its own namespace](https://radarhq.io/docs/security/namespace-protection) when using its in-cluster ServiceAccount. Radar refuses changes, shells, port-forwards, Pod and Service proxy requests and Secret reads there for every role, including owners and background readers. The owner-only self-upgrade still runs as Radar.
- Ships three default ClusterRoleBindings mapping Cloud's `radar:owner` / `radar:member` / `radar:viewer` groups to the standard K8s `admin` / `edit` / `view` ClusterRoles. Configurable via `cloud.defaultRbac.*` in `values.yaml`.
- Adds a **cluster-read add-on** (`cloud.defaultRbac.clusterScopedRead.{viewer,member,owner}`, each default on) granting `get/list/watch` on infrastructure the built-in `view`/`edit`/`admin` roles exclude — Nodes, PersistentVolumes, StorageClasses, IngressClasses, PriorityClasses, RuntimeClasses, Leases (namespaced; the spec is only a holder and renew times — `edit`/`admin` already include them, so only viewers and the view-based system and AI grants gain), ClusterTrustBundles, CRDs, admission webhook configurations, and ValidatingAdmissionPolicies and their bindings — plus list-only Upgrade impact evidence for CSIDrivers, CSIStorageCapacities, legacy PodSecurityPolicies, and API flow-control configuration. When the matching collection is enabled, it also grants APIServices, PrometheusRules, Karpenter kinds, and node metrics. It does not grant Secrets, RBAC objects, API-server metrics, or kubelet proxy access. It's an independent axis per tier: set a tier `false` to make it namespaced-only (e.g. `clusterScopedRead.viewer: false`). Owner node cordon/drain is a separate cluster-scoped *write*, off by default (`cloud.defaultRbac.nodeOps`).
- Adds [managed Owner permissions](../deploy/helm/radar/README.md#cloud-owner-permissions) only for eligible Owners on direct cluster requests in impersonation mode, including MCP.
- Creates the default read grant for `radar:system`, Radar Cloud's alerts worker and timeline puller: a chart-owned role aggregated to match `view`, the cluster-read and integration-read add-ons, and cluster-wide Secret read. Helm release alerts and Secret changes in the timeline need Secret read; Helm stores releases as Secrets. No writes. Controlled by `cloud.systemRbac` (default `true`).
- Creates the default read grant for alert-triggered AI investigations, recorded in Kubernetes audit logs as `radar:ai:<org>`: `radar:ai:reader` receives permissions based on `view` plus the cluster-read and integration-read add-ons. Stock `view` excludes Secrets, but includes pod logs and ConfigMaps; roles labelled `aggregate-to-view` widen this grant too. Controlled by `cloud.aiRbac` (default `true`). Requests a person starts or follows up on use that person's identity and groups, including follow-ups on alert-triggered investigations. MCP clients also use the user's permissions.
- Treats `cloud.aiRbac` and `cloud.systemRbac` as controls for the chart's default grants, independent of `cloud.defaultRbac`. False or absent (including after a plain `--reuse-values` upgrade from an older chart) creates no default grant and leaves customer-created bindings untouched. These settings do not disable background jobs or automatic analysis; they control their default Kubernetes access.
- Requires cluster-admin-equivalent authority or `escalate` on ClusterRoles to create or update the AI/system aggregated roles, in addition to normal chart installation permissions. Restricted installers can set `cloud.aiRbac=false` and `cloud.systemRbac=false` and supply their own read-only group bindings.
- Uses the Cloud role (`radar:owner` / `radar:member` / `radar:viewer`) to gate Radar's own configuration (settings, integrations, audit settings, registered OCI chart sources, self-upgrade), which runs as Radar's ServiceAccount. A Cloud request with no role group (such as the Hub's `radar:system` background identity) is refused there. Kubernetes RBAC decides access to Helm releases and in-cluster probe Pods.
- Only Cloud owners can open **Debug Shell** on a node or run commands in an existing node debug Pod through Radar. This includes file browsing and debug containers because both run commands in a Pod with root access to the node. Radar reserves names of the form `radar-node-debug-<node>-<Unix timestamp>` in `default` for this purpose. Ordinary Pod terminals and cleanup keep their usual permission checks. Kubernetes still checks the owner's permissions and admission rules. To restrict privileged Pods across the cluster, enforce [Pod Security Admission](https://kubernetes.io/docs/concepts/security/pod-security-admission/).
- Does **not** grant `PodCertificateRequest` or `CertificateSigningRequest` access through the default Cloud tier bindings. Radar surfaces both APIs (PodCertificateRequests when Kubernetes 1.37 serves them), but a Cloud user can browse requests only when their Kubernetes RBAC independently grants `get/list` access. To opt in, bind a Role or ClusterRole granting `get/list/watch` on `certificates.k8s.io/podcertificaterequests` or a ClusterRole granting it on `certificates.k8s.io/certificatesigningrequests` to the intended `radar:*` groups. This stays separate because certificate-request metadata, including the requester's username, groups and authenticator extra data, is more sensitive than ordinary workload inventory.
- Restricts the ordinary pod/ClusterIP TCP listener to `/api/health` and a static page linking to Radar Cloud (no cluster data, no request data reflected); the full handler is served only over yamux streams from the outbound Cloud tunnel. Cloud mode also omits `/debug/pprof/*` and narrows auth exemptions to health only.

<a id="cloud-mode-helm-bindings"></a>
**Optional Upgrade impact metrics evidence.** The default Cloud bindings deliberately omit the broader API server `/metrics` endpoint and kubelet `nodes/proxy` access. Upgrade impact reports checks that depend on those sources as **Incomplete**. To enable deprecated-API request evidence for a tier, bind a separate ClusterRole granting `get` on `nonResourceURLs: ["/metrics"]` to its canonical `radar:viewer`, `radar:member`, or `radar:owner` group. Keep this opt-in separate from the default cluster-read role so operators can make the broader disclosure decision explicitly.

**Helm-specific bindings (when `rbac.helm=true`).** Helm's pre-flight existence check needs cluster-scoped reads/writes that the K8s built-in `admin`/`edit`/`view` ClusterRoles don't grant. The chart emits two add-on ClusterRoles, split by trust tier:

- `radar-helm` — create/update/patch/delete on CRDs, Namespaces, StorageClasses, CSIDrivers, VolumeAttachments, PriorityClasses, RuntimeClasses and PodDisruptionBudgets. Bound to `radar:owner` and `radar:member` unless `cloud.defaultRbac.helm.owner` or `.member` is `false`, or that tier's own binding is off (`cloud.defaultRbac.owner` or `.member`). Deleting a CRD deletes every object of that kind; deleting a Namespace deletes everything in it.
- `radar-helm-admin` — the same verbs on RBAC objects (Roles/Bindings, Cluster variants), validating/mutating webhook configurations, ValidatingAdmissionPolicies and their bindings, and APIServices. The chart binds it to `radar:owner` only, unless `cloud.defaultRbac.helm.ownerAdmin` or `.owner` is `false`, or `cloud.defaultRbac.owner` is. It has no `bind` or `escalate` verb, so Kubernetes still refuses an RBAC write that grants permissions the writer doesn't hold. But a mutating webhook can rewrite Pods as they are created, kube-system workloads too unless the provider protects them, and validating webhook and policy writes can remove those admission controls, so with `rbac.helm` on, treat owners as cluster administrators.

Without `rbac.namespaces`, the default `admin`/`edit` bindings already let owners and members run Pods as, or impersonate, any ServiceAccount in any namespace, including Radar's own, whose ServiceAccount can impersonate any user or group. The owner/member split is not a security boundary on its own.

Without `rbac.namespaces` the Helm bindings are cluster-wide; with it they are RoleBindings in each listed namespace, so the cluster-scoped writes apply only to each listed Namespace object itself, which members and owners can then update or delete.

A `radar:member` attempting to install a chart that bundles its own RBAC will get a typed `rbac_preflight` 403 with an actionable "ask an owner" message. Day-to-day app charts and operator-CRD installs still work for members.

<a id="user-token-mode"></a>
#### User-token mode (no impersonation)

**Radar Cloud only.** This mode is for clusters connected to a self-managed Radar Cloud control plane that uses user tokens. Standalone Radar doesn't use it. Set it up on the control plane: [User tokens](https://radarhq.io/docs/cloud/self-hosted/user-tokens).

Set `auth.kubernetesCredentials: user-token` (flag `--auth-k8s-credentials=user-token`, env `RADAR_AUTH_K8S_CREDENTIALS`). Radar then stops impersonating people, and the chart grants the ServiceAccount no `impersonate` permission.

**How Radar handles each tunneled request:**

- **With the user's token** (`X-Forwarded-Kubernetes-Token`): Radar asks the API server who the token belongs to (SelfSubjectReview) and makes every live call — writes, logs, exec, Helm — with that token alone, so the API server applies your own RBAC and audit logs show the real user. The forwarded username must match the token's username, or the request is refused.
- **Without a token, as a person** (for example cross-cluster views): Radar serves its cache, filtered by that person's permissions, and refuses every live call with a 403 (`reason: user_token_required`).
- **Without a token, as `radar:system:*` (group `radar:system`) or `radar:ai:<org>` (group `radar:ai:reader`)**: Radar reads with its ServiceAccount, after a SubjectAccessReview of every request against that identity's bindings (`cloud.systemRbac`, `cloud.aiRbac`).

GitOps action capability checks use a `SelfSubjectAccessReview` through the
person's token client. The API server supplies the identity and groups. Without
a token, capability answers stay unknown for people. Background identities
without a token can only read and receive an unavailable action result.

**Requirements:**

- Radar Cloud mode (`cloud.enabled: true`), with `cloud.defaultRbac.create=false`. With the default bindings, the API server would apply them to any token whose IdP groups are named `radar:owner`, `radar:member` or `radar:viewer`.
- A verified tunnel: `wss://` (`ws://` only to a loopback address) with `cloud.insecureSkipVerify=false`. The chart and the binary both refuse otherwise.
- API servers that accept the token the control plane relays (the ID token your identity provider issues to its sign-in client, or the access token, with `auth.oidc.clusterToken: access_token`), or a proxy in front of them that does. See [API servers that accept the token only through a proxy](#api-servers-that-accept-the-token-only-through-a-proxy).
- A non-empty groups prefix wherever the token is accepted: `--oidc-groups-prefix` on the API servers, or the proxy's own groups prefix setting. Radar refuses tokens whose groups start with `radar:`, `cloud:` or `system:` (other than `system:authenticated`), because the API server would apply the chart's `radar:system` and `radar:ai:reader` bindings, or `system:masters`, to them.

<a id="api-servers-that-accept-the-token-only-through-a-proxy"></a>
**API servers that accept the token only through a proxy:**

Some clusters don't configure OIDC on the API server. They run a proxy in front of it instead, such as [kube-oidc-proxy](https://github.com/TremoloSecurity/kube-oidc-proxy), which accepts your identity provider's tokens and impersonates the user to the API server. A person's token then works only through the proxy. Sent straight to the API server it gets a 401, and Radar refuses the request with `token_rejected`.

Point Radar at the proxy and it sends every call it makes with a person's token there: the token check, reads, writes, logs, terminals, Helm and MCP tools. The calls listed under "What still uses the ServiceAccount" below still go to the API server.

| Setting | CLI flag | Env | Helm value |
|---------|----------|-----|------------|
| Proxy address, `https://` only | `--auth-k8s-user-token-server` | `RADAR_AUTH_K8S_USER_TOKEN_SERVER` | `auth.userTokenServer.url` |
| CA certificates that signed the proxy's certificate | `--auth-k8s-user-token-ca-file` (PEM file) | `RADAR_AUTH_K8S_USER_TOKEN_CA_FILE` | `auth.userTokenServer.caBundle` (PEM text), or `caBundleExistingConfigMap` or `caBundleExistingSecret` with `caBundleExistingKey` (default `ca.crt`) |
| The same CA, from a Secret in another namespace | `--auth-k8s-user-token-ca-secret` (`<namespace>/<name>`) and `--auth-k8s-user-token-ca-secret-key` (default `ca.crt`) | `RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET`, `RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET_KEY` | `caBundleExistingSecret` with `caBundleExistingSecretNamespace` |
| Name to check the proxy's certificate against, when it differs from the host in the address | `--auth-k8s-user-token-tls-server-name` | `RADAR_AUTH_K8S_USER_TOKEN_TLS_SERVER_NAME` | `auth.userTokenServer.tlsServerName` |

```yaml
auth:
  kubernetesCredentials: user-token
  userTokenServer:
    url: https://kube-oidc-proxy.auth.svc.cluster.local
    caBundle: |
      -----BEGIN CERTIFICATE-----
      ...
      -----END CERTIFICATE-----
```

- For the proxy, Radar trusts only the CA you give it, or the system roots when you give none. It never uses the API server's CA there.
- Radar reads the CA file again when it changes, so a renewed CA needs no restart. For a CA that rotates, such as one cert-manager issues, set `caBundleExistingSecret` (or `caBundleExistingConfigMap`) to the Secret that holds it. A long operation running at the moment the CA changes, such as a Helm install, may stop: run it again. If the file stops holding a certificate or can't be read, every call made with a person's token fails until you fix it. When the CA Secret is in another namespace, Radar reads it with its ServiceAccount (the chart grants `get` on that one Secret), reads it again every minute, and won't start if it can't read it. If a later read times out or the API server is briefly unavailable, Radar keeps the CA it had and tries again a few seconds later. If the Secret is deleted, access to it is removed, or it stops holding a certificate, calls made with a person's token fail until you fix it.
- If the proxy is down or its certificate doesn't check out, the call fails. A request whose token Radar hasn't checked yet gets a 503 (`token_review_unavailable`); a live call after that gets the connection error. Radar never retries the call on the API server or with its ServiceAccount, and it doesn't follow a redirect from the proxy to another host or to plain `http`.
- Radar checks each token with a `SelfSubjectReview` through the proxy, so the proxy must pass that request on, and the username it maps must be the one your control plane forwards.
- Terminals open over WebSocket and fall back to SPDY when the server refuses WebSocket, so the proxy must pass at least one of them on.
- The proxy must pass requests on as the person, by forwarding the token or impersonating the user (as kube-oidc-proxy does), with no access rules of its own. Radar shows cached data based on the API server's RBAC, not the proxy's, so a namespace the proxy blocks still shows in Radar.
- The proxy serves one cluster, so while it is set Radar refuses to switch to another kubeconfig context, or to reconnect after its context is edited to name another API server. Run one Radar per cluster.
- Radar refuses to start when the address isn't `https://` or holds a query, fragment or space, the CA file holds no certificate, a setting is blank, or the credential mode isn't `user-token`.

**What still uses the ServiceAccount:**

- The cache. The ServiceAccount fills it and keeps its cluster-wide reads (Secrets included under auth), as in every mode. Each person's view is filtered by the identity Radar Cloud forwards, so a compromised control plane could read the cache as anyone it names, although it can't make live calls without that person's token.
- Background identities. They only read: any other verb is refused before it reaches the API server.
- Prometheus queries, permission lookups for other subjects, and the in-cluster reachability check. They never write.

**Other effects:**

- The `radar:*` role groups only gate Radar's own settings. Radar never uses them when it checks Kubernetes permissions.
- The chart drops the ServiceAccount's `pods/exec` and `pods/portforward` grants: shells run on each person's token. Integrations that fall back to a ServiceAccount port-forward (Hubble, Calico Goldmane) only work over their in-cluster Service.

Customer-facing documentation for Radar Cloud lives on [radarhq.io](https://radarhq.io). The authoritative reference for the Cloud-mode chart values is the comment block in [`deploy/helm/radar/values.yaml`](../deploy/helm/radar/values.yaml) under `cloud:`.

## Setting Up User Permissions

Radar delegates authorization entirely to K8s RBAC via impersonation. It doesn't have its own role system — permissions are managed with standard K8s tooling (kubectl, Terraform, Helm, GitOps, etc.).

**If your cluster already has RBAC bindings** (most production clusters do), they work automatically. Radar impersonates the authenticated user, and K8s evaluates their existing bindings. You only need to create new bindings if users don't already have the access they need.

### How It Works with Cloud Providers

Cloud-managed clusters typically map their IAM to K8s RBAC automatically:

- **GKE**: Google Groups for RBAC maps Google Workspace groups to K8s groups. IAM roles (`roles/container.viewer`, etc.) grant K8s access. The username is the user's Google email.
- **EKS**: The `aws-auth` ConfigMap maps IAM roles/users to K8s users and groups. The username is typically the IAM role ARN or a mapped alias.
- **AKS**: Azure AD integration maps Azure AD groups directly to K8s groups. The username is the Azure AD user principal name.

In all cases, the username and groups that Radar receives from your auth layer (proxy headers or OIDC token) must match what K8s RBAC expects. Usually this means using the same email/UPN your cloud provider uses.

### Understanding the Chain

```
Identity Provider (Google, Okta, etc.)
  → returns: username=alice@company.com, groups=[sre-team]

Auth Layer (proxy headers or OIDC token)
  → Radar extracts: user="alice@company.com", groups=["sre-team"]

Radar backend
  → creates impersonated K8s client: act as alice@company.com in group sre-team

K8s API server
  → checks RBAC: does any RoleBinding/ClusterRoleBinding grant "sre-team" this permission?
  → allow or deny
```

K8s RBAC doesn't require users to have ServiceAccounts. It supports binding roles to `User` (a string like `alice@company.com`) and `Group` (a string like `sre-team`). These strings just need to match what the identity provider returns.

### Using Built-in K8s Roles

K8s ships with built-in ClusterRoles that work well with Radar. You don't need to create custom roles unless you want fine-grained control:

| Built-in Role | What Users Can Do in Radar |
|---------------|---------------------------|
| `view` | See resources, topology, events, logs. No Secrets, exec, port-forward, restart, scale, or Helm writes. |
| `edit` | Everything in `view` + restart, scale, edit resources, exec, and full access to Secrets. Also grants `pods/portforward`, which in-cluster Radar turns into a `kubectl` command to copy. To withhold exec or Secrets, use a custom role such as `radar-operator` below, without its optional exec rule. |
| `admin` | Everything in `edit` + manage RBAC within namespaces. |
| `cluster-admin` | Full access to everything across all namespaces, including exec and port-forward. |

```yaml
# Example: give the dev-team group read-only access to all namespaces
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: dev-team-view
subjects:
  - kind: Group
    name: dev-team
    apiGroup: rbac.authorization.k8s.io
roleRef:
  kind: ClusterRole
  name: view
  apiGroup: rbac.authorization.k8s.io
```

For more control, create a custom ClusterRole. The example below lets people restart and scale workloads and, through its last rule, open terminals. For read-only access, drop both of those rules or use `view`. [Hardening Radar's permissions](security-hardening.md) lists every grant the chart makes and how to remove it.

### Step 1: Create a ClusterRole with the permissions you want

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: radar-operator
rules:
  # View workloads (most users)
  - apiGroups: ["", "apps", "batch"]
    resources: ["pods", "deployments", "statefulsets", "daemonsets", "services",
                "configmaps", "jobs", "cronjobs", "replicasets", "events"]
    verbs: ["get", "list", "watch"]

  # Restart and scale workloads
  - apiGroups: ["apps"]
    resources: ["deployments", "statefulsets", "daemonsets"]
    verbs: ["patch", "update"]

  # View logs
  - apiGroups: [""]
    resources: ["pods/log"]
    verbs: ["get"]

  # Exec into pods (optional — omit for read-only users)
  - apiGroups: [""]
    resources: ["pods/exec"]
    verbs: ["create"]
```

### Step 2: Bind it to your users or groups

**By group** (recommended — matches group from your identity provider):
```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: sre-team-radar-operator
subjects:
  - kind: Group
    name: sre-team                    # Must match the group string from IdP
    apiGroup: rbac.authorization.k8s.io
roleRef:
  kind: ClusterRole
  name: radar-operator
  apiGroup: rbac.authorization.k8s.io
```

**By user:**
```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: alice-radar-operator
subjects:
  - kind: User
    name: alice@company.com           # Must match the username from IdP
    apiGroup: rbac.authorization.k8s.io
roleRef:
  kind: ClusterRole
  name: radar-operator
  apiGroup: rbac.authorization.k8s.io
```

**Per-namespace** (use RoleBinding instead of ClusterRoleBinding):
```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: dev-team-radar-operator
  namespace: staging                  # Only grants access in this namespace
subjects:
  - kind: Group
    name: dev-team
    apiGroup: rbac.authorization.k8s.io
roleRef:
  kind: ClusterRole
  name: radar-operator
  apiGroup: rbac.authorization.k8s.io
```

### Step 3: Verify

After deploying with auth enabled, you can verify impersonation works:

```bash
# Check what alice can do (from a machine with cluster-admin access)
kubectl auth can-i --list --as=alice@company.com --as-group=sre-team

# Check specific permission
kubectl auth can-i get pods -n production --as=alice@company.com --as-group=sre-team
```

## What Users See

When auth is enabled:
- A **username** appears in the Radar header with a logout option
- The **namespace selector** only shows namespaces the user can access
- **Topology, resources, events, dashboard** are filtered to accessible namespaces
- **Cluster-scoped resources** (Nodes, PersistentVolumes, StorageClasses) are gated per-kind via `SubjectAccessReview` — a user sees them only if their own RBAC permits listing that kind, independent of namespace access
- **Secrets** show metadata and key names by default. Use **Reveal** or **Copy** to load one hidden value. **Reveal full YAML** and **Load all to edit** load every value in that Secret. Radar checks your Kubernetes permissions and logs each request without recording the values.
- **Helm releases** are read with the user's own identity, like everything else. Helm stores releases as Secrets, so a user gets Helm's own records only where their RBAC grants `list secrets` in the storage namespace — and the K8s built-in `view` role deliberately does not. Radar resolves the namespaces the user can actually read release storage in and reads only there. Elsewhere the Helm view falls back to the Helm metadata on objects the user can already read, with status and Helm history unknown (Flux's recorded history still shows if they can read the `HelmRelease`), and reads no Secret; see [Without access to Secrets](helm.md#without-access-to-secrets). `/api/helm/releases` itself still returns 403 when there are none. Write operations (install, upgrade, rollback, uninstall) are impersonated and need the matching RBAC.
- **Write buttons** (restart, scale, exec, Helm install, etc.) only appear if the user has permission
- Write operations return **403** from K8s if RBAC denies them (shown as an error toast)
- The **/api/auth/me** endpoint returns the current user info and whether auth is enabled

## ServiceAccount RBAC

When auth is enabled, Radar's ServiceAccount needs two additional permissions (added automatically by the Helm chart):

```yaml
# Impersonate users and groups
- apiGroups: [""]
  resources: ["users", "groups"]
  verbs: ["impersonate"]

# Check permissions for specific users
- apiGroups: ["authorization.k8s.io"]
  resources: ["subjectaccessreviews"]
  verbs: ["create"]
```

The ServiceAccount's existing read permissions (list pods, watch deployments, etc.) continue to power the shared cache. Impersonation is used for every call made on a user's behalf rather than served from the cache: writes, exec, logs, port-forward, and Helm release reads.

**Treat the ServiceAccount as privileged.** Kubernetes RBAC can't limit `impersonate` to a subset of users or groups. Radar enforces the reserved-identity rule above where it accepts identities, but anyone holding the ServiceAccount's token can call the API server directly as any user or group, which is effectively cluster-admin. Run Radar in a dedicated namespace, restrict network access to it with NetworkPolicies, and make your auth proxy or ingress the only path to it. [Constrained impersonation](#constrained-impersonation) caps what that power can do.

<a id="constrained-impersonation"></a>
## Constrained impersonation

With sign-in on, Radar acts as each user, so by default it can do anything any user can, up to full admin. Constrained impersonation adds a ceiling the operator sets and Kubernetes enforces: every request Radar sends for a user must pass both the ceiling and that user's own permissions.

**What it promises.** While acting as users, Radar can't go past the ceiling. That holds for admins too. Example: Alice is a cluster admin and can delete namespaces with her own credentials. Through Radar with a ceiling that doesn't list namespace deletion, that delete is refused; deleting a Deployment in a namespace the ceiling allows works, and in any other namespace it's refused.

**What it doesn't promise:**

- Radar's own reads are outside the ceiling. The ServiceAccount still fills the shared cache, including every Secret in the cluster when sign-in is on. Radar serves a Secret's values from that cache only where the ceiling allows reading Secrets (see below); lists, topology, timeline, issues and search show Secrets as before.
- Allowing workload changes in a namespace means allowing code to run there, as any service account in that namespace.
- Patch also creates missing objects through server-side apply, so `operate` and `edit` can create the types they may change.
- GitOps objects act with the controller's power. An Argo CD Application or Flux object that `operate` or `edit` may change in a namespace, including team namespaces under Argo CD apps-in-any-namespace or Flux tenants, deploys with the controller's account, cluster-admin by default. Lock the controller down to change that: Flux's multi-tenancy flags such as `--no-cross-namespace-refs` and `--default-service-account`, or Argo CD AppProjects that limit sources, destinations and kinds. `operate` in Argo CD's own namespace can also change Argo CD's workloads, so treat it as Argo CD's full power.
- External Secrets objects act with the operator's access to your secret provider. Whoever may change an ExternalSecret or PushSecret in a namespace, through `operate` or `edit`, can bring into it, or write, whatever the stores available there reach. The chart value `rbac.crdGroups.externalSecrets: false` keeps both out of the ceiling.
- Permissions granted to Radar's ServiceAccount outside the chart can undo the ceiling. A leftover plain `impersonate` grant bypasses it entirely.
- It doesn't limit *who* Radar can act as. [User-token mode](#user-token-mode) does that.
- Velero backup details need `operate` in Velero's namespace: they come from download requests, and a download request can also fetch the whole backup, Secrets included. See "Example: Velero backups" in the chart README's constrained impersonation section.

**Grants.** The chart turns the ceiling on and renders it from named grants: each allows one or more capabilities in a list of namespaces. Reading is always on and needs no grant. The capabilities are `operate` (restart, scale, roll back, suspend, sync, run jobs, evict, probe), `edit` (create, change and delete resources; includes operate), `shell` (exec and debug containers), `secrets` (read Secret values), `nodes` (cordon, uncordon and drain) and `node-debug` (node debug pods, root on the node). `nodes` and `node-debug` are cluster-wide, so they take no namespaces. With `disableExec` on, the chart refuses `shell` and `node-debug` grants. Helm actions need `edit` and `secrets` in the release's namespace, and so does changing a custom resource that can hold credentials inline, such as a MetalLB BGPPeer; `edit` alone doesn't reach them. Radar still shows those resources to anyone whose own permissions can read them, with or without `secrets`. The chart README's constrained impersonation section lists what each page needs and the use cases. The chart passes only the mode to Radar, as `RADAR_IMPERSONATION_MODE` (`legacy` or `constrained`); what the ceiling allows is the RBAC the chart rendered. Unset means legacy, today's behaviour.

**Secret values.** Radar serves a Secret's values from its cache only where the ceiling would let it read Secrets for that user (`secrets` granted in the namespace). Elsewhere the Secret detail and its YAML keep the keys without values, and the response's `secretValuesWithheld` says why, with the same `error_code` and `ceiling` fields as a refusal; the Secrets list keeps its rows, also without values. Values Radar reads live as the user are refused by Kubernetes itself: pod environment rows keep the Secret's name and key and carry the refusal as their message, the Helm list falls back to the stamps on objects (see [Helm](helm.md#without-access-to-secrets)), upgrade impact's Helm manifest check reads unknown, naming `secrets` and the namespaces, and the Cluster API kubeconfig download is refused with the reason. With `rbac.secretAccess: none`, where Radar reads the Secrets list and Secret pages live as the user, those reads follow the ceiling too: a namespace without `secrets` reads as Radar's gap, naming the grant, and "All namespaces" lists only the namespaces where the ceiling allows it.

**Kubelet metrics and configuration.** Upgrade impact reads them through `nodes/proxy`, which also opens a terminal in every pod on the node. The ceiling never grants it, so in constrained mode Radar doesn't request them at all, and the checks that need them read as not collected, with that reason.

**Requirements.** Kubernetes 1.36 or newer, or 1.35 with the `ConstrainedImpersonation` feature gate on. At startup, and every five minutes after, Radar impersonates `radar:impersonation-probe` and creates a SelfSubjectReview through the ceiling. If that fails, Radar refuses every call it would make as a user with `impersonation_unavailable` (503), and the UI shows "Constrained impersonation isn't available on this cluster (Kubernetes 1.36+, or the feature enabled)."

**Check it holds.** The ceiling only holds if nothing else grants Radar's ServiceAccount plain impersonation or admin rights. This must answer `no`:

```bash
kubectl auth can-i impersonate users --as=system:serviceaccount:<namespace>:<serviceaccount>
```

**Unsupported identities.** Radar refuses, at sign-in and before sending any request, users in the `system:masters` group (Kubernetes never lets constrained impersonation act as that group) and Kubernetes service accounts (usernames starting `system:serviceaccount:`, which need rules the chart doesn't grant). Each gets its own message and the error code `impersonation_identity_unsupported` (403). Sign in with another account.

**How Radar explains a refusal.** Buttons, MCP tools and the dedicated permission endpoints (`/api/capabilities`, Rollouts, GitOps, pod debug, resource actions, delete) check both the user's permission and the ceiling for the exact resource, namespace and name, and say why an action is off: `user_denied`, `radar_ceiling` ("Not enabled for Radar on this cluster"), `identity_unsupported` or `check_failed`. For `radar_ceiling`, `/api/capabilities` also names the grant that would allow it, in `needs` (keyed like `reasons`). When a request is refused anyway, Radar asks Kubernetes whether the ceiling refused it, with a SelfSubjectAccessReview by its own ServiceAccount for `impersonate-on:user-info:<verb>` on the request's attributes, and answers `radar_ceiling` (403) if so; it never reads the API server's error text. When the user's own permissions refuse the request too, the user's denial leads: Radar asks with a SubjectAccessReview for the user by its own ServiceAccount, and if that says no it answers 403 with the usual Kubernetes refusal and no Radar code, and logs the ceiling refusal. If that review fails or gives no decision, or the request has a field or label selector, the answer stays `radar_ceiling`. The message names the capability and namespace the operator would grant ("Not enabled for Radar on this cluster: needs operate in shop."), and error bodies carry them as `ceiling: {capabilities, namespace}` (REST, Helm and resource actions) or as `needs: operate in shop` after the error code (MCP). Radar maps a refused request to its capability with a table that mirrors the chart's ceiling data; a test fails when the two drift. Otherwise the original error stands. An error carries one of these codes only when Radar itself made that refusal while serving the request, so text the API server echoes back (a label value, say) never earns one. Reviewed resource actions keep their public codes and add `reasonCode` (`radar_ceiling`, `identity_unsupported`, `impersonation_unavailable`); a refusal made before anything was sent reports `dispatch: not_dispatched`. Service curl answers the same way: `radar_ceiling` (403), `impersonation_identity_unsupported` (403) or `impersonation_unavailable` (503).

**Freshness.** Kubernetes can take up to 10 seconds to apply a tightened ceiling, and Radar caches permission answers for up to a minute, so a changed ceiling can show the old answer briefly. Kubernetes still enforces the current one on every request.

## Session Cookies

In OIDC mode, Radar uses stateless HMAC-SHA256 signed cookies (`radar_session`) for sessions. The cookie contains the username and groups — no server-side session storage.

- **Cookie TTL**: 4 hours by default (sliding), configurable with `--auth-cookie-ttl` or `auth.cookieTTL` in Helm values. Sessions auto-extend while you're active; idle sessions expire after the configured TTL. Active users won't notice — Radar's frontend polling keeps the session alive automatically.
- **Proxy mode** uses the upstream session. Radar's cookie TTL does not apply.
- **Session secret**: Set `auth.secret` or `RADAR_AUTH_SECRET` env var. If empty, a random key is generated at startup (sessions won't survive pod restarts)
- **For production**: Use `auth.existingSecret` to reference a K8s Secret, so sessions survive restarts

## Configuration Reference

| Parameter | CLI Flag | Helm Value | Default |
|-----------|----------|------------|---------|
| Auth mode | `--auth-mode` | `auth.mode` | `none` |
| Session secret (oidc) | `--auth-secret` | `auth.secret` | auto-generated |
| Cookie TTL (oidc) | `--auth-cookie-ttl` | `auth.cookieTTL` | `4h` (sliding) |
| User header (proxy) | `--auth-user-header` | `auth.proxy.userHeader` | `X-Forwarded-User` |
| Groups header (proxy) | `--auth-groups-header` | `auth.proxy.groupsHeader` | `X-Forwarded-Groups` |
| Proxy logout URL (proxy) | `--auth-proxy-logout-url` | `auth.proxy.logoutURL` | — |
| Proxy logout cookies (proxy) | `--auth-proxy-logout-cookies` | `auth.proxy.logoutCookies` | — |
| OIDC issuer | `--auth-oidc-issuer` | `auth.oidc.issuerURL` | — |
| OIDC internal issuer | `--auth-oidc-internal-issuer` | `auth.oidc.internalIssuerURL` | — |
| OIDC authorization URL | `--auth-oidc-authorization-url` | `auth.oidc.authorizationURL` | — |
| OIDC token URL | `--auth-oidc-token-url` | `auth.oidc.tokenURL` | — |
| OIDC userinfo URL | `--auth-oidc-userinfo-url` | `auth.oidc.userInfoURL` | — |
| OIDC JWKS URL | `--auth-oidc-jwks-url` | `auth.oidc.jwksURL` | — |
| OIDC client ID | `--auth-oidc-client-id` | `auth.oidc.clientID` | — |
| OIDC client secret | `--auth-oidc-client-secret` | `auth.oidc.clientSecret` | — |
| OIDC client secret (K8s Secret) | — | `auth.oidc.existingSecret` | — |
| OIDC client secret key | — | `auth.oidc.clientSecretKey` | `client-secret` |
| OIDC redirect URL | `--auth-oidc-redirect-url` | `auth.oidc.redirectURL` | — |
| OIDC username claim | `--auth-oidc-username-claim` | `auth.oidc.usernameClaim` | `email`, falling back to `sub` |
| OIDC display-name claim | `--auth-oidc-display-name-claim` | `auth.oidc.displayNameClaim` | — (shows the Kubernetes username) |
| OIDC groups claim | `--auth-oidc-groups-claim` | `auth.oidc.groupsClaim` | `groups` |
| OIDC scopes | `--auth-oidc-scopes` | `auth.oidc.scopes` | `openid,profile,email,groups` |
| OIDC post-logout redirect | `--auth-oidc-post-logout-redirect-url` | `auth.oidc.postLogoutRedirectURL` | — |
| OIDC username prefix | `--auth-oidc-username-prefix` | `auth.oidc.usernamePrefix` | — |
| OIDC groups prefix | `--auth-oidc-groups-prefix` | `auth.oidc.groupsPrefix` | — |
| OIDC CA certificate | `--auth-oidc-ca-cert` | `auth.oidc.caCert` | — |
| OIDC skip TLS verify | `--auth-oidc-insecure-skip-verify` | `auth.oidc.insecureSkipVerify` | `false` |
| OIDC backchannel logout | `--auth-oidc-backchannel-logout` | `auth.oidc.backchannelLogout` | `false` |

## Troubleshooting

### User is logged back in immediately after logout (OIDC)

This happens when the identity provider's SSO session is not terminated during logout. Check:

1. **Check the startup logs.** Look for `[oidc] RP-Initiated Logout enabled` or the `prompt=login` fallback message. Both approaches should prevent silent re-authentication.
2. **Is `post_logout_redirect_uri` registered?** If you set `--auth-oidc-post-logout-redirect-url`, it must be registered as a valid post-logout redirect URI with your identity provider. If not registered, the IdP may show an error instead of redirecting.
3. **Browser extensions or aggressive caching?** Some browser extensions may interfere with the redirect to the IdP's logout endpoint.

### Users get 401 on every request

- **Proxy mode**: Check that the auth proxy is setting `X-Forwarded-User`. Inspect with:
  ```bash
  kubectl logs -n radar -l app.kubernetes.io/name=radar | grep "auth"
  ```
- **OIDC mode**: Verify the issuer URL, client ID, and redirect URL are correct. Check Radar logs for OIDC errors.

### Users authenticate but see empty dashboard / no resources

The user will see a "No Namespace Access" message if they have no K8s RBAC bindings. Radar uses `SubjectAccessReview` to discover which namespaces each user can access — with no bindings, the result is zero namespaces.

**Verify the user's access:**
```bash
# Check if the user can list pods in a specific namespace
kubectl auth can-i list pods -n <namespace> \
  --as=<username> --as-group=<group>

# Check cluster-wide access
kubectl auth can-i list pods --all-namespaces \
  --as=<username> --as-group=<group>
```

**Fix:** Create a RoleBinding or ClusterRoleBinding for the user/group (see examples above).

### All users see empty data even with correct RBAC

Radar's ServiceAccount may be missing the `subjectaccessreviews` permission needed to check user access. When this fails, Radar denies all namespace access (fail-closed). Verify:
```bash
kubectl auth can-i create subjectaccessreviews \
  --as=system:serviceaccount:radar:radar
```

If this returns `no`, the Helm chart's RBAC was not applied. Re-install with `rbac.create: true` (the default) or add the rule manually.

### Write operations return 403

The user's K8s RBAC doesn't include the required verb. Check with:
```bash
kubectl auth can-i patch deployments -n <namespace> \
  --as=<username> --as-group=<group>
```

### Impersonation errors in Radar logs

Radar's ServiceAccount is missing impersonation permissions. Verify:
```bash
kubectl auth can-i impersonate users \
  --as=system:serviceaccount:radar:radar
```

If using `rbac.create: false` in Helm, make sure your custom ClusterRole includes the impersonation rules.
