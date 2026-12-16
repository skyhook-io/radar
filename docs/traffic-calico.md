# Live Traffic from Calico

On a cluster running Calico 3.30 or later, Radar can draw the Live Traffic map
from Calico's own flow data. Calico collects it in Goldmane, a service that
gathers flow reports from every node. Radar reads Goldmane directly: there is
no agent to install and no Prometheus to set up.

Radar picks Calico on its own when it finds the `goldmane` Service (port 7443),
in `calico-system` or any other namespace. If Hubble or Istio is also
available, those come first.

## What you see

- Connections between workloads, with the Service they went through, the port,
  bytes in each direction and the number of new connections.
- Traffic to and from outside the cluster, shown as **Public network** or
  **Private network** (Calico's own split by address), or under the name of a
  Calico NetworkSet. Goldmane reports no IP addresses, so a public-range
  address inside your network, such as GKE's node-local DNS cache, also shows
  as Public network. **Collapse Internet** folds only Public network into the
  Internet node; Private network and NetworkSets keep their own nodes.
- Denied connections, with the policy that denied them: a Kubernetes
  NetworkPolicy, a Calico NetworkPolicy or GlobalNetworkPolicy, or an
  AdminNetworkPolicy. When no rule in a Calico tier matched, Radar names the
  first policy in that tier that selected the pod and says the tier's default
  deny dropped it. Staged policies are not shown: they predict, they don't
  decide.
- Policy names appear only to people who can list that policy kind. A denial
  by a policy you can't read says that a policy blocked it, without its name.

Calico reports pods by the prefix their workload gives them (`web-7d9f-*`).
Radar shows the Deployment, StatefulSet, DaemonSet, Job or CronJob those pods
belong to. After the pods are gone, Radar still finds it through the
ReplicaSet, StatefulSet, DaemonSet or Job that named them, as long as that
object exists. When it doesn't, the prefix is shown as reported.

When Goldmane has no flows for the time range, the map says so instead of
staying blank. With Radar's GKE manifest, it also checks whether Calico is
set to send flows to Goldmane, and if not, links to how to fix it.

## Calico installed with the Tigera operator

Calico 3.30 and later, installed by the Tigera operator or Calico's Helm chart,
runs Goldmane and Whisker by default. Nothing to configure.

Goldmane there only accepts clients with a certificate from the operator.
Radar uses the one the operator issues for Calico Whisker, read from
`calico-system`:

- Secret `whisker-backend-key-pair` (`tls.crt`, `tls.key`)
- ConfigMap `whisker-ca-bundle`

The Helm chart grants read access to that one Secret under `rbac.traffic`
(on by default). Outside the cluster, Radar uses your kubeconfig's access.
Radar reads both again each time it connects, so a certificate the operator
renews is picked up without a restart.

If your cluster was upgraded from an older Calico, Goldmane and Whisker may be
off. Radar's Traffic view then offers this command to turn them on:

```sh
kubectl apply -f - <<EOF
apiVersion: operator.tigera.io/v1
kind: Goldmane
metadata:
  name: default
---
apiVersion: operator.tigera.io/v1
kind: Whisker
metadata:
  name: default
EOF
```

If Goldmane runs but Whisker doesn't, Radar says so in the Traffic view with
the second half of that command.

## Calico on GKE

GKE Standard clusters with network policy enabled run Calico 3.30 or later
(`calico-node` in `kube-system`), but GKE doesn't run Goldmane. Radar ships a
manifest that adds it. Read the security note below first: this Goldmane runs
without TLS.

```sh
kubectl apply -f https://raw.githubusercontent.com/skyhook-io/radar/main/deploy/calico-goldmane/gke.yaml
```

It runs Goldmane in its own `calico-goldmane` namespace, and a one-time Job
that:

- sets Goldmane to the Calico version GKE runs, read from `calico-node`
  (`v3.30.4-gke.8` runs Goldmane `v3.30.4`). From Calico 3.33, Goldmane comes
  from the `quay.io/calico/calico` image, as on operator installs. If that
  version doesn't start within 2 minutes, for example because it isn't
  published, the Job goes back to the previous one and says so in its log.
- points Calico at Goldmane by setting `flowLogsGoldmaneServer` in the
  `default` FelixConfiguration, and sets `flowLogsFlushInterval` to 15
  seconds, as operator installs do, so traffic shows up within seconds instead
  of after 5 minutes.

> **Security:** this Goldmane runs without TLS, because GKE's Calico has no
> certificate to present to it. Any pod that can reach the `goldmane` Service
> on port 7443 can read every flow in the cluster, and can send fake flows that
> Radar will show. Use it only where that is acceptable.
>
> A NetworkPolicy can narrow who reaches it, but it is not a security
> boundary: Calico on every node connects from the node's address, so the
> policy has to admit your node IP range and the namespace Radar runs in.
> Replace both values below with your cluster's:
>
> ```yaml
> apiVersion: networking.k8s.io/v1
> kind: NetworkPolicy
> metadata:
>   name: goldmane
>   namespace: calico-goldmane
> spec:
>   podSelector:
>     matchLabels:
>       k8s-app: goldmane
>   policyTypes: [Ingress]
>   ingress:
>     - ports:
>         - port: 7443
>       from:
>         - ipBlock:
>             cidr: 10.128.0.0/20   # your nodes' subnet
>         - namespaceSelector:
>             matchLabels:
>               kubernetes.io/metadata.name: radar
> ```

### Run the setup again

Run the setup again after GKE upgrades Calico, or when the Live Traffic page
says Calico isn't sending flows to Goldmane or that Goldmane is on a different
release than Calico. The finished Job stays for 10 minutes and blocks a new
run, so delete it first:

```sh
kubectl -n calico-goldmane delete job goldmane-setup --ignore-not-found
kubectl apply -f https://raw.githubusercontent.com/skyhook-io/radar/main/deploy/calico-goldmane/gke.yaml
```

### What the setup Job can do

To read GKE's Calico version from `calico-node`, point Calico at Goldmane and
roll Goldmane back, the Job gets read access to the `calico-node` DaemonSet in
`kube-system`, update access to the `goldmane` Deployment, and read and patch
access to the cluster-wide `default` FelixConfiguration.

### Remove it

These commands remove both FelixConfiguration settings the setup wrote. If you
had set either one before installing, set it back instead.

```sh
kubectl patch felixconfigurations.crd.projectcalico.org default --type json \
  -p '[{"op":"remove","path":"/spec/flowLogsGoldmaneServer"},{"op":"remove","path":"/spec/flowLogsFlushInterval"}]'
kubectl delete -f https://raw.githubusercontent.com/skyhook-io/radar/main/deploy/calico-goldmane/gke.yaml --ignore-not-found
```

## How Radar connects

In the cluster, Radar dials the `goldmane` Service directly and falls back to
a port-forward if that fails. On your machine it uses a port-forward, which
needs permission to port-forward to pods in Goldmane's namespace.

## Limits

- Goldmane's API is a technical preview in Calico and may change.
- Radar reads at most 20,000 flow records per refresh. Above that, or when
  Goldmane's list changes while Radar reads it, the map says connections may
  be missing.
- Goldmane keeps flows in memory only, so a restart starts the map empty.
- Calico reports no HTTP details, so edges carry no request rates or latency.
