# Join a Hub with Radar's ServiceAccount token

A workload cluster created by Cluster API can join a self-hosted Radar Hub with
no enrollment key. Radar uses its own short-lived ServiceAccount token, and
the Hub checks it with Cluster API.

Use this mode only when all of these are true:

- The cluster was created by Cluster API, and the Hub runs in that cluster's
  management cluster.
- A Hub admin has turned Cluster API join on. It is off by default.
- Radar runs as a ServiceAccount the Hub allows. The Hub's default is the
  ServiceAccount `radar` in the namespace `radar`, which is what you get from
  `helm install radar ... -n radar`. For another name or namespace, the Hub
  admin adds it to the Hub's list.

This mode needs Radar 1.25.0 or later.

For any other cluster, use an [enrollment key](../deploy/helm/radar/README.md#joining-a-radar-hub-with-an-enrollment-key).

## Who can join as this cluster

The Hub trusts the cluster's own admins. Anyone who can run a pod as Radar's
ServiceAccount, or request a token for it, can join the Hub as this cluster.
That includes anyone who can create pods or ServiceAccount tokens in Radar's
namespace. Give Radar a namespace of its own and limit who can do either there.

If you think someone copied Radar's token, an owner removes the cluster in
Radar Hub. That refuses every token the cluster issued before then. Fix what
let the token out, then let the cluster back in under Settings > Enrollment
keys > Removed clusters. Radar joins again by itself as a new entry on the
Clusters page.

## Chart values

```yaml
cloud:
  enabled: true
  hubURL: https://hub.example.com
  enrollment:
    serviceAccountToken:
      enabled: true
      expirationSeconds: 600
```

| Value | Meaning |
| --- | --- |
| `cloud.hubURL` | The address the Hub is served on. The token is issued for this address only, so it must match the Hub's own address: same scheme, host and port. For a Hub served under a path, such as `https://example.com/hub`, include the path: Radar calls the Hub there, and the token is still issued for the scheme, host and port. Write the address out in full: the chart refuses `$(VAR)` here, because Kubernetes doesn't expand it in the token's audience. |
| `cloud.enrollment.serviceAccountToken.enabled` | Turns the mode on. |
| `cloud.enrollment.serviceAccountToken.expirationSeconds` | Lifetime of each token, from 600 to 3600. Default 600. |

Leave `cloud.url`, `cloud.token`, `cloud.existingSecret`, `cloud.enrollment.key`
and `cloud.enrollment.existingSecret` empty. The chart refuses to render with any
of them set, and Radar never falls back to another way of joining. The Hub
decides which organization the cluster joins.

The Hub names the cluster after its Cluster API cluster, so the chart also
refuses `cloud.clusterName`, `cloud.clusterNamePrefix` and `cloud.clusterNameSuffix`.

The chart requires `replicaCount: 1`.

Radar must run in the cluster it shows, so this mode can't be combined with
`remoteCluster.kubeconfigSecret`: the token proves which cluster Radar runs in,
not the cluster it reads. The chart refuses the combination, and so does Radar.

For a Hub with a private or self-signed certificate, put its CA certificate in
`cloud.caBundle`. TLS verification cannot be turned off in this mode.

## What the Hub admin sets up

- Cluster API join turned on in the Hub's configuration.
- The namespaces of the Cluster API clusters that may join.
- The allowed ServiceAccounts, when Radar does not run as `radar/radar`.
- The accepted token issuers, when the workload clusters do not use the
  kubeadm default `https://kubernetes.default.svc.cluster.local`.
- Whether a new cluster joins at once or waits for an owner to approve it.

## When Radar does not join

Radar's log says why, and Radar keeps trying:

```sh
kubectl -n radar logs deploy/radar
```

When the Hub refuses to let Radar join, the page at Radar's own address also
shows the reason the Hub gave.

| Log says | What to do |
| --- | --- |
| The Hub did not accept the ServiceAccount token | Check that `cloud.hubURL` is the Hub's own address, that the Hub admin has listed this cluster's namespace, and that Radar runs as an allowed ServiceAccount. A cluster created or re-keyed in the last few minutes may not have reached the Hub yet. Radar retries on its own. |
| Radar Hub isn't ready for clusters yet: no one has signed in | Sign in to Radar Hub once. Radar joins by itself soon after. |
| The Hub does not offer Cluster API join | Ask the Hub admin to turn it on or upgrade the Hub. |
| The Hub has several organizations and does not say which one Cluster API clusters join, or the organization it names does not exist | Ask the Hub admin to set `clusterAPIJoin.organization` to the right organization ID. Radar checks again about every 10 minutes. |
| This cluster was removed in Radar Hub | If it should come back, an owner lets it back in under Settings > Enrollment keys > Removed clusters. Radar checks again about every 10 minutes. |
| This cluster was let back into Radar Hub after its current token was issued | Nothing. Radar joins again once it has a new token, which may take several minutes. To bring it back sooner, wait a minute after it was let back in, then restart Radar's pod. If it keeps happening, check the cluster's clock. |
| Radar Hub already has a cluster with this identity that this Radar may not take over | That cluster joined another way, for example with an enrollment key. An owner removes it in Radar Hub, then lets it back in under Settings > Enrollment keys. Radar then joins as a new cluster. Radar checks again about every 10 minutes. |
| The cluster is waiting for an owner to approve it | An owner approves it on the Clusters page in Radar Hub. |

`radar cloud status` shows this mode as "joins with its ServiceAccount token".
