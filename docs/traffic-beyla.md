# Live Traffic from Beyla

Grafana Beyla watches network traffic on each node with eBPF. It works beside
any network plugin and changes nothing in it, so it is what Radar suggests when
it can't read traffic from the plugin itself. Radar also reads Cilium (Hubble),
Istio and Calico 3.30 or later; [Live Traffic sources](traffic-sources.md)
compares them.

The map shows connections and bytes between workloads, and for HTTP, request
rates, errors and latency. Radar doesn't read Beyla's gRPC metrics yet. Beyla
doesn't see policy decisions, so it shows no denied connections.

Radar doesn't talk to Beyla directly. It reads Beyla's metrics from Prometheus,
so two things have to be true:

1. Beyla's network metrics are on. They are off in Beyla's default settings,
   and without them the map stays empty.
2. Your Prometheus scrapes Beyla.

## Install Beyla

From Radar: open **Live Traffic** and choose **Install Beyla with Helm**. The
values it fills in turn the network metrics on.

From a terminal:

```sh
cat > beyla-values.yaml <<'VALUES'
env:
  OTEL_EBPF_METRICS_FEATURES: application,network
config:
  data:
    network:
      enable: true
VALUES
helm repo add grafana https://grafana.github.io/helm-charts
helm install beyla grafana/beyla -n beyla --create-namespace -f beyla-values.yaml
```

## Let Prometheus scrape Beyla

### Prometheus Operator or kube-prometheus-stack

Beyla's chart can create the Service and ServiceMonitor. Prometheus picks up
only ServiceMonitors with the labels its `serviceMonitorSelector` asks for.
See which ones:

```sh
kubectl get prometheus -A -o jsonpath='{.items[*].spec.serviceMonitorSelector}'
```

kube-prometheus-stack asks for `release: <its Helm release name>`. Pass that
label to Beyla, here for a release named `kube-prometheus-stack`:

```sh
helm upgrade beyla grafana/beyla -n beyla --reuse-values \
  --set service.enabled=true \
  --set serviceMonitor.enabled=true \
  --set serviceMonitor.additionalLabels.release=kube-prometheus-stack
```

### Any other Prometheus

Add a scrape job for the Beyla pods on port 9090, path `/metrics`. Radar reads
jobs whose name contains `beyla` or `alloy`. If your job has another name,
start Radar with `--beyla-job-selector` set to match it, for example
`--beyla-job-selector='job="kubernetes-pods"'`.

### No Prometheus yet

Install one first, for example kube-prometheus-stack, then follow the
Prometheus Operator steps above. Radar finds Prometheus in the cluster on its
own. If it doesn't, point it there with `--prometheus-url`.

## Check that it works

Within a minute or two of the first scrape, **Live Traffic** shows the map. If
it says Beyla is installed but not usable, the message names which step is
missing:

| Message says | What to do |
| --- | --- |
| Prometheus holds no Beyla metrics | Prometheus isn't scraping Beyla. Follow [Let Prometheus scrape Beyla](#let-prometheus-scrape-beyla). |
| Prometheus holds no network flow metrics for it | The network metrics are off, or there has been no traffic yet. Check the values in [Install Beyla](#install-beyla). |
| None of its metrics match the job selector | Prometheus scrapes Beyla under another job name. Set `--beyla-job-selector`. |

## Fix warnings on the map

Beyla's default settings leave out some details Radar uses, and the map says
which figures are affected. Each fix is a label you add to Beyla's network
metric with `attributes.select`.

| The map says | What to add |
| --- | --- |
| UDP shows as TCP | `transport`. Nothing else changes. |
| Traffic between two nodes is counted twice | `k8s.src.node.name` and `k8s.dst.node.name`. Nothing else changes. |
| Edges show port 0, or ports come from your Services | `dst.port`. Read the cost below first. |

These values add `transport` and the node names. They list Beyla's default
labels too, because a list under `include` replaces the defaults:

```sh
cat > beyla-attributes.yaml <<'VALUES'
config:
  data:
    attributes:
      select:
        beyla_network_flow_bytes:
          include:
            - direction
            - k8s.cluster.name
            - k8s.src.namespace
            - k8s.src.owner.name
            - k8s.src.owner.type
            - k8s.dst.namespace
            - k8s.dst.owner.name
            - k8s.dst.owner.type
            - transport
            - k8s.src.node.name
            - k8s.dst.node.name
VALUES
helm upgrade beyla grafana/beyla -n beyla --reuse-values -f beyla-attributes.yaml
```

If your install exports `obi_network_flow_bytes` instead (OpenTelemetry eBPF
Instrumentation), use that name as the key.

### The cost of dst.port

With `dst.port`, each port gets its own edge. But Beyla then labels every reply
with the client's short-lived port, and most replies can no longer be measured.
The map says received bytes are too low. Bytes sent, request rates, errors and
latency stay accurate. Add `dst.port` only if per-port edges matter more to you
than received bytes. To undo it, remove `dst.port` from the list.

To compare Beyla with the other sources, see [Live Traffic sources](traffic-sources.md).
