# Live Traffic sources

Radar draws the Live Traffic map from a source that is already watching your
cluster's network. It reads five, and what the map can show depends on which
one you run.

| Source | What it needs | Bytes between workloads | HTTP request rates and errors | Latency | Denied connections, with the policy |
| --- | --- | --- | --- | --- | --- |
| Cilium (Hubble) | Cilium with Hubble on | No, flow counts | When an L7 policy asks Hubble to record HTTP | When HTTP is recorded | Yes |
| Istio | Istio, and Prometheus scraping it | Yes | Yes | No | No |
| Calico 3.30+ | Goldmane, which the Tigera operator runs by default. See [Live Traffic from Calico](traffic-calico.md) | Yes | No | No | Yes |
| Grafana Beyla | Beyla with network metrics on, and Prometheus scraping it. See [Live Traffic from Beyla](traffic-beyla.md) | Yes | Yes (HTTP, not gRPC) | Yes | No |
| Caretta | Caretta and its metrics store | Yes | No | No | No |

Every source shows which workloads talk to each other.

When more than one is available, Radar uses the first in this order: Hubble,
Istio, Calico, Caretta, Beyla. The source pill at the top of the map switches
between them. Radar shows one source at a time and never merges two.

## Which one to add

- **Cilium is your network plugin:** turn on Hubble. Radar's setup screen gives
  the command.
- **Calico 3.30 or later:** Radar reads it with nothing to install on operator
  installs, and with one manifest on GKE.
- **Anything else** (GKE standard networking, Flannel, Canal, the AWS VPC CNI,
  Azure CNI, older Calico): add Beyla. It runs on each node beside your network
  plugin and doesn't change it.

To see both HTTP detail and denied connections on a Calico cluster, run Beyla
too and switch between the two sources with the pill.

## Caretta

Radar still reads an existing Caretta install, but no longer suggests it:
Caretta's repository has had no changes since March 2025. Beyla shows the same
connections and bytes, and adds HTTP request rates, errors and latency.
