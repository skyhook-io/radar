# Failures demo

Small, deliberately broken apps on an **existing** test cluster, and a check that Radar
reports exactly the problems they have. Use it after changing issue detection, to test
Diagnose on failures whose answer is known, or to give an empty cluster something to find.

```bash
./scripts/failures-demo.sh up --context my-test-cluster
./scripts/failures-demo.sh check --radar-url http://localhost:9280
./scripts/failures-demo.sh down --context my-test-cluster
```

Without `--context`, the current context must start with `radar-test-` or `kind-`. The
script never switches it. `up` is safe to repeat.

| Namespace | What is wrong | Radar reports |
|---|---|---|
| `radar-failures-healthy` | Nothing. Any finding is a false alarm | nothing |
| `radar-failures-bad-config` | `DB_PORT` in ConfigMap `app-config` is `abc`, so `api` exits | `crashloop` on Deployment `api` |
| `radar-failures-missing-config` | `checkout` needs ConfigMap `checkout-settings`, which doesn't exist. No container starts, so there are no logs | `missing_config_ref` on Deployment `checkout` |
| `radar-failures-red-herring` | `batch-worker` crashes; `frontend` beside it is fine and unrelated | `crashloop` on `batch-worker`, nothing on `frontend` |
| `radar-failures-blocked-network` | `web` is Running and Ready, but `deny-all-ingress` lets nothing reach it | `network_policy_denied` on the NetworkPolicy |

`check` compares the whole list, so it fails on a missing problem and on an extra one. It
retries for `WAIT_SECONDS` (120), because a crash loop takes a moment to develop. It reads
`/api/issues` without signing in, so point it at a local Radar.

The network scenario needs no policy enforcement: Radar reads the policy, not the traffic.

To add a scenario, add its namespace and objects to `fixtures.yaml`, its name to
`SCENARIOS` and its issue to `EXPECTED` (sorted) in the script.
